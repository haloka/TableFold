# 03 · Service API: Wails Methods, HTTP Routes, and Events

Follows the convention in [implementation-design.md §2.2](../implementation-design.md): desktop mode invokes Wails v3 Service methods, headless mode calls identically named HTTP routes, and long-running jobs return a `jobID` with progress streamed via events. Every method takes `connID` as its first parameter (omitted below for brevity); unsupported engines return `ErrNotSupported{feature, reason, fix}`.

## 1. Engine & Catalog

| Method | HTTP | Return | Description |
| :--- | :--- | :--- | :--- |
| `GetCapabilities()` | `GET /api/connections/{id}/capabilities` | `CapabilityManifest` | Called immediately upon connecting; cached by frontend |
| `ListChildren(path)` | `GET /api/catalog/children?path=` | `[]CatalogNode` | Lazy-load object tree nodes |
| `SyncCatalog(catalog, namespace)` | `POST /api/catalog/sync` | `SyncCatalogResult` | Extends existing method to accept `CatalogPath` |
| `SearchCatalog(q, kinds)` | `GET /api/catalog/search` | Grouped results | `Ctrl+P`; adds server variable name and diagnostic command groups |
| `LoadCellFull(resultRef, rowKey, column)` | `GET /api/query/cell` | `CellEnvelope` | Fetches full truncated value by primary key or `_id` for the Cell Inspector |

## 2. Object Inspector & Cross-Engine

| Method | HTTP | Return | Description |
| :--- | :--- | :--- | :--- |
| `InspectObject(path)` | `GET /api/dba/inspect` | `ObjectDetail` | Columns, indexes (with hit counts), constraints, partitions, triggers, stats |
| `ScriptObject(path, opts)` | `POST /api/dba/script` | `string` | Native DDL |
| `StartShardAudit(req)` | `POST /api/dba/shard-audit` | `jobID` | `req = {catalog, groupKey, baseline: "representative"\|"majority", concurrency}` |
| `ShardAuditResult(jobID)` | `GET /api/dba/shard-audit/{job}` | `ShardAuditReport` | Fingerprint clusters + drifted shard diffs |
| `ShardAuditFixPlan(jobID, tables)` | `POST /api/dba/shard-audit/{job}/plan` | `ChangePlan` | Remediation DDL targeting only drifted shards |
| `StartSchemaDiff(req)` | `POST /api/dba/schema-diff` | `jobID` | `req = {source, target, scope, ignore}` |
| `SchemaDiffResult(jobID)` | `GET /api/dba/schema-diff/{job}` | `SchemaDiffReport` | |
| `SchemaDiffPlan(jobID, ids, direction)` | `POST /api/dba/schema-diff/{job}/plan` | `ChangePlan` | `direction = forward \| rollback` |

## 3. Sessions, Locks & Performance (Monitor v2)

| Method | HTTP | Return | Description |
| :--- | :--- | :--- | :--- |
| `CollectMonitor()` | `GET /api/monitor/sessions` | `SessionSnapshot` | Existing; extended for Mongo `currentOp` and SQLite file locks |
| `LockGraph()` | `GET /api/monitor/lock-graph` | `LockGraph` | Nodes = sessions, edges = wait relationships, with root-blocker markers |
| `TopStatements(req)` | `GET /api/monitor/top-sql` | `TopSnapshot` | `req = {orderBy, windowSec}`; performs two-snapshot delta diff when `windowSec > 0` |
| `LatestDeadlock()` | `GET /api/monitor/deadlock` | `DeadlockReport` | MySQL |
| `KillBackend(id, mode)` | `POST /api/monitor/kill` | — | Existing; `mode = cancel \| terminate`, `killOp` for Mongo |

## 4. Capacity, Storage & Instance Internals

| Method | HTTP | Return | Description |
| :--- | :--- | :--- | :--- |
| `StorageReport(scope)` | `GET /api/stats/storage` | Engine-discriminated `StorageReport` | InnoDB fragmentation & partitions / PG MVCC & XID / SQLite file & WAL / Mongo Chunks & WiredTiger / Redis Memory & Cluster Skew |
| `StartDbstat(schema)` | `POST /api/sqlite/dbstat` | `jobID` | Reads all pages; runs as a background job |
| `VacuumProgress()` | `GET /api/stats/vacuum-progress` | `[]ProgressRow` | PG `pg_stat_progress_*` |
| `ListSettings(filter)` | `GET /api/internals/settings` | `[]Setting` | |
| `CompareSettings(a, b, onlyDiff)` | `GET /api/internals/settings/diff` | `[]SettingDiff` | Across two connections |
| `ReplicationReport()` | `GET /api/internals/replication` | `ReplicationReport` | |
| `PrivilegeMatrix()` | `GET /api/internals/privileges` | `PrivilegeMatrix` | Includes risk findings |
| `StartHealthCheck(scope, checks)` | `POST /api/internals/health` | `jobID` | SQLite `quick_check` / `integrity_check` / `foreign_key_check` |

## 5. SQLite-Specific

| Method | HTTP | Description |
| :--- | :--- | :--- |
| `SQLiteFileStatus()` | `GET /api/sqlite/file` | Main DB / `-wal` / `-shm` byte sizes, page stats, `journal_mode` |
| `SQLiteCheckpoint(mode)` | `POST /api/sqlite/checkpoint` | Returns `{busy, log, checkpointed}` |
| `SQLiteVacuumInto(path)` | `POST /api/sqlite/vacuum-into` | `jobID`; automatically runs `quick_check` on the output file after completion |
| `SQLiteSetPragma(name, value)` | `POST /api/sqlite/pragma` | Returns `ChangePlan` (some PRAGMAs require `VACUUM` or exclusive lock) |
| `StartAffinityScan(table, mode)` | `POST /api/sqlite/affinity-scan` | `jobID`; `mode = sample \| full` |
| `PlanSQLiteRebuild(req)` | `POST /api/sqlite/rebuild-plan` | 12-step rebuild `ChangePlan` |

## 6. MongoDB-Specific

| Method | HTTP | Description |
| :--- | :--- | :--- |
| `MongoRun(req)` | `POST /api/mongo/run` | `req = {tabID, script, readPref, maxTimeMS}` → same `ExecOutcome` as SQL, with EJSON documents in result set |
| `MongoLoadMore(cursor)` | `POST /api/mongo/more` | `_id` keyset pagination |
| `MongoPipelinePreview(req)` | `POST /api/mongo/pipeline/preview` | `req = {coll, stages, upTo, inputSample, limit}` |
| `MongoParsePipeline(code)` / `MongoFormatPipeline(stages)` | `POST /api/mongo/pipeline/{parse,format}` | Bidirectional sync between MQL code and stage cards |
| `StartSchemaProfile(coll, size)` | `POST /api/mongo/schema-profile` | `jobID` |
| `MongoExplain(req)` | `POST /api/mongo/explain` | `executionStats` → unified `PlanNode` |
| `MongoGenerateSet(req)` | `POST /api/mongo/generate-set` | `req = {coll, id, path, newValue, guardOld}` → shell statement text |
| `MongoValidatorPlan(coll, schema, level, action)` | `POST /api/mongo/validator/plan` | `ChangePlan` (includes preflight count of non-compliant documents) |

## 6b. Redis-Specific (Phase 10)

| Method | HTTP | Description |
| :--- | :--- | :--- |
| `RedisGenerateMutation(req)` | `POST /api/redis/generate-mutation` | Double-click cell → `SET ... KEEPTTL` / `HSET` / `ZADD` / `LSET` / `XADD` / `JSON.SET` |
| `StartRedisKeyProfile(groupKey, sampleSize)` | `POST /api/redis/key-profile` | `jobID`; samples Logical Key Group for type drift, TTL hygiene, memory p50/p95/max, slot spread |
| `StartRedisBigKeyScan(req)` | `POST /api/redis/bigkey-scan` | `jobID`; throttled `SCAN` (`<= 5000 keys/s`) returning Top BigKeys & TTL histogram |
| `RedisKeyProfileResult(jobID)` / `RedisBigKeyScanResult(jobID)` | `GET /api/redis/{key-profile,bigkey-scan}/{job}` | Structured inspection & scan report |

## 7. Change Plans, Jobs & Audit

| Method | HTTP | Description |
| :--- | :--- | :--- |
| `PlanChange(change)` | `POST /api/plans` | Unified entry: designer, privileges, settings, maintenance |
| `PlanTableDesign(req)` | `POST /api/dba/table-design/plan` | *(Phase 9)* MySQL / PG table designer diff → `ChangePlan` with per-step lock cost |
| `PreviewImport(req)` / `StartImport(req)` | `POST /api/transfer/import/{preview,start}` | *(Phase 9)* First-50-row dry-run type check + transactional batch import `jobID` |
| `BuildBackupCommand(req)` | `POST /api/transfer/backup-cmd` | *(Phase 9)* Generates zero-plaintext-password (`--ask-pass` / env var) backup/restore command |
| `ApplyPlan(planID, confirmText)` | `POST /api/plans/{id}/apply` | High-risk PROD changes require `confirmText` = connection name (destructive also requires object name); returns `jobID` |
| `ListJobs()` / `JobStatus(id)` / `CancelJob(id)` | `GET /api/jobs`, `GET /api/jobs/{id}`, `POST /api/jobs/{id}/cancel` | |
| `ListAudit(filter)` / `ExportAudit(filter, format)` | `GET /api/audit`, `GET /api/audit/export` | |

## 8. Events

| Event | Payload | Trigger |
| :--- | :--- | :--- |
| `job:progress` | `{id, state, progress, done, total, lastLine}` | Throttled every 250 ms |
| `job:done` | `{id, state, resultRef}` | Completed / failed / cancelled |
| `catalog:drift` | `{connID, catalog, added, removed}` | Catalog fingerprint changed (existing) |
| `capabilities:changed` | `{connID}` | Capabilities or privileges changed on reconnect |

In headless mode, all events stream through `GET /api/events` (SSE), filtered by `connID` and `jobID`.
