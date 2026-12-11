# 90 · Roadmap, Acceptance Criteria & Open Questions

Phase numbering continues from the completed Phases 1–4 in the README and aligns with the master plan; Phase 9 is an addendum in this specification. Effort estimates are design-phase projections assuming one developer familiar with the codebase.

## 1. Phases & Acceptance Criteria

### Phase 5: Multi-Engine Foundation + SQLite Pro (Master plan est. 1–1.5 wks; spec recommends 2–3 wks)

- Scope: layered `EngineDriver` interface and `internal/dba` toolkit; `CapabilityManifest` and frontend grayed-out states; `catalog_nodes` migration and PG 3-level catalog; `CellEnvelope`; full SQLite suite (open modes & WAL detection, ATTACH, shadow table folding, affinity-drift badges, File & WAL panel, `dbstat`, PRAGMA, health check & jump-to-orphan-row, 12-step rebuild); Job framework & Job Center; Change Plan Bar.
- Acceptance Criteria:
  - After migrating all existing MySQL / PG features onto the new interfaces, `go test ./...` is 100% green and workbench behavior is unchanged.
  - 60k-table catalog sync < 3 s and `Ctrl+P` < 20 ms remain unchanged.
  - 12-step rebuild: rolls back atomically on foreign-key violations; post-rebuild indexes, triggers, and views show zero structural diff against pre-rebuild schema (integration test).
  - Files opened with `immutable=1` preserve identical SHA-256 checksums before and after; snapshots with a non-empty `-wal` display a prompt.
  - Affinity-drift badges appear only on `TEXT` / `BLOB` values stored in `INTEGER` / `REAL` / `NUMERIC`-affinity columns (unit tests cover 5 affinities × 5 storage classes).

Estimate variance note: Refactoring the foundation touches `executor`, `monitor`, `stats`, `store`, and the frontend object tree; the master plan's 1–1.5 weeks is tight, so splitting SQLite work into 5a (foundation + read-only browsing) and 5b (health check, `dbstat`, rebuild) is recommended.

### Phase 6: MySQL & PostgreSQL Deep War Room (1.5–2 wks)

- Scope: Monitor v2 (lock blocking tree, `data_locks` / MDL, deadlock replay, Top SQL interval delta); Capacity v2 (PG XID / bloat / `xmin` blockers / Vacuum progress, MySQL partitions & online DDL interception); InternalsView (settings diff, replication & replication slots, privilege audit); BUFFERS plans.
- Acceptance Criteria:
  - Deadlock parser accurately parses 5 real samples each from MySQL 8.0 and 8.4 (including `HOLDS THE LOCK(S)` sections).
  - Every rule in the online DDL prediction matrix has unit tests and matches real behavior in MySQL 8.0 and 8.4 containers using explicit `ALGORITHM=` clauses.
  - When logging in as a read-only user (without `PROCESS` or `pg_monitor`), affected tabs appear grayed out showing required privileges without throwing errors.
  - Interval Top SQL never produces negative deltas when digest tables reset.

### Phase 7: Object Inspector & Shard Drift Audit (1 wk)

- Scope: all `InspectorView` tabs, Shard Drift Audit (server-side fingerprinting), Cross-Env Schema Diff, Cell Inspector v2.
- Acceptance Criteria:
  - Drift audit across 60,000 sharded tables completes at concurrency 4 with client memory < 200 MB; introducing 3 shards with missing indexes identifies all 3 and generates remedial DDL targeting only those 3 tables.
  - Running the Schema Diff forward script on STAGING / PROD sample databases produces zero subsequent diff, and running the rollback script restores the original state.

### Phase 8: MongoDB Pro (2 wks)

- Scope: driver, topology & ReadPreference, SSH, lossless EJSON decoding; MQL subset parser; tri-state results & `$set` generation; Pipeline Studio; Schema sampling & validator; Explain (Classic + SBE); `currentOp` / Replica Set / Oplog / Sharding / WiredTiger.
- Acceptance Criteria:
  - Every BSON type preserves exact type and value across the round-trip "read → edit → generate `$set` → execute → re-read" (`Int64`, `Decimal128` lossless).
  - `updateMany` / `deleteMany` with an empty filter are rejected on PROD (covered by tests).
  - The cancel button locates and terminates the server-side operation via `comment` + `killOp`.

### Phase 9 (Spec Addendum): Designer, Backup/Restore & Audit (2–3 wks)

- Scope: MySQL / PG Table Designer (built on ChangePlan and online DDL preflight); Backup / Restore / Import Wizard (built-in logical export + external tool command generation); Audit Log view; User & Privilege editing (master plan covers read-only audit only).
- Acceptance Criteria: "backup → restore into empty DB → Schema Diff" yields zero diff per engine; Audit Log records all high-risk and above actions with passwords redacted.

### Phase 10: Redis / Valkey Pro & UI v2 Shell Refactor (2 wks)

- **Phase 10a (UI v2 + Redis Core & KeyFold Workbench)**:
  - Scope: `tablefold.pen` UI v2 shell/component refactor (`TopBar v2`, 3-zone `ActivityRail`, 5-family `ConnectionModal`, Dark/Light palette); pure-Go `go-redis/v9` driver (`Standalone` / `Sentinel` / `Cluster` + SSH Dialer + per-DB `connID\x00dbN` lazy sub-pools); bounded adaptive `SCAN` sampling & drift suppression; Rule Pack v2 `keys:` + `{{hash_tag}}` + `ToRedisMatchGlob()`; `internal/redisql` (parser, read-only & `O(N)`/`SUBSCRIBE` guards, binary-safe `CellEnvelope`, opaque decimal-string `RedisCursor`, `SET ... KEEPTTL` write-back, static complexity + `CRC16` slot `Explain`).
  - Acceptance Criteria:
    - `CGO_ENABLED=0 go build ./cmd/server` succeeds cleanly with `go-redis/v9`.
    - `SCAN` cursors $\ge 2^{63}$ round-trip cleanly as decimal strings via `RedisCursor` without JS precision loss.
    - Non-UTF-8 binary keys/values round-trip byte-for-byte via `CellBinary` and `"\xHH"` literals.
    - `KEYS *` and `FLUSHDB`/`FLUSHALL` are hard-rejected on `PROD`; `SUBSCRIBE`/`MONITOR`/`BLOCK 0` are intercepted cleanly.
- **Phase 10b (Redis DBA War Room & Final Verification)**:
  - Scope: Object Inspector (Encoding Threshold Advisor, Stream `XINFO GROUPS/XPENDING`, `redisKeyProfile` TTL Hygiene job); Capacity v2 (4 memory/fork KPI cards, Cluster per-master skew, throttled `redisBigKeyScan` job + `UNLINK` `ChangePlan`); Monitor (`CLIENT LIST` + pattern-folded `SLOWLOG`/`LATENCY`); Internals (`CONFIG GET` diff, Replication byte-offset lag + 16,384 slot coverage, `ACL LIST` security audit, 6-point Health Check); JSONL/`.redis` Transfer & `REDISCLI_AUTH` backup cmd; `audit.RedactSecrets` for Redis credentials.
  - Acceptance Criteria:
    - `go test ./...`, `node --experimental-strip-types --test frontend/tests/*.test.ts`, and `npm --prefix frontend run build` pass 100% with full `en` / `zh-CN` i18n parity.

## 2. Test Environments

Extend `docker-compose.dev.yml`: alongside existing MySQL 8.4, PostgreSQL 16, and MongoDB 7.0, add `redis:7.4-alpine` (`16379:6379`) plus optional MySQL 8.0, MariaDB 11, PostgreSQL 14 / 17, a 3-node MongoDB replica set, a 2-shard MongoDB cluster (with `mongos` and config server), and a suite of SQLite sample files. CI runs integration tests across an "engine × version" matrix.

## 3. Open Questions

| Question | Impact | Recommendation |
| :--- | :--- | :--- |
| Whether WAL data is visible when opening a WAL-mode SQLite file in `immutable` mode | Accuracy of snapshot analysis | Test empirically in Week 1 of Phase 5 and record findings in `12-sqlite.md` |
| SQLCipher encrypted databases | Requires CGO or separate build | Unsupported by default; if needed, publish a separate CGO-enabled build variant |
| TiDB, OceanBase, and other MySQL-compatible DBs | Major system view differences | Initially support read-only via MySQL flavor and probe `CapabilityManifest` item-by-item |
| Whether Desktop directly invokes local `mysqldump` / `pg_dump` / `mongodump` / `gh-ost` | Execution surface & security | Generate commands only in v1; Desktop execution as an opt-in setting, never executed in headless mode |
| Mongo `+srv` only resolvable via internal DNS | Fails when connecting over SSH | Prompt user in dialog to switch to host list; consider DNS lookup over SSH later |
| SQL Server support | Natural next step given SSMS interaction baseline | Evaluate after Phase 9 |
