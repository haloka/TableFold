# 40 · Page Architecture & Interaction Logic

Full visual mockups (37 artboards, covering Core Workbench `W01–W10` and Multi-Engine DBA `D01–D27`): [`tablefold-full-ui-design.html`](../ui/tablefold-full-ui-design.html), plus the **UI v2, Redis & MongoDB Workbench v2 Master Design Canvas** in [`ui/tablefold.pen`](../../ui/tablefold.pen) (master artboards `S01–S24` + reusable v2 shell/KPI/ChangePlan components in Dark & Light themes). This document specifies each page's entry point, regions, states, interactions, and data APIs; the artboards own the visual layout.

Artboard anchor format: `../ui/tablefold-full-ui-design.html#artboard-<ID>` (for example `#artboard-W01`, `#artboard-D22`).

## 1. Application Shell

### 1.1 ActivityRail v2 (8 Icons) & Global Bars

- **TopBar Right**: retains the connection Read-Only / ReadPref pill, `Query History (clock)`, `Theme Toggle (sun/moon)`, and `Settings (gear)`.
- **StatusBar v2 Right**: adds global "Job Center" (running job count; click to inspect progress and the latest 500 log lines).

| Icon | Entry | DocKind / Sidebar | Engine Adaptation |
| :--- | :--- | :--- | :--- |
| `database` | Object Explorer | Sidebar `ObjectExplorer` v2 | MySQL 2-level tree; PG 3-level tree + partition subtree; SQLite attached DBs + shadow table folding; Mongo collection type badges + GridFS buckets |
| `search` | Quick Open (`Ctrl+P`) | `QuickOpen` | Adds categories: system variable names, diagnostic commands ("Audit Current Table Group", "Open Lock Blocking Tree", …) |
| `braces` | Snippets & Templates | Sidebar `SnippetsPanel` | SQL / `@logical` / MQL templates and team custom snippets |
| `layers` | Schema, Drift & Designer | `inspector` / `schema-diff` / `designer` | Object Inspector, Shard Drift Audit, Cross-Env Schema Diff, Table Designer (Phase 9) |
| `route` | Sharding & Bucketing Rules | `rules` | SQL logical sharding YAML v2 Rule Pack / Mongo date-bucketed collection rules |
| `pie` | Capacity, Bloat & Storage | `capacity` v2 | Shared rankings + engine-specific sub-views |
| `activity` | Sessions, Locks & Slow Queries | `monitor` v2 | Active sessions (`currentOp`) / Lock tree / Top SQL / Deadlocks |
| `sliders` | Internals & Security Audit | `internals` / `audit` | Settings Diff / Replication / Privileges / 4-Engine Health Check / Audit Log (Phase 9) |

### 1.2 DocKind

```ts
export type DocKind =
  | 'query'        // SQL or MQL; Mongo tabs can switch to Pipeline Studio
  | 'inspector'    // Object Inspector (including Drift Audit, Mongo Schema sampling, SQLite rebuild entry)
  | 'schema-diff'
  | 'capacity'     // v2: logical group rankings + engine-specific sub-views
  | 'rules'
  | 'monitor'      // v2: 4 sub-views
  | 'internals'    // Settings / Replication / Privileges / 4-Engine Health Check
  | 'designer'     // Phase 9: MySQL / PG Visual Table Designer
  | 'transfer'     // Phase 9: streaming export, Dry-Run import & backup/restore wizard
  | 'audit'        // Phase 9: local operation Audit Log Center
  | 'mongo-watch'; // Phase 10B: MongoDB real-time Change Streams watcher
```

### 1.3 Common Page States

| State | Presentation |
| :--- | :--- |
| Loading | Section skeleton without obscuring existing data; spinner in top-right on refresh |
| Partially available (`partial`) | Yellow top banner: reason + "Copy Remediation Command" |
| Unsupported / No privilege (`none`) | Tab or button grayed out with hover tooltip explaining why; never hidden |
| Empty | Concise explanation + primary action button (e.g., "Start Drift Audit") |
| Error | Raw error message + retry; privilege errors mapped to "Requires XX privilege" |
| Long-running task | Progress bar + cancel; user can navigate away before completion and return to results via Job Center |

All pages retain the top connection environment color bar (PROD red / STAGING orange / DEV green / LOCAL gray). Pages that perform writes pin a bottom "Change Plan Bar" (script + per-step lock cost badge + risk + "Copy to Editor" / "Confirm & Execute").

## 2. Page Inventory (37 Artboards Total: `W01–W10` + `D01–D27`)

### 2.1 Core Workbench & Global Infrastructure (`W01–W10`)

| Artboard | Page | Entry | Engine | Main Regions | Key Interactions | APIs |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| W01 | Main Query Workbench | Default on launch | All | TopBar + 8-icon Rail + Object Tree + Routing Bar + Editor + Grid + StatusBar with Job Center | Keyset pagination, double-click to generate safe UPDATE, fan-out merge | `ExecuteScript`, `LoadMore` |
| W02 | Quick Open & Command Palette | `Ctrl+P` / TopBar search | All | 7 scope pills + grouped matches + right-side detail actions | Jump to settings & diagnostic commands, `Ctrl+I / Alt+F1` Inspector | `SearchCatalog` |
| W03 | Multi-Engine Connection Manager | TopBar connection → Manage Connections | All | Left env-grouped list + right 4-engine config + SSH + Read-Only iron guard | Switch engine forms, test connection, save password to keychain | `ListConnections`, `SaveConnection` |
| W04 | Execution Plan & Messages | Results "Execution Plan" tab | MySQL / PG | Cross-shard fan-out latency comparison + operator timing tree + index suggestions | Toggle Estimated/Actual, batch-generate DDL for hit shards | `Explain` |
| W05 | Safe Editing & High-Risk Confirmation | Grid commit edits / destructive action | All | Staged edits bar + 5 preflight checks + dual-input confirm dialog | Inject `lock_timeout=5s`, reject PROD writes without `WHERE` | `ApplyEdits`, `ApplyPlan` |
| W06 | Design Tokens & Keybindings | Design spec | All | Light/dark theme token tables + syntax colors + SSMS keybinding matrix | Theme switching, keybinding reference | — |
| W07 | Sharding & Bucketing Rule Pack v2 | Rail `route` | All | Catalog drift banner + YAML v2 editor + live routing sandbox | Import/export YAML, test shard hits & empty-table skipping | `GetRulePack`, `PreviewRoute` |
| W08 | Capacity Rankings & Shard Skew | Rail `pie` (main tab) | All | 4 KPIs + group ranking + expanded hot shards + trend sparklines | Collect light snapshot, copy lock-free fragmentation maintenance SQL | `CollectCapacity`, `GroupSkewDetail` |
| W09 | History, Snippets & Manual TX | TopBar `clock` / Rail `braces` | All | Redacted history sidebar + snippets + orange TX timer bar | Insert template, `COMMIT / ROLLBACK`, close-tab guardrail | `BeginTx`, `CommitTx`, `RollbackTx` |
| W10 | Job Center, Plan Bar & Degradation | StatusBar Job Center / write pages | All | `partial` yellow bar + `none` disabled states + `JobCenter` + `ChangePlanBar` | Cancel background job, inspect 500 log lines, confirm plan | `GetCapabilities`, `ListJobs`, `ApplyPlan` |

### 2.2 Multi-Engine DBA Specialized Views (`D01–D27`)

| Artboard | Page | Entry | Engine | Main Regions | Key Interactions | APIs |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| D01 `DbaShell` | Shell & Object Tree | Launch | All | 8-icon ActivityRail + 4-engine tree samples + capability context menu | Badges, collapsed groups, backend-driven context actions | `ListChildren`, `GetCapabilities` |
| D02 `DbaConnect` | Engine-Specific Connect Forms | New Connection | SQLite / Mongo | SQLite open mode/non-empty WAL detection/ATTACH; Mongo topology/ReadPref | Copy snapshot with WAL, SRV internal DNS hint, `maxStaleness≥90s` | `TestConnection`, `SaveConnection` |
| D03 `DbaInspector` | Object Inspector · Shard Drift Audit | Context "Schema & DBA Insights" / `Ctrl+I` | All | Object header + tabs; Drift Audit tab: baseline cluster, anomalous shards table | Start audit, switch baseline, generate remedial DDL | `InspectObject`, `StartShardAudit`, `ShardAuditFixPlan` |
| D22 `DbaInspectorDetail` | Inspector · Affinity/Indexes/Partition Tree | Object Inspector tabs 1–3 | All | SQLite `typeof` distribution, PG index dual preconditions / 3-step partitioned index, Mongo hide→drop | Open drifted rows in grid, two-step index drop | `InspectObject`, `StartAffinityScan` |
| D04 `DbaMongoSchema` | Schema Polymorphic Sampling & Validator | Inspector (Mongo first tab) | Mongo | Field tree + presence rate + type breakdown bars + validator & `$nor` preflight | Adjust sample size, preflight non-compliant doc count, generate `collMod` | `StartSchemaProfile`, `MongoValidatorPlan` |
| D05 `DbaSqliteRebuild` | 12-Step Safe Rebuild | Inspector → Rebuild Wizard | SQLite | Column edit grid + dirty-data preflight + dependent objects + 12-step script | Change types/constraints, 3-way conversion failure handling | `PlanSQLiteRebuild` |
| D06 `DbaSchemaDiff` | Cross-Environment Schema Diff | Schema & Drift → New Comparison | Same engine | Source/target picker, noise toggles, diff list, side-by-side DDL view | Check diffs, forward / rollback `ChangePlan` | `StartSchemaDiff`, `SchemaDiffPlan` |
| D07 `DbaMongoQuery` | MQL Query & Tri-State Results | Mongo query tab | Mongo | MQL editor + flattened table (`missing` vs `null`) + BSON tree + `$set` bar | Double-click node to generate concurrency-safe `$set` with old value guard | `MongoRun`, `MongoGenerateSet` |
| D08 `DbaPipeline` | Pipeline Studio | Query tab mode switch | Mongo | Sample input toggle + stage card list + stage preview | Toggle, drag reorder, `$out` skip notice, sync to code | `MongoPipelinePreview` |
| D23 `DbaSessions` | Session War Room · Active Sessions / currentOp | Sessions, Locks & Slow Queries (Tab 1) | All | SQL long-transaction table + Mongo `$currentOp` & `createIndexes` progress | Cancel/terminate, sharded `killOp` double confirm | `CollectMonitor`, `KillBackend` |
| D09 `DbaLocks` | Session War Room · Lock Blocking Tree | Same as above · Sub-tab 2 | MySQL / PG | PG cascading blocking tree + MySQL `data_locks` (`X,GAP`) & MDL | Cancel / terminate (double confirm), expand cascade | `LockGraph`, `KillBackend` |
| D10 `DbaTopSql` | Top SQL Digest | Same as above · Sub-tab 3 | MySQL / PG / Mongo | Sort dimension + interval sampling + logical-group merged table + detail | Send to new query + EXPLAIN / `GENERIC_PLAN` | `TopStatements` |
| D11 `DbaDeadlock` | InnoDB Deadlock Replay | Same as above · Sub-tab 4 | MySQL | Two-column timeline + held/waiting lock details + remediation advice | Copy SQL, hint to enable `innodb_print_all_deadlocks` | `LatestDeadlock` |
| D12 `DbaPlanBuffers` | BUFFERS Plan / Mongo Explain | Results "Execution Plan" tab | PG / Mongo | Self-node block heatmap bars / Mongo Classic & SBE plan tree | Select node for details, `Heap Fetches` warning | `ExplainStatement`, `MongoExplain` |
| D13 `DbaVacuum` | MVCC Bloat & XID | Capacity v2 · PG sub-tab | PG | 4 cards + 4 `xmin` blocker sources + bloat table + Vacuum progress | Copy VACUUM / `pg_repack`, resolve blockers | `StorageReport`, `VacuumProgress` |
| D14 `DbaOnlineDdl` | InnoDB 4-Card, Partitions & Online DDL | Capacity v2 · MySQL sub-tab / ALTER | MySQL | InnoDB 4 metric cards + partition size bars + `COPY` interception banner | Expand `pmax` partition, switch to `gh-ost --ask-pass` | `StorageReport`, `PlanChange` |
| D15 `DbaSqliteStorage` | File, WAL & dbstat | Capacity v2 · SQLite sub-tab | SQLite | 4 cards + checkpoint return values + B-tree page-level analysis table | Checkpoint, `VACUUM INTO`, run `dbstat` | `SQLiteFileStatus`, `StartDbstat` |
| D16 `DbaMongoCluster` | Shards, Oplog & WiredTiger | Capacity v2 · Mongo sub-tab | Mongo | Dirty-page watermarks + 7.0 tickets + data-size shard bars + Oplog window | Inspect Jumbo chunks, balancer status | `StorageReport`, `ReplicationReport` |
| D17 `DbaConfigDiff` | Settings Search & Dual-Instance Diff | Internals · Settings | All | Search + target connection + unit-normalized diff table + ignore list | Differences only toggle, generate alter plan | `CompareSettings` |
| D18 `DbaReplicationPG` | Replication & Zombie Slots | Internals · Replication | PG | Streaming replication lag + replication slots + >1GB inactive slot pinned alert | Drop zombie slot (confirm by typing slot name) | `ReplicationReport` |
| D24 `DbaReplicationMySQL` | Replication, Workers & GTID | Internals · Replication | MySQL | Thread status + `Seconds_Behind=NULL` alert + Workers + `GTID_SUBTRACT` | Copy GTID empty-transaction skip script | `ReplicationReport` |
| D19 `DbaPrivileges` | Account Privilege Audit | Internals · Privileges | MySQL / PG / Mongo | Risk findings list + privilege matrix | Jump to account, export CSV | `PrivilegeMatrix` |
| D20 `DbaHealth` | PRAGMA & 4-Engine DB Health Check | Internals · Health Check | All | SQLite `PRAGMA`/FK orphans (including `WITHOUT ROWID`) + 4-engine read-only checks | Run checks, jump to orphan row | `StartHealthCheck`, `SQLiteSetPragma` |
| D21 `DbaCellInspector` | Polymorphic Cell Inspector v2 | Result grid cell | All | JSON tree / Geometry SVG / Hex / Vector / SQLite drift & `ObjectId` | Copy path, WKT/GeoJSON, keep or fix drift | `LoadCellFull` |
| D25 `DbaTableDesigner` | MySQL / PG Visual Table Designer | Phase 9 · Object context "Design Table" | MySQL / PG | Column/index/partition editor + live per-step lock cost badge + `ChangePlanBar` | Single-table or shard-group batch changes, block COPY | `PlanTableDesign`, `ApplyPlan` |
| D26 `DbaImportBackup` | Export, Dry-Run Import & Backup/Restore | Phase 9 · Export/Import/Backup | All | Streaming export + first-50-row Dry-Run mapping + `--ask-pass` backup commands | Quarantine dirty rows export, zero-plaintext command generation | `PreviewImport`, `StartImport`, `BuildBackupCommand` |
| D27 `DbaAuditLog` | Local Operation Audit Log Center | Phase 9 · Rail `sliders` → Audit | All | Env/risk/rejected filters + redacted statements + client IP recording | Export CSV / JSONL by time range | `ListAudit`, `ExportAudit` |

### 2.3 UI v2, Redis & MongoDB Workbench v2 Master Canvas (`ui/tablefold.pen`: `S01–S24`)

| Artboard | Page | Engine | Main Regions & Refactored UI v2 Highlights |
| :--- | :--- | :--- | :--- |
| `S01` | SQL Sharding Workbench v2 (Dark) | MySQL | 2px top env bar, 3-zone ActivityRail, 60k-table `@orders` tree, `RoutingBar`, virtualized grid, `CellInspector` v2 |
| `S02` | 6-Engine Connection Manager v2 | All (5 families) | 5-card engine selector (`MySQL`, `PostgreSQL`, `SQLite`, `MongoDB`, `Redis / Valkey`), segmented config tabs, `Standalone/Sentinel/Cluster`, KeyFold budget |
| `S03` | Redis KeyFold Workbench & Hash Viewer | Redis | Folded `@user_profile` / `order:*:lock` explorer, `CRC16 Slot` routing bar, `redis-cli` editor, `HSCAN` grid, `CellInspector`, `SET ... KEEPTTL` / `HSET` `ChangePlanBar` |
| `S04` | Redis Stream Consumer Groups & Slot Plan | Redis | `XRANGE` flattened grid + `XINFO GROUPS / XPENDING` consumer lag sub-panel + `O(log N)` / `CRC16` / `CROSSSLOT` Explain tree |
| `S05` | Redis Object Inspector & Key Group Profile | Redis | Encoding Threshold Advisor (`listpack` vs `hashtable`), type consistency drift, TTL Hygiene (`% immortal TTL=-1`), memory percentiles |
| `S06` | Unified Rule Pack v2 (`tables / collections / keys`) | All | YAML v2 `keys:` with `{{user_id}}` Hash Tag + `ToRedisMatchGlob()` & `CRC16` Cluster Node Sandbox |
| `S07` | Capacity v2 · Redis Memory, Cluster Skew & BigKey Scanner | Redis | 4 KPI cards (Used/Max, Frag, Hit/Evicted, Persistence/Fork), 6-master Cluster Skew bars, throttled `redisBigKeyScan` Top BigKeys + `UNLINK` `ChangePlanBar` |
| `S08` | Light Theme Showcase · Workbench v2 | SQL / All | Complete daylight theme token verification in `tablefold.pen` |
| `S09` | Session & Slowlog War Room v2 | Redis | `CLIENT LIST` (`omem` buffer hog + `flags=b` blocked row + `CLIENT KILL ID`), capability-disabled `Locks` tab, pattern-folded `SLOWLOG` & `LATENCY LATEST` |
| `S10` | Internals v2 · Cluster 16384 Slots, Config Diff & ACL Audit | Redis | 16,384 Slot coverage & replica byte-offset lag, unit-normalized `CONFIG GET` diff, Redis 6+ `ACL LIST` risk findings, 6-point Health Check |
| `S11` | Redis Explorer v2 · Namespace Tree & Key Value Viewer | Redis | Natural `db0..db15` ordering with key counts + `Non-empty` filter, `Tree (:)` / `Patterns` toggle, direct `VIEW <key>` Key Summary Header & Hash/Collection viewer (no SQL `Tables`/`Columns`/`Indexes` wrappers) |
| `S12` | Redis Folder SCAN, Drill-Down & De-SQLized Plan | Redis | Folder `SCAN Prefix` execution, `Open ↗` / double-click drill-down to `VIEW <key>`, and de-SQLized `Slot & Complexity` tab (`Target DB`, O(1)/CRC16 details, no SQL `ANALYZE`/`Est. rows`) |
| `S13` | Redis String/JSON Value Editor, New Key & TTL CRUD | Redis | Multi-format `JSON Pretty` / `Raw Text` / `Hex` String Editor with `SET ... KEEPTTL`, inline Set Expiry Quick-Bar (`60s/1h/24h/Persist`), `+ Add Item` / row delete, and `+ Create New Redis Key` modal |
| `S21` | MongoDB Explorer v2, Collection Context Menu & Filter Bar | MongoDB | De-SQLized `Collections` tree with `[TS]/[Capped]/[View]/[GridFS]` badges & `PINNED` favorites, grouped collection context menu (`Shift` skip auto-exec, Pipeline/Schema/Indexes/Watch/`$currentOp`/Lifecycle ops), collapsible bidirectional Filter Bar, and context-aware MQL autocomplete |
| `S22` | MongoDB Document Full CRUD, BSON Tree Actions & Visual Create Index | MongoDB | Toolbar `+ Insert Doc / Clone / Replace`, BSON Tree node `$set / + Field / $unset` hover actions, crimson staged-delete rows + optimistic concurrency bar, Insert/Replace EJSON modal, visual Create Index wizard (`1/-1/text/hashed/2dsphere`, `hidden`, `TTL`, `partialFilter`), and `ChangePlanBar` |
| `S23` | MongoDB Driver Code Generator (`Code`) & MQL Intelligence | MongoDB | 3-mode query switcher (`MQL / Pipeline / Code`), AST-based driver code generator (`Java Spring Data`, `Java Sync Driver 5.x`, `Go mongo-driver/v2`, `Node.js`, `Python`) preserving BSON types, plus 4-context MQL autocomplete & Filter Bar rules |
| `S24` | MongoDB Watch Collection (Change Streams) & Live Monitor | MongoDB | Read-only Change Streams (`insert/update/replace/delete` pills, `$match`, 500-event ring buffer, `updatedFields`/`removedFields` Diff Inspector, Standalone capability fallback) + auto-polling `$currentOp` (`ns` filter chip, `2s/5s/10s`, 60s rolling sparklines for Active Ops / WiredTiger Dirty % / 7.0 Execution Tickets) |

## 3. Engine Differences on Complex Pages

### 3.1 Object Inspector Tabs

| Tab | MySQL | PostgreSQL | SQLite | MongoDB |
| :--- | :--- | :--- | :--- | :--- |
| First tab | Column definitions | Column definitions | Column definitions (with storage-class breakdown) | Polymorphic Schema sampling |
| Indexes | Indexes + unused check (`sys`) | Indexes + `idx_scan` + invalid / redundant | Indexes + partial / expression indexes | Indexes + `$indexStats` + hidden / TTL |
| Partitions / Storage | Partitions | Partition tree + TOAST | `WITHOUT ROWID` / STRICT / virtual tables | Collection options (capped / time-series) |
| Constraints & Triggers | Foreign keys / triggers | Foreign keys / triggers / RLS policies | Foreign keys / triggers | Validator |
| Native DDL | `SHOW CREATE TABLE` | Assembled from `pg_get_*def` | `sqlite_schema.sql` | `createCollection` + `createIndex` script |
| Shard Drift Audit | ✓ | ✓ | ✓ | Date-bucketed collections |
| Dedicated entry | Online DDL preflight | — | 12-step Rebuild Wizard | — |

### 3.2 Capacity v2 Sub-Views

Retains the existing "Logical Table Group Rankings + Shard Skew + 24h/7d Trends" as the first sub-view; the second sub-view switches by engine: MySQL "InnoDB & Partitions" (D14), PG "MVCC Bloat & XID" (D13), SQLite "Page Storage & WAL" (D15), Mongo "Shards & WiredTiger" (D16).

### 3.3 Mongo Query Tab

Toolbar: collection selector, 3-mode switcher (`MQL Script` / `Pipeline Studio` / `Driver Code`), `ReadPreference`, timeout guardrail, and collapsible bidirectional `Filter / Project / Sort / Limit` bar for `find()` queries. Result area tabs: Flattened Table, Split (`Table + BSON Tree`), BSON Tree, EJSON, Explain Plan Tree, plus full document CRUD (`+ Insert`, `Clone`, `Replace`, `$unset`, staged batch delete) and standalone `Watch Collection` (`mongo-watch`) tab. Switching modes synchronizes editor content bidirectionally without data loss (see [13-mongodb-workbench-v2.md](./13-mongodb-workbench-v2.md)).

## 4. Keyboard Shortcuts

Inherits the SSMS keybindings defined on the first canvas page "Design Tokens & Keybindings"; additions:

| Shortcut | Action |
| :--- | :--- |
| `Ctrl+I` / `Alt+F1` | Open Inspector for the current object (compatible with SSMS `Alt+F1` habit) |
| `Ctrl+Shift+I` | Start Shard Drift Audit for the current logical table group |
| `Ctrl+Shift+M` | Open Session War Room |
