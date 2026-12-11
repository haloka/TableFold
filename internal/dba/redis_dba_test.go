package dba

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"testing"

	"github.com/haloka/TableFold/internal/driver"
)

func TestBuildRedisStorageFromKVAndKeyspace(t *testing.T) {
	kv := map[string]string{
		"used_memory":             "104857600",
		"used_memory_rss":         "125829120",
		"used_memory_peak":        "157286400",
		"used_memory_dataset":     "83886080",
		"maxmemory":               "1073741824",
		"maxmemory_policy":        "allkeys-lru",
		"mem_fragmentation_ratio": "1.20",
		"allocator_frag_ratio":    "1.04",
		"evicted_keys":            "12",
		"expired_keys":            "5400",
		"keyspace_hits":           "900",
		"keyspace_misses":         "100",
		"db0":                     "keys=1500,expires=400,avg_ttl=3600000",
		"db2":                     "keys=42,expires=0,avg_ttl=0",
	}
	rep := BuildRedisStorageFromKV("standalone", kv)
	if rep.UsedMemoryBytes != 104857600 || rep.HitRatePct != 90.0 {
		t.Fatalf("unexpected storage metrics: %+v", rep)
	}
	if len(rep.Keyspace) != 2 || rep.Keyspace[0].DB != "db0" || rep.Keyspace[0].Keys != 1500 || rep.Keyspace[1].DB != "db2" {
		t.Fatalf("unexpected parsed keyspace: %+v", rep.Keyspace)
	}
}

func TestParseRedisClusterNodesAndRepl(t *testing.T) {
	nodesText := `07c37dfeb235213a872192d90877d0cd55635b91 198.51.100.11:6379@16379 myself,master - 0 1700000000 1 connected 0-5460
a8d9e0f123456789abcdef0123456789abcdef01 198.51.100.12:6379@16379 master - 0 1700000000 2 connected 5461-10922
b9e0f123456789abcdef0123456789abcdef0123 198.51.100.13:6379@16379 slave 07c37dfeb235213a872192d90877d0cd55635b91 0 1700000000 1 connected`
	nodes := ParseRedisClusterNodes(nodesText)
	if len(nodes) != 3 {
		t.Fatalf("expected 3 nodes, got %d", len(nodes))
	}
	if nodes[0].Role != "master" || nodes[0].SlotCount != 5461 || nodes[2].Role != "slave" {
		t.Fatalf("unexpected node parse: %+v", nodes)
	}

	replKV := map[string]string{
		"role":                "master",
		"connected_slaves":    "1",
		"master_repl_offset":  "982311",
		"repl_backlog_active": "1",
		"slave0":              "ip=198.51.100.13,port=6379,state=online,offset=982311,lag=0",
	}
	r := BuildRedisReplFromKV("cluster", replKV)
	if len(r.Replicas) != 1 || r.Replicas[0].IP != "198.51.100.13" || r.Replicas[0].State != "online" {
		t.Fatalf("unexpected replicas: %+v", r.Replicas)
	}
}

func TestParseRedisACLLinesAndConfigPlan(t *testing.T) {
	mat := &PrivilegeMatrix{Engine: driver.DialectRedis}
	ParseRedisACLLines(context.Background(), []string{
		"user default on nopass sanitize-payload ~* &* +@all",
		"user app_ro on #sha256hash ~user:* +get +scan -@dangerous",
	}, mat)
	if len(mat.Accounts) != 2 || !mat.Accounts[0].EmptyPassword || !mat.Accounts[0].SuperOrAdmin || mat.Accounts[1].EmptyPassword {
		t.Fatalf("unexpected ACL accounts: %+v", mat.Accounts)
	}
	if len(mat.Risks) != 2 {
		t.Fatalf("expected 2 ACL risks (nopass + @all), got %+v", mat.Risks)
	}

	drv := &driver.RedisDriver{}
	_ = drv
	plan, err := PlanRedisSettingChange(&stubRedisPlanDriver{}, "slowlog-log-slower-than", "5000", true)
	if err != nil {
		t.Fatalf("PlanRedisSettingChange err: %v", err)
	}
	if len(plan.Steps) != 2 || !strings.Contains(plan.CombinedScript, "CONFIG REWRITE") {
		t.Fatalf("unexpected redis config plan: %+v", plan)
	}
}

type stubRedisPlanDriver struct{ driver.DBDriver }

func (stubRedisPlanDriver) Profile() driver.ConnectionProfile {
	return driver.ConnectionProfile{ID: "r1", Name: "r1", Dialect: driver.DialectRedis, Env: driver.EnvProd, Database: "db0"}
}

func (stubRedisPlanDriver) Dialect() driver.Dialect {
	return driver.DialectRedis
}

func TestRedisACLPlannerHardening(t *testing.T) {
	drv := stubRedisPlanDriver{}

	// Reject username containing whitespace or control chars
	if _, err := PlanPrivilegeChange(drv, PrivilegeEditRequest{
		Operation: "create_user",
		Username:  "bad user",
		Password:  "secret123",
	}); err == nil {
		t.Fatal("expected whitespace ACL username to be rejected")
	}

	// Reject injected >password inside Privileges
	if _, err := PlanPrivilegeChange(drv, PrivilegeEditRequest{
		Operation:  "grant",
		Username:   "app_user",
		Privileges: []string{">hijack +@all"},
	}); err == nil {
		t.Fatal("expected password token inside Privileges to be rejected")
	}

	// Safely quote password containing spaces and redact it in audit output
	plan, err := PlanPrivilegeChange(drv, PrivilegeEditRequest{
		Operation:  "create_user",
		Username:   "app_user",
		Password:   `my "space" pass`,
		Privileges: []string{"~user:* +@read"},
	})
	if err != nil {
		t.Fatalf("PlanPrivilegeChange failed: %v", err)
	}
	if len(plan.Steps) != 1 {
		t.Fatalf("expected 1 step, got %d", len(plan.Steps))
	}
	if !strings.Contains(plan.Steps[0].RawStatement, `">my \"space\" pass"`) {
		t.Fatalf("expected quoted >password in raw statement, got: %s", plan.Steps[0].RawStatement)
	}
	if strings.Contains(plan.Steps[0].Statement, "space") || !strings.Contains(plan.Steps[0].Statement, ">***") {
		t.Fatalf("expected redacted >*** in masked statement, got: %s", plan.Steps[0].Statement)
	}
}

func TestLoadCellFullOnRedisNoPanic(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen failed: %v", err)
	}
	defer ln.Close()

	longVal := strings.Repeat("redis-full-cell-", 100)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				r := bufio.NewReader(conn)
				for {
					line, err := r.ReadString('\n')
					if err != nil {
						return
					}
					line = strings.TrimRight(line, "\r\n")
					var args []string
					if strings.HasPrefix(line, "*") {
						n, _ := strconv.Atoi(line[1:])
						for i := 0; i < n; i++ {
							hdr, _ := r.ReadString('\n')
							hdr = strings.TrimRight(hdr, "\r\n")
							sz, _ := strconv.Atoi(strings.TrimPrefix(hdr, "$"))
							buf := make([]byte, sz+2)
							_, _ = io.ReadFull(r, buf)
							args = append(args, string(buf[:sz]))
						}
					}
					if len(args) == 0 {
						return
					}
					switch strings.ToUpper(args[0]) {
					case "CLIENT", "SELECT", "QUIT":
						_, _ = conn.Write([]byte("+OK\r\n"))
					case "HELLO":
						_, _ = conn.Write([]byte("-ERR unknown command\r\n"))
					case "PING":
						_, _ = conn.Write([]byte("+PONG\r\n"))
					case "TYPE":
						_, _ = conn.Write([]byte("+string\r\n"))
					case "STRLEN":
						_, _ = conn.Write([]byte(fmt.Sprintf(":%d\r\n", len(longVal))))
					case "GETRANGE":
						_, _ = conn.Write([]byte(fmt.Sprintf("$%d\r\n%s\r\n", len(longVal), longVal)))
					default:
						_, _ = conn.Write([]byte("+OK\r\n"))
					}
				}
			}(c)
		}
	}()

	addr := ln.Addr().(*net.TCPAddr)
	drv, err := driver.OpenRedis(driver.ConnectionProfile{
		ID:      "r-cell",
		Dialect: driver.DialectRedis,
		Host:    addr.IP.String(),
		Port:    addr.Port,
		Redis:   &driver.RedisConfig{Mode: "standalone", RESPProtocol: 2},
	}, driver.Secrets{})
	if err != nil {
		t.Fatalf("OpenRedis failed: %v", err)
	}
	defer drv.Close()

	env, err := LoadCellFull(context.Background(), drv, LoadCellRequest{
		ConnID: "r-cell",
		Schema: "db0",
		Table:  "big:payload",
		Column: "value",
		RowKey: map[string]any{"key": "big:payload"},
	})
	if err != nil {
		t.Fatalf("LoadCellFull on Redis failed: %v", err)
	}
	if env.V != longVal || env.M["loadedFull"] != true {
		t.Fatalf("unexpected Redis CellEnvelope: %+v", env)
	}
}

func TestRunRedisBigKeyScanPipelinedAndUnified(t *testing.T) {
	if got := normalizeRedisScanBudget(100000); got != 100000 {
		t.Fatalf("expected budget 100000 preserved, got %d", got)
	}
	if got := normalizeRedisScanBudget(0); got != 5000 {
		t.Fatalf("expected budget 0 normalized to 5000, got %d", got)
	}

	type mockKey struct {
		name  string
		kType string
		bytes int64
		len   int64
		pttl  int64
	}
	dataset := map[string]mockKey{
		"lottery:baccarat:1": {name: "lottery:baccarat:1", kType: "hash", bytes: 4096, len: 50, pttl: -1},
		"lottery:baccarat:2": {name: "lottery:baccarat:2", kType: "zset", bytes: 81920, len: 2000, pttl: 60000},
		"sys:user:1":         {name: "sys:user:1", kType: "string", bytes: 102400, len: 102000, pttl: -1},
		"sys:user:2":         {name: "sys:user:2", kType: "list", bytes: 2048, len: 5000, pttl: 12000},
	}
	allKeys := []string{"lottery:baccarat:1", "lottery:baccarat:2", "sys:user:1", "sys:user:2"}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen failed: %v", err)
	}
	defer ln.Close()

	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				r := bufio.NewReader(conn)
				for {
					line, err := r.ReadString('\n')
					if err != nil {
						return
					}
					line = strings.TrimRight(line, "\r\n")
					var args []string
					if strings.HasPrefix(line, "*") {
						n, _ := strconv.Atoi(line[1:])
						for i := 0; i < n; i++ {
							hdr, _ := r.ReadString('\n')
							hdr = strings.TrimRight(hdr, "\r\n")
							sz, _ := strconv.Atoi(strings.TrimPrefix(hdr, "$"))
							buf := make([]byte, sz+2)
							_, _ = io.ReadFull(r, buf)
							args = append(args, string(buf[:sz]))
						}
					}
					if len(args) == 0 {
						return
					}
					switch strings.ToUpper(args[0]) {
					case "CLIENT", "SELECT", "QUIT":
						_, _ = conn.Write([]byte("+OK\r\n"))
					case "HELLO":
						_, _ = conn.Write([]byte("-ERR unknown command\r\n"))
					case "PING":
						_, _ = conn.Write([]byte("+PONG\r\n"))
					case "SCAN":
						pat := "*"
						for i := 0; i+1 < len(args); i++ {
							if strings.ToUpper(args[i]) == "MATCH" {
								pat = args[i+1]
							}
						}
						var matched []string
						for _, k := range allKeys {
							if pat == "*" || strings.HasPrefix(k, strings.TrimSuffix(pat, "*")) {
								matched = append(matched, k)
							}
						}
						var sb strings.Builder
						sb.WriteString("*2\r\n$1\r\n0\r\n")
						sb.WriteString(fmt.Sprintf("*%d\r\n", len(matched)))
						for _, k := range matched {
							sb.WriteString(fmt.Sprintf("$%d\r\n%s\r\n", len(k), k))
						}
						_, _ = conn.Write([]byte(sb.String()))
					case "TYPE":
						mk := dataset[args[1]]
						_, _ = conn.Write([]byte("+" + mk.kType + "\r\n"))
					case "MEMORY":
						mk := dataset[args[2]]
						_, _ = conn.Write([]byte(fmt.Sprintf(":%d\r\n", mk.bytes)))
					case "PTTL":
						mk := dataset[args[1]]
						_, _ = conn.Write([]byte(fmt.Sprintf(":%d\r\n", mk.pttl)))
					case "STRLEN", "HLEN", "LLEN", "SCARD", "ZCARD", "XLEN":
						mk := dataset[args[1]]
						_, _ = conn.Write([]byte(fmt.Sprintf(":%d\r\n", mk.len)))
					default:
						_, _ = conn.Write([]byte("+OK\r\n"))
					}
				}
			}(c)
		}
	}()

	addr := ln.Addr().(*net.TCPAddr)
	drv, err := driver.OpenRedis(driver.ConnectionProfile{
		ID:      "r-bigkey",
		Dialect: driver.DialectRedis,
		Host:    addr.IP.String(),
		Port:    addr.Port,
		Redis:   &driver.RedisConfig{Mode: "standalone", RESPProtocol: 2},
	}, driver.Secrets{})
	if err != nil {
		t.Fatalf("OpenRedis failed: %v", err)
	}
	defer drv.Close()

	rd := drv.(*driver.RedisDriver)
	rep, err := RunRedisBigKeyScan(context.Background(), rd, "db0", "*", 500, 10, nil)
	if err != nil {
		t.Fatalf("RunRedisBigKeyScan failed: %v", err)
	}
	if rep.SampledKeys != 4 {
		t.Fatalf("expected 4 sampled keys, got %d", rep.SampledKeys)
	}
	if len(rep.TopByBytes) == 0 || rep.TopByBytes[0].Key != "sys:user:1" || rep.TopByBytes[0].MemoryBytes != 102400 || rep.TopByBytes[0].Length != 102000 {
		t.Fatalf("unexpected TopByBytes[0]: %+v", rep.TopByBytes)
	}
	if len(rep.TopByLength) == 0 || rep.TopByLength[0].Key != "sys:user:1" || rep.TopByLength[1].Key != "sys:user:2" {
		t.Fatalf("unexpected TopByLength: %+v", rep.TopByLength)
	}
	if rep.Profile == nil {
		t.Fatal("expected unified Prefix profile for pattern '*'")
	}
	if rep.Profile.SampledKeys != 4 || len(rep.Profile.Prefixes) != 2 {
		t.Fatalf("unexpected unified profile summary: %+v", rep.Profile)
	}
	if rep.Profile.Prefixes[0].Prefix != "sys:user:*" || rep.Profile.Prefixes[0].NoTTLCount != 1 || rep.Profile.Prefixes[0].ExpiringCount != 1 {
		t.Fatalf("unexpected prefix stats[0]: %+v", rep.Profile.Prefixes[0])
	}

	drillRep, err := RunRedisBigKeyScan(context.Background(), rd, "db0", "sys:user:*", 500, 10, nil)
	if err != nil {
		t.Fatalf("drill RunRedisBigKeyScan failed: %v", err)
	}
	if drillRep.SampledKeys != 2 || drillRep.Profile != nil {
		t.Fatalf("expected 2 sampled keys and nil Profile for targeted pattern, got sampled=%d profile=%+v", drillRep.SampledKeys, drillRep.Profile)
	}

	emptyRep, err := RunRedisBigKeyScan(context.Background(), rd, "db0", "no_such_prefix:*", 500, 10, nil)
	if err != nil {
		t.Fatalf("empty RunRedisBigKeyScan failed: %v", err)
	}
	if emptyRep.SampledKeys != 0 || emptyRep.TopByBytes == nil || emptyRep.TopByLength == nil {
		t.Fatalf("expected 0 sampled keys and non-nil slices, got sampled=%d byBytes=%#v byLen=%#v", emptyRep.SampledKeys, emptyRep.TopByBytes, emptyRep.TopByLength)
	}
}
