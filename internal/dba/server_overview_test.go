package dba

import (
	"context"
	"encoding/json"
	"math"
	"strings"
	"testing"

	"github.com/haloka/TableFold/internal/driver"
)

func TestCollectSQLiteServerOverviewAndDatabases(t *testing.T) {
	ctx := context.Background()
	_, drv, _ := openTestSQLiteEnv(t, `
		CREATE TABLE users (id INTEGER PRIMARY KEY, name TEXT NOT NULL);
		CREATE INDEX idx_users_name ON users(name);
		CREATE VIEW v_users AS SELECT id, name FROM users;
		INSERT INTO users VALUES (1, 'alice'), (2, 'bob');
	`)

	ov, err := CollectServerOverview(ctx, drv)
	if err != nil {
		t.Fatalf("CollectServerOverview: %v", err)
	}
	if ov.Engine != driver.DialectSQLite {
		t.Fatalf("expected sqlite engine, got %s", ov.Engine)
	}
	if ov.Version == "" {
		t.Fatalf("expected non-empty sqlite version")
	}
	if len(ov.KPIs) != 5 {
		t.Fatalf("expected 5 KPIs, got %d", len(ov.KPIs))
	}
	if len(ov.Sections) != 3 {
		t.Fatalf("expected 3 archive sections, got %d", len(ov.Sections))
	}
	if !ov.DatabasesLoaded || len(ov.Databases) == 0 {
		t.Fatalf("expected sqlite databases loaded, got loaded=%v len=%d", ov.DatabasesLoaded, len(ov.Databases))
	}
	if ov.Databases[0].Name != "main" || ov.Databases[0].ObjectCount < 1 {
		t.Fatalf("unexpected main db summary: %+v", ov.Databases[0])
	}
	if len(ov.StatusCounters) == 0 {
		t.Fatalf("expected status counters populated")
	}

	dbs, err := CollectServerDatabases(ctx, drv)
	if err != nil {
		t.Fatalf("CollectServerDatabases: %v", err)
	}
	if len(dbs.Databases) == 0 || dbs.Databases[0].Name != "main" {
		t.Fatalf("unexpected CollectServerDatabases result: %+v", dbs)
	}
}

func TestBuildRedisOverviewFromInfo(t *testing.T) {
	rawInfo := `# Server
redis_version:7.2.4
redis_mode:standalone
os:Linux 3.10.0-1160.119.1.el7.x86_64 x86_64
arch_bits:64
gcc_version:10.2.1
process_id:1327
tcp_port:6379
uptime_in_seconds:1571832
multiplexing_api:epoll
hz:10
mem_allocator:jemalloc-5.3.0
config_file:/etc/redis/redis.conf

# Clients
connected_clients:12
blocked_clients:0
maxclients:10000

# Memory
used_memory:2317352
used_memory_rss:2736783
used_memory_peak:3617587
used_memory_dataset:1132462
used_memory_overhead:1184890
used_memory_lua:59392
maxmemory:4294967296
maxmemory_policy:noeviction
mem_fragmentation_ratio:1.18

# Persistence
rdb_last_bgsave_status:ok
rdb_changes_since_last_save:14
aof_enabled:1
aof_current_size:5033164
latest_fork_usec:420

# Stats
total_connections_received:4845
total_commands_processed:4457062
instantaneous_ops_per_sec:1420
instantaneous_input_kbps:184.5
instantaneous_output_kbps:612.2
keyspace_hits:1920000
keyspace_misses:51000
expired_keys:12840
evicted_keys:0

# Replication
role:master
connected_slaves:1

# Commandstats
cmdstat_get:calls=2000,usec=16800,usec_per_call=8.40
cmdstat_hgetall:calls=1000,usec=24200,usec_per_call=24.20

# Keyspace
db0:keys=1,expires=0,avg_ttl=0
db1:keys=96,expires=12,avg_ttl=2538000
db2:keys=230,expires=180,avg_ttl=22320000
db3:keys=13,expires=0,avg_ttl=0
`
	kv, counters := parseRedisInfoSections(rawInfo)
	if len(counters) < 20 {
		t.Fatalf("expected >=20 parsed status counters, got %d", len(counters))
	}
	prof := driver.ConnectionProfile{ID: "redis-dev", Name: "006-DEV", Dialect: driver.DialectRedis, Host: "10.0.8.24", Port: 6379}
	cfg := driver.RedisConfig{Mode: "standalone", RESPProtocol: 3}
	rep := buildRedisOverviewFromInfo(prof, cfg, kv, counters, 192)

	if rep.Flavor != "Redis" || rep.Version != "7.2.4" || rep.PID != "1327" {
		t.Fatalf("unexpected identity fields: %+v", rep)
	}
	if rep.OS != "Linux 3.10.0-1160.119.1.el7.x86_64 x86_64" {
		t.Fatalf("expected full OS preserved, got %q", rep.OS)
	}
	if len(rep.KPIs) != 5 || len(rep.Sections) != 3 {
		t.Fatalf("expected 5 KPIs and 3 sections, got %d / %d", len(rep.KPIs), len(rep.Sections))
	}
	if len(rep.Databases) != 4 || rep.Databases[0].Name != "db0" || rep.Databases[2].ObjectCount != 230 {
		t.Fatalf("unexpected sorted keyspace: %+v", rep.Databases)
	}
	if rep.Databases[0].ImmortalPct == nil || *rep.Databases[0].ImmortalPct != 100 {
		t.Fatalf("expected db0 immortalPct=100, got %v", rep.Databases[0].ImmortalPct)
	}
	if len(rep.Commands) != 2 || rep.Commands[0].Command != "GET" {
		t.Fatalf("unexpected commands: %+v", rep.Commands)
	}
	if rep.Commands[0].AvgUsec == nil || math.Abs(*rep.Commands[0].AvgUsec-8.4) > 0.01 {
		t.Fatalf("expected GET avgUsec=8.4, got %v", rep.Commands[0].AvgUsec)
	}
	if math.Abs(rep.Commands[0].SharePct-66.7) > 0.2 {
		t.Fatalf("expected GET sharePct ~66.7, got %.1f", rep.Commands[0].SharePct)
	}
}

func TestMySQLStatusClassificationAndCommands(t *testing.T) {
	status := map[string]string{
		"Com_select":             "300",
		"Com_update":             "100",
		"Com_delete":             "0",
		"Innodb_buffer_pool_hit": "99",
		"Bytes_sent":             "1024",
		"Threads_connected":      "12",
		"Created_tmp_tables":     "5",
	}
	cmds := buildMySQLCommandsFromStatus(status)
	if len(cmds) != 2 {
		t.Fatalf("expected 2 non-zero Com_* commands, got %d", len(cmds))
	}
	if cmds[0].Command != "SELECT" || cmds[0].SharePct != 75.0 {
		t.Fatalf("unexpected top command: %+v", cmds[0])
	}
	if classifyMySQLStatus("Innodb_buffer_pool_hit") != "InnoDB" ||
		classifyMySQLStatus("Bytes_sent") != "Traffic" ||
		classifyMySQLStatus("Threads_connected") != "Connections" ||
		classifyMySQLStatus("Created_tmp_tables") != "Temp/Locks" {
		t.Fatalf("unexpected status classification")
	}
	if got := formatOverviewUptime(42*86400 + 11*3600 + 8*60 + 19); got != "42d 11h 08m 19s" {
		t.Fatalf("unexpected uptime format: %s", got)
	}
}

func TestBuildMySQLGlobalVarsQuery(t *testing.T) {
	q := buildMySQLGlobalVarsQuery(mysqlOverviewVarNames)
	if strings.Contains(q, "?") {
		t.Fatalf("expected literal IN list without prepared statement placeholders, got: %s", q)
	}
	for _, name := range mysqlOverviewVarNames {
		if !strings.Contains(q, "'"+name+"'") {
			t.Fatalf("expected variable %q in query: %s", name, q)
		}
	}
	escaped := buildMySQLGlobalVarsQuery([]string{"a'b"})
	if !strings.Contains(escaped, "'a''b'") {
		t.Fatalf("expected single quotes escaped, got: %s", escaped)
	}
}

func TestParseRedisInfoUnits(t *testing.T) {
	raw := `# Memory
used_memory:1024
maxmemory_samples:5
mem_fragmentation_ratio:1.15
# Persistence
latest_fork_usec:420
`
	_, counters := parseRedisInfoSections(raw)
	units := map[string]string{}
	for _, c := range counters {
		units[c.Name] = c.Unit
	}
	if units["used_memory"] != "bytes" {
		t.Fatalf("expected used_memory unit=bytes, got %q", units["used_memory"])
	}
	if units["maxmemory_samples"] != "count" {
		t.Fatalf("expected maxmemory_samples unit=count, got %q", units["maxmemory_samples"])
	}
	if units["mem_fragmentation_ratio"] != "count" {
		t.Fatalf("expected mem_fragmentation_ratio unit=count, got %q", units["mem_fragmentation_ratio"])
	}
	if units["latest_fork_usec"] != "usec" {
		t.Fatalf("expected latest_fork_usec unit=usec, got %q", units["latest_fork_usec"])
	}
}

func TestFormatRedisAvgTTL(t *testing.T) {
	if got := formatRedisAvgTTL(0); got != "—" {
		t.Fatalf("expected — for 0ms, got %q", got)
	}
	if got := formatRedisAvgTTL(450); got != "450ms" {
		t.Fatalf("expected 450ms, got %q", got)
	}
	if got := formatRedisAvgTTL(2538000); got != "42m 18s" {
		t.Fatalf("expected 42m 18s, got %q", got)
	}
}

func TestSettingSessionValueJSON(t *testing.T) {
	empty := ""
	withEmpty, err := json.Marshal(Setting{Name: "sql_mode", Value: "STRICT_TRANS_TABLES", SessionValue: &empty, SessionDiff: true})
	if err != nil {
		t.Fatalf("marshal with empty sessionValue: %v", err)
	}
	if !strings.Contains(string(withEmpty), `"sessionValue":""`) {
		t.Fatalf("expected explicit empty sessionValue in JSON, got %s", string(withEmpty))
	}

	withoutSess, err := json.Marshal(Setting{Name: "max_connections", Value: "200"})
	if err != nil {
		t.Fatalf("marshal without sessionValue: %v", err)
	}
	if strings.Contains(string(withoutSess), "sessionValue") {
		t.Fatalf("expected nil sessionValue omitted from JSON, got %s", string(withoutSess))
	}
}
