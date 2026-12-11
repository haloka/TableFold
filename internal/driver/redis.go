package driver

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"database/sql"
	"encoding/hex"
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/haloka/TableFold/internal/i18n"
	"github.com/redis/go-redis/v9"
)

// RedisDriver implements DBDriver for Redis / Valkey (Standalone, Sentinel, and Cluster) using pure-Go go-redis/v9.
type RedisDriver struct {
	profile    ConnectionProfile
	cfg        RedisConfig
	client     redis.UniversalClient
	tunnel     *SSHTunnel
	ownsTunnel bool
}

// OpenRedis initializes a RedisUniversalClient with optional SSH tunnel.
func OpenRedis(profile ConnectionProfile, secrets Secrets) (DBDriver, error) {
	return OpenRedisWithLocale(profile, secrets, i18n.LocaleEN)
}

// OpenRedisWithLocale initializes a Redis client and formats setup errors in loc.
func OpenRedisWithLocale(profile ConnectionProfile, secrets Secrets, loc i18n.Locale) (DBDriver, error) {
	tunnel, err := OpenSSHTunnel(profile.SSH, secrets)
	if err != nil {
		return nil, err
	}
	drv, err := OpenRedisWithOptions(profile, secrets, tunnel, loc)
	if err != nil {
		if tunnel != nil {
			_ = tunnel.Close()
		}
		return nil, err
	}
	if rd, ok := drv.(*RedisDriver); ok {
		rd.ownsTunnel = tunnel != nil
	}
	return drv, nil
}

// OpenRedisWithOptions opens a Redis driver reusing sharedTunnel (when non-nil) for per-DB sub-pools.
func OpenRedisWithOptions(profile ConnectionProfile, secrets Secrets, sharedTunnel *SSHTunnel, loc i18n.Locale) (DBDriver, error) {
	cfg, err := profile.NormalizedRedisConfigWithLocale(loc)
	if err != nil {
		return nil, err
	}

	opts := &redis.UniversalOptions{
		ClientName:    "TableFold",
		Protocol:      cfg.RESPProtocol,
		IsClusterMode: cfg.Mode == "cluster",
		DialTimeout:   10 * time.Second,
		ReadTimeout:   30 * time.Second,
		WriteTimeout:  15 * time.Second,
		PoolSize:      8,
		MinIdleConns:  1,
	}
	if cfg.Mode == "sentinel" {
		opts.MasterName = cfg.MasterName
		opts.SentinelUsername = cfg.SentinelUser
		opts.SentinelPassword = secrets.SentinelPassword
	}

	if cfg.URI != "" {
		parsed, perr := redis.ParseURL(cfg.URI)
		if perr != nil {
			return nil, fmt.Errorf("%s: %w", i18n.TLocale(loc, "driver.redis_bad_uri"), perr)
		}
		opts.Addrs = []string{parsed.Addr}
		if parsed.Username != "" && profile.User == "" {
			opts.Username = parsed.Username
		}
		if parsed.Password != "" && secrets.Password == "" {
			opts.Password = parsed.Password
		}
		if parsed.DB > 0 && cfg.DB == 0 && cfg.Mode != "cluster" {
			cfg.DB = parsed.DB
		}
		if parsed.TLSConfig != nil {
			opts.TLSConfig = parsed.TLSConfig
		}
	}

	if len(opts.Addrs) == 0 {
		addrs := parseRedisAddrs(cfg.Addrs, profile.Host, profile.Port)
		if len(addrs) == 0 {
			return nil, fmt.Errorf("%s", i18n.TLocale(loc, "driver.redis_need_addr"))
		}
		opts.Addrs = addrs
	}
	if cfg.Mode == "standalone" && len(opts.Addrs) > 1 {
		opts.Addrs = opts.Addrs[:1]
	}

	if profile.User != "" {
		opts.Username = profile.User
	}
	if secrets.Password != "" {
		opts.Password = secrets.Password
	}
	if cfg.Mode != "cluster" {
		opts.DB = cfg.DB
	}

	switch strings.ToLower(profile.SSLMode) {
	case "require", "true":
		if opts.TLSConfig == nil {
			opts.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12}
		}
	case "skip-verify":
		opts.TLSConfig = &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}
	}

	if cfg.Mode == "cluster" && (cfg.ReadFromReplica || (profile.Env == EnvProd && profile.ReadOnly)) {
		opts.ReadOnly = true
		opts.RouteRandomly = true
	}

	if sharedTunnel != nil || len(cfg.AddrMap) > 0 {
		addrMap := cfg.AddrMap
		opts.Dialer = func(ctx context.Context, network, addr string) (net.Conn, error) {
			target := addr
			if len(addrMap) > 0 {
				if mapped, ok := addrMap[addr]; ok && strings.TrimSpace(mapped) != "" {
					target = strings.TrimSpace(mapped)
				}
			}
			if sharedTunnel != nil {
				return sharedTunnel.DialContext(ctx, network, target)
			}
			d := &net.Dialer{Timeout: 10 * time.Second}
			return d.DialContext(ctx, network, target)
		}
	}

	client := redis.NewUniversalClient(opts)
	profile.Redis = &cfg
	if profile.Database == "" {
		profile.Database = fmt.Sprintf("db%d", cfg.DB)
	}

	return &RedisDriver{
		profile:    profile,
		cfg:        cfg,
		client:     client,
		tunnel:     sharedTunnel,
		ownsTunnel: false,
	}, nil
}

// RedisPTTLToMillis converts a go-redis PTTL DurationCmd result to milliseconds, preserving -1 and -2 sentinels.
func RedisPTTLToMillis(d time.Duration) int64 {
	if d == -1 || d == -2 {
		return int64(d)
	}
	return d.Milliseconds()
}

func parseRedisAddrs(explicit []string, hostStr string, defaultPort int) []string {
	if defaultPort <= 0 {
		defaultPort = 6379
	}
	var rawList []string
	for _, a := range explicit {
		if t := strings.TrimSpace(a); t != "" {
			rawList = append(rawList, t)
		}
	}
	if len(rawList) == 0 && strings.TrimSpace(hostStr) != "" {
		for _, part := range strings.Split(hostStr, ",") {
			if t := strings.TrimSpace(part); t != "" {
				rawList = append(rawList, t)
			}
		}
	}
	out := make([]string, 0, len(rawList))
	seen := map[string]bool{}
	for _, h := range rawList {
		norm := h
		if _, _, err := net.SplitHostPort(h); err != nil {
			norm = net.JoinHostPort(h, strconv.Itoa(defaultPort))
		}
		if !seen[norm] {
			seen[norm] = true
			out = append(out, norm)
		}
	}
	return out
}

func (d *RedisDriver) Dialect() Dialect           { return DialectRedis }
func (d *RedisDriver) Profile() ConnectionProfile { return d.profile }
func (d *RedisDriver) RawDB() *sql.DB             { return nil }
func (d *RedisDriver) Client() redis.UniversalClient {
	return d.client
}
func (d *RedisDriver) Config() RedisConfig { return d.cfg }

func (d *RedisDriver) Ping(ctx context.Context) (string, error) {
	if err := d.client.Ping(ctx).Err(); err != nil {
		return "", err
	}
	infoText, err := d.client.Info(ctx, "server").Result()
	if err != nil {
		return "Redis", nil
	}
	kv := ParseRedisInfoKV(infoText)
	if vv := kv["valkey_version"]; vv != "" {
		return "Valkey " + vv, nil
	}
	if rv := kv["redis_version"]; rv != "" {
		return "Redis " + rv, nil
	}
	return "Redis", nil
}

// ParseRedisInfoKV parses Redis INFO sections into a flat key->value map.
func ParseRedisInfoKV(infoText string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(infoText, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		out[strings.TrimSpace(k)] = strings.TrimSpace(v)
	}
	return out
}

func (d *RedisDriver) ServerInfo(ctx context.Context) (ServerInfo, error) {
	info := ServerInfo{
		Engine:   DialectRedis,
		ReadOnly: d.profile.ReadOnly,
		Topology: d.cfg.Mode,
		Extra:    map[string]string{"mode": d.cfg.Mode},
	}
	if ver, err := d.Ping(ctx); err == nil {
		info.Version = ver
		info.RawVersion = ver
	}
	if allInfo, err := d.client.Info(ctx, "server", "replication", "cluster").Result(); err == nil {
		kv := ParseRedisInfoKV(allInfo)
		if kv["valkey_version"] != "" {
			info.Extra["flavor"] = "valkey"
		} else {
			info.Extra["flavor"] = "redis"
		}
		if kv["cluster_enabled"] == "1" {
			info.Topology = "cluster"
		} else if d.cfg.Mode == "sentinel" {
			info.Topology = "sentinel"
		} else if role := kv["role"]; role == "master" {
			info.Topology = "primary"
		} else if role == "slave" {
			info.Topology = "replica"
			info.ReadOnly = true
		} else {
			info.Topology = "standalone"
		}
		if role := kv["role"]; role != "" {
			info.Extra["role"] = role
		}
		if os := kv["os"]; os != "" {
			info.Extra["os"] = os
		}
	}
	info.Extra["keySeparators"] = d.cfg.KeySeparators
	info.Extra["scanSampleBudget"] = strconv.Itoa(d.cfg.ScanSampleBudget)
	return info, nil
}

func (d *RedisDriver) Capabilities(ctx context.Context) (CapabilityManifest, error) {
	srv, _ := d.ServerInfo(ctx)
	feats := map[FeatureKey]FeatureStatus{
		FeatQueryEditor:            fullCap(),
		FeatQueryCancel:            partialCap(i18n.T(ctx, "driver.cap_redis_cancel_reason"), i18n.T(ctx, "driver.cap_redis_cancel_fix")),
		FeatQueryTxManual:          noneCap(i18n.T(ctx, "driver.cap_redis_no_tx_reason"), i18n.T(ctx, "driver.cap_redis_no_tx_fix")),
		FeatQuerySharding:          fullCap(),
		FeatExplainEstimate:        fullCap(),
		FeatExplainAnalyze:         noneCap(i18n.T(ctx, "driver.cap_redis_no_explain_analyze_reason"), i18n.T(ctx, "driver.cap_redis_no_explain_analyze_fix")),
		FeatInspectorDDL:           fullCap(),
		FeatInspectorRebuild:       noneCap(i18n.T(ctx, "driver.cap_sql_rebuild_reason"), ""),
		FeatInspectorAffinity:      noneCap(i18n.T(ctx, "driver.cap_redis_affinity_reason"), i18n.T(ctx, "driver.cap_redis_affinity_fix")),
		FeatInspectorPartitions:    noneCap(i18n.T(ctx, "driver.cap_redis_partitions_reason"), i18n.T(ctx, "driver.cap_redis_partitions_fix")),
		FeatInspectorSchemaProfile: fullCap(),
		FeatMongoPipeline:          noneCap(i18n.T(ctx, "driver.cap_redis_no_pipeline"), ""),
		FeatStorageOverview:        fullCap(),
		FeatStorageDbstat:          noneCap(i18n.T(ctx, "driver.cap_dbstat_sqlite_only"), ""),
		FeatStorageBloat:           fullCap(),
		FeatStorageChunks:          fullCap(),
		FeatMonitorSessions:        fullCap(),
		FeatMonitorLocks:           noneCap(i18n.T(ctx, "driver.cap_redis_locks_reason"), i18n.T(ctx, "driver.cap_redis_locks_fix")),
		FeatMonitorSlowQueries:     fullCap(),
		FeatInternalsSettings:      fullCap(),
		FeatInternalsRepl:          fullCap(),
		FeatInternalsSecurity:      fullCap(),
		FeatHealthChecks:           fullCap(),
		FeatBackupCLIGen:           externalCap(i18n.T(ctx, "driver.cap_redis_backup_cli_reason"), ""),
		FeatBackupOnlineCopy:       noneCap(i18n.T(ctx, "driver.cap_redis_online_copy_reason"), ""),
	}

	probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	if err := d.client.Info(probeCtx, "memory").Err(); err != nil {
		feats[FeatStorageOverview] = partialCap(i18n.T(ctx, "driver.cap_redis_info_restricted", err.Error()), "")
	}
	if err := d.client.ConfigGet(probeCtx, "maxmemory").Err(); err != nil {
		feats[FeatInternalsSettings] = partialCap(i18n.T(ctx, "driver.cap_redis_config_restricted"), i18n.T(ctx, "driver.cap_redis_config_fix"))
	}
	if err := d.client.ClientList(probeCtx).Err(); err != nil {
		feats[FeatMonitorSessions] = noneCap(i18n.T(ctx, "driver.cap_redis_clientlist_restricted", err.Error()), "")
	}
	if err := d.client.SlowLogLen(probeCtx).Err(); err != nil {
		feats[FeatMonitorSlowQueries] = noneCap(i18n.T(ctx, "driver.cap_redis_slowlog_restricted", err.Error()), "")
	}
	if err := d.client.Do(probeCtx, "ACL", "WHOAMI").Err(); err != nil {
		feats[FeatInternalsSecurity] = noneCap(i18n.T(ctx, "driver.cap_redis_acl_restricted"), i18n.T(ctx, "driver.cap_redis_acl_fix"))
	}
	if srv.Topology != "cluster" {
		if replStr, err := d.client.Info(probeCtx, "replication").Result(); err == nil {
			kv := ParseRedisInfoKV(replStr)
			if kv["role"] == "master" && kv["connected_slaves"] == "0" {
				feats[FeatStorageChunks] = noneCap(i18n.T(ctx, "driver.cap_redis_standalone_chunks"), "")
			}
		}
	}

	return CapabilityManifest{
		ConnID:   d.profile.ID,
		Server:   srv,
		Features: feats,
	}, nil
}

func (d *RedisDriver) ListDatabases(ctx context.Context) ([]string, error) {
	if d.cfg.Mode == "cluster" {
		return []string{"db0"}, nil
	}
	dbCount := 16
	if res, err := d.client.ConfigGet(ctx, "databases").Result(); err == nil {
		if raw, ok := res["databases"]; ok {
			if n, perr := strconv.Atoi(strings.TrimSpace(raw)); perr == nil && n > 0 && n <= 64 {
				dbCount = n
			}
		}
	}
	out := make([]string, 0, dbCount)
	for i := 0; i < dbCount; i++ {
		out = append(out, fmt.Sprintf("db%d", i))
	}
	return out, nil
}

// KeyspaceCounts returns key counts per logical DB (db0..dbN) from INFO keyspace (with DBSIZE fallback).
func (d *RedisDriver) KeyspaceCounts(ctx context.Context) (map[string]int64, error) {
	if cc, ok := d.client.(*redis.ClusterClient); ok {
		var total atomic.Int64
		err := cc.ForEachMaster(ctx, func(mctx context.Context, mc *redis.Client) error {
			n, merr := mc.DBSize(mctx).Result()
			if merr != nil {
				return merr
			}
			total.Add(n)
			return nil
		})
		if err != nil {
			return nil, err
		}
		return map[string]int64{"db0": total.Load()}, nil
	}
	out := map[string]int64{}
	infoText, err := d.client.Info(ctx, "keyspace").Result()
	if err == nil && strings.TrimSpace(infoText) != "" {
		for k, v := range ParseRedisInfoKV(infoText) {
			if !strings.HasPrefix(k, "db") {
				continue
			}
			for _, part := range strings.Split(v, ",") {
				if strings.HasPrefix(part, "keys=") {
					if n, perr := strconv.ParseInt(strings.TrimPrefix(part, "keys="), 10, 64); perr == nil {
						out[k] = n
					}
					break
				}
			}
		}
		if len(out) > 0 {
			return out, nil
		}
	}
	if n, derr := d.client.DBSize(ctx).Result(); derr == nil {
		dbName := strings.TrimSpace(d.profile.Database)
		if dbName == "" {
			dbName = fmt.Sprintf("db%d", d.cfg.DB)
		}
		out[dbName] = n
		return out, nil
	} else if err != nil {
		return nil, err
	}
	return out, nil
}

// SampleKeys runs a bounded SCAN across the single node or Cluster masters up to budget.
func (d *RedisDriver) SampleKeys(ctx context.Context, pattern string, budget int) ([]string, error) {
	return d.SampleKeysWithProgress(ctx, pattern, budget, nil)
}

// SampleKeysWithProgress runs a bounded SCAN across the single node or Cluster masters up to budget, invoking onProgress after each batch.
func (d *RedisDriver) SampleKeysWithProgress(ctx context.Context, pattern string, budget int, onProgress func(collected int)) ([]string, error) {
	if budget <= 0 {
		budget = d.cfg.ScanSampleBudget
	}
	if budget <= 0 {
		budget = 10000
	}
	if strings.TrimSpace(pattern) == "" {
		pattern = "*"
	}

	keys := make([]string, 0, min(budget, 1024))
	seen := make(map[string]struct{}, min(budget, 1024))

	if cc, ok := d.client.(*redis.ClusterClient); ok {
		var masterClients []*redis.Client
		_ = cc.ForEachMaster(ctx, func(_ context.Context, mc *redis.Client) error {
			masterClients = append(masterClients, mc)
			return nil
		})
		if len(masterClients) == 0 {
			masterClients = append(masterClients, nil)
		}
		perMaster := max(100, budget/len(masterClients))
		for _, mc := range masterClients {
			if mc == nil || len(keys) >= budget {
				continue
			}
			collected := 0
			var cursor uint64
			for collected < perMaster && len(keys) < budget {
				if ctx.Err() != nil {
					return keys, ctx.Err()
				}
				batch, next, err := mc.Scan(ctx, cursor, pattern, 500).Result()
				if err != nil {
					return keys, err
				}
				for _, k := range batch {
					if _, dup := seen[k]; dup {
						continue
					}
					seen[k] = struct{}{}
					keys = append(keys, k)
					collected++
					if collected >= perMaster || len(keys) >= budget {
						break
					}
				}
				if onProgress != nil {
					onProgress(len(keys))
				}
				cursor = next
				if cursor == 0 {
					break
				}
			}
		}
		sort.Strings(keys)
		return keys, nil
	}

	var cursor uint64
	for len(keys) < budget {
		if ctx.Err() != nil {
			return keys, ctx.Err()
		}
		batch, next, err := d.client.Scan(ctx, cursor, pattern, 500).Result()
		if err != nil {
			return keys, err
		}
		for _, k := range batch {
			if _, dup := seen[k]; dup {
				continue
			}
			seen[k] = struct{}{}
			keys = append(keys, k)
			if len(keys) >= budget {
				break
			}
		}
		if onProgress != nil {
			onProgress(len(keys))
		}
		cursor = next
		if cursor == 0 {
			break
		}
	}
	sort.Strings(keys)
	return keys, nil
}

func (d *RedisDriver) ListTables(ctx context.Context, schema string) ([]TableMeta, error) {
	keys, err := d.SampleKeys(ctx, "*", d.cfg.ScanSampleBudget)
	if err != nil {
		return nil, err
	}
	scope := strings.TrimSpace(schema)
	if scope == "" {
		scope, _ = ResolveRedisDBScope("", d.profile)
	}
	out := make([]TableMeta, len(keys))
	for i, k := range keys {
		out[i] = TableMeta{Schema: scope, Name: k}
	}
	return out, nil
}

func (d *RedisDriver) ListChildren(ctx context.Context, parent CatalogPath) ([]CatalogNode, error) {
	if parent.Catalog == "" {
		dbs, err := d.ListDatabases(ctx)
		if err != nil {
			return nil, err
		}
		keyCounts := map[string]string{}
		if ks, kerr := d.client.Info(ctx, "keyspace").Result(); kerr == nil {
			for k, v := range ParseRedisInfoKV(ks) {
				if strings.HasPrefix(k, "db") {
					for _, part := range strings.Split(v, ",") {
						if strings.HasPrefix(part, "keys=") {
							keyCounts[k] = strings.TrimPrefix(part, "keys=")
							break
						}
					}
				}
			}
		}
		nodes := make([]CatalogNode, 0, len(dbs))
		for _, dbName := range dbs {
			var badges []string
			if cnt := keyCounts[dbName]; cnt != "" {
				badges = append(badges, cnt+" keys")
			}
			nodes = append(nodes, CatalogNode{
				Path:        CatalogPath{Catalog: dbName, Kind: NodeDatabase, Name: dbName},
				DisplayName: dbName,
				Badges:      badges,
				HasChildren: true,
			})
		}
		return nodes, nil
	}

	keys, err := d.SampleKeys(ctx, "*", min(d.cfg.ScanSampleBudget, 2000))
	if err != nil {
		return nil, err
	}
	nodes := make([]CatalogNode, 0, len(keys))
	for _, k := range keys {
		nodes = append(nodes, CatalogNode{
			Path:        CatalogPath{Catalog: parent.Catalog, Kind: NodeKey, Name: k},
			DisplayName: k,
			Actions:     []string{"query", "inspect"},
		})
	}
	return nodes, nil
}

// CatalogFingerprint returns a stable digest so Redis TTL churn never spams catalog drift banners.
func (d *RedisDriver) CatalogFingerprint(_ context.Context, schema string) (CatalogFingerprint, error) {
	scope := strings.TrimSpace(schema)
	if scope == "" {
		scope, _ = ResolveRedisDBScope("", d.profile)
	}
	h := sha256.Sum256([]byte("redis-keyfold:" + d.profile.ID + ":" + scope))
	return CatalogFingerprint{
		TableCount:  0,
		Fingerprint: hex.EncodeToString(h[:12]),
	}, nil
}

func (d *RedisDriver) DescribeTable(ctx context.Context, schema, table string) (*TableDetail, error) {
	scope := strings.TrimSpace(schema)
	if scope == "" {
		scope, _ = ResolveRedisDBScope("", d.profile)
	}
	keyType, err := d.client.Type(ctx, table).Result()
	if err != nil {
		return nil, err
	}
	if keyType == "none" {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "driver.redis_key_not_found", table))
	}

	var estCount int64 = 1
	var cols []ColumnMeta
	var pk []string

	switch keyType {
	case "hash":
		if n, err := d.client.HLen(ctx, table).Result(); err == nil {
			estCount = n
		}
		pk = []string{"field"}
		cols = []ColumnMeta{
			{Name: "field", Type: "string", PrimaryKey: true, Nullable: false},
			{Name: "value", Type: "string", Nullable: true},
			{Name: "bytes", Type: "int", Nullable: true},
		}
	case "list":
		if n, err := d.client.LLen(ctx, table).Result(); err == nil {
			estCount = n
		}
		pk = []string{"index"}
		cols = []ColumnMeta{
			{Name: "index", Type: "int", PrimaryKey: true, Nullable: false},
			{Name: "value", Type: "string", Nullable: true},
		}
	case "set":
		if n, err := d.client.SCard(ctx, table).Result(); err == nil {
			estCount = n
		}
		pk = []string{"member"}
		cols = []ColumnMeta{
			{Name: "member", Type: "string", PrimaryKey: true, Nullable: false},
		}
	case "zset":
		if n, err := d.client.ZCard(ctx, table).Result(); err == nil {
			estCount = n
		}
		pk = []string{"member"}
		cols = []ColumnMeta{
			{Name: "rank", Type: "int", Nullable: false},
			{Name: "member", Type: "string", PrimaryKey: true, Nullable: false},
			{Name: "score", Type: "float", Nullable: false},
		}
	case "stream":
		if n, err := d.client.XLen(ctx, table).Result(); err == nil {
			estCount = n
		}
		pk = []string{"id"}
		cols = []ColumnMeta{
			{Name: "id", Type: "stream_id", PrimaryKey: true, Nullable: false},
			{Name: "fields", Type: "json", Nullable: true},
		}
	default:
		pk = []string{"key"}
		cols = []ColumnMeta{
			{Name: "key", Type: "string", PrimaryKey: true, Nullable: false},
			{Name: "value", Type: keyType, Nullable: true},
			{Name: "pttl", Type: "int", Nullable: true},
		}
	}

	return &TableDetail{
		Schema:       scope,
		Table:        table,
		Kind:         keyType,
		EstimatedRow: estCount,
		PrimaryKeys:  pk,
		UniqueKeys:   [][]string{},
		Columns:      cols,
		Indexes:      []IndexMeta{},
	}, nil
}

func (d *RedisDriver) AcquireConn(ctx context.Context, _ string) (*sql.Conn, int64, error) {
	return nil, 0, ErrNotSupported{
		Feature: FeatQueryTxManual,
		Reason:  i18n.T(ctx, "driver.cap_redis_no_tx_reason"),
		Fix:     i18n.T(ctx, "driver.cap_redis_no_tx_fix"),
		Locale:  i18n.FromContext(ctx),
	}
}

func (d *RedisDriver) CancelQuery(ctx context.Context, backendID int64) error {
	if backendID <= 0 {
		return nil
	}
	return d.KillConnection(ctx, backendID)
}

func (d *RedisDriver) KillConnection(ctx context.Context, backendID int64) error {
	if backendID <= 0 {
		return fmt.Errorf("%s", i18n.T(ctx, "driver.redis_invalid_client_id", backendID))
	}
	return d.client.Do(ctx, "CLIENT", "KILL", "ID", backendID).Err()
}

func (d *RedisDriver) Close() error {
	var firstErr error
	if d.client != nil {
		firstErr = d.client.Close()
	}
	if d.ownsTunnel && d.tunnel != nil {
		if err := d.tunnel.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}
