package redisql

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/haloka/TableFold/internal/driver"
	"github.com/haloka/TableFold/internal/executor"
	"github.com/haloka/TableFold/internal/sharding"
	"github.com/redis/go-redis/v9"
)

// SearchKeysRequest configures a bounded, cursor-resumable live Redis key search.
type SearchKeysRequest struct {
	RunID           string `json:"runId,omitempty"`
	ConnID          string `json:"connId"`
	DB              string `json:"db"`
	Query           string `json:"query"`
	ExactOnly       bool   `json:"exactOnly,omitempty"`
	CaseInsensitive bool   `json:"caseInsensitive,omitempty"`
	KeyType         string `json:"keyType,omitempty"`
	Limit           int    `json:"limit,omitempty"`
	Cursor          string `json:"cursor,omitempty"`
}

// SearchKeyItem represents a single Redis key hit with lightweight metadata.
type SearchKeyItem struct {
	Key        string `json:"key"`
	KeyBase64  string `json:"keyBase64,omitempty"`
	Type       string `json:"type"`
	PTTLMs     int64  `json:"pttlMs"`
	Slot       uint16 `json:"slot"`
	ExactMatch bool   `json:"exactMatch,omitempty"`
}

// SearchKeysResult bundles matched keys, opaque cursor state, and scan budget telemetry.
type SearchKeysResult struct {
	DB              string          `json:"db"`
	Pattern         string          `json:"pattern"`
	ServerGlob      string          `json:"serverGlob,omitempty"`
	Items           []SearchKeyItem `json:"items"`
	NextCursor      string          `json:"nextCursor,omitempty"`
	HasMore         bool            `json:"hasMore"`
	ScannedEstimate int64           `json:"scannedEstimate"`
	TotalDBKeys     int64           `json:"totalDbKeys"`
	DurationMs      int64           `json:"durationMs"`
	TruncatedBy     string          `json:"truncatedBy"` // "done" | "limit" | "budget" | "timeout" | "cancelled"
}

// BuildRedisSearchGlob compiles a user query into a Redis SCAN MATCH glob, display pattern,
// optional exact key probe candidate, and optional Go-side post-filter when server-side glob
// cannot express case-insensitive matching cleanly.
func BuildRedisSearchGlob(query string, caseInsensitive bool) (serverGlob string, displayPattern string, exactCandidate string, postFilter func(string) bool) {
	trimmed := strings.TrimSpace(query)
	if trimmed == "" {
		return "*", "*", "", nil
	}

	hasMeta := false
	hasCharClass := false
	asciiOnly := true
	asciiLetters := 0

	for i := 0; i < len(trimmed); i++ {
		b := trimmed[i]
		if b >= 0x80 {
			asciiOnly = false
		}
		if b == '\\' && i+1 < len(trimmed) {
			next := trimmed[i+1]
			if next >= 0x80 {
				asciiOnly = false
			}
			i++
			continue
		}
		switch b {
		case '*', '?':
			hasMeta = true
		case '[':
			hasMeta = true
			hasCharClass = true
		}
		if (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') {
			asciiLetters++
		}
	}

	if !hasMeta {
		exactCandidate = trimmed
		displayPattern = "*" + trimmed + "*"
		if !caseInsensitive {
			return "*" + escapeRedisGlobLiteral(trimmed) + "*", displayPattern, exactCandidate, nil
		}
		if asciiOnly && asciiLetters <= 48 {
			return "*" + expandASCIIPrefixGlob(trimmed, false) + "*", displayPattern, exactCandidate, nil
		}
		lowerQ := strings.ToLower(trimmed)
		return "*", displayPattern, exactCandidate, func(k string) bool {
			return strings.Contains(strings.ToLower(k), lowerQ)
		}
	}

	displayPattern = trimmed
	if !caseInsensitive {
		return trimmed, displayPattern, "", nil
	}
	if !hasCharClass && asciiOnly && asciiLetters <= 48 {
		return expandASCIIPrefixGlob(trimmed, true), displayPattern, "", nil
	}
	if re, err := compileGlobRegexCaseInsensitive(trimmed); err == nil {
		return "*", displayPattern, "", re.MatchString
	}
	return trimmed, displayPattern, "", nil
}

func escapeRedisGlobLiteral(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if ch == '*' || ch == '?' || ch == '[' || ch == ']' || ch == '\\' {
			b.WriteByte('\\')
		}
		b.WriteByte(ch)
	}
	return b.String()
}

func expandASCIIPrefixGlob(s string, preserveMeta bool) string {
	var b strings.Builder
	b.Grow(len(s) * 2)
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if preserveMeta && ch == '\\' && i+1 < len(s) {
			b.WriteByte('\\')
			b.WriteByte(s[i+1])
			i++
			continue
		}
		if preserveMeta && (ch == '*' || ch == '?') {
			b.WriteByte(ch)
			continue
		}
		if ch >= 'a' && ch <= 'z' {
			b.WriteByte('[')
			b.WriteByte(ch)
			b.WriteByte(ch - 32)
			b.WriteByte(']')
			continue
		}
		if ch >= 'A' && ch <= 'Z' {
			b.WriteByte('[')
			b.WriteByte(ch + 32)
			b.WriteByte(ch)
			b.WriteByte(']')
			continue
		}
		if ch == '*' || ch == '?' || ch == '[' || ch == ']' || ch == '\\' {
			b.WriteByte('\\')
		}
		b.WriteByte(ch)
	}
	return b.String()
}

func compileGlobRegexCaseInsensitive(glob string) (*regexp.Regexp, error) {
	var b strings.Builder
	b.WriteString("(?is)^")
	for i := 0; i < len(glob); i++ {
		ch := glob[i]
		switch ch {
		case '\\':
			if i+1 < len(glob) {
				b.WriteString(regexp.QuoteMeta(string(glob[i+1])))
				i++
			} else {
				b.WriteString(`\\`)
			}
		case '*':
			b.WriteString(".*")
		case '?':
			b.WriteByte('.')
		case '[':
			end := i + 1
			for end < len(glob) && glob[end] != ']' {
				if glob[end] == '\\' && end+1 < len(glob) {
					end++
				}
				end++
			}
			if end < len(glob) && glob[end] == ']' {
				inner := glob[i+1 : end]
				if strings.HasPrefix(inner, "!") {
					inner = "^" + inner[1:]
				}
				b.WriteByte('[')
				b.WriteString(inner)
				b.WriteByte(']')
				i = end
			} else {
				b.WriteString(`\[`)
			}
		default:
			b.WriteString(regexp.QuoteMeta(string(ch)))
		}
	}
	b.WriteByte('$')
	return regexp.Compile(b.String())
}

func formatSearchKeyBytes(raw []byte) (display string, b64 string) {
	if utf8.Valid(raw) && !HasBinaryBytes(raw) {
		return string(raw), ""
	}
	return EscapeRedisArg(raw), base64.StdEncoding.EncodeToString(raw)
}

func isScanTypeUnsupportedErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "syntax") ||
		strings.Contains(msg, "unknown") ||
		strings.Contains(msg, "wrong number of arguments") ||
		strings.Contains(msg, "invalid") ||
		strings.Contains(msg, "not supported")
}

// SearchKeys performs an optional O(1) exact key probe followed by bounded multi-round SCAN
// iterations, returning matching keys and an opaque cursor for lossless resumption.
func SearchKeys(
	parentCtx context.Context,
	drv *driver.RedisDriver,
	reg *executor.ActiveQueryRegistry,
	scopeDB string,
	req SearchKeysRequest,
) (SearchKeysResult, error) {
	start := time.Now()
	if strings.TrimSpace(scopeDB) == "" {
		scopeDB = "db0"
	}

	runCtx, cancel := context.WithTimeout(parentCtx, 15*time.Second)
	defer cancel()
	if strings.TrimSpace(req.RunID) != "" && reg != nil {
		reg.Register(req.RunID, cancel)
		defer reg.Unregister(req.RunID)
	}

	limit := req.Limit
	if limit <= 0 {
		limit = 100
	} else if limit > 500 {
		limit = 500
	}

	wantType := strings.ToLower(strings.TrimSpace(req.KeyType))
	serverGlob, displayPattern, exactCandidate, postFilter := BuildRedisSearchGlob(req.Query, req.CaseInsensitive)

	var totalDBKeys int64
	ksCtx, ksCancel := context.WithTimeout(runCtx, 1500*time.Millisecond)
	if counts, err := drv.KeyspaceCounts(ksCtx); err == nil {
		if cnt, ok := counts[scopeDB]; ok {
			totalDBKeys = cnt
		}
	}
	if totalDBKeys == 0 {
		if n, err := drv.Client().DBSize(ksCtx).Result(); err == nil && n > 0 {
			totalDBKeys = n
		}
	}
	ksCancel()

	items := make([]SearchKeyItem, 0, min(limit, 64))
	seen := make(map[string]bool, min(limit, 64))

	// Step 0: O(1) exact key probe on first page when the query has no glob wildcards.
	if strings.TrimSpace(req.Cursor) == "" && exactCandidate != "" {
		rawType, err := drv.Client().Type(runCtx, exactCandidate).Result()
		if err != nil {
			if errors.Is(err, context.Canceled) || runCtx.Err() != nil {
				return SearchKeysResult{
					DB:          scopeDB,
					Pattern:     displayPattern,
					Items:       items,
					TotalDBKeys: totalDBKeys,
					DurationMs:  time.Since(start).Milliseconds(),
					TruncatedBy: "cancelled",
				}, nil
			}
		} else {
			normType := strings.ToLower(strings.TrimSpace(rawType))
			if normType != "" && normType != "none" && (wantType == "" || normType == wantType) {
				var pttlMs int64 = -1
				if d, perr := drv.Client().PTTL(runCtx, exactCandidate).Result(); perr == nil {
					pttlMs = driver.RedisPTTLToMillis(d)
				}
				disp, b64 := formatSearchKeyBytes([]byte(exactCandidate))
				items = append(items, SearchKeyItem{
					Key:        disp,
					KeyBase64:  b64,
					Type:       normType,
					PTTLMs:     pttlMs,
					Slot:       sharding.CRC16Slot(exactCandidate),
					ExactMatch: true,
				})
				seen[exactCandidate] = true
			}
		}
		if req.ExactOnly {
			return SearchKeysResult{
				DB:          scopeDB,
				Pattern:     exactCandidate,
				ServerGlob:  exactCandidate,
				Items:       items,
				HasMore:     false,
				TotalDBKeys: totalDBKeys,
				DurationMs:  time.Since(start).Milliseconds(),
				TruncatedBy: "done",
			}, nil
		}
	}

	// Step 1: Bounded multi-round SCAN accumulation (never drops keys from an already-advanced round).
	curShards := []ShardCursor{{Cursor: "0"}}
	if strings.TrimSpace(req.Cursor) != "" {
		var state redisCursorState
		if err := json.Unmarshal([]byte(req.Cursor), &state); err != nil {
			return SearchKeysResult{}, err
		}
		if len(state.Shards) > 0 {
			curShards = state.Shards
		}
	}

	const (
		batchCount    int64 = 1000
		maxScanBudget int64 = 100_000
		timeBudget          = 2200 * time.Millisecond
	)

	tryScanType := wantType != ""
	typeCache := make(map[string]string)
	matchedRaw := make([]string, 0, limit)
	var scannedEstimate int64
	hasMore := false
	truncatedBy := "done"
	loopStart := time.Now()

	for {
		if runCtx.Err() != nil {
			hasMore = true
			truncatedBy = "cancelled"
			break
		}

		batchKeys, nextShards, more, scannedStep, err := runClusterOrSingleScanWithType(
			runCtx,
			drv.Client(),
			curShards,
			serverGlob,
			batchCount,
			wantType,
			&tryScanType,
		)
		if err != nil {
			if errors.Is(err, context.Canceled) || runCtx.Err() != nil {
				hasMore = true
				truncatedBy = "cancelled"
				break
			}
			return SearchKeysResult{}, err
		}

		curShards = nextShards
		scannedEstimate += scannedStep

		candidates := make([]string, 0, len(batchKeys))
		for _, k := range batchKeys {
			if seen[k] {
				continue
			}
			if postFilter != nil && !postFilter(k) {
				continue
			}
			seen[k] = true
			candidates = append(candidates, k)
		}

		if wantType != "" && !tryScanType && len(candidates) > 0 {
			filtered, probedTypes := filterKeysByTypePipeline(runCtx, drv.Client(), candidates, wantType)
			for k, kt := range probedTypes {
				typeCache[k] = kt
			}
			candidates = filtered
		}

		matchedRaw = append(matchedRaw, candidates...)

		if !more {
			hasMore = false
			truncatedBy = "done"
			break
		}
		if len(items)+len(matchedRaw) >= limit {
			hasMore = true
			truncatedBy = "limit"
			break
		}
		if scannedEstimate >= maxScanBudget {
			hasMore = true
			truncatedBy = "budget"
			break
		}
		if time.Since(loopStart) >= timeBudget {
			hasMore = true
			truncatedBy = "timeout"
			break
		}
	}

	if len(matchedRaw) > 0 {
		matchedItems := enrichSearchKeysWithPipeline(runCtx, drv.Client(), matchedRaw, typeCache, wantType)
		sort.Slice(matchedItems, func(i, j int) bool {
			return matchedItems[i].Key < matchedItems[j].Key
		})
		items = append(items, matchedItems...)
	}

	if !hasMore && totalDBKeys > 0 && (req.Cursor == "" || scannedEstimate > totalDBKeys) {
		scannedEstimate = totalDBKeys
	}

	nextCursor := ""
	if hasMore {
		curBytes, _ := json.Marshal(redisCursorState{
			Op:      "SEARCH",
			Pattern: serverGlob,
			Count:   batchCount,
			Shards:  curShards,
		})
		nextCursor = string(curBytes)
	}

	return SearchKeysResult{
		DB:              scopeDB,
		Pattern:         displayPattern,
		ServerGlob:      serverGlob,
		Items:           items,
		NextCursor:      nextCursor,
		HasMore:         hasMore,
		ScannedEstimate: scannedEstimate,
		TotalDBKeys:     totalDBKeys,
		DurationMs:      time.Since(start).Milliseconds(),
		TruncatedBy:     truncatedBy,
	}, nil
}

func runSingleNodeScanRound(
	ctx context.Context,
	cmdable redis.Cmdable,
	cursor uint64,
	pattern string,
	count int64,
	wantType string,
	tryScanType *bool,
) ([]string, uint64, error) {
	if *tryScanType && wantType != "" {
		keys, next, err := cmdable.ScanType(ctx, cursor, pattern, count, wantType).Result()
		if err == nil {
			return keys, next, nil
		}
		if !isScanTypeUnsupportedErr(err) {
			return nil, 0, err
		}
		*tryScanType = false
	}
	return cmdable.Scan(ctx, cursor, pattern, count).Result()
}

func runClusterOrSingleScanWithType(
	ctx context.Context,
	client redis.UniversalClient,
	curShards []ShardCursor,
	pattern string,
	count int64,
	wantType string,
	tryScanType *bool,
) (keys []string, nextShards []ShardCursor, hasMore bool, scannedStep int64, err error) {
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
		perNode := max(100, count/max(1, int64(len(masterClients))))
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
			batch, next, serr := runSingleNodeScanRound(ctx, mc, cVal, pattern, perNode, wantType, tryScanType)
			if serr != nil {
				return nil, nil, false, scannedStep, serr
			}
			scannedStep += max(int64(len(batch)), perNode)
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
		return keys, nextShards, hasMore, scannedStep, nil
	}

	var cVal uint64
	if len(curShards) > 0 && curShards[0].Cursor != "" {
		cVal, _ = strconv.ParseUint(curShards[0].Cursor, 10, 64)
	}
	batch, next, serr := runSingleNodeScanRound(ctx, client, cVal, pattern, count, wantType, tryScanType)
	if serr != nil {
		return nil, nil, false, 0, serr
	}
	scannedStep = max(int64(len(batch)), count)
	nextStr := strconv.FormatUint(next, 10)
	return batch, []ShardCursor{{NodeAddr: "default", Cursor: nextStr}}, next != 0, scannedStep, nil
}

func filterKeysByTypePipeline(ctx context.Context, client redis.UniversalClient, keys []string, wantType string) ([]string, map[string]string) {
	types := make(map[string]string, len(keys))
	out := make([]string, 0, len(keys))
	const chunkSz = 200
	for off := 0; off < len(keys); off += chunkSz {
		end := min(off+chunkSz, len(keys))
		chunk := keys[off:end]
		pipe := client.Pipeline()
		cmds := make([]*redis.StatusCmd, len(chunk))
		for i, k := range chunk {
			cmds[i] = pipe.Type(ctx, k)
		}
		_, _ = pipe.Exec(ctx)
		for i, k := range chunk {
			if tStr, err := cmds[i].Result(); err == nil {
				norm := strings.ToLower(strings.TrimSpace(tStr))
				if norm == wantType {
					types[k] = norm
					out = append(out, k)
				}
			}
		}
	}
	return out, types
}

func enrichSearchKeysWithPipeline(
	ctx context.Context,
	client redis.UniversalClient,
	keys []string,
	typeCache map[string]string,
	fallbackType string,
) []SearchKeyItem {
	items := make([]SearchKeyItem, 0, len(keys))
	const chunkSz = 200
	for off := 0; off < len(keys); off += chunkSz {
		end := min(off+chunkSz, len(keys))
		chunk := keys[off:end]
		pipe := client.Pipeline()
		typeCmds := make([]*redis.StatusCmd, len(chunk))
		ttlCmds := make([]*redis.DurationCmd, len(chunk))
		for i, k := range chunk {
			if _, ok := typeCache[k]; !ok {
				typeCmds[i] = pipe.Type(ctx, k)
			}
			ttlCmds[i] = pipe.PTTL(ctx, k)
		}
		_, _ = pipe.Exec(ctx)

		for i, k := range chunk {
			tVal := typeCache[k]
			if tVal == "" && typeCmds[i] != nil {
				if s, err := typeCmds[i].Result(); err == nil && strings.TrimSpace(s) != "" {
					tVal = strings.ToLower(strings.TrimSpace(s))
				}
			}
			if tVal == "" && fallbackType != "" {
				tVal = fallbackType
			}
			if tVal == "" {
				tVal = "unknown"
			}
			if tVal == "none" {
				continue
			}
			var ttlMs int64 = -1
			if d, err := ttlCmds[i].Result(); err == nil {
				ttlMs = driver.RedisPTTLToMillis(d)
			}
			disp, b64 := formatSearchKeyBytes([]byte(k))
			items = append(items, SearchKeyItem{
				Key:       disp,
				KeyBase64: b64,
				Type:      tVal,
				PTTLMs:    ttlMs,
				Slot:      sharding.CRC16Slot(k),
			})
		}
	}
	return items
}
