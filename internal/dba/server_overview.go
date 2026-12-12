package dba

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/haloka/TableFold/internal/driver"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// OverviewBadge represents a concise semantic pill shown in the Hero strip or feature flags bar.
type OverviewBadge struct {
	Label string `json:"label"`
	Tone  string `json:"tone"` // "ok" | "warn" | "danger" | "info" | "muted"
}

// OverviewKPI represents one top-row pulse metric card.
type OverviewKPI struct {
	Key       string  `json:"key"`
	Label     string  `json:"label"`
	Value     string  `json:"value"`
	Badge     string  `json:"badge,omitempty"`
	BadgeTone string  `json:"badgeTone,omitempty"`
	BarPct    float64 `json:"barPct"`
	BarTone   string  `json:"barTone"` // "ok" | "warn" | "danger" | "info" | "muted"
}

// OverviewKV represents one compact key/value row inside the 3-column archive cards.
type OverviewKV struct {
	Key      string `json:"key"`
	Label    string `json:"label"`
	Value    string `json:"value"`
	FullText string `json:"fullText,omitempty"`
	Tone     string `json:"tone,omitempty"`
	Copyable bool   `json:"copyable,omitempty"`
}

// OverviewSection represents one archive card ("server" | "memory" | "traffic").
type OverviewSection struct {
	ID       string       `json:"id"`
	Title    string       `json:"title"`
	LinkText string       `json:"linkText,omitempty"`
	LinkDest string       `json:"linkDest,omitempty"` // "settings" | "capacity" | "sessions" | "replication"
	Items    []OverviewKV `json:"items"`
}

// StatusCounterItem represents a raw server status metric for the Status tab (with optional numeric delta rate).
type StatusCounterItem struct {
	Name     string   `json:"name"`
	Category string   `json:"category"`
	Value    string   `json:"value"`
	NumValue *float64 `json:"numValue,omitempty"`
	Unit     string   `json:"unit,omitempty"` // "bytes" | "count" | "usec" | "pct"
}

// CommandStatItem represents one command frequency / latency breakdown row.
type CommandStatItem struct {
	Command   string   `json:"command"`
	Calls     int64    `json:"calls"`
	SharePct  float64  `json:"sharePct"`
	AvgUsec   *float64 `json:"avgUsec,omitempty"`
	TotalUsec *int64   `json:"totalUsec,omitempty"`
}

// DatabaseSummaryItem represents one database / keyspace / attached DB summary row.
type DatabaseSummaryItem struct {
	Name        string   `json:"name"`
	ObjectCount int64    `json:"objectCount"`
	Expires     *int64   `json:"expires,omitempty"`
	ImmortalPct *float64 `json:"immortalPct,omitempty"`
	AvgTTLMs    *int64   `json:"avgTtlMs,omitempty"`
	DataBytes   *int64   `json:"dataBytes,omitempty"`
	IndexBytes  *int64   `json:"indexBytes,omitempty"`
	TotalBytes  *int64   `json:"totalBytes,omitempty"`
	SharePct    float64  `json:"sharePct"`
	Charset     string   `json:"charset,omitempty"`
	Collation   string   `json:"collation,omitempty"`
	Owner       string   `json:"owner,omitempty"`
	ActiveConns *int64   `json:"activeConns,omitempty"`
	CacheHitPct *float64 `json:"cacheHitPct,omitempty"`
	Extra       string   `json:"extra,omitempty"`
}

// ServerOverviewReport holds the lightweight (<50ms target) instance pulse and environment archive.
type ServerOverviewReport struct {
	ConnID          string                `json:"connId"`
	Engine          driver.Dialect        `json:"engine"`
	Flavor          string                `json:"flavor,omitempty"`
	Version         string                `json:"version"`
	RawVersion      string                `json:"rawVersion,omitempty"`
	Topology        string                `json:"topology,omitempty"`
	RoleBadge       string                `json:"roleBadge,omitempty"`
	ReadOnly        bool                  `json:"readOnly"`
	TLSVersion      string                `json:"tlsVersion,omitempty"`
	ProtocolBadge   string                `json:"protocolBadge,omitempty"`
	HostDisplay     string                `json:"hostDisplay"`
	OS              string                `json:"os,omitempty"`
	Arch            string                `json:"arch,omitempty"`
	PID             string                `json:"pid,omitempty"`
	UptimeSec       int64                 `json:"uptimeSec"`
	ServerID        string                `json:"serverId,omitempty"`
	CollectedAt     string                `json:"collectedAt"`
	CollectedUnixMs int64                 `json:"collectedUnixMs"`
	DurationMs      int64                 `json:"durationMs"`
	DatabaseCount   int                   `json:"databaseCount"`
	VariableCount   int                   `json:"variableCount"`
	StatusCount     int                   `json:"statusCount"`
	ProcessCount    int                   `json:"processCount"`
	CommandCount    int                   `json:"commandCount"`
	KPIs            []OverviewKPI         `json:"kpis"`
	Sections        []OverviewSection     `json:"sections"`
	Flags           []OverviewBadge       `json:"flags"`
	Databases       []DatabaseSummaryItem `json:"databases"`
	DatabasesLoaded bool                  `json:"databasesLoaded"`
	DatabasesAt     string                `json:"databasesAt,omitempty"`
	Commands        []CommandStatItem     `json:"commands"`
	StatusCounters  []StatusCounterItem   `json:"statusCounters"`
	RateCounters    map[string]float64    `json:"rateCounters,omitempty"`
	Warnings        []string              `json:"warnings,omitempty"`
}

// ServerDatabasesReport holds the heavyweight per-database inventory (explicitly refreshed, never polled on auto-refresh).
type ServerDatabasesReport struct {
	ConnID      string                `json:"connId"`
	Engine      driver.Dialect        `json:"engine"`
	Databases   []DatabaseSummaryItem `json:"databases"`
	CollectedAt string                `json:"collectedAt"`
	DurationMs  int64                 `json:"durationMs"`
	Warnings    []string              `json:"warnings,omitempty"`
}

// CollectServerOverview collects lightweight in-memory status, server environment, commands, and KPIs.
func CollectServerOverview(ctx context.Context, drv driver.DBDriver) (*ServerOverviewReport, error) {
	start := time.Now()
	var (
		rep *ServerOverviewReport
		err error
	)
	switch drv.Dialect() {
	case driver.DialectMySQL, driver.DialectMariaDB:
		rep, err = collectMySQLServerOverview(ctx, drv)
	case driver.DialectRedis:
		rep, err = collectRedisServerOverview(ctx, drv)
	case driver.DialectPostgres:
		rep, err = collectPostgresServerOverview(ctx, drv)
	case driver.DialectMongoDB:
		rep, err = collectMongoServerOverview(ctx, drv)
	case driver.DialectSQLite:
		rep, err = collectSQLiteServerOverview(ctx, drv)
	default:
		return nil, fmt.Errorf("unsupported dialect for server overview: %s", drv.Dialect())
	}
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	rep.ConnID = drv.Profile().ID
	rep.CollectedAt = now.Format(time.RFC3339)
	rep.CollectedUnixMs = now.UnixMilli()
	rep.DurationMs = time.Since(start).Milliseconds()
	if rep.KPIs == nil {
		rep.KPIs = []OverviewKPI{}
	}
	if rep.Sections == nil {
		rep.Sections = []OverviewSection{}
	}
	if rep.Flags == nil {
		rep.Flags = []OverviewBadge{}
	}
	if rep.Databases == nil {
		rep.Databases = []DatabaseSummaryItem{}
	}
	if rep.Commands == nil {
		rep.Commands = []CommandStatItem{}
	}
	if rep.StatusCounters == nil {
		rep.StatusCounters = []StatusCounterItem{}
	}
	return rep, nil
}

// CollectServerDatabases collects per-database size and object summary (explicitly triggered / cached).
func CollectServerDatabases(ctx context.Context, drv driver.DBDriver) (*ServerDatabasesReport, error) {
	start := time.Now()
	var (
		rep *ServerDatabasesReport
		err error
	)
	switch drv.Dialect() {
	case driver.DialectMySQL, driver.DialectMariaDB:
		rep, err = collectMySQLServerDatabases(ctx, drv)
	case driver.DialectRedis:
		ov, oerr := collectRedisServerOverview(ctx, drv)
		if oerr != nil {
			return nil, oerr
		}
		rep = &ServerDatabasesReport{Engine: driver.DialectRedis, Databases: ov.Databases, Warnings: ov.Warnings}
	case driver.DialectPostgres:
		rep, err = collectPostgresServerDatabases(ctx, drv)
	case driver.DialectMongoDB:
		rep, err = collectMongoServerDatabases(ctx, drv)
	case driver.DialectSQLite:
		ov, oerr := collectSQLiteServerOverview(ctx, drv)
		if oerr != nil {
			return nil, oerr
		}
		rep = &ServerDatabasesReport{Engine: driver.DialectSQLite, Databases: ov.Databases, Warnings: ov.Warnings}
	default:
		return nil, fmt.Errorf("unsupported dialect for server databases: %s", drv.Dialect())
	}
	if err != nil {
		return nil, err
	}
	rep.ConnID = drv.Profile().ID
	rep.CollectedAt = time.Now().UTC().Format(time.RFC3339)
	rep.DurationMs = time.Since(start).Milliseconds()
	if rep.Databases == nil {
		rep.Databases = []DatabaseSummaryItem{}
	}
	return rep, nil
}

// ---------- Shared Formatting Helpers ----------

func formatOverviewUptime(sec int64) string {
	if sec <= 0 {
		return "0s"
	}
	days := sec / 86400
	rem := sec % 86400
	hrs := rem / 3600
	rem %= 3600
	mins := rem / 60
	secs := rem % 60
	if days > 0 {
		return fmt.Sprintf("%dd %02dh %02dm %02ds", days, hrs, mins, secs)
	}
	if hrs > 0 {
		return fmt.Sprintf("%dh %02dm %02ds", hrs, mins, secs)
	}
	if mins > 0 {
		return fmt.Sprintf("%dm %02ds", mins, secs)
	}
	return fmt.Sprintf("%ds", secs)
}

func formatCompactNumber(n int64) string {
	neg := n < 0
	if neg {
		n = -n
	}
	var out string
	switch {
	case n >= 1_000_000_000:
		out = fmt.Sprintf("%.2fB", float64(n)/1_000_000_000)
	case n >= 1_000_000:
		out = fmt.Sprintf("%.2fM", float64(n)/1_000_000)
	case n >= 10_000:
		out = fmt.Sprintf("%.1fK", float64(n)/1_000)
	default:
		out = strconv.FormatInt(n, 10)
	}
	if neg {
		return "-" + out
	}
	return out
}

func clampPct(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return math.Round(v*10) / 10
}

func firstField(s string) string {
	if fields := strings.Fields(s); len(fields) > 0 {
		return fields[0]
	}
	return ""
}

func parseInt64Default(s string) int64 {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	if v, err := strconv.ParseInt(s, 10, 64); err == nil {
		return v
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		return int64(f)
	}
	return 0
}

func parseFloat64Default(s string) (float64, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, false
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	return f, true
}

func numPtr(v float64) *float64 {
	x := v
	return &x
}

func int64Ptr(v int64) *int64 {
	x := v
	return &x
}

func float64Ptr(v float64) *float64 {
	x := v
	return &x
}

func hostPortDisplay(p driver.ConnectionProfile) string {
	if p.Dialect == driver.DialectSQLite {
		return p.NormalizedSQLiteConfig().FilePath
	}
	if p.Host != "" && p.Port > 0 {
		return fmt.Sprintf("%s:%d", p.Host, p.Port)
	}
	if p.Host != "" {
		return p.Host
	}
	if p.Mongo != nil && p.Mongo.URI != "" {
		return p.Mongo.URI
	}
	if p.Redis != nil && p.Redis.URI != "" {
		return p.Redis.URI
	}
	return "—"
}

// ---------- MySQL / MariaDB ----------

var mysqlOverviewVarNames = []string{
	"version", "version_comment", "version_compile_os", "version_compile_machine",
	"hostname", "port", "server_id", "server_uuid",
	"basedir", "datadir", "tmpdir",
	"character_set_server", "collation_server", "time_zone", "system_time_zone",
	"sql_mode", "transaction_isolation", "tx_isolation", "default_storage_engine",
	"lower_case_table_names", "max_connections",
	"innodb_buffer_pool_size", "innodb_buffer_pool_instances",
	"innodb_redo_log_capacity", "innodb_log_file_size", "innodb_log_files_in_group",
	"log_bin", "binlog_format", "binlog_expire_logs_seconds",
	"gtid_mode", "enforce_gtid_consistency",
	"slow_query_log", "long_query_time", "performance_schema",
	"tls_version", "have_ssl", "authentication_policy", "default_authentication_plugin",
	"read_only", "super_read_only", "table_open_cache",
}

func classifyMySQLStatus(name string) string {
	low := strings.ToLower(name)
	switch {
	case strings.HasPrefix(low, "com_"):
		return "Commands"
	case strings.HasPrefix(low, "innodb_"):
		return "InnoDB"
	case strings.HasPrefix(low, "threads_") || strings.Contains(low, "connect") || low == "max_used_connections":
		return "Connections"
	case strings.HasPrefix(low, "bytes_") || low == "questions" || low == "queries" || low == "slow_queries":
		return "Traffic"
	case strings.Contains(low, "tmp_") || strings.Contains(low, "lock") || strings.HasPrefix(low, "open_") || strings.HasPrefix(low, "table_open"):
		return "Temp/Locks"
	case strings.HasPrefix(low, "binlog_") || strings.HasPrefix(low, "rpl_") || strings.HasPrefix(low, "slave_") || strings.HasPrefix(low, "replica_"):
		return "Replication"
	default:
		return "Server"
	}
}

func buildMySQLCommandsFromStatus(statusMap map[string]string) []CommandStatItem {
	var items []CommandStatItem
	var totalCalls int64
	for k, v := range statusMap {
		if !strings.HasPrefix(k, "Com_") {
			continue
		}
		calls := parseInt64Default(v)
		if calls <= 0 {
			continue
		}
		cmd := strings.ToUpper(strings.TrimPrefix(k, "Com_"))
		items = append(items, CommandStatItem{Command: cmd, Calls: calls})
		totalCalls += calls
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].Calls != items[j].Calls {
			return items[i].Calls > items[j].Calls
		}
		return items[i].Command < items[j].Command
	})
	if totalCalls > 0 {
		for i := range items {
			items[i].SharePct = math.Round(float64(items[i].Calls)*1000/float64(totalCalls)) / 10
		}
	}
	return items
}

func buildMySQLGlobalVarsQuery(names []string) string {
	quoted := make([]string, 0, len(names))
	for _, name := range names {
		quoted = append(quoted, "'"+strings.ReplaceAll(name, "'", "''")+"'")
	}
	return fmt.Sprintf("SHOW GLOBAL VARIABLES WHERE Variable_name IN (%s)", strings.Join(quoted, ","))
}

func collectMySQLServerOverview(ctx context.Context, drv driver.DBDriver) (*ServerOverviewReport, error) {
	db := drv.RawDB()
	p := drv.Profile()
	var warnings []string
	statusMap := map[string]string{}
	statusCounters := make([]StatusCounterItem, 0, 128)

	rows, err := db.QueryContext(ctx, "SHOW GLOBAL STATUS")
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var k, v string
		if rows.Scan(&k, &v) != nil {
			continue
		}
		statusMap[k] = v
		item := StatusCounterItem{
			Name:     k,
			Category: classifyMySQLStatus(k),
			Value:    v,
		}
		if f, ok := parseFloat64Default(v); ok {
			item.NumValue = &f
			low := strings.ToLower(k)
			if strings.HasPrefix(low, "bytes_") {
				item.Unit = "bytes"
			} else if strings.Contains(low, "_time") {
				item.Unit = "usec"
			} else {
				item.Unit = "count"
			}
		}
		statusCounters = append(statusCounters, item)
	}
	if rErr := rows.Err(); rErr != nil {
		_ = rows.Close()
		return nil, rErr
	}
	_ = rows.Close()
	sort.Slice(statusCounters, func(i, j int) bool { return statusCounters[i].Name < statusCounters[j].Name })

	varsMap := map[string]string{}
	var varCount int
	_ = db.QueryRowContext(ctx, "SELECT COUNT(*) FROM performance_schema.global_variables").Scan(&varCount)
	if vRows, vErr := db.QueryContext(ctx, buildMySQLGlobalVarsQuery(mysqlOverviewVarNames)); vErr == nil {
		for vRows.Next() {
			var k, v string
			if vRows.Scan(&k, &v) == nil {
				varsMap[k] = v
			}
		}
		if err := vRows.Err(); err != nil {
			warnings = append(warnings, fmt.Sprintf("SHOW GLOBAL VARIABLES incomplete (%v)", err))
		}
		_ = vRows.Close()
	} else {
		warnings = append(warnings, fmt.Sprintf("SHOW GLOBAL VARIABLES unavailable (%v)", vErr))
	}
	if varCount == 0 {
		varCount = len(varsMap)
	}

	var dbCount int
	_ = db.QueryRowContext(ctx, "SELECT COUNT(*) FROM information_schema.SCHEMATA").Scan(&dbCount)
	if dbCount == 0 {
		dbCount = len(p.Databases)
	}

	var procCount int
	if pRows, pErr := db.QueryContext(ctx, "SHOW PROCESSLIST"); pErr == nil {
		for pRows.Next() {
			procCount++
		}
		_ = pRows.Close()
	} else {
		procCount = int(parseInt64Default(statusMap["Threads_connected"]))
	}

	ver := varsMap["version"]
	if ver == "" {
		_ = db.QueryRowContext(ctx, "SELECT VERSION()").Scan(&ver)
	}
	ver = firstNonEmpty(ver, p.ServerVersion, "MySQL")
	engine := drv.Dialect()
	if strings.Contains(strings.ToLower(ver), "mariadb") {
		engine = driver.DialectMariaDB
	}
	flavor := firstNonEmpty(varsMap["version_comment"], "MySQL Server")
	if engine == driver.DialectMariaDB && varsMap["version_comment"] == "" {
		flavor = "MariaDB Server"
	}
	osStr := firstNonEmpty(varsMap["version_compile_os"], "Linux")
	archStr := firstNonEmpty(varsMap["version_compile_machine"], "x86_64")
	uptime := parseInt64Default(statusMap["Uptime"])

	topo, replSummary, replTone := probeMySQLReplication(ctx, db)
	roleBadge := strings.ToUpper(topo)

	threadsConn := parseInt64Default(statusMap["Threads_connected"])
	threadsRun := parseInt64Default(statusMap["Threads_running"])
	maxUsedConn := parseInt64Default(statusMap["Max_used_connections"])
	maxConn := parseInt64Default(varsMap["max_connections"])
	if maxConn <= 0 {
		maxConn = 151
	}
	connPct := clampPct(float64(threadsConn) * 100 / float64(maxConn))

	poolSize := parseInt64Default(varsMap["innodb_buffer_pool_size"])
	poolInstances := firstNonEmpty(varsMap["innodb_buffer_pool_instances"], "1")
	pageSize := parseInt64Default(statusMap["Innodb_page_size"])
	if pageSize <= 0 {
		pageSize = 16384
	}
	pagesTotal := parseInt64Default(statusMap["Innodb_buffer_pool_pages_total"])
	pagesFree := parseInt64Default(statusMap["Innodb_buffer_pool_pages_free"])
	pagesDirty := parseInt64Default(statusMap["Innodb_buffer_pool_pages_dirty"])
	poolUsedPct := 0.0
	dirtyPct := 0.0
	if pagesTotal > 0 {
		poolUsedPct = clampPct(float64(pagesTotal-pagesFree) * 100 / float64(pagesTotal))
		dirtyPct = clampPct(float64(pagesDirty) * 100 / float64(pagesTotal))
	}
	poolUsedBytes := (pagesTotal - pagesFree) * pageSize
	if poolSize <= 0 && pagesTotal > 0 {
		poolSize = pagesTotal * pageSize
	}

	readReq := parseInt64Default(statusMap["Innodb_buffer_pool_read_requests"])
	reads := parseInt64Default(statusMap["Innodb_buffer_pool_reads"])
	hitRatio := 100.0
	if readReq+reads > 0 {
		hitRatio = math.Round(float64(readReq)*10000/float64(readReq+reads)) / 100
	}

	tmpTables := parseInt64Default(statusMap["Created_tmp_tables"])
	tmpDisk := parseInt64Default(statusMap["Created_tmp_disk_tables"])
	tmpDiskPct := 0.0
	if tmpTables > 0 {
		tmpDiskPct = math.Round(float64(tmpDisk)*1000/float64(tmpTables)) / 10
	}

	tblCacheHits := parseInt64Default(statusMap["Table_open_cache_hits"])
	tblCacheMiss := parseInt64Default(statusMap["Table_open_cache_misses"])
	tblCachePct := 100.0
	if tblCacheHits+tblCacheMiss > 0 {
		tblCachePct = math.Round(float64(tblCacheHits)*1000/float64(tblCacheHits+tblCacheMiss)) / 10
	}

	questions := parseInt64Default(statusMap["Questions"])
	commits := parseInt64Default(statusMap["Com_commit"])
	rollbacks := parseInt64Default(statusMap["Com_rollback"])
	bytesRecv := parseInt64Default(statusMap["Bytes_received"])
	bytesSent := parseInt64Default(statusMap["Bytes_sent"])
	slowQueries := parseInt64Default(statusMap["Slow_queries"])
	abortedConn := parseInt64Default(statusMap["Aborted_connects"])
	totalConn := parseInt64Default(statusMap["Connections"])
	rowLockWaits := parseInt64Default(statusMap["Innodb_row_lock_waits"])
	rowLockAvgMs := parseInt64Default(statusMap["Innodb_row_lock_time_avg"])

	qpsAvg := 0.0
	tpsAvg := 0.0
	inAvg := int64(0)
	outAvg := int64(0)
	if uptime > 0 {
		qpsAvg = math.Round(float64(questions)*10/float64(uptime)) / 10
		tpsAvg = math.Round(float64(commits+rollbacks)*10/float64(uptime)) / 10
		inAvg = bytesRecv / uptime
		outAvg = bytesSent / uptime
	}

	redoCap := parseInt64Default(varsMap["innodb_redo_log_capacity"])
	if redoCap <= 0 {
		redoCap = parseInt64Default(varsMap["innodb_log_file_size"]) * parseInt64Default(varsMap["innodb_log_files_in_group"])
	}

	readOnlyFlag := p.ReadOnly || strings.EqualFold(varsMap["read_only"], "ON") || strings.EqualFold(varsMap["super_read_only"], "ON")

	cmds := buildMySQLCommandsFromStatus(statusMap)

	portStr := varsMap["port"]
	if portStr == "" && p.Port > 0 {
		portStr = strconv.Itoa(p.Port)
	}
	if portStr == "" {
		portStr = "3306"
	}
	slowThresh := strings.TrimSpace(varsMap["long_query_time"])
	if slowThresh == "" {
		slowThresh = "1"
	} else if f, ok := parseFloat64Default(slowThresh); ok {
		slowThresh = strconv.FormatFloat(f, 'f', -1, 64)
	}

	tlsVer := firstNonEmpty(varsMap["tls_version"], varsMap["have_ssl"], "—")
	sqlMode := varsMap["sql_mode"]
	strictMode := strings.Contains(sqlMode, "STRICT_TRANS_TABLES") || strings.Contains(sqlMode, "STRICT_ALL_TABLES")

	tzDisplay := firstNonEmpty(varsMap["time_zone"], "SYSTEM")
	if sysTZ := varsMap["system_time_zone"]; sysTZ != "" && !strings.Contains(tzDisplay, sysTZ) {
		tzDisplay = fmt.Sprintf("%s (%s)", tzDisplay, sysTZ)
	}
	txIso := firstNonEmpty(varsMap["transaction_isolation"], varsMap["tx_isolation"], "REPEATABLE-READ")
	binlogMode := firstNonEmpty(varsMap["binlog_format"], "OFF")
	if strings.EqualFold(varsMap["log_bin"], "OFF") {
		binlogMode = "OFF"
	} else if expSec := parseInt64Default(varsMap["binlog_expire_logs_seconds"]); expSec > 0 {
		binlogMode = fmt.Sprintf("%s · %dd retain", binlogMode, expSec/86400)
	}
	gtidMode := firstNonEmpty(varsMap["gtid_mode"], "OFF")
	if enforce := varsMap["enforce_gtid_consistency"]; enforce != "" && gtidMode != "OFF" {
		gtidMode = fmt.Sprintf("%s (%s)", gtidMode, enforce)
	}
	authPlugin := firstNonEmpty(varsMap["authentication_policy"], varsMap["default_authentication_plugin"], "mysql_native_password")

	kpis := []OverviewKPI{
		{
			Key: "qps", Label: "QPS / TPS (avg)",
			Value: fmt.Sprintf("%.0f / %.0f", qpsAvg, tpsAvg),
			Badge: fmt.Sprintf("Total %s", formatCompactNumber(questions)), BadgeTone: "info",
			BarPct: math.Min(100, math.Max(12, qpsAvg/50)), BarTone: "ok",
		},
		{
			Key: "connections", Label: "Connections / Max",
			Value: fmt.Sprintf("%d / %d", threadsConn, maxConn),
			Badge: fmt.Sprintf("%.1f%% · %d running", connPct, threadsRun),
			BadgeTone: func() string {
				if connPct >= 85 {
					return "danger"
				}
				if connPct >= 65 {
					return "warn"
				}
				return "info"
			}(),
			BarPct: connPct, BarTone: func() string {
				if connPct >= 85 {
					return "danger"
				}
				if connPct >= 65 {
					return "warn"
				}
				return "info"
			}(),
		},
		{
			Key: "buffer_pool", Label: "InnoDB Buffer Pool",
			Value: fmt.Sprintf("%s / %s", fmtBytesHuman(poolUsedBytes), fmtBytesHuman(poolSize)),
			Badge: fmt.Sprintf("%.1f%% · dirty %.1f%%", poolUsedPct, dirtyPct),
			BadgeTone: func() string {
				if dirtyPct > 25 {
					return "warn"
				}
				return "ok"
			}(),
			BarPct: poolUsedPct, BarTone: "ok",
		},
		{
			Key: "hit_ratio", Label: "Buffer Pool Hit Rate",
			Value: fmt.Sprintf("%.2f%%", hitRatio),
			Badge: func() string {
				if hitRatio >= 99 {
					return "Optimal ≥99%"
				}
				if hitRatio >= 95 {
					return "Normal"
				}
				return "Low Cache Hit"
			}(),
			BadgeTone: func() string {
				if hitRatio >= 99 {
					return "ok"
				}
				if hitRatio >= 95 {
					return "warn"
				}
				return "danger"
			}(),
			BarPct: hitRatio, BarTone: func() string {
				if hitRatio >= 99 {
					return "ok"
				}
				if hitRatio >= 95 {
					return "warn"
				}
				return "danger"
			}(),
		},
		{
			Key: "network", Label: "Network I/O (In / Out)",
			Value: fmt.Sprintf("%s/s / %s/s", fmtBytesHuman(inAvg), fmtBytesHuman(outAvg)),
			Badge: fmt.Sprintf("Total ↑%s", fmtBytesHuman(bytesSent)), BadgeTone: "info",
			BarPct: 48, BarTone: "info",
		},
	}

	sections := []OverviewSection{
		{
			ID: "server", Title: "Server & System Environment", LinkText: "Variables ↗", LinkDest: "settings",
			Items: []OverviewKV{
				{Key: "version", Label: "Version", Value: ver, FullText: ver + " (" + flavor + ")", Copyable: true},
				{Key: "flavor", Label: "Distribution / Arch", Value: fmt.Sprintf("%s · %s", flavor, archStr), FullText: flavor + " · " + archStr},
				{Key: "os", Label: "Operating System", Value: osStr, FullText: osStr, Tone: "ok", Copyable: true},
				{Key: "host", Label: "Host / Port", Value: fmt.Sprintf("%s : %s", firstNonEmpty(varsMap["hostname"], p.Host, "localhost"), portStr), Copyable: true},
				{Key: "server_uuid", Label: "Server UUID", Value: firstNonEmpty(varsMap["server_uuid"], varsMap["server_id"], "—"), Copyable: true},
				{Key: "uptime", Label: "Uptime", Value: formatOverviewUptime(uptime)},
				{Key: "charset", Label: "Charset / TimeZone", Value: fmt.Sprintf("%s · %s", firstNonEmpty(varsMap["character_set_server"], "utf8mb4"), tzDisplay)},
				{Key: "datadir", Label: "Data Directory", Value: firstNonEmpty(varsMap["datadir"], varsMap["basedir"], "—"), FullText: varsMap["datadir"], Copyable: true},
			},
		},
		{
			ID: "memory", Title: "Memory & InnoDB Engine", LinkText: "Capacity ↗", LinkDest: "capacity",
			Items: []OverviewKV{
				{Key: "bp_cfg", Label: "Buffer Pool Config", Value: fmt.Sprintf("%s (%s inst)", fmtBytesHuman(poolSize), poolInstances)},
				{Key: "bp_hit", Label: "Hit / Dirty Ratio", Value: fmt.Sprintf("%.2f%% / %.1f%%", hitRatio, dirtyPct), Tone: func() string {
					if hitRatio >= 99 {
						return "ok"
					}
					return "warn"
				}()},
				{Key: "redo", Label: "Redo Log Capacity", Value: fmtBytesHuman(redoCap)},
				{Key: "tmp_disk", Label: "Tmp Disk Tables %", Value: fmt.Sprintf("%.2f%% (%s)", tmpDiskPct, formatCompactNumber(tmpDisk)), Tone: func() string {
					if tmpDiskPct > 15 {
						return "warn"
					}
					return "ok"
				}()},
				{Key: "tbl_cache", Label: "Table Open Cache Hit", Value: fmt.Sprintf("%.1f%% (cap %s)", tblCachePct, firstNonEmpty(varsMap["table_open_cache"], "—"))},
				{Key: "row_lock", Label: "Row Lock Waits / Avg", Value: fmt.Sprintf("%s · %d ms", formatCompactNumber(rowLockWaits), rowLockAvgMs)},
				{Key: "isolation", Label: "Engine / Isolation", Value: fmt.Sprintf("%s · %s", firstNonEmpty(varsMap["default_storage_engine"], "InnoDB"), txIso)},
				{Key: "open_tables", Label: "Open Tables / Files", Value: fmt.Sprintf("%s / %s", firstNonEmpty(statusMap["Open_tables"], "0"), firstNonEmpty(statusMap["Open_files"], "0"))},
			},
		},
		{
			ID: "traffic", Title: "Connections, Traffic & HA", LinkText: "Sessions · Repl ↗", LinkDest: "sessions",
			Items: []OverviewKV{
				{Key: "threads", Label: "Active / Conn / Peak", Value: fmt.Sprintf("%d / %d / %d", threadsRun, threadsConn, maxUsedConn)},
				{Key: "conn_hist", Label: "Total / Aborted Conn", Value: fmt.Sprintf("%s / %s", formatCompactNumber(totalConn), formatCompactNumber(abortedConn))},
				{Key: "queries", Label: "Queries / Slow", Value: fmt.Sprintf("%s / %d (>%ss)", formatCompactNumber(questions), slowQueries, slowThresh), Tone: func() string {
					if slowQueries > 0 {
						return "warn"
					}
					return "ok"
				}()},
				{Key: "topology", Label: "Replication Topology", Value: replSummary, Tone: replTone},
				{Key: "binlog", Label: "Binlog Mode", Value: binlogMode},
				{Key: "gtid", Label: "GTID Mode", Value: gtidMode, Tone: func() string {
					if strings.HasPrefix(strings.ToUpper(gtidMode), "ON") {
						return "ok"
					}
					return "muted"
				}()},
				{Key: "auth_tls", Label: "Auth / TLS", Value: fmt.Sprintf("%s · %s", authPlugin, tlsVer)},
				{Key: "tx_ops", Label: "Commits / Rollbacks", Value: fmt.Sprintf("%s / %s", formatCompactNumber(commits), formatCompactNumber(rollbacks))},
			},
		},
	}

	flags := []OverviewBadge{
		{Label: fmt.Sprintf("GTID %s", firstNonEmpty(varsMap["gtid_mode"], "OFF")), Tone: func() string {
			if strings.EqualFold(varsMap["gtid_mode"], "ON") {
				return "ok"
			}
			return "muted"
		}()},
		{Label: func() string {
			if strings.EqualFold(varsMap["log_bin"], "OFF") {
				return "Binlog OFF"
			}
			return fmt.Sprintf("Binlog %s", firstNonEmpty(varsMap["binlog_format"], "ON"))
		}(), Tone: func() string {
			if strings.EqualFold(varsMap["log_bin"], "OFF") {
				return "muted"
			}
			if strings.EqualFold(varsMap["binlog_format"], "ROW") {
				return "ok"
			}
			return "warn"
		}()},
		{Label: fmt.Sprintf("TLS %s", tlsVer), Tone: func() string {
			if strings.Contains(tlsVer, "TLS") || strings.EqualFold(tlsVer, "YES") {
				return "ok"
			}
			return "muted"
		}()},
		{Label: fmt.Sprintf("PerfSchema %s", firstNonEmpty(varsMap["performance_schema"], "OFF")), Tone: func() string {
			if strings.EqualFold(varsMap["performance_schema"], "ON") {
				return "ok"
			}
			return "warn"
		}()},
		{Label: fmt.Sprintf("SlowLog %s (%ss)", firstNonEmpty(varsMap["slow_query_log"], "OFF"), firstNonEmpty(varsMap["long_query_time"], "10")), Tone: func() string {
			if strings.EqualFold(varsMap["slow_query_log"], "ON") {
				return "ok"
			}
			return "muted"
		}()},
		{Label: fmt.Sprintf("lower_case=%s", firstNonEmpty(varsMap["lower_case_table_names"], "0")), Tone: "muted"},
	}
	if !strictMode {
		flags = append(flags, OverviewBadge{Label: "⚠ sql_mode missing STRICT_TRANS_TABLES", Tone: "warn"})
	} else {
		flags = append(flags, OverviewBadge{Label: "STRICT SQL Mode", Tone: "ok"})
	}

	return &ServerOverviewReport{
		Engine:        engine,
		Flavor:        flavor,
		Version:       ver,
		RawVersion:    ver,
		Topology:      topo,
		RoleBadge:     roleBadge,
		ReadOnly:      readOnlyFlag,
		TLSVersion:    tlsVer,
		HostDisplay:   hostPortDisplay(p),
		OS:            osStr,
		Arch:          archStr,
		UptimeSec:     uptime,
		ServerID:      firstNonEmpty(varsMap["server_id"], varsMap["server_uuid"]),
		DatabaseCount: dbCount,
		VariableCount: varCount,
		StatusCount:   len(statusCounters),
		ProcessCount:  procCount,
		CommandCount:  len(cmds),
		KPIs:          kpis,
		Sections:      sections,
		Flags:         flags,
		Commands:      cmds,
		StatusCounters: statusCounters,
		RateCounters: map[string]float64{
			"qps":       float64(questions),
			"tps":       float64(commits + rollbacks),
			"bytes_in":  float64(bytesRecv),
			"bytes_out": float64(bytesSent),
		},
		Warnings: warnings,
	}, nil
}

func probeMySQLReplication(ctx context.Context, db *sql.DB) (topo, summary, tone string) {
	for _, q := range []string{"SHOW REPLICA STATUS", "SHOW SLAVE STATUS"} {
		rows, err := db.QueryContext(ctx, q)
		if err != nil {
			continue
		}
		cols, _ := rows.Columns()
		if rows.Next() {
			vals := make([]sql.NullString, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			summary = "REPLICA"
			tone = "ok"
			if rows.Scan(ptrs...) == nil {
				for i, c := range cols {
					if strings.EqualFold(c, "Seconds_Behind_Source") || strings.EqualFold(c, "Seconds_Behind_Master") {
						if vals[i].Valid {
							lag := parseInt64Default(vals[i].String)
							summary = fmt.Sprintf("REPLICA · lag %ds", lag)
							if lag > 5 {
								tone = "warn"
							}
						}
						break
					}
				}
			}
			_ = rows.Close()
			return "replica", summary, tone
		}
		_ = rows.Close()
	}

	if rows, err := db.QueryContext(ctx, "SHOW REPLICAS"); err == nil {
		cnt := 0
		for rows.Next() {
			cnt++
		}
		_ = rows.Close()
		if cnt > 0 {
			return "primary", fmt.Sprintf("PRIMARY · %d Replicas", cnt), "ok"
		}
	}
	return "standalone", "STANDALONE", "ok"
}

func collectMySQLServerDatabases(ctx context.Context, drv driver.DBDriver) (*ServerDatabasesReport, error) {
	db := drv.RawDB()
	var items []DatabaseSummaryItem
	var warnings []string

	q := `
		SELECT
			s.SCHEMA_NAME,
			COALESCE(s.DEFAULT_CHARACTER_SET_NAME, ''),
			COALESCE(s.DEFAULT_COLLATION_NAME, ''),
			COUNT(t.TABLE_NAME),
			COALESCE(SUM(t.DATA_LENGTH), 0),
			COALESCE(SUM(t.INDEX_LENGTH), 0)
		FROM information_schema.SCHEMATA s
		LEFT JOIN information_schema.TABLES t ON t.TABLE_SCHEMA = s.SCHEMA_NAME
		GROUP BY s.SCHEMA_NAME, s.DEFAULT_CHARACTER_SET_NAME, s.DEFAULT_COLLATION_NAME
		ORDER BY COALESCE(SUM(COALESCE(t.DATA_LENGTH, 0) + COALESCE(t.INDEX_LENGTH, 0)), 0) DESC, s.SCHEMA_NAME ASC`
	rows, err := db.QueryContext(ctx, q)
	if err == nil {
		var grandTotal int64
		for rows.Next() {
			var name, cs, col string
			var tblCnt, dataB, idxB int64
			if rows.Scan(&name, &cs, &col, &tblCnt, &dataB, &idxB) != nil {
				continue
			}
			tot := dataB + idxB
			grandTotal += tot
			items = append(items, DatabaseSummaryItem{
				Name:        name,
				ObjectCount: tblCnt,
				DataBytes:   int64Ptr(dataB),
				IndexBytes:  int64Ptr(idxB),
				TotalBytes:  int64Ptr(tot),
				Charset:     cs,
				Collation:   col,
			})
		}
		if rErr := rows.Err(); rErr != nil {
			_ = rows.Close()
			return nil, rErr
		}
		_ = rows.Close()
		if grandTotal > 0 {
			for i := range items {
				if items[i].TotalBytes != nil {
					items[i].SharePct = math.Round(float64(*items[i].TotalBytes)*1000/float64(grandTotal)) / 10
				}
			}
		}
		return &ServerDatabasesReport{Engine: drv.Dialect(), Databases: items, Warnings: warnings}, nil
	}

	warnings = append(warnings, fmt.Sprintf("information_schema.TABLES aggregation unavailable (%v); showing database names only", err))
	if dRows, derr := db.QueryContext(ctx, "SHOW DATABASES"); derr == nil {
		for dRows.Next() {
			var name string
			if dRows.Scan(&name) == nil {
				items = append(items, DatabaseSummaryItem{Name: name})
			}
		}
		_ = dRows.Close()
	}
	return &ServerDatabasesReport{Engine: drv.Dialect(), Databases: items, Warnings: warnings}, nil
}

// ---------- Redis / Valkey ----------

// parseRedisInfoSections parses Redis INFO output while preserving section categories (# Server, # Memory, etc.).
func parseRedisInfoSections(infoText string) (kv map[string]string, ordered []StatusCounterItem) {
	kv = map[string]string{}
	section := "Server"
	for _, raw := range strings.Split(infoText, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "#") {
			section = strings.TrimSpace(strings.TrimPrefix(line, "#"))
			if section == "" {
				section = "Server"
			}
			continue
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		kv[k] = v

		item := StatusCounterItem{
			Name:     k,
			Category: section,
			Value:    v,
		}
		if f, ok := parseFloat64Default(v); ok {
			item.NumValue = &f
			low := strings.ToLower(k)
			switch {
			case strings.Contains(low, "bytes") || (strings.Contains(low, "memory") &&
				!strings.Contains(low, "ratio") &&
				!strings.Contains(low, "policy") &&
				!strings.Contains(low, "human") &&
				!strings.Contains(low, "samples") &&
				!strings.Contains(low, "count") &&
				!strings.Contains(low, "perc") &&
				!strings.Contains(low, "enabled") &&
				!strings.Contains(low, "active")):
				item.Unit = "bytes"
			case strings.Contains(low, "usec"):
				item.Unit = "usec"
			default:
				item.Unit = "count"
			}
		}
		ordered = append(ordered, item)
	}
	return kv, ordered
}

func parseRedisCommandStats(kv map[string]string) []CommandStatItem {
	var out []CommandStatItem
	var totalCalls int64
	for k, v := range kv {
		if !strings.HasPrefix(k, "cmdstat_") {
			continue
		}
		cmd := strings.ToUpper(strings.TrimPrefix(k, "cmdstat_"))
		var calls, usec int64
		var avg float64
		for _, part := range strings.Split(v, ",") {
			pk, pv, ok := strings.Cut(part, "=")
			if !ok {
				continue
			}
			switch strings.TrimSpace(pk) {
			case "calls":
				calls = parseInt64Default(pv)
			case "usec":
				usec = parseInt64Default(pv)
			case "usec_per_call":
				avg, _ = parseFloat64Default(pv)
			}
		}
		if calls <= 0 {
			continue
		}
		out = append(out, CommandStatItem{
			Command:   cmd,
			Calls:     calls,
			AvgUsec:   float64Ptr(avg),
			TotalUsec: int64Ptr(usec),
		})
		totalCalls += calls
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Calls != out[j].Calls {
			return out[i].Calls > out[j].Calls
		}
		return out[i].Command < out[j].Command
	})
	if totalCalls > 0 {
		for i := range out {
			out[i].SharePct = math.Round(float64(out[i].Calls)*1000/float64(totalCalls)) / 10
		}
	}
	return out
}

func collectRedisServerOverview(ctx context.Context, drv driver.DBDriver) (*ServerOverviewReport, error) {
	rd, ok := drv.(*driver.RedisDriver)
	if !ok {
		return nil, fmt.Errorf("not a Redis driver")
	}
	infoText, err := rd.Client().Info(ctx, "all").Result()
	if err != nil {
		return nil, err
	}
	kv, counters := parseRedisInfoSections(infoText)
	hasCmdStats := false
	for k := range kv {
		if strings.HasPrefix(k, "cmdstat_") {
			hasCmdStats = true
			break
		}
	}
	if !hasCmdStats {
		if csText, csErr := rd.Client().Info(ctx, "commandstats").Result(); csErr == nil {
			csKV, csItems := parseRedisInfoSections(csText)
			for k, v := range csKV {
				kv[k] = v
			}
			counters = append(counters, csItems...)
		}
	}

	var configCount int
	if cfgMap, cfgErr := rd.Client().ConfigGet(ctx, "*").Result(); cfgErr == nil {
		configCount = len(cfgMap)
		if kv["maxmemory"] == "" && cfgMap["maxmemory"] != "" {
			kv["maxmemory"] = cfgMap["maxmemory"]
		}
		if kv["maxmemory_policy"] == "" && cfgMap["maxmemory-policy"] != "" {
			kv["maxmemory_policy"] = cfgMap["maxmemory-policy"]
		}
		if kv["appendonly"] == "" && cfgMap["appendonly"] != "" {
			kv["appendonly"] = cfgMap["appendonly"]
		}
	}

	p := drv.Profile()
	cfg := rd.Config()
	rep := buildRedisOverviewFromInfo(p, cfg, kv, counters, configCount)
	return rep, nil
}

// buildRedisOverviewFromInfo constructs the Redis ServerOverviewReport from parsed INFO sections (pure & unit-testable).
func buildRedisOverviewFromInfo(
	p driver.ConnectionProfile,
	cfg driver.RedisConfig,
	kv map[string]string,
	counters []StatusCounterItem,
	configCount int,
) *ServerOverviewReport {
	flavor := "Redis"
	ver := kv["redis_version"]
	if kv["valkey_version"] != "" {
		flavor = "Valkey"
		ver = kv["valkey_version"]
	}
	if ver == "" {
		ver = firstNonEmpty(p.ServerVersion, "7.x")
	}
	mode := firstNonEmpty(kv["redis_mode"], cfg.Mode, "standalone")
	archBits := firstNonEmpty(kv["arch_bits"], "64")
	role := firstNonEmpty(kv["role"], "master")
	topo := "standalone"
	if role == "master" {
		topo = "primary"
	} else if role == "slave" {
		topo = "replica"
	}

	usedMem := parseInt64Default(kv["used_memory"])
	usedRSS := parseInt64Default(kv["used_memory_rss"])
	usedPeak := parseInt64Default(kv["used_memory_peak"])
	usedDataset := parseInt64Default(kv["used_memory_dataset"])
	usedOverhead := parseInt64Default(kv["used_memory_overhead"])
	usedLua := parseInt64Default(kv["used_memory_lua"])
	maxMem := parseInt64Default(kv["maxmemory"])
	maxPolicy := firstNonEmpty(kv["maxmemory_policy"], "noeviction")
	fragRatio, _ := parseFloat64Default(kv["mem_fragmentation_ratio"])
	if fragRatio == 0 && usedMem > 0 && usedRSS > 0 {
		fragRatio = math.Round(float64(usedRSS)*100/float64(usedMem)) / 100
	}

	opsPerSec := parseInt64Default(kv["instantaneous_ops_per_sec"])
	inKbps, _ := parseFloat64Default(kv["instantaneous_input_kbps"])
	outKbps, _ := parseFloat64Default(kv["instantaneous_output_kbps"])
	hits := parseInt64Default(kv["keyspace_hits"])
	misses := parseInt64Default(kv["keyspace_misses"])
	hitRate := 100.0
	if hits+misses > 0 {
		hitRate = math.Round(float64(hits)*1000/float64(hits+misses)) / 10
	}

	connClients := parseInt64Default(kv["connected_clients"])
	blockedClients := parseInt64Default(kv["blocked_clients"])
	maxClients := parseInt64Default(kv["maxclients"])
	if maxClients <= 0 {
		maxClients = 10000
	}
	totalConns := parseInt64Default(kv["total_connections_received"])
	rejectedConns := parseInt64Default(kv["rejected_connections"])
	totalCmds := parseInt64Default(kv["total_commands_processed"])
	expiredKeys := parseInt64Default(kv["expired_keys"])
	evictedKeys := parseInt64Default(kv["evicted_keys"])
	uptime := parseInt64Default(kv["uptime_in_seconds"])

	memPct := 18.0
	memVal := fmtBytesHuman(usedMem)
	memBadge := fmt.Sprintf("Peak %s · %s", fmtBytesHuman(usedPeak), maxPolicy)
	if maxMem > 0 {
		memPct = clampPct(float64(usedMem) * 100 / float64(maxMem))
		memVal = fmt.Sprintf("%s / %s", fmtBytesHuman(usedMem), fmtBytesHuman(maxMem))
		memBadge = fmt.Sprintf("%.1f%% · %s", memPct, maxPolicy)
	}

	kpis := []OverviewKPI{
		{
			Key: "ops", Label: "Instantaneous OPS",
			Value: fmt.Sprintf("%s ops/s", formatCompactNumber(opsPerSec)),
			Badge: fmt.Sprintf("Total %s", formatCompactNumber(totalCmds)), BadgeTone: "info",
			BarPct: math.Min(100, math.Max(10, float64(opsPerSec)/200)), BarTone: "info",
		},
		{
			Key: "memory", Label: "Used Memory / Max",
			Value: memVal, Badge: memBadge,
			BadgeTone: func() string {
				if memPct >= 85 {
					return "danger"
				}
				if memPct >= 70 {
					return "warn"
				}
				return "ok"
			}(),
			BarPct: memPct,
			BarTone: func() string {
				if memPct >= 85 {
					return "danger"
				}
				if memPct >= 70 {
					return "warn"
				}
				return "ok"
			}(),
		},
		{
			Key: "frag", Label: "Fragmentation Ratio",
			Value: fmt.Sprintf("%.2f", fragRatio),
			Badge: fmt.Sprintf("RSS %s", fmtBytesHuman(usedRSS)),
			BadgeTone: func() string {
				if fragRatio > 1.5 {
					return "warn"
				}
				return "ok"
			}(),
			BarPct: clampPct(fragRatio * 35),
			BarTone: func() string {
				if fragRatio > 1.5 {
					return "warn"
				}
				return "ok"
			}(),
		},
		{
			Key: "hit_rate", Label: "Keyspace Hit Rate",
			Value: fmt.Sprintf("%.1f%%", hitRate),
			Badge: fmt.Sprintf("%s hit", formatCompactNumber(hits)),
			BadgeTone: func() string {
				if hitRate >= 90 {
					return "ok"
				}
				if hitRate >= 75 {
					return "warn"
				}
				return "danger"
			}(),
			BarPct: hitRate, BarTone: func() string {
				if hitRate >= 90 {
					return "ok"
				}
				if hitRate >= 75 {
					return "warn"
				}
				return "danger"
			}(),
		},
		{
			Key: "clients", Label: "Connected Clients",
			Value: fmt.Sprintf("%d / %s", connClients, formatCompactNumber(maxClients)),
			Badge: fmt.Sprintf("Blocked %d", blockedClients),
			BadgeTone: func() string {
				if blockedClients > 0 {
					return "warn"
				}
				return "ok"
			}(),
			BarPct: clampPct(float64(connClients) * 100 / float64(maxClients)), BarTone: "ok",
		},
	}

	rdbStatus := firstNonEmpty(kv["rdb_last_bgsave_status"], "ok")
	rdbAgo := formatOverviewUptime(parseInt64Default(kv["rdb_last_save_time_elapsed"]))
	if kv["rdb_last_save_time_elapsed"] == "" {
		if ts := parseInt64Default(kv["rdb_last_save_time"]); ts > 0 {
			rdbAgo = formatOverviewUptime(time.Now().Unix() - ts)
		}
	}
	rdbChanges := parseInt64Default(kv["rdb_changes_since_last_save"])
	aofOn := kv["aof_enabled"] == "1"
	aofSize := parseInt64Default(kv["aof_current_size"])
	forkUsec := parseInt64Default(kv["latest_fork_usec"])

	replVal := fmt.Sprintf("%s · %d replicas", role, parseInt64Default(kv["connected_slaves"]))
	if role == "slave" {
		replVal = fmt.Sprintf("replica of %s:%s (%s)", kv["master_host"], kv["master_port"], kv["master_link_status"])
	} else if mode == "cluster" {
		replVal = fmt.Sprintf("cluster · %s", firstNonEmpty(kv["cluster_enabled"], "1"))
	}

	osFull := firstNonEmpty(kv["os"], "Linux")
	sections := []OverviewSection{
		{
			ID: "server", Title: "Server & System Environment", LinkText: "CONFIG ↗", LinkDest: "settings",
			Items: []OverviewKV{
				{Key: "version", Label: flavor + " Version", Value: fmt.Sprintf("%s (%s)", ver, mode), Copyable: true},
				{Key: "os", Label: "OS Kernel", Value: osFull, FullText: osFull, Tone: "ok", Copyable: true},
				{Key: "arch_gcc", Label: "Arch / Compiler", Value: fmt.Sprintf("%s-bit · GCC %s", archBits, firstNonEmpty(kv["gcc_version"], "—"))},
				{Key: "pid_port", Label: "PID / TCP Port", Value: fmt.Sprintf("%s · TCP %s", firstNonEmpty(kv["process_id"], "—"), firstNonEmpty(kv["tcp_port"], strconv.Itoa(p.Port))), Copyable: true},
				{Key: "uptime", Label: "Uptime", Value: formatOverviewUptime(uptime)},
				{Key: "event_loop", Label: "Event Loop / HZ", Value: fmt.Sprintf("%s · hz=%s · io=%s", firstNonEmpty(kv["multiplexing_api"], "epoll"), firstNonEmpty(kv["hz"], "10"), firstNonEmpty(kv["io_threads_active"], "1"))},
				{Key: "allocator", Label: "Memory Allocator", Value: firstNonEmpty(kv["mem_allocator"], "jemalloc")},
				{Key: "config_file", Label: "Config File", Value: firstNonEmpty(kv["config_file"], "(default)"), FullText: kv["config_file"], Copyable: kv["config_file"] != ""},
			},
		},
		{
			ID: "memory", Title: "Memory & Persistence", LinkText: "BigKey / Memory ↗", LinkDest: "capacity",
			Items: []OverviewKV{
				{Key: "used_rss", Label: "Used / RSS Memory", Value: fmt.Sprintf("%s / %s", fmtBytesHuman(usedMem), fmtBytesHuman(usedRSS))},
				{Key: "peak", Label: "Peak Memory", Value: fmtBytesHuman(usedPeak)},
				{Key: "dataset", Label: "Dataset / Overhead", Value: fmt.Sprintf("%s / %s", fmtBytesHuman(usedDataset), fmtBytesHuman(usedOverhead))},
				{Key: "lua", Label: "Lua Script Memory", Value: fmtBytesHuman(usedLua)},
				{Key: "maxmemory", Label: "MaxMemory Policy", Value: fmt.Sprintf("%s · %s", func() string {
					if maxMem > 0 {
						return fmtBytesHuman(maxMem)
					}
					return "∞"
				}(), maxPolicy)},
				{Key: "rdb", Label: "RDB Last Save", Value: fmt.Sprintf("%s · %s ago · %d chg", rdbStatus, rdbAgo, rdbChanges), Tone: func() string {
					if rdbStatus == "ok" {
						return "ok"
					}
					return "warn"
				}()},
				{Key: "aof", Label: "AOF Persistence", Value: func() string {
					if aofOn {
						return fmt.Sprintf("ON · %s", fmtBytesHuman(aofSize))
					}
					return "OFF"
				}(), Tone: func() string {
					if aofOn {
						return "ok"
					}
					return "muted"
				}()},
				{Key: "fork", Label: "Latest Fork Time", Value: fmt.Sprintf("%.2f ms", float64(forkUsec)/1000.0), Tone: func() string {
					if forkUsec > 50000 {
						return "warn"
					}
					return "ok"
				}()},
			},
		},
		{
			ID: "traffic", Title: "Clients, Throughput & Replication", LinkText: "Clients · Repl ↗", LinkDest: "sessions",
			Items: []OverviewKV{
				{Key: "clients", Label: "Connected / Blocked", Value: fmt.Sprintf("%d / %d", connClients, blockedClients)},
				{Key: "hist_conns", Label: "Total / Rejected Conn", Value: fmt.Sprintf("%s / %d", formatCompactNumber(totalConns), rejectedConns)},
				{Key: "total_cmds", Label: "Total Commands", Value: strconv.FormatInt(totalCmds, 10)},
				{Key: "net_io", Label: "Net I/O (In / Out)", Value: fmt.Sprintf("%.1f KB/s ↓ · %.1f KB/s ↑", inKbps, outKbps)},
				{Key: "exp_evict", Label: "Expired / Evicted", Value: fmt.Sprintf("%s / %s", formatCompactNumber(expiredKeys), formatCompactNumber(evictedKeys)), Tone: func() string {
					if evictedKeys > 0 {
						return "warn"
					}
					return "ok"
				}()},
				{Key: "cpu", Label: "CPU (sys / user)", Value: fmt.Sprintf("%ss / %ss", firstNonEmpty(kv["used_cpu_sys"], "0"), firstNonEmpty(kv["used_cpu_user"], "0"))},
				{Key: "repl", Label: "Replication Role", Value: replVal, Tone: "ok"},
				{Key: "pubsub", Label: "Pub/Sub Channels", Value: fmt.Sprintf("%s ch · %s pat", firstNonEmpty(kv["pubsub_channels"], "0"), firstNonEmpty(kv["pubsub_patterns"], "0"))},
			},
		},
	}

	ksList := ParseRedisKeyspace(kv)
	sort.Slice(ksList, func(i, j int) bool {
		ni, _ := strconv.Atoi(strings.TrimPrefix(ksList[i].DB, "db"))
		nj, _ := strconv.Atoi(strings.TrimPrefix(ksList[j].DB, "db"))
		return ni < nj
	})
	dbs := make([]DatabaseSummaryItem, 0, len(ksList))
	var totalKeysAll int64
	for _, k := range ksList {
		totalKeysAll += k.Keys
	}
	for _, k := range ksList {
		immortal := 0.0
		if k.Keys > 0 {
			immortal = math.Round(float64(k.Keys-k.Expires)*1000/float64(k.Keys)) / 10
		}
		share := 0.0
		if totalKeysAll > 0 {
			share = math.Round(float64(k.Keys)*1000/float64(totalKeysAll)) / 10
		}
		dbs = append(dbs, DatabaseSummaryItem{
			Name:        k.DB,
			ObjectCount: k.Keys,
			Expires:     int64Ptr(k.Expires),
			ImmortalPct: float64Ptr(immortal),
			AvgTTLMs:    int64Ptr(k.AvgTTLMs),
			SharePct:    share,
		})
	}

	cmds := parseRedisCommandStats(kv)
	flags := []OverviewBadge{
		{Label: fmt.Sprintf("RDB %s", rdbStatus), Tone: func() string {
			if rdbStatus == "ok" {
				return "ok"
			}
			return "warn"
		}()},
		{Label: func() string {
			if aofOn {
				return "AOF ON"
			}
			return "AOF OFF"
		}(), Tone: func() string {
			if aofOn {
				return "ok"
			}
			return "muted"
		}()},
		{Label: fmt.Sprintf("RESP%d", cfg.RESPProtocol), Tone: "info"},
		{Label: func() string {
			if mode == "cluster" {
				return "Cluster ON"
			}
			return "Cluster OFF"
		}(), Tone: func() string {
			if mode == "cluster" {
				return "ok"
			}
			return "muted"
		}()},
		{Label: func() string {
			if strings.EqualFold(p.SSLMode, "require") {
				return "TLS ON"
			}
			return "TLS OFF"
		}(), Tone: func() string {
			if strings.EqualFold(p.SSLMode, "require") {
				return "ok"
			}
			return "muted"
		}()},
	}

	return &ServerOverviewReport{
		Engine:          driver.DialectRedis,
		Flavor:          flavor,
		Version:         ver,
		RawVersion:      fmt.Sprintf("%s %s (%s · %s-bit)", flavor, ver, mode, archBits),
		Topology:        topo,
		RoleBadge:       strings.ToUpper(role),
		ReadOnly:        p.ReadOnly || role == "slave",
		ProtocolBadge:   fmt.Sprintf("RESP%d", cfg.RESPProtocol),
		HostDisplay:     hostPortDisplay(p),
		OS:              osFull,
		Arch:            archBits + "-bit",
		PID:             kv["process_id"],
		UptimeSec:       uptime,
		DatabaseCount:   len(dbs),
		VariableCount:   configCount,
		StatusCount:     len(counters),
		ProcessCount:    int(connClients),
		CommandCount:    len(cmds),
		KPIs:            kpis,
		Sections:        sections,
		Flags:           flags,
		Databases:       dbs,
		DatabasesLoaded: true,
		DatabasesAt:     time.Now().UTC().Format(time.RFC3339),
		Commands:        cmds,
		StatusCounters:  counters,
		RateCounters: map[string]float64{
			"ops":       float64(totalCmds),
			"bytes_in":  float64(parseInt64Default(kv["total_net_input_bytes"])),
			"bytes_out": float64(parseInt64Default(kv["total_net_output_bytes"])),
		},
	}
}

// ---------- PostgreSQL ----------

func collectPostgresServerOverview(ctx context.Context, drv driver.DBDriver) (*ServerOverviewReport, error) {
	db := drv.RawDB()
	p := drv.Profile()
	var warnings []string

	var fullVer, addr, startStr, reloadStr, curUser string
	var serverPort, pid int64
	var inRec bool
	if err := db.QueryRowContext(ctx, `
		SELECT
			version(),
			COALESCE(inet_server_addr()::text, ''),
			COALESCE(inet_server_port(), 0),
			pg_backend_pid(),
			pg_is_in_recovery(),
			COALESCE(to_char(pg_postmaster_start_time() AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"'), ''),
			COALESCE(to_char(pg_conf_load_time() AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"'), ''),
			current_user
	`).Scan(&fullVer, &addr, &serverPort, &pid, &inRec, &startStr, &reloadStr, &curUser); err != nil {
		return nil, fmt.Errorf("postgres overview metadata: %w", err)
	}

	var uptimeSec int64
	if tStart, err := time.Parse(time.RFC3339, startStr); err == nil {
		uptimeSec = int64(time.Since(tStart).Seconds())
	}

	gucMap := map[string]string{}
	var varCount int
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM pg_catalog.pg_settings").Scan(&varCount); err != nil {
		warnings = append(warnings, fmt.Sprintf("pg_settings count unavailable (%v)", err))
	}
	if rows, err := db.QueryContext(ctx, `
		SELECT name, COALESCE(setting, '') || CASE WHEN COALESCE(unit,'') <> '' THEN ' ' || unit ELSE '' END
		FROM pg_catalog.pg_settings
		WHERE name IN (
			'server_version','data_directory','config_file','hba_file',
			'server_encoding','lc_collate','TimeZone','ssl','wal_level','archive_mode',
			'max_connections','shared_buffers','effective_cache_size','work_mem',
			'maintenance_work_mem','max_wal_size','track_io_timing','data_checksums','autovacuum_max_workers'
		)
	`); err == nil {
		for rows.Next() {
			var k, v string
			if rows.Scan(&k, &v) == nil {
				gucMap[k] = strings.TrimSpace(v)
			}
		}
		_ = rows.Close()
	} else {
		warnings = append(warnings, fmt.Sprintf("pg_settings unavailable (%v)", err))
	}

	var totConn, actConn, idleConn, idleTxConn int64
	if err := db.QueryRowContext(ctx, `
		SELECT
			COUNT(*),
			COUNT(*) FILTER (WHERE state = 'active'),
			COUNT(*) FILTER (WHERE state = 'idle'),
			COUNT(*) FILTER (WHERE state LIKE 'idle in transaction%')
		FROM pg_catalog.pg_stat_activity
	`).Scan(&totConn, &actConn, &idleConn, &idleTxConn); err != nil {
		warnings = append(warnings, fmt.Sprintf("pg_stat_activity unavailable (%v)", err))
	}

	var commits, rollbacks, blksHit, blksRead, tupRet, tupFetch, tupIns, tupUpd, tupDel, deadlocks, tempFiles, tempBytes, conflicts int64
	if err := db.QueryRowContext(ctx, `
		SELECT
			COALESCE(SUM(xact_commit),0),
			COALESCE(SUM(xact_rollback),0),
			COALESCE(SUM(blks_hit),0),
			COALESCE(SUM(blks_read),0),
			COALESCE(SUM(tup_returned),0),
			COALESCE(SUM(tup_fetched),0),
			COALESCE(SUM(tup_inserted),0),
			COALESCE(SUM(tup_updated),0),
			COALESCE(SUM(tup_deleted),0),
			COALESCE(SUM(deadlocks),0),
			COALESCE(SUM(temp_files),0),
			COALESCE(SUM(temp_bytes),0),
			COALESCE(SUM(conflicts),0)
		FROM pg_catalog.pg_stat_database
	`).Scan(&commits, &rollbacks, &blksHit, &blksRead, &tupRet, &tupFetch, &tupIns, &tupUpd, &tupDel, &deadlocks, &tempFiles, &tempBytes, &conflicts); err != nil {
		warnings = append(warnings, fmt.Sprintf("pg_stat_database unavailable (%v)", err))
	}

	var maxXidAge int64
	var dbCount int
	if err := db.QueryRowContext(ctx, `SELECT COALESCE(MAX(age(datfrozenxid)), 0), COUNT(*) FROM pg_catalog.pg_database WHERE NOT datistemplate`).Scan(&maxXidAge, &dbCount); err != nil {
		warnings = append(warnings, fmt.Sprintf("pg_database metadata unavailable (%v)", err))
	}

	var standbyCnt, slotCnt, zombieSlotCnt int64
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM pg_catalog.pg_stat_replication").Scan(&standbyCnt); err != nil && err != sql.ErrNoRows {
		warnings = append(warnings, fmt.Sprintf("pg_stat_replication unavailable (%v)", err))
	}
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*), COUNT(*) FILTER (WHERE NOT active) FROM pg_catalog.pg_replication_slots").Scan(&slotCnt, &zombieSlotCnt); err != nil && err != sql.ErrNoRows {
		warnings = append(warnings, fmt.Sprintf("pg_replication_slots unavailable (%v)", err))
	}

	maxConn := parseInt64Default(firstField(gucMap["max_connections"]))
	if maxConn <= 0 {
		maxConn = 100
	}
	connPct := clampPct(float64(totConn) * 100 / float64(maxConn))
	hitRatio := 100.0
	if blksHit+blksRead > 0 {
		hitRatio = math.Round(float64(blksHit)*10000/float64(blksHit+blksRead)) / 100
	}
	xidPct := clampPct(float64(maxXidAge) * 100 / 2_147_483_647.0)
	tps := 0.0
	if uptimeSec > 0 {
		tps = math.Round(float64(commits+rollbacks)*10/float64(uptimeSec)) / 10
	}

	ver := firstNonEmpty(firstField(gucMap["server_version"]), p.ServerVersion, "PostgreSQL")
	topo := "primary"
	if inRec {
		topo = "replica"
	}

	statusCounters := []StatusCounterItem{
		{Name: "xact_commit", Category: "Transactions", Value: strconv.FormatInt(commits, 10), NumValue: numPtr(float64(commits)), Unit: "count"},
		{Name: "xact_rollback", Category: "Transactions", Value: strconv.FormatInt(rollbacks, 10), NumValue: numPtr(float64(rollbacks)), Unit: "count"},
		{Name: "blks_hit", Category: "Buffer", Value: strconv.FormatInt(blksHit, 10), NumValue: numPtr(float64(blksHit)), Unit: "count"},
		{Name: "blks_read", Category: "Buffer", Value: strconv.FormatInt(blksRead, 10), NumValue: numPtr(float64(blksRead)), Unit: "count"},
		{Name: "tup_returned", Category: "Tuples", Value: strconv.FormatInt(tupRet, 10), NumValue: numPtr(float64(tupRet)), Unit: "count"},
		{Name: "tup_fetched", Category: "Tuples", Value: strconv.FormatInt(tupFetch, 10), NumValue: numPtr(float64(tupFetch)), Unit: "count"},
		{Name: "tup_inserted", Category: "Tuples", Value: strconv.FormatInt(tupIns, 10), NumValue: numPtr(float64(tupIns)), Unit: "count"},
		{Name: "tup_updated", Category: "Tuples", Value: strconv.FormatInt(tupUpd, 10), NumValue: numPtr(float64(tupUpd)), Unit: "count"},
		{Name: "tup_deleted", Category: "Tuples", Value: strconv.FormatInt(tupDel, 10), NumValue: numPtr(float64(tupDel)), Unit: "count"},
		{Name: "temp_bytes", Category: "Temp/Locks", Value: strconv.FormatInt(tempBytes, 10), NumValue: numPtr(float64(tempBytes)), Unit: "bytes"},
		{Name: "temp_files", Category: "Temp/Locks", Value: strconv.FormatInt(tempFiles, 10), NumValue: numPtr(float64(tempFiles)), Unit: "count"},
		{Name: "deadlocks", Category: "Temp/Locks", Value: strconv.FormatInt(deadlocks, 10), NumValue: numPtr(float64(deadlocks)), Unit: "count"},
		{Name: "conflicts", Category: "Replication", Value: strconv.FormatInt(conflicts, 10), NumValue: numPtr(float64(conflicts)), Unit: "count"},
		{Name: "max_xid_age", Category: "MVCC", Value: strconv.FormatInt(maxXidAge, 10), NumValue: numPtr(float64(maxXidAge)), Unit: "count"},
	}

	totOps := tupFetch + tupIns + tupUpd + tupDel + commits + rollbacks
	var cmds []CommandStatItem
	for _, pair := range []struct {
		name string
		val  int64
	}{
		{"TUP_FETCH", tupFetch},
		{"COMMIT", commits},
		{"TUP_INSERT", tupIns},
		{"TUP_UPDATE", tupUpd},
		{"TUP_DELETE", tupDel},
		{"ROLLBACK", rollbacks},
	} {
		if pair.val <= 0 {
			continue
		}
		share := 0.0
		if totOps > 0 {
			share = math.Round(float64(pair.val)*1000/float64(totOps)) / 10
		}
		cmds = append(cmds, CommandStatItem{Command: pair.name, Calls: pair.val, SharePct: share})
	}

	kpis := []OverviewKPI{
		{Key: "tps", Label: "TPS (Commit / Rollback)", Value: fmt.Sprintf("%.1f /s", tps), Badge: fmt.Sprintf("Commits %s", formatCompactNumber(commits)), BadgeTone: "info", BarPct: math.Min(100, math.Max(10, tps/20)), BarTone: "ok"},
		{Key: "connections", Label: "Connections / Max", Value: fmt.Sprintf("%d / %d", totConn, maxConn), Badge: fmt.Sprintf("%d active · %d idle-tx", actConn, idleTxConn), BadgeTone: func() string {
			if idleTxConn > 0 || connPct > 80 {
				return "warn"
			}
			return "info"
		}(), BarPct: connPct, BarTone: "info"},
		{Key: "hit_ratio", Label: "Shared Buffer Hit Rate", Value: fmt.Sprintf("%.2f%%", hitRatio), Badge: "≥99% Optimal", BadgeTone: func() string {
			if hitRatio >= 99 {
				return "ok"
			}
			return "warn"
		}(), BarPct: hitRatio, BarTone: func() string {
			if hitRatio >= 99 {
				return "ok"
			}
			return "warn"
		}()},
		{Key: "xid_age", Label: "Max XID Age", Value: formatCompactNumber(maxXidAge), Badge: fmt.Sprintf("%.1f%% of 2.1B limit", xidPct), BadgeTone: func() string {
			if xidPct > 50 {
				return "danger"
			}
			if xidPct > 25 {
				return "warn"
			}
			return "ok"
		}(), BarPct: xidPct, BarTone: func() string {
			if xidPct > 50 {
				return "danger"
			}
			if xidPct > 25 {
				return "warn"
			}
			return "ok"
		}()},
		{Key: "temp", Label: "Temp Spill Bytes", Value: fmtBytesHuman(tempBytes), Badge: fmt.Sprintf("%s files", formatCompactNumber(tempFiles)), BadgeTone: func() string {
			if tempBytes > 1024*1024*1024 {
				return "warn"
			}
			return "muted"
		}(), BarPct: math.Min(100, float64(tempFiles)/10), BarTone: "warn"},
	}

	addrDisplay := firstNonEmpty(addr, p.Host)
	effectivePort := serverPort
	if effectivePort <= 0 && p.Port > 0 {
		effectivePort = int64(p.Port)
	}
	if addrDisplay != "" && effectivePort > 0 {
		addrDisplay = fmt.Sprintf("%s : %d", addrDisplay, effectivePort)
	} else if addrDisplay == "" {
		addrDisplay = "local socket"
	}

	sections := []OverviewSection{
		{
			ID: "server", Title: "Server & System Environment", LinkText: "GUC Settings ↗", LinkDest: "settings",
			Items: []OverviewKV{
				{Key: "version", Label: "PostgreSQL Version", Value: ver, FullText: fullVer, Copyable: true},
				{Key: "build", Label: "Build String", Value: fullVer, FullText: fullVer, Copyable: true},
				{Key: "addr", Label: "Server Addr / Port", Value: addrDisplay, Copyable: true},
				{Key: "pid", Label: "Backend PID / User", Value: fmt.Sprintf("%d · %s", pid, curUser)},
				{Key: "uptime", Label: "Uptime", Value: formatOverviewUptime(uptimeSec)},
				{Key: "encoding", Label: "Encoding / Collate", Value: fmt.Sprintf("%s · %s", firstNonEmpty(gucMap["server_encoding"], "UTF8"), firstNonEmpty(gucMap["lc_collate"], "—"))},
				{Key: "tz", Label: "TimeZone / SSL", Value: fmt.Sprintf("%s · ssl=%s", firstNonEmpty(gucMap["TimeZone"], "UTC"), firstNonEmpty(gucMap["ssl"], "off"))},
				{Key: "datadir", Label: "Data Directory", Value: firstNonEmpty(gucMap["data_directory"], "(restricted)"), FullText: gucMap["data_directory"], Copyable: gucMap["data_directory"] != ""},
			},
		},
		{
			ID: "memory", Title: "Memory, WAL & MVCC", LinkText: "MVCC Bloat ↗", LinkDest: "capacity",
			Items: []OverviewKV{
				{Key: "shared_buffers", Label: "shared_buffers", Value: firstNonEmpty(gucMap["shared_buffers"], "—")},
				{Key: "eff_cache", Label: "effective_cache_size", Value: firstNonEmpty(gucMap["effective_cache_size"], "—")},
				{Key: "work_mem", Label: "work_mem / maint", Value: fmt.Sprintf("%s / %s", firstNonEmpty(gucMap["work_mem"], "—"), firstNonEmpty(gucMap["maintenance_work_mem"], "—"))},
				{Key: "wal", Label: "wal_level / max_wal", Value: fmt.Sprintf("%s · %s", firstNonEmpty(gucMap["wal_level"], "—"), firstNonEmpty(gucMap["max_wal_size"], "—"))},
				{Key: "hit", Label: "Buffer Hit Ratio", Value: fmt.Sprintf("%.2f%%", hitRatio), Tone: "ok"},
				{Key: "xid", Label: "Max XID Age", Value: fmt.Sprintf("%s (%.1f%%)", formatCompactNumber(maxXidAge), xidPct), Tone: func() string {
					if xidPct > 25 {
						return "warn"
					}
					return "ok"
				}()},
				{Key: "autovac", Label: "Autovacuum Workers", Value: firstNonEmpty(gucMap["autovacuum_max_workers"], "3")},
				{Key: "checksums", Label: "Data Checksums", Value: firstNonEmpty(gucMap["data_checksums"], "off")},
			},
		},
		{
			ID: "traffic", Title: "Sessions, Locks & Replication", LinkText: "Sessions · Repl ↗", LinkDest: "sessions",
			Items: []OverviewKV{
				{Key: "conns", Label: "Total / Active / IdleTx", Value: fmt.Sprintf("%d / %d / %d", totConn, actConn, idleTxConn)},
				{Key: "commits", Label: "Commits / Rollbacks", Value: fmt.Sprintf("%s / %s", formatCompactNumber(commits), formatCompactNumber(rollbacks))},
				{Key: "deadlocks", Label: "Deadlocks / Conflicts", Value: fmt.Sprintf("%d / %d", deadlocks, conflicts), Tone: func() string {
					if deadlocks > 0 {
						return "warn"
					}
					return "ok"
				}()},
				{Key: "role", Label: "Recovery / Topology", Value: strings.ToUpper(topo), Tone: "ok"},
				{Key: "standbys", Label: "Streaming Standbys", Value: strconv.FormatInt(standbyCnt, 10)},
				{Key: "slots", Label: "Slots (Total / Inactive)", Value: fmt.Sprintf("%d / %d", slotCnt, zombieSlotCnt), Tone: func() string {
					if zombieSlotCnt > 0 {
						return "warn"
					}
					return "ok"
				}()},
				{Key: "archive", Label: "archive_mode", Value: firstNonEmpty(gucMap["archive_mode"], "off")},
				{Key: "conf_reload", Label: "Last Config Reload", Value: firstNonEmpty(reloadStr, "—")},
			},
		},
	}

	flags := []OverviewBadge{
		{Label: "wal_level=" + firstNonEmpty(gucMap["wal_level"], "?"), Tone: "info"},
		{Label: "ssl=" + firstNonEmpty(gucMap["ssl"], "off"), Tone: func() string {
			if gucMap["ssl"] == "on" {
				return "ok"
			}
			return "muted"
		}()},
		{Label: "archive=" + firstNonEmpty(gucMap["archive_mode"], "off"), Tone: func() string {
			if gucMap["archive_mode"] == "on" {
				return "ok"
			}
			return "muted"
		}()},
		{Label: "track_io_timing=" + firstNonEmpty(gucMap["track_io_timing"], "off"), Tone: func() string {
			if gucMap["track_io_timing"] == "on" {
				return "ok"
			}
			return "muted"
		}()},
		{Label: "checksums=" + firstNonEmpty(gucMap["data_checksums"], "off"), Tone: func() string {
			if gucMap["data_checksums"] == "on" {
				return "ok"
			}
			return "warn"
		}()},
	}

	return &ServerOverviewReport{
		Engine:        driver.DialectPostgres,
		Flavor:        "PostgreSQL",
		Version:       ver,
		RawVersion:    fullVer,
		Topology:      topo,
		RoleBadge:     strings.ToUpper(topo),
		ReadOnly:      p.ReadOnly || inRec,
		TLSVersion:    gucMap["ssl"],
		HostDisplay:   hostPortDisplay(p),
		OS:            fullVer,
		PID:           strconv.FormatInt(pid, 10),
		UptimeSec:     uptimeSec,
		DatabaseCount: dbCount,
		VariableCount: varCount,
		StatusCount:   len(statusCounters),
		ProcessCount:  int(totConn),
		CommandCount:  len(cmds),
		KPIs:          kpis,
		Sections:      sections,
		Flags:         flags,
		Commands:      cmds,
		StatusCounters: statusCounters,
		RateCounters: map[string]float64{
			"tps": float64(commits + rollbacks),
		},
		Warnings: warnings,
	}, nil
}

func collectPostgresServerDatabases(ctx context.Context, drv driver.DBDriver) (*ServerDatabasesReport, error) {
	db := drv.RawDB()
	rows, err := db.QueryContext(ctx, `
		SELECT
			d.datname,
			pg_catalog.pg_get_userbyid(d.datdba),
			pg_catalog.pg_encoding_to_char(d.encoding),
			d.datcollate,
			COALESCE(s.numbackends, 0),
			CASE WHEN pg_catalog.has_database_privilege(d.datname, 'CONNECT') THEN pg_catalog.pg_database_size(d.datname) ELSE -1 END,
			CASE WHEN COALESCE(s.blks_hit,0)+COALESCE(s.blks_read,0) > 0 THEN ROUND(COALESCE(s.blks_hit,0)::numeric * 100 / (COALESCE(s.blks_hit,0)+COALESCE(s.blks_read,0)), 2) ELSE 100 END,
			age(d.datfrozenxid)
		FROM pg_catalog.pg_database d
		LEFT JOIN pg_catalog.pg_stat_database s ON s.datid = d.oid
		WHERE NOT d.datistemplate
		ORDER BY 6 DESC, d.datname ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []DatabaseSummaryItem
	var totalBytes int64
	for rows.Next() {
		var name, owner, enc, col string
		var active, sizeB, xidAge int64
		var hitPct float64
		if rows.Scan(&name, &owner, &enc, &col, &active, &sizeB, &hitPct, &xidAge) != nil {
			continue
		}
		var szPtr *int64
		if sizeB >= 0 {
			szPtr = int64Ptr(sizeB)
			totalBytes += sizeB
		}
		items = append(items, DatabaseSummaryItem{
			Name:        name,
			Owner:       owner,
			Charset:     enc,
			Collation:   col,
			ActiveConns: int64Ptr(active),
			TotalBytes:  szPtr,
			CacheHitPct: float64Ptr(hitPct),
			Extra:       fmt.Sprintf("XID %s", formatCompactNumber(xidAge)),
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if totalBytes > 0 {
		for i := range items {
			if items[i].TotalBytes != nil {
				items[i].SharePct = math.Round(float64(*items[i].TotalBytes)*1000/float64(totalBytes)) / 10
			}
		}
	}
	return &ServerDatabasesReport{Engine: driver.DialectPostgres, Databases: items}, nil
}

// ---------- MongoDB ----------

func collectMongoServerOverview(ctx context.Context, drv driver.DBDriver) (*ServerOverviewReport, error) {
	md, ok := drv.(*driver.MongoDriver)
	if !ok {
		return nil, fmt.Errorf("not a MongoDB driver")
	}
	p := drv.Profile()
	srvInfo, _ := md.ServerInfo(ctx)
	admin := md.Client().Database("admin")

	var bi struct {
		Version       string   `bson:"version"`
		GitVersion    string   `bson:"gitVersion"`
		Modules       []string `bson:"modules"`
		StorageEngine struct {
			Name string `bson:"name"`
		} `bson:"storageEngine"`
	}
	var warnings []string
	buildErr := admin.RunCommand(ctx, bson.D{{Key: "buildInfo", Value: 1}}).Decode(&bi)
	if buildErr != nil {
		warnings = append(warnings, fmt.Sprintf("buildInfo unavailable (%v)", buildErr))
	}

	var hi struct {
		System struct {
			Hostname  string `bson:"hostname"`
			CpuArch   string `bson:"cpuArch"`
			NumCores  int    `bson:"numCores"`
			MemSizeMB int64  `bson:"memSizeMB"`
		} `bson:"system"`
		OS struct {
			Type    string `bson:"type"`
			Name    string `bson:"name"`
			Version string `bson:"version"`
		} `bson:"os"`
	}
	if err := admin.RunCommand(ctx, bson.D{{Key: "hostInfo", Value: 1}}).Decode(&hi); err != nil {
		warnings = append(warnings, fmt.Sprintf("hostInfo unavailable (%v)", err))
	}

	var ss bson.Raw
	ssErr := admin.RunCommand(ctx, bson.D{{Key: "serverStatus", Value: 1}}).Decode(&ss)
	if ssErr != nil {
		if buildErr != nil {
			return nil, fmt.Errorf("mongodb overview unavailable: %w", ssErr)
		}
		warnings = append(warnings, fmt.Sprintf("serverStatus unavailable (%v)", ssErr))
	}

	var dbNames []string
	if names, err := md.Client().ListDatabaseNames(ctx, bson.D{}); err == nil {
		dbNames = names
	} else {
		dbNames = p.Databases
	}

	uptimeSec, _ := ss.Lookup("uptime").AsInt64OK()
	pid, _ := ss.Lookup("pid").AsInt64OK()
	procName, _ := ss.Lookup("process").StringValueOK()
	hostField, _ := ss.Lookup("host").StringValueOK()
	storageEngineName := bi.StorageEngine.Name
	if seDoc, err := ss.LookupErr("storageEngine"); err == nil && seDoc.Type == bson.TypeEmbeddedDocument {
		if n, ok := seDoc.Document().Lookup("name").StringValueOK(); ok && n != "" {
			storageEngineName = n
		}
	}

	var connCur, connAvail, connTot int64
	if cDoc, err := ss.LookupErr("connections"); err == nil && cDoc.Type == bson.TypeEmbeddedDocument {
		connCur, _ = cDoc.Document().Lookup("current").AsInt64OK()
		connAvail, _ = cDoc.Document().Lookup("available").AsInt64OK()
		connTot, _ = cDoc.Document().Lookup("totalCreated").AsInt64OK()
	}

	var memResMB, memVirtMB int64
	if mDoc, err := ss.LookupErr("mem"); err == nil && mDoc.Type == bson.TypeEmbeddedDocument {
		memResMB, _ = mDoc.Document().Lookup("resident").AsInt64OK()
		memVirtMB, _ = mDoc.Document().Lookup("virtual").AsInt64OK()
	}

	var netIn, netOut, netReqs int64
	if nDoc, err := ss.LookupErr("network"); err == nil && nDoc.Type == bson.TypeEmbeddedDocument {
		netIn, _ = nDoc.Document().Lookup("bytesIn").AsInt64OK()
		netOut, _ = nDoc.Document().Lookup("bytesOut").AsInt64OK()
		netReqs, _ = nDoc.Document().Lookup("numRequests").AsInt64OK()
	}

	var wtUsed, wtMax, wtDirty, wtReadAvail, wtReadTot, wtWriteAvail, wtWriteTot int64
	if wtDoc, err := ss.LookupErr("wiredTiger"); err == nil && wtDoc.Type == bson.TypeEmbeddedDocument {
		if cDoc, err := wtDoc.Document().LookupErr("cache"); err == nil && cDoc.Type == bson.TypeEmbeddedDocument {
			wtUsed, _ = cDoc.Document().Lookup("bytes currently in the cache").AsInt64OK()
			wtMax, _ = cDoc.Document().Lookup("maximum bytes configured").AsInt64OK()
			wtDirty, _ = cDoc.Document().Lookup("tracked dirty bytes in the cache").AsInt64OK()
		}
		if ctDoc, err := wtDoc.Document().LookupErr("concurrentTransactions"); err == nil && ctDoc.Type == bson.TypeEmbeddedDocument {
			wtReadAvail, _ = ctDoc.Document().Lookup("read", "available").AsInt64OK()
			wtReadTot, _ = ctDoc.Document().Lookup("read", "totalTickets").AsInt64OK()
			wtWriteAvail, _ = ctDoc.Document().Lookup("write", "available").AsInt64OK()
			wtWriteTot, _ = ctDoc.Document().Lookup("write", "totalTickets").AsInt64OK()
		}
	}

	opCounts := map[string]int64{}
	var totOps int64
	if opDoc, err := ss.LookupErr("opcounters"); err == nil && opDoc.Type == bson.TypeEmbeddedDocument {
		for _, k := range []string{"insert", "query", "update", "delete", "getmore", "command"} {
			if v, ok := opDoc.Document().Lookup(k).AsInt64OK(); ok && v > 0 {
				opCounts[strings.ToUpper(k)] = v
				totOps += v
			}
		}
	}
	var cmds []CommandStatItem
	for k, v := range opCounts {
		share := 0.0
		if totOps > 0 {
			share = math.Round(float64(v)*1000/float64(totOps)) / 10
		}
		cmds = append(cmds, CommandStatItem{Command: k, Calls: v, SharePct: share})
	}
	sort.Slice(cmds, func(i, j int) bool { return cmds[i].Calls > cmds[j].Calls })

	statusCounters := []StatusCounterItem{
		{Name: "connections.current", Category: "Connections", Value: strconv.FormatInt(connCur, 10), NumValue: numPtr(float64(connCur)), Unit: "count"},
		{Name: "connections.available", Category: "Connections", Value: strconv.FormatInt(connAvail, 10), NumValue: numPtr(float64(connAvail)), Unit: "count"},
		{Name: "connections.totalCreated", Category: "Connections", Value: strconv.FormatInt(connTot, 10), NumValue: numPtr(float64(connTot)), Unit: "count"},
		{Name: "mem.resident_mb", Category: "Memory", Value: strconv.FormatInt(memResMB, 10), NumValue: numPtr(float64(memResMB * 1024 * 1024)), Unit: "bytes"},
		{Name: "mem.virtual_mb", Category: "Memory", Value: strconv.FormatInt(memVirtMB, 10), NumValue: numPtr(float64(memVirtMB * 1024 * 1024)), Unit: "bytes"},
		{Name: "wiredTiger.cache_used_bytes", Category: "WiredTiger", Value: strconv.FormatInt(wtUsed, 10), NumValue: numPtr(float64(wtUsed)), Unit: "bytes"},
		{Name: "wiredTiger.cache_dirty_bytes", Category: "WiredTiger", Value: strconv.FormatInt(wtDirty, 10), NumValue: numPtr(float64(wtDirty)), Unit: "bytes"},
		{Name: "network.bytesIn", Category: "Network", Value: strconv.FormatInt(netIn, 10), NumValue: numPtr(float64(netIn)), Unit: "bytes"},
		{Name: "network.bytesOut", Category: "Network", Value: strconv.FormatInt(netOut, 10), NumValue: numPtr(float64(netOut)), Unit: "bytes"},
		{Name: "network.numRequests", Category: "Network", Value: strconv.FormatInt(netReqs, 10), NumValue: numPtr(float64(netReqs)), Unit: "count"},
	}

	ver := firstNonEmpty(bi.Version, srvInfo.Version, "MongoDB")
	osDesc := strings.TrimSpace(strings.Join([]string{hi.OS.Name, hi.OS.Version}, " "))
	if osDesc == "" {
		osDesc = firstNonEmpty(hi.OS.Type, "Linux")
	}
	archDesc := firstNonEmpty(hi.System.CpuArch, "x86_64")
	if hi.System.NumCores > 0 {
		archDesc = fmt.Sprintf("%s · %d cores", archDesc, hi.System.NumCores)
	}
	wtUsedPct := 0.0
	wtDirtyPct := 0.0
	if wtMax > 0 {
		wtUsedPct = clampPct(float64(wtUsed) * 100 / float64(wtMax))
		wtDirtyPct = clampPct(float64(wtDirty) * 100 / float64(wtMax))
	}
	connTotalCap := connCur + connAvail
	connPct := 0.0
	if connTotalCap > 0 {
		connPct = clampPct(float64(connCur) * 100 / float64(connTotalCap))
	}
	opsAvg := 0.0
	if uptimeSec > 0 {
		opsAvg = math.Round(float64(totOps)*10/float64(uptimeSec)) / 10
	}

	kpis := []OverviewKPI{
		{Key: "ops", Label: "Op Counters /s (avg)", Value: fmt.Sprintf("%.1f /s", opsAvg), Badge: fmt.Sprintf("Total %s", formatCompactNumber(totOps)), BadgeTone: "info", BarPct: math.Min(100, math.Max(10, opsAvg/50)), BarTone: "info"},
		{Key: "connections", Label: "Connections", Value: fmt.Sprintf("%d / %s", connCur, formatCompactNumber(connTotalCap)), Badge: fmt.Sprintf("%.1f%%", connPct), BadgeTone: "info", BarPct: connPct, BarTone: "ok"},
		{Key: "wt_cache", Label: "WiredTiger Cache", Value: fmt.Sprintf("%s / %s", fmtBytesHuman(wtUsed), fmtBytesHuman(wtMax)), Badge: fmt.Sprintf("%.1f%% · dirty %.1f%%", wtUsedPct, wtDirtyPct), BadgeTone: func() string {
			if wtDirtyPct > 18 {
				return "warn"
			}
			return "ok"
		}(), BarPct: wtUsedPct, BarTone: "ok"},
		{Key: "resident", Label: "Resident / Virtual Mem", Value: fmt.Sprintf("%d MiB", memResMB), Badge: fmt.Sprintf("Virt %d MiB", memVirtMB), BadgeTone: "muted", BarPct: 36, BarTone: "info"},
		{Key: "network", Label: "Network Total (In / Out)", Value: fmt.Sprintf("%s / %s", fmtBytesHuman(netIn), fmtBytesHuman(netOut)), Badge: fmt.Sprintf("%s reqs", formatCompactNumber(netReqs)), BadgeTone: "info", BarPct: 44, BarTone: "info"},
	}

	sections := []OverviewSection{
		{
			ID: "server", Title: "Server & Host Environment", LinkText: "Parameters ↗", LinkDest: "settings",
			Items: []OverviewKV{
				{Key: "version", Label: "MongoDB Version", Value: ver, FullText: ver + " (" + bi.GitVersion + ")", Copyable: true},
				{Key: "process", Label: "Process / Engine", Value: fmt.Sprintf("%s · %s", firstNonEmpty(procName, "mongod"), firstNonEmpty(storageEngineName, "wiredTiger"))},
				{Key: "os", Label: "Host OS", Value: osDesc, FullText: osDesc, Copyable: true},
				{Key: "arch", Label: "CPU / Host RAM", Value: fmt.Sprintf("%s · %d MiB", archDesc, hi.System.MemSizeMB)},
				{Key: "host", Label: "Host / PID", Value: fmt.Sprintf("%s · PID %d", firstNonEmpty(hostField, hi.System.Hostname, p.Host), pid), Copyable: true},
				{Key: "uptime", Label: "Uptime", Value: formatOverviewUptime(uptimeSec)},
				{Key: "topology", Label: "Topology / RS", Value: fmt.Sprintf("%s %s", strings.ToUpper(srvInfo.Topology), srvInfo.Extra["setName"])},
				{Key: "read_pref", Label: "ReadPreference", Value: firstNonEmpty(srvInfo.Extra["readPreference"], "primary")},
			},
		},
		{
			ID: "memory", Title: "WiredTiger & Cache Tickets", LinkText: "Shards / WT ↗", LinkDest: "capacity",
			Items: []OverviewKV{
				{Key: "wt_used", Label: "WT Cache Used / Max", Value: fmt.Sprintf("%s / %s", fmtBytesHuman(wtUsed), fmtBytesHuman(wtMax))},
				{Key: "wt_dirty", Label: "WT Dirty Bytes %", Value: fmt.Sprintf("%s (%.1f%%)", fmtBytesHuman(wtDirty), wtDirtyPct), Tone: func() string {
					if wtDirtyPct > 18 {
						return "warn"
					}
					return "ok"
				}()},
				{Key: "read_tkt", Label: "Read Tickets", Value: fmt.Sprintf("%d / %d", wtReadAvail, wtReadTot)},
				{Key: "write_tkt", Label: "Write Tickets", Value: fmt.Sprintf("%d / %d", wtWriteAvail, wtWriteTot)},
				{Key: "res_mem", Label: "Resident Memory", Value: fmt.Sprintf("%d MiB", memResMB)},
				{Key: "virt_mem", Label: "Virtual Memory", Value: fmt.Sprintf("%d MiB", memVirtMB)},
			},
		},
		{
			ID: "traffic", Title: "Connections & Op Counters", LinkText: "currentOp ↗", LinkDest: "sessions",
			Items: []OverviewKV{
				{Key: "conns", Label: "Current / Available", Value: fmt.Sprintf("%d / %d", connCur, connAvail)},
				{Key: "conn_tot", Label: "Total Created", Value: formatCompactNumber(connTot)},
				{Key: "net", Label: "Network In / Out", Value: fmt.Sprintf("%s / %s", fmtBytesHuman(netIn), fmtBytesHuman(netOut))},
				{Key: "reqs", Label: "Total Requests", Value: formatCompactNumber(netReqs)},
				{Key: "ops_rw", Label: "Query / Insert / Update", Value: fmt.Sprintf("%s / %s / %s", formatCompactNumber(opCounts["QUERY"]), formatCompactNumber(opCounts["INSERT"]), formatCompactNumber(opCounts["UPDATE"]))},
				{Key: "ops_cmd", Label: "Command / Delete", Value: fmt.Sprintf("%s / %s", formatCompactNumber(opCounts["COMMAND"]), formatCompactNumber(opCounts["DELETE"]))},
			},
		},
	}

	flags := []OverviewBadge{
		{Label: firstNonEmpty(storageEngineName, "wiredTiger"), Tone: "ok"},
		{Label: "Topology " + strings.ToUpper(srvInfo.Topology), Tone: "info"},
		{Label: "ReadPref " + firstNonEmpty(srvInfo.Extra["readPreference"], "primary"), Tone: "muted"},
	}

	return &ServerOverviewReport{
		Engine:        driver.DialectMongoDB,
		Flavor:        "MongoDB",
		Version:       ver,
		RawVersion:    fmt.Sprintf("MongoDB %s (%s)", ver, firstNonEmpty(storageEngineName, "wiredTiger")),
		Topology:      srvInfo.Topology,
		RoleBadge:     strings.ToUpper(srvInfo.Topology),
		ReadOnly:      p.ReadOnly || srvInfo.Topology == "replica",
		HostDisplay:   hostPortDisplay(p),
		OS:            osDesc,
		Arch:          archDesc,
		PID:           strconv.FormatInt(pid, 10),
		UptimeSec:     uptimeSec,
		DatabaseCount: len(dbNames),
		StatusCount:   len(statusCounters),
		ProcessCount:  int(connCur),
		CommandCount:  len(cmds),
		KPIs:          kpis,
		Sections:      sections,
		Flags:         flags,
		Commands:      cmds,
		StatusCounters: statusCounters,
		RateCounters: map[string]float64{
			"ops":       float64(totOps),
			"bytes_in":  float64(netIn),
			"bytes_out": float64(netOut),
		},
		Warnings: warnings,
	}, nil
}

func collectMongoServerDatabases(ctx context.Context, drv driver.DBDriver) (*ServerDatabasesReport, error) {
	md, ok := drv.(*driver.MongoDriver)
	if !ok {
		return nil, fmt.Errorf("not a MongoDB driver")
	}
	var listRes struct {
		Databases []struct {
			Name       string `bson:"name"`
			SizeOnDisk int64  `bson:"sizeOnDisk"`
		} `bson:"databases"`
	}
	if err := md.Client().Database("admin").RunCommand(ctx, bson.D{{Key: "listDatabases", Value: 1}}).Decode(&listRes); err != nil {
		return nil, err
	}
	var items []DatabaseSummaryItem
	var totalBytes int64
	for i, d := range listRes.Databases {
		item := DatabaseSummaryItem{Name: d.Name, TotalBytes: int64Ptr(d.SizeOnDisk)}
		if i < 30 {
			var st bson.M
			if md.Client().Database(d.Name).RunCommand(ctx, bson.D{{Key: "dbStats", Value: 1}, {Key: "scale", Value: 1}}).Decode(&st) == nil {
				colls := bsonInt64(st["collections"])
				dataB := bsonInt64(st["dataSize"])
				idxB := bsonInt64(st["indexSize"])
				totB := bsonInt64(st["totalSize"])
				if totB <= 0 {
					totB = d.SizeOnDisk
				}
				item.ObjectCount = colls
				item.DataBytes = int64Ptr(dataB)
				item.IndexBytes = int64Ptr(idxB)
				item.TotalBytes = int64Ptr(totB)
				item.Extra = fmt.Sprintf("%s docs", formatCompactNumber(bsonInt64(st["objects"])))
			}
		}
		if item.TotalBytes != nil {
			totalBytes += *item.TotalBytes
		}
		items = append(items, item)
	}
	if totalBytes > 0 {
		for i := range items {
			if items[i].TotalBytes != nil {
				items[i].SharePct = math.Round(float64(*items[i].TotalBytes)*1000/float64(totalBytes)) / 10
			}
		}
	}
	return &ServerDatabasesReport{Engine: driver.DialectMongoDB, Databases: items}, nil
}

// ---------- SQLite ----------

func collectSQLiteServerOverview(ctx context.Context, drv driver.DBDriver) (*ServerOverviewReport, error) {
	db := drv.RawDB()
	p := drv.Profile()
	fRep, err := SQLiteFileStatus(ctx, drv, "main")
	if err != nil {
		return nil, err
	}

	var ver, enc string
	var cacheSize, syncMode, fkOn, busyMs, schemaVer int64
	_ = db.QueryRowContext(ctx, "SELECT sqlite_version()").Scan(&ver)
	_ = db.QueryRowContext(ctx, "PRAGMA encoding").Scan(&enc)
	_ = db.QueryRowContext(ctx, "PRAGMA cache_size").Scan(&cacheSize)
	_ = db.QueryRowContext(ctx, "PRAGMA synchronous").Scan(&syncMode)
	_ = db.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&fkOn)
	_ = db.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&busyMs)
	_ = db.QueryRowContext(ctx, "PRAGMA main.schema_version").Scan(&schemaVer)

	var compileOpts []string
	if rows, err := db.QueryContext(ctx, "PRAGMA compile_options"); err == nil {
		for rows.Next() {
			var opt string
			if rows.Scan(&opt) == nil {
				compileOpts = append(compileOpts, opt)
			}
		}
		_ = rows.Close()
	}
	hasOpt := func(sub string) bool {
		for _, o := range compileOpts {
			if strings.Contains(o, sub) {
				return true
			}
		}
		return false
	}

	var dbs []DatabaseSummaryItem
	var totTables, totViews, totIndexes, totTriggers int64
	if rows, err := db.QueryContext(ctx, "PRAGMA database_list"); err == nil {
		type attachEntry struct {
			name string
			file string
		}
		var list []attachEntry
		for rows.Next() {
			var seq int
			var name, file string
			if rows.Scan(&seq, &name, &file) == nil {
				list = append(list, attachEntry{name: name, file: file})
			}
		}
		_ = rows.Close()
		var sumBytes int64
		for _, a := range list {
			var tbls, views, idxs, trigs int64
			qSchema := fmt.Sprintf("SELECT type, COUNT(*) FROM %s.sqlite_schema GROUP BY type", quoteSQLiteIdent(a.name))
			if sRows, sErr := db.QueryContext(ctx, qSchema); sErr == nil {
				for sRows.Next() {
					var typ string
					var cnt int64
					if sRows.Scan(&typ, &cnt) != nil {
						continue
					}
					switch typ {
					case "table":
						tbls += cnt
					case "view":
						views += cnt
					case "index":
						idxs += cnt
					case "trigger":
						trigs += cnt
					}
				}
				_ = sRows.Close()
			}
			totTables += tbls
			totViews += views
			totIndexes += idxs
			totTriggers += trigs
			var sz int64
			if a.file != "" {
				if st, stErr := os.Stat(a.file); stErr == nil {
					sz = st.Size()
				}
			} else if a.name == "main" {
				sz = fRep.LogicalBytes
			}
			sumBytes += sz
			dbs = append(dbs, DatabaseSummaryItem{
				Name:        a.name,
				ObjectCount: tbls,
				TotalBytes:  int64Ptr(sz),
				Charset:     enc,
				Extra:       firstNonEmpty(a.file, ":memory:"),
			})
		}
		if sumBytes > 0 {
			for i := range dbs {
				if dbs[i].TotalBytes != nil {
					dbs[i].SharePct = math.Round(float64(*dbs[i].TotalBytes)*1000/float64(sumBytes)) / 10
				}
			}
		}
	}

	totalBytes := fRep.MainBytes + fRep.WalBytes + fRep.ShmBytes
	if totalBytes == 0 {
		totalBytes = fRep.LogicalBytes
	}

	kpis := []OverviewKPI{
		{Key: "file_size", Label: "Total File Size", Value: fmtBytesHuman(totalBytes), Badge: fmt.Sprintf("Main %s", fmtBytesHuman(fRep.MainBytes)), BadgeTone: "info", BarPct: 42, BarTone: "info"},
		{Key: "wal", Label: "Journal / WAL", Value: strings.ToUpper(fRep.JournalMode), Badge: func() string {
			if fRep.HasUnmergedWAL {
				return fmt.Sprintf("Unmerged %s", fmtBytesHuman(fRep.WalBytes))
			}
			return fmt.Sprintf("WAL %s", fmtBytesHuman(fRep.WalBytes))
		}(), BadgeTone: func() string {
			if fRep.HasUnmergedWAL {
				return "warn"
			}
			return "ok"
		}(), BarPct: func() float64 {
			if fRep.HasUnmergedWAL {
				return 75
			}
			return 20
		}(), BarTone: func() string {
			if fRep.HasUnmergedWAL {
				return "warn"
			}
			return "ok"
		}()},
		{Key: "freelist", Label: "Free Page Fragmentation", Value: fmt.Sprintf("%.1f%%", fRep.FreeRatio*100), Badge: fmt.Sprintf("%s free", fmtBytesHuman(fRep.FreeBytes)), BadgeTone: func() string {
			if fRep.FreeRatio > 0.25 {
				return "warn"
			}
			return "ok"
		}(), BarPct: clampPct(fRep.FreeRatio * 100), BarTone: "ok"},
		{Key: "pages", Label: "Pages × Page Size", Value: fmt.Sprintf("%s × %dB", formatCompactNumber(fRep.PageCount), fRep.PageSize), Badge: fmt.Sprintf("Logical %s", fmtBytesHuman(fRep.LogicalBytes)), BadgeTone: "muted", BarPct: 50, BarTone: "info"},
		{Key: "objects", Label: "Schema Objects", Value: fmt.Sprintf("%d tables", totTables), Badge: fmt.Sprintf("%d idx · %d view", totIndexes, totViews), BadgeTone: "ok", BarPct: 60, BarTone: "ok"},
	}

	sections := []OverviewSection{
		{
			ID: "server", Title: "Engine & File Environment", LinkText: "PRAGMAs ↗", LinkDest: "settings",
			Items: []OverviewKV{
				{Key: "version", Label: "SQLite Version", Value: ver, Copyable: true},
				{Key: "file", Label: "Database File", Value: firstNonEmpty(fRep.FilePath, ":memory:"), FullText: fRep.FilePath, Copyable: fRep.FilePath != ""},
				{Key: "open_mode", Label: "Open / Effective Mode", Value: fmt.Sprintf("%s / %s", fRep.OpenMode, fRep.EffectiveMode)},
				{Key: "encoding", Label: "Text Encoding", Value: firstNonEmpty(enc, "UTF-8")},
				{Key: "schema_ver", Label: "User / Schema Ver", Value: fmt.Sprintf("user=%d · schema=%d", fRep.UserVersion, schemaVer)},
				{Key: "compile", Label: "Compile Options", Value: fmt.Sprintf("%d flags (FTS5=%t, DBSTAT=%t)", len(compileOpts), hasOpt("FTS5"), hasOpt("DBSTAT"))},
			},
		},
		{
			ID: "memory", Title: "Page Storage & Cache", LinkText: "File & WAL ↗", LinkDest: "capacity",
			Items: []OverviewKV{
				{Key: "page_size", Label: "Page Size / Count", Value: fmt.Sprintf("%d B × %d pages", fRep.PageSize, fRep.PageCount)},
				{Key: "freelist", Label: "Freelist Pages", Value: fmt.Sprintf("%d (%s)", fRep.FreelistCount, fmtBytesHuman(fRep.FreeBytes))},
				{Key: "wal_size", Label: "WAL / SHM Bytes", Value: fmt.Sprintf("%s / %s", fmtBytesHuman(fRep.WalBytes), fmtBytesHuman(fRep.ShmBytes))},
				{Key: "cache_size", Label: "PRAGMA cache_size", Value: strconv.FormatInt(cacheSize, 10)},
				{Key: "auto_vac", Label: "auto_vacuum", Value: strconv.Itoa(fRep.AutoVacuum)},
			},
		},
		{
			ID: "traffic", Title: "Runtime Guardrails & Objects", LinkText: "Health Check ↗", LinkDest: "settings",
			Items: []OverviewKV{
				{Key: "journal", Label: "journal_mode", Value: fRep.JournalMode, Tone: "ok"},
				{Key: "sync", Label: "synchronous", Value: strconv.FormatInt(syncMode, 10)},
				{Key: "fk", Label: "foreign_keys", Value: func() string {
					if fkOn == 1 {
						return "ON (1)"
					}
					return "OFF (0)"
				}()},
				{Key: "busy", Label: "busy_timeout", Value: fmt.Sprintf("%d ms", busyMs)},
				{Key: "objs", Label: "Tables / Views / Idx / Trig", Value: fmt.Sprintf("%d / %d / %d / %d", totTables, totViews, totIndexes, totTriggers)},
			},
		},
	}

	flags := []OverviewBadge{
		{Label: "Journal " + strings.ToUpper(fRep.JournalMode), Tone: "ok"},
		{Label: fmt.Sprintf("FK %s", func() string {
			if fkOn == 1 {
				return "ON"
			}
			return "OFF"
		}()), Tone: func() string {
			if fkOn == 1 {
				return "ok"
			}
			return "warn"
		}()},
		{Label: fmt.Sprintf("FTS5 %t", hasOpt("FTS5")), Tone: "info"},
		{Label: fmt.Sprintf("DBSTAT %t", hasOpt("DBSTAT")), Tone: func() string {
			if hasOpt("DBSTAT") {
				return "ok"
			}
			return "muted"
		}()},
	}

	statusCounters := []StatusCounterItem{
		{Name: "page_size", Category: "Storage", Value: strconv.FormatInt(fRep.PageSize, 10), NumValue: numPtr(float64(fRep.PageSize)), Unit: "bytes"},
		{Name: "page_count", Category: "Storage", Value: strconv.FormatInt(fRep.PageCount, 10), NumValue: numPtr(float64(fRep.PageCount)), Unit: "count"},
		{Name: "freelist_count", Category: "Storage", Value: strconv.FormatInt(fRep.FreelistCount, 10), NumValue: numPtr(float64(fRep.FreelistCount)), Unit: "count"},
		{Name: "main_bytes", Category: "Files", Value: strconv.FormatInt(fRep.MainBytes, 10), NumValue: numPtr(float64(fRep.MainBytes)), Unit: "bytes"},
		{Name: "wal_bytes", Category: "Files", Value: strconv.FormatInt(fRep.WalBytes, 10), NumValue: numPtr(float64(fRep.WalBytes)), Unit: "bytes"},
	}

	totObjs := totTables + totViews + totIndexes + totTriggers
	var cmds []CommandStatItem
	for _, pair := range []struct {
		name string
		val  int64
	}{
		{"TABLES", totTables},
		{"INDEXES", totIndexes},
		{"VIEWS", totViews},
		{"TRIGGERS", totTriggers},
	} {
		if pair.val <= 0 {
			continue
		}
		share := 0.0
		if totObjs > 0 {
			share = math.Round(float64(pair.val)*1000/float64(totObjs)) / 10
		}
		cmds = append(cmds, CommandStatItem{Command: pair.name, Calls: pair.val, SharePct: share})
	}

	return &ServerOverviewReport{
		Engine:          driver.DialectSQLite,
		Flavor:          "SQLite",
		Version:         ver,
		RawVersion:      "SQLite " + ver,
		Topology:        "file",
		RoleBadge:       strings.ToUpper(fRep.EffectiveMode),
		ReadOnly:        p.ReadOnly || fRep.EffectiveMode != "rw",
		HostDisplay:     firstNonEmpty(fRep.FilePath, ":memory:"),
		DatabaseCount:   len(dbs),
		VariableCount:   len(sqlitePragmaCatalog),
		StatusCount:     len(statusCounters),
		CommandCount:    len(cmds),
		KPIs:            kpis,
		Sections:        sections,
		Flags:           flags,
		Databases:       dbs,
		DatabasesLoaded: true,
		DatabasesAt:     time.Now().UTC().Format(time.RFC3339),
		Commands:        cmds,
		StatusCounters:  statusCounters,
	}, nil
}
