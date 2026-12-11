<p align="center">
  <img src="./docs/assets/logo.png" alt="TableFold Logo" width="96" height="96" />
</p>

<h1 align="center">TableFold</h1>

<p align="center">
  <strong>Pure-Go Multi-Engine DBA Workbench for 60,000+ Sharded Tables &amp; GB-Scale Data</strong>
</p>

<p align="center">
  <a href="https://github.com/haloka/TableFold/actions/workflows/ci.yml"><img src="https://github.com/haloka/TableFold/actions/workflows/ci.yml/badge.svg" alt="CI" /></a>
  <a href="https://github.com/haloka/TableFold/releases"><img src="https://img.shields.io/github/v/release/haloka/TableFold?display_name=tag&sort=semver" alt="Release" /></a>
  <img src="https://img.shields.io/badge/Go-1.26%2B-00ADD8?logo=go&logoColor=white" alt="Go 1.26+" />
  <img src="https://img.shields.io/badge/Engines-MySQL%20%7C%20PostgreSQL%20%7C%20SQLite%20%7C%20MongoDB%20%7C%20Redis-2563EB" alt="5 Engines" />
  <a href="./LICENSE"><img src="https://img.shields.io/badge/License-GPLv3-blue.svg" alt="License: GPL v3" /></a>
</p>

<p align="center">
  <img src="./docs/assets/screenshots/01-workbench-sharding.png" alt="TableFold Workbench — 59,000+ Sharded Tables Folded & Routed" width="100%" />
</p>

---

## Why TableFold?

General-purpose database clients assume a database contains dozens or hundreds of tables. When a production database grows to **60,000+ date/hash-sharded tables** and **multi-gigabyte single tables**, loading full `INFORMATION_SCHEMA` row/byte stats on connect, rendering massive DOM trees, or firing implicit `SELECT COUNT(*)` and deep `OFFSET` queries freezes both your client and the database server.

**TableFold** is engineered from the ground up in **Pure Go (zero CGO) + Wails v3 + React + CodeMirror 6 + local SQLite FTS5** to keep both desktop and intranet bastion workflows instant and safe at scale.

| Dimension | Traditional Clients (DBeaver / Navicat / DataGrip) | TableFold |
| :--- | :--- | :--- |
| **60,000+ Table Startup** | Heavy `INFORMATION_SCHEMA` scans + giant DOM tree stall UI | Two-stage lightweight name sync into local SQLite + **FTS5 `< 20ms` QuickOpen** & automatic suffix/rule folding |
| **GB-Scale Browsing** | Implicit `COUNT(*)` & `OFFSET` deep pagination spikes I/O | Estimated row counts with explicit manual trigger + **Keyset cursor pagination** + streaming reader |
| **Data Mutation Safety** | Silent in-place cell editing risks accidental table-wide mistakes | **No silent edits**: double-click generates reviewable `UPDATE` / `$set` / `SET ... KEEPTTL` / `HSET` (PK → UK → manual `WHERE` placeholder) |
| **Sharded Queries** | Manual `UNION ALL` across dozens/hundreds of tables | **Sharding Rule Pack v2** YAML templates + `@logical_table` `RoutingBar` + bounded worker-pool fan-out |
| **Multi-Engine DBA Depth** | Generic lowest-common-denominator tabs | Engine-native internals (**InnoDB deadlock replay**, **PG XID/bloat & `BUFFERS`**, **SQLite `dbstat`/12-step rebuild**, **Mongo Pipeline Studio**, **Redis KeyFold / BigKey / Cluster Slots**) |
| **VPN / Bastion Delivery** | Desktop-only; large exports crawl over VPN | **Dual Delivery**: Native macOS/Windows desktop app **OR** single-binary Linux/Docker headless server (`cmd/server`) |

---

## 5-Engine DBA Capability Matrix

TableFold pairs a unified **Capability-Driven** workspace (`EngineDriver` + `CapabilityManifest`) with deep engine-specific diagnostics:

| Engine | Core & Scale Features | DBA Diagnostics & Governance |
| :--- | :--- | :--- |
| **MySQL / MariaDB** | Lossless 64-bit `BIGINT`/`DECIMAL` decoding, sticky manual transactions, real `KILL QUERY`, streaming export | `SHOW ENGINE INNODB STATUS` parser & **InnoDB Deadlock Replay**, `data_locks` / MDL lock blocking tree, `performance_schema` Top SQL digest delta, **Online DDL (`INSTANT`/`INPLACE`/`COPY`) preflight + `gh-ost` generator**, Partition & Replica/GTID gap inspector |
| **PostgreSQL** | 3-level `Database → Schema → Object` catalog, lossless arrays/UUID/`JSONB`/range types, `pg_cancel_backend` | **MVCC bloat & XID wraparound radar**, 4-source `xmin` blocker detector, `VACUUM` progress, **`EXPLAIN (ANALYZE, BUFFERS, WAL)`**, `pg_stat_statements` Top SQL, replication slots & zombie WAL alerts, `INVALID`/unused/redundant index governance |
| **SQLite** | Pure-Go `modernc.org/sqlite` (zero CGO), safe `mode=ro&immutable=1` snapshot open + non-empty `-wal` warning, `ATTACH DATABASE`, shadow table folding, **`[TEXT≠INT]` affinity drift badges** | WAL checkpoint & `VACUUM INTO` hot backup, **`dbstat` B-Tree page & overflow analyzer**, `PRAGMA` console, `foreign_key_check` jump-to-row, **12-step transactional table rebuild** generator |
| **MongoDB** | Topology & SSH tunnel support, lossless **Extended JSON v2** (`ObjectId`, `Decimal128`, `Int64`, `Timestamp`, `BinData`), MQL subset parser & `$set` generator, `killOp` cancellation | Visual **Pipeline Studio** (stage-by-stage sampled preview & lineage), schema sampling & `$jsonSchema` validator inspector, Classic/SBE Explain, `$currentOp`, ReplicaSet & Oplog monitor |
| **Redis / Valkey** | Pure-Go `go-redis/v9` (`Standalone` / `Sentinel` / `Cluster` + SSH tunnel + per-DB lazy sub-pools), **KeyFold** bounded adaptive `SCAN` sampling & Rule Pack v2 `keys:` + `{{hash_tag}}` `CRC16` slot routing, opaque decimal-string cursors (`≥ 2^63` safe), binary-safe `CellEnvelope` (`\xHH`) & `SET ... KEEPTTL` / `HSET` / `ZADD` safe write-back | Memory/Fragmentation/Hit-Rate KPIs & 16,384-slot Cluster skew, **throttled `BigKey` & Key Prefix TTL-hygiene scanners** with `UNLINK` `ChangePlan`, `CLIENT LIST` / pattern-folded `SLOWLOG` / `LATENCY`, `CONFIG GET` diff, Redis 6+ `ACL LIST` audit, `KEYS *`/`FLUSH*`/`SUBSCRIBE`/`BLOCK 0` PROD guardrails, and `REDISCLI_AUTH` backup command generator |
| **Cross-Engine** | `@logical_table` fan-out + exact `big.Rat` two-phase aggregations (`COUNT`/`SUM`/`AVG`/`MIN`/`MAX`) + `UNION ALL` expansion, unified `tables:` / `collections:` / `keys:` rule packs, **full-stack i18n (`English` &amp; `zh-CN`)** with OS locale detection &amp; TopBar switcher | **60k-shard intra-group schema drift audit**, cross-environment **Schema Diff** (`ChangePlan` forward &amp; rollback scripts), **Explorer DB/Schema/Collection details &amp; `ChangePlan`-guarded creation**, Table Designer, Logical Backup/Restore &amp; 50-row Dry-Run Importer, Privilege Editor, **redacted `audit_log` center** |

---

## Feature Tour

<table>
  <tr>
    <td width="50%" valign="top">
      <strong>Sharding Rule Pack v2 &amp; Route Sandbox</strong><br />
      Write physical table templates as they look (<code>~_{user_id % 128:000}</code>, date slicing <code>col[:8]:yyyyMMdd</code>, fallback chains, <code>switch/cases</code>, or 200ms-sandboxed <code>goja</code> JS). Auto-infer drafts from existing folded groups and test routes live.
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
      Capture lightweight metadata snapshots into local SQLite without table scans. Track 24h/7d growth, disk composition, reclaimable fragmentation, and hot-shard skew inside 58,000+ table logical groups.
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
      Fold hundreds of thousands of keys by pattern or YAML <code>keys:</code> rules, execute bounded <code>SCAN</code>/collection queries with <code>CRC16</code> Hash Tag slot badges, and generate safe <code>SET ... KEEPTTL</code> / <code>ZADD</code> edits.
      <br /><br />
      <img src="./docs/assets/screenshots/07-redis-keyfold-workbench.png" alt="Redis KeyFold Workbench and Cluster Slots" width="100%" />
    </td>
    <td width="50%" valign="top">
      <strong>Redis Memory, Cluster Skew &amp; Throttled BigKey Scanner</strong><br />
      Monitor memory fragmentation, hit rate, and cluster master skew in real time, then run throttled <code>SCAN</code> prefix TTL-hygiene profiles and Top BigKey scans with <code>UNLINK</code> ChangePlans.
      <br /><br />
      <img src="./docs/assets/screenshots/08-redis-capacity-bigkeys.png" alt="Redis Memory, Cluster Skew, and BigKey Scanner" width="100%" />
    </td>
  </tr>
</table>

<p align="center">
  <strong>Safety Guardrails, ChangePlan &amp; Redacted Audit Log Center</strong><br />
  Every high-risk or destructive mutation requires environment-tiered confirmation, logs to local SQLite with SHA-256 hashes, and automatically redacts credentials (<code>***</code>).
</p>
<p align="center">
  <img src="./docs/assets/screenshots/06-dba-safety-governance.png" alt="Audit Log Center and Safety Guardrails" width="88%" />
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

  # 3. Multi-dimensional sharding (channel + date) across 58,000+ tables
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

Query `@logical_table` directly—TableFold extracts `WHERE` predicates (including `=`, `IN`, `BETWEEN`, `>=`/`<=`, and prefix `LIKE`), aligns with `/*+ SHARD(...) */` hints via `RoutingBar`, and fans out safely across only the matching existing shards:

```sql
SELECT channel_id, COUNT(*) AS cnt, SUM(amount) AS total_amt
FROM @biz_detail_log
WHERE channel_id = 101
  AND created_at BETWEEN '2026-12-01' AND '2026-12-07'
GROUP BY channel_id;
```

See the full [Sharding Rule Pack v2 Manual](./docs/sharding-rules.md) for all 9 supported patterns (`|` fallbacks, `switch/cases`, `goja` JS scripts, and CLI import).

---

## Architecture & Security Model

```mermaid
flowchart TD
    UI["React 18 + TypeScript + CodeMirror 6 + TanStack Virtual"]
    Bridge["Transport Adapter: Wails v3 Bindings (Desktop) / HTTP + WebSocket (Bastion Server)"]

    subgraph Core["Pure-Go Core Engine (Zero CGO)"]
        Meta["Metadata & Folding\n(2-stage sync · FTS5 <20ms · prefix/rule folding)"]
        Shard["Sharding v2 & Fan-Out\n(YAML templates · goja 200ms sandbox · big.Rat 2-phase agg)"]
        Exec["Guarded Executor\n(Keyset cursor · PK/UK UPDATE gen · streaming CSV/JSONL/SQL)"]
        DBA["Multi-Engine DBA Suite\n(Monitor · Capacity · Schema Diff · Drift Audit · Designer · Backup)"]
    end

    Store[("Local SQLite\nCatalog Cache · FTS5 · Snapshots · Audit Log")]
    Vault["OS Keyring / Argon2id + AES-256-GCM Vault"]
    Drivers["EngineDriver Layer (MySQL · PostgreSQL · SQLite · MongoDB · Redis/Valkey + SSH Tunnel)"]

    UI <--> Bridge
    Bridge <--> Meta & Shard & Exec & DBA
    Meta & Shard & DBA <--> Store
    Drivers <--> Vault
    Meta & Exec & DBA --> Drivers
```

- **Read-Only Double Lock**: Session-level read-only (`SET SESSION TRANSACTION READ ONLY` / `mode=ro&immutable=1` / Redis `READONLY` & `@read` allowlist) combined with lexical top-level `WHERE` / empty-filter / Redis `KEYS *` & `FLUSH*` guards on `PROD`.
- **Encrypted Secrets**: OS Keyring (`go-keyring`) with Argon2id + AES-256-GCM encrypted vault fallback; SSH private keys forwarded in memory without local port clashes.
- **Bastion Hardening**: Non-loopback listens in `cmd/server` automatically enforce `TABLEFOLD_AUTH_TOKEN` authentication; external CLI tools only generate copyable commands with `--ask-pass` / env placeholders.

---

## Quick Start

### 1. Download Prebuilt Binaries (Recommended)

Grab prebuilt archives for **macOS (Universal)**, **Windows (amd64)**, and **Linux Headless Server** from [GitHub Releases](https://github.com/haloka/TableFold/releases).

> **Try it with zero databases installed**: Launch TableFold with no saved connections to explore the built-in interactive **Demo Mode** (59,000+ sharded tables and logical key groups across MySQL, PostgreSQL, SQLite, MongoDB, and Redis/Valkey).

### 2. Headless Bastion / Docker Mode

Run TableFold directly on an intranet bastion host so large queries and streaming exports stay inside your VPC:

```bash
docker run --rm -p 8080:8080 \
  -e TABLEFOLD_AUTH_TOKEN="replace-with-strong-token" \
  -v tablefold_data:/root/.tablefold \
  ghcr.io/haloka/tablefold:latest
```

Then open `http://<bastion-host>:8080` and authenticate with your token.

### 3. Build & Run from Source

**Prerequisites**: Go `1.26+`, Node.js `22+` & npm, and optionally Wails v3 CLI (`go install github.com/wailsapp/wails/v3/cmd/wails3@v3.1.0`).

```bash
# Desktop development mode (Wails v3)
wails3 dev

# OR Headless HTTP server mode
cd frontend && npm ci && npm run build && cd ..
go run ./cmd/server -addr 127.0.0.1:8080
```

#### Run Tests & Seed Local 60,000-Table Sandbox

```bash
go test -v ./...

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
| [docs/dba-multi-engine-design.md](./docs/dba-multi-engine-design.md) | Multi-engine DBA architecture & capability model |
| [docs/dba/README.md](./docs/dba/README.md) | Engine-by-engine DBA implementation specifications (MySQL, PG, SQLite, MongoDB, Redis/Valkey) |
| [docs/dba/14-redis.md](./docs/dba/14-redis.md) | Redis / Valkey KeyFold Pro specification: Standalone/Sentinel/Cluster, `SCAN`, BigKey, `ACL` |
| [docs/i18n/README.md](./docs/i18n/README.md) | Full-stack internationalization (`en` / `zh-CN`) architecture &amp; locale guide |
| [CONTRIBUTING.md](./CONTRIBUTING.md) | Developer setup, test commands, and contribution guidelines |
| [SECURITY.md](./SECURITY.md) | Vulnerability reporting & security architecture details |
| [CHANGELOG.md](./CHANGELOG.md) | Release notes |

---

## License

TableFold is open-source software licensed under the **GNU General Public License v3.0 (or later)** — see [LICENSE](./LICENSE) for full terms.
