# Multi-Engine DBA Logical Specifications

This directory breaks down the [Multi-Engine DBA Evolution Master Design](../dba-multi-engine-design.md) into implementation-ready logical specifications. The master design answers "why and what"; these specs answer "how", detailing **where to collect from → how to compute → what to output → guardrails & fallbacks → which UI page**.

Full UI visual specification (37 artboards `W01–W10` + `D01–D27`): [`tablefold-full-ui-design.html`](../ui/tablefold-full-ui-design.html); page-to-artboard mapping is in [40-ui-pages.md](./40-ui-pages.md).

## Document Map

| File | Contents |
| :--- | :--- |
| [01-engine-abstraction.md](./01-engine-abstraction.md) | Driver layering, capability interfaces, capability manifest, `CatalogNode` catalog model, sessions & cancellation, change plans, long-running jobs, code layout |
| [02-type-envelope.md](./02-type-envelope.md) | `CellEnvelope` lossless type wire format, five-engine decoding rules, SQLite affinity drift, write-back literal generation |
| [03-service-api.md](./03-service-api.md) | New Wails methods, HTTP routes, and events |
| [10-mysql.md](./10-mysql.md) | MySQL / MariaDB: InnoDB status & deadlock parsing, row locks / MDL, Top SQL, Online DDL preflight, partitions, replication |
| [11-postgresql.md](./11-postgresql.md) | PostgreSQL: XID wraparound & bloat, `xmin` blockers, BUFFERS plans, `pg_stat_statements`, replication slots, index governance, lock tree |
| [12-sqlite.md](./12-sqlite.md) | SQLite: open modes & ATTACH, WAL & checkpoints, `dbstat`, PRAGMA, health checks, affinity audit, 12-step rebuild |
| [13-mongodb.md](./13-mongodb.md) | MongoDB: topology & read preference, MQL parsing/execution, tri-state results & `$set` generation, Pipeline Studio, Schema sampling, Explain, cluster ops |
| [13-mongodb-workbench-v2.md](./13-mongodb-workbench-v2.md) | MongoDB Workbench v2 (P0 + P1): de-SQLized Explorer & collection context menu, full document CRUD, visual Create Index, MQL intelligence & Filter Bar, `Code` driver generator, Change Streams (`Watch`), live Monitor (`S21–S24`) |
| [14-redis.md](./14-redis.md) | Redis / Valkey: Standalone/Sentinel/Cluster, KeyFold `SCAN` sampling & RulePack `keys:`, `redisql` & `KEEPTTL` write-back, BigKey scanner, `CLIENT LIST` / `SLOWLOG` / `ACL` |
| [20-cross-engine.md](./20-cross-engine.md) | Cross-engine: shard schema drift audit, Schema Diff, config diff, privilege audit |
| [30-safety.md](./30-safety.md) | Action risk classification, preflight checks, engine read-only enforcement, audit log, credentials |
| [40-ui-pages.md](./40-ui-pages.md) | `ActivityRail` / `DocKind`, entry points, regions, states, actions, data APIs, and artboard links per page |
| [90-roadmap.md](./90-roadmap.md) | Phase 5–10 scope & acceptance criteria, test environments, open questions |

## Design Principles

The first four carry over the "Four Core Pillars" from the master design; the last two add implementation constraints.

1. **Pure Go, Zero CGO**: All newly added engine drivers are pure Go (`modernc.org/sqlite`, `go.mongodb.org/mongo-driver/v2`, `github.com/redis/go-redis/v9`).
2. **Scale-First**: No unbounded scans, no implicit `COUNT(*)`; heavy diagnostics are triggered on demand, sampled, or read from system views, and run as cancellable background jobs.
3. **Non-Silent Writes**: All write operations first generate reviewable statements or commands; dual protection via lexical top-level predicate interception + session-level read-only mode.
4. **Unified Skeleton + Engine-Specific Panels**: Shared features use unified abstractions; engine kernel capabilities mount via Capability interfaces.
5. **Capability-Driven UI**: The frontend never branches on engine type directly—it only reads the backend-issued capability manifest; unsupported or unauthorized entries appear grayed out with reason and remediation steps rather than hidden.
6. **ChangePlan**: Schema changes, privilege edits, setting changes, and maintenance actions uniformly produce a `ChangePlan` (scripts + lock cost + risk level + rollback) before review and execution.

## Scope and Non-Goals

- Scope: MySQL 8.0+ / 8.4 LTS / MariaDB 10.6+, PostgreSQL 14+, SQLite 3.37+ (bundled via `modernc.org/sqlite`, currently 3.54.1), MongoDB 7.0+, Redis 6.0+ / Valkey 7.2+. Older versions only guarantee read-only browsing.
- Non-goals: Long-term metric storage & alerting (leave to Prometheus / PMM); cluster provisioning & scaling; cloud vendor console APIs; arbitrary JavaScript execution (MongoDB only supports a shell syntax subset).

## Glossary

| Term | Meaning |
| :--- | :--- |
| Logical Table Group / Representative Table | A group of physical shards folded by suffix or rule; the representative table is the one sampled for the template schema |
| `CatalogNode` | Unified object tree node with path `(catalog, namespace, kind, name)` |
| Capability Manifest | `CapabilityManifest` issued upon connection; each feature key has `full / partial / none` plus a reason |
| Change Plan | `ChangePlan`: ordered steps + per-step lock cost + risk level + rollback scripts |
| Long-Running Job | `Job`: cancellable background task with progress and logs (audits, backups, VACUUM, health checks, etc.) |
| `CellEnvelope` | Type-tagged cell value ensuring lossless round-trips |

## Revisions & Additions to Master Design (Synced to Master Design and All 37 UI Artboards)

While compiling these specs and auditing all 37 UI artboards, the following corrections and additions were synced back to [dba-multi-engine-design.md](../dba-multi-engine-design.md) and [40-ui-pages.md](./40-ui-pages.md):

| Master Design Section | Original Statement | Spec Resolution |
| :--- | :--- | :--- |
| §3.2 BUFFERS Plans | Write statements could be wrapped in `BEGIN READ ONLY` for `EXPLAIN ANALYZE` | Write statements fail immediately inside a read-only transaction. Updated in specs: `SELECT` uses a read-only transaction; write statements must use `BEGIN; EXPLAIN ANALYZE …; ROLLBACK;`, with a warning that side effects like sequences and triggers do not roll back (see `11-postgresql.md`) |
| §3.3 Immutable Snapshots | Opening with `immutable=1` safely reads any snapshot | If a snapshot has an uncheckpointed `-wal`, immutable mode may miss WAL data. Added pre-open detection and a "Copy to temp directory and open read-only" option (see `12-sqlite.md`) |
| §3.3 FTS5 Shadow Tables | Identified by `_data/_idx/…` suffixes | Switched to `PRAGMA table_list` `type = 'shadow'` directly; suffix matching kept only as fallback below SQLite 3.37 |
| §3.4 Shard Skew | Measured skew by Chunk count per Shard | Since MongoDB 6.0, the balancer balances by data size rather than chunk count. Spec skew ratio uses per-Shard data size, with chunk count as reference (see `13-mongodb.md`) |
| §2.2 Mongo Indexes | Listed Vector index alongside regular indexes | Vector Search indexes depend on Atlas or newer community search components; marked as conditional capability gated by `CapabilityManifest` |
| §3.4 Read Preference | `secondaryPreferred` + `maxStalenessSeconds` | Added: `maxStalenessSeconds` minimum is 90s; UI input enforces the lower bound |
| §4 / §5 | Omitted MySQL / PG Table Designer, Backup/Restore, and Audit Log | Added as Phase 9 in the roadmap (see `90-roadmap.md`), with artboards `D25–D27` and `W07–W10`/`D22–D24` completed in the full UI canvas |

## Document Conventions

- Every feature module follows 6 consistent sections: **Purpose / Entry Point / Collection / Processing Logic / Output / Guardrails & Fallbacks**.
- SQL and commands target the minimum supported version; version differences are consolidated in each spec's "Version Thresholds" table.
- Thresholds cited in the text are defaults and are configurable in Settings.
- Version numbers and system view columns must be verified against official documentation prior to implementation, with results recorded in each engine package's version threshold table.
