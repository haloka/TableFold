# TableFold Architecture & Design

> **Note**: This document describes the initial Phase 1–4 architecture baseline. For the multi-engine (**MySQL / PostgreSQL / SQLite / MongoDB / Redis**) and DBA Phase 5–10 evolution architecture, see [dba-multi-engine-design.md](./dba-multi-engine-design.md) and [dba/README.md](./dba/README.md).
>
> **Project Positioning**: An open-source, cross-platform database and DBA workbench purposefully built for scenarios with **60,000+ physical tables in a single database (continuously growing daily/periodically)** and **multi-GB single tables**, supporting **macOS / Windows desktop** as well as **Linux/Docker bastion Web deployments**.

---

## 1. Core Architectural Decisions

| Decision | Final Choice |
| :--- | :--- |
| **Project Name** | **`TableFold`** |
| **Open-Source License** | **GNU General Public License v3.0 (`GPL-3.0-or-later`)** |
| **Desktop Framework** | **Wails v3** (`v3.1.0`) + Headless Web Server Mode (`cmd/server` / Docker) |
| **SQL Editor** | **CodeMirror 6** (native MySQL/PG dialects + Lezer AST + async template autocomplete) |
| **Data Editing Boundary** | **Safe SQL Generation Mode**: Silent in-place cell editing is strictly prohibited; double-clicking a cell or row generates an `UPDATE` SQL statement (prioritizing Primary Key → falling back to Unique Key → leaving `WHERE /* Please manually specify exact conditions */` when no key exists) |
| **Sharding & Aggregation** | `@logical_table` syntax + auto-appearing routing parameter bar + `/*+ SHARD(...) */` Hint; pure Go zero-CGO concurrent fan-out and merge; YAML rule pack import/export for team sharing |
| **Stats & Capacity Reports** | **Lightweight On-Demand Snapshots**: Capacity overview, logical table group rankings, intra-group shard skew analysis, reclaimable fragmentation, and read-only basic health checks; snapshots stored in local SQLite to compute 24h/7d trends |
| **Concurrency & Export** | Multi-connection, multi-tab concurrency (each tab bound to a `connection_id`); large result sets streamed directly to disk by the Go backend as CSV / JSON / SQL |
| **Credential Security** | Desktop mode prioritizes the OS keychain (macOS Keychain / Windows Credential Manager); headless Web/Docker mode uses an encrypted config store (decrypted via environment variable / master key) |

---

## 2. Layered Architecture Diagram

```mermaid
flowchart TD
    UI["Frontend UI (React + TypeScript + CodeMirror 6 + TanStack Virtual + SVG Charts)"]
    Bridge["Transport Adapter Layer: Wails v3 Service Bindings / HTTP + WebSocket (Web & Docker Mode)"]

    subgraph Core["Go Core Engine Layer"]
        Meta["Metadata Engine\n(Lightweight Table List Sync / SQLite FTS5 / Logical Group Folding / Template Sharing)"]
        Rule["Sharding Rule & Routing Engine\n(YAML Rule Pack Import & Export / Built-in Algorithms / goja JS Sandbox)"]
        Exec["Safe Execution & SQL Generator\n(Keyset Pagination / Safe Double-Click UPDATE Gen / Worker Pool Fan-Out Merge / Streaming Export)"]
        Stats["Capacity & Health Collector\n(On-Demand Snapshots / 24h·7d Trends / Shard Skew Analysis / Read-Only Basic Diagnostics)"]
    end

    SQLite[("Local SQLite\nTable List Cache / Rules / Capacity History")]
    Keychain["OS Keychain / Encrypted Vault"]
    Adapter["Driver Adapter Layer\nMySQL Driver / PGX v5 / SSH Tunnel"]
    DB[("Target Databases\nMySQL 8.x / PostgreSQL")]

    UI <--> Bridge
    Bridge <--> Meta
    Bridge <--> Rule
    Bridge <--> Exec
    Bridge <--> Stats
    Meta <--> SQLite
    Rule <--> SQLite
    Stats <--> SQLite
    Adapter <--> Keychain
    Meta --> Adapter
    Exec --> Adapter
    Stats --> Adapter
    Adapter <--> DB
```

---

## 3. Core Design Highlights

### 3.1 Massive-Scale Table Metadata Engine (Sub-Second Loading for 60,000+ Tables)

1. **Two-Level Lazy Loading**: Level 1 syncs only a lightweight table name list to local SQLite (with FTS5 indexing), never querying `TABLE_ROWS` / `DATA_LENGTH` on connect; Level 2 loads column and index structures on demand for a single table or a representative template table.
2. **Automatic Logical Table Group Folding**: Combines a default suffix regex `(_[0-9][0-9.]*)+$` → `_*` with user-defined sharding rules to fold tens of thousands of physical tables into logical table groups.
3. **Schema Template Sharing**: Shares a single column/index metadata template per logical group for SQL autocomplete.
4. **`Cmd/Ctrl + P` Fuzzy Table Search**: Queries the local SQLite index directly for `< 20ms` lookup.

### 3.2 Large Single-Table Browsing & Safe Double-Click `UPDATE` Generation

- Implicit `SELECT COUNT(*)` is prohibited; system-estimated row counts are shown by default.
- Uses Primary Key / monotonic Unique Key for Keyset cursor pagination instead of deep `OFFSET` scans.
- Double-clicking a cell in the result grid inserts an `UPDATE` statement template into the CodeMirror 6 editor:
  1. Primary Key present → automatically builds `WHERE` using Primary Key columns;
  2. No Primary Key, Unique Key present → falls back to Unique Key columns for `WHERE`;
  3. Neither Primary Key nor Unique Key → outputs `WHERE /* Please manually specify exact conditions */` to enforce manual confirmation.
- Default `LIMIT` guardrail + streaming row decoding + one-click query cancellation via `KILL QUERY` / `pg_cancel_backend`.

### 3.3 Programmable Sharding Rules & Cross-Shard Aggregation

Supports four rule types: `mod`, `composite_mod`, `date_or_period`, and `script` (sandboxed JS `route(params, existingTables)`), with YAML rule pack export/import for team sharing:

```yaml
version: 1
name: "example-sharding-pack"
rules:
  - id: orders_mod128
    logical_table: orders
    display_name: "Orders Main Table (128 Shards)"
    group_pattern: "^orders_[0-9]{3}$"
    strategy:
      type: mod
      params: [user_id]
      divisor: 128
      format: "orders_%03d"

  - id: events_daily_script
    logical_table: events_log
    display_name: "Events Log (By Channel + Date)"
    group_pattern: "^events_log_[0-9]+_[0-9]{8}$"
    strategy:
      type: script
      params: [channel_id, start_date, end_date]
      code: |
        function route(params, existingTables) {
          var prefix = "events_log_" + params.channel_id + "_";
          return existingTables.filter(function(t) {
            if (!t.startsWith(prefix)) return false;
            var d = t.slice(prefix.length);
            return (!params.start_date || d >= params.start_date)
                && (!params.end_date || d <= params.end_date);
          });
        }
```

### 3.4 Lightweight Capacity & Basic Health Reports

- **Capacity Overview KPIs & Disk Composition Segmented Bar**: Total usage (data + index), tablespace files, reclaimable space, 24h/7d growth, and Binlog/WAL usage.
- **Logical Table Group Ranking + Shard Skew Breakdown**: Expand any logical group to compare max / min / median shard sizes within the group and quickly spot multi-GB hot shards.
- **Fragmentation Reclamation & Read-Only Diagnostics**: Identifies tables without Primary Keys, mixed collations, active sessions, and long-running transactions, with copyable online lock-free maintenance SQL suggestions.
