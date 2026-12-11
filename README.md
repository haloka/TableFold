<p align="center">
  <img src="./docs/assets/logo.png" alt="TableFold Logo" width="96" height="96" />
</p>

<h1 align="center">TableFold</h1>

<p align="center">
  <strong>Native Multi-Database DBA Workbench for 60,000+ Sharded Tables &amp; Multi-GB Tables</strong>
</p>

<p align="center">
  English | <a href="./README.zh-CN.md">简体中文</a>
</p>

<p align="center">
  <a href="https://github.com/haloka/TableFold/actions/workflows/ci.yml"><img src="https://img.shields.io/github/actions/workflow/status/haloka/TableFold/ci.yml?branch=main&label=CI" alt="CI" /></a>
  <a href="https://github.com/haloka/TableFold/releases"><img src="https://img.shields.io/github/v/release/haloka/TableFold?display_name=tag&sort=semver" alt="Release" /></a>
  <img src="https://img.shields.io/badge/Go-1.26%2B-00ADD8?logo=go&logoColor=white" alt="Go 1.26+" />
  <a href="./LICENSE"><img src="https://img.shields.io/github/license/haloka/TableFold" alt="License: GPL-3.0" /></a>
</p>

<p align="center">
  <img src="https://img.shields.io/badge/MySQL-4479A1?logo=mysql&logoColor=white" alt="MySQL" />
  <img src="https://img.shields.io/badge/PostgreSQL-4169E1?logo=postgresql&logoColor=white" alt="PostgreSQL" />
  <img src="https://img.shields.io/badge/SQLite-003B57?logo=sqlite&logoColor=white" alt="SQLite" />
  <img src="https://img.shields.io/badge/MongoDB-47A248?logo=mongodb&logoColor=white" alt="MongoDB" />
  <img src="https://img.shields.io/badge/Redis-DC382D?logo=redis&logoColor=white" alt="Redis" />
</p>

<p align="center">
  <img src="./docs/assets/screenshots/01-workbench-sharding.png" alt="TableFold Workbench — 60,000+ Sharded Tables Folded & Routed" width="100%" />
</p>

---

## Why TableFold?

General-purpose database clients assume a database contains dozens or hundreds of tables. When a production database grows to **60,000+ date/hash-sharded tables** and **multi-gigabyte single tables**, loading full `INFORMATION_SCHEMA` row/byte stats on connect, rendering massive DOM trees, or firing implicit `SELECT COUNT(*)` and deep `OFFSET` queries freezes both your client and the database server.

**TableFold** is built as a lightweight native desktop workbench backed by a Go core engine (zero-CGO database drivers) and a local SQLite FTS5 catalog cache—keeping metadata search, sharded queries, and deep DBA diagnostics instant and safe at scale.

| Dimension | General-Purpose Clients | TableFold |
| :--- | :--- | :--- |
| **60,000+ Table Startup** | Heavy `INFORMATION_SCHEMA` scans + giant DOM trees stall the UI | Two-stage lightweight name sync into local SQLite + **FTS5 `< 20ms` QuickOpen** & automatic suffix/rule folding |
| **Large-Table Browsing** | Implicit `COUNT(*)` & deep `OFFSET` pagination spikes I/O | Instant estimated row counts (opt-in exact `COUNT`) + **Keyset cursor pagination** + streaming reader |
| **Data Mutation Safety** | Silent in-place cell editing risks accidental table-wide mistakes | **No silent edits**: double-click generates reviewable `UPDATE` / `$set` / `SET ... KEEPTTL` / `HSET` (primary key → unique key → manual `WHERE` placeholder) |
| **Sharded Queries** | Manual `UNION ALL` across dozens or hundreds of tables | **Sharding Rule Pack v2** YAML templates + `@logical_table` interactive routing bar + bounded worker-pool fan-out |
| **Database-Native DBA Depth** | Generic lowest-common-denominator tabs | Database-native internals (**InnoDB deadlock replay**, **PG XID/bloat & `BUFFERS`**, **SQLite `dbstat`/12-step rebuild**, **Mongo Pipeline Studio**, **Redis KeyFold / BigKey / Cluster Slots**) |
| **Native Desktop Delivery** | Often rely on heavy runtimes (JVM/Electron) and large installers | **Lightweight Native Desktop**: Standalone **macOS (Apple Silicon `.dmg`)** and **Windows (`amd64` installer & portable `.zip`)** binaries via Wails v3 |

---

## 5-Database DBA Capability Matrix

TableFold pairs a unified, capability-aware workspace with deep diagnostics tailored to each database:

| Database | Core & Scale Features | DBA Diagnostics & Governance |
| :--- | :--- | :--- |
| [**MySQL / MariaDB**](./docs/dba/10-mysql.md) | Lossless 64-bit `BIGINT`/`DECIMAL`, sticky manual transactions, real `KILL QUERY`, streaming export | InnoDB status & **Deadlock Replay**, `data_locks`/MDL blocking tree, `performance_schema` Top SQL, **Online DDL preflight + `gh-ost` generator**, Partitions & Replica/GTID monitor |
| [**PostgreSQL**](./docs/dba/11-postgresql.md) | 3-level `Database → Schema → Object` tree, lossless arrays/UUID/`JSONB`/ranges, `pg_cancel_backend` | **MVCC bloat & XID wraparound radar**, `xmin` blocker detector, `VACUUM` progress, **`EXPLAIN (ANALYZE, BUFFERS, WAL)`**, `pg_stat_statements` Top SQL, replication slots & index health |
| [**SQLite**](./docs/dba/12-sqlite.md) | Pure-Go `modernc.org/sqlite`, safe `mode=ro&immutable=1` open with `-wal` warning, `ATTACH DATABASE`, affinity drift badges | WAL checkpoint & `VACUUM INTO` hot backup, **`dbstat` B-Tree page analyzer**, `PRAGMA` console, `foreign_key_check` jump-to-row, **12-step table rebuild** generator |
| [**MongoDB**](./docs/dba/13-mongodb.md) | Replica-set & SSH tunneling, lossless **Extended JSON v2**, MQL subset runner & `$set` generator, `killOp` cancellation | Visual **Pipeline Studio** (stage-by-stage sampled preview), schema sampling & `$jsonSchema` validator, Classic/SBE Explain, `$currentOp`, ReplicaSet & Oplog monitor |
| [**Redis / Valkey**](./docs/dba/14-redis.md) | Standalone / Sentinel / Cluster + SSH tunneling, **KeyFold** bounded `SCAN` & `CRC16` hash-tag routing, binary-safe values, `KEEPTTL` write-back | Memory/fragmentation KPIs & 16,384-slot skew, **throttled BigKey & TTL-hygiene scanners** with `UNLINK` change plans, `CLIENT LIST` / `SLOWLOG` / `ACL LIST`, `KEYS *`/`FLUSH*` production guardrails |
| [**Cross-Database**](./docs/dba/20-cross-engine.md) | `@logical_table` fan-out with exact `big.Rat` two-phase aggregations, unified `tables:` / `collections:` / `keys:` rule packs, full-stack i18n (`en` & `zh-CN`) | **60k-shard schema drift audit**, cross-environment **Schema Diff** with forward & rollback scripts, Table Designer, Logical Backup/Restore & 50-row dry-run importer, Privilege Editor, redacted audit log |

---

## Feature Tour

<table>
  <tr>
    <td width="50%" valign="top">
      <strong>Sharding Rule Pack v2 &amp; Route Sandbox</strong><br />
      Model sharding templates directly after your physical table names (<code>~_{user_id % 128:000}</code>, date slicing <code>col[:8]:yyyyMMdd</code>, fallback chains, <code>switch/cases</code>, or 200ms-sandboxed <code>goja</code> JS). Auto-infer drafts from existing folded groups and test routes live.
      <br /><br />
      <img src="./docs/assets/screenshots/02-sharding-rules-v2.png" alt="Sharding Rule Pack v2" width="100%" />
    </td>
    <td width="50%" valign="top">
      <strong>Session &amp; Cascading Lock Blocking Tree</strong><br />
      Inspect active sessions, trace root blockers through cascading MDL/row-lock chains (auto-folding large downstream queues), compare InnoDB deadlocks side-by-side, and analyze Top SQL digest deltas.
      <br /><br />
      <img src="./docs/assets/screenshots/03-monitor-locks.png" alt="Lock Blocking Tree Monitor" width="100%" />
    </td>
  </tr>
  <tr>
    <td width="50%" valign="top">
      <strong>On-Demand Capacity &amp; Intra-Group Shard Skew</strong><br />
      Capture lightweight metadata snapshots into local SQLite without table scans. Track 24h/7d growth, disk composition, reclaimable fragmentation, and hot-shard skew across tens of thousands of physical shards.
      <br /><br />
      <img src="./docs/assets/screenshots/04-capacity-skew.png" alt="Capacity Snapshot and Shard Skew" width="100%" />
    </td>
    <td width="50%" valign="top">
      <strong>MongoDB Pipeline Studio &amp; Lossless EJSON</strong><br />
      Build and preview aggregation pipelines stage-by-stage on sampled replica-set data while preserving strict BSON types (<code>Decimal128</code>, <code>Int64</code>, <code>ObjectId</code>) end-to-end.
      <br /><br />
      <img src="./docs/assets/screenshots/05-mongodb-pipeline.png" alt="MongoDB Pipeline Studio" width="100%" />
    </td>
  </tr>
  <tr>
    <td width="50%" valign="top">
      <strong>Redis / Valkey KeyFold Workbench &amp; Cluster Slot Routing</strong><br />
      Fold hundreds of thousands of keys by pattern or YAML <code>keys:</code> rules, run bounded <code>SCAN</code> and hash/list/set/zset queries with <code>CRC16</code> Hash Tag slot badges, and generate safe <code>SET ... KEEPTTL</code> / <code>ZADD</code> edits.
      <br /><br />
      <img src="./docs/assets/screenshots/07-redis-keyfold-workbench.png" alt="Redis KeyFold Workbench and Cluster Slots" width="100%" />
    </td>
    <td width="50%" valign="top">
      <strong>Redis Memory, Cluster Skew &amp; Throttled BigKey Scanner</strong><br />
      Monitor memory fragmentation, hit rate, and cluster master skew in real time, then run throttled <code>SCAN</code> prefix TTL-hygiene profiles and Top BigKey scans with reviewable <code>UNLINK</code> change plans.
      <br /><br />
      <img src="./docs/assets/screenshots/08-redis-capacity-bigkeys.png" alt="Redis Memory, Cluster Skew, and BigKey Scanner" width="100%" />
    </td>
  </tr>
</table>

<p align="center">
  <strong>Safety Guardrails, Change Plans &amp; Redacted Audit Log</strong><br />
  Every high-risk or destructive mutation requires environment-tiered confirmation, logs to local SQLite with SHA-256 hashes, and automatically redacts credentials (<code>***</code>).
</p>
<p align="center">
  <img src="./docs/assets/screenshots/06-dba-safety-governance.png" alt="Audit Log Center and Safety Guardrails" width="100%" />
</p>

---

## Sharding Rule Pack v2 at a Glance

> **Design rule**: *Write the template the way your physical table names actually look.*

```yaml
name: team-sharding-pack

tables:
  # 1. Modulo sharding with 3-digit zero padding (wallet_transactions_000 .. _127)
  wallet_transactions: ~_{user_id % 128:000}

  # 2. Date-prefix slicing from composite order/batch IDs (batch_order_20261207)
  batch_order: ~_{batch_no[:8]:yyyyMMdd}

  # 3. Multi-dimensional sharding (channel + date) across tens of thousands of tables
  biz_detail_log:
    label: Channel Daily Detail Log
    tables:
      - ~_{channel_id:0}_{created_at:yyyyMMdd}
      - ~_{channel_id:0}_{period}

keys:
  # 4. Redis KeyFold & Cluster {{hash_tag}} CRC16 routing
  user_profile: "user:{user_id}:profile"
  cart_items: "cart:{{user_id}}:items"
```

Query `@logical_table` directly—TableFold extracts `WHERE` predicates (including `=`, `IN`, `BETWEEN`, `>=`/`<=`, and prefix `LIKE`), syncs with `/*+ SHARD(...) */` hints in the routing bar, and fans out safely across only the matching existing shards:

```sql
SELECT channel_id, COUNT(*) AS cnt, SUM(amount) AS total_amt
FROM @biz_detail_log
WHERE channel_id = 101
  AND created_at BETWEEN '2026-12-01' AND '2026-12-07'
GROUP BY channel_id;
```

See the full [Sharding Rule Pack v2 Manual](./docs/sharding-rules.md) for all supported patterns (`|` fallbacks, `switch/cases`, `goja` JS scripts, and CLI import).

---

## Architecture & Security Model

```mermaid
flowchart TD
    UI["React 18 + TypeScript + CodeMirror 6 + TanStack Virtual"]
    Bridge["Wails v3 Desktop Bridge (Native Bindings)"]

    subgraph Core["Go Core Engine (Zero-CGO Drivers)"]
        Meta["Metadata & Folding<br/>(2-stage sync · FTS5 <20ms · prefix/rule folding)"]
        Shard["Sharding v2 & Fan-Out<br/>(YAML templates · goja 200ms sandbox · big.Rat 2-phase agg)"]
        Exec["Guarded Executor<br/>(Keyset cursor · PK/unique-key UPDATE gen · streaming export)"]
        DBA["Multi-Database DBA Suite<br/>(Monitor · Capacity · Schema Diff · Drift Audit · Designer · Backup)"]
    end

    Store[("Local SQLite<br/>Catalog Cache · FTS5 · Snapshots · Audit Log")]
    Vault["OS Keyring / Argon2id + AES-256-GCM Vault"]
    Drivers["Driver Layer (MySQL · PostgreSQL · SQLite · MongoDB · Redis/Valkey + SSH Tunnel)"]

    UI <--> Bridge
    Bridge <--> Meta & Shard & Exec & DBA
    Meta & Shard & DBA <--> Store
    Drivers <--> Vault
    Meta & Exec & DBA --> Drivers
```

- **Dual-Layer Read-Only Protection**: Session-level read-only enforcement (`SET SESSION TRANSACTION READ ONLY` / `mode=ro&immutable=1` / Redis `READONLY` & `@read` allowlist) combined with lexical guards against missing `WHERE` clauses, empty filters, and dangerous Redis commands (`KEYS *`, `FLUSH*`) on production connections.
- **Encrypted Secrets & In-Process SSH Tunneling**: Credentials are stored in the OS Keyring (`go-keyring`) with an Argon2id + AES-256-GCM encrypted vault fallback. Built-in SSH tunneling dials target databases directly in memory without binding local TCP ports (no port conflicts).
- **Safe External CLI Generation**: External DBA tools (`gh-ost`, `mysqldump`, `pg_dump`, `mongodump`, `redis-cli --rdb`) generate copyable commands with `--ask-pass` or environment variable placeholders (`REDISCLI_AUTH`, etc.) without exposing plaintext passwords.

---

## Quick Start

### 1. Download Desktop Installers (Recommended)

Download prebuilt desktop installers from [GitHub Releases](https://github.com/haloka/TableFold/releases):

- **macOS (Apple Silicon / `arm64`)**: `TableFold-darwin-arm64.dmg`
- **Windows (`amd64`)**: `TableFold-windows-amd64-installer.exe` (NSIS installer) or `TableFold-windows-amd64-portable.zip` (portable executable)

> **Platform & first-launch note**: Prebuilt binaries are currently released for macOS Apple Silicon and Windows `amd64` (Linux and Intel macOS users can build from source below). Release binaries are currently ad-hoc signed / unsigned—on macOS, if Gatekeeper blocks first launch, run `xattr -cr /Applications/TableFold.app`; on Windows, click **More info → Run anyway** in SmartScreen.

> **Try it with zero databases installed**: Launch TableFold with no saved connections to explore the built-in interactive **Demo Mode** (preloaded with 59,000+ sample sharded tables and logical key groups across all 5 databases).

### 2. Build & Run from Source

**Prerequisites**: Go `1.26+`, Node.js `22+` & npm, and Wails v3 CLI (`go install github.com/wailsapp/wails/v3/cmd/wails3@v3.1.0`).

```bash
git clone https://github.com/haloka/TableFold.git
cd TableFold

# Desktop development mode (Wails v3)
wails3 dev

# Build a production desktop binary (or package an installer)
wails3 build
wails3 task package
```

#### Run Tests & Seed Local 60,000-Table Sandbox

```bash
go test ./internal/... ./scripts/...

# Spin up local MySQL 8.4 + PostgreSQL 16 + MongoDB 7.0 (replica set) + Redis 7.4
docker compose -f docker-compose.dev.yml up -d

# Seed thousands of sharded tables for benchmarking
go run ./scripts/bench-seed \
  --dialect mysql \
  --dsn "root:tablefold_dev@tcp(127.0.0.1:13306)/app_core" \
  --tables 6000
```

---

## Documentation

| Document | Description |
| :--- | :--- |
| [docs/README.md](./docs/README.md) | Full documentation map (architecture, design specs, 37-artboard UI canvas) |
| [docs/sharding-rules.md](./docs/sharding-rules.md) | Sharding Rule Pack v2 user manual & CLI guide |
| [docs/dba-multi-engine-design.md](./docs/dba-multi-engine-design.md) | Multi-database DBA architecture & capability model |
| [docs/dba/README.md](./docs/dba/README.md) | Per-database DBA implementation specifications (MySQL, PG, SQLite, MongoDB, Redis/Valkey) |
| [docs/dba/14-redis.md](./docs/dba/14-redis.md) | Redis / Valkey KeyFold Pro specification: Standalone/Sentinel/Cluster, `SCAN`, BigKey, `ACL` |
| [docs/i18n/README.md](./docs/i18n/README.md) | Full-stack internationalization (`en` / `zh-CN`) architecture & locale guide |
| [CONTRIBUTING.md](./CONTRIBUTING.md) | Developer setup, test commands, and contribution guidelines |
| [SECURITY.md](./SECURITY.md) | Vulnerability reporting & security architecture details |
| [CHANGELOG.md](./CHANGELOG.md) | Release notes |

---

## License

TableFold is open-source software licensed under the **GNU General Public License v3.0 (or later)** — see [LICENSE](./LICENSE) for full terms.
