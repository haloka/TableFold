package redisql

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/haloka/TableFold/internal/audit"
	"github.com/haloka/TableFold/internal/driver"
	"github.com/haloka/TableFold/internal/executor"
	"github.com/haloka/TableFold/internal/i18n"
	"github.com/haloka/TableFold/internal/sharding"
	"github.com/haloka/TableFold/internal/store"
	"github.com/redis/go-redis/v9"
)

// RunRequest configures redis-cli script execution against a Redis connection.
type RunRequest struct {
	RunID         string `json:"runId"`
	TabID         string `json:"tabId"`
	ConnID        string `json:"connId"`
	DB            string `json:"db"`
	Script        string `json:"script"`
	Limit         int    `json:"limit"`
	AuditReadOnly bool   `json:"auditReadOnly,omitempty"`
}

// LoadMoreResult bundles a cursor-paged Redis result batch and opaque next cursor.
type LoadMoreResult struct {
	Rows       []map[string]any       `json:"rows"`
	Cursor     *executor.KeysetCursor `json:"cursor,omitempty"`
	HasMore    bool                   `json:"hasMore"`
	DurationMs int64                  `json:"durationMs"`
}

// ShardCursor tracks one node's decimal uint64 SCAN cursor so JS never loses bits >= 2^53.
type ShardCursor struct {
	NodeAddr string `json:"nodeAddr"`
	Cursor   string `json:"cursor"` // decimal string of uint64
}

type redisCursorState struct {
	Op      string        `json:"op"` // "SCAN" | "HSCAN" | "SSCAN" | "ZSCAN" | "LRANGE" | "XRANGE"
	Key     string        `json:"key,omitempty"`
	Pattern string        `json:"pattern,omitempty"`
	Count   int64         `json:"count,omitempty"`
	Offset  int64         `json:"offset,omitempty"`
	LastID  string        `json:"lastId,omitempty"`
	Shards  []ShardCursor `json:"shards,omitempty"`
}

// BytesToCellValue converts raw Redis bytes into a lossless JSON-safe display value or CellEnvelope.
func BytesToCellValue(raw []byte) any {
	if raw == nil {
		return nil
	}
	if HasBinaryBytes(raw) {
		return driver.CellEnvelope{
			V:   EscapeRedisArg(raw),
			K:   driver.CellBinary,
			Raw: "bytes",
			M: map[string]any{
				"base64":  base64.StdEncoding.EncodeToString(raw),
				"byteLen": len(raw),
			},
		}
	}
	s := string(raw)
	trimmed := strings.TrimSpace(s)
	if (strings.HasPrefix(trimmed, "{") && strings.HasSuffix(trimmed, "}")) ||
		(strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]")) {
		if json.Valid([]byte(trimmed)) {
			return driver.CellEnvelope{
				V:   s,
				K:   driver.CellJSON,
				Raw: "json",
			}
		}
	}
	return s
}

func keyStringOrEnvelope(raw []byte) (display string, cell any) {
	if utf8.Valid(raw) && !HasBinaryBytes(raw) {
		s := string(raw)
		return s, s
	}
	return EscapeRedisArg(raw), BytesToCellValue(raw)
}

func makeMsg(level, text string, line *int) executor.Message {
	return executor.Message{
		ID:    fmt.Sprintf("m-redis-%d", time.Now().UnixNano()),
		Time:  time.Now().Format("15:04:05"),
		Level: level,
		Text:  text,
		Line:  line,
	}
}

// ViewKeyRequest asks the Redis runner to probe key type and read it via its native Redis command.
type ViewKeyRequest struct {
	RunID         string `json:"runId"`
	TabID         string `json:"tabId"`
	ConnID        string `json:"connId"`
	DB            string `json:"db"`
	Key           string `json:"key"`
	Limit         int    `json:"limit"`
	AuditReadOnly bool   `json:"auditReadOnly,omitempty"`
}

// ViewKeyResult returns the executed native Redis command, probed type, and execution outcome.
type ViewKeyResult struct {
	NativeCommand string               `json:"nativeCommand"`
	KeyType       string               `json:"keyType"`
	Outcome       executor.ExecOutcome `json:"outcome"`
}

// NativeReadCommandForType builds the safe paginated native Redis read command for a probed key type.
func NativeReadCommandForType(keyBytes []byte, keyType string, pageSize int) RedisCommand {
	if pageSize <= 0 {
		pageSize = 200
	} else if pageSize > 5000 {
		pageSize = 5000
	}
	arg := FormatRedisCliArg(keyBytes)
	switch strings.ToLower(strings.TrimSpace(keyType)) {
	case "string":
		return RedisCommand{
			Name:    "GET",
			Args:    [][]byte{keyBytes},
			RawText: "GET " + arg,
			Line:    1,
		}
	case "rejson-rl":
		return RedisCommand{
			Name:    "JSON.GET",
			Args:    [][]byte{keyBytes, []byte("$")},
			RawText: "JSON.GET " + arg + " $",
			Line:    1,
		}
	case "hash":
		cnt := strconv.Itoa(pageSize)
		return RedisCommand{
			Name:    "HSCAN",
			Args:    [][]byte{keyBytes, []byte("0"), []byte("COUNT"), []byte(cnt)},
			RawText: "HSCAN " + arg + " 0 COUNT " + cnt,
			Line:    1,
		}
	case "list":
		stop := strconv.Itoa(pageSize - 1)
		return RedisCommand{
			Name:    "LRANGE",
			Args:    [][]byte{keyBytes, []byte("0"), []byte(stop)},
			RawText: "LRANGE " + arg + " 0 " + stop,
			Line:    1,
		}
	case "set":
		cnt := strconv.Itoa(pageSize)
		return RedisCommand{
			Name:    "SSCAN",
			Args:    [][]byte{keyBytes, []byte("0"), []byte("COUNT"), []byte(cnt)},
			RawText: "SSCAN " + arg + " 0 COUNT " + cnt,
			Line:    1,
		}
	case "zset":
		stop := strconv.Itoa(pageSize - 1)
		return RedisCommand{
			Name:    "ZRANGE",
			Args:    [][]byte{keyBytes, []byte("0"), []byte(stop), []byte("WITHSCORES")},
			RawText: "ZRANGE " + arg + " 0 " + stop + " WITHSCORES",
			Line:    1,
		}
	case "stream":
		cnt := strconv.Itoa(pageSize)
		return RedisCommand{
			Name:    "XRANGE",
			Args:    [][]byte{keyBytes, []byte("-"), []byte("+"), []byte("COUNT"), []byte(cnt)},
			RawText: "XRANGE " + arg + " - + COUNT " + cnt,
			Line:    1,
		}
	default:
		return RedisCommand{
			Name:    "TYPE",
			Args:    [][]byte{keyBytes},
			RawText: "TYPE " + arg,
			Line:    1,
		}
	}
}

// ViewKey probes a key's type and reads it using the safe paginated native Redis command.
func ViewKey(
	parentCtx context.Context,
	drv *driver.RedisDriver,
	reg *executor.ActiveQueryRegistry,
	st *store.Store,
	clientAddr string,
	req ViewKeyRequest,
) ViewKeyResult {
	start := time.Now()
	loc := i18n.FromContext(parentCtx)
	out := executor.ExecOutcome{
		ResultSets: []executor.ResultSet{},
		Messages:   []executor.Message{},
	}

	timeout := 30 * time.Second
	if drv.Profile().ReadOnly {
		timeout = 10 * time.Second
	}
	runCtx, cancel := context.WithTimeout(parentCtx, timeout)
	defer cancel()

	if strings.TrimSpace(req.RunID) != "" && reg != nil {
		reg.Register(req.RunID, cancel)
		defer reg.Unregister(req.RunID)
	}

	pageSize := req.Limit
	if pageSize <= 0 {
		pageSize = 200
	} else if pageSize > 5000 {
		pageSize = 5000
	}

	keyBytes := []byte(req.Key)
	displayKey, _ := keyStringOrEnvelope(keyBytes)
	rawType, err := drv.Client().Type(runCtx, req.Key).Result()
	if err != nil {
		if errors.Is(err, context.Canceled) || runCtx.Err() != nil {
			out.Cancelled = true
			out.Messages = append(out.Messages, makeMsg("warn", i18n.TLocale(loc, "redisql.exec_cancelled"), nil))
		} else {
			out.Messages = append(out.Messages, makeMsg("error", err.Error(), nil))
		}
		out.DurationMs = time.Since(start).Milliseconds()
		return ViewKeyResult{
			NativeCommand: "TYPE " + FormatRedisCliArg(keyBytes),
			KeyType:       "none",
			Outcome:       out,
		}
	}

	normType := strings.ToLower(strings.TrimSpace(rawType))
	if normType == "" {
		normType = "none"
	}
	nativeCmd := NativeReadCommandForType(keyBytes, normType, pageSize)

	var rs *executor.ResultSet
	var msgText string
	switch {
	case normType == "none":
		rs = emptyKeyResultSet(drv, nativeCmd, 0, displayKey, "none", start)
		rs.RedisKey = &executor.RedisKeyMeta{
			Key:  displayKey,
			Type: "none",
			Slot: sharding.CRC16Slot(req.Key),
		}
		msgText = i18n.TLocale(loc, "redisql.view_key_not_found", displayKey)
	case nativeCmd.Name == "TYPE":
		rs = exoticTypeResultSet(runCtx, drv, keyBytes, rawType, 1, 0, start)
		msgText = i18n.TLocale(loc, "redisql.cmd_ok", "TYPE", 1, rs.DurationMs)
	default:
		rs, msgText, err = executeOneCommand(runCtx, drv, nativeCmd, 0, pageSize, loc)
		if err != nil {
			if errors.Is(err, context.Canceled) || runCtx.Err() != nil {
				out.Cancelled = true
				out.Messages = append(out.Messages, makeMsg("warn", i18n.TLocale(loc, "redisql.exec_cancelled"), nil))
			} else {
				out.Messages = append(out.Messages, makeMsg("error", err.Error(), nil))
			}
			out.DurationMs = time.Since(start).Milliseconds()
			return ViewKeyResult{
				NativeCommand: nativeCmd.RawText,
				KeyType:       normType,
				Outcome:       out,
			}
		}
	}

	if rs != nil {
		out.ResultSets = append(out.ResultSets, *rs)
		out.RowsTotal += len(rs.Rows)
	}
	if msgText != "" {
		out.Messages = append(out.Messages, makeMsg("ok", msgText, nil))
	}
	if st != nil && req.AuditReadOnly {
		audit.Record(context.Background(), st, audit.Entry{
			ClientAddr: clientAddr,
			ConnID:     drv.Profile().ID,
			Env:        string(drv.Profile().Env),
			Action:     "redis:" + strings.ToLower(nativeCmd.Name),
			Risk:       "read",
			Statement:  audit.RedactSecrets(nativeCmd.RawText),
			Result:     "ok",
			DurationMs: time.Since(start).Milliseconds(),
		})
	}
	out.DurationMs = time.Since(start).Milliseconds()
	return ViewKeyResult{
		NativeCommand: nativeCmd.RawText,
		KeyType:       normType,
		Outcome:       out,
	}
}

// RunScript parses, guards, and executes one or more Redis commands with audit logging.
func RunScript(
	parentCtx context.Context,
	drv *driver.RedisDriver,
	reg *executor.ActiveQueryRegistry,
	st *store.Store,
	clientAddr string,
	req RunRequest,
) executor.ExecOutcome {
	start := time.Now()
	loc := i18n.FromContext(parentCtx)
	out := executor.ExecOutcome{
		ResultSets: []executor.ResultSet{},
		Messages:   []executor.Message{},
	}

	cmds, err := ParseScriptWithLocale(req.Script, loc)
	if err != nil {
		out.Messages = append(out.Messages, makeMsg("error", err.Error(), nil))
		out.DurationMs = time.Since(start).Milliseconds()
		return out
	}
	if len(cmds) == 0 {
		out.Messages = append(out.Messages, makeMsg("info", i18n.TLocale(loc, "redisql.no_commands"), nil))
		out.DurationMs = time.Since(start).Milliseconds()
		return out
	}

	for _, cmd := range cmds {
		if verr := ValidateCommandWithLocale(cmd, drv.Profile(), loc); verr != nil {
			if st != nil {
				audit.Record(context.Background(), st, audit.Entry{
					ClientAddr: clientAddr,
					ConnID:     drv.Profile().ID,
					Env:        string(drv.Profile().Env),
					Action:     "redis:exec",
					Risk:       "high",
					Statement:  audit.RedactSecrets(cmd.RawText),
					Result:     "rejected",
					Error:      verr.Error(),
				})
			}
			ln := cmd.Line
			m := makeMsg("error", verr.Error(), &ln)
			m.Rejected = true
			out.Messages = append(out.Messages, m)
			out.DurationMs = time.Since(start).Milliseconds()
			return out
		}
	}

	timeout := 30 * time.Second
	if drv.Profile().ReadOnly {
		timeout = 10 * time.Second
	}
	runCtx, cancel := context.WithTimeout(parentCtx, timeout)
	defer cancel()

	if strings.TrimSpace(req.RunID) != "" && reg != nil {
		reg.Register(req.RunID, cancel)
		defer reg.Unregister(req.RunID)
	}

	pageSize := req.Limit
	if pageSize <= 0 {
		pageSize = 200
	}
	if pageSize > 5000 {
		pageSize = 5000
	}

	for idx, cmd := range cmds {
		if runCtx.Err() != nil {
			out.Cancelled = true
			out.Messages = append(out.Messages, makeMsg("warn", i18n.TLocale(loc, "redisql.exec_cancelled"), &cmd.Line))
			break
		}
		if gerr := PreflightLargeCollection(runCtx, drv.Client(), cmd, loc); gerr != nil {
			ln := cmd.Line
			m := makeMsg("error", gerr.Error(), &ln)
			m.Rejected = true
			out.Messages = append(out.Messages, m)
			break
		}

		t0 := time.Now()
		rs, msgText, err := executeOneCommand(runCtx, drv, cmd, idx, pageSize, loc)
		if err != nil {
			if errors.Is(err, context.Canceled) || runCtx.Err() != nil {
				out.Cancelled = true
				out.Messages = append(out.Messages, makeMsg("warn", i18n.TLocale(loc, "redisql.exec_cancelled"), &cmd.Line))
				break
			}
			ln := cmd.Line
			m := makeMsg("error", err.Error(), &ln)
			if len(cmd.Args) >= 1 && strings.Contains(strings.ToUpper(err.Error()), "WRONGTYPE") {
				if actualType, terr := drv.Client().Type(runCtx, string(cmd.Args[0])).Result(); terr == nil {
					normActual := strings.ToLower(strings.TrimSpace(actualType))
					if normActual != "" && normActual != "none" {
						sug := NativeReadCommandForType(cmd.Args[0], normActual, pageSize)
						m.Code = "WRONGTYPE:" + normActual
						m.Suggestion = sug.RawText
					}
				}
			}
			out.Messages = append(out.Messages, m)
			if st != nil && !isReadOnlyCommandAllowed(cmd.Name, cmd.Args) {
				audit.Record(context.Background(), st, audit.Entry{
					ClientAddr: clientAddr,
					ConnID:     drv.Profile().ID,
					Env:        string(drv.Profile().Env),
					Action:     "redis:" + strings.ToLower(cmd.Name),
					Risk:       "high",
					Statement:  audit.RedactSecrets(cmd.RawText),
					Result:     "error",
					Error:      err.Error(),
					DurationMs: time.Since(t0).Milliseconds(),
				})
			}
			break
		}

		if rs != nil {
			out.ResultSets = append(out.ResultSets, *rs)
			out.RowsTotal += len(rs.Rows)
		}
		if msgText != "" {
			out.Messages = append(out.Messages, makeMsg("ok", msgText, &cmd.Line))
		}
		if st != nil && (!isReadOnlyCommandAllowed(cmd.Name, cmd.Args) || req.AuditReadOnly) {
			risk := "read"
			if !isReadOnlyCommandAllowed(cmd.Name, cmd.Args) {
				risk = "high"
			}
			audit.Record(context.Background(), st, audit.Entry{
				ClientAddr: clientAddr,
				ConnID:     drv.Profile().ID,
				Env:        string(drv.Profile().Env),
				Action:     "redis:" + strings.ToLower(cmd.Name),
				Risk:       risk,
				Statement:  audit.RedactSecrets(cmd.RawText),
				Result:     "ok",
				DurationMs: time.Since(t0).Milliseconds(),
			})
		}
	}

	out.DurationMs = time.Since(start).Milliseconds()
	return out
}

func executeOneCommand(ctx context.Context, drv *driver.RedisDriver, cmd RedisCommand, stmtIdx, pageSize int, loc i18n.Locale) (*executor.ResultSet, string, error) {
	t0 := time.Now()
	client := drv.Client()

	switch cmd.Name {
	case "SCAN":
		return execScanCommand(ctx, drv, cmd, stmtIdx, pageSize, loc, t0)
	case "VIEW":
		return execViewCommand(ctx, drv, cmd, stmtIdx, pageSize, loc, t0)
	case "GET":
		if len(cmd.Args) < 1 {
			return execGenericCommand(ctx, drv, cmd, stmtIdx, loc, t0)
		}
		key := string(cmd.Args[0])
		raw, err := client.Get(ctx, key).Bytes()
		if err == redis.Nil {
			displayKey, _ := keyStringOrEnvelope(cmd.Args[0])
			rs := emptyKeyResultSet(drv, cmd, stmtIdx, displayKey, "none", t0)
			meta := &executor.RedisKeyMeta{
				Key:    displayKey,
				Type:   "none",
				PTTLms: -2,
				Slot:   sharding.CRC16Slot(key),
			}
			if !utf8.Valid(cmd.Args[0]) || HasBinaryBytes(cmd.Args[0]) {
				meta.KeyBase64 = base64.StdEncoding.EncodeToString(cmd.Args[0])
			}
			rs.RedisKey = meta
			return rs, i18n.TLocale(loc, "redisql.cmd_ok", "GET", 0, time.Since(t0).Milliseconds()), nil
		}
		if err != nil {
			return nil, "", err
		}
		meta := probeRedisKeyMeta(ctx, client, cmd.Args[0], "string", int64(len(raw)))
		_, keyCell := keyStringOrEnvelope(cmd.Args[0])
		rs := &executor.ResultSet{
			ID:        fmt.Sprintf("rs-redis-%d-%d", stmtIdx, time.Now().UnixNano()),
			Title:     key,
			StmtIndex: stmtIdx,
			StmtLine:  cmd.Line,
			Columns: []driver.ResultColumn{
				{Name: "key", Type: "string", Kind: driver.CellString, PK: true},
				{Name: "value", Type: "string", Kind: driver.CellString},
				{Name: "pttl_ms", Type: "int64", Kind: driver.CellInt, Numeric: true},
				{Name: "bytes", Type: "int64", Kind: driver.CellInt, Numeric: true},
			},
			Rows: []map[string]any{{
				"key":     keyCell,
				"value":   BytesToCellValue(raw),
				"pttl_ms": meta.PTTLms,
				"bytes":   len(raw),
			}},
			Editable:    !drv.Profile().ReadOnly,
			SourceTable: key,
			PrimaryKeys: []string{"key"},
			UniqueKeys:  [][]string{},
			DurationMs:  time.Since(t0).Milliseconds(),
			RedisKey:    meta,
		}
		return rs, i18n.TLocale(loc, "redisql.cmd_ok", "GET", 1, rs.DurationMs), nil

	case "HSCAN", "HGETALL":
		return execHashCommand(ctx, drv, cmd, stmtIdx, pageSize, loc, t0)
	case "LRANGE":
		return execListCommand(ctx, drv, cmd, stmtIdx, pageSize, loc, t0)
	case "SSCAN", "SMEMBERS":
		return execSetCommand(ctx, drv, cmd, stmtIdx, pageSize, loc, t0)
	case "ZSCAN", "ZRANGE", "ZREVRANGE":
		return execZSetCommand(ctx, drv, cmd, stmtIdx, pageSize, loc, t0)
	case "XRANGE", "XREVRANGE":
		return execStreamCommand(ctx, drv, cmd, stmtIdx, pageSize, loc, t0)
	case "GEOPOS":
		return execGeoPosCommand(ctx, drv, cmd, stmtIdx, loc, t0)
	case "JSON.GET":
		return execJSONGetCommand(ctx, drv, cmd, stmtIdx, loc, t0)
	default:
		return execGenericCommand(ctx, drv, cmd, stmtIdx, loc, t0)
	}
}

func probeRedisKeyMeta(ctx context.Context, cli redis.Cmdable, keyBytes []byte, knownType string, knownLen int64) *executor.RedisKeyMeta {
	key := string(keyBytes)
	displayKey, _ := keyStringOrEnvelope(keyBytes)
	meta := &executor.RedisKeyMeta{
		Key:    displayKey,
		Type:   knownType,
		PTTLms: -1,
		Length: knownLen,
		Slot:   sharding.CRC16Slot(key),
	}
	if !utf8.Valid(keyBytes) || HasBinaryBytes(keyBytes) {
		meta.KeyBase64 = base64.StdEncoding.EncodeToString(keyBytes)
	}

	pipe := cli.Pipeline()
	var typeCmd *redis.StatusCmd
	if meta.Type == "" {
		typeCmd = pipe.Type(ctx, key)
	}
	pttlCmd := pipe.PTTL(ctx, key)
	encCmd := pipe.ObjectEncoding(ctx, key)
	memCmd := pipe.MemoryUsage(ctx, key, 0)
	var lenCmd *redis.IntCmd
	if knownLen < 0 {
		switch strings.ToLower(meta.Type) {
		case "string":
			lenCmd = pipe.StrLen(ctx, key)
		case "hash":
			lenCmd = pipe.HLen(ctx, key)
		case "list":
			lenCmd = pipe.LLen(ctx, key)
		case "set":
			lenCmd = pipe.SCard(ctx, key)
		case "zset":
			lenCmd = pipe.ZCard(ctx, key)
		case "stream":
			lenCmd = pipe.XLen(ctx, key)
		}
	}
	_, _ = pipe.Exec(ctx)

	if typeCmd != nil {
		if t, err := typeCmd.Result(); err == nil && t != "" {
			meta.Type = t
		}
	}
	if d, err := pttlCmd.Result(); err == nil {
		meta.PTTLms = driver.RedisPTTLToMillis(d)
	}
	if v, err := encCmd.Result(); err == nil {
		v = strings.TrimSpace(v)
		if v != "" && !strings.EqualFold(v, "OK") {
			meta.Encoding = v
		}
	}
	if v, err := memCmd.Result(); err == nil && v > 0 {
		meta.MemoryBytes = v
	}
	if lenCmd != nil {
		if n, err := lenCmd.Result(); err == nil && n >= 0 {
			meta.Length = n
		}
	}
	if meta.PTTLms == -2 {
		meta.Type = "none"
		meta.Encoding = ""
		meta.MemoryBytes = 0
		meta.Length = 0
		return meta
	}
	if meta.Length < 0 {
		meta.Length = 0
	}
	return meta
}

func exoticTypeResultSet(ctx context.Context, drv *driver.RedisDriver, keyBytes []byte, keyType string, line, stmtIdx int, t0 time.Time) *executor.ResultSet {
	displayKey, keyCell := keyStringOrEnvelope(keyBytes)
	meta := probeRedisKeyMeta(ctx, drv.Client(), keyBytes, keyType, -1)
	return &executor.ResultSet{
		ID:        fmt.Sprintf("rs-redis-%d-%d", stmtIdx, time.Now().UnixNano()),
		Title:     displayKey,
		StmtIndex: stmtIdx,
		StmtLine:  line,
		Columns: []driver.ResultColumn{
			{Name: "key", Type: "string", Kind: driver.CellString, PK: true},
			{Name: "type", Type: "string", Kind: driver.CellString},
			{Name: "pttl_ms", Type: "int64", Kind: driver.CellInt, Numeric: true},
			{Name: "encoding", Type: "string", Kind: driver.CellString},
		},
		Rows: []map[string]any{{
			"key":      keyCell,
			"type":     keyType,
			"pttl_ms":  meta.PTTLms,
			"encoding": meta.Encoding,
		}},
		SourceTable: displayKey,
		PrimaryKeys: []string{"key"},
		UniqueKeys:  [][]string{},
		DurationMs:  time.Since(t0).Milliseconds(),
		RedisKey:    meta,
	}
}

func execViewCommand(ctx context.Context, drv *driver.RedisDriver, cmd RedisCommand, stmtIdx, pageSize int, loc i18n.Locale, t0 time.Time) (*executor.ResultSet, string, error) {
	if len(cmd.Args) < 1 || len(cmd.Args[0]) == 0 {
		return nil, "", fmt.Errorf("%s", i18n.TLocale(loc, "redisql.view_missing_key"))
	}
	keyBytes := cmd.Args[0]
	key := string(keyBytes)
	displayKey, _ := keyStringOrEnvelope(keyBytes)
	keyType, err := drv.Client().Type(ctx, key).Result()
	if err != nil {
		return nil, "", err
	}
	normType := strings.ToLower(strings.TrimSpace(keyType))
	if normType == "" || normType == "none" {
		rs := emptyKeyResultSet(drv, cmd, stmtIdx, displayKey, "none", t0)
		rs.RedisKey = &executor.RedisKeyMeta{
			Key:  displayKey,
			Type: "none",
			Slot: sharding.CRC16Slot(key),
		}
		return rs, i18n.TLocale(loc, "redisql.view_key_not_found", displayKey), nil
	}
	sub := NativeReadCommandForType(keyBytes, normType, pageSize)
	sub.Line = cmd.Line
	if sub.Name == "TYPE" {
		rs := exoticTypeResultSet(ctx, drv, keyBytes, keyType, cmd.Line, stmtIdx, t0)
		return rs, i18n.TLocale(loc, "redisql.cmd_ok", "VIEW", 1, rs.DurationMs), nil
	}
	return executeOneCommand(ctx, drv, sub, stmtIdx, pageSize, loc)
}

func emptyKeyResultSet(drv *driver.RedisDriver, cmd RedisCommand, stmtIdx int, key, rtype string, t0 time.Time) *executor.ResultSet {
	return &executor.ResultSet{
		ID:          fmt.Sprintf("rs-redis-%d-%d", stmtIdx, time.Now().UnixNano()),
		Title:       key,
		StmtIndex:   stmtIdx,
		StmtLine:    cmd.Line,
		Columns:     []driver.ResultColumn{{Name: "key", Type: rtype, Kind: driver.CellString, PK: true}},
		Rows:        []map[string]any{},
		SourceTable: key,
		PrimaryKeys: []string{"key"},
		UniqueKeys:  [][]string{},
		DurationMs:  time.Since(t0).Milliseconds(),
	}
}

func execScanCommand(ctx context.Context, drv *driver.RedisDriver, cmd RedisCommand, stmtIdx, pageSize int, loc i18n.Locale, t0 time.Time) (*executor.ResultSet, string, error) {
	var initCursor uint64
	pattern := "*"
	count := int64(pageSize)
	if len(cmd.Args) > 0 {
		if c, err := strconv.ParseUint(strings.TrimSpace(string(cmd.Args[0])), 10, 64); err == nil {
			initCursor = c
		}
	}
	for i := 1; i+1 < len(cmd.Args); i += 2 {
		opt := strings.ToUpper(string(cmd.Args[i]))
		switch opt {
		case "MATCH":
			pattern = string(cmd.Args[i+1])
		case "COUNT":
			if n, err := strconv.ParseInt(string(cmd.Args[i+1]), 10, 64); err == nil && n > 0 {
				count = n
			}
		}
	}
	if count > 1000 {
		count = 1000
	}

	keys, shards, hasMore, err := runAdaptiveScanPage(ctx, drv.Client(), []ShardCursor{{Cursor: strconv.FormatUint(initCursor, 10)}}, pattern, count)
	if err != nil {
		return nil, "", err
	}
	rows := enrichKeysWithPipeline(ctx, drv.Client(), keys)
	curBytes, _ := json.Marshal(redisCursorState{
		Op:      "SCAN",
		Pattern: pattern,
		Count:   count,
		Shards:  shards,
	})
	var cursorPtr *executor.KeysetCursor
	if hasMore {
		cursorPtr = &executor.KeysetCursor{
			ConnID:      drv.Profile().ID,
			Schema:      drv.Profile().Database,
			Table:       pattern,
			BaseSQL:     cmd.RawText,
			PageSize:    int(count),
			RedisCursor: string(curBytes),
		}
	}
	rs := &executor.ResultSet{
		ID:        fmt.Sprintf("rs-redis-%d-%d", stmtIdx, time.Now().UnixNano()),
		Title:     "SCAN " + pattern,
		StmtIndex: stmtIdx,
		StmtLine:  cmd.Line,
		Columns: []driver.ResultColumn{
			{Name: "key", Type: "string", Kind: driver.CellString, PK: true},
			{Name: "type", Type: "string", Kind: driver.CellString},
			{Name: "pttl_ms", Type: "int64", Kind: driver.CellInt, Numeric: true},
			{Name: "slot", Type: "int", Kind: driver.CellInt, Numeric: true},
		},
		Rows:        rows,
		HasMore:     hasMore,
		PrimaryKeys: []string{"key"},
		UniqueKeys:  [][]string{},
		DurationMs:  time.Since(t0).Milliseconds(),
		Cursor:      cursorPtr,
	}
	return rs, i18n.TLocale(loc, "redisql.scan_ok", len(rows), rs.DurationMs), nil
}

func runAdaptiveScanPage(ctx context.Context, client redis.UniversalClient, curShards []ShardCursor, pattern string, count int64) ([]string, []ShardCursor, bool, error) {
	pat := strings.TrimSpace(pattern)
	if pat == "" || pat == "*" {
		return runClusterOrSingleScan(ctx, client, curShards, pattern, count)
	}
	targetMin := min(max(int(count), 1), 50)
	const maxRounds = 80
	const maxWait = 2 * time.Second
	started := time.Now()

	seen := make(map[string]bool, targetMin)
	allKeys := make([]string, 0, targetMin)
	shards := curShards

	for round := 0; round < maxRounds; round++ {
		if round > 0 && (ctx.Err() != nil || time.Since(started) >= maxWait) {
			return allKeys, shards, true, nil
		}
		batch, nextShards, more, err := runClusterOrSingleScan(ctx, client, shards, pattern, count)
		if err != nil {
			if round > 0 && len(allKeys) > 0 && (errors.Is(err, context.Canceled) || ctx.Err() != nil) {
				return allKeys, shards, true, nil
			}
			return nil, nil, false, err
		}
		shards = nextShards
		for _, k := range batch {
			if !seen[k] {
				seen[k] = true
				allKeys = append(allKeys, k)
			}
		}
		if !more || len(allKeys) >= targetMin {
			return allKeys, shards, more, nil
		}
	}
	return allKeys, shards, true, nil
}

func runClusterOrSingleScan(ctx context.Context, client redis.UniversalClient, curShards []ShardCursor, pattern string, count int64) (keys []string, nextShards []ShardCursor, hasMore bool, err error) {
	if cc, ok := client.(*redis.ClusterClient); ok {
		curMap := map[string]string{}
		for _, sc := range curShards {
			if sc.NodeAddr != "" {
				curMap[sc.NodeAddr] = sc.Cursor
			}
		}
		var masterClients []*redis.Client
		_ = cc.ForEachMaster(ctx, func(_ context.Context, mc *redis.Client) error {
			masterClients = append(masterClients, mc)
			return nil
		})
		sort.Slice(masterClients, func(i, j int) bool {
			return masterClients[i].Options().Addr < masterClients[j].Options().Addr
		})
		seen := map[string]bool{}
		perNode := max(50, count/max(1, int64(len(masterClients))))
		for _, mc := range masterClients {
			addr := mc.Options().Addr
			cStr, exists := curMap[addr]
			var cVal uint64
			if exists {
				if cStr == "0" {
					nextShards = append(nextShards, ShardCursor{NodeAddr: addr, Cursor: "0"})
					continue
				}
				cVal, _ = strconv.ParseUint(cStr, 10, 64)
			}
			batch, next, serr := mc.Scan(ctx, cVal, pattern, perNode).Result()
			if serr != nil {
				return nil, nil, false, serr
			}
			for _, k := range batch {
				if !seen[k] {
					seen[k] = true
					keys = append(keys, k)
				}
			}
			nextStr := strconv.FormatUint(next, 10)
			if next != 0 {
				hasMore = true
			}
			nextShards = append(nextShards, ShardCursor{NodeAddr: addr, Cursor: nextStr})
		}
		return keys, nextShards, hasMore, nil
	}

	var cVal uint64
	if len(curShards) > 0 && curShards[0].Cursor != "" {
		cVal, _ = strconv.ParseUint(curShards[0].Cursor, 10, 64)
	}
	batch, next, serr := client.Scan(ctx, cVal, pattern, count).Result()
	if serr != nil {
		return nil, nil, false, serr
	}
	nextStr := strconv.FormatUint(next, 10)
	return batch, []ShardCursor{{NodeAddr: "default", Cursor: nextStr}}, next != 0, nil
}

func enrichKeysWithPipeline(ctx context.Context, client redis.UniversalClient, keys []string) []map[string]any {
	if len(keys) == 0 {
		return []map[string]any{}
	}
	pipe := client.Pipeline()
	typeCmds := make([]*redis.StatusCmd, len(keys))
	ttlCmds := make([]*redis.DurationCmd, len(keys))
	for i, k := range keys {
		typeCmds[i] = pipe.Type(ctx, k)
		ttlCmds[i] = pipe.PTTL(ctx, k)
	}
	_, _ = pipe.Exec(ctx)

	rows := make([]map[string]any, len(keys))
	for i, k := range keys {
		tVal := "unknown"
		if s, err := typeCmds[i].Result(); err == nil && s != "" {
			tVal = s
		}
		var ttlMs int64 = -1
		if d, err := ttlCmds[i].Result(); err == nil {
			ttlMs = driver.RedisPTTLToMillis(d)
		}
		_, keyCell := keyStringOrEnvelope([]byte(k))
		rows[i] = map[string]any{
			"key":     keyCell,
			"type":    tVal,
			"pttl_ms": ttlMs,
			"slot":    int(sharding.CRC16Slot(k)),
		}
	}
	return rows
}

func execHashCommand(ctx context.Context, drv *driver.RedisDriver, cmd RedisCommand, stmtIdx, pageSize int, loc i18n.Locale, t0 time.Time) (*executor.ResultSet, string, error) {
	if len(cmd.Args) < 1 {
		return execGenericCommand(ctx, drv, cmd, stmtIdx, loc, t0)
	}
	key := string(cmd.Args[0])
	var cursor uint64
	pattern := "*"
	count := int64(pageSize)
	if cmd.Name == "HSCAN" {
		if len(cmd.Args) > 1 {
			cursor, _ = strconv.ParseUint(string(cmd.Args[1]), 10, 64)
		}
		for i := 2; i+1 < len(cmd.Args); i += 2 {
			switch strings.ToUpper(string(cmd.Args[i])) {
			case "MATCH":
				pattern = string(cmd.Args[i+1])
			case "COUNT":
				if n, err := strconv.ParseInt(string(cmd.Args[i+1]), 10, 64); err == nil && n > 0 {
					count = n
				}
			}
		}
		flat, next, err := drv.Client().HScan(ctx, key, cursor, pattern, count).Result()
		if err != nil {
			return nil, "", err
		}
		rows := buildHashRowsFromPairs(flat)
		var curPtr *executor.KeysetCursor
		if next != 0 {
			cb, _ := json.Marshal(redisCursorState{
				Op: "HSCAN", Key: key, Pattern: pattern, Count: count,
				Shards: []ShardCursor{{NodeAddr: "default", Cursor: strconv.FormatUint(next, 10)}},
			})
			curPtr = &executor.KeysetCursor{ConnID: drv.Profile().ID, Schema: drv.Profile().Database, Table: key, BaseSQL: cmd.RawText, PageSize: int(count), RedisCursor: string(cb)}
		}
		rs, msg, err := buildHashResultSet(cmd, stmtIdx, key, rows, next != 0, curPtr, !drv.Profile().ReadOnly, t0, loc)
		if rs != nil {
			rs.RedisKey = probeRedisKeyMeta(ctx, drv.Client(), cmd.Args[0], "hash", -1)
		}
		return rs, msg, err
	}

	m, err := drv.Client().HGetAll(ctx, key).Result()
	if err != nil {
		return nil, "", err
	}
	keys := make([]string, 0, len(m))
	for fk := range m {
		keys = append(keys, fk)
	}
	sort.Strings(keys)
	rows := make([]map[string]any, 0, len(keys))
	for _, fk := range keys {
		v := m[fk]
		_, fCell := keyStringOrEnvelope([]byte(fk))
		rows = append(rows, map[string]any{"field": fCell, "value": BytesToCellValue([]byte(v)), "bytes": len(v)})
	}
	rs, msg, err := buildHashResultSet(cmd, stmtIdx, key, rows, false, nil, !drv.Profile().ReadOnly, t0, loc)
	if rs != nil {
		rs.RedisKey = probeRedisKeyMeta(ctx, drv.Client(), cmd.Args[0], "hash", int64(len(rows)))
	}
	return rs, msg, err
}

func buildHashRowsFromPairs(flat []string) []map[string]any {
	rows := make([]map[string]any, 0, len(flat)/2)
	for i := 0; i+1 < len(flat); i += 2 {
		f := flat[i]
		v := flat[i+1]
		_, fCell := keyStringOrEnvelope([]byte(f))
		rows = append(rows, map[string]any{
			"field": fCell,
			"value": BytesToCellValue([]byte(v)),
			"bytes": len(v),
		})
	}
	return rows
}

func buildHashResultSet(cmd RedisCommand, stmtIdx int, key string, rows []map[string]any, hasMore bool, cur *executor.KeysetCursor, editable bool, t0 time.Time, loc i18n.Locale) (*executor.ResultSet, string, error) {
	rs := &executor.ResultSet{
		ID:        fmt.Sprintf("rs-redis-%d-%d", stmtIdx, time.Now().UnixNano()),
		Title:     key + " (hash)",
		StmtIndex: stmtIdx,
		StmtLine:  cmd.Line,
		Columns: []driver.ResultColumn{
			{Name: "field", Type: "string", Kind: driver.CellString, PK: true},
			{Name: "value", Type: "string", Kind: driver.CellString},
			{Name: "bytes", Type: "int", Kind: driver.CellInt, Numeric: true},
		},
		Rows:        rows,
		HasMore:     hasMore,
		Editable:    editable,
		SourceTable: key,
		PrimaryKeys: []string{"field"},
		UniqueKeys:  [][]string{},
		DurationMs:  time.Since(t0).Milliseconds(),
		Cursor:      cur,
	}
	return rs, i18n.TLocale(loc, "redisql.cmd_ok", cmd.Name, len(rows), rs.DurationMs), nil
}

func execListCommand(ctx context.Context, drv *driver.RedisDriver, cmd RedisCommand, stmtIdx, pageSize int, loc i18n.Locale, t0 time.Time) (*executor.ResultSet, string, error) {
	if len(cmd.Args) < 3 {
		return execGenericCommand(ctx, drv, cmd, stmtIdx, loc, t0)
	}
	key := string(cmd.Args[0])
	startIdx, err1 := strconv.ParseInt(string(cmd.Args[1]), 10, 64)
	stopIdx, err2 := strconv.ParseInt(string(cmd.Args[2]), 10, 64)
	if err1 != nil || err2 != nil {
		return execGenericCommand(ctx, drv, cmd, stmtIdx, loc, t0)
	}
	if stopIdx < 0 || stopIdx-startIdx+1 > int64(pageSize) {
		stopIdx = startIdx + int64(pageSize) - 1
	}
	vals, err := drv.Client().LRange(ctx, key, startIdx, stopIdx).Result()
	if err != nil {
		return nil, "", err
	}
	rows := make([]map[string]any, len(vals))
	for i, v := range vals {
		rows[i] = map[string]any{
			"index": startIdx + int64(i),
			"value": BytesToCellValue([]byte(v)),
			"bytes": len(v),
		}
	}
	hasMore := len(vals) >= pageSize
	var curPtr *executor.KeysetCursor
	if hasMore {
		cb, _ := json.Marshal(redisCursorState{Op: "LRANGE", Key: key, Offset: startIdx + int64(len(vals)), Count: int64(pageSize)})
		curPtr = &executor.KeysetCursor{ConnID: drv.Profile().ID, Schema: drv.Profile().Database, Table: key, BaseSQL: cmd.RawText, PageSize: pageSize, RedisCursor: string(cb)}
	}
	rs := &executor.ResultSet{
		ID:        fmt.Sprintf("rs-redis-%d-%d", stmtIdx, time.Now().UnixNano()),
		Title:     key + " (list)",
		StmtIndex: stmtIdx,
		StmtLine:  cmd.Line,
		Columns: []driver.ResultColumn{
			{Name: "index", Type: "int64", Kind: driver.CellInt, Numeric: true, PK: true},
			{Name: "value", Type: "string", Kind: driver.CellString},
			{Name: "bytes", Type: "int", Kind: driver.CellInt, Numeric: true},
		},
		Rows:        rows,
		HasMore:     hasMore,
		Editable:    !drv.Profile().ReadOnly,
		SourceTable: key,
		PrimaryKeys: []string{"index"},
		UniqueKeys:  [][]string{},
		DurationMs:  time.Since(t0).Milliseconds(),
		Cursor:      curPtr,
		RedisKey:    probeRedisKeyMeta(ctx, drv.Client(), cmd.Args[0], "list", -1),
	}
	return rs, i18n.TLocale(loc, "redisql.cmd_ok", cmd.Name, len(rows), rs.DurationMs), nil
}

func execSetCommand(ctx context.Context, drv *driver.RedisDriver, cmd RedisCommand, stmtIdx, pageSize int, loc i18n.Locale, t0 time.Time) (*executor.ResultSet, string, error) {
	if len(cmd.Args) < 1 {
		return execGenericCommand(ctx, drv, cmd, stmtIdx, loc, t0)
	}
	key := string(cmd.Args[0])
	var rows []map[string]any
	var curPtr *executor.KeysetCursor
	var hasMore bool

	if cmd.Name == "SSCAN" {
		var cursor uint64
		pattern := "*"
		count := int64(pageSize)
		if len(cmd.Args) > 1 {
			cursor, _ = strconv.ParseUint(string(cmd.Args[1]), 10, 64)
		}
		for i := 2; i+1 < len(cmd.Args); i += 2 {
			switch strings.ToUpper(string(cmd.Args[i])) {
			case "MATCH":
				pattern = string(cmd.Args[i+1])
			case "COUNT":
				if n, err := strconv.ParseInt(string(cmd.Args[i+1]), 10, 64); err == nil && n > 0 {
					count = n
				}
			}
		}
		vals, next, err := drv.Client().SScan(ctx, key, cursor, pattern, count).Result()
		if err != nil {
			return nil, "", err
		}
		for _, m := range vals {
			rows = append(rows, map[string]any{"member": BytesToCellValue([]byte(m)), "bytes": len(m)})
		}
		hasMore = next != 0
		if hasMore {
			cb, _ := json.Marshal(redisCursorState{Op: "SSCAN", Key: key, Pattern: pattern, Count: count, Shards: []ShardCursor{{NodeAddr: "default", Cursor: strconv.FormatUint(next, 10)}}})
			curPtr = &executor.KeysetCursor{ConnID: drv.Profile().ID, Schema: drv.Profile().Database, Table: key, BaseSQL: cmd.RawText, PageSize: int(count), RedisCursor: string(cb)}
		}
	} else {
		vals, err := drv.Client().SMembers(ctx, key).Result()
		if err != nil {
			return nil, "", err
		}
		sort.Strings(vals)
		for _, m := range vals {
			rows = append(rows, map[string]any{"member": BytesToCellValue([]byte(m)), "bytes": len(m)})
		}
	}
	if rows == nil {
		rows = []map[string]any{}
	}
	rs := &executor.ResultSet{
		ID:        fmt.Sprintf("rs-redis-%d-%d", stmtIdx, time.Now().UnixNano()),
		Title:     key + " (set)",
		StmtIndex: stmtIdx,
		StmtLine:  cmd.Line,
		Columns: []driver.ResultColumn{
			{Name: "member", Type: "string", Kind: driver.CellString, PK: true},
			{Name: "bytes", Type: "int", Kind: driver.CellInt, Numeric: true},
		},
		Rows:        rows,
		HasMore:     hasMore,
		Editable:    !drv.Profile().ReadOnly,
		SourceTable: key,
		PrimaryKeys: []string{"member"},
		UniqueKeys:  [][]string{},
		DurationMs:  time.Since(t0).Milliseconds(),
		Cursor:      curPtr,
		RedisKey:    probeRedisKeyMeta(ctx, drv.Client(), cmd.Args[0], "set", -1),
	}
	return rs, i18n.TLocale(loc, "redisql.cmd_ok", cmd.Name, len(rows), rs.DurationMs), nil
}

func execZSetCommand(ctx context.Context, drv *driver.RedisDriver, cmd RedisCommand, stmtIdx, pageSize int, loc i18n.Locale, t0 time.Time) (*executor.ResultSet, string, error) {
	if len(cmd.Args) < 1 {
		return execGenericCommand(ctx, drv, cmd, stmtIdx, loc, t0)
	}
	key := string(cmd.Args[0])
	var rows []map[string]any
	var curPtr *executor.KeysetCursor
	var hasMore bool

	if cmd.Name == "ZSCAN" {
		var cursor uint64
		pattern := "*"
		count := int64(pageSize)
		if len(cmd.Args) > 1 {
			cursor, _ = strconv.ParseUint(string(cmd.Args[1]), 10, 64)
		}
		for i := 2; i+1 < len(cmd.Args); i += 2 {
			switch strings.ToUpper(string(cmd.Args[i])) {
			case "MATCH":
				pattern = string(cmd.Args[i+1])
			case "COUNT":
				if n, err := strconv.ParseInt(string(cmd.Args[i+1]), 10, 64); err == nil && n > 0 {
					count = n
				}
			}
		}
		flat, next, err := drv.Client().ZScan(ctx, key, cursor, pattern, count).Result()
		if err != nil {
			return nil, "", err
		}
		for i := 0; i+1 < len(flat); i += 2 {
			sc, _ := strconv.ParseFloat(flat[i+1], 64)
			rows = append(rows, map[string]any{
				"rank":   i / 2,
				"member": BytesToCellValue([]byte(flat[i])),
				"score":  sc,
			})
		}
		hasMore = next != 0
		if hasMore {
			cb, _ := json.Marshal(redisCursorState{Op: "ZSCAN", Key: key, Pattern: pattern, Count: count, Offset: int64(len(rows)), Shards: []ShardCursor{{NodeAddr: "default", Cursor: strconv.FormatUint(next, 10)}}})
			curPtr = &executor.KeysetCursor{ConnID: drv.Profile().ID, Schema: drv.Profile().Database, Table: key, BaseSQL: cmd.RawText, PageSize: int(count), RedisCursor: string(cb)}
		}
	} else {
		startIdx := int64(0)
		stopIdx := int64(pageSize - 1)
		if len(cmd.Args) >= 3 {
			if s, err := strconv.ParseInt(string(cmd.Args[1]), 10, 64); err == nil {
				startIdx = s
			}
			if e, err := strconv.ParseInt(string(cmd.Args[2]), 10, 64); err == nil {
				stopIdx = e
			}
		}
		var zs []redis.Z
		var err error
		if cmd.Name == "ZREVRANGE" {
			zs, err = drv.Client().ZRevRangeWithScores(ctx, key, startIdx, stopIdx).Result()
		} else {
			zs, err = drv.Client().ZRangeWithScores(ctx, key, startIdx, stopIdx).Result()
		}
		if err != nil {
			return nil, "", err
		}
		for i, z := range zs {
			mStr := fmt.Sprint(z.Member)
			rows = append(rows, map[string]any{
				"rank":   startIdx + int64(i),
				"member": BytesToCellValue([]byte(mStr)),
				"score":  z.Score,
			})
		}
	}
	if rows == nil {
		rows = []map[string]any{}
	}
	rs := &executor.ResultSet{
		ID:        fmt.Sprintf("rs-redis-%d-%d", stmtIdx, time.Now().UnixNano()),
		Title:     key + " (zset)",
		StmtIndex: stmtIdx,
		StmtLine:  cmd.Line,
		Columns: []driver.ResultColumn{
			{Name: "rank", Type: "int", Kind: driver.CellInt, Numeric: true},
			{Name: "member", Type: "string", Kind: driver.CellString, PK: true},
			{Name: "score", Type: "double", Kind: driver.CellFloat, Numeric: true},
		},
		Rows:        rows,
		HasMore:     hasMore,
		Editable:    !drv.Profile().ReadOnly,
		SourceTable: key,
		PrimaryKeys: []string{"member"},
		UniqueKeys:  [][]string{},
		DurationMs:  time.Since(t0).Milliseconds(),
		Cursor:      curPtr,
		RedisKey:    probeRedisKeyMeta(ctx, drv.Client(), cmd.Args[0], "zset", -1),
	}
	return rs, i18n.TLocale(loc, "redisql.cmd_ok", cmd.Name, len(rows), rs.DurationMs), nil
}

func execStreamCommand(ctx context.Context, drv *driver.RedisDriver, cmd RedisCommand, stmtIdx, pageSize int, loc i18n.Locale, t0 time.Time) (*executor.ResultSet, string, error) {
	if len(cmd.Args) < 3 {
		return execGenericCommand(ctx, drv, cmd, stmtIdx, loc, t0)
	}
	key := string(cmd.Args[0])
	startID := string(cmd.Args[1])
	stopID := string(cmd.Args[2])
	count := int64(pageSize)
	for i := 3; i+1 < len(cmd.Args); i += 2 {
		if strings.EqualFold(string(cmd.Args[i]), "COUNT") {
			if n, err := strconv.ParseInt(string(cmd.Args[i+1]), 10, 64); err == nil && n > 0 {
				count = n
			}
		}
	}
	var msgs []redis.XMessage
	var err error
	if cmd.Name == "XREVRANGE" {
		msgs, err = drv.Client().XRevRangeN(ctx, key, startID, stopID, count).Result()
	} else {
		msgs, err = drv.Client().XRangeN(ctx, key, startID, stopID, count).Result()
	}
	if err != nil {
		return nil, "", err
	}

	fieldSet := map[string]bool{}
	var fieldOrder []string
	rows := make([]map[string]any, len(msgs))
	for i, m := range msgs {
		row := map[string]any{"id": m.ID}
		for fk, fv := range m.Values {
			if !fieldSet[fk] && len(fieldOrder) < 32 {
				fieldSet[fk] = true
				fieldOrder = append(fieldOrder, fk)
			}
			row[fk] = BytesToCellValue([]byte(fmt.Sprint(fv)))
		}
		rows[i] = row
	}
	sort.Strings(fieldOrder)
	cols := make([]driver.ResultColumn, 0, 1+len(fieldOrder))
	cols = append(cols, driver.ResultColumn{Name: "id", Type: "stream_id", Kind: driver.CellString, PK: true})
	for _, fn := range fieldOrder {
		cols = append(cols, driver.ResultColumn{Name: fn, Type: "string", Kind: driver.CellString})
	}

	hasMore := int64(len(msgs)) >= count && len(msgs) > 0
	var curPtr *executor.KeysetCursor
	if hasMore {
		cb, _ := json.Marshal(redisCursorState{Op: cmd.Name, Key: key, LastID: msgs[len(msgs)-1].ID, Count: count})
		curPtr = &executor.KeysetCursor{ConnID: drv.Profile().ID, Schema: drv.Profile().Database, Table: key, BaseSQL: cmd.RawText, PageSize: int(count), RedisCursor: string(cb)}
	}
	rs := &executor.ResultSet{
		ID:          fmt.Sprintf("rs-redis-%d-%d", stmtIdx, time.Now().UnixNano()),
		Title:       key + " (stream)",
		StmtIndex:   stmtIdx,
		StmtLine:    cmd.Line,
		Columns:     cols,
		Rows:        rows,
		HasMore:     hasMore,
		SourceTable: key,
		PrimaryKeys: []string{"id"},
		UniqueKeys:  [][]string{},
		DurationMs:  time.Since(t0).Milliseconds(),
		Cursor:      curPtr,
		RedisKey:    probeRedisKeyMeta(ctx, drv.Client(), cmd.Args[0], "stream", -1),
	}
	return rs, i18n.TLocale(loc, "redisql.cmd_ok", cmd.Name, len(rows), rs.DurationMs), nil
}

func execGeoPosCommand(ctx context.Context, drv *driver.RedisDriver, cmd RedisCommand, stmtIdx int, loc i18n.Locale, t0 time.Time) (*executor.ResultSet, string, error) {
	if len(cmd.Args) < 2 {
		return execGenericCommand(ctx, drv, cmd, stmtIdx, loc, t0)
	}
	key := string(cmd.Args[0])
	members := make([]string, len(cmd.Args)-1)
	for i := 1; i < len(cmd.Args); i++ {
		members[i-1] = string(cmd.Args[i])
	}
	positions, err := drv.Client().GeoPos(ctx, key, members...).Result()
	if err != nil {
		return nil, "", err
	}
	rows := make([]map[string]any, 0, len(members))
	for i, pos := range positions {
		if pos == nil {
			rows = append(rows, map[string]any{"member": members[i], "lon": nil, "lat": nil, "point": nil})
			continue
		}
		wkt := fmt.Sprintf("POINT(%g %g)", pos.Longitude, pos.Latitude)
		rows = append(rows, map[string]any{
			"member": members[i],
			"lon":    pos.Longitude,
			"lat":    pos.Latitude,
			"point":  driver.CellEnvelope{V: wkt, K: driver.CellGeometry, Raw: "POINT", M: map[string]any{"srid": 4326}},
		})
	}
	rs := &executor.ResultSet{
		ID:        fmt.Sprintf("rs-redis-%d-%d", stmtIdx, time.Now().UnixNano()),
		Title:     key + " (geo)",
		StmtIndex: stmtIdx,
		StmtLine:  cmd.Line,
		Columns: []driver.ResultColumn{
			{Name: "member", Type: "string", Kind: driver.CellString, PK: true},
			{Name: "lon", Type: "double", Kind: driver.CellFloat, Numeric: true},
			{Name: "lat", Type: "double", Kind: driver.CellFloat, Numeric: true},
			{Name: "point", Type: "geometry", Kind: driver.CellGeometry, SRID: 4326},
		},
		Rows:        rows,
		SourceTable: key,
		PrimaryKeys: []string{"member"},
		UniqueKeys:  [][]string{},
		DurationMs:  time.Since(t0).Milliseconds(),
	}
	return rs, i18n.TLocale(loc, "redisql.cmd_ok", "GEOPOS", len(rows), rs.DurationMs), nil
}

func execJSONGetCommand(ctx context.Context, drv *driver.RedisDriver, cmd RedisCommand, stmtIdx int, loc i18n.Locale, t0 time.Time) (*executor.ResultSet, string, error) {
	if len(cmd.Args) < 1 {
		return execGenericCommand(ctx, drv, cmd, stmtIdx, loc, t0)
	}
	key := string(cmd.Args[0])
	pathStr := "$"
	if len(cmd.Args) >= 2 && len(cmd.Args[1]) > 0 {
		pathStr = string(cmd.Args[1])
	}
	rawArgs := make([]any, 0, 1+len(cmd.Args))
	rawArgs = append(rawArgs, cmd.Name)
	for _, a := range cmd.Args {
		rawArgs = append(rawArgs, string(a))
	}
	val, err := drv.Client().Do(ctx, rawArgs...).Result()
	if err == redis.Nil {
		displayKey, _ := keyStringOrEnvelope(cmd.Args[0])
		exists, eerr := drv.Client().Exists(ctx, key).Result()
		if eerr == nil && exists == 0 {
			rs := emptyKeyResultSet(drv, cmd, stmtIdx, displayKey, "none", t0)
			meta := &executor.RedisKeyMeta{
				Key:    displayKey,
				Type:   "none",
				PTTLms: -2,
				Slot:   sharding.CRC16Slot(key),
			}
			if !utf8.Valid(cmd.Args[0]) || HasBinaryBytes(cmd.Args[0]) {
				meta.KeyBase64 = base64.StdEncoding.EncodeToString(cmd.Args[0])
			}
			rs.RedisKey = meta
			return rs, i18n.TLocale(loc, "redisql.cmd_ok", "JSON.GET", 0, time.Since(t0).Milliseconds()), nil
		}
		rs := emptyKeyResultSet(drv, cmd, stmtIdx, displayKey, "ReJSON-RL", t0)
		rs.RedisKey = probeRedisKeyMeta(ctx, drv.Client(), cmd.Args[0], "ReJSON-RL", -1)
		return rs, i18n.TLocale(loc, "redisql.cmd_ok", "JSON.GET", 0, time.Since(t0).Milliseconds()), nil
	}
	if err != nil {
		return nil, "", err
	}
	var rawBytes []byte
	switch tv := val.(type) {
	case string:
		rawBytes = []byte(tv)
	case []byte:
		rawBytes = tv
	default:
		b, merr := json.Marshal(tv)
		if merr == nil {
			rawBytes = b
		} else {
			rawBytes = []byte(fmt.Sprint(tv))
		}
	}
	_, keyCell := keyStringOrEnvelope(cmd.Args[0])
	rs := &executor.ResultSet{
		ID:        fmt.Sprintf("rs-redis-%d-%d", stmtIdx, time.Now().UnixNano()),
		Title:     key + " (json)",
		StmtIndex: stmtIdx,
		StmtLine:  cmd.Line,
		Columns: []driver.ResultColumn{
			{Name: "key", Type: "string", Kind: driver.CellString, PK: true},
			{Name: "path", Type: "string", Kind: driver.CellString, PK: true},
			{Name: "value", Type: "json", Kind: driver.CellJSON},
			{Name: "bytes", Type: "int64", Kind: driver.CellInt, Numeric: true},
		},
		Rows: []map[string]any{{
			"key":   keyCell,
			"path":  pathStr,
			"value": BytesToCellValue(rawBytes),
			"bytes": len(rawBytes),
		}},
		Editable:    !drv.Profile().ReadOnly,
		SourceTable: key,
		PrimaryKeys: []string{"key", "path"},
		UniqueKeys:  [][]string{},
		DurationMs:  time.Since(t0).Milliseconds(),
		RedisKey:    probeRedisKeyMeta(ctx, drv.Client(), cmd.Args[0], "ReJSON-RL", int64(len(rawBytes))),
	}
	return rs, i18n.TLocale(loc, "redisql.cmd_ok", "JSON.GET", 1, rs.DurationMs), nil
}

func execGenericCommand(ctx context.Context, drv *driver.RedisDriver, cmd RedisCommand, stmtIdx int, loc i18n.Locale, t0 time.Time) (*executor.ResultSet, string, error) {
	rawArgs := make([]any, 0, 1+len(cmd.Args))
	rawArgs = append(rawArgs, cmd.Name)
	for _, a := range cmd.Args {
		rawArgs = append(rawArgs, string(a))
	}
	val, err := drv.Client().Do(ctx, rawArgs...).Result()
	if err == redis.Nil {
		val = nil
	} else if err != nil {
		return nil, "", err
	}

	var rows []map[string]any
	cols := []driver.ResultColumn{
		{Name: "index", Type: "int", Kind: driver.CellInt, Numeric: true},
		{Name: "value", Type: "string", Kind: driver.CellString},
	}

	switch typed := val.(type) {
	case []any:
		rows = make([]map[string]any, len(typed))
		for i, item := range typed {
			rows[i] = map[string]any{"index": i, "value": anyToCell(item)}
		}
	case map[any]any:
		cols = []driver.ResultColumn{
			{Name: "field", Type: "string", Kind: driver.CellString, PK: true},
			{Name: "value", Type: "string", Kind: driver.CellString},
		}
		for k, v := range typed {
			rows = append(rows, map[string]any{"field": fmt.Sprint(k), "value": anyToCell(v)})
		}
	case string:
		rows = []map[string]any{{"index": 0, "value": BytesToCellValue([]byte(typed))}}
	case []byte:
		rows = []map[string]any{{"index": 0, "value": BytesToCellValue(typed)}}
	case nil:
		rows = []map[string]any{{"index": 0, "value": nil}}
	default:
		rows = []map[string]any{{"index": 0, "value": fmt.Sprint(typed)}}
	}

	if len(cols) == 1 {
		cols = append(cols, driver.ResultColumn{Name: "value", Type: "string", Kind: driver.CellString})
	}
	rs := &executor.ResultSet{
		ID:          fmt.Sprintf("rs-redis-%d-%d", stmtIdx, time.Now().UnixNano()),
		Title:       cmd.Name,
		StmtIndex:   stmtIdx,
		StmtLine:    cmd.Line,
		Columns:     cols,
		Rows:        rows,
		PrimaryKeys: []string{},
		UniqueKeys:  [][]string{},
		DurationMs:  time.Since(t0).Milliseconds(),
	}
	return rs, i18n.TLocale(loc, "redisql.cmd_ok", cmd.Name, len(rows), rs.DurationMs), nil
}

func anyToCell(v any) any {
	switch tv := v.(type) {
	case nil:
		return nil
	case string:
		return BytesToCellValue([]byte(tv))
	case []byte:
		return BytesToCellValue(tv)
	case []any, map[any]any, map[string]any:
		b, err := json.Marshal(tv)
		if err == nil {
			return driver.CellEnvelope{V: string(b), K: driver.CellJSON, Raw: "json"}
		}
		return fmt.Sprint(tv)
	default:
		return tv
	}
}

// LoadMore advances an opaque Redis cursor (decimal uint64 strings, LRANGE offset, or Stream ID).
func LoadMore(ctx context.Context, drv *driver.RedisDriver, cur executor.KeysetCursor) (LoadMoreResult, error) {
	start := time.Now()
	var state redisCursorState
	if err := json.Unmarshal([]byte(cur.RedisCursor), &state); err != nil {
		return LoadMoreResult{}, err
	}
	client := drv.Client()
	count := state.Count
	if count <= 0 {
		count = 200
	}

	var rows []map[string]any
	var hasMore bool

	switch state.Op {
	case "SCAN":
		keys, nextShards, more, err := runAdaptiveScanPage(ctx, client, state.Shards, state.Pattern, count)
		if err != nil {
			return LoadMoreResult{}, err
		}
		rows = enrichKeysWithPipeline(ctx, client, keys)
		state.Shards = nextShards
		hasMore = more

	case "HSCAN":
		var cVal uint64
		if len(state.Shards) > 0 {
			cVal, _ = strconv.ParseUint(state.Shards[0].Cursor, 10, 64)
		}
		flat, next, err := client.HScan(ctx, state.Key, cVal, state.Pattern, count).Result()
		if err != nil {
			return LoadMoreResult{}, err
		}
		rows = buildHashRowsFromPairs(flat)
		hasMore = next != 0
		state.Shards = []ShardCursor{{NodeAddr: "default", Cursor: strconv.FormatUint(next, 10)}}

	case "SSCAN":
		var cVal uint64
		if len(state.Shards) > 0 {
			cVal, _ = strconv.ParseUint(state.Shards[0].Cursor, 10, 64)
		}
		vals, next, err := client.SScan(ctx, state.Key, cVal, state.Pattern, count).Result()
		if err != nil {
			return LoadMoreResult{}, err
		}
		for _, m := range vals {
			rows = append(rows, map[string]any{"member": BytesToCellValue([]byte(m)), "bytes": len(m)})
		}
		hasMore = next != 0
		state.Shards = []ShardCursor{{NodeAddr: "default", Cursor: strconv.FormatUint(next, 10)}}

	case "ZSCAN":
		var cVal uint64
		if len(state.Shards) > 0 {
			cVal, _ = strconv.ParseUint(state.Shards[0].Cursor, 10, 64)
		}
		flat, next, err := client.ZScan(ctx, state.Key, cVal, state.Pattern, count).Result()
		if err != nil {
			return LoadMoreResult{}, err
		}
		for i := 0; i+1 < len(flat); i += 2 {
			sc, _ := strconv.ParseFloat(flat[i+1], 64)
			rows = append(rows, map[string]any{
				"rank":   state.Offset + int64(i/2),
				"member": BytesToCellValue([]byte(flat[i])),
				"score":  sc,
			})
		}
		state.Offset += int64(len(rows))
		hasMore = next != 0
		state.Shards = []ShardCursor{{NodeAddr: "default", Cursor: strconv.FormatUint(next, 10)}}

	case "LRANGE":
		vals, err := client.LRange(ctx, state.Key, state.Offset, state.Offset+count-1).Result()
		if err != nil {
			return LoadMoreResult{}, err
		}
		for i, v := range vals {
			rows = append(rows, map[string]any{"index": state.Offset + int64(i), "value": BytesToCellValue([]byte(v)), "bytes": len(v)})
		}
		state.Offset += int64(len(vals))
		hasMore = int64(len(vals)) >= count

	case "XRANGE", "XREVRANGE":
		bound, ok := nextExclusiveStreamID(state.LastID, state.Op == "XREVRANGE")
		if ok {
			var msgs []redis.XMessage
			var err error
			if state.Op == "XREVRANGE" {
				msgs, err = client.XRevRangeN(ctx, state.Key, bound, "-", count).Result()
			} else {
				msgs, err = client.XRangeN(ctx, state.Key, bound, "+", count).Result()
			}
			if err != nil {
				return LoadMoreResult{}, err
			}
			for _, m := range msgs {
				row := map[string]any{"id": m.ID}
				for fk, fv := range m.Values {
					row[fk] = BytesToCellValue([]byte(fmt.Sprint(fv)))
				}
				rows = append(rows, row)
			}
			if len(msgs) > 0 {
				state.LastID = msgs[len(msgs)-1].ID
			}
			hasMore = int64(len(msgs)) >= count
		}
	}

	if rows == nil {
		rows = []map[string]any{}
	}
	var nextCursor *executor.KeysetCursor
	if hasMore {
		nb, _ := json.Marshal(state)
		cCopy := cur
		cCopy.RedisCursor = string(nb)
		nextCursor = &cCopy
	}
	return LoadMoreResult{
		Rows:       rows,
		Cursor:     nextCursor,
		HasMore:    hasMore,
		DurationMs: time.Since(start).Milliseconds(),
	}, nil
}

func nextExclusiveStreamID(lastID string, reverse bool) (string, bool) {
	id := strings.TrimSpace(lastID)
	if id == "" {
		return "", false
	}
	msPart, seqPart, hasDash := strings.Cut(id, "-")
	ms, err1 := strconv.ParseUint(msPart, 10, 64)
	if err1 != nil {
		return "(" + id, true
	}
	var seq uint64
	if hasDash && seqPart != "" {
		s, err2 := strconv.ParseUint(seqPart, 10, 64)
		if err2 != nil {
			return "(" + id, true
		}
		seq = s
	}
	if !reverse {
		if seq < math.MaxUint64 {
			return fmt.Sprintf("%d-%d", ms, seq+1), true
		}
		if ms < math.MaxUint64 {
			return fmt.Sprintf("%d-0", ms+1), true
		}
		return "", false
	}
	if seq > 0 {
		return fmt.Sprintf("%d-%d", ms, seq-1), true
	}
	if ms > 0 {
		return fmt.Sprintf("%d-%d", ms-1, uint64(math.MaxUint64)), true
	}
	return "", false
}

// StartRedisFileExportContext exports scanned keys matching a pattern to JSONL / CSV / Redis commands.
func StartRedisFileExportContext(
	ctx context.Context,
	exports *executor.ExportManager,
	drv *driver.RedisDriver,
	req executor.ExportRequest,
) (executor.ExportStatus, error) {
	loc := i18n.FromContext(ctx)
	format := strings.ToLower(strings.TrimSpace(string(req.Format)))
	if format != "jsonl" && format != "csv" && format != "redis" {
		return executor.ExportStatus{}, fmt.Errorf("%s", i18n.TLocale(loc, "redisql.export_bad_format", req.Format))
	}
	if err := os.MkdirAll(filepath.Dir(req.OutputPath), 0o755); err != nil {
		return executor.ExportStatus{}, err
	}
	if exports != nil {
		return exports.StartCustomFileExport(req.OutputPath, func(jobCtx context.Context, w io.Writer, onProgress func(rows int64)) (int64, error) {
			st, err := StreamExportWithProgress(i18n.WithLocale(jobCtx, loc), drv, req, w, onProgress)
			return st.RowsWritten, err
		}, nil)
	}
	f, err := os.Create(req.OutputPath)
	if err != nil {
		return executor.ExportStatus{}, err
	}
	defer f.Close()

	st, err := StreamExportWithProgress(ctx, drv, req, f, nil)
	if err != nil {
		return executor.ExportStatus{}, err
	}
	return st, nil
}

// StreamExport writes bounded or full SCAN results to w without buffering in memory.
func StreamExport(ctx context.Context, drv *driver.RedisDriver, req executor.ExportRequest, w io.Writer) (executor.ExportStatus, error) {
	return StreamExportWithProgress(ctx, drv, req, w, nil)
}

const maxExportElementsPerKey = 10000

// StreamExportWithProgress streams bounded or full SCAN results to w across all Redis data types.
func StreamExportWithProgress(ctx context.Context, drv *driver.RedisDriver, req executor.ExportRequest, w io.Writer, onProgress func(int64)) (executor.ExportStatus, error) {
	start := time.Now()
	loc := i18n.FromContext(ctx)
	format := strings.ToLower(strings.TrimSpace(string(req.Format)))
	if format != "jsonl" && format != "csv" && format != "redis" {
		return executor.ExportStatus{}, fmt.Errorf("%s", i18n.TLocale(loc, "redisql.export_bad_format", req.Format))
	}

	pattern := strings.TrimSpace(req.TableName)
	if cmds, err := ParseScriptWithLocale(req.SQL, loc); err == nil && len(cmds) > 0 {
		if cmds[0].Name == "SCAN" {
			for i := 1; i+1 < len(cmds[0].Args); i += 2 {
				if strings.EqualFold(string(cmds[0].Args[i]), "MATCH") {
					pattern = string(cmds[0].Args[i+1])
					break
				}
			}
		} else if len(cmds[0].Args) > 0 && pattern == "" {
			pattern = string(cmds[0].Args[0])
		}
	}
	if pattern == "" {
		pattern = "*"
	}

	budget := int(req.MaxRows)
	if budget <= 0 {
		budget = 50000
	}
	keys, err := drv.SampleKeys(ctx, pattern, budget)
	if err != nil {
		return executor.ExportStatus{}, err
	}

	bw := bufio.NewWriterSize(w, 256*1024)
	defer bw.Flush()
	var cw *csv.Writer
	if format == "csv" {
		if req.IncludeBOM {
			_, _ = bw.Write([]byte{0xEF, 0xBB, 0xBF})
		}
		cw = csv.NewWriter(bw)
		_ = cw.Write([]string{"key", "type", "pttl_ms", "value"})
	}

	client := drv.Client()
	var rowsWritten int64
	const metaChunk = 100
	for off := 0; off < len(keys); off += metaChunk {
		if ctx.Err() != nil {
			return executor.ExportStatus{}, ctx.Err()
		}
		end := off + metaChunk
		if end > len(keys) {
			end = len(keys)
		}
		chunk := keys[off:end]
		pipe := client.Pipeline()
		typeCmds := make([]*redis.StatusCmd, len(chunk))
		pttlCmds := make([]*redis.DurationCmd, len(chunk))
		for i, k := range chunk {
			typeCmds[i] = pipe.Type(ctx, k)
			pttlCmds[i] = pipe.PTTL(ctx, k)
		}
		_, _ = pipe.Exec(ctx)

		for i, k := range chunk {
			if ctx.Err() != nil {
				return executor.ExportStatus{}, ctx.Err()
			}
			if req.MaxRows > 0 && rowsWritten >= req.MaxRows {
				break
			}
			kType, _ := typeCmds[i].Result()
			if kType == "none" {
				continue
			}
			pttl, _ := pttlCmds[i].Result()
			pttlMs := driver.RedisPTTLToMillis(pttl)
			expVal, rawBytes := readRedisKeyExportPayload(ctx, client, k, kType)

			switch format {
			case "csv":
				valStr := formatRedisExportCSVValue(expVal)
				_ = cw.Write([]string{k, kType, strconv.FormatInt(pttlMs, 10), valStr})
			case "redis":
				writeRedisExportCommand(bw, k, kType, pttlMs, expVal, rawBytes)
			default: // jsonl
				rec := map[string]any{"key": k, "type": kType, "pttlMs": pttlMs, "value": expVal}
				lb, _ := json.Marshal(rec)
				_, _ = bw.Write(lb)
				_ = bw.WriteByte('\n')
			}
			rowsWritten++
			if onProgress != nil && rowsWritten%100 == 0 {
				onProgress(rowsWritten)
			}
		}
		if req.MaxRows > 0 && rowsWritten >= req.MaxRows {
			break
		}
	}
	if cw != nil {
		cw.Flush()
	}
	_ = bw.Flush()
	if onProgress != nil {
		onProgress(rowsWritten)
	}

	return executor.ExportStatus{
		JobID:       fmt.Sprintf("redis-exp-%d", time.Now().UnixNano()),
		State:       "done",
		RowsWritten: rowsWritten,
		OutputPath:  req.OutputPath,
		ElapsedMs:   time.Since(start).Milliseconds(),
	}, nil
}

func readRedisKeyExportPayload(ctx context.Context, client redis.UniversalClient, key, kType string) (any, []byte) {
	switch kType {
	case "string":
		raw, err := client.Get(ctx, key).Bytes()
		if err != nil {
			return nil, nil
		}
		return BytesToCellValue(raw), raw

	case "hash":
		m := map[string]string{}
		var cur uint64
		for len(m) < maxExportElementsPerKey {
			flat, next, err := client.HScan(ctx, key, cur, "*", 500).Result()
			if err != nil {
				break
			}
			for i := 0; i+1 < len(flat) && len(m) < maxExportElementsPerKey; i += 2 {
				m[flat[i]] = flat[i+1]
			}
			cur = next
			if cur == 0 {
				break
			}
		}
		return m, nil

	case "list":
		var items []string
		for off := int64(0); off < maxExportElementsPerKey; {
			batch, err := client.LRange(ctx, key, off, off+499).Result()
			if err != nil || len(batch) == 0 {
				break
			}
			items = append(items, batch...)
			if len(batch) < 500 {
				break
			}
			off += int64(len(batch))
		}
		if items == nil {
			items = []string{}
		}
		return items, nil

	case "set":
		seen := map[string]bool{}
		var members []string
		var cur uint64
		for len(members) < maxExportElementsPerKey {
			batch, next, err := client.SScan(ctx, key, cur, "*", 500).Result()
			if err != nil {
				break
			}
			for _, m := range batch {
				if !seen[m] {
					seen[m] = true
					members = append(members, m)
					if len(members) >= maxExportElementsPerKey {
						break
					}
				}
			}
			cur = next
			if cur == 0 {
				break
			}
		}
		sort.Strings(members)
		if members == nil {
			members = []string{}
		}
		return members, nil

	case "zset":
		seen := map[string]bool{}
		var out []map[string]any
		var cur uint64
		for len(out) < maxExportElementsPerKey {
			flat, next, err := client.ZScan(ctx, key, cur, "*", 500).Result()
			if err != nil {
				break
			}
			for i := 0; i+1 < len(flat) && len(out) < maxExportElementsPerKey; i += 2 {
				m := flat[i]
				if seen[m] {
					continue
				}
				seen[m] = true
				sc, _ := strconv.ParseFloat(flat[i+1], 64)
				out = append(out, map[string]any{"member": m, "score": sc})
			}
			cur = next
			if cur == 0 {
				break
			}
		}
		if out == nil {
			out = []map[string]any{}
		}
		return out, nil

	case "stream":
		msgs, err := client.XRangeN(ctx, key, "-", "+", 5000).Result()
		if err != nil {
			return nil, nil
		}
		out := make([]map[string]any, 0, len(msgs))
		for _, m := range msgs {
			out = append(out, map[string]any{"id": m.ID, "values": m.Values})
		}
		return out, nil

	case "ReJSON-RL":
		txt, err := client.Do(ctx, "JSON.GET", key, "$").Text()
		if err != nil {
			return nil, nil
		}
		return txt, []byte(txt)

	default:
		return nil, nil
	}
}

func formatRedisExportCSVValue(valAny any) string {
	if valAny == nil {
		return ""
	}
	switch v := valAny.(type) {
	case driver.CellEnvelope:
		return fmt.Sprint(v.V)
	case string:
		return v
	case map[string]string, []string, []map[string]any:
		b, err := json.Marshal(v)
		if err == nil {
			return string(b)
		}
	}
	return fmt.Sprint(valAny)
}

func writeRedisExportCommand(bw *bufio.Writer, key, kType string, pttlMs int64, valAny any, rawBytes []byte) {
	qKey := EscapeRedisArg([]byte(key))
	wrote := false
	switch kType {
	case "string":
		if rawBytes != nil {
			if pttlMs > 0 {
				fmt.Fprintf(bw, "SET %s %s PX %d\n", qKey, EscapeRedisArg(rawBytes), pttlMs)
			} else {
				fmt.Fprintf(bw, "SET %s %s\n", qKey, EscapeRedisArg(rawBytes))
			}
			return
		}
	case "hash":
		if m, ok := valAny.(map[string]string); ok && len(m) > 0 {
			fields := make([]string, 0, len(m))
			for fk := range m {
				fields = append(fields, fk)
			}
			sort.Strings(fields)
			for off := 0; off < len(fields); off += 200 {
				end := off + 200
				if end > len(fields) {
					end = len(fields)
				}
				fmt.Fprintf(bw, "HSET %s", qKey)
				for _, fk := range fields[off:end] {
					fmt.Fprintf(bw, " %s %s", EscapeRedisArg([]byte(fk)), EscapeRedisArg([]byte(m[fk])))
				}
				_, _ = bw.WriteString("\n")
			}
			wrote = true
		}
	case "list":
		if items, ok := valAny.([]string); ok && len(items) > 0 {
			for off := 0; off < len(items); off += 200 {
				end := off + 200
				if end > len(items) {
					end = len(items)
				}
				fmt.Fprintf(bw, "RPUSH %s", qKey)
				for _, it := range items[off:end] {
					fmt.Fprintf(bw, " %s", EscapeRedisArg([]byte(it)))
				}
				_, _ = bw.WriteString("\n")
			}
			wrote = true
		}
	case "set":
		if members, ok := valAny.([]string); ok && len(members) > 0 {
			for off := 0; off < len(members); off += 200 {
				end := off + 200
				if end > len(members) {
					end = len(members)
				}
				fmt.Fprintf(bw, "SADD %s", qKey)
				for _, mem := range members[off:end] {
					fmt.Fprintf(bw, " %s", EscapeRedisArg([]byte(mem)))
				}
				_, _ = bw.WriteString("\n")
			}
			wrote = true
		}
	case "zset":
		if items, ok := valAny.([]map[string]any); ok && len(items) > 0 {
			for off := 0; off < len(items); off += 200 {
				end := off + 200
				if end > len(items) {
					end = len(items)
				}
				fmt.Fprintf(bw, "ZADD %s", qKey)
				for _, it := range items[off:end] {
					sc := fmt.Sprint(it["score"])
					mem := fmt.Sprint(it["member"])
					fmt.Fprintf(bw, " %s %s", sc, EscapeRedisArg([]byte(mem)))
				}
				_, _ = bw.WriteString("\n")
			}
			wrote = true
		}
	case "stream":
		if msgs, ok := valAny.([]map[string]any); ok && len(msgs) > 0 {
			for _, m := range msgs {
				id := fmt.Sprint(m["id"])
				vals, _ := m["values"].(map[string]any)
				if len(vals) == 0 {
					continue
				}
				fkeys := make([]string, 0, len(vals))
				for fk := range vals {
					fkeys = append(fkeys, fk)
				}
				sort.Strings(fkeys)
				fmt.Fprintf(bw, "XADD %s %s", qKey, EscapeRedisArg([]byte(id)))
				for _, fk := range fkeys {
					fmt.Fprintf(bw, " %s %s", EscapeRedisArg([]byte(fk)), EscapeRedisArg([]byte(fmt.Sprint(vals[fk]))))
				}
				_, _ = bw.WriteString("\n")
				wrote = true
			}
		}
	case "ReJSON-RL":
		if len(rawBytes) > 0 {
			fmt.Fprintf(bw, "JSON.SET %s \"$\" %s\n", qKey, EscapeRedisArg(rawBytes))
			wrote = true
		}
	}
	if wrote && pttlMs > 0 {
		fmt.Fprintf(bw, "PEXPIRE %s %d\n", qKey, pttlMs)
	}
}
