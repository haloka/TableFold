# TableFold UI Review & Full-Stack Implementation Design

> **Document Scope**: This document provides an architectural and engineering review of the current frontend workbench prototype (`frontend/src/`), along with the complete technical specification, API contracts, safety guardrails, and phased implementation plan for transitioning smoothly from demo mode to a production-grade MySQL / PostgreSQL backend.

---

## Part 1: UI Prototype Engineering Review

### 1.1 Design Highlights

1. **Environment Color Isolation & Anti-Mistake Ergonomics**: `PROD / STAGING / DEV / LOCAL` environment colors run consistently across the top bar, tabs, workspace borders, status bar, and write-confirmation dialogs (`PROD` writes require typing the full connection name).
2. **IDE-Grade Editor & Multi-Tab State**: Caches independent CodeMirror 6 `EditorState` instances by `docId` (preserving separate undo stacks and cursor positions), supporting current-statement highlighting, dedicated syntax coloring for `@logical_table` / `/*+ SHARD(...) */`, and masking `@logical` tokens before SQL formatting for PostgreSQL compatibility.
3. **Layered Interaction for 60,000+ Tables**: Flattened virtual-scrolling object tree (intra-group preview capped at 50 tables + `Ctrl+P` guidance), scoped `QuickOpen` (groups / shards / columns / recent / commands), and a `RoutingBar` bidirectionally synced with SQL Hints.
4. **Professional Result Grid & Execution Plan UX**: Rectangular range selection copy with live status-bar aggregations, Keyset cursor hints, on-demand exact count, `EXPLAIN` / `ANALYZE` tree latency analysis, and batch shard DDL generation.

### 1.2 P0 Must-Fix Issues (Safety & Data Correctness)

| ID | Issue | Risk | Remediation |
| :--- | :--- | :--- | :--- |
| **P0-1** | **64-bit `BIGINT` / `DECIMAL` precision loss** | JS `number` is only exact up to $2^{53}-1$; converting Snowflake IDs, order IDs, or high-precision monetary values to JSON `number` silently corrupts trailing digits, producing wrong `UPDATE ... WHERE id = ...` statements. | The Go backend serializes large integers and `DECIMAL` values as raw strings (`rawNumeric: true`); the frontend renders them verbatim and emits unquoted numeric literals in generated SQL. |
| **P0-2** | **Frontend regex write guard can be bypassed by subqueries** | `isUnboundedWrite` uses `/\bWHERE\b/`, allowing `UPDATE t SET a=(SELECT x FROM s WHERE id=1)` to pass; it also does not handle PG `$$...$$` dollar-quoted strings. | Implement a lexical parenthesis-depth tracking interceptor in the Go backend (recognizing only top-level `WHERE`); simultaneously enforce **`READ ONLY` at the database session layer** for read-only connections as a dual-layer safety lock. |
| **P0-3** | **`limit` / `txMode` / `includePlan` are not isolated per tab** | Turning off `LIMIT` or enabling manual commit in a test DB tab carries over when switching to a `PROD` tab. | Move these settings into per-tab state; new `PROD` tabs default to `LIMIT 200` + autocommit. |
| **P0-4** | **Manual transaction mode lacks closed-loop controls** | Switching to "Manual Commit" lacks `COMMIT` / `ROLLBACK` buttons and a transaction duration alert, making it easy to leave long-running transactions open in production. | Add an active transaction status bar in `QueryToolbar` (duration timer + `COMMIT` / `ROLLBACK`), with a strong confirmation prompt before closing tabs with uncommitted transactions (defaulting to rollback). |

### 1.3 P1 Performance & Architectural Refactors (For 60,000+ Tables)

1. **Eliminate full table-name arrays from the frontend**: Route `SqlEditor` autocomplete, `QuickOpen` shard search, and `ObjectExplorer` shard expansion/filtering through the Go backend's **SQLite FTS5 async search** and paginated API (`ListGroupShards`), avoiding keeping 60,000 strings resident in JS memory and causing typing lag.
2. **Editor alias inference**: Upgrade `referencedTables` to support `FROM/JOIN <table_ref> [AS] <alias>`, automatically suggesting shared column templates from the corresponding logical table group when typing `alias.`.
3. **Editable state & keyless table guidance**: Strictly determine on the backend whether a result set comes from a single table without `JOIN` or aggregation before enabling staged edits; double-clicking a keyless/unique-keyless table or read-only connection routes directly to the editor with a generated `WHERE /* Please manually specify exact conditions */` template SQL.
4. **Move `ExpandUnionAll` to the backend**: Have Go inspect the statement structure to distinguish detail expansion from two-phase aggregate expansion, fixing semantic bugs in the frontend regex under `GROUP BY` / `DISTINCT` / `OFFSET`.
5. **Cross-tab name insertion UX**: When triggering "Insert Name" from the sidebar while on a non-query tab, switch back to the most recent query tab and perform the insertion on the next animation frame.

### 1.4 P2 Pending UI Additions & Engineering Hygiene

- **Connection Manager Modal** (MySQL / PG parameters, environment tag, read-only toggle, TLS, SSH tunnel, test connection);
- **Cell Inspector Drawer** (formatted preview and copy for long `JSON` / `TEXT` / `BLOB` values);
- **Rule Pack Page Enhancements** (CodeMirror YAML editor, `.yaml` file import/export, online routing test sandbox);
- **Capacity View Completion** (click a logical table group to expand Top 10 skewed shards, 24h/7d trend line chart, fragmentation maintenance SQL copy, read-only diagnostics for missing PKs and mixed collations);
- **Session & Lock Monitor Page** (activate the reserved entry in the left `ActivityRail` to inspect active sessions, long transactions, and lock blocking chains, with double confirmation for `KILL QUERY` / `pg_cancel_backend`);
- **Full Streaming Export Dialog** (CSV/JSONL/SQL real-time progress and cancellation);
- **Repository Hygiene**: Add `.task/` and `.claude/` to `.gitignore`; add `manualChunks` in `vite.config.ts` to split `codemirror` and `sql-formatter`.

---

## Part 2: Frontend/Backend Decoupling & Unified API Contract

### 2.1 `BackendClient` Adapter Layer

Extract a unified async interface in `frontend/src/api/backend.ts` that automatically routes by runtime environment:
1. **Wails v3 Channel** (Desktop `@wailsio/runtime` `Call` + `Events`);
2. **HTTP + SSE Channel** (Bastion headless Web / Docker mode);
3. **Demo Adapter** (Preserves database-less demo mode and frontend unit testing capabilities).

At the same time, migrate query history, unsaved drafts, connection configs, table catalogs, rule packs, and capacity snapshots into Go's local SQLite store, leaving only theme and layout preferences in `localStorage`.

### 2.2 Go Service & HTTP API Contract Overview

| Service Domain | Core Methods (Wails v3 Service) | HTTP Routes (Headless Server) | Responsibilities |
| :--- | :--- | :--- | :--- |
| **Connection** | `ListConnections`, `SaveConnection`, `DeleteConnection`, `TestConnection`, `ListDatabases` | `GET/POST/DELETE /api/connections`<br>`POST /api/connections/test`<br>`GET /api/connections/{id}/dbs` | Connection CRUD, keychain/encrypted vault credentials, SSH tunnel probing, database listing |
| **Catalog** | `SyncCatalog`, `ListGroups`, `ListGroupShards`, `SearchCatalog`, `GetGroupSchema` | `POST /api/catalog/sync`<br>`GET /api/catalog/{groups,shards,search,schema}` | Lightweight sync for 60K tables, logical group list, paginated shards, FTS5 table search, lazy representative schema template loading |
| **Query** | `ExecuteScript`, `LoadMore`, `ExactCount`, `CancelQuery`, `Explain`, `ApplyEdits`, `BeginTx/CommitTx/RollbackTx` | `POST /api/query/{exec,more,count,cancel,explain,apply-edits}`<br>`POST /api/tx/{begin,commit,rollback}` | Sticky session execution, Keyset pagination, on-demand exact count, `KILL QUERY`, execution plans, transactional edits, manual transactions |
| **Sharding** | `GetRulePack`, `SaveRulePack`, `ValidateRulePack`, `PreviewRoute`, `ExpandUnionAll` | `GET/PUT /api/rules`<br>`POST /api/rules/validate`<br>`POST /api/sharding/{preview,union-all}` | YAML rule pack management, route resolution intersected with existing tables, `UNION ALL` expansion |
| **Export** | `StartExport`, `CancelExport`, `ExportStatus` | `POST /api/export/start`<br>`GET /api/export/{id}/download`<br>`POST /api/export/{id}/cancel` | Go backend streaming to disk / HTTP streaming download + progress events |
| **Stats** | `CollectCapacity`, `LatestCapacity`, `CapacityHistory`, `GroupSkewDetail` | `POST /api/stats/collect`<br>`GET /api/stats/{latest,history,skew}` | Option A lightweight capacity snapshots, 24h/7d history curves, shard skew details |
| **Monitor** | `ListSessions`, `ListLocks`, `KillSession` | `GET /api/monitor/{sessions,locks}`<br>`POST /api/monitor/kill` | Read-only monitoring for active sessions, long transactions, lock waits, and safe query cancellation |

### 2.3 Lossless Cell Wire Format

- `ResultColumn` carries `kind` (`null | int | decimal | float | bool | string | time | json | binary`) and `rawNumeric: bool`.
- All `BIGINT/UINT64` values exceeding JS safe integers ($\pm(2^{53}-1)$) and all `DECIMAL/NUMERIC` values are always transmitted as **decimal strings**; the frontend renders them verbatim and emits unquoted numeric literals when constructing SQL; `BLOB/BINARY` transmits only the first 256 bytes as a hex preview plus total byte length.

---

## Part 3: Detailed Design of Core Backend Modules

### 3.1 Connection Management, Credential Security & Sticky Session Pool

1. **Credential Security (`internal/creds`)**: Desktop mode uses `github.com/zalando/go-keyring` to access the OS keychain; headless Web/Docker mode uses AES-256-GCM + Argon2id to encrypt a local `vault.enc` (master key supplied via environment variable `TABLEFOLD_MASTER_KEY`).
2. **Built-in SSH Tunnel (`internal/driver/ssh.go`)**: Custom in-memory `DialContext` built on `golang.org/x/crypto/ssh`, requiring no local port binding and supporting private keys (with passphrase), SSH Agent, and password authentication.
3. **Dual-Layer Read-Only Lock**:
   - Database session level enforces `SET SESSION TRANSACTION READ ONLY` (MySQL) or `SET SESSION CHARACTERISTICS AS TRANSACTION READ ONLY` (PG);
   - Go executor lexically blocks writes and DDL, and enforces top-level parenthesis-depth checks requiring `UPDATE/DELETE` on `PROD` connections to contain a top-level `WHERE`.
4. **Sticky Sessions**: Maintains a dedicated session per `(connId, tabId)` to support manual transactions and `backend_id` tracking; a shared read-only pool handles catalog sync, capacity collection, and cross-shard fan-out.

### 3.2 Sub-Second 60,000-Table Catalog Engine & Local SQLite Cache

- Pure Go SQLite (`modernc.org/sqlite`) with `WAL` mode, `synchronous=NORMAL`, and 32MB page cache; adds `databases_cache`, `query_history`, and `workspace_docs` tables.
- **Level 1 Sync**: MySQL queries only `TABLE_NAME` from `information_schema.TABLES` (never `TABLE_ROWS` / `DATA_LENGTH`); PG queries only `pg_class` + `pg_namespace`; groups tables in O(N) time, batch-writes in a single transaction, and rebuilds the FTS5 index, finishing 60,000 tables in `< 2s`.
- **Level 2 Lazy Loading & Template Sharing**: Queries column/PK/UK/index definitions only for a representative table and caches them in `schema_templates`.

### 3.3 Safe Execution, Keyset Pagination, Cancellation, Execution Plans & Streaming Export

- **Keyset Cursor Pagination**: Single-table Primary-Key-ordered queries inject `LIMIT N+1` by default to detect `hasMore`, using Primary Key cursor predicates (supporting composite PK row-value comparisons `(k1, k2) < (v1, v2)`) instead of deep `OFFSET`.
- **Millisecond Cancellation (`ActiveQueryRegistry`)**: Registers `CONNECTION_ID()` / `pg_backend_pid()` prior to execution; on cancel, immediately cancels the Go `context` and issues `KILL QUERY <id>` / `SELECT pg_cancel_backend(<pid>)` over a sideband control connection.
- **Execution Plans**: MySQL 8 parses `EXPLAIN FORMAT=TREE` / `EXPLAIN ANALYZE`; PG parses `EXPLAIN (FORMAT JSON)` / `BEGIN READ ONLY; EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON); ROLLBACK;`; automatically generates full-table-scan index recommendations, row estimation skew alerts, and shard skew hints.
- **Safe Transaction Commits**: `ApplyEdits` executes each `UPDATE` inside a single transaction and strictly asserts `RowsAffected() <= 1`, rolling back immediately if exceeded.
- **Full Streaming Export**: Background goroutine iterates `rows.Next()` + 256KB `bufio.Writer` directly to disk or HTTP stream, supporting CSV (optional BOM) / JSONL / batch SQL `INSERT`, pushing progress events with cancellation support.

### 3.4 Programmable Sharding Routing & Cross-Shard Fan-Out Aggregation

- Routing strategies: `mod` (`math/big.Int` overflow-safe), `composite_mod`, `date_or_period`, and `script` (`github.com/dop251/goja` sandbox with a strict `200ms` timeout and no I/O or network capabilities exposed).
- Routed candidates are automatically intersected with actual tables present in local SQLite, silently skipping uncreated empty tables and returning the missing-table count.
- **Cross-Shard Fan-Out**: Bounded Worker Pool (default concurrency 4, configurable 1–16) with per-shard timeouts and unified cancellation; detail queries inject `_shard_table` and perform K-way merge; single-level `COUNT/SUM/MIN/MAX/AVG + GROUP BY` performs exact two-phase merge (`AVG` pushes down `SUM` + `COUNT`); complex `JOIN` / `COUNT(DISTINCT)` prompts one-click `ExpandUnionAll`.

### 3.5 Option A Lightweight Capacity Snapshots & Session/Lock Monitoring

- **Capacity Snapshots (`internal/stats`)**: Triggered manually on demand; collects MySQL `information_schema.tables` + `innodb_tablespaces` + `SHOW BINARY LOGS` (and PG `pg_class` + `pg_stat_user_tables` + `pg_relation_size`/`pg_indexes_size`), aggregates size and estimated rows per logical group, computes intra-group `Max / Min / Median / SkewRatio` and Top 20 hot shards, persists to SQLite for 24h/7d growth trends, and generates safe maintenance SQL for tables exceeding fragmentation thresholds.
- **Session & Lock Monitoring (`internal/monitor`)**: MySQL reads `processlist` / `innodb_trx` / `sys.innodb_lock_waits` / `sys.schema_table_lock_waits`; PG reads `pg_stat_activity` / `pg_locks` / `pg_blocking_pids`, enabling read-only troubleshooting and double-confirmed query termination.

---

## Part 4: Phased Implementation Roadmap & Acceptance Criteria

> **Pure Go Zero-CGO Dependency List**: `go-sql-driver/mysql`, `jackc/pgx/v5`, `modernc.org/sqlite`, `dop251/goja`, `golang.org/x/crypto`, `zalando/go-keyring`.

1. **Sprint 0 (UI Fixes & Abstraction Decoupling, 2–3 days)**: Extract `BackendClient` (preserving Demo), per-tab execution config isolation, manual transaction control bar, connection manager modal, `CellInspector` drawer, `.gitignore`, and Vite code splitting.
2. **Phase 1 (Dual Real DBs + 60K Table Engine + Safe Execution, 1–2 weeks)**: Credential vault + SSH tunnel + MySQL/PG drivers + SQLite FTS5 catalog sync + Keyset pagination + lossless large integer decoding + top-level lexical safety guard + millisecond cancellation + execution plan parsing + async autocomplete/search.
   - **Acceptance**: 60K table sync `< 3s`, `Ctrl+P` `< 20ms`, 1.8GB single-table first page `< 150ms`, zero precision loss on 64-bit `BIGINT`, sub-second `KILL QUERY` on `Alt+Break`.
3. **Phase 2 (Sharding Engine + Cross-Shard Fan-Out + Streaming Export, 1–2 weeks)**: 4 routing types & `goja` 200ms sandbox, YAML rule pack import/export & test sandbox, bounded concurrent fan-out & two-phase merge, `ExpandUnionAll`, 500K-row CSV streaming export using `< 80MB` memory.
4. **Phase 3 (Capacity Snapshots + Skew Drilldown + Session/Lock Monitor, 1 week)**: Dual-engine on-demand snapshots, intra-group Top 10 skew drilldown, 24h/7d trend charts, fragmentation maintenance SQL, keyless/collation diagnostics, session & lock blocking page.
5. **Phase 4 (Stress Testing & Open-Source Release, 3–5 days)**: Docker 60K-table + 10M-row single-table stress-test scripts, GitHub Actions multi-platform packaging (macOS Universal / Windows / Docker), bilingual English/Chinese documentation.
