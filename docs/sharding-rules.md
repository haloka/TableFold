# TableFold Sharding Rule Pack User Guide (v2)

> **Design Philosophy**: **Write the rule just like the physical table name looks.**
> In v2 rule packs, you only need to write a single-line "table name template". TableFold automatically infers the logical table name (`@logical_table`), catalog folding regex (`group_pattern`), SQL `WHERE` parameter extraction rules, and target physical table routing logic—without hand-writing regular expressions, `printf` format strings, or boilerplate date scripts.

---

## 1. 1-Minute Quick Start

### 1.1 Minimal Rule Pack Example

Save the following snippet as a `.yaml` file or paste it directly into TableFold's **Sharding Rule Pack** editor to activate it immediately:

```yaml
name: team-sharding-pack

tables:
  # 1. Modulo 128 by user_id, zero-padded to 3 digits: wallet_transactions_000 ~ wallet_transactions_127
  wallet_transactions: ~_{user_id % 128:000}

  # 2. Pure daily sharding: audit_log_20261207
  audit_log: ~_{created_at:yyyyMMdd}

  # 3. Multi-dimensional channel + date sharding: biz_detail_log_101_20261207
  biz_detail_log: ~_{channel_id:0}_{created_at:yyyyMMdd}
```

### 1.2 Core Rule Concepts

- **`version: 2` is optional**: As long as the YAML top level contains `tables:`, TableFold automatically parses it as a v2 rule pack (while remaining 100% backward-compatible with existing `version: 1` rule packs).
- **`~` prefix syntactic sugar**: The `~` in a template automatically expands to the current rule's logical table name (the key under `tables:`). For example, `wallet_transactions: ~_{user_id % 128:000}` is equivalent to `wallet_transactions_{user_id % 128:000}`.
- **When the logical table name differs from the physical table prefix**: Simply write out the full physical table prefix without `~`:
  ```yaml
  tables:
    # Query with SELECT * FROM @orders, routing to t_trade_order_00 ~ t_trade_order_63
    orders: t_trade_order_{user_id % 64:00}
  ```
- **What a single-line template automatically derives**:
  1. **Logical table names**: `@wallet_transactions`, `@audit_log`, `@biz_detail_log`, `@orders`;
  2. **Catalog folding regex**: Automatically compiles an exact matching regex from the placeholders to fold tens of thousands of physical tables into one logical table group in the left Object Explorer;
  3. **`WHERE` auto-extraction**: Field names inside placeholders map directly to database column names; writing SQL with `WHERE` predicates routes automatically without separate `where_bindings` or `params` declarations.

---

## 2. Template Placeholder Syntax Reference

Every placeholder follows this basic structure:

```text
{ <expression> : <format> }
```

The `: <format>` part can be omitted for modulo, integer division, or plain string concatenation.

### 2.1 Expression Syntax (Left of `:`)

| Syntax | Meaning | Examples | Notes |
| :--- | :--- | :--- | :--- |
| `col` | Direct column binding | `{tenant_id}`, `{created_at:yyyyMMdd}` | Reads the `col` value directly from `/*+ SHARD(...) */` or SQL `WHERE` |
| `col[start:end]` | String slice extraction | `{batch_no[:8]:yyyyMMdd}`, `{order_no[3:11]:yyyyMMdd}`, `{pay_no[-2:]:00}` | Extracts a 0-based substring `[start:end)` before date parsing or modulo; supports omitted start/end (`[:8]`, `[-2:]`) |
| `expr1 \| expr2` | Multi-column fallback / heterogeneous format fallback | `{order_no[:8] \| created_at:yyyyMMdd}`, `{batch_id[:8]:yyyyMMdd \| batch_id:0 \| create_time:yyyyMMdd}` | Evaluated left to right; falls back to the next branch if the left branch provides no value, slices out of bounds, or fails format validation (e.g. non-date batch ID); each branch can specify its own `:format` (inherited rightward if omitted) |
| `expr % N` | Integer modulo | `{user_id % 128:000}`, `{pay_no[-4:] % 64:00}` | Uses arbitrary-precision big-integer modulo, losslessly supporting 64-bit Snowflake IDs / `BIGINT` |
| `expr / N` | Integer division bucketing | `{id / 1000000}` | Maps every `N` consecutive integers to the same shard (`0..N-1 -> 0`, `N..2N-1 -> 1`) |
| `*` | Anonymous wildcard segment | `{*:0}`, `{*:00}` | Bound to no query column; matches table names by format during folding, and scans all existing shards for that segment in local SQLite during routing |

> **Tip**: Slicing and arithmetic can be combined—for example, `{pay_no[-4:] % 64:00}` takes the last 4 characters of `pay_no`, computes modulo 64, and zero-pads to 2 digits.

### 2.2 Output Format Syntax (Right of `:`)

| Format | Meaning | Auto-Generated Group Regex | Output Example |
| :--- | :--- | :--- | :--- |
| *(omitted)* | Unpadded integer for modulo/division; non-underscore string for plain columns | Modulo/division: `\d+`<br>Plain column: `[^_]+` | `5`, `us-east` |
| `:0` | Pure digits, unpadded | `\d+` | `101` |
| `:00` / `:000` / `:0000` | Fixed $N$-digit zero-padded integer (`N` zeros = width `N`) | `\d{N}` | `:000` formats `7` as `007` |
| `:yyyyMMdd` | 8-digit daily date | `\d{8}` | `20261207` |
| `:yyyy_MM_dd` | Underscore-separated daily date | `\d{4}_\d{2}_\d{2}` | `2026_12_07` |
| `:yyyy-MM-dd` | Hyphen-separated daily date | `\d{4}-\d{2}-\d{2}` | `2026-12-07` |
| `:yyyyMM` | 6-digit monthly date | `\d{6}` | `202612` |
| `:yyyy_MM` | Underscore-separated monthly date | `\d{4}_\d{2}` | `2026_12` |
| `:yyMMdd` | 2-digit year daily date | `\d{6}` | `261207` |
| `:yyMM` | 2-digit year monthly date | `\d{4}` | `2612` |
| `:yyyy` | 4-digit yearly date | `\d{4}` | `2026` |
| `:*` | Arbitrary non-empty text segment allowing underscores | `.+` | `vip_alpha_01` |

> **Why plain `{col}` defaults to `[^_]+` instead of `.+?`**:
> If `orders_{region}` compiled to `^orders_.+?$` in a database with tens of thousands of tables, it would accidentally absorb `orders_item_001` and `orders_refund_20261207` into `@orders`. Defaulting to `[^_]+` strictly restricts matching to a single segment suffix; when cross-underscore matching is truly needed, write `{col:*}` explicitly.

---

## 3. Comprehensive Configuration Examples

### Scenario 1: Sharding by ID / User Modulo (Zero-Padded & Unpadded)

**Sample Physical Tables**:
- 3-digit zero-padded: `wallet_transactions_000`, `wallet_transactions_001` … `wallet_transactions_127`
- Unpadded: `user_profile_0`, `user_profile_1` … `user_profile_15`
- Physical prefix differs from logical table name: `t_trade_order_00` … `t_trade_order_63`

**YAML Configuration**:

```yaml
tables:
  wallet_transactions: ~_{user_id % 128:000}
  user_profile: ~_{user_id % 16}
  orders: t_trade_order_{user_id % 64:00}
```

**SQL Queries & Routing Results**:

```sql
-- 1000037 % 128 = 101 -> hits 1 exact table: wallet_transactions_101
SELECT * FROM @wallet_transactions WHERE user_id = 1000037;

-- IN list computes modulo per item and deduplicates -> hits 2 tables: wallet_transactions_101, wallet_transactions_102
SELECT * FROM @wallet_transactions WHERE user_id IN (1000037, 1000038);
```

---

### Scenario 2: Sharding by Auto-Increment ID Range Buckets (1M Rows per Table)

**Sample Physical Tables**: `order_archive_0` (0 ~ 999,999), `order_archive_1` (1,000,000 ~ 1,999,999), `order_archive_2` (2,000,000 ~ 2,999,999)

**YAML Configuration**:

```yaml
tables:
  order_archive: ~_{id / 1000000}
  # If physical tables use fixed 3-digit zero-padding (order_archive_000), simply add :000:
  # order_archive: ~_{id / 1000000:000}
```

**SQL Queries & Routing Results**:

```sql
-- 2350000 / 1000000 = 2 -> hits exact table: order_archive_2
SELECT * FROM @order_archive WHERE id = 2350000;

-- Range boundaries expand via integer division -> hits 3 tables: order_archive_0, order_archive_1, order_archive_2
SELECT * FROM @order_archive WHERE id BETWEEN 950000 AND 2100000;
```

---

### Scenario 3: Pure Daily / Monthly / Yearly Time-Based Sharding

**Sample Physical Tables**:
- Daily: `audit_log_20261205`, `audit_log_20261206`, `audit_log_20261207`
- Monthly: `monthly_bill_202611`, `monthly_bill_202612`
- Underscore monthly: `monthly_report_2026_11`, `monthly_report_2026_12`
- Yearly: `ledger_history_2025`, `ledger_history_2026`

**YAML Configuration**:

```yaml
tables:
  audit_log: ~_{created_at:yyyyMMdd}
  monthly_bill: ~_{bill_time:yyyyMM}
  monthly_report: ~_{report_time:yyyy_MM}
  ledger_history: ~_{created_at:yyyy}
```

**SQL Queries & Routing Results**:

```sql
-- Supports standard DATETIME / DATE literals, extracting the date part -> hits: audit_log_20261207
SELECT * FROM @audit_log WHERE created_at = '2026-12-07 14:30:00';

-- BETWEEN detects start/end dates and expands day-by-day -> hits: audit_log_20261201, audit_log_20261202, audit_log_20261203
SELECT * FROM @audit_log WHERE created_at BETWEEN '2026-12-01' AND '2026-12-03';

-- Paired >= / > and <= / < bounds on the same column expand automatically (inclusive safety: prefers over-matching, then intersects with existing local tables)
SELECT * FROM @audit_log
WHERE created_at >= '2026-12-01 00:00:00'
  AND created_at <  '2026-12-03 00:00:00';

-- Monthly expansion -> hits: monthly_bill_202610, monthly_bill_202611, monthly_bill_202612
SELECT * FROM @monthly_bill WHERE bill_time BETWEEN '2026-10-01' AND '2026-12-07';
```

> **Tip**: Generated candidate table lists are automatically intersected with the physical table list synced in local SQLite. Any day without a created table is skipped silently without raising a missing-table error.

---

### Scenario 4: Daily Shards with Composite "Date Prefix + Sequence" Column Values

This is the most common sharding pattern for order numbers (`order_no`), batch numbers (`batch_no`), and payment IDs (`pay_no`): physical tables are split by day (or shard index), while query predicates pass a long composite string.

#### 4.1 Pure 8-Digit Date Prefix + Sequence

- **Physical Tables**: `batch_order_20261205`, `batch_order_20261206`, `batch_order_20261207`
- **Column Values**: `batch_no = '20261207088'` or `'20261207-088'`

```yaml
tables:
  batch_order: ~_{batch_no[:8]:yyyyMMdd}
```

#### 4.2 Fixed Letter Prefix + Date + Sequence

- **Physical Tables**: `shop_order_20261207`
- **Column Values**: `order_no = 'ORD20261207000123'` (first 3 chars are `'ORD'`, indices 3..11 are `'20261207'`)

```yaml
tables:
  shop_order: ~_{order_no[3:11]:yyyyMMdd}
```

#### 4.3 2-Digit Year Prefix in Column, 4-Digit Year in Physical Table Name

- **Physical Tables**: `batch_fast_20261207`
- **Column Values**: `batch_no = '261207088'` (first 6 chars `'261207'` are `yyMMdd`)

```yaml
tables:
  # [:6] extracts 261207, parses it as yyMMdd -> 2026-12-07, then formats as :yyyyMMdd -> 20261207
  batch_fast: ~_{batch_no[:6]:yyyyMMdd}
```

#### 4.4 Shard Suffix Embedded at the End of ID (Direct Tail Routing / Tail Modulo)

- **Physical Tables**: `pay_record_00` ~ `pay_record_99` (last 2 digits are the shard index) or `pay_flow_00` ~ `pay_flow_63` (last 4 digits modulo 64)
- **Column Values**: `pay_no = 'PAY20261207000918'`

```yaml
tables:
  pay_record: ~_{pay_no[-2:]:00}
  pay_flow: ~_{pay_no[-4:] % 64:00}
```

#### 4.5 Querying Either by Order/Batch ID or by Timestamp Column (Multi-Column `|` Fallback)

- **Physical Tables**: `orders_20261207`
- **Column Values**: `order_no = '20261207000123'` or `created_at = '2026-12-07 10:00:00'`

```yaml
tables:
  # Extract from order_no[:8] first; if order_no is absent in WHERE, automatically fall back to created_at
  orders: ~_{order_no[:8] | created_at:yyyyMMdd}

  # Hybrid daily + batch-ID heterogeneous sharding: tries 8-digit calendar date first; if not a valid date (e.g., 5/7-digit batch ID), falls back to raw integer batch_id; if only created_at is passed and no daily table matches, safely scans non-date batch tables for that channel_id
  biz_batch_log: ~_{channel_id}_{batch_id[:8]:yyyyMMdd | batch_id:0 | created_at:yyyyMMdd}
```

#### 4.6 Four SQL `WHERE` Extraction Patterns Supported in This Scenario

```sql
-- 1. Equality: slices first 8 chars to 20261207 -> hits batch_order_20261207
SELECT * FROM @batch_order WHERE batch_no = '20261207088';

-- 2. Range (BETWEEN or >= <=): slices lower/upper bounds to 20261205 and 20261207 -> expands 3 days
SELECT * FROM @batch_order WHERE batch_no >= '20261205001' AND batch_no <= '20261207120';
SELECT * FROM @batch_order WHERE batch_no BETWEEN '20261205001' AND '20261207120';

-- 3. Prefix LIKE:
--    3a) Fixed prefix before % has >= 8 chars -> hits exact table batch_order_20261207
SELECT * FROM @batch_order WHERE batch_no LIKE '20261207%';
--    3b) Fixed prefix before % is year-month (e.g., 6 chars 202612) -> narrows to all existing batch_order_202612* tables in that month
SELECT * FROM @batch_order WHERE batch_no LIKE '202612%';

-- 4. IN list: slices each item and deduplicates -> hits batch_order_20261206, batch_order_20261207
SELECT * FROM @batch_order WHERE batch_no IN ('20261206001', '20261207005', '20261207088');
```

> **Validation Guard**: Sliced date strings undergo strict Gregorian calendar validation (for instance, `'20260230'` fails date parsing), preventing bad slices or dirty values from assembling invalid table names.

---

### Scenario 5: Physical Table Names with "Date + Split Sub-Shard Index"

When single-day volume is massive and physical tables are further split into multiple numbered sub-shards after the date:

#### 5.1 Index Bound to No Query Column (Scan All Sub-Shards for a Given Day)

- **Sample Physical Tables A (underscore-separated)**: `biz_log_20261207_01`, `biz_log_20261207_02`
- **Sample Physical Tables B (compact, fixed 2-digit index)**: `biz_log_compact_2026120701`, `biz_log_compact_2026120702`

```yaml
tables:
  biz_log: ~_{created_at:yyyyMMdd}_{*:0}
  biz_log_compact: ~_{created_at:yyyyMMdd}{*:00}
```

**SQL Query & Routing Result**:

```sql
-- Hits all existing numbered sub-shards for 20261207 (e.g., biz_log_20261207_01, biz_log_20261207_02)
SELECT * FROM @biz_log WHERE created_at = '2026-12-07';
```

#### 5.2 Date + Secondary Column Modulo (Two-Level Composite Sharding)

- **Sample Physical Tables**: `trade_20261207_0` … `trade_20261207_7`

```yaml
tables:
  trade: ~_{created_at:yyyyMMdd}_{user_id % 8}
```

**SQL Queries & Routing Results**:

```sql
-- Both date and user_id given -> hits 1 exact table (e.g., trade_20261207_5)
SELECT * FROM @trade WHERE created_at = '2026-12-07' AND user_id = 1000037;

-- Only date range given, no user_id -> automatically hits all 16 sub-shards across those two days
SELECT * FROM @trade WHERE created_at BETWEEN '2026-12-06' AND '2026-12-07';
```

---

### Scenario 6: Multi-Dimensional Sharding & Automatic Partial-Parameter Narrowing

**Sample Physical Tables**: 58,000+ `biz_detail_log_{channel_id}_{yyyyMMdd}` tables (e.g. `biz_detail_log_101_20261207`)

**YAML Configuration**:

```yaml
tables:
  biz_detail_log: ~_{channel_id:0}_{created_at:yyyyMMdd}
```

**Automatic Routing Behavior by Parameter Completeness** (no JS required):

| SQL Predicate (or Hint) | Auto-Derived Match Scope | Effect |
| :--- | :--- | :--- |
| `channel_id = 101 AND created_at = '2026-12-07'` | Exact table `biz_detail_log_101_20261207` | Hits **1** table |
| `channel_id = 101 AND created_at BETWEEN '2026-12-01' AND '2026-12-03'` | `biz_detail_log_101_20261201`..`20261203` | Hits **≤ 3** existing tables |
| Only `channel_id = 101` | Auto prefix narrowing `biz_detail_log_101_*` | Scans only channel 101 tables |
| Only `created_at = '2026-12-07'` | Auto pattern filter `^biz_detail_log_\d+_20261207$` | Scans only that day across all channels |
| No routing predicates | All physical tables in the group | Full-group fan-out (protected by concurrency pool & default `LIMIT` guardrail) |

---

### Scenario 7: Multiple Suffix Formats Under One Logical Table (Multi-Template Array)

When legacy and new tables coexist, or a logical group contains both daily tables and periodic archive tables, provide a template list:

**Sample Physical Tables**:
- Daily tables: `biz_detail_log_101_20261207`
- Periodic archive tables: `biz_detail_log_101_2026Q4`

**YAML Configuration**:

```yaml
tables:
  biz_detail_log:
    - ~_{channel_id:0}_{created_at:yyyyMMdd}
    - ~_{channel_id:0}_{period}
```

**Matching Behavior**:
1. During catalog folding, the group regexes from both templates are merged so both sets fold under `@biz_detail_log`;
2. Queries filtering by `created_at` select the 1st daily template, while queries filtering by `period` (e.g., `/*+ SHARD(channel_id=101, period=2026Q4) */` or `WHERE period = '2026Q4'`) select the 2nd template;
3. When only common prefix parameters are provided (such as `channel_id = 101`), narrowed results from both templates are automatically merged.

---

### Scenario 8: Different Shard Counts Across Tiers / Business Lines (`switch / cases / default`)

When different enum values (such as frequency tiers or tenant grades) map to different shard counts or table naming structures, use `switch / cases`:

**Sample Physical Tables**:
- `30s` / `1m` tiers have 128 shards each: `metric_rollup_30s_000`..`127`, `metric_rollup_1m_000`..`127`
- `5m` tier has 16 shards: `metric_rollup_5m_000`..`015`
- Other rare tiers share a single unsharded table: `metric_rollup`

**YAML Configuration**:

```yaml
tables:
  metric_rollup:
    label: Metric Rollup (By Frequency Tier)
    switch: tier
    cases:
      30s, 1m: ~_{tier}_{tenant_id % 128:000}
      5m: ~_5m_{tenant_id % 16:000}
      default: metric_rollup
```

**Matching Rules**:
- **`cases` are evaluated strictly in top-to-bottom YAML order**, stopping at the first match (unaffected by random hash-map iteration order);
- Supports comma-separated enum values sharing the same template (e.g., `30s, 1m`);
- `default` is optional and acts as a fallback for unlisted tiers;
- If only `tier = '5m'` is supplied without `tenant_id`, routing narrows automatically to the 16 tables under the `5m` branch (`metric_rollup_5m_000`..`015`).

---

### Scenario 9: Human-Readable Display Names (`label`) & Custom JS Script Fallback (`script`)

#### 9.1 Adding `label` to Any Rule (Long Object Form)

When you want to attach a human-readable team label to a logical table, expand the single-line syntax into an object with `label` and `table` (or `tables`):

```yaml
tables:
  wallet_transactions:
    label: Funds Ledger (128 Shards)
    table: ~_{user_id % 128:000}

  biz_detail_log:
    label: Business Detail Log (Channel + Date/Batch)
    tables:
      - ~_{channel_id:0}_{created_at:yyyyMMdd}
      - ~_{channel_id:0}_{period}
```

#### 9.2 `script` Sandbox Fallback for Rare Custom Hash Algorithms

For CRC32, consistent hashing, MurmurHash, or custom lookup-table sharding algorithms, the built-in `goja` JS sandbox remains available (200ms timeout interrupt guard, with built-in SQLite prefix helper `matchTables(prefix)` to avoid passing giant arrays across 60,000-table schemas):

```yaml
tables:
  device_events:
    label: Device Events (Custom Hash)
    group: "^device_events_[0-9a-f]{2}$"
    params: [device_id]
    script: |
      function route(params, existingTables) {
        if (!params.device_id) {
          return matchTables("device_events_");
        }
        var h = 0;
        for (var i = 0; i < params.device_id.length; i++) {
          h = (h * 31 + params.device_id.charCodeAt(i)) & 0xff;
        }
        var hex = ("0" + h.toString(16)).slice(-2);
        return ["device_events_" + hex];
      }
```

---

## 4. Using in SQL Editor & RoutingBar

### 4.1 Writing `@logical_table` Queries

Write `@logical_table` directly in SQL; TableFold automatically extracts routing parameters and executes a concurrent fan-out:

```sql
-- 1. Automatic routing from WHERE without writing a Hint
SELECT id, user_id, amount, created_at
FROM @wallet_transactions
WHERE user_id = 1000037
ORDER BY id DESC
LIMIT 200;

-- 2. Cross-shard two-phase aggregation (supports COUNT / SUM / AVG / MIN / MAX + GROUP BY + ORDER BY + LIMIT)
SELECT channel_id, COUNT(*) AS cnt, SUM(amount) AS total_amt
FROM @biz_detail_log
WHERE channel_id = 101
  AND created_at BETWEEN '2026-12-01' AND '2026-12-07'
GROUP BY channel_id;
```

- Detail queries automatically include a `_shard_table` source column so you can immediately see which physical shard holds each row;
- When 64 or fewer shards are matched, click the **UNION ALL** button in the `RoutingBar` to expand into reviewable standard SQL in a new tab.

### 4.2 `/*+ SHARD(...) */` Hint & Parameter Precedence

Use a `/*+ SHARD(...) */` Hint at the top of the statement (or type directly into the `RoutingBar` inputs above the editor, which automatically sync the Hint and matching `WHERE` values) in the following cases:

- `WHERE` contains top-level `OR` or `NOT` (to prevent missing shards, auto-extraction safely disables pruning; use a Hint to supply sharding parameters explicitly);
- Physical tables are sharded by a column omitted from the current `WHERE` clause (e.g., querying only `status = 'FAILED'` within a specific channel);
- You want to override auto-extracted `WHERE` parameters: **explicit `/*+ SHARD(...) */` parameters always take precedence over `WHERE` extraction**; when they diverge, the routing bar displays a `Hint≠WHERE` warning with a one-click **Align** button.

### 4.3 RoutingBar Quick-Input Syntax

In the `RoutingBar` inputs above the editor, in addition to single values, you can use shorthand multi-value and range syntax:

- **Single value**: `1000037` or `20261207`
- **Date range**: `20261201..20261207`
- **Discrete multi-values**: `1000037|1000038` (pipe-separated `|` values routed individually and merged/deduplicated)

> **Date Range Guard**: A single date range expands at most **1,000 days**; exceeding this limit truncates the range and surfaces a warning indicator to prevent accidentally stalling routing.

---

## 5. Complete Production Rule Pack Template (Ready to Copy & Adapt)

Below is a complete v2 rule pack covering common production sharding patterns:

```yaml
name: prod-app-sharding-pack

tables:
  # 1. Modulo 128 by user_id (3-digit zero-padded)
  wallet_transactions:
    label: Funds Ledger (128 Shards)
    table: ~_{user_id % 128:000}

  # 2. Auto-increment ID buckets of 1M rows per shard
  order_archive: ~_{id / 1000000}

  # 3. Daily physical tables with composite "date prefix + sequence" order/batch IDs
  batch_order: ~_{batch_no[:8]:yyyyMMdd}
  shop_order: ~_{order_no[3:11]:yyyyMMdd}
  orders: ~_{order_no[:8] | created_at:yyyyMMdd}

  # 4. Physical table names with "date + split sub-shard index"
  biz_log: ~_{created_at:yyyyMMdd}_{*:0}

  # 5. Multi-dimensional composite (channel + date / period multi-template)
  biz_detail_log:
    label: Business Detail Log
    tables:
      - ~_{channel_id:0}_{created_at:yyyyMMdd}
      - ~_{channel_id:0}_{period}

  # 6. Tiered heterogeneous modulo (strictly matched in order)
  metric_rollup:
    label: Metric Rollup (By Frequency Tier)
    switch: tier
    cases:
      30s, 1m: ~_{tier}_{tenant_id % 128:000}
      5m: ~_5m_{tenant_id % 16:000}
      default: metric_rollup
```

---

## 6. Helper Tools, CLI & Backward Compatibility

1. **One-Click Rule Draft Generation from Existing Groups (UI)**:
   After syncing the database catalog, TableFold has already folded physical tables into `xxx_*` groups. On the Rules page, click **Generate from Existing Groups** to auto-detect `000..127` (generating `{? % 128:000}`) or 8-digit date suffixes (generating `{?:yyyyMMdd}`), leaving you only to pick the shard column name.
2. **Live Match Preview & Test Sandbox (UI)**:
   While editing a rule pack, each rule displays the live count of matched physical tables in the current database; the routing test sandbox below lets you input parameters (even before saving) to verify the exact list of matched physical tables.
3. **Verbatim Persistence & Team Sharing**:
   Local SQLite stores the exact YAML text you edit—what you write is exactly what gets exported and shared with teammates.
4. **CLI Batch Import & Route Probing**:
   ```bash
   # Import a rule pack into a target connection + database, immediately re-fold the local catalog, and probe routing hits
   go run ./scripts/import-rules --file ./my-rules.yaml --schema app_db --probe "@batch_order:batch_no=20261207088;@wallet_transactions:user_id=1000037"
   ```
- **Per `Connection + Database` Isolation & v1 Compatibility**:
   Rule packs are bound and applied independently per `connection + database`, so different business schemas on the same instance never interfere with one another; existing `version: 1` (`rules:` list format) rule packs continue working unmodified, and both formats can be used side-by-side across databases.

---

## 7. Redis Logical Key Groups (`keys:` & Cluster `{{hash_tag}}`)

For Redis / Valkey connections, Rule Pack v2 supports a top-level `keys:` mapping alongside `tables:` and `collections:`:

```yaml
name: prod-redis-keypack

keys:
  # Plain {param} uses the connection's key separator (default ':'), compiling to [^:]+
  user_profile: "user:{user_id}:profile"

  # Double braces {{expr}} render literal {value} in the key AND mark it as a Cluster CRC16 Hash Tag
  cart_items: "cart:{{user_id}}:items"

  # Date bucketing and modulo suffixes work identically to SQL rules
  rate_limit: "rl:{api}:{ts:yyyyMMddHHmm}"
```

- **Note on YAML quotes**: Always quote templates that start with `{` (e.g., `"{tenant_id}:session"`) so YAML does not parse the leading brace as a mapping.
- **Glob Compilation**: TableFold automatically compiles `keys:` templates into `SCAN MATCH` globs (`ToRedisMatchGlob()`) and applies exact regex post-filtering in Go, plus `CRC16` Hash Slot calculation in the RoutingBar and sandbox.
