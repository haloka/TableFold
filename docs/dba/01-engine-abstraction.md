# 01 · Engine Abstraction, Capability Manifest, and Catalog Model

The existing `DBDriver` in `internal/driver/driver.go` directly exposes `RawDB() *sql.DB` and a two-level `Schema → Table` hierarchy. It cannot support MongoDB (which does not use `database/sql`), PostgreSQL's three-level hierarchy (`Database → Schema → Object`), or SQLite's multi-attached databases (`main` / `temp` / `ATTACH`). This specification defines the layered interfaces that replace it, along with the surrounding capability manifest, catalog model, session model, change plan, and long-running job system.

## 1. Layered Interfaces

### 1.1 Base Layer (`internal/driver`)

```go
type Engine string // "mysql" | "mariadb" | "postgres" | "sqlite" | "mongodb" | "redis"

// Required for all engines.
type EngineDriver interface {
    Engine() Engine
    Profile() ConnectionProfile
    ServerInfo(ctx context.Context) (ServerInfo, error) // version, distribution, topology role, read-only state, server timezone
    Ping(ctx context.Context) error
    ListChildren(ctx context.Context, parent CatalogPath) ([]CatalogNode, error)
    CatalogFingerprint(ctx context.Context, scope CatalogPath) (CatalogFingerprint, error)
    Cancel(ctx context.Context, sessionID string) error // cancel active statement: KILL QUERY / pg_cancel_backend / interrupt / killOp
    Kill(ctx context.Context, sessionID string) error   // terminate session: KILL / pg_terminate_backend / close connection
    Capabilities() *CapabilityManifest
    Close() error
}

// MySQL / PostgreSQL / SQLite
type SQLSessionDriver interface {
    EngineDriver
    Dialect() *SQLDialect
    RawDB() *sql.DB
    AcquireConn(ctx context.Context, scope CatalogPath) (*sql.Conn, string, error) // sticky session + session ID
    DescribeTable(ctx context.Context, path CatalogPath) (*TableDetail, error)
}

// MongoDB
type DocumentSessionDriver interface {
    EngineDriver
    Client() *mongo.Client
    Run(ctx context.Context, cmd DocCommand) (DocCursor, error)
}
```

### 1.2 DBA Capability Layer (`internal/dba`)

Capability interfaces are optional; the service layer probes them via type assertions and returns `ErrNotSupported` with an explanation if unimplemented.

```go
type ObjectInspector interface {
    Inspect(ctx context.Context, p CatalogPath) (*ObjectDetail, error)          // columns, indexes, constraints, partitions, triggers, stats
    ScriptDDL(ctx context.Context, p CatalogPath, o ScriptOptions) (string, error) // native DDL reverse-engineering
}
type WorkloadDiagnoser interface {
    Sessions(ctx context.Context) (*SessionSnapshot, error)
    LockGraph(ctx context.Context) (*LockGraph, error)
    TopStatements(ctx context.Context, q TopQuery) (*TopSnapshot, error)
}
type DeadlockAnalyzer interface { LatestDeadlock(ctx context.Context) (*DeadlockReport, error) } // MySQL
type StorageInternals interface { StorageReport(ctx context.Context, scope CatalogPath) (*StorageReport, error) }
type ReplicationInspector interface { Replication(ctx context.Context) (*ReplicationReport, error) }
type SecurityAuditor interface { PrivilegeMatrix(ctx context.Context) (*PrivilegeMatrix, error) }
type ConfigInspector interface { Settings(ctx context.Context, filter string) ([]Setting, error) }
type HealthChecker interface { RunChecks(ctx context.Context, scope CatalogPath, checks []CheckID, sink JobSink) ([]CheckResult, error) }
type ChangePlanner interface { Plan(ctx context.Context, c Change) (*ChangePlan, error) }
```

`dba.For(drv EngineDriver) *Toolkit` returns a struct whose fields hold the above interfaces (`nil` if unsupported). Service-layer usage follows one uniform pattern:

```go
tk := dba.For(drv)
if tk.Storage == nil { return nil, ErrNotSupported(drv.Capabilities(), "storage.internals") }
```

### 1.3 Existing Code Migration

| Current | Migrate To |
| :--- | :--- |
| `driver.DBDriver` (`mysql.go` / `postgres.go`) | `SQLSessionDriver`; replace `schema` parameter with `CatalogPath` |
| `monitor.Collect` | Engine-specific `WorkloadDiagnoser.Sessions` |
| `stats` capacity snapshot | Keep generic capacity logic; move engine-specific internals into `StorageInternals` |
| `executor` guard / Keyset / fan-out / export | Keep in generic layer; read dialect specifics from `SQLDialect` |
| Two parsers in `executor/explain.go` | Engine-specific `Explainer` implementations outputting unified `PlanNode` |

### 1.4 SQL Dialect Descriptor

| Field | MySQL | PostgreSQL | SQLite |
| :--- | :--- | :--- | :--- |
| Identifier Quoting | `` `x` `` | `"x"` | `"x"` |
| Statement Splitting Special Cases | `DELIMITER` blocks | `$$…$$` function bodies | Trigger `BEGIN … END` |
| Read-Only Session | `SET SESSION TRANSACTION READ ONLY` | `SET SESSION CHARACTERISTICS AS TRANSACTION READ ONLY` | DSN `mode=ro` |
| Cancellation | Side-channel `KILL QUERY <id>` | `pg_cancel_backend(<pid>)` | `ctx` cancel → interrupt |
| Session ID | `CONNECTION_ID()` | `pg_backend_pid()` | Tab ID |
| Transactional DDL | No (implicit commit) | Yes (except `CONCURRENTLY`) | Yes |
| Row-Value Comparison Keyset | Supported | Supported | Supported |

## 2. Capability Manifest

Generated upon successful connection, cached on the connection object, and rebuilt when version or privileges change (on reconnect).

```json
{
  "engine": "postgres", "version": "16.4", "flavor": "postgres",
  "topology": "primary", "readOnly": false,
  "features": {
    "monitor.topSql":        {"level": "partial", "reason": "pg_stat_statements is not installed", "fix": "Add pg_stat_statements to shared_preload_libraries, restart, then run CREATE EXTENSION pg_stat_statements;"},
    "storage.mvcc":          {"level": "full"},
    "replication.slots":     {"level": "full"},
    "inspector.shardDrift":  {"level": "full"},
    "plan.genericPlan":      {"level": "full"}
  },
  "privileges": {"cancelOthers": true, "terminateOthers": false, "readAllSettings": true}
}
```

- `level`: `full` (available); `partial` (available with limitations); `none` (unavailable). Both `partial` and `none` must include `reason`, and `fix` whenever remediable.
- UI rule: `none` → entry grayed out + reason shown on hover; `partial` → entry enabled, yellow banner at top of page showing reason and remediation.

### 2.1 Feature Keys and Engine Support

| Feature Key | MySQL | PostgreSQL | SQLite | MongoDB | Redis | Condition |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `inspector.object` | ✓ | ✓ | ✓ | ✓ | ✓ | — |
| `inspector.shardDrift` | ✓ | ✓ | ✓ | ✓ (date-bucketed collections) | — | Logical table group exists |
| `inspector.schemaProfile` | — | — | — | ✓ | ✓ (key group profile) | — |
| `designer.sqliteRebuild` | — | — | ✓ | — | — | Opened read/write |
| `monitor.sessions` | ✓ | ✓ | File locks | ✓ (`currentOp`) | ✓ (`CLIENT LIST`) | MySQL requires `PROCESS`; Mongo requires `inprog` |
| `monitor.lockGraph` | ✓ | ✓ | — | — | — | MySQL requires read access to `performance_schema` |
| `monitor.topSql` | ✓ | partial | — | partial | ✓ (`SLOWLOG`) | PG requires extension; Mongo requires profiler enabled |
| `monitor.deadlock` | ✓ | — | — | — | — | Requires `PROCESS` |
| `storage.innodb` / `storage.mvcc` / `storage.dbstat` / `storage.chunks` / `storage.memory` | Respective engine | | | | | Mongo sharding requires `mongos` |
| `replication.*` | ✓ | ✓ | — | ✓ | ✓ (`INFO replication` / `CLUSTER`) | MySQL requires `REPLICATION CLIENT` |
| `internals.settings` | ✓ | ✓ | PRAGMA | ✓ | partial (`CONFIG GET`) | Managed clouds may disable `CONFIG` |
| `internals.privileges` | ✓ | ✓ | — | ✓ | ✓ (`ACL LIST`, 6.0+) | — |
| `health.checks` | ✓ (read-only schema audit) | ✓ (read-only schema audit) | ✓ (physical + FK) | ✓ (read-only schema audit) | ✓ (6-point memory/cluster check) | SQLite includes `quick/integrity/foreign_key_check`; others check engine-specific health invariants |
| `plan.buffers` / `plan.genericPlan` | — | ✓ / 16+ | — | — | — | — |
| `query.cancel` | ✓ | ✓ | ✓ | ✓ | partial | Redis main thread is single-threaded; `CLIENT KILL ID` applies to blocking waits |

### 2.2 Privilege Probing

| Engine | Probing Method | Affected Features |
| :--- | :--- | :--- |
| MySQL | Parse `SHOW GRANTS FOR CURRENT_USER()`; probe `SELECT 1 FROM performance_schema.data_locks LIMIT 0` | `PROCESS` → other users' sessions & InnoDB status; `CONNECTION_ADMIN` → KILL others; `REPLICATION CLIENT` → replication status |
| PostgreSQL | `rolsuper`; `pg_has_role(current_user, 'pg_monitor', 'member')`; `pg_signal_backend`; `pg_read_all_settings` | Other users' query text, cancel/terminate others' sessions, read `sourcefile` |
| SQLite | File writability (`os.Stat` + open mode) | All writes, checkpoints, `VACUUM` |
| MongoDB | `connectionStatus` + `showPrivileges: true` | `inprog`, `killop`, `serverStatus`, `replSetGetStatus`, `listDatabases` |
| Redis | `PING` + per-command gentle probing (`INFO`, `CONFIG GET`, `ACL WHOAMI`, `CLIENT LIST`, `SLOWLOG`, `SCAN`) | Settings diff, ACL audit, client monitor, slowlog, cluster topology |

## 3. Catalog Model (`CatalogNode`)

### 3.1 Nodes

```go
type PathSeg struct{ Kind NodeKind; Name string }
type CatalogPath []PathSeg // e.g.: [{db app} {schema public} {table orders}]

type CatalogNode struct {
    Path        CatalogPath
    Kind        NodeKind   // catalog / namespace / folder / table / view / matview / collection / index / ...
    Display     string
    HasChildren bool
    Badges      []Badge    // [TS] [Capped] [Sharded] [STRICT] [WITHOUT ROWID] [FTS5] [Partitions 12]
    Actions     []ActionID // context menu items determined by backend
    GroupKey    string     // folding group key
    Count       int64      // member count in group
}
```

### 3.2 Local Cache Table

`table_catalog` is upgraded to `catalog_nodes`, keeping FTS5:

```sql
CREATE TABLE catalog_nodes (
  connection_id TEXT NOT NULL,
  catalog       TEXT NOT NULL,             -- MySQL DB / PG DB / SQLite attach alias / Mongo DB
  namespace     TEXT NOT NULL DEFAULT '',  -- PG schema; empty for other engines
  kind          TEXT NOT NULL,
  name          TEXT NOT NULL,
  parent_name   TEXT NOT NULL DEFAULT '',  -- parent table of PG child partition, or virtual table of FTS5 shadow table
  group_key     TEXT NOT NULL,
  group_kind    TEXT NOT NULL DEFAULT 'single',
  rule_id       TEXT NOT NULL DEFAULT '',
  flags_json    TEXT NOT NULL DEFAULT '{}',
  synced_at     DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
  PRIMARY KEY (connection_id, catalog, namespace, kind, name)
);
CREATE VIRTUAL TABLE catalog_nodes_fts USING fts5(
  connection_id UNINDEXED, catalog UNINDEXED, namespace UNINDEXED, kind UNINDEXED,
  name, group_key, tokenize = 'unicode61 tokenchars _'
);
```

Migration: copy each row from `table_catalog` into `catalog_nodes` with `kind = 'table'`; for MySQL map `schema_name` → `catalog`; for PG map `schema_name` → `namespace` and set `catalog` to the connected database name. Retain the old table for one release before dropping.

### 3.3 Level-1 Sync (Names Only)

| Engine | Query |
| :--- | :--- |
| MySQL | `SELECT TABLE_NAME, TABLE_TYPE FROM information_schema.TABLES WHERE TABLE_SCHEMA = ?` (omits `TABLE_ROWS` / `DATA_LENGTH`) |
| PostgreSQL | `SELECT n.nspname, c.relname, c.relkind, c.relispartition, i.inhparent::regclass FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace LEFT JOIN pg_inherits i ON i.inhrelid = c.oid WHERE c.relkind IN ('r','p','v','m','f') AND n.nspname NOT IN ('pg_catalog','information_schema') AND n.nspname NOT LIKE 'pg_toast%'` |
| SQLite | Execute `PRAGMA <schema>.table_list` per attached DB (3.37+, includes `type = table/view/virtual/shadow`, `wr`, `strict`) |
| MongoDB | `listCollections` (`nameOnly: false`, extracting `type` and `options.timeseries` / `capped` / `clusteredIndex`) |
| Redis | Bounded `SCAN` sample (`ScanSampleBudget = 10000`, `COUNT 500`) across DB/Cluster masters; never runs `KEYS *` |

### 3.4 Folding Rules

| Rule | Engine | Logic |
| :--- | :--- | :--- |
| Numeric / Date Suffix | All | Existing regex `(_[0-9][0-9.]*)+$` → `_*`, layered with YAML rule packs |
| Declarative Partitions | PostgreSQL | Tables with `relispartition = true` nest under `parent_name` and do not appear at top level; parent badge shows partition count |
| Shadow Tables | SQLite | Tables with `table_list.type = 'shadow'` nest under their owning virtual table; below 3.37 fall back to `<vt>_data/_idx/_content/_docsize/_config` and `<vt>_node/_parent/_rowid` |
| GridFS | MongoDB | Merge `<bucket>.files` + `<bucket>.chunks` into a single "GridFS Bucket" node |
| System Collections | MongoDB | Group `system.*` into a "System" folder |

## 4. Sessions, Cancellation, and Connection Pools

| Engine | Shared Read-Only Pool | Sticky Tab Session | Cancel Active Statement | Session ID |
| :--- | :--- | :--- | :--- | :--- |
| MySQL | `*sql.DB` | One `*sql.Conn` per tab | Side-channel connection runs `KILL QUERY` | `CONNECTION_ID()` |
| PostgreSQL | `*sql.DB` (pgx stdlib) | One `*sql.Conn` per tab | `pg_cancel_backend` | `pg_backend_pid()` |
| SQLite | Read pool (concurrent reads under WAL) | Separate write `*sql.DB` with `MaxOpenConns=1` | `ctx` cancel (driver calls interrupt) | Tab ID |
| MongoDB | One `*mongo.Client` per connection (built-in pool) | Per-tab `ReadPreference` and `maxTimeMS` | Lookup opid in `$currentOp` by `comment` → `killOp` | `comment = "tf:<runId>"` |

| Redis | One `redis.UniversalClient` per DB (`connID\x00dbN` sub-pool) | `—` (`MULTI`/`EXEC` script batch only) | Cancel `ctx` (drops dirty socket); `CLIENT KILL ID` for blocking waits | `CLIENT ID` |

Key to MongoDB cancellation: every command attaches `comment: "tf:<runId>"`. On cancel, first cancel the Go `ctx`, then run:

```js
db.getSiblingDB("admin").aggregate([{ $currentOp: { allUsers: false } }, { $match: { "command.comment": "tf:<runId>" } }])
```

Extract `opid` and run `db.adminCommand({ killOp: 1, op: <opid> })`. All commands attach a default `maxTimeMS`.

SQLite `ATTACH` is per-connection: use `modernc.org/sqlite`'s connection hook to replay the attach list on every newly opened connection so any connection in the pool can execute cross-DB queries.

## 5. Change Plan (`ChangePlan`)

```go
type ChangePlan struct {
    ID          string
    ConnID      string
    Title       string        // e.g., "orders_* add index idx_user_created"
    Steps       []PlanStep
    Risk        RiskLevel     // read / low / high / destructive; see 30-safety.md
    Rollback    []PlanStep    // may be empty; if empty, Reversible = false
    Reversible  bool
    Precheck    []PrecheckResult // affected rows, lock holders, table size
    Notes       []string
}
type PlanStep struct {
    SQL           string   // or Mongo shell command text
    InTransaction bool
    Lock          string   // "INSTANT" | "INPLACE, LOCK=NONE" | "ACCESS EXCLUSIVE (instant)" | "Write lock · full table rewrite"
    RewritesTable bool
    Targets       []string // target physical tables; up to tens of thousands for shard groups
}
```

Flow: UI emits a `Change` (declarative diff) → engine `ChangePlanner.Plan` → preflight checks → frontend renders `ChangePlanBar` (scripts + per-step lock cost badges + risk) → user chooses "Copy to Editor" or "Confirm & Apply" → execution runs as a `Job` (per-table sequential execution, cancellable) → audit log entry written.

## 6. Long-Running Jobs (`Job`)

```go
type Job struct {
    ID, Kind, ConnID string
    State     JobState   // queued / running / done / failed / cancelled
    Progress  float64    // 0–1; -1 when indeterminate
    Done, Total int64
    Log       []JobLine  // last 500 lines
    StartedAt, EndedAt time.Time
}
```

- Reuses existing export task event delivery: Wails Event `job:progress` in desktop mode, SSE `GET /api/jobs/{id}/events` in headless mode.
- Job kinds: `shardAudit`, `schemaDiff`, `healthCheck`, `affinityScan`, `dbstat`, `vacuumInto`, `checkpoint`, `applyPlan`, `mongoSchemaProfile`, `export` (existing).
- The StatusBar `JobCenter` displays running jobs; closing a tab does not cancel a job, and closing the app prompts if jobs are active.

## 7. Code Directory

```text
internal/
  driver/
    driver.go          # EngineDriver / SQLSessionDriver / DocumentSessionDriver, CatalogNode, CapabilityManifest
    decode.go          # CellEnvelope (see 02)
    mysql.go postgres.go
    sqlite_target.go   # Target SQLite: open modes, ATTACH, PRAGMA, WAL
    mongo.go           # mongo-driver/v2, SSH Dialer, EJSON
  dba/
    toolkit.go         # dba.For, ErrNotSupported
    inspector.go shard_audit.go schema_diff.go config_diff.go
    mysql_dba.go postgres_dba.go sqlite_dba.go mongo_dba.go
    changeplan.go      # ChangePlan generation, preflight, execution
  jobs/                # Job scheduling, progress events, cancellation
  audit/               # Local audit log (see 30)
  store/               # catalog_nodes migration, shard_audit / schema_diff result cache
frontend/src/components/
  InspectorView.tsx SchemaDiffView.tsx MongoPipeline.tsx InternalsView.tsx
  MonitorView.tsx DocViews.tsx CellInspector.tsx ChangePlanBar.tsx JobCenter.tsx
```

External pure-Go driver dependencies include `go.mongodb.org/mongo-driver/v2` and `github.com/redis/go-redis/v9`; target SQLite reuses the existing `modernc.org/sqlite v1.64.0` (verified to bundle SQLite 3.54.1 with FTS5, R*Tree, Geopoly, DBSTAT, Session, and STAT4 enabled).
