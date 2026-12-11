# 13 · MongoDB

Dependency: `go.mongodb.org/mongo-driver/v2` (pure Go). Primary support 7.0+; 4.4–6.0 supports read-only browsing only.

## 0. Version Thresholds

| Feature | Minimum Version | Notes |
| :--- | :--- | :--- |
| Hidden indexes (`hidden`) | 4.4 | Prerequisite step for safe index removal |
| Time-series collections, `reshardCollection` | 5.0 | Object tree badge `[TS]` |
| `config.chunks` joins collections by `uuid` | 5.0 | Previously used the `ns` field |
| Balancer balances by data size | 6.0 | Skew ratio uses data size instead (see §8) |
| SBE execution plan format (`queryPlan` / `slotBasedPlan`) | Common since 7.0 | Explain parser must support both classic and SBE formats |
| `serverStatus.queues.execution` | 7.0 | Previously read `wiredTiger.concurrentTransactions` |
| Vector Search indexes | Atlas / recent Community Search component | Capability manifest checks `listSearchIndexes` availability |

## 1. Connection, Topology, and Read Preference

- **Topology Discovery**: `hello` command — `msg = "isdbgrid"` → mongos (sharded cluster); `setName` present → replica set (`isWritablePrimary` distinguishes primary/secondary); otherwise standalone.
- **Read Preference**: Connection-level default + tag-level override. PROD read-only connections default to `secondaryPreferred`. `maxStalenessSeconds` has a minimum of 90 seconds, enforced by lower-bound validation in the input field. Analytical sampling, schema profiling, and exports default to secondaries.
- **SSH**: `options.Client().SetDialer(<ContextDialer from ssh.go>)`. The driver invokes this dialer for every member address, so replica set members are naturally tunneled over the same SSH connection. SRV and TXT records for `mongodb+srv://` are resolved locally—if those records are only resolvable on internal DNS, switch to a standard host list (the connection dialog warns about this).
- **Authentication**: SCRAM-SHA-256, x.509; LDAP / Kerberos deferred to a future release.
- **Date-Bucketed Collection Folding**: v2 rule packs support a `collections:` section (e.g., `app_logs: ~_{ts:yyyyMMdd}`), so the object tree automatically folds `app_logs_20261201..31` into a logical collection group and supports cross-bucket schema/index drift inspection in the inspector (see [20-cross-engine.md](./20-cross-engine.md#1-shard-schema-drift-inspection)).

## 2. MQL Script Parsing and Execution

- **Parsing**: Reuses the goja sandbox used by rule-pack routing (200 ms timeout, no I/O). `db` inside the sandbox is a Proxy stub: `db.orders` and `db.getCollection("orders")` return collection stubs, while `find / aggregate / updateOne / …` and chained `.sort() .limit() .skip() .project() .hint() .maxTimeMS() .explain()` simply record invocations. BSON constructors `ObjectId()`, `ISODate()`, `NumberLong()`, `NumberInt()`, `NumberDecimal()`, `UUID()`, `Timestamp()`, `BinData()`, `MinKey`, `MaxKey`, and regex literals all return EJSON marker objects. Script evaluation yields a list of `DocCommand{db, coll, op, filter, update, pipeline, options}`, which Go converts via `bson.UnmarshalExtJSON` before execution.
- **Unsupported**: Patterns requiring full JS execution (`forEach` callbacks, database queries inside loops, `cursor.map`). Fail with an error and line number.
- **Execution**: Every command attaches `comment: "tf:<runId>"` and `maxTimeMS` (default 30 s, 10 s for read-only connections); see [01 §4](./01-engine-abstraction.md#4-session-cancellation-and-connection-pooling) for cancellation.
- **Pagination**: Uses `_id` keyset pagination by default (`{_id: {$gt: <last>}}`); falls back to `skip` when a custom sort is specified, displaying a warning about deep-pagination cost.

### 2.1 Write Operation Classification

| Operation | Level |
| :--- | :--- |
| `find`, `aggregate` without `$out` / `$merge`, `countDocuments`, `distinct`, `explain` | Read-only |
| `insertOne/Many`, filtered `updateOne/Many`, `deleteOne/Many` | High-risk write |
| `updateMany` / `deleteMany` with empty filter `{}` | Rejected on PROD; destructive confirmation elsewhere |
| `drop`, `dropDatabase`, `dropIndex`, `collMod` | Destructive / High-risk |

Command allowlist for read-only connections: `find`, `aggregate` (without `$out` / `$merge`), `count`, `distinct`, `explain`, `listCollections`, `listIndexes`, `$collStats`, `dbStats`, `serverStatus`, `replSetGetStatus`, `hello`, `$currentOp`, `$indexStats`, `getParameter`, `connectionStatus`, `usersInfo`, `rolesInfo`.

## 3. Tri-View Results and `$set` Generation

- **Flattened Table**: Traverse field paths on the current page of documents (depth ≤ 3) and compute presence rates. Columns = all top-level fields + nested paths with ≥ 30% presence, capped at 40 columns; array cells show `[n]` and expand on click; missing fields show a gray slash to distinguish them from `null`.
- **BSON Tree**: Every value carries a type pill (`ObjectId`, `Int64`, `Decimal128`, `Date`…).
- **EJSON Source**: Canonical-mode text, copyable.
- **`$set` Generation** (double-click a tree node or table cell):

```js
db.users.updateOne(
  { _id: ObjectId("65f0c2…"), "profile.vipLevel": NumberInt(2) },   // Second condition is optional optimistic concurrency protection
  { $set: { "profile.vipLevel": NumberInt(3) } }
)
```

  - `_id` is emitted in its original BSON type (strictly distinguishing string `"65f…"` from `ObjectId("65f…")`).
  - Array element paths use numeric indices: `items.2.qty`.
  - Optimistic concurrency protection (enabled by default): include the old value in the filter; if `matchedCount = 0` after execution, display "Document was modified by another session".
  - When a field name itself contains `.` or starts with `$` (allowed since 5.0), `$set` dot-notation cannot represent it; generate a pipeline update using `$setField` instead and annotate it.
  - Preserve the original BSON type by default; if the user changes the type, annotate the change alongside the statement (e.g., "Int32 → Int64").

## 4. Pipeline Studio

- **Stage Model**: `{id, op, body(EJSON text), enabled}`. Bidirectional sync between code and cards: code is parsed via goja into the `aggregate([...])` stage array; cards format back into shell text.
- **Stage-K Preview**: Pipeline = enabled stages 1…K + `{$limit: 20}`.
  - "Sample Input" toggle (enabled by default): prepends `{$limit: 1000}` to protect production; disabling produces exact results but may be slow. Stages such as `$group` and `$sort` reflect only the sample when enabled.
  - `$out` / `$merge` are skipped during preview with a notice.
  - Previews enforce `maxTimeMS: 10000`, `allowDiskUse: false`, and default to secondaries.
- **Output**: Top 20 output documents of the stage (tree view), elapsed time, output count; "Sync to Full Code" button writes cards back to the editor.

## 5. Polymorphic Schema Profiling

- **Collection**: `[{ $sample: { size: N } }]`, default N = 1000. When N is under 5% of the collection's document count, WiredTiger uses a fast random cursor; otherwise it performs a full collection scan and sort, which the UI warns about beforehand.
- **Processing Logic** (Go streaming aggregation, constant memory):
  - Traverse each document's field paths (depth ≤ 5; array element paths recorded as `items[]`).
  - Accumulate per path: occurrence count, BSON type counts, min/max for numeric and date values, Top 20 most frequent values (Space-Saving algorithm).
- **Output**: Field tree + presence rate + type breakdown bar (e.g., `88% Int64 | 10% String | 2% Null`). Highlight in yellow when ≥ 2 non-null types exist.
- **Schema Validator**:
  - Read: `listCollections` filtered by `name` → `options.validator`.
  - Draft generation: set each path's `bsonType` to types with ≥ 1% sample share; list fields with 100% presence in the sample as candidate `required` fields for user selection.
  - Pre-deployment dry run: `countDocuments({ $nor: [ <validator> ] })` (`maxTimeMS`, routed to secondary) to count non-compliant documents.
  - Apply: `collMod` + `validationLevel` / `validationAction`, producing a `ChangePlan`.

## 6. Explain and Index Governance

- **Explain**: `explain` command with `verbosity: "executionStats"`. Supports both formats: classic format reads `stage / inputStage` under `queryPlanner.winningPlan`; SBE format reads `winningPlan.queryPlan`. On sharded clusters, reads `shards[]` and renders one tree per shard.
- **Alerts**: Red badge for `COLLSCAN`; red highlight when `totalDocsExamined / nReturned > 100`; unindexed `SORT` stages labeled "In-Memory Sort" or "Spilled to Disk" when `usedDisk: true`; display `rejectedPlans` side by side.
- **Index Usage**: `accesses.ops` and `accesses.since` from `[{ $indexStats: {} }]`. Counts are local to the current node and reset on restart; display the start timestamp and node name above results.
- **Index Size**: `indexSizes` from `[{ $collStats: { storageStats: {} } }]`.
- **Safe Index Drop**: First set `collMod { index: { name, hidden: true } }` to observe impact, then run `dropIndex`; UI provides a two-step "Hide → Drop" workflow.
- **Index Build Progress**: Filter `$currentOp` by `"command.createIndexes": { $exists: true }` and read `progress.done / progress.total`.

## 7. Sessions and Replica Sets

- **currentOp**:

```js
db.getSiblingDB("admin").aggregate([
  { $currentOp: { allUsers: true, idleConnections: false } },
  { $match: { active: true } }
])
```

  Displays `opid`, `secs_running`, `client`, `appName`, `ns`, `op`, `planSummary`, and `waitingForLock`. `killOp` requires double confirmation; via mongos, `opid` takes the form `shard01:12345` and is passed directly to mongos `killOp`.
- **Replica Set**: `members[]` from `replSetGetStatus` (`name`, `stateStr`, `health`, `optimeDate`, `lastHeartbeat`, `syncSourceHost`). Replication lag = primary `optimeDate` − member `optimeDate`.
- **Oplog Window**: Fetch only the first and last entries of `local.oplog.rs` (`sort({$natural: 1}).limit(1)` and `sort({$natural: -1}).limit(1)`, avoiding a full scan); the time difference is the window, and `$collStats` provides oplog `maxSize`. Window < 24 h is yellow, < 4 h is red.

## 8. Sharding and Storage Engine

- **Sharding**: `config.shards`; `config.collections` (`key`, `unique`, `uuid`); Chunk distribution = group and count `config.chunks` joined by `uuid` per `shard`, counting `jumbo: true` chunks separately; balancer via `balancerStatus` and `config.settings` (`activeWindow` on `_id: "balancer"`).
- **Skew Ratio**: Since MongoDB 6.0, the balancer distributes by data size rather than chunk count, so chunk counts no longer reflect data distribution. Skew ratio = max shard data size / median shard data size, with data sizes obtained from `$collStats` executed via mongos (one entry per shard). Chunk counts are shown for reference only. Calculation and rendering reuse the existing "intra-group shard skew" component.
- **WiredTiger**: `bytes currently in the cache`, `maximum bytes configured`, and `tracked dirty bytes in the cache` from `serverStatus().wiredTiger.cache`. Color-code dirty page ratio against the default eviction threshold (`eviction_dirty_trigger` 20%). Read/write concurrency: read `queues.execution` on 7.0+, and `wiredTiger.concurrentTransactions` on earlier versions.
