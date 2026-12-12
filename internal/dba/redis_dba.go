package dba

import (
	"context"
	"crypto/sha256"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/haloka/TableFold/internal/audit"
	"github.com/haloka/TableFold/internal/driver"
	"github.com/haloka/TableFold/internal/i18n"
	"github.com/haloka/TableFold/internal/jobs"
	"github.com/haloka/TableFold/internal/redisql"
	"github.com/haloka/TableFold/internal/sharding"
	"github.com/redis/go-redis/v9"
)

// RedisDBKeyspace summarizes one dbN entry from INFO keyspace.
type RedisDBKeyspace struct {
	DB       string `json:"db"`
	Keys     int64  `json:"keys"`
	Expires  int64  `json:"expires"`
	AvgTTLMs int64  `json:"avgTtlMs"`
}

// RedisShardStat summarizes one primary shard in Redis Cluster.
type RedisShardStat struct {
	NodeID    string `json:"nodeId"`
	Addr      string `json:"addr"`
	Slots     string `json:"slots"`
	SlotCount int    `json:"slotCount"`
	Keys      int64  `json:"keys"`
	UsedBytes int64  `json:"usedBytes"`
}

// RedisStorageReport holds Redis/Valkey memory, hit-ratio, keyspace, and Cluster shard metrics.
type RedisStorageReport struct {
	Mode                   string            `json:"mode"`
	UsedMemoryBytes        int64             `json:"usedMemoryBytes"`
	UsedMemoryRSSBytes     int64             `json:"usedMemoryRssBytes"`
	UsedMemoryPeakBytes    int64             `json:"usedMemoryPeakBytes"`
	UsedMemoryDatasetBytes int64             `json:"usedMemoryDatasetBytes"`
	MaxMemoryBytes         int64             `json:"maxMemoryBytes"`
	MaxMemoryPolicy        string            `json:"maxMemoryPolicy"`
	FragmentationRatio     float64           `json:"fragmentationRatio"`
	AllocatorFragRatio     float64           `json:"allocatorFragRatio"`
	EvictedKeys            int64             `json:"evictedKeys"`
	ExpiredKeys            int64             `json:"expiredKeys"`
	KeyspaceHits           int64             `json:"keyspaceHits"`
	KeyspaceMisses         int64             `json:"keyspaceMisses"`
	HitRatePct             float64           `json:"hitRatePct"`
	Keyspace               []RedisDBKeyspace `json:"keyspace"`
	ClusterShards          []RedisShardStat  `json:"clusterShards,omitempty"`
}

// RedisReplicaPeer describes one connected slave/replica from INFO replication.
type RedisReplicaPeer struct {
	ID     string `json:"id"`
	IP     string `json:"ip"`
	Port   int    `json:"port"`
	State  string `json:"state"`
	Offset int64  `json:"offset"`
	LagSec int64  `json:"lagSec"`
}

// RedisClusterNodeItem represents one parsed entry of CLUSTER NODES.
type RedisClusterNodeItem struct {
	NodeID     string `json:"nodeId"`
	Addr       string `json:"addr"`
	Flags      string `json:"flags"`
	Role       string `json:"role"` // "master" | "slave"
	MasterID   string `json:"masterId,omitempty"`
	LinkState  string `json:"linkState"`
	Slots      string `json:"slots,omitempty"`
	SlotCount  int    `json:"slotCount,omitempty"`
	PingSentMs int64  `json:"pingSentMs,omitempty"`
	PongRecvMs int64  `json:"pongRecvMs,omitempty"`
}

// RedisReplInfo summarizes Redis replication & Cluster topology for InternalsView.
type RedisReplInfo struct {
	Mode              string                 `json:"mode"`
	Role              string                 `json:"role"`
	MasterHost        string                 `json:"masterHost,omitempty"`
	MasterPort        int                    `json:"masterPort,omitempty"`
	MasterLinkStatus  string                 `json:"masterLinkStatus,omitempty"`
	MasterReplOffset  int64                  `json:"masterReplOffset"`
	ConnectedSlaves   int                    `json:"connectedSlaves"`
	ReplBacklogActive bool                   `json:"replBacklogActive"`
	ReplBacklogSize   int64                  `json:"replBacklogSize"`
	Replicas          []RedisReplicaPeer     `json:"replicas"`
	ClusterNodes      []RedisClusterNodeItem `json:"clusterNodes,omitempty"`
}

// RedisPrefixStat aggregates sampled keys under one separator prefix.
type RedisPrefixStat struct {
	Prefix        string         `json:"prefix"`
	SampledKeys   int64          `json:"sampledKeys"`
	MemoryBytes   int64          `json:"memoryBytes"`
	AvgBytes      int64          `json:"avgBytes"`
	NoTTLCount    int64          `json:"noTtlCount"`
	ExpiringCount int64          `json:"expiringCount"`
	Types         map[string]int `json:"types"`
}

// RedisKeyProfileReport bundles a Prefix Memory & TTL tree profiling run.
type RedisKeyProfileReport struct {
	ProfileID   string            `json:"profileId"`
	ConnID      string            `json:"connId"`
	DB          string            `json:"db"`
	Pattern     string            `json:"pattern"`
	SampledKeys int64             `json:"sampledKeys"`
	TotalBytes  int64             `json:"totalBytes"`
	Prefixes    []RedisPrefixStat `json:"prefixes"`
	DurationMs  int64             `json:"durationMs"`
}

// RedisBigKeyItem describes one top memory or element-count key.
type RedisBigKeyItem struct {
	Key         string `json:"key"`
	Type        string `json:"type"`
	Encoding    string `json:"encoding,omitempty"`
	MemoryBytes int64  `json:"memoryBytes"`
	Length      int64  `json:"length"`
	PTTLMs      int64  `json:"pttlMs"`
	Slot        uint16 `json:"slot"`
}

// RedisBigKeyReport bundles Top-N BigKeys ranked by serialized bytes and element cardinality.
type RedisBigKeyReport struct {
	ScanID      string                 `json:"scanId"`
	ConnID      string                 `json:"connId"`
	DB          string                 `json:"db"`
	Pattern     string                 `json:"pattern"`
	SampledKeys int64                  `json:"sampledKeys"`
	TopByBytes  []RedisBigKeyItem      `json:"topByBytes"`
	TopByLength []RedisBigKeyItem      `json:"topByLength"`
	DurationMs  int64                  `json:"durationMs"`
	Profile     *RedisKeyProfileReport `json:"profile,omitempty"`
}

var redisMutableRuntimeSettings = map[string]bool{
	"maxmemory":                  true,
	"maxmemory-policy":           true,
	"maxmemory-samples":          true,
	"slowlog-log-slower-than":    true,
	"slowlog-max-len":            true,
	"timeout":                    true,
	"tcp-keepalive":              true,
	"hz":                         true,
	"activedefrag":               true,
	"lazyfree-lazy-eviction":     true,
	"lazyfree-lazy-expire":       true,
	"lazyfree-lazy-server-del":   true,
	"hash-max-listpack-entries":  true,
	"hash-max-listpack-value":    true,
	"list-max-listpack-size":     true,
	"set-max-intset-entries":     true,
	"zset-max-listpack-entries":  true,
	"appendonly":                 true,
	"appendfsync":                true,
	"latency-monitor-threshold":  true,
}

func enrichRedisObject(ctx context.Context, drv driver.DBDriver, schema, key string, out *ObjectDetail) {
	rd, ok := drv.(*driver.RedisDriver)
	if !ok || strings.TrimSpace(key) == "" {
		return
	}
	if out.EngineMeta == nil {
		out.EngineMeta = map[string]string{}
	}
	if out.StorageSummary == nil {
		out.StorageSummary = map[string]string{}
	}

	c := rd.Client()
	slot := sharding.CRC16Slot(key)
	tag := sharding.ExtractHashTag(key)
	out.EngineMeta["slot"] = strconv.Itoa(int(slot))
	out.EngineMeta["hashTag"] = tag
	out.StorageSummary["slot"] = strconv.Itoa(int(slot))
	out.StorageSummary["hashTag"] = tag

	kType, _ := c.Type(ctx, key).Result()
	if kType == "" {
		kType = "none"
	}
	out.EngineMeta["redisType"] = kType
	out.StorageSummary["redisType"] = kType

	if kType == "none" {
		return
	}

	if enc, err := c.ObjectEncoding(ctx, key).Result(); err == nil && enc != "" {
		out.EngineMeta["encoding"] = enc
		out.StorageSummary["encoding"] = enc
	}
	if mem, err := c.MemoryUsage(ctx, key, 5).Result(); err == nil && mem >= 0 {
		out.EngineMeta["memoryBytes"] = strconv.FormatInt(mem, 10)
		out.StorageSummary["memoryBytes"] = strconv.FormatInt(mem, 10)
	}
	if pttl, err := c.PTTL(ctx, key).Result(); err == nil {
		ms := driver.RedisPTTLToMillis(pttl)
		out.EngineMeta["pttlMs"] = strconv.FormatInt(ms, 10)
		out.StorageSummary["pttlMs"] = strconv.FormatInt(ms, 10)
	}
	if card := readRedisKeyLength(ctx, c, key, kType); card >= 0 {
		out.EngineMeta["length"] = strconv.FormatInt(card, 10)
		out.StorageSummary["length"] = strconv.FormatInt(card, 10)
	}
}

func readRedisKeyLength(ctx context.Context, c redis.UniversalClient, key, kType string) int64 {
	switch kType {
	case "string":
		if n, err := c.StrLen(ctx, key).Result(); err == nil {
			return n
		}
	case "hash":
		if n, err := c.HLen(ctx, key).Result(); err == nil {
			return n
		}
	case "list":
		if n, err := c.LLen(ctx, key).Result(); err == nil {
			return n
		}
	case "set":
		if n, err := c.SCard(ctx, key).Result(); err == nil {
			return n
		}
	case "zset":
		if n, err := c.ZCard(ctx, key).Result(); err == nil {
			return n
		}
	case "stream":
		if n, err := c.XLen(ctx, key).Result(); err == nil {
			return n
		}
	}
	return -1
}

func computeRedisObjectFingerprint(ctx context.Context, rd *driver.RedisDriver, key string) (string, bool, error) {
	c := rd.Client()
	kType, err := c.Type(ctx, key).Result()
	if err != nil {
		return "", false, err
	}
	if kType == "none" || kType == "" {
		return "", false, nil
	}
	enc, _ := c.ObjectEncoding(ctx, key).Result()
	card := readRedisKeyLength(ctx, c, key, kType)
	sum := sha256.Sum256([]byte(fmt.Sprintf("redis:%s:%s:%s:%d", key, kType, enc, card)))
	return fmt.Sprintf("%x", sum[:16]), true, nil
}

func scriptRedisObject(ctx context.Context, drv driver.DBDriver, path driver.CatalogPath) (string, error) {
	rd, ok := drv.(*driver.RedisDriver)
	if !ok {
		return "", fmt.Errorf("%s", i18n.T(ctx, "dba.redis_not_driver"))
	}
	key := strings.TrimSpace(path.Name)
	if key == "" {
		return "", nil
	}
	c := rd.Client()
	kType, err := c.Type(ctx, key).Result()
	if err != nil {
		return "", err
	}
	if kType == "none" {
		return fmt.Sprintf("# Key %s does not exist (expired or deleted)", redisql.EscapeRedisArg([]byte(key))), nil
	}
	pttl, _ := c.PTTL(ctx, key).Result()
	pttlMs := driver.RedisPTTLToMillis(pttl)
	enc, _ := c.ObjectEncoding(ctx, key).Result()
	mem, _ := c.MemoryUsage(ctx, key, 5).Result()

	var b strings.Builder
	fmt.Fprintf(&b, "# Key: %s | Type: %s | Encoding: %s | Memory: %d B | PTTL: %d ms | Slot: #%d\n",
		key, kType, enc, mem, pttlMs, sharding.CRC16Slot(key))

	qKey := redisql.EscapeRedisArg([]byte(key))
	switch kType {
	case "string":
		raw, gerr := c.Get(ctx, key).Bytes()
		if gerr == nil && len(raw) <= 65536 {
			if pttlMs > 0 {
				fmt.Fprintf(&b, "SET %s %s PX %d\n", qKey, redisql.EscapeRedisArg(raw), pttlMs)
			} else {
				fmt.Fprintf(&b, "SET %s %s\n", qKey, redisql.EscapeRedisArg(raw))
			}
		} else {
			fmt.Fprintf(&b, "# String payload omitted (>64KB) — use Transfer Wizard or GET\n")
		}
	case "hash":
		vals, _, _ := c.HScan(ctx, key, 0, "*", 100).Result()
		if len(vals) >= 2 {
			fmt.Fprintf(&b, "HSET %s", qKey)
			for i := 0; i+1 < len(vals); i += 2 {
				fmt.Fprintf(&b, " %s %s", redisql.EscapeRedisArg([]byte(vals[i])), redisql.EscapeRedisArg([]byte(vals[i+1])))
			}
			b.WriteByte('\n')
		}
	case "list":
		items, _ := c.LRange(ctx, key, 0, 99).Result()
		if len(items) > 0 {
			fmt.Fprintf(&b, "RPUSH %s", qKey)
			for _, it := range items {
				fmt.Fprintf(&b, " %s", redisql.EscapeRedisArg([]byte(it)))
			}
			b.WriteByte('\n')
		}
	case "set":
		items, _, _ := c.SScan(ctx, key, 0, "*", 100).Result()
		if len(items) > 0 {
			fmt.Fprintf(&b, "SADD %s", qKey)
			for _, it := range items {
				fmt.Fprintf(&b, " %s", redisql.EscapeRedisArg([]byte(it)))
			}
			b.WriteByte('\n')
		}
	case "zset":
		zs, _ := c.ZRangeWithScores(ctx, key, 0, 99).Result()
		if len(zs) > 0 {
			fmt.Fprintf(&b, "ZADD %s", qKey)
			for _, z := range zs {
				fmt.Fprintf(&b, " %s %s", strconv.FormatFloat(z.Score, 'g', -1, 64), redisql.EscapeRedisArg([]byte(fmt.Sprint(z.Member))))
			}
			b.WriteByte('\n')
		}
	case "ReJSON-RL":
		if res, jerr := c.Do(ctx, "JSON.GET", key, "$").Result(); jerr == nil {
			fmt.Fprintf(&b, "JSON.SET %s $ %s\n", qKey, redisql.EscapeRedisArg([]byte(fmt.Sprint(res))))
		}
	default:
		fmt.Fprintf(&b, "# Sample inspection command\nTYPE %s\n", qKey)
	}
	if pttl.Milliseconds() > 0 && kType != "string" {
		fmt.Fprintf(&b, "PEXPIRE %s %d\n", qKey, pttl.Milliseconds())
	}
	return b.String(), nil
}

func listRedisSettings(ctx context.Context, drv driver.DBDriver, filter string) ([]Setting, error) {
	rd, ok := drv.(*driver.RedisDriver)
	if !ok {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.redis_not_driver"))
	}
	kv, err := rd.Client().ConfigGet(ctx, "*").Result()
	if err != nil {
		return nil, err
	}
	needle := strings.ToLower(strings.TrimSpace(filter))
	ro := drv.Profile().ReadOnly
	names := make([]string, 0, len(kv))
	for k := range kv {
		if needle != "" && !strings.Contains(strings.ToLower(k), needle) && !strings.Contains(strings.ToLower(kv[k]), needle) {
			continue
		}
		names = append(names, k)
	}
	sort.Strings(names)
	out := make([]Setting, 0, len(names))
	for _, k := range names {
		out = append(out, Setting{
			Name:    k,
			Value:   kv[k],
			Scope:   "runtime",
			Mutable: !ro && redisMutableRuntimeSettings[strings.ToLower(k)],
		})
	}
	return out, nil
}

// PlanRedisSettingChange constructs a safe ChangePlan for CONFIG SET (+ optional CONFIG REWRITE).
func PlanRedisSettingChange(drv driver.DBDriver, name, value string, persistRewrite bool) (*ChangePlan, error) {
	return PlanRedisSettingChangeWithLocale(drv, name, value, persistRewrite, i18n.LocaleEN)
}

// PlanRedisSettingChangeWithLocale constructs a localized ChangePlan for CONFIG SET.
func PlanRedisSettingChangeWithLocale(drv driver.DBDriver, name, value string, persistRewrite bool, loc i18n.Locale) (*ChangePlan, error) {
	param := strings.TrimSpace(name)
	if param == "" {
		return nil, fmt.Errorf("%s", i18n.TLocale(loc, "dba.redis_cfg_not_writable"))
	}
	qVal := redisql.EscapeRedisArg([]byte(value))
	setCmd := fmt.Sprintf("CONFIG SET %s %s", param, qVal)
	steps := []PlanStep{
		{
			Index:        1,
			Title:        i18n.TLocale(loc, "dba.redis_cfg_set_step", param),
			Statement:    audit.RedactSecrets(setCmd),
			RawStatement: setCmd,
			Lock:         LockNone,
		},
	}
	if persistRewrite {
		steps = append(steps, PlanStep{
			Index:        2,
			Title:        i18n.TLocale(loc, "dba.redis_cfg_rewrite_step"),
			Statement:    "CONFIG REWRITE",
			RawStatement: "CONFIG REWRITE",
			Lock:         LockNone,
		})
	}
	var scriptLines []string
	for _, s := range steps {
		scriptLines = append(scriptLines, s.Statement)
	}
	prof := drv.Profile()
	return &ChangePlan{
		ID:             fmt.Sprintf("plan-redis-cfg-%d", time.Now().UnixNano()),
		ConnID:         prof.ID,
		Kind:           "redis_config",
		Schema:         prof.Database,
		Engine:         driver.DialectRedis,
		Env:            prof.Env,
		Title:          i18n.TLocale(loc, "dba.redis_cfg_plan_title", param),
		TargetObject:   param,
		Risk:           RiskLow,
		ConfirmMode:    ConfirmModeFor(prof.Env, RiskLow),
		Steps:          steps,
		CombinedScript: strings.Join(scriptLines, "\n"),
		CreatedAt:      time.Now().UnixMilli(),
	}, nil
}

func applyRedisPlan(ctx context.Context, drv driver.DBDriver, plan *ChangePlan, rep *jobs.Reporter) (any, error) {
	rd, ok := drv.(*driver.RedisDriver)
	if !ok {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.redis_not_driver"))
	}
	loc := i18n.FromContext(ctx)
	total := int64(len(plan.Steps))
	c := rd.Client()
	for idx, step := range plan.Steps {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if rep != nil {
			rep.Log(i18n.T(ctx, "dba.redis_exec_step", idx+1, len(plan.Steps), step.Title))
			rep.SetProgress(float64(idx+1)/float64(max(1, int(total))), int64(idx+1), total)
		}
		execText := strings.TrimSpace(step.RawStatement)
		if execText == "" {
			execText = step.Statement
		}
		cmds, err := redisql.ParseScriptWithLocale(execText, loc)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", i18n.T(ctx, "dba.redis_exec_step_failed", step.Index, step.Title), err)
		}
		for _, cmd := range cmds {
			doArgs := make([]any, 0, 1+len(cmd.Args))
			doArgs = append(doArgs, cmd.Name)
			for _, a := range cmd.Args {
				doArgs = append(doArgs, string(a))
			}
			if _, err := c.Do(ctx, doArgs...).Result(); err != nil {
				return nil, fmt.Errorf("%s: %w", i18n.T(ctx, "dba.redis_exec_step_failed", step.Index, step.Title), err)
			}
		}
	}
	return map[string]any{"appliedSteps": len(plan.Steps)}, nil
}

func runRedisHealthCheck(ctx context.Context, drv driver.DBDriver, schema string, rep *jobs.Reporter) (*HealthReport, error) {
	start := time.Now()
	rd, ok := drv.(*driver.RedisDriver)
	if !ok {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.redis_not_driver"))
	}
	if rep != nil {
		rep.Log(i18n.T(ctx, "dba.redis_hc_start"))
	}
	infoText, err := rd.Client().Info(ctx, "all").Result()
	if err != nil {
		return nil, err
	}
	kv := driver.ParseRedisInfoKV(infoText)
	items := make([]HealthCheckItem, 0, 6)

	// 1. Memory & maxmemory policy
	usedMem := parseInt64KV(kv, "used_memory")
	maxMem := parseInt64KV(kv, "maxmemory")
	policy := kv["maxmemory_policy"]
	if policy == "" {
		policy = "noeviction"
	}
	memStatus := "ok"
	memSum := i18n.T(ctx, "dba.redis_hc_mem_ok", kv["used_memory_human"], kv["maxmemory_human"], policy)
	if maxMem > 0 {
		pct := float64(usedMem) * 100 / float64(maxMem)
		if pct >= 85 && policy == "noeviction" {
			memStatus = "warn"
			if pct >= 95 {
				memStatus = "error"
			}
			memSum = i18n.T(ctx, "dba.redis_hc_mem_warn", pct, policy)
		}
	}
	items = append(items, HealthCheckItem{
		ID:      "redis.memory",
		Title:   i18n.T(ctx, "dba.redis_hc_mem_title"),
		Status:  memStatus,
		Summary: memSum,
	})

	// 2. Fragmentation ratio
	frag, _ := strconv.ParseFloat(kv["mem_fragmentation_ratio"], 64)
	fragStatus := "ok"
	fragSum := i18n.T(ctx, "dba.redis_hc_frag_ok", frag)
	if frag > 1.5 && usedMem > 64*1024*1024 {
		fragStatus = "warn"
		fragSum = i18n.T(ctx, "dba.redis_hc_frag_high", frag)
	} else if frag > 0 && frag < 1.0 {
		fragStatus = "warn"
		fragSum = i18n.T(ctx, "dba.redis_hc_frag_low", frag)
	}
	items = append(items, HealthCheckItem{
		ID:      "redis.fragmentation",
		Title:   i18n.T(ctx, "dba.redis_hc_frag_title"),
		Status:  fragStatus,
		Summary: fragSum,
	})

	// 3. Persistence status
	var persErrs []string
	if v := kv["rdb_last_bgsave_status"]; v != "" && v != "ok" {
		persErrs = append(persErrs, "rdb_last_bgsave_status="+v)
	}
	if v := kv["aof_last_bgrewrite_status"]; v != "" && v != "ok" {
		persErrs = append(persErrs, "aof_last_bgrewrite_status="+v)
	}
	if v := kv["aof_last_write_status"]; v != "" && v != "ok" {
		persErrs = append(persErrs, "aof_last_write_status="+v)
	}
	if len(persErrs) > 0 {
		items = append(items, HealthCheckItem{
			ID:       "redis.persistence",
			Title:    i18n.T(ctx, "dba.redis_hc_pers_title"),
			Status:   "error",
			Summary:  i18n.T(ctx, "dba.redis_hc_pers_err", strings.Join(persErrs, ", ")),
			Messages: persErrs,
		})
	} else {
		items = append(items, HealthCheckItem{
			ID:      "redis.persistence",
			Title:   i18n.T(ctx, "dba.redis_hc_pers_title"),
			Status:  "ok",
			Summary: i18n.T(ctx, "dba.redis_hc_pers_ok"),
		})
	}

	// 4. Client connections
	connCli := parseInt64KV(kv, "connected_clients")
	rejCli := parseInt64KV(kv, "rejected_connections")
	connStatus := "ok"
	connSum := i18n.T(ctx, "dba.redis_hc_conn_ok", connCli, rejCli)
	if rejCli > 0 {
		connStatus = "warn"
		connSum = i18n.T(ctx, "dba.redis_hc_conn_warn", rejCli)
	}
	items = append(items, HealthCheckItem{
		ID:      "redis.connections",
		Title:   i18n.T(ctx, "dba.redis_hc_conn_title"),
		Status:  connStatus,
		Summary: connSum,
	})

	// 5. Replication
	role := kv["role"]
	if role == "" {
		role = "master"
	}
	slaves := int(parseInt64KV(kv, "connected_slaves"))
	replStatus := "ok"
	replSum := i18n.T(ctx, "dba.redis_hc_repl_ok", role, slaves)
	if role == "slave" && kv["master_link_status"] != "" && kv["master_link_status"] != "up" {
		replStatus = "error"
		replSum = i18n.T(ctx, "dba.redis_hc_repl_down", kv["master_link_status"])
	}
	items = append(items, HealthCheckItem{
		ID:      "redis.replication",
		Title:   i18n.T(ctx, "dba.redis_hc_repl_title"),
		Status:  replStatus,
		Summary: replSum,
	})

	// 6. Slowlog
	slowLen, _ := rd.Client().SlowLogGet(ctx, 1).Result()
	slowCount := len(slowLen)
	if rawLen, err := rd.Client().Do(ctx, "SLOWLOG", "LEN").Int64(); err == nil {
		slowCount = int(rawLen)
	}
	slowStatus := "ok"
	slowSum := i18n.T(ctx, "dba.redis_hc_slow_ok", slowCount)
	if slowCount > 32 {
		slowStatus = "warn"
		slowSum = i18n.T(ctx, "dba.redis_hc_slow_warn", slowCount)
	}
	items = append(items, HealthCheckItem{
		ID:      "redis.slowlog",
		Title:   i18n.T(ctx, "dba.redis_hc_slow_title"),
		Status:  slowStatus,
		Summary: slowSum,
	})

	return &HealthReport{
		ConnID:     drv.Profile().ID,
		Schema:     schema,
		Engine:     driver.DialectRedis,
		CheckedAt:  time.Now().UTC().Format(time.RFC3339),
		DurationMs: time.Since(start).Milliseconds(),
		Items:      items,
	}, nil
}

func formatRedisAvgTTL(avgTTLMs int64) string {
	if avgTTLMs <= 0 {
		return "—"
	}
	if avgTTLMs < 1000 {
		return fmt.Sprintf("%dms", avgTTLMs)
	}
	return formatOverviewUptime(avgTTLMs / 1000)
}

func inspectRedisContainer(ctx context.Context, drv driver.DBDriver, path driver.CatalogPath) (*CatalogContainerDetail, error) {
	rd, ok := drv.(*driver.RedisDriver)
	if !ok {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.cat_redis_not_driver", drv.Profile().ID))
	}
	dbScope, _ := driver.ResolveRedisDBScope(path.Catalog, drv.Profile())
	infoText, err := rd.Client().Info(ctx, "memory", "keyspace", "server").Result()
	if err != nil {
		return nil, err
	}
	kv := driver.ParseRedisInfoKV(infoText)
	ks := ParseRedisKeyspace(kv)
	var keysCount, expiresCount, avgTTLMs int64
	for _, entry := range ks {
		if entry.DB == dbScope {
			keysCount = entry.Keys
			expiresCount = entry.Expires
			avgTTLMs = entry.AvgTTLMs
			break
		}
	}
	immortalPct := 0.0
	if keysCount > 0 {
		immortalPct = math.Round(float64(keysCount-expiresCount)*1000/float64(keysCount)) / 10
	}
	usedMem := parseInt64KV(kv, "used_memory")
	usedPeak := parseInt64KV(kv, "used_memory_peak")
	peakLabel := firstNonEmpty(kv["used_memory_peak_human"], fmtBytesHuman(usedPeak))
	return &CatalogContainerDetail{
		Engine:      driver.DialectRedis,
		Kind:        "database",
		Catalog:     dbScope,
		DisplayName: dbScope,
		SizeBytes:   &usedMem,
		TableCount:  keysCount,
		IndexCount:  expiresCount,
		Properties: []CatalogProperty{
			{Key: "database", Label: i18n.T(ctx, "dba.cat_prop_database"), Value: dbScope, Mono: true},
			{Key: "mode", Label: "Topology", Value: rd.Config().Mode, Mono: true},
			{Key: "keys", Label: "Keys", Value: strconv.FormatInt(keysCount, 10), Mono: true},
			{Key: "expires", Label: "With TTL", Value: strconv.FormatInt(expiresCount, 10), Mono: true},
			{Key: "immortalPct", Label: "No-TTL %", Value: fmt.Sprintf("%.1f%%", immortalPct), Mono: true},
			{Key: "avgTtl", Label: "Avg TTL", Value: formatRedisAvgTTL(avgTTLMs), Mono: true},
			{Key: "used_memory", Label: i18n.T(ctx, "dba.cat_prop_data_bytes"), Value: firstNonEmpty(kv["used_memory_human"], fmtBytesHuman(usedMem)), Mono: true},
			{Key: "peak_memory", Label: "Peak Memory", Value: peakLabel, Mono: true},
		},
		CreateSQL: fmt.Sprintf("SELECT %s\nINFO keyspace", strings.TrimPrefix(dbScope, "db")),
	}, nil
}

// CollectRedisStorageReport inspects INFO memory, keyspace, and Cluster shard slot distribution.
func CollectRedisStorageReport(ctx context.Context, drv driver.DBDriver, schema string) (*RedisStorageReport, error) {
	rd, ok := drv.(*driver.RedisDriver)
	if !ok {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.redis_not_driver"))
	}
	infoText, err := rd.Client().Info(ctx, "memory", "stats", "keyspace").Result()
	if err != nil {
		return nil, err
	}
	kv := driver.ParseRedisInfoKV(infoText)
	rep := BuildRedisStorageFromKV(rd.Config().Mode, kv)
	if rd.Config().Mode == "cluster" {
		if nodesText, err := rd.Client().ClusterNodes(ctx).Result(); err == nil {
			nodes := ParseRedisClusterNodes(nodesText)
			for _, n := range nodes {
				if n.Role == "master" {
					rep.ClusterShards = append(rep.ClusterShards, RedisShardStat{
						NodeID:    n.NodeID,
						Addr:      n.Addr,
						Slots:     n.Slots,
						SlotCount: n.SlotCount,
					})
				}
			}
		}
	}
	return rep, nil
}

// BuildRedisStorageFromKV parses INFO KV maps into RedisStorageReport (pure unit-testable helper).
func BuildRedisStorageFromKV(mode string, kv map[string]string) *RedisStorageReport {
	hits := parseInt64KV(kv, "keyspace_hits")
	misses := parseInt64KV(kv, "keyspace_misses")
	hitRate := 0.0
	if hits+misses > 0 {
		hitRate = float64(hits) * 100 / float64(hits+misses)
	}
	frag, _ := strconv.ParseFloat(kv["mem_fragmentation_ratio"], 64)
	allocFrag, _ := strconv.ParseFloat(kv["allocator_frag_ratio"], 64)
	return &RedisStorageReport{
		Mode:                   mode,
		UsedMemoryBytes:        parseInt64KV(kv, "used_memory"),
		UsedMemoryRSSBytes:     parseInt64KV(kv, "used_memory_rss"),
		UsedMemoryPeakBytes:    parseInt64KV(kv, "used_memory_peak"),
		UsedMemoryDatasetBytes: parseInt64KV(kv, "used_memory_dataset"),
		MaxMemoryBytes:         parseInt64KV(kv, "maxmemory"),
		MaxMemoryPolicy:        kv["maxmemory_policy"],
		FragmentationRatio:     frag,
		AllocatorFragRatio:     allocFrag,
		EvictedKeys:            parseInt64KV(kv, "evicted_keys"),
		ExpiredKeys:            parseInt64KV(kv, "expired_keys"),
		KeyspaceHits:           hits,
		KeyspaceMisses:         misses,
		HitRatePct:             hitRate,
		Keyspace:               ParseRedisKeyspace(kv),
	}
}

// ParseRedisKeyspace parses INFO keyspace entries (`db0:keys=...,expires=...,avg_ttl=...`).
func ParseRedisKeyspace(kv map[string]string) []RedisDBKeyspace {
	var out []RedisDBKeyspace
	for k, v := range kv {
		if !strings.HasPrefix(k, "db") {
			continue
		}
		if _, err := strconv.Atoi(strings.TrimPrefix(k, "db")); err != nil {
			continue
		}
		item := RedisDBKeyspace{DB: k}
		for _, part := range strings.Split(v, ",") {
			pk, pv, ok := strings.Cut(part, "=")
			if !ok {
				continue
			}
			n, _ := strconv.ParseInt(strings.TrimSpace(pv), 10, 64)
			switch strings.TrimSpace(pk) {
			case "keys":
				item.Keys = n
			case "expires":
				item.Expires = n
			case "avg_ttl":
				item.AvgTTLMs = n
			}
		}
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool {
		ni, _ := strconv.Atoi(strings.TrimPrefix(out[i].DB, "db"))
		nj, _ := strconv.Atoi(strings.TrimPrefix(out[j].DB, "db"))
		return ni < nj
	})
	return out
}

// CollectRedisReplication collects INFO replication and CLUSTER NODES topology.
func CollectRedisReplication(ctx context.Context, drv driver.DBDriver) (*ReplicationReport, error) {
	rd, ok := drv.(*driver.RedisDriver)
	if !ok {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.redis_not_driver"))
	}
	infoText, err := rd.Client().Info(ctx, "replication").Result()
	if err != nil {
		return nil, err
	}
	kv := driver.ParseRedisInfoKV(infoText)
	rInfo := BuildRedisReplFromKV(rd.Config().Mode, kv)
	if rd.Config().Mode == "cluster" {
		if nodesText, err := rd.Client().ClusterNodes(ctx).Result(); err == nil {
			rInfo.ClusterNodes = ParseRedisClusterNodes(nodesText)
		}
	}
	role := "primary"
	if rInfo.Role == "slave" || rInfo.Role == "replica" {
		role = "replica"
	} else if rInfo.ConnectedSlaves == 0 && rd.Config().Mode == "standalone" {
		role = "standalone"
	}
	rep := &ReplicationReport{
		ConnID: drv.Profile().ID,
		Engine: driver.DialectRedis,
		Role:   role,
		Redis:  rInfo,
		ControlTemplates: []ControlScript{
			{
				Title:       "INFO replication",
				Description: "Inspect master link status, replication offsets, and connected replicas",
				SQL:         "INFO replication",
			},
			{
				Title:       "CLUSTER INFO / NODES",
				Description: "Inspect cluster state, slot allocation, and node health",
				SQL:         "CLUSTER INFO\nCLUSTER NODES",
			},
			{
				Title:       "CLUSTER FAILOVER (manual takeover)",
				Description: "Execute on target replica node to promote gracefully with coordinated handshake",
				DangerNote:  "Failover alters primary leadership; coordinate traffic and sentinel state first.",
				SQL:         "CLUSTER FAILOVER",
			},
		},
	}
	if role == "replica" && rInfo.MasterLinkStatus != "" && rInfo.MasterLinkStatus != "up" {
		rep.Warnings = append(rep.Warnings, i18n.T(ctx, "dba.redis_hc_repl_down", rInfo.MasterLinkStatus))
	}
	return rep, nil
}

// BuildRedisReplFromKV parses INFO replication KV maps into RedisReplInfo.
func BuildRedisReplFromKV(mode string, kv map[string]string) *RedisReplInfo {
	r := &RedisReplInfo{
		Mode:              mode,
		Role:              kv["role"],
		MasterHost:        kv["master_host"],
		MasterPort:        int(parseInt64KV(kv, "master_port")),
		MasterLinkStatus:  kv["master_link_status"],
		MasterReplOffset:  parseInt64KV(kv, "master_repl_offset"),
		ConnectedSlaves:   int(parseInt64KV(kv, "connected_slaves")),
		ReplBacklogActive: kv["repl_backlog_active"] == "1",
		ReplBacklogSize:   parseInt64KV(kv, "repl_backlog_size"),
		Replicas:          []RedisReplicaPeer{},
	}
	for k, v := range kv {
		if !strings.HasPrefix(k, "slave") {
			continue
		}
		if _, err := strconv.Atoi(strings.TrimPrefix(k, "slave")); err != nil {
			continue
		}
		peer := RedisReplicaPeer{ID: k}
		for _, part := range strings.Split(v, ",") {
			pk, pv, ok := strings.Cut(part, "=")
			if !ok {
				continue
			}
			switch strings.TrimSpace(pk) {
			case "ip":
				peer.IP = strings.TrimSpace(pv)
			case "port":
				peer.Port, _ = strconv.Atoi(strings.TrimSpace(pv))
			case "state":
				peer.State = strings.TrimSpace(pv)
			case "offset":
				peer.Offset, _ = strconv.ParseInt(strings.TrimSpace(pv), 10, 64)
			case "lag":
				peer.LagSec, _ = strconv.ParseInt(strings.TrimSpace(pv), 10, 64)
			}
		}
		r.Replicas = append(r.Replicas, peer)
	}
	sort.Slice(r.Replicas, func(i, j int) bool { return r.Replicas[i].ID < r.Replicas[j].ID })
	return r
}

// ParseRedisClusterNodes parses Redis CLUSTER NODES output lines.
func ParseRedisClusterNodes(text string) []RedisClusterNodeItem {
	var out []RedisClusterNodeItem
	for _, rawLine := range strings.Split(text, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 8 {
			continue
		}
		flags := fields[2]
		role := "master"
		if strings.Contains(flags, "slave") {
			role = "slave"
		}
		pingSent, _ := strconv.ParseInt(fields[4], 10, 64)
		pongRecv, _ := strconv.ParseInt(fields[5], 10, 64)
		slots := ""
		slotCount := 0
		if len(fields) > 8 {
			slotParts := fields[8:]
			slots = strings.Join(slotParts, " ")
			for _, sp := range slotParts {
				if strings.HasPrefix(sp, "[") {
					continue
				}
				if a, b, ok := strings.Cut(sp, "-"); ok {
					lo, err1 := strconv.Atoi(a)
					hi, err2 := strconv.Atoi(b)
					if err1 == nil && err2 == nil && hi >= lo {
						slotCount += hi - lo + 1
					}
				} else if _, err := strconv.Atoi(sp); err == nil {
					slotCount++
				}
			}
		}
		out = append(out, RedisClusterNodeItem{
			NodeID:     fields[0],
			Addr:       fields[1],
			Flags:      flags,
			Role:       role,
			MasterID:   fields[3],
			PingSentMs: pingSent,
			PongRecvMs: pongRecv,
			LinkState:  fields[7],
			Slots:      slots,
			SlotCount:  slotCount,
		})
	}
	return out
}

// CollectRedisPrivileges audits ACL LIST entries and flags nopass or +@all users.
func CollectRedisPrivileges(ctx context.Context, drv driver.DBDriver) (*PrivilegeMatrix, error) {
	rd, ok := drv.(*driver.RedisDriver)
	if !ok {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.redis_not_driver"))
	}
	mat := &PrivilegeMatrix{
		ConnID:   drv.Profile().ID,
		Engine:   driver.DialectRedis,
		Accounts: []PrivilegeAccount{},
		Risks:    []PrivilegeRiskItem{},
	}
	res, err := rd.Client().Do(ctx, "ACL", "LIST").StringSlice()
	if err != nil {
		mat.Degraded = true
		mat.Warnings = append(mat.Warnings, i18n.T(ctx, "dba.redis_acl_err", err))
		return mat, nil
	}
	ParseRedisACLLines(ctx, res, mat)
	return mat, nil
}

// ParseRedisACLLines parses Redis `ACL LIST` lines into PrivilegeMatrix accounts and risk items.
func ParseRedisACLLines(ctx context.Context, lines []string, mat *PrivilegeMatrix) {
	for _, raw := range lines {
		tokens := strings.Fields(strings.TrimSpace(raw))
		if len(tokens) < 2 || !strings.EqualFold(tokens[0], "user") {
			continue
		}
		name := tokens[1]
		acct := PrivilegeAccount{
			Name:     name,
			CanLogin: true,
			Summary:  raw,
		}
		hasNopass := false
		hasAllCmds := false
		for _, tok := range tokens[2:] {
			low := strings.ToLower(tok)
			switch low {
			case "off":
				acct.CanLogin = false
				acct.Locked = true
			case "nopass":
				hasNopass = true
				acct.EmptyPassword = true
			case "+@all", "+*":
				hasAllCmds = true
				acct.SuperOrAdmin = true
				acct.CanWrite = true
			case "+@admin", "+@dangerous":
				acct.SuperOrAdmin = true
				acct.CanWrite = true
			case "+@write", "+set", "+del":
				acct.CanWrite = true
			}
		}
		if hasNopass && !acct.Locked {
			acct.Risks = append(acct.Risks, "nopass")
			mat.Risks = append(mat.Risks, PrivilegeRiskItem{
				Severity: "high",
				Subject:  name,
				Title:    i18n.T(ctx, "dba.redis_acl_nopass_title"),
				Detail:   i18n.T(ctx, "dba.redis_acl_nopass_detail", name),
				FixSQL:   fmt.Sprintf("ACL SETUSER %s resetpass ><new_strong_password>", name),
			})
		}
		if hasAllCmds && !acct.Locked {
			acct.Risks = append(acct.Risks, "+@all")
			mat.Risks = append(mat.Risks, PrivilegeRiskItem{
				Severity: "warn",
				Subject:  name,
				Title:    i18n.T(ctx, "dba.redis_acl_super_title"),
				Detail:   i18n.T(ctx, "dba.redis_acl_super_detail", name, "+@all"),
				FixSQL:   fmt.Sprintf("ACL SETUSER %s +@all -@dangerous", name),
			})
		}
		mat.Accounts = append(mat.Accounts, acct)
	}
}

func normalizeRedisScanBudget(budget int) int {
	if budget <= 0 {
		return 5000
	}
	if budget > 200000 {
		return 200000
	}
	return budget
}

func throttleRedisScanBatch(ctx context.Context, batchStart time.Time, batchKeys int) error {
	minInterval := time.Duration(batchKeys) * time.Second / 4000
	elapsed := time.Since(batchStart)
	var pause time.Duration
	if elapsed < minInterval {
		pause = minInterval - elapsed
	} else if elapsed > 250*time.Millisecond {
		pause = 15 * time.Millisecond
	}
	if pause <= 0 {
		return nil
	}
	timer := time.NewTimer(pause)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func pipelineRedisKeyLengths(ctx context.Context, c redis.UniversalClient, keys []string, types []string) []int64 {
	out := make([]int64, len(keys))
	cmds := make([]*redis.IntCmd, len(keys))
	pipe := c.Pipeline()
	queued := 0
	for i, k := range keys {
		switch types[i] {
		case "string":
			cmds[i] = pipe.StrLen(ctx, k)
			queued++
		case "hash":
			cmds[i] = pipe.HLen(ctx, k)
			queued++
		case "list":
			cmds[i] = pipe.LLen(ctx, k)
			queued++
		case "set":
			cmds[i] = pipe.SCard(ctx, k)
			queued++
		case "zset":
			cmds[i] = pipe.ZCard(ctx, k)
			queued++
		case "stream":
			cmds[i] = pipe.XLen(ctx, k)
			queued++
		}
	}
	if queued > 0 {
		_, _ = pipe.Exec(ctx)
	}
	for i, cmd := range cmds {
		if cmd == nil {
			continue
		}
		if n, err := cmd.Result(); err == nil && n > 0 {
			out[i] = n
		}
	}
	return out
}

func addKeyPrefixStat(profMap map[string]*RedisPrefixStat, prefix, kType string, mem int64, pttl time.Duration) {
	st, ok := profMap[prefix]
	if !ok {
		st = &RedisPrefixStat{Prefix: prefix, Types: map[string]int{}}
		profMap[prefix] = st
	}
	if kType == "" {
		kType = "unknown"
	}
	st.SampledKeys++
	st.MemoryBytes += mem
	st.Types[kType]++
	if pttl < 0 {
		st.NoTTLCount++
	} else {
		st.ExpiringCount++
	}
}

func finalizeRedisPrefixStats(profMap map[string]*RedisPrefixStat) []RedisPrefixStat {
	prefixes := make([]RedisPrefixStat, 0, len(profMap))
	for _, st := range profMap {
		if st.SampledKeys > 0 {
			st.AvgBytes = st.MemoryBytes / st.SampledKeys
		}
		prefixes = append(prefixes, *st)
	}
	sort.Slice(prefixes, func(i, j int) bool {
		if prefixes[i].MemoryBytes != prefixes[j].MemoryBytes {
			return prefixes[i].MemoryBytes > prefixes[j].MemoryBytes
		}
		return prefixes[i].SampledKeys > prefixes[j].SampledKeys
	})
	if len(prefixes) > 100 {
		prefixes = prefixes[:100]
	}
	return prefixes
}

// RunRedisKeyProfile scans bounded keys, reads MEMORY USAGE / TYPE / PTTL, and aggregates by delimiter prefix.
func RunRedisKeyProfile(ctx context.Context, rd *driver.RedisDriver, dbScope, pattern string, budget int, rep *jobs.Reporter) (*RedisKeyProfileReport, error) {
	start := time.Now()
	pat := strings.TrimSpace(pattern)
	if pat == "" {
		pat = "*"
	}
	budget = normalizeRedisScanBudget(budget)
	if rep != nil {
		rep.Log(i18n.T(ctx, "dba.redis_prof_start", dbScope, budget))
	}
	keys, err := rd.SampleKeysWithProgress(ctx, pat, budget, func(collected int) {
		if rep != nil {
			rep.SetProgress(0.25*float64(collected)/float64(max(1, budget)), int64(collected), int64(budget))
		}
	})
	if err != nil {
		return nil, err
	}
	if rep != nil {
		rep.SetProgress(0.25, int64(len(keys)), int64(len(keys)))
	}

	seps := rd.Config().KeySeparators
	if seps == "" {
		seps = ":"
	}

	c := rd.Client()
	profMap := map[string]*RedisPrefixStat{}
	var totalBytes int64
	batchSize := 200
	for off := 0; off < len(keys); off += batchSize {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		batchStart := time.Now()
		end := off + batchSize
		if end > len(keys) {
			end = len(keys)
		}
		chunk := keys[off:end]
		pipe := c.Pipeline()
		typeCmds := make([]*redis.StatusCmd, len(chunk))
		memCmds := make([]*redis.IntCmd, len(chunk))
		pttlCmds := make([]*redis.DurationCmd, len(chunk))
		for i, k := range chunk {
			typeCmds[i] = pipe.Type(ctx, k)
			memCmds[i] = pipe.MemoryUsage(ctx, k, 3)
			pttlCmds[i] = pipe.PTTL(ctx, k)
		}
		_, _ = pipe.Exec(ctx)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}

		for i, k := range chunk {
			prefix := keyPrefixBucket(k, seps)
			kType, _ := typeCmds[i].Result()
			mem, _ := memCmds[i].Result()
			if mem < 0 {
				mem = 0
			}
			pttl, _ := pttlCmds[i].Result()
			totalBytes += mem
			addKeyPrefixStat(profMap, prefix, kType, mem, pttl)
		}
		if rep != nil {
			rep.SetProgress(0.25+0.75*float64(end)/float64(max(1, len(keys))), int64(end), int64(len(keys)))
		}
		if end < len(keys) {
			if err := throttleRedisScanBatch(ctx, batchStart, len(chunk)); err != nil {
				return nil, err
			}
		}
	}

	prefixes := finalizeRedisPrefixStats(profMap)
	dur := time.Since(start).Milliseconds()
	if rep != nil {
		rep.Log(i18n.T(ctx, "dba.redis_prof_done", len(keys), len(prefixes), dur))
	}
	return &RedisKeyProfileReport{
		ProfileID:   fmt.Sprintf("rkprof-%d", time.Now().UnixNano()),
		ConnID:      rd.Profile().ID,
		DB:          dbScope,
		Pattern:     pat,
		SampledKeys: int64(len(keys)),
		TotalBytes:  totalBytes,
		Prefixes:    prefixes,
		DurationMs:  dur,
	}, nil
}

// RunRedisBigKeyScan finds the top N largest Redis keys by memory bytes and element length.
func RunRedisBigKeyScan(ctx context.Context, rd *driver.RedisDriver, dbScope, pattern string, budget, topN int, rep *jobs.Reporter) (*RedisBigKeyReport, error) {
	start := time.Now()
	pat := strings.TrimSpace(pattern)
	if pat == "" {
		pat = "*"
	}
	budget = normalizeRedisScanBudget(budget)
	if topN <= 0 {
		topN = 30
	} else if topN > 200 {
		topN = 200
	}
	if rep != nil {
		rep.Log(i18n.T(ctx, "dba.redis_big_start", dbScope, budget))
	}
	keys, err := rd.SampleKeysWithProgress(ctx, pat, budget, func(collected int) {
		if rep != nil {
			rep.SetProgress(0.20*float64(collected)/float64(max(1, budget)), int64(collected), int64(budget))
		}
	})
	if err != nil {
		return nil, err
	}
	if rep != nil {
		rep.SetProgress(0.20, int64(len(keys)), int64(len(keys)))
	}

	seps := rd.Config().KeySeparators
	if seps == "" {
		seps = ":"
	}
	collectProfile := pat == "*"
	var profMap map[string]*RedisPrefixStat
	var totalBytes int64
	if collectProfile {
		profMap = map[string]*RedisPrefixStat{}
	}

	c := rd.Client()
	items := make([]RedisBigKeyItem, 0, len(keys))
	batchSize := 200
	for off := 0; off < len(keys); off += batchSize {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		batchStart := time.Now()
		end := off + batchSize
		if end > len(keys) {
			end = len(keys)
		}
		chunk := keys[off:end]
		pipe := c.Pipeline()
		typeCmds := make([]*redis.StatusCmd, len(chunk))
		memCmds := make([]*redis.IntCmd, len(chunk))
		pttlCmds := make([]*redis.DurationCmd, len(chunk))
		for i, k := range chunk {
			typeCmds[i] = pipe.Type(ctx, k)
			memCmds[i] = pipe.MemoryUsage(ctx, k, 3)
			pttlCmds[i] = pipe.PTTL(ctx, k)
		}
		_, _ = pipe.Exec(ctx)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}

		kTypes := make([]string, len(chunk))
		mems := make([]int64, len(chunk))
		pttls := make([]time.Duration, len(chunk))
		for i := range chunk {
			kType, _ := typeCmds[i].Result()
			kTypes[i] = kType
			mem, _ := memCmds[i].Result()
			mems[i] = max(0, mem)
			pttl, _ := pttlCmds[i].Result()
			pttls[i] = pttl
		}

		lengths := pipelineRedisKeyLengths(ctx, c, chunk, kTypes)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}

		for i, k := range chunk {
			items = append(items, RedisBigKeyItem{
				Key:         k,
				Type:        kTypes[i],
				MemoryBytes: mems[i],
				Length:      max(0, lengths[i]),
				PTTLMs:      driver.RedisPTTLToMillis(pttls[i]),
				Slot:        sharding.CRC16Slot(k),
			})
			if collectProfile {
				totalBytes += mems[i]
				addKeyPrefixStat(profMap, keyPrefixBucket(k, seps), kTypes[i], mems[i], pttls[i])
			}
		}
		if rep != nil {
			rep.SetProgress(0.20+0.80*float64(end)/float64(max(1, len(keys))), int64(end), int64(len(keys)))
		}
		if end < len(keys) {
			if err := throttleRedisScanBatch(ctx, batchStart, len(chunk)); err != nil {
				return nil, err
			}
		}
	}
	byBytes := make([]RedisBigKeyItem, len(items))
	copy(byBytes, items)
	sort.Slice(byBytes, func(i, j int) bool { return byBytes[i].MemoryBytes > byBytes[j].MemoryBytes })
	if len(byBytes) > topN {
		byBytes = byBytes[:topN]
	}

	byLen := make([]RedisBigKeyItem, len(items))
	copy(byLen, items)
	sort.Slice(byLen, func(i, j int) bool { return byLen[i].Length > byLen[j].Length })
	if len(byLen) > topN {
		byLen = byLen[:topN]
	}

	dur := time.Since(start).Milliseconds()
	if rep != nil {
		rep.Log(i18n.T(ctx, "dba.redis_big_done", len(keys), dur))
	}
	var builtProf *RedisKeyProfileReport
	if collectProfile {
		builtProf = &RedisKeyProfileReport{
			ProfileID:   fmt.Sprintf("rkprof-%d", time.Now().UnixNano()),
			ConnID:      rd.Profile().ID,
			DB:          dbScope,
			Pattern:     pat,
			SampledKeys: int64(len(keys)),
			TotalBytes:  totalBytes,
			Prefixes:    finalizeRedisPrefixStats(profMap),
			DurationMs:  dur,
		}
	}
	return &RedisBigKeyReport{
		ScanID:      fmt.Sprintf("rbig-%d", time.Now().UnixNano()),
		ConnID:      rd.Profile().ID,
		DB:          dbScope,
		Pattern:     pat,
		SampledKeys: int64(len(keys)),
		TopByBytes:  byBytes,
		TopByLength: byLen,
		DurationMs:  dur,
		Profile:     builtProf,
	}, nil
}

func keyPrefixBucket(key, seps string) string {
	idx := strings.IndexAny(key, seps)
	if idx < 0 {
		return "(root)"
	}
	second := strings.IndexAny(key[idx+1:], seps)
	if second < 0 {
		return key[:idx+1] + "*"
	}
	return key[:idx+1+second+1] + "*"
}

func parseInt64KV(kv map[string]string, key string) int64 {
	v := strings.TrimSpace(kv[key])
	if v == "" {
		return 0
	}
	n, _ := strconv.ParseInt(v, 10, 64)
	return n
}
