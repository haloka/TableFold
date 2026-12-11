# Changelog

All notable changes to **TableFold** will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [0.1.0] - 2026-12-09

Initial open-source release of **TableFold** under `GPL-3.0-or-later`.

### Added

- **Multi-Engine Pure-Go Core (`MySQL / MariaDB`, `PostgreSQL`, `SQLite`, `MongoDB`, `Redis / Valkey`)**:
  - Unified `EngineDriver` and `CapabilityManifest` abstraction (`internal/driver`) with zero CGO dependencies.
  - Three-level `Database -> Schema -> Object` catalog support for PostgreSQL, `ATTACH DATABASE` multi-file support for SQLite, and `Standalone` / `Sentinel` / `Cluster` multi-DB pools (`db0..db15`) for Redis / Valkey.
  - Lossless `CellEnvelope` decoding for 64-bit `BIGINT`, `DECIMAL`, SQLite storage-class affinity drift (`[TEXT≠INT]`), MongoDB Extended JSON v2 (`ObjectId`, `Decimal128`, `Int64`, `Timestamp`, `BinData`), and binary-safe Redis values (`\xHH`).
  - Built-in interactive Demo Mode covering all 5 engines when no saved connections exist.
- **Scale-First Metadata & Sharding Engine v2**:
  - Two-stage catalog sync into local SQLite with FTS5 sub-20ms `Cmd/Ctrl+P` QuickOpen and automatic prefix folding for 60,000+ tables.
  - Sharding Rule Pack v2 YAML templates (`~_{col % N:000}`, date slicing `col[:8]:yyyyMMdd`, `|` fallback chains, `switch/cases`, and 200ms-timeout `goja` JS sandbox) with `WHERE` clause extraction, `RoutingBar`, bounded worker-pool fan-out, exact `big.Rat` two-phase aggregation, and `UNION ALL` expansion.
- **Safe Editing, Export & Query Guardrails**:
  - Keyset cursor pagination, safe double-click `UPDATE` / `$set` generator, sticky per-tab manual transactions, real query cancellation (`KILL QUERY`, `pg_cancel_backend`, SQLite interrupt, Mongo `killOp`), and streaming export (`CSV+BOM`, `JSONL`, `JSON`, batched `INSERT`).
- **Multi-Engine DBA Suite (Phases 5–10)**:
  - **MySQL / MariaDB**: InnoDB `SHOW ENGINE INNODB STATUS` & deadlock replay, `data_locks` / MDL lock blocking tree, `performance_schema` Top SQL digest delta, Online DDL lock-cost preflight & `gh-ost` command generator, Partition manager, Replica & GTID gap monitor.
  - **PostgreSQL**: MVCC bloat & XID wraparound radar, `xmin` blocker detection, `VACUUM` progress, `EXPLAIN (ANALYZE, BUFFERS, WAL)` visualization, `pg_stat_statements` Top SQL, replication slots & zombie WAL alerts, index health (`INVALID` / unused / duplicate).
  - **SQLite**: Safe `mode=ro&immutable=1` snapshot open with non-empty `-wal` warning, WAL checkpoint & `VACUUM INTO` hot backup, `dbstat` B-Tree page analyzer, `PRAGMA` console, `foreign_key_check` jump-to-row, and 12-step transactional table rebuild generator.
  - **MongoDB**: MQL subset runner, visual `Pipeline Studio` stage-by-stage preview, schema sampling & `$jsonSchema` validator inspector, classic/SBE Explain, `$currentOp`, ReplicaSet & Oplog monitor.
  - **Redis / Valkey (Phase 10 · KeyFold Pro)**: Pure-Go `go-redis/v9` (`Standalone` / `Sentinel` / `Cluster` + SSH tunnel), KeyFold bounded `SCAN` sampling, Rule Pack v2 `keys:` + `{{hash_tag}}` (`CRC16` cluster slot routing & sandbox), `redisql` parser + `O(N)`/`SUBSCRIBE`/`KEYS *`/`FLUSH*` PROD guardrails + `SET ... KEEPTTL`/`HSET`/`ZADD` write-back, throttled BigKey & Prefix TTL-hygiene scanners with `UNLINK` `ChangePlan`, `CLIENT LIST`/pattern-folded `SLOWLOG`/`LATENCY`, 16,384-slot cluster & replica offset inspector, `CONFIG GET` diff, Redis 6+ `ACL LIST` audit, `REDISCLI_AUTH` backup command generator, and credential redaction.
  - **Cross-Engine Governance**: Intra-group 60k-shard schema drift audit, cross-environment `Schema Diff` with forward/rollback `ChangePlan`, Explorer database/schema/collection details modal (`Native DDL`) and `ChangePlan`-guarded container creation (`CREATE DATABASE` / `CREATE SCHEMA` / `CREATE COLLECTION`), Table Designer, Logical Backup/Restore & Dry-Run Importer, Privilege Editor, and redacted `audit_log` center.
  - **Full-Stack Internationalization (`en` & `zh-CN`)**: OS/browser locale resolution, instant TopBar & QuickOpen language switching, and localized backend/report outputs (`X-TableFold-Locale` / Wails locale binding).
- **Native Desktop Delivery**:
  - Prebuilt desktop installers via Wails v3 for **macOS (Apple Silicon `arm64` `.dmg`)** and **Windows (`amd64` NSIS installer `.exe` & portable `.zip`)**.

### Changed

- Updated TableFold brand icon, folded-table logo (`docs/assets/logo.png`, `docs/assets/logo.svg`, `build/appicon.png`, desktop bundles), and TopBar branding, and removed unused mobile scaffolding (`build/android`, `build/ios`).
