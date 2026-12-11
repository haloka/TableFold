package redisql

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/haloka/TableFold/internal/driver"
	"github.com/haloka/TableFold/internal/executor"
	"github.com/haloka/TableFold/internal/i18n"
)

func TestParserBinaryEscapesAndContinuations(t *testing.T) {
	script := `
# comment line
SET "user:\xac\xed\x00\x05" "hello \"world\"" \
  KEEPTTL
-- sql-style comment
HSCAN 'user:10086:profile' 0 MATCH "*" COUNT 200
`
	cmds, err := ParseScriptWithLocale(script, i18n.LocaleEN)
	if err != nil {
		t.Fatalf("ParseScript failed: %v", err)
	}
	if len(cmds) != 2 {
		t.Fatalf("expected 2 commands, got %d", len(cmds))
	}
	if cmds[0].Name != "SET" || len(cmds[0].Args) != 3 {
		t.Fatalf("unexpected cmd 0: %+v", cmds[0])
	}
	wantKey := []byte{'u', 's', 'e', 'r', ':', 0xac, 0xed, 0x00, 0x05}
	if string(cmds[0].Args[0]) != string(wantKey) {
		t.Fatalf("binary key mismatch: got %x want %x", cmds[0].Args[0], wantKey)
	}
	if string(cmds[0].Args[1]) != `hello "world"` {
		t.Fatalf("escaped value mismatch: %q", string(cmds[0].Args[1]))
	}

	cell := BytesToCellValue(wantKey)
	env, ok := cell.(driver.CellEnvelope)
	if !ok || env.K != driver.CellBinary {
		t.Fatalf("expected CellBinary envelope, got %#v", cell)
	}
	reparsed, err := ParseScript("GET " + env.V.(string))
	if err != nil || string(reparsed[0].Args[0]) != string(wantKey) {
		t.Fatalf("binary round-trip failed: err=%v got=%x", err, reparsed[0].Args[0])
	}
}

func TestGuardRules(t *testing.T) {
	prodRO := driver.ConnectionProfile{Dialect: driver.DialectRedis, Env: driver.EnvProd, ReadOnly: true}
	prodRW := driver.ConnectionProfile{Dialect: driver.DialectRedis, Env: driver.EnvProd, ReadOnly: false}

	cases := []struct {
		script string
		prof   driver.ConnectionProfile
		want   error
	}{
		{"KEYS user:*", prodRW, ErrGuardRejected},
		{"FLUSHALL", prodRW, ErrGuardRejected},
		{"SUBSCRIBE events", prodRO, ErrGuardRejected},
		{"MONITOR", prodRW, ErrGuardRejected},
		{"BLPOP queue:1 0", prodRW, ErrGuardRejected},
		{"XREAD BLOCK 0 STREAMS s1 0", prodRW, ErrGuardRejected},
		{"SET k1 v1", prodRO, ErrReadOnlyViolation},
		{"EVAL \"return 1\" 0", prodRO, ErrReadOnlyViolation},
		{"EVAL_RO \"return 1\" 0", prodRO, nil},
		{"SELECT 2", prodRO, ErrGuardRejected},
		{"SELECT 2", prodRW, ErrGuardRejected},
		{"JSON.GET user:1 $", prodRO, nil},
		{"FT.SEARCH idx * LIMIT 0 10", prodRO, nil},
		{"SCAN 0 MATCH user:* COUNT 500", prodRO, nil},
		{"VIEW user:10086:profile", prodRO, nil},
	}

	for _, tc := range cases {
		cmds, err := ParseScript(tc.script)
		if err != nil {
			t.Fatalf("parse %q failed: %v", tc.script, err)
		}
		err = ValidateCommandWithLocale(cmds[0], tc.prof, i18n.LocaleEN)
		if tc.want == nil && err != nil {
			t.Errorf("expected %q to pass, got %v", tc.script, err)
		}
		if tc.want != nil && !errors.Is(err, tc.want) {
			t.Errorf("expected %q error %v, got %v", tc.script, tc.want, err)
		}
	}
}

func TestGenerateMutationKeepTTLAndFallback(t *testing.T) {
	res6, err := GenerateMutation(GenerateMutationRequest{
		Key:           "user:10086:profile",
		RedisType:     "string",
		NewValue:      "active",
		PTTLms:        86400000,
		ServerVersion: "Redis 7.4.1",
	})
	if err != nil || !strings.Contains(res6.Statement, "KEEPTTL") {
		t.Fatalf("expected KEEPTTL on Redis 7.4, got %+v err=%v", res6, err)
	}

	res5, err := GenerateMutation(GenerateMutationRequest{
		Key:           "user:10086:profile",
		RedisType:     "string",
		NewValue:      "active",
		PTTLms:        45000,
		ServerVersion: "5.0.14",
	})
	if err != nil || !strings.Contains(res5.Statement, "PX 45000") {
		t.Fatalf("expected PX 45000 fallback on Redis 5.0, got %+v err=%v", res5, err)
	}
}

func TestOpaqueUint64CursorPreserved(t *testing.T) {
	highCursor := "18446744073709551615" // > 2^53 JS safe int
	b, err := json.Marshal(redisCursorState{
		Op:     "SCAN",
		Shards: []ShardCursor{{NodeAddr: "198.51.100.1:6379", Cursor: highCursor}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var decoded redisCursorState
	if err := json.Unmarshal(b, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Shards[0].Cursor != highCursor {
		t.Fatalf("high uint64 cursor corrupted: got %q want %q", decoded.Shards[0].Cursor, highCursor)
	}
}

func TestExplainClusterCrossSlot(t *testing.T) {
	drv, err := driver.OpenRedis(driver.ConnectionProfile{
		ID:      "r1",
		Dialect: driver.DialectRedis,
		Host:    "127.0.0.1",
		Port:    6379,
		Redis:   &driver.RedisConfig{Mode: "cluster"},
	}, driver.Secrets{})
	if err != nil {
		t.Fatal(err)
	}
	defer drv.Close()
	rd := drv.(*driver.RedisDriver)

	plan, err := ExplainScript(context.Background(), rd, "MGET user:1:profile user:2:profile")
	if err != nil {
		t.Fatalf("ExplainScript failed: %v", err)
	}
	if len(plan.Diagnostics) == 0 || plan.Diagnostics[0].Code != "REDIS_CROSSSLOT" {
		t.Fatalf("expected CROSSSLOT diagnostic, got %+v", plan.Diagnostics)
	}

	planSame, err := ExplainScript(context.Background(), rd, "MGET cart:{10086}:items cart:{10086}:meta")
	if err != nil {
		t.Fatalf("ExplainScript same hash tag failed: %v", err)
	}
	for _, d := range planSame.Diagnostics {
		if d.Code == "REDIS_CROSSSLOT" {
			t.Fatalf("unexpected CROSSSLOT on matching hash tags: %+v", d)
		}
	}
}

func TestNextExclusiveStreamIDAndZSetRename(t *testing.T) {
	if id, ok := nextExclusiveStreamID("1700000000-5", false); !ok || id != "1700000000-6" {
		t.Fatalf("unexpected forward stream ID: %q ok=%v", id, ok)
	}
	if id, ok := nextExclusiveStreamID("1700000000-5", true); !ok || id != "1700000000-4" {
		t.Fatalf("unexpected reverse stream ID: %q ok=%v", id, ok)
	}
	if id, ok := nextExclusiveStreamID("100-0", true); !ok || id != "99-18446744073709551615" {
		t.Fatalf("unexpected borrow reverse stream ID: %q ok=%v", id, ok)
	}
	if _, ok := nextExclusiveStreamID("0-0", true); ok {
		t.Fatal("expected 0-0 reverse to return ok=false")
	}

	zRename, err := GenerateMutation(GenerateMutationRequest{
		Key:       "cart:{1}:items",
		RedisType: "zset",
		Action:    "update",
		OldValue:  "sku:1",
		NewValue:  "sku:2",
		Score:     floatPtr(5),
	})
	if err != nil {
		t.Fatalf("zset member rename failed: %v", err)
	}
	if !strings.Contains(zRename.Statement, "ZREM") || !strings.Contains(zRename.Statement, "ZADD") {
		t.Fatalf("expected atomic ZREM+ZADD on member rename, got: %s", zRename.Statement)
	}
}

func floatPtr(v float64) *float64 { return &v }

func startFakeRESP2Server(t *testing.T, handler func(cmd string, args []string) string) (string, int) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen fake resp2 failed: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				r := bufio.NewReader(c)
				for {
					args, err := readRESP2Array(r)
					if err != nil || len(args) == 0 {
						return
					}
					cmd := strings.ToUpper(args[0])
					var resp string
					switch cmd {
					case "CLIENT", "SELECT", "QUIT":
						resp = "+OK\r\n"
					case "PING":
						resp = "+PONG\r\n"
					case "HELLO":
						resp = "-ERR unknown command\r\n"
					default:
						resp = handler(cmd, args[1:])
					}
					if _, werr := c.Write([]byte(resp)); werr != nil {
						return
					}
				}
			}(conn)
		}
	}()

	addr := ln.Addr().(*net.TCPAddr)
	return addr.IP.String(), addr.Port
}

func readRESP2Array(r *bufio.Reader) ([]string, error) {
	line, err := r.ReadString('\n')
	if err != nil {
		return nil, err
	}
	line = strings.TrimRight(line, "\r\n")
	if !strings.HasPrefix(line, "*") {
		return strings.Fields(line), nil
	}
	n, err := strconv.Atoi(line[1:])
	if err != nil || n < 0 {
		return nil, io.EOF
	}
	out := make([]string, 0, n)
	for i := 0; i < n; i++ {
		hdr, err := r.ReadString('\n')
		if err != nil {
			return nil, err
		}
		hdr = strings.TrimRight(hdr, "\r\n")
		if !strings.HasPrefix(hdr, "$") {
			out = append(out, hdr)
			continue
		}
		sz, err := strconv.Atoi(hdr[1:])
		if err != nil || sz < 0 {
			out = append(out, "")
			continue
		}
		buf := make([]byte, sz+2)
		if _, err := io.ReadFull(r, buf); err != nil {
			return nil, err
		}
		out = append(out, string(buf[:sz]))
	}
	return out, nil
}

func respBulk(s string) string {
	return fmt.Sprintf("$%d\r\n%s\r\n", len(s), s)
}

func TestRedisEditableResultSetsAndFullTypeExport(t *testing.T) {
	handler := func(cmd string, args []string) string {
		switch cmd {
		case "SCAN":
			keys := []string{"k:str", "k:hash", "k:list", "k:set", "k:zset", "k:stream"}
			var b strings.Builder
			b.WriteString("*2\r\n" + respBulk("0") + fmt.Sprintf("*%d\r\n", len(keys)))
			for _, k := range keys {
				b.WriteString(respBulk(k))
			}
			return b.String()
		case "TYPE":
			switch args[0] {
			case "k:str":
				return "+string\r\n"
			case "k:hash":
				return "+hash\r\n"
			case "k:list":
				return "+list\r\n"
			case "k:set":
				return "+set\r\n"
			case "k:zset":
				return "+zset\r\n"
			case "k:stream":
				return "+stream\r\n"
			default:
				return "+none\r\n"
			}
		case "PTTL":
			if args[0] == "k:str" {
				return ":5000\r\n"
			}
			return ":-1\r\n"
		case "GET":
			return respBulk("hello-redis")
		case "HGETALL":
			return "*4\r\n" + respBulk("f1") + respBulk("v1") + respBulk("f2") + respBulk("v2")
		case "HSCAN":
			return "*2\r\n" + respBulk("0") + "*2\r\n" + respBulk("f1") + respBulk("v1")
		case "LRANGE":
			return "*2\r\n" + respBulk("item0") + respBulk("item1")
		case "SMEMBERS":
			return "*2\r\n" + respBulk("m1") + respBulk("m2")
		case "SSCAN":
			return "*2\r\n" + respBulk("0") + "*2\r\n" + respBulk("m1") + respBulk("m2")
		case "ZSCAN":
			return "*2\r\n" + respBulk("0") + "*2\r\n" + respBulk("z1") + respBulk("3.5")
		case "XRANGE":
			return "*1\r\n*2\r\n" + respBulk("1700000000-0") + "*2\r\n" + respBulk("ev") + respBulk("ok")
		case "JSON.GET":
			return respBulk(`{"a":1}`)
		case "OBJECT":
			return respBulk("embstr")
		case "MEMORY":
			return ":128\r\n"
		default:
			return "+OK\r\n"
		}
	}

	host, port := startFakeRESP2Server(t, handler)
	openFake := func(ro bool) *driver.RedisDriver {
		drv, err := driver.OpenRedis(driver.ConnectionProfile{
			ID:       "fake-r",
			Name:     "fake-r",
			Dialect:  driver.DialectRedis,
			Host:     host,
			Port:     port,
			ReadOnly: ro,
			Redis:    &driver.RedisConfig{Mode: "standalone", RESPProtocol: 2},
		}, driver.Secrets{})
		if err != nil {
			t.Fatalf("OpenRedis fake failed: %v", err)
		}
		t.Cleanup(func() { _ = drv.Close() })
		return drv.(*driver.RedisDriver)
	}

	rdRW := openFake(false)
	out := RunScript(context.Background(), rdRW, executor.NewActiveQueryRegistry(), nil, "local", RunRequest{
		RunID:  "run-1",
		TabID:  "tab-1",
		ConnID: "fake-r",
		DB:     "db0",
		Script: "GET k:str\nHGETALL k:hash\nLRANGE k:list 0 10\nSMEMBERS k:set\nZSCAN k:zset 0\nJSON.GET k:json $\nSCAN 0",
		Limit:  50,
	})
	if len(out.ResultSets) != 7 {
		t.Fatalf("expected 7 result sets, got %d (msgs=%+v)", len(out.ResultSets), out.Messages)
	}
	for i := 0; i < 6; i++ {
		if !out.ResultSets[i].Editable {
			t.Fatalf("expected result set %d (%s) to be editable on RW profile", i, out.ResultSets[i].Title)
		}
	}
	if out.ResultSets[6].Editable {
		t.Fatal("expected SCAN result set not to be marked editable")
	}
	if got := out.ResultSets[0].Rows[0]["pttl_ms"]; got != int64(5000) {
		t.Fatalf("expected GET pttl_ms=5000, got %#v", got)
	}
	if got := out.ResultSets[6].Rows[1]["pttl_ms"]; got != int64(-1) {
		t.Fatalf("expected SCAN pttl_ms=-1 for persistent key, got %#v", got)
	}

	rdRO := openFake(true)
	outRO := RunScript(context.Background(), rdRO, executor.NewActiveQueryRegistry(), nil, "local", RunRequest{
		Script: "GET k:str",
		Limit:  10,
	})
	if len(outRO.ResultSets) != 1 || outRO.ResultSets[0].Editable {
		t.Fatalf("expected RO profile ResultSet Editable=false, got %+v", outRO.ResultSets)
	}

	// Test StreamExport across all data types (JSONL + .redis)
	var jsonlBuf bytes.Buffer
	st, err := StreamExport(context.Background(), rdRW, executor.ExportRequest{Format: "jsonl", MaxRows: 20}, &jsonlBuf)
	if err != nil || st.RowsWritten != 6 {
		t.Fatalf("StreamExport jsonl failed: st=%+v err=%v", st, err)
	}
	jsonlStr := jsonlBuf.String()
	for _, expect := range []string{`"hello-redis"`, `"f1":"v1"`, `"item1"`, `"m2"`, `"z1"`, `"1700000000-0"`} {
		if !strings.Contains(jsonlStr, expect) {
			t.Fatalf("missing %s in jsonl export:\n%s", expect, jsonlStr)
		}
	}

	var redisBuf bytes.Buffer
	stR, err := StreamExport(context.Background(), rdRW, executor.ExportRequest{Format: "redis", MaxRows: 20}, &redisBuf)
	if err != nil || stR.RowsWritten != 6 {
		t.Fatalf("StreamExport redis failed: st=%+v err=%v", stR, err)
	}
	rStr := redisBuf.String()
	for _, expect := range []string{"SET \"k:str\" \"hello-redis\" PX 5000", "HSET \"k:hash\"", "RPUSH \"k:list\"", "SADD \"k:set\"", "ZADD \"k:zset\"", "XADD \"k:stream\""} {
		if !strings.Contains(rStr, expect) {
			t.Fatalf("missing %s in .redis export:\n%s", expect, rStr)
		}
	}

	// Test StartRedisFileExportContext registers JobID in ExportManager
	mgr := executor.NewExportManager()
	outPath := filepath.Join(t.TempDir(), "out.jsonl")
	expSt, err := StartRedisFileExportContext(context.Background(), mgr, rdRW, executor.ExportRequest{
		OutputPath: outPath,
		Format:     "jsonl",
		MaxRows:    20,
	})
	if err != nil || expSt.JobID == "" {
		t.Fatalf("StartRedisFileExportContext failed: st=%+v err=%v", expSt, err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		cur, ok := mgr.Status(expSt.JobID)
		if !ok {
			t.Fatalf("ExportManager missing job %q", expSt.JobID)
		}
		if cur.State == "done" {
			break
		}
		if cur.State == "error" {
			t.Fatalf("async redis export failed: %s", cur.Error)
		}
		time.Sleep(20 * time.Millisecond)
	}
	rawFile, err := os.ReadFile(outPath)
	if err != nil || !strings.Contains(string(rawFile), "hello-redis") {
		t.Fatalf("exported file invalid: err=%v content=%s", err, string(rawFile))
	}
}

func TestViewCommandAutoTypeAndMutations(t *testing.T) {
	handler := func(cmd string, args []string) string {
		switch cmd {
		case "TYPE":
			switch args[0] {
			case "{testCacheMap}:redisson_options":
				return "+hash\r\n"
			case "cfg:flags":
				return "+string\r\n"
			case "missing:key":
				return "+none\r\n"
			default:
				return "+string\r\n"
			}
		case "PTTL":
			if args[0] == "cfg:flags" {
				return ":60000\r\n"
			}
			return ":-1\r\n"
		case "STRLEN":
			return ":11\r\n"
		case "HLEN":
			return ":2\r\n"
		case "OBJECT":
			if len(args) >= 1 && strings.EqualFold(args[0], "ENCODING") {
				return respBulk("listpack")
			}
			return "+OK\r\n"
		case "MEMORY":
			return ":256\r\n"
		case "GET":
			return respBulk(`{"v":1}`)
		case "HSCAN":
			return "*2\r\n" + respBulk("0") + "*4\r\n" + respBulk("timeout") + respBulk("3000") + respBulk("mode") + respBulk("read")
		default:
			return "+OK\r\n"
		}
	}

	host, port := startFakeRESP2Server(t, handler)
	drv, err := driver.OpenRedis(driver.ConnectionProfile{
		ID:      "fake-view",
		Name:    "fake-view",
		Dialect: driver.DialectRedis,
		Host:    host,
		Port:    port,
		Redis:   &driver.RedisConfig{Mode: "standalone", RESPProtocol: 2},
	}, driver.Secrets{})
	if err != nil {
		t.Fatalf("OpenRedis failed: %v", err)
	}
	defer drv.Close()
	rd := drv.(*driver.RedisDriver)

	out := RunScript(context.Background(), rd, executor.NewActiveQueryRegistry(), nil, "local", RunRequest{
		Script: "VIEW cfg:flags\nVIEW \"{testCacheMap}:redisson_options\"\nVIEW missing:key",
		Limit:  50,
	})
	if len(out.ResultSets) != 3 {
		t.Fatalf("expected 3 result sets, got %d (msgs=%+v)", len(out.ResultSets), out.Messages)
	}
	if out.ResultSets[0].RedisKey == nil || out.ResultSets[0].RedisKey.Type != "string" || out.ResultSets[0].RedisKey.PTTLms != 60000 {
		t.Fatalf("unexpected VIEW string meta: %+v", out.ResultSets[0].RedisKey)
	}
	if out.ResultSets[1].RedisKey == nil || out.ResultSets[1].RedisKey.Type != "hash" || out.ResultSets[1].RedisKey.Encoding != "listpack" || out.ResultSets[1].RedisKey.MemoryBytes != 256 {
		t.Fatalf("unexpected VIEW hash meta: %+v", out.ResultSets[1].RedisKey)
	}
	if len(out.ResultSets[1].Rows) != 2 {
		t.Fatalf("expected 2 hash rows from VIEW HSCAN, got %d", len(out.ResultSets[1].Rows))
	}
	if out.ResultSets[2].RedisKey == nil || out.ResultSets[2].RedisKey.Type != "none" || len(out.ResultSets[2].Rows) != 0 {
		t.Fatalf("unexpected VIEW none result: %+v rows=%d", out.ResultSets[2].RedisKey, len(out.ResultSets[2].Rows))
	}

	ttl60 := int64(60)
	cRes, err := GenerateMutation(GenerateMutationRequest{
		Key:        "{testCacheMap}:my lock",
		RedisType:  "string",
		Action:     "create",
		NewValue:   "holder-1",
		TTLSeconds: &ttl60,
	})
	if err != nil || !strings.Contains(cRes.Statement, `SET "{testCacheMap}:my lock" "holder-1" EX 60`) {
		t.Fatalf("unexpected create string mutation: %+v err=%v", cRes, err)
	}

	renRes, err := GenerateMutation(GenerateMutationRequest{
		Key:      "old:key",
		Action:   "rename",
		NewValue: "new:key",
	})
	if err != nil || renRes.Statement != `RENAMENX "old:key" "new:key"` || renRes.Risk != "high" {
		t.Fatalf("unexpected rename mutation: %+v err=%v", renRes, err)
	}

	delKeyRes, err := GenerateMutation(GenerateMutationRequest{
		Key:       "big:hash",
		RedisType: "hash",
		Action:    "delete_key",
	})
	if err != nil || delKeyRes.Statement != `UNLINK "big:hash"` || delKeyRes.Risk != "destructive" {
		t.Fatalf("unexpected delete_key mutation: %+v err=%v", delKeyRes, err)
	}

	addZ, err := GenerateMutation(GenerateMutationRequest{
		Key:       "cart:{1}:items",
		RedisType: "zset",
		Action:    "add",
		NewValue:  "sku:99",
		Score:     floatPtr(12.5),
	})
	if err != nil || addZ.Statement != `ZADD "cart:{1}:items" 12.5 "sku:99"` {
		t.Fatalf("unexpected zset add mutation: %+v err=%v", addZ, err)
	}
}

func TestViewKeyNativeCommandsAndWrongTypeSuggestion(t *testing.T) {
	if got := FormatRedisCliArg([]byte("lottery:baccarat:{11678:901010}:result:202612101155")); got != "lottery:baccarat:{11678:901010}:result:202612101155" {
		t.Fatalf("expected clean key unquoted, got %q", got)
	}
	if got := FormatRedisCliArg([]byte("my key")); got != `"my key"` {
		t.Fatalf("expected spaced key quoted, got %q", got)
	}
	if got := FormatRedisCliArg([]byte("--dash")); got != `"--dash"` {
		t.Fatalf("expected leading-dash key quoted, got %q", got)
	}

	handler := func(cmd string, args []string) string {
		switch cmd {
		case "TYPE":
			switch args[0] {
			case "{testCacheMap}:redisson_options":
				return "+hash\r\n"
			case "cfg:flags":
				return "+string\r\n"
			case "missing:key":
				return "+none\r\n"
			default:
				return "+string\r\n"
			}
		case "PTTL":
			return ":60000\r\n"
		case "STRLEN":
			return ":11\r\n"
		case "HLEN":
			return ":2\r\n"
		case "OBJECT":
			return respBulk("listpack")
		case "MEMORY":
			return ":256\r\n"
		case "GET":
			if args[0] == "{testCacheMap}:redisson_options" {
				return "-WRONGTYPE Operation against a key holding the wrong kind of value\r\n"
			}
			return respBulk(`{"v":1}`)
		case "HSCAN":
			return "*2\r\n" + respBulk("0") + "*4\r\n" + respBulk("timeout") + respBulk("3000") + respBulk("mode") + respBulk("read")
		default:
			return "+OK\r\n"
		}
	}

	host, port := startFakeRESP2Server(t, handler)
	drv, err := driver.OpenRedis(driver.ConnectionProfile{
		ID:      "fake-view-key",
		Name:    "fake-view-key",
		Dialect: driver.DialectRedis,
		Host:    host,
		Port:    port,
		Redis:   &driver.RedisConfig{Mode: "standalone", RESPProtocol: 2},
	}, driver.Secrets{})
	if err != nil {
		t.Fatalf("OpenRedis failed: %v", err)
	}
	defer drv.Close()
	rd := drv.(*driver.RedisDriver)
	reg := executor.NewActiveQueryRegistry()

	strRes := ViewKey(context.Background(), rd, reg, nil, "local", ViewKeyRequest{
		Key:   "cfg:flags",
		Limit: 50,
	})
	if strRes.NativeCommand != "GET cfg:flags" || strRes.KeyType != "string" || len(strRes.Outcome.ResultSets) != 1 {
		t.Fatalf("unexpected ViewKey string result: %+v", strRes)
	}

	hashRes := ViewKey(context.Background(), rd, reg, nil, "local", ViewKeyRequest{
		Key:   "{testCacheMap}:redisson_options",
		Limit: 50,
	})
	if hashRes.NativeCommand != "HSCAN {testCacheMap}:redisson_options 0 COUNT 50" || hashRes.KeyType != "hash" || len(hashRes.Outcome.ResultSets) != 1 || len(hashRes.Outcome.ResultSets[0].Rows) != 2 {
		t.Fatalf("unexpected ViewKey hash result: %+v", hashRes)
	}

	noneRes := ViewKey(context.Background(), rd, reg, nil, "local", ViewKeyRequest{
		Key:   "missing:key",
		Limit: 50,
	})
	if noneRes.NativeCommand != "TYPE missing:key" || noneRes.KeyType != "none" || len(noneRes.Outcome.ResultSets) != 1 || noneRes.Outcome.ResultSets[0].RedisKey == nil || noneRes.Outcome.ResultSets[0].RedisKey.Type != "none" {
		t.Fatalf("unexpected ViewKey none result: %+v", noneRes)
	}

	wrongOut := RunScript(context.Background(), rd, reg, nil, "local", RunRequest{
		Script: "GET {testCacheMap}:redisson_options",
		Limit:  50,
	})
	if len(wrongOut.Messages) != 1 || wrongOut.Messages[0].Level != "error" {
		t.Fatalf("expected 1 error message, got %+v", wrongOut.Messages)
	}
	if wrongOut.Messages[0].Code != "WRONGTYPE:hash" || wrongOut.Messages[0].Suggestion != "HSCAN {testCacheMap}:redisson_options 0 COUNT 50" {
		t.Fatalf("expected WRONGTYPE:hash suggestion, got %+v", wrongOut.Messages[0])
	}
}

func TestExpiredOrMissingKeyStructuredMeta(t *testing.T) {
	handler := func(cmd string, args []string) string {
		switch cmd {
		case "GET", "JSON.GET":
			return "$-1\r\n"
		case "EXISTS":
			return ":0\r\n"
		case "PTTL":
			return ":-2\r\n"
		case "HSCAN":
			return "*2\r\n" + respBulk("0") + "*0\r\n"
		case "OBJECT":
			return "$-1\r\n"
		case "MEMORY":
			return "$-1\r\n"
		case "HLEN":
			return ":0\r\n"
		default:
			return "+OK\r\n"
		}
	}

	host, port := startFakeRESP2Server(t, handler)
	drv, err := driver.OpenRedis(driver.ConnectionProfile{
		ID:      "fake-expired",
		Name:    "fake-expired",
		Dialect: driver.DialectRedis,
		Host:    host,
		Port:    port,
		Redis:   &driver.RedisConfig{Mode: "standalone", RESPProtocol: 2},
	}, driver.Secrets{})
	if err != nil {
		t.Fatalf("OpenRedis failed: %v", err)
	}
	defer drv.Close()
	rd := drv.(*driver.RedisDriver)
	reg := executor.NewActiveQueryRegistry()

	out := RunScript(context.Background(), rd, reg, nil, "local", RunRequest{
		Script: "GET expired:str\nJSON.GET expired:json $\nHSCAN expired:hash 0 COUNT 200",
		Limit:  50,
	})
	if len(out.ResultSets) != 3 {
		t.Fatalf("expected 3 result sets, got %d (msgs=%+v)", len(out.ResultSets), out.Messages)
	}
	for i, rs := range out.ResultSets {
		if rs.RedisKey == nil {
			t.Fatalf("result set %d missing RedisKey meta", i)
		}
		if rs.RedisKey.Type != "none" || rs.RedisKey.PTTLms != -2 {
			t.Fatalf("result set %d expected Type=none and PTTLms=-2, got %+v", i, rs.RedisKey)
		}
	}
}

func TestBuildRedisSearchGlob(t *testing.T) {
	glob, disp, exact, post := BuildRedisSearchGlob("gamelist", false)
	if glob != "*gamelist*" || disp != "*gamelist*" || exact != "gamelist" || post != nil {
		t.Fatalf("unexpected case-sensitive plain query: glob=%q disp=%q exact=%q post=%v", glob, disp, exact, post != nil)
	}

	glob, disp, exact, post = BuildRedisSearchGlob("gamelist", true)
	if glob != "*[gG][aA][mM][eE][lL][iI][sS][tT]*" || disp != "*gamelist*" || exact != "gamelist" || post != nil {
		t.Fatalf("unexpected CI plain query: glob=%q disp=%q exact=%q post=%v", glob, disp, exact, post != nil)
	}

	glob, disp, exact, post = BuildRedisSearchGlob("game:*:list", true)
	if glob != "[gG][aA][mM][eE]:*:[lL][iI][sS][tT]" || disp != "game:*:list" || exact != "" || post != nil {
		t.Fatalf("unexpected CI glob query: glob=%q disp=%q exact=%q post=%v", glob, disp, exact, post != nil)
	}

	glob, disp, exact, post = BuildRedisSearchGlob("cfg:[ab]*", true)
	if glob != "*" || disp != "cfg:[ab]*" || exact != "" || post == nil {
		t.Fatalf("expected char-class CI fallback: glob=%q disp=%q exact=%q post=%v", glob, disp, exact, post != nil)
	}
	if !post("CFG:B99") || post("cfg:c1") {
		t.Fatalf("postFilter failed on char-class CI glob")
	}
}

func TestSearchKeysExactProbeSparseScanAndTypeFallback(t *testing.T) {
	handler := func(cmd string, args []string) string {
		switch cmd {
		case "INFO":
			return respBulk("# Keyspace\r\ndb0:keys=120000,expires=10,avg_ttl=0\r\n")
		case "DBSIZE":
			return ":120000\r\n"
		case "SCAN":
			for _, a := range args {
				if strings.EqualFold(a, "TYPE") {
					return "-ERR syntax error\r\n"
				}
			}
			cur := "0"
			if len(args) > 0 {
				cur = args[0]
			}
			switch cur {
			case "0":
				return "*2\r\n" + respBulk("1") + "*0\r\n"
			case "1":
				return "*2\r\n" + respBulk("2") + "*0\r\n"
			case "2":
				return "*2\r\n" + respBulk("3") + "*0\r\n"
			case "3":
				return "*2\r\n" + respBulk("4") + "*0\r\n"
			case "4":
				return "*2\r\n" + respBulk("5") + "*2\r\n" + respBulk("app:gamelist:cn") + respBulk("GameList:featured")
			default:
				return "*2\r\n" + respBulk("0") + "*0\r\n"
			}
		case "TYPE":
			if len(args) == 0 {
				return "+none\r\n"
			}
			switch args[0] {
			case "gamelist", "GameList:featured":
				return "+hash\r\n"
			case "app:gamelist:cn":
				return "+string\r\n"
			default:
				return "+none\r\n"
			}
		case "PTTL":
			if len(args) > 0 && args[0] == "gamelist" {
				return ":7200000\r\n"
			}
			return ":-1\r\n"
		default:
			return "+OK\r\n"
		}
	}

	host, port := startFakeRESP2Server(t, handler)
	drv, err := driver.OpenRedis(driver.ConnectionProfile{
		ID:      "fake-search",
		Name:    "fake-search",
		Dialect: driver.DialectRedis,
		Host:    host,
		Port:    port,
		Redis:   &driver.RedisConfig{Mode: "standalone", RESPProtocol: 2},
	}, driver.Secrets{})
	if err != nil {
		t.Fatalf("OpenRedis failed: %v", err)
	}
	defer drv.Close()
	rd := drv.(*driver.RedisDriver)
	reg := executor.NewActiveQueryRegistry()

	res, err := SearchKeys(context.Background(), rd, reg, "db0", SearchKeysRequest{
		RunID:           "s1",
		ConnID:          "fake-search",
		DB:              "db0",
		Query:           "gamelist",
		CaseInsensitive: true,
		Limit:           50,
	})
	if err != nil {
		t.Fatalf("SearchKeys failed: %v", err)
	}
	if res.HasMore || res.TruncatedBy != "done" {
		t.Fatalf("expected full sparse scan completion, got hasMore=%v truncatedBy=%q", res.HasMore, res.TruncatedBy)
	}
	if len(res.Items) != 3 {
		t.Fatalf("expected 3 items (exact + 2 scan), got %+v", res.Items)
	}
	if !res.Items[0].ExactMatch || res.Items[0].Key != "gamelist" || res.Items[0].Type != "hash" || res.Items[0].PTTLMs <= 0 {
		t.Fatalf("expected pinned exact match gamelist hash, got %+v", res.Items[0])
	}
	if res.Items[1].Key != "GameList:featured" || res.Items[2].Key != "app:gamelist:cn" {
		t.Fatalf("unexpected sorted scan items: %+v", res.Items[1:])
	}

	// Verify KeyType filter falls back from unsupported SCAN TYPE to pipeline TYPE.
	hashOnly, err := SearchKeys(context.Background(), rd, reg, "db0", SearchKeysRequest{
		ConnID:          "fake-search",
		DB:              "db0",
		Query:           "gamelist",
		CaseInsensitive: true,
		KeyType:         "hash",
	})
	if err != nil {
		t.Fatalf("SearchKeys with KeyType fallback failed: %v", err)
	}
	if len(hashOnly.Items) != 2 {
		t.Fatalf("expected 2 hash items (gamelist + GameList:featured), got %+v", hashOnly.Items)
	}

	// Verify RunScript SCAN ... MATCH advances across sparse empty batches instead of returning 0 rows.
	scanOut := RunScript(context.Background(), rd, reg, nil, "local", RunRequest{
		Script: "SCAN 0 MATCH \"*gamelist*\" COUNT 200",
		Limit:  200,
	})
	if len(scanOut.ResultSets) != 1 || len(scanOut.ResultSets[0].Rows) != 2 {
		t.Fatalf("expected adaptive SCAN to return 2 rows on page 1, got rs=%+v msgs=%+v", scanOut.ResultSets, scanOut.Messages)
	}
}
