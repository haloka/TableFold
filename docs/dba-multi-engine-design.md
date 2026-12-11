# TableFold Multi-Engine Professional DBA Evolution — Detailed Design

> **Document Scope**: Building on TableFold's existing architecture (pure Go with zero CGO + dual Wails v3 desktop / headless bastion mode + local SQLite FTS5 catalog engine + safe SQL generation guardrails), this document specifies the Phase 5–9 technical architecture and UI design for expanding engine coverage to **MySQL / PostgreSQL / SQLite / MongoDB**; **Phase 10 Redis / Valkey (KeyFold Pro)** extends this model in [dba/14-redis.md](./dba/14-redis.md) and [dba/README.md](./dba/README.md).

---

## 1. Design Goals and Core Principles

TableFold has established a solid baseline for **folding 60,000+ shards and safely browsing large tables in MySQL / PostgreSQL**. However, leveling up from a "high-performance query client" to an **engine-specialized DBA productivity tool** cannot be achieved by building a mediocre lowest-common-denominator generic wrapper; it requires deep integration with each engine's storage kernel, concurrency model, and native architecture.

This evolution must uphold TableFold's **Four Core Pillars**:
1. **Pure Go, Zero-CGO Cross-Platform Delivery**: All newly added engine drivers (SQLite, MongoDB, etc.) use pure Go implementations, preserving single-binary cross-compilation for macOS/Windows desktop apps and Linux Docker bastion deployments.
2. **Scale-First for Large Databases and Massive Object Counts**: Never run unbounded full-table scans, implicit `COUNT(*)`, or expensive metadata sweeps; all heavy diagnostics rely on **on-demand snapshots + sampling + side-channel system views**.
3. **Non-Silent Writes and Dual-Layer Safety Gates**: Whether modifying SQL tables or MongoDB documents, **in-place silent mutation is strictly prohibited**; all edits go through "safe change statement generation (`UPDATE` / `updateOne($set)` / online DDL templates) + lexical top-level predicate interception + session-level `READ ONLY` / `secondaryPreferred`".
4. **"Unified Skeleton + Engine-Specific Plugin Panels" Architecture**: Common capabilities (connections/SSH, object tree folding, virtual result grid, export) use unified abstractions; engine-specific internals (PG MVCC bloat, MySQL InnoDB deadlocks & MDL, SQLite page-level `dbstat`, Mongo aggregation pipelines & Oplog) mount via **`Capability` trait interfaces + dynamic specialized views**.

---

## 2. Kernel Abstraction Refactoring: Breaking Single Coupling to `database/sql`

The current `DBDriver` in [`driver.go`](../internal/driver/driver.go) directly exposes `RawDB() *sql.DB` and a two-level `Schema -> Table` hierarchy, which cannot accommodate MongoDB (no `database/sql`), PostgreSQL's three-level hierarchy (`Database -> Schema -> Object`), or SQLite's multi-attached databases (`main` + `ATTACH`).

### 2.1 Capability-Driven Driver Matrix

```mermaid
flowchart TD
    subgraph CoreContract["Unified Base Layer (internal/driver)"]
        Base["EngineDriver\n(Lifecycle / Ping / Hierarchical Catalog / Sub-second Cancel / Session Kill)"]
    end

    subgraph ExecCapabilities["Execution Model Trait Interfaces"]
        SQLExec["SQLSessionDriver\n(MySQL / PG / SQLite: Sticky Tx *sql.Conn + Keyset)"]
        DocExec["DocumentSessionDriver\n(MongoDB: MQL / Aggregation Pipeline / BSON Cursor)"]
    end

    subgraph DBACapabilities["DBA Specialization Trait Interfaces (internal/dba)"]
        Inspect["ObjectInspector\n(Native DDL Reverse-Eng / Partitions / Triggers / FKs / Index Stats)"]
        Perf["WorkloadDiagnoser\n(Active Sessions / Lock Dependency Graph / Top SQL Digest / Deadlock Logs)"]
        Storage["StorageInternals\n(PG Bloat & XID / InnoDB Status / SQLite dbstat / WiredTiger)"]
        HA["ReplicationInspector\n(Replication Lag / GTID / PG Slot WAL Backlog / Mongo ReplicaSet & Oplog)"]
        Sec["SecurityAuditor\n(Accounts & Roles / Privilege Matrix / Config Baseline Diff)"]
    end

    Base --> SQLExec
    Base --> DocExec
    SQLExec --> Inspect
    DocExec --> Inspect
    Inspect --> Perf
    Perf --> Storage
    Storage --> HA
    HA --> Sec
```

### 2.2 Unified Four-Engine Object Hierarchy Mapping (`CatalogNode`)

Upgrade the local cache in [`sqlite.go`](../internal/store/sqlite.go) to store multi-engine object hierarchies via a unified `(conn_id, catalog, namespace, kind, name)` key while retaining **FTS5 `< 20ms` search and automatic logical group folding**:

| Dimension | MySQL / MariaDB | PostgreSQL | SQLite | MongoDB |
| :--- | :--- | :--- | :--- | :--- |
| **Connection Target** | `host:port` (+ SSH) | `host:port/dbname` (+ SSH) | Local `.db/.sqlite` file path | `mongodb(+srv)://` topology (+ SSH) |
| **Level-1 Container (`catalog`)** | Database | Database (cross-DB requires separate pool) | `main` / `temp` / `ATTACH` alias | Database |
| **Level-2 Namespace (`namespace`)** | *(Same as Database)* | Schema (`public`, app schemas) | *(None, fixed empty)* | *(None, fixed empty)* |
| **Core Data Objects** | Table, Partitioned Table, View | Table, Partitioned Table, **Materialized View**, View, **Foreign Table (FDW)** | Table (`ROWID` / `WITHOUT ROWID` / `STRICT`), **Virtual Table (FTS5/RTree)**, View | Collection (**Standard / Time-Series / Capped / Clustered**), View |
| **Programmable & Auxiliary Objects** | Procedure, Function, Trigger, Event | Function/Procedure, Trigger, **Sequence**, **Extension**, **Enum/Composite/Domain** | Trigger, Index | Index (**TTL / 2dsphere / Text / Wildcard / Vector**), Validation Schema |
| **TableFold Folding Enhancements** | Fold shards by numeric/date suffix | Shard folding + **auto-grouped declarative parent-child partition tree** | Shard folding + **`PRAGMA table_list` (`type = 'shadow'`) auto-folding for FTS5/RTree shadow tables** | Date-bucketed collection folding (`collections: ~_{ts:yyyyMMdd}`) + GridFS bucket merging |

### 2.3 Lossless Type Wire-Format Extension (Upgrading [`decode.go`](../internal/driver/decode.go))

Building on existing `rawNumeric` (preventing JS $2^{53}-1$ precision loss), extend engine-specific lossless type metadata `CellEnvelope{ value, kind, rawType, meta }`:

- **MySQL**: `UNSIGNED BIGINT` (full `uint64` decimal string), `BIT(n)` (dual `0b...` and Hex display), `ENUM / SET` (with valid enum options for editor completion), `GEOMETRY / POINT / POLYGON` (WKB decoded to WKT + GeoJSON preview), `VECTOR` (MySQL 9 vector dimensions and summary).
- **PostgreSQL**: Strongly typed multi-dimensional `ARRAY`, `JSONB` vs `JSON`, `UUID`, `INET / CIDR / MACADDR`, `INTERVAL`, `RANGE / MULTIRANGE` (e.g., `tstzrange` bound parsing), `HSTORE`, `TSVECTOR`, `OID / regclass`, `pgvector` (`vector(N)`).
- **SQLite (Dynamic Storage Affinity Tagging)**: SQLite's classic pitfall is **declaring a column as `INT` while some rows actually store `'123'` (`TEXT`)**, breaking index lookups and comparisons. The decoder returns the actual per-cell `sqliteStorageClass` (`NULL | INTEGER | REAL | TEXT | BLOB`). When the actual storage class mismatches the declared column affinity, a yellow **`[TEXT≠INT]` affinity drift badge** is rendered in the cell's top-right corner.
- **MongoDB (Extended JSON v2 Lossless Envelope)**: Strictly preserves `ObjectId`, `Decimal128` (exact decimal string), `Int64` / `Int32`, `Date`, **`Timestamp(t, i)`** (Oplog position timestamp), `BinData(subType, previewHex)`, `UUID`, `RegExp`, `MinKey / MaxKey`, and `DBRef`—never downgrading to loose JSON that corrupts field types on write-back.

---

## 3. Four-Engine DBA Deep Capability Matrix

### 3.1 MySQL / MariaDB: InnoDB Internals, Lock Visibility, and HA Specialist

| Module | DBA Pain Point | Professional Capabilities to Add | Underlying Collection & Safety Mechanism |
| :--- | :--- | :--- | :--- |
| **InnoDB Engine Internals** | `SHOW ENGINE INNODB STATUS` outputs thousands of lines of plain text that are hard to parse | **Structured InnoDB Status Panel**:<br>1. **Latest Deadlock Replay**: Parses both deadlocked transactions' SQL, held lock modes (`X, GAP, REC_NOT_GAP`), awaited indexes, and victim transaction into a causal timeline;<br>2. **Undo History List Length** backlog alerts (purge stalled by uncommitted long transactions);<br>3. **Buffer Pool hit rate / dirty page ratio** and **Redo Checkpoint Age flush watermark**. | Read-only execution of `SHOW ENGINE INNODB STATUS` + `information_schema.INNODB_METRICS`, parsed by Go regex/state-machine sections. |
| **Fine-Grained Lock Diagnostics** | Existing [`monitor.go`](../internal/monitor/monitor.go) only shows blocking chains, not which specific row or gap is locked | **Row Lock / Gap Lock / MDL Panoramic Drill-Down**:<br>• Distinguishes **MDL Metadata Locks** (e.g., large-table DDL blocked by an uncommitted long query, causing a cascade of queued SELECTs) from **InnoDB Row Locks**;<br>• Displays `LOCK_MODE` (`S`, `X`, `GAP`, `NEXT-KEY`, `INSERT_INTENTION`), locked index name, and `LOCK_DATA` primary key value. | `performance_schema.data_locks` + `data_lock_waits` + `metadata_locks` (graceful degradation notice when privileges are missing). |
| **Top SQL Digest** | During production CPU spikes, hard to tell which SQL pattern is scanning excessive rows | **Statement Digest Slow-Query Workbench**:<br>Sort by total latency, avg latency, **examined-to-sent ratio (`SUM_ROWS_EXAMINED / SUM_ROWS_SENT`)**, on-disk temp tables (`SUM_CREATED_TMP_DISK_TABLES`), and full table scans (`SUM_SELECT_SCAN`); one-click placeholder substitution into `PlanView` for `EXPLAIN ANALYZE`. | `performance_schema.events_statements_summary_by_digest` (supports **two-snapshot interval delta diff** to inspect live hotspots over the last 10s!). |
| **Online DDL Safety Advisor** | Running raw `ALTER` on a multi-GB table triggers `COPY` and locks production traffic | **Online DDL Preflight & `gh-ost` Template Generator**:<br>Analyzes whether an `ALTER TABLE` statement can run with `ALGORITHM=INSTANT` or `INPLACE, LOCK=NONE` on the target MySQL version; if `COPY` is required and table size exceeds the threshold, triggers a red warning and offers one-click **`gh-ost` / `pt-online-schema-change` command** generation. | Static compatibility evaluation against storage engine, column position, PK rules, and MySQL 8.0/8.4 Instant DDL matrix. |
| **Partitioned Table Lifecycle** | Manually adding/dropping partitions on billion-row daily/monthly tables is error-prone | **Partition Manager**:<br>Visualizes `RANGE / LIST / HASH` partition sizes and bounds (`VALUES LESS THAN`), flags `MAXVALUE` catch-all overflow, and generates scripts to add the next N periods and `DROP / TRUNCATE PARTITION` for expired partitions. | `information_schema.PARTITIONS`. |
| **Replication & GTID** | Hard to diagnose replication lag, broken SQL threads, or GTID set differences | **Replication Topology & Lag Monitor**:<br>IO/SQL thread status, `Seconds_Behind_Source`, parallel applier worker status (`replication_applier_status_by_worker`), **set difference between `Executed_Gtid_Set` and `Retrieved_Gtid_Set`**, and last SQL error details. | `SHOW REPLICA STATUS` + `performance_schema.replication_*`. |

---

### 3.2 PostgreSQL: MVCC Bloat Governance, XID Wraparound Prevention, and Execution Plan Specialist

| Module | DBA Pain Point | Professional Capabilities to Add | Underlying Collection & Safety Mechanism |
| :--- | :--- | :--- | :--- |
| **MVCC Bloat & XID Wraparound Radar** | #1 PG production outage: forced shutdown from XID exhaustion, or Autovacuum blocked by long tx / zombie slots causing severe table bloat | **Vacuum & XID Health Center**:<br>1. **XID / Multixact Age Dashboard**: Monitors database-wide and top-table `age(relfrozenxid)` as a percentage of `autovacuum_freeze_max_age` and the 2.1B hard limit;<br>2. **Dead Tuples (`n_dead_tup`) & Bloat Estimation**: Breaks down **main Heap / `pg_toast` / individual indexes** sizes and estimated bloat;<br>3. **One-Click `xmin` Blocker Culprit Finder**: Cross-checks the **4 culprits** holding back vacuum—long uncommitted transactions, `idle in transaction`, orphaned prepared transactions (`pg_prepared_xacts`), and lagging replication slots (`pg_replication_slots.xmin`);<br>4. **Live Vacuum Progress**: Displays live phase and scan percentage from `pg_stat_progress_vacuum` / `pg_stat_progress_create_index`. | `pg_class` + `pg_stat_user_tables` + `pg_stat_progress_*` + `pg_prepared_xacts` + `pg_replication_slots`; zero full-table scans (avoids slow `pgstattuple` scans in favor of lock-free catalog estimation formulas). |
| **BUFFERS-Level Execution Plans** | Timing alone does not show whether queries are CPU-bound, disk-I/O-bound, cache-missing, or hitting heap too often | **`EXPLAIN (ANALYZE, BUFFERS, WAL)` Deep View**:<br>Extends [`PlanView.tsx`](../frontend/src/components/PlanView.tsx) nodes with:<br>• **`Shared Hit / Read / Dirtied / Temp Written` block heatbars** (exclusive per node after subtracting children, immediately pinpointing physical I/O bottlenecks);<br>• Flags disk sorts (`External Merge Disk: 128MB`) vs in-memory sorts;<br>• Highlights **`Heap Fetches`** on `Index Only Scan` (if > 10%, automatically warns that the Visibility Map is stale and `VACUUM` is needed). | `SELECT` runs inside `BEGIN READ ONLY; EXPLAIN …; ROLLBACK;`; write statements run inside `BEGIN; EXPLAIN (ANALYZE, …) …; ROLLBACK;` (with warning that sequence/trigger side effects do not roll back), and `ANALYZE` is disabled by default for write plans on `PROD`. |
| **`pg_stat_statements` Workbench** | Identifying slow SQL, heavy physical-read queries, and temp-file offenders | **PG Top SQL Analyzer**:<br>Auto-detects whether `pg_stat_statements` is enabled; sorts by total time, mean time, stddev (jittery SQL), **cache hit ratio**, and `temp_blks_written`; supports delta diff between two snapshots. | `pg_stat_statements` (automatically handles PG 13+ `total_exec_time` vs legacy `total_time`). |
| **Replication Slot & WAL Disk-Full Alerts** | Inactive logical replication slots retain WAL indefinitely after subscriber disconnect, filling disks | **WAL & Replication Slots Monitor**:<br>Lists physical/logical replication streams (`pg_stat_replication` Write/Flush/Replay lag in bytes and seconds) and all slots; **pins and highlights red alerts for zombie slots with `active = false` and `retained_wal > 1GB`**. | `pg_replication_slots` + `pg_wal_lsn_diff(pg_current_wal_lsn(), restart_lsn)`. |
| **Index Health & Partition Tree** | Failed `CREATE INDEX CONCURRENTLY` leaves `INVALID` indexes consuming space and slowing writes | **Index Governance & Declarative Partition Panel**:<br>• Automatically scans for **`indisvalid = false` (invalid indexes)**, zero-scan zombie indexes (`idx_scan = 0`), and prefix-redundant indexes, with one-click `REINDEX CONCURRENTLY` / `DROP INDEX CONCURRENTLY` generation;<br>• Renders declarative partition bounds (`pg_get_expr(relpartbound, oid)`) in a tree and generates `ATTACH / DETACH PARTITION CONCURRENTLY`. | `pg_index` + `pg_stat_user_indexes` + `pg_inherits` + `pg_partitioned_table`. |

---

### 3.3 SQLite: Page-Level File Inspection, WAL Concurrency Control, and Embedded Architecture Specialist

Powered by the already-integrated pure-Go `modernc.org/sqlite`, TableFold delivers kernel-level SQLite tooling with zero CGO:

| Module | DBA / Embedded Dev Pain Point | Professional Capabilities to Add | Underlying Collection & Safety Mechanism |
| :--- | :--- | :--- | :--- |
| **Zero-Mutation Open & Multi-DB Attach** | Opening a `.db` snapshot pulled from production creates `-wal/-shm` files and alters its hash; cannot join across multiple `.db` files | **Safe Open Modes & Visual `ATTACH`**:<br>• Supports **immutable snapshot mode (`mode=ro&immutable=1`)** for forensic/backup files, guaranteeing zero bytes written to disk; detects non-empty `-wal` files before opening and prompts to "Copy to temp directory and open read-only" or warns that WAL transactions may be invisible;<br>• Supports visually attaching up to 10 auxiliary `.db` files per connection (`ATTACH DATABASE '...' AS log_db`), displayed side-by-side in the left object tree and queryable via cross-DB `JOIN`. | DSN URI parameters + pre-open `-wal` detection + connection hook replaying the `ATTACH` list. |
| **WAL Checkpoint & Sidecar Monitor** | `-wal` grows to multiple GBs without auto-truncation, or concurrent writes hit `SQLITE_BUSY` | **WAL & File Lock Status Panel**:<br>• Live byte sizes of main DB, `-wal`, and `-shm` files, `page_size`, `page_count`, and `freelist_count` (fragmented free page ratio);<br>• One-click safe `PRAGMA wal_checkpoint(PASSIVE / FULL / TRUNCATE)` showing `{busy, log, checkpointed}` frame counts;<br>• One-click online hot backup export: **`VACUUM INTO '/path/compact_copy.db'`** (defragmented offline copy without disturbing live connections). | OS file `Stat` + `PRAGMA` commands. |
| **`dbstat` B-Tree Page-Level Storage Analyzer** | Unclear which table, index, or large `BLOB` overflow pages consume single-file size | **Page-Level Space Heatmap**:<br>• Uses the built-in `dbstat` virtual table to tally **B-Tree leaf pages, interior pages, `overflow` pages, unused gap bytes (`unused`), and true fill factor** per table/index;<br>• Pinpoints large-field tables generating excessive overflow pages to guide table splitting or compression. | `SELECT name, pagetype, count(*), sum(payload), sum(unused) FROM dbstat GROUP BY 1, 2` (triggered manually on demand). |
| **`PRAGMA` Console & Integrity / FK Health Check** | `foreign_keys` defaults to `OFF`, accumulating orphan rows in production; power loss causes page corruption | **One-Click Deep Health Center**:<br>1. **Kernel Parameters Panel**: Search and toggle `journal_mode`, `synchronous`, `foreign_keys`, `busy_timeout`, `mmap_size`, `auto_vacuum`, `user_version`, `application_id`;<br>2. **B-Tree Physical Check**: `PRAGMA quick_check` / `integrity_check`;<br>3. **Foreign Key Orphan Scan**: Runs `PRAGMA foreign_key_check`, lists offending child tables, `rowid`, and missing parent tables—**clicking a violation jumps straight to and highlights that row**! | Read-only check commands + targeted `rowid` jump query generation. |
| **Type Affinity Audit & 12-Step Safe Table Rebuild Wizard** | SQLite's dynamic typing allows strings and numbers in the same column; `ALTER TABLE` cannot change column types, PKs, or FKs | **Affinity Scan + Official 12-Step Transactional Rebuild Generator**:<br>• Runs `SELECT typeof(col), count(*) GROUP BY 1` audits on selected tables to catch `TEXT` rows polluting `INTEGER` columns;<br>• Visual schema editor generates **SQLite's official 12-step safe transactional table-rebuild script** (disable FKs → begin tx → create new table → map & copy rows → drop old table → rename → recreate all dependent indexes/triggers/views → `foreign_key_check` → commit) and sends it to the editor for manual review and execution. | Parses `sqlite_schema` to reconstruct dependent indexes, triggers, and views completely; zero silent background DDL. |

---

### 3.4 MongoDB: BSON Polymorphic Views, Aggregation Pipeline Studio, and Cluster Operations Specialist

Integrates the official pure-Go driver `go.mongodb.org/mongo-driver/v2` (zero CGO), reusing [`ssh.go`](../internal/driver/ssh.go) for pure-memory SSH tunnel dialing:

| Module | DBA / Developer Pain Point | Professional Capabilities to Add | Underlying Collection & Safety Mechanism |
| :--- | :--- | :--- | :--- |
| **Topology Awareness & Secondary Read Isolation** | Heavy analytical queries hit the Primary and spike production write latency | **ReplicaSet / Sharded Topology-Aware Connections**:<br>Auto-detects Standalone / ReplicaSet / `mongos`; **supports per-connection or per-tab `ReadPreference` switching (e.g., `secondaryPreferred` + `maxStalenessSeconds >= 90s`)**, routing analytical sampling and exports to secondaries by default! | `mongo-driver/v2` `readpref` + `hello` / `isMaster` topology probing + minimum threshold validation. |
| **Tri-State Result Views & Safe `$set` Generation** | Deeply nested documents don't fit flat grids, while raw JSON prevents side-by-side comparison across hundreds of rows; naive whole-document saves overwrite concurrent updates | **Seamless Table / Tree / EJSON Views + Partial `$set` Generator**:<br>• **Flattened Table View**: Samples top-level and frequent nested paths into a virtualized grid compatible with box-selection stats;<br>• **BSON Type Tree View**: Color-coded pills show true BSON types (`ObjectId`, `Decimal128`, `Date`, `Int64`);<br>• **Safe Edits**: Double-clicking any nested node (e.g., `profile.vipLevel`) never submits silently; instead it generates `db.users.updateOne({ _id: ObjectId("...") }, { $set: { "profile.vipLevel": NumberInt(3) } })` in the editor; empty-filter `{}` `updateMany / deleteMany` triggers the same `PROD` double-confirmation safety gate. | Accurate deserialization keyed by `_id`'s original BSON type (distinguishing string `"65f..."` from `ObjectId("65f...")`!). |
| **Visual Aggregation Pipeline Studio** | Hand-writing deeply nested `aggregate([...])` brackets is error-prone; hard to pinpoint which stage filtered out all documents | **Stage Cards + Live Per-Stage Sampling Preview**:<br>• Breaks `$match` / `$project` / `$lookup` / `$unwind` / `$group` / `$sort` / `$addFields` into toggleable (enable/disable for debugging), drag-reorderable stage cards bidirectionally synced with full MQL code;<br>• **Stage Preview**: Clicking stage $K$ automatically executes stages $1..K$ with an appended `$limit: 20` on the right to inspect shape transformations at that step. | Automatically appends `$limit` and `maxTimeMS` guardrails to preview pipelines, preferring `secondaryPreferred`. |
| **Schema Polymorphic Sampler** | Schemaless collections accumulate mixed `String`, `Int32`, `Double`, and `null` values in the same field, breaking apps or indexes | **Schema Profiler & JSON Schema Validator**:<br>Samples N documents (default `$sample: { size: 1000 }`), computes per-path **presence %, BSON polymorphic type distribution bars (e.g., `88% Int64 \| 10% String ⚠️ \| 2% Null`)**, and top value distributions; inspects and edits collection `$jsonSchema` validation rules. | `$sample` pipeline + Go streaming BSON type-frequency aggregator with constant memory. |
| **Execution Plans & Index Governance** | Slow queries trigger `COLLSCAN` or fail the 100MB in-memory sort limit | **Mongo Explain Visualizer & Zombie Index Cleanup**:<br>• Graphical `explain("executionStats")` (supporting classic and 7.0+ SBE `queryPlan`): highlights **Winning Plan vs Rejected Plans**, **`COLLSCAN` red alerts**, **`totalDocsExamined : nReturned` scan amplification ratio**, and memory/disk `SORT` stages;<br>• Aggregates `$indexStats` to display **`ops` hit counts** since startup, providing a two-step safe workflow ("Hide (`hidden: true`) → Drop") alongside visual badges for **TTL (`expireAfterSeconds`)**, Wildcard, 2dsphere, and conditional Vector Search indexes (gated by `listSearchIndexes` availability). | `explain` command + `aggregate([{ $indexStats: {} }])` + capability manifest probe. |
| **Cluster Ops: `currentOp` / Oplog / Shard Balance** | Slow aggregations saturate connection pools requiring urgent `killOp`; short Oplog windows drop secondaries; uneven shard keys cause Jumbo Chunks | **Mongo DBA Monitoring Trio**:<br>1. **Live `currentOp` Monitor**: Integrated into `MonitorView`, showing elapsed seconds, client IP, `planSummary`, index build progress, and lock waits, with double-confirmed **`db.killOp(opid)`**;<br>2. **ReplicaSet & Oplog Window Radar**: Shows member roles, replication lag seconds, and **Oplog first-to-last time span (`< 24h` yellow warning, `< 4h` red alert)**;<br>3. **Sharded Cluster Skew View**: Integrated into `CapacityView`, showing collection Shard Keys, per-shard **data-size skew ratio (`SkewRatio` = Max/Median, as 6.0+ balancer balances by data size; chunk count shown as reference)**, Balancer state, and Jumbo Chunks. | `adminCommand({ currentOp: 1 })`, `replSetGetStatus`, first/last entry lookup on `local.oplog.rs` (no full scan!), `config.collections` / `config.chunks` + `$collStats`. |

---

## 4. Cross-Engine General DBA Modules

Beyond single-engine depth, professional DBAs rely on **4 cross-engine horizontal tools**:

1. **Intra-Group 60,000-Shard Schema Drift Audit (TableFold Core Differentiator)**
   - **Pain Point**: Across tens of thousands of shards, a partial deployment failure leaves 3 tables in `orders_000..127` missing a composite index or having a mismatched column default—invisible until traffic routes to those shards and fails in production.
   - **Design**: Uses the logical group's representative table (e.g., `orders_000`) as the golden baseline, streams column/index fingerprints across all shards in the background at low concurrency for hash comparison, pinpoints drifted shards in seconds, and **generates a single remediation DDL script targeting only the drifted shards**.
2. **Cross-Environment Schema Diff & Migration Script Generation (Environment Schema Diff)**
   - Select a source connection (e.g., `STAGING`) and target connection (e.g., `PROD`) to compare tables, columns, indexes, partitions, views, and routines (side-by-side highlighted diff) and generate both forward and rollback SQL scripts.
3. **Instance Parameter Search & Dual-Instance Config Diff (Server Variables & Config Diff)**
   - Unified wrapper over MySQL `GLOBAL/SESSION VARIABLES`, PG `pg_settings` (including `pending_restart` flags and `sourcefile`), SQLite `PRAGMA`, and MongoDB `getParameter`; supports **side-by-side diff between primary and replica, or two production instances, showing only mismatches** (answering "why do primary and replica pick different execution plans for the same SQL?").
4. **Accounts, Roles & Privileges Read-Only Audit Matrix (Security & Privilege Matrix)**
   - Visualizes MySQL `USER@HOST` privilege hierarchies, PG `pg_roles` inheritance trees and table/schema ACLs, and MongoDB `usersInfo` / `rolesInfo`; automatically flags risks (e.g., public `%`-bound privileged write accounts, superuser sprawl, blank passwords, or missing expiration policies).

---

## 5. Page System and Detailed UI Interaction Design

Building on the existing [`Shell.tsx`](../frontend/src/components/Shell.tsx) (`TopBar` + left `ActivityRail` + virtualized `ObjectExplorer` sidebar + multi-tab `Doc` workspace + bottom `StatusBar`), the UI maintains a minimalist, high-signal-to-noise engineering aesthetic and **dynamically adapts to the `CapabilityManifest` returned by the backend for the active connection** (unsupported items are disabled/grayed with an explanation rather than hidden). See [`tablefold-full-ui-design.html`](./ui/tablefold-full-ui-design.html) for all 37 high-fidelity UI artboards and [`40-ui-pages.md`](./dba/40-ui-pages.md) for detailed interaction specs.

### 5.1 Expanded `ActivityRail` (8 Icons) and `DocKind` System

- **`TopBar` right-side global tools**: Retains connection read-only/read-preference pill, `Query History (clock)`, `Theme Toggle (sun/moon)`, and `Settings (gear)`.
- **`StatusBar` v2 right-side**: Adds a global **`JobCenter`** trigger showing live running job count and progress; closing tabs does not terminate background jobs.
- **Bottom `ChangePlanBar`**: Every page involving schema changes, parameter changes, privilege updates, or maintenance mounts a unified change plan bar at the bottom (step list + lock cost badges + risk level + "Copy to Editor" / "Confirm & Apply…").
- **Updated `DocKind` in [`types.ts`](../frontend/src/types.ts)**:
  `export type DocKind = 'query' | 'inspector' | 'schema-diff' | 'capacity' | 'rules' | 'monitor' | 'internals' | 'designer' | 'transfer' | 'audit';`

| Left Rail Icon Entry | Corresponding Sidebar / Tab (`DocKind`) | Engine-Adaptive Behavior |
| :--- | :--- | :--- |
| `database` Object Explorer | Sidebar `ObjectExplorer` v2 | MySQL 2-level tree / PG `Schema` 3-level tree + partition subtree / SQLite multi-attached DBs + `type='shadow'` folding / Mongo collection badges `[TS]` `[Capped]` `[Sharded]` + GridFS buckets |
| `search` Quick Open (`Ctrl+P`) | `QuickOpen` Modal | Searches table groups, shards, collections, columns, server variable names, and engine-specific DBA diagnostic commands (supports `Ctrl+I / Alt+F1` to open inspector directly) |
| `braces` Snippets & Templates | Sidebar `SnippetsPanel` | Common SQL / `@logical` / MQL templates and custom snippets (preserves existing sidebar capabilities) |
| `layers` Structure & Drift Diff *(New)* | `inspector` / `schema-diff` / `designer` | Deep single-object inspector + **intra-group shard schema drift audit** + cross-environment Schema Diff + Visual Table Designer (Phase 9) |
| `route` Sharding & Bucketing Rules | `rules` | SQL logical shard YAML v2 rule packs (`~_{col}`) / Mongo date-bucketed collection rules |
| `pie` Capacity, Bloat & Storage *(Upgraded)* | `capacity` v2 | General capacity rankings + **engine-specific storage sub-tabs** (InnoDB 4 cards & partitions / PG MVCC bloat & XID / SQLite `dbstat` page analysis / Mongo data-size shard balance) |
| `activity` Sessions, Locks & Slow SQL *(Upgraded)* | `monitor` v2 | Live sessions/`currentOp` + **visual lock blocking topology tree** + **Top SQL digest (`pg_stat_statements` / Digest)** + **InnoDB deadlock replay** |
| `sliders` Internals & Security Audit *(New)* | `internals` / `audit` | Settings search & dual-DB diff / Replication & PG slots & Mongo Oplog / Privilege matrix / 4-engine DB health checks & SQLite `PRAGMA` / Local audit log (Phase 9) |

---

### 5.2 Wireframe Designs for New and Upgraded Core Pages

#### Screen 1: Multi-Engine Connection Modal (Upgrading [`ConnectionModal.tsx`](../frontend/src/components/ConnectionModal.tsx))

```text
+-------------------------------------------------------------------------------+
| New / Edit Database Connection                                            [X] |
+-------------------------------------------------------------------------------+
| Engine:      [● MySQL]   [○ PostgreSQL]   [○ SQLite]   [○ MongoDB]            |
| Environment: [PROD Red] [STAGING Amber] [DEV Blue] [LOCAL Gray] [✓] Read-Only |
+-------------------------------------------------------------------------------+
| (Dynamic form when SQLite is selected):                                       |
| Primary DB File: [ /data/snapshots/app_20261208.db             ] [Browse…]    |
| Open Mode:       (●) Immutable Read-Only Snapshot (immutable=1, 0 WAL writes) |
|                  (○) Standard Read/Write (WAL-aware, busy_timeout = 5000ms)   |
| Attached DBs (ATTACH):                                                        |
|   + Alias [ archive ] -> [ /data/snapshots/archive_2025.db ]         [Remove] |
|   [+ Add ATTACH Database File]                                                |
|                                                                               |
| (Dynamic form when MongoDB is selected):                                      |
| Connection Mode: [Host List / ReplicaSet] | [SRV / Connection URI]            |
| Hosts:       [ mongo-rs0-1:27017, mongo-rs0-2:27017 ]  ReplicaSet: [ rs0    ] |
| Auth DB:     [ admin ]   Mechanism: [ SCRAM-SHA-256 v ] ReadPref: [ secondaryPreferred v] |
| [▸ SSH Bastion Tunnel]   [▸ TLS / X.509 Certificate]                          |
+-------------------------------------------------------------------------------+
| [Test Connection (shows version/role/topology)]            [Cancel]  [Save]   |
+-------------------------------------------------------------------------------+
```

#### Screen 2: Deep Object Structure & Shard Drift Audit Page (New `ObjectInspector & ShardDiffView`)

Right-click any table, logical table group, or collection and click **"Structure & DBA Inspector (`Ctrl+I`)"**:

```text
+---------------------------------------------------------------------------------------+
| [PROD] app_core · @orders_* (128 physical shards · representative orders_000 · InnoDB)|
+---------------------------------------------------------------------------------------+
| [Columns (18)] [Indexes & Hits (5)] [Partitions/TOAST] [FKs/Triggers] [DDL] [★Drift]  |
+---------------------------------------------------------------------------------------+
| ★ Intra-Group 128-Shard Schema Consistency Audit [Start Audit (conc=4)] 0.8s ⚠ Drifted|
|                                                                                       |
| Baseline: orders_000 (fingerprint #a83f1c) — 125 / 128 shards match identically       |
| Drifted Shards (3):                                                                   |
| ┌─────────────────┬────────────────────────┬────────────────────────────────────────┐ |
| │ Shard Table     │ Drift Type             │ Details                                │ |
| ├─────────────────┼────────────────────────┼────────────────────────────────────────┤ |
| │ orders_094      │ Missing Index          │ Missing idx_user_created (user_id, ct) │ |
| │ orders_095      │ Missing Index          │ Missing idx_user_created (user_id, ct) │ |
| │ orders_127      │ Collation Mismatch     │ remark column is utf8mb4_general_ci    │ |
| └─────────────────┴────────────────────────┴────────────────────────────────────────┘ |
| [Generate Fix DDL for 3 Drifted Shards to Editor (with ALGORITHM=INPLACE, LOCK=NONE)] |
+---------------------------------------------------------------------------------------+
```
*(Note: For MongoDB, the first tab automatically becomes **`[Schema Polymorphic Profiler]`**, displaying field presence and BSON type distribution bars across 1,000 sampled documents; for SQLite, it provides an entry point to the **`[12-Step Safe Table Rebuild Wizard]`**.)*

#### Screen 3: MongoDB Dual-Mode Query & Visual Aggregation Pipeline Workbench (Extending Query `Doc`)

When a tab is bound to a MongoDB connection, the query area supports toggling between **`[MQL Script]`** and **`[Pipeline Studio]`**:

```text
+---------------------------------------------------------------------------------------+
| Collection: [ orders v ]  Mode: [○ MQL Script | ● Pipeline Studio]  Read: [secondary] |
| [▶ Run Full Pipeline] [⚡ Explain Stats] [Export]            Timeout Guard: [10,000ms]|
+-----------------------------------------+---------------------------------------------+
| Pipeline Stages (Toggle / Drag Reorder) | Stage #2 ($group) Live Sample (Top 20)      |
|                                         |                                             |
| [✓] #1 [$match v]         [Dup] [Del]   | Elapsed: 18 ms · Input Sample -> 14 docs    |
|   { "status": "PAID",                   | ▸ { _id: "VIP", total: Decimal128("9820.50")|
|     "createdAt": { "$gte": ISODate(..)} |     count: Int64("42") }                    |
|                                         | ▸ { _id: "STD", total: Decimal128("3105.00")|
| [✓] #2 [$group v]  ◀ Selected           |     count: Int64("119") }                   |
|   { "_id": "$tier",                     |                                             |
|     "total": { "$sum": "$amount" },     |                                             |
|     "count": { "$sum": 1 } }            |                                             |
|                                         |                                             |
| [ ] #3 [$sort  v] (Disabled for debug)  |                                             |
| [+ Add Stage ($lookup / $project ...)]  | [Sync to Full db.orders.aggregate Code ↗]   |
+-----------------------------------------+---------------------------------------------+
| Results: [▦ Flat Grid] [🌲 BSON Type Tree] [{ } EJSON Source] [📊 Explain Plan Tree]   |
+---------------------------------------------------------------------------------------+
```

#### Screen 4: Sessions, Lock Graph, Deadlock Replay & Top SQL Diagnostics (Upgrading [`MonitorView.tsx`](../frontend/src/components/MonitorView.tsx))

Upgrades the existing single-page monitor into a **4-subview live war room**:

```text
+---------------------------------------------------------------------------------------+
| Session & Perf War Room · [PROD] core-pg-primary  [Refresh Now] [Interval Delta: 10sΔ]|
+---------------------------------------------------------------------------------------+
| [Active Sessions (42)] [🔗 Lock Blocking Tree (2)] [🔥 Top SQL Digest] [💀 Deadlocks] |
+---------------------------------------------------------------------------------------+
| 🔗 Root-Cause Blocking Tree (auto-folds downstream victims, pinpoints root blocker):   |
|                                                                                       |
| 🔴 [Root Blocker] PID 18492 · app_billing · State: idle in transaction (held 142s)    |
|    Held: RowExclusiveLock on public.orders_012 · Last SQL: UPDATE orders_012 SET ...  |
|    [⚡ Cancel Query pg_cancel]  [☠ Terminate Session pg_terminate (Confirm Required)] |
|     ├── 🟠 [Waiting 89s] PID 19004 · app_api · Awaits ShareLock (Tx) · UPDATE orders..|
|     └── 🔴 [Waiting 64s] PID 19110 · dba_mig · Awaits AccessExclusiveLock · ALTER ... |
|          └── 🟡 [MDL/Queue Cascade 61s] 17 SELECT sessions queued behind DDL [Expand…] |
+---------------------------------------------------------------------------------------+
```
- **Top SQL Digest Sub-Tab**: Sort by total time / mean time / physical block reads `shared_blks_read` / scan amplification `rows_examined/rows_sent` / temp disk spill size; clicking any row previews the normalized SQL at the bottom with one-click "Send to New Query Tab + `EXPLAIN`".
- **Latest Deadlock Sub-Tab** (MySQL-only): Renders a two-column timeline diagram of **Transaction A vs Transaction B** lock acquisition cycles from `SHOW ENGINE INNODB STATUS`.

#### Screen 5: Capacity, MVCC Bloat & Page-Level Engine Storage Inspector (Upgrading `CapacityView` in [`DocViews.tsx`](../frontend/src/components/DocViews.tsx))

Retains the existing "Logical Group Ranking + Shard Skew + 24h/7d Growth Trend" while adding engine-specific internals cards and sub-tabs at the top:
- **PostgreSQL Mode adds `[MVCC Bloat & XID Wraparound]` tab**:
  - Top 4 cards: `Max XID Age (38% Safe)`, `Total DB Dead Tuples`, `Oldest xmin Blocker Tx/Slot`, `Active Autovacuum Progress (2)`;
  - Columns: `Table / Logical Group` | `Heap Size` | `TOAST Size` | `Index Size` | `Dead Tuple %` | `XID Freeze Age` | `Last Autovacuum` | `[Copy VACUUM / REINDEX CONCURRENTLY]`.
- **SQLite Mode adds `[dbstat Page Fill & WAL]` tab**:
  - Top 4 cards: `Main DB File Size`, `-wal Sidecar Size [Checkpoint]`, `Page Size × Page Count`, `Freelist Pages [VACUUM INTO Backup]`;
  - Columns: `B-Tree Object (Table/Index)` | `Total Pages` | `Leaf Pages` | `Overflow Page % (Highlights Large BLOBs)` | `Avg Page Fill %`.
- **MongoDB Mode adds `[Shard Chunk Balance & WiredTiger]` tab**:
  - Shows WiredTiger cache dirty-page watermarks plus a per-shard bar chart of collection distribution across `shard01 / shard02 / shard03` and Jumbo Chunk flags.

#### Screen 6: Instance Internals, HA Replication & Config Diff (New `EngineInternalsView`)

```text
+---------------------------------------------------------------------------------------+
| Instance Engine Internals · [PROD] core-mysql-01 (MySQL 8.4.2)                        |
+---------------------------------------------------------------------------------------+
| [⚙ Settings & Dual Diff] [🔄 Replication / WAL Slots / Oplog] [🛡 Privileges] [🩺 Health]|
+---------------------------------------------------------------------------------------+
| Search Param: [ innodb_flush                   ]  Compare With: [ PROD-replica-02  v ]|
| [✓] Show Only Differences (3 mismatches found)                                        |
| ┌──────────────────────────────────┬─────────────────┬─────────────────┬────────────┐ |
| │ Variable Name                    │ Current (Primary)│ Baseline (Replica)│ Dynamic? │ |
| ├──────────────────────────────────┼─────────────────┼─────────────────┼────────────┤ |
| │ innodb_flush_log_at_trx_commit   │ 1 (Strict ACID) │ 2 ⚠️ (Fast Sync)│ DYNAMIC    │ |
| │ sync_binlog                      │ 1               │ 0 ⚠️            │ DYNAMIC    │ |
| │ max_connections                  │ 4000            │ 2000 ⚠️         │ DYNAMIC    │ |
| └──────────────────────────────────┴─────────────────┴─────────────────┴────────────┘ |
+---------------------------------------------------------------------------------------+
```

#### Screen 7: Polymorphic Cell Deep Inspector (Upgrading [`CellInspector.tsx`](../frontend/src/components/CellInspector.tsx))

The right drawer switches specialized renderers automatically based on `CellEnvelope` kind:
- **JSON / JSONB / BSON Tree**: Supports keyword filtering, node collapse/expand, and one-click copying of the engine-specific path extraction expression (e.g., MySQL `col->>'$.user.id'`, PG `col #>> '{user,id}'`, Mongo `"user.id"`).
- **Spatial Geometry (`GEOMETRY / PostGIS / 2dsphere`)**: Built-in lightweight zero-dependency SVG canvas rendering `POINT / LINESTRING / POLYGON` shapes with WKT / GeoJSON toggle, area, and vertex count.
- **Binary (`BLOB / BYTEA / BinData`)**: Professional `Hex + ASCII` dual-pane viewer with automatic magic-byte sniffing (PNG/JPEG/PDF/Gzip/Protobuf header hints).
- **Vectors (`pgvector / MySQL VECTOR / Mongo Vector`)**: Displays dimension $D$, $L_2$ norm, min/max/mean mini-histogram, and float-array copy.

---

## 6. Code Directory Expansion Plan and Pure-Go Dependencies

Integrates seamlessly into the existing repository layout with zero breaking changes:

```text
internal/
  driver/
    driver.go          # EngineDriver base contract + Capability interfaces + CatalogNode
    decode.go          # Extended CellEnvelope (BSON / Array / Geometry / SQLite StorageClass)
    mysql.go           # Existing MySQL driver adapted to new interfaces
    postgres.go        # Existing PG driver upgraded for multi-schema (namespace)
    sqlite_target.go   # [New] Target SQLite driver (immutable / ATTACH / PRAGMA / WAL)
    mongo.go           # [New] Pure-Go mongo-driver/v2 driver (ReplicaSet / SSH Dialer / EJSON)
  dba/
    inspector.go       # [New] Full table/collection metadata, partitions, FKs, triggers, native DDL
    shard_audit.go     # [New] Streaming hash drift auditor for 60,000-shard logical groups
    schema_diff.go     # [New] Cross-connection Schema Diff & forward/rollback DDL generator
    mysql_dba.go       # [New] InnoDB Status deadlock parser, data_locks, Digest Top SQL, Online DDL preflight
    postgres_dba.go    # [New] XID wraparound/bloat estimator, xmin culprit finder, pg_stat_statements, WAL slots
    sqlite_dba.go      # [New] dbstat page analyzer, integrity/foreign_key_check, 12-step safe rebuild generator
    mongo_dba.go       # [New] Pipeline stage sampler, Schema Profiler, currentOp, Oplog window, Chunk skew
    config_diff.go     # [New] Cross-instance settings diff & read-only privilege audit

frontend/src/components/
  InspectorView.tsx    # [New] Object structure inspector + intra-group shard drift audit + Mongo Schema profiler
  SchemaDiffView.tsx   # [New] Cross-environment schema diff & DDL migration script view
  MongoPipeline.tsx    # [New] MongoDB visual aggregation pipeline builder + per-stage live preview
  InternalsView.tsx    # [New] Settings diff, replication/slots/Oplog, SQLite PRAGMA checks, privilege matrix
  MonitorView.tsx      # [Upgraded] Blocking dependency tree, Top SQL digest, InnoDB deadlock replay
  DocViews.tsx         # [Upgraded] CapacityView hosting PG bloat/XID, SQLite dbstat, and Mongo Chunks sub-tabs
  CellInspector.tsx    # [Upgraded] JSON path copy, WKT/GeoJSON SVG preview, Hex viewer, vector summary
```

**New External Dependencies (100% Pure Go, Zero CGO)**:
- **Target SQLite Driver**: Reuses existing `modernc.org/sqlite` (zero new dependency; already bundles `fts5`, `json1`, `rtree`, `dbstat`).
- **MongoDB Driver**: `go.mongodb.org/mongo-driver/v2` (official pure-Go driver, directly wired to `internal/driver/ssh.go`'s `ContextDialer`).

---

## 7. Phased Delivery Roadmap

Recommended execution sequence: **"Core Abstraction First → Rapid SQLite Loop → Deep MySQL/PG DBA Tooling → MongoDB Dual-Mode Workbench"**:

- **Phase 5: Multi-Engine Foundation Refactor + SQLite Pro (recommended split: 5a Foundation + Read-Only Browse / 5b Health Checks + dbstat + Rebuild; ~2–3 weeks total)**
  - Implement `EngineDriver` capability decoupling, `CapabilityManifest`, `JobCenter`, `ChangePlanBar`, and PG three-level `Database -> Schema -> Object` catalog tree;
  - Ship **full SQLite DBA capabilities**: file picker / pre-`immutable` `-wal` check / visual `ATTACH`, auto-folding `table_list.type='shadow'` shadow tables, cell-level dynamic storage affinity drift badges, `dbstat` page-fill & overflow analysis, `PRAGMA` console, `integrity_check` & `foreign_key_check` orphan-row jump (including `WITHOUT ROWID` `LEFT JOIN`), and the **12-Step Safe Transactional Table Rebuild Wizard**.
- **Phase 6: MySQL & PostgreSQL Deep DBA War Room (~1.5–2 weeks)**
  - Upgrade `MonitorView` v2: **Lock blocking causal tree**, MySQL `data_locks` row/gap/MDL breakdown, **`SHOW ENGINE INNODB STATUS` visual deadlock replay**, Top SQL workbench (`pg_stat_statements` & MySQL Statement Digest interval delta sampling + logical group aggregation);
  - Upgrade `CapacityView` v2: **PG MVCC dead-tuple bloat & XID wraparound radar + `xmin` blocker finder + live Vacuum progress**, MySQL InnoDB 4 status cards, partition lifecycle manager, and Online DDL safety gate (`gh-ost --ask-pass` template generation);
  - Add `InternalsView`: dual-instance settings diff, MySQL GTID/Worker & PG replication slot WAL alerts, privilege matrix, and unified 4-engine DB health checks.
- **Phase 7: Deep Object Inspector & 60,000-Shard Drift Audit (~1 week)**
  - Ship `InspectorView` (column affinity distribution, index hit counts, PG partitioned table 3-step lock-free indexing, native DDL reverse-engineering), **intra-group shard schema drift streaming audit & one-click fix DDL**, cross-environment `SchemaDiffView`, and upgraded polymorphic `CellInspector` (JSON path copy + WKT SVG + Hex + vector + affinity-aware write-back).
- **Phase 8: MongoDB Pro & Aggregation Pipeline Workbench (~2 weeks)**
  - Integrate `mongo-driver/v2` + SSH tunnel + `secondaryPreferred` (`maxStalenessSeconds >= 90s`) secondary read protection + lossless BSON EJSON v2 decoding;
  - Ship **Flat Grid (`missing` vs `null`) / BSON Tree / EJSON tri-state result panel** + concurrency-guarded `updateOne({ _id }, { $set })` generator + **Pipeline Studio per-stage live sampling builder** + Schema Polymorphic Profiler (with pre-activation `$nor` non-compliant count preflight) + `explain("executionStats")` (classic/SBE) + `currentOp` / ReplicaSet Oplog window / data-size-based shard skew monitor.
- **Phase 9: Visual Table Designer, Import/Backup Wizards & Local Audit Log (~2–3 weeks)**
  - Ship MySQL / PostgreSQL Visual Table Designer (live lock-cost badges + `ChangePlanBar`);
  - Ship first-50-row dry-run import mapping & `--ask-pass` backup/restore wizard, local redacted `audit_log` center, and privilege editor.
