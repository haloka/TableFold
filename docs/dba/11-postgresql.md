# 11 · PostgreSQL

## 0. Version Thresholds

| Feature | Minimum Version | Fallback |
| :--- | :--- | :--- |
| `pg_partition_tree()`, `REINDEX CONCURRENTLY` | 12 | Recursive CTE on `pg_inherits` |
| `pg_stat_statements.total_exec_time` (formerly `total_time`) | 13 | Select column name based on extension version |
| `pg_replication_slots.wal_status` / `safe_wal_size` | 13 | Calculate retained bytes only |
| `DETACH PARTITION … CONCURRENTLY`, `pg_stat_statements_info` | 14 | Standard DETACH (marked high risk) |
| `EXPLAIN (GENERIC_PLAN)` | 16 | Let user manually fill `$1` parameters |
| `pg_stat_checkpointer` | 17 | `pg_stat_bgwriter` |

## 1. Vacuum and XID Health Center

### 1.1 Wraparound Radar

```sql
-- Database level
SELECT datname, age(datfrozenxid) AS xid_age, mxid_age(datminmxid) AS mxid_age
FROM pg_database WHERE datallowconn;

-- Table level Top 20 (catalog statistics only, no data scan)
SELECT c.oid::regclass AS rel, age(c.relfrozenxid) AS xid_age, mxid_age(c.relminmxid) AS mxid_age,
       s.n_live_tup, s.n_dead_tup, s.last_autovacuum, s.last_vacuum, s.autovacuum_count,
       pg_relation_size(c.oid) AS heap_bytes,
       COALESCE(pg_relation_size(c.reltoastrelid), 0) AS toast_bytes,
       pg_indexes_size(c.oid) AS index_bytes
FROM pg_class c JOIN pg_stat_user_tables s ON s.relid = c.oid
WHERE c.relkind IN ('r', 'm')
ORDER BY age(c.relfrozenxid) DESC
LIMIT 20;
```

- Safety ratio = `xid_age / autovacuum_freeze_max_age` (parameter read via `current_setting`). > 100% means anti-wraparound autovacuum should already be running; ratio to hard limit = `xid_age / 2^31`. Default thresholds: > 50% yellow, > 75% red (relative to hard limit).
- Logical table groups: take the maximum `xid_age` and sum dead tuples across the group; expand to inspect individual tables.
- In 60,000-table environments, call `pg_relation_size` only for the Top N tables (top 20 each by `xid_age` and `n_dead_tup`).

### 1.2 Bloat Estimation

- Default: statistical estimation without reading data pages. Formula: expected pages = ⌈`reltuples` × (tuple header + avg row width + alignment) / (block size − page header) / fillfactor⌉, where avg row width is the sum of `pg_stats.avg_width`; bloat bytes = (`relpages` − expected pages) × block size. Label results "Estimated (~±20% margin of error)".
- Higher precision: when `pgstattuple` is installed, allow invoking `pgstattuple_approx(regclass)` on a single table (reads only non-all-visible pages) after confirmation; never invoke `pgstattuple()`, which performs a full table scan.

### 1.3 xmin Blockers

Identify the object pinning the vacuum cleanup horizon:

```sql
-- 1) Long-running transactions / idle in transaction
SELECT 'backend' AS kind, pid::text AS id, usename, application_name, state,
       age(backend_xmin) AS xmin_age, now() - xact_start AS xact_dur, left(query, 200) AS detail
FROM pg_stat_activity WHERE backend_xmin IS NOT NULL;
-- 2) Prepared (two-phase) transactions
SELECT 'prepared', gid, owner, NULL, NULL, age(transaction), now() - prepared, database
FROM pg_prepared_xacts;
-- 3) Replication slots
SELECT 'slot', slot_name, NULL, slot_type, active::text,
       greatest(age(xmin), age(catalog_xmin)), NULL, NULL
FROM pg_replication_slots WHERE xmin IS NOT NULL OR catalog_xmin IS NOT NULL;
-- 4) Standby feedback (hot_standby_feedback)
SELECT 'standby', application_name, usename, NULL, state, age(backend_xmin), NULL, client_addr::text
FROM pg_stat_replication WHERE backend_xmin IS NOT NULL;
```

Merge all four sources and sort by `xmin_age` descending; the first row is the "culprit". Provide a remediation action per category: backend session → cancel / terminate; prepared transaction → copy `ROLLBACK PREPARED '<gid>'`; replication slot → copy `SELECT pg_drop_replication_slot('<name>')` (destructive); standby → prompt user to investigate long-running queries on the standby.

### 1.4 Progress and Actions

- Progress: `pg_stat_progress_vacuum` (`phase`, `heap_blks_scanned / heap_blks_total`), `pg_stat_progress_create_index` (`blocks_done / blocks_total`), `pg_stat_progress_cluster`.
- Copyable maintenance statements: `VACUUM (VERBOSE, ANALYZE) <rel>`, `VACUUM (FREEZE) <rel>`, `REINDEX TABLE CONCURRENTLY <rel>`. `VACUUM FULL` acquires an `ACCESS EXCLUSIVE` lock, so expose it only as a destructive action accompanied by a `pg_repack` command.

## 2. BUFFERS-Level Execution Plans

- **Collection**: `EXPLAIN (ANALYZE, BUFFERS, WAL, SETTINGS, FORMAT JSON) <stmt>`.
- **Execution Context**:
  - `SELECT`: `BEGIN READ ONLY; EXPLAIN …; ROLLBACK;`.
  - Write statements: read-only transactions reject writes outright, so use `BEGIN; EXPLAIN ANALYZE …; ROLLBACK;`. Warn before running that sequence increments and external trigger side effects (`NOTIFY`, `dblink`) are not rolled back; on PROD connections, ANALYZE for write statements is disabled by default and only the estimated plan is shown.
- **Parsed Fields**: `Shared Hit/Read/Dirtied/Written Blocks`, `Temp Read/Written Blocks`, `Sort Method`, `Sort Space Used`, `Sort Space Type` (`Disk` indicates external sort), `Heap Fetches`, `Actual Loops`, `Workers Planned/Launched`, `WAL Records/FPI/Bytes`.
- **Processing Logic**:
  - BUFFERS and timing metrics are inclusive of child nodes: node self-value = node value − sum of child values.
  - Actual total rows = `Actual Rows × Actual Loops`.
  - Heatmap bars are colored by each node's self `Shared Read Blocks` relative to the maximum.
  - `Index Only Scan` with `Heap Fetches / actual rows > 10%` → warn that the visibility map is stale and recommend `VACUUM`.
- **Parameterized Statements**: For `$1` statements from `pg_stat_statements`, use `EXPLAIN (GENERIC_PLAN)` directly on 16+; on older versions, prompt the user to supply parameter values.

## 3. `pg_stat_statements` Workbench

- **Detection**: `SELECT extversion FROM pg_extension WHERE extname = 'pg_stat_statements'` and `SHOW shared_preload_libraries`. If the extension is installed without being preloaded, queries will fail; mark capability manifest as `partial` and provide remediation steps.
- **Collection**: `calls`, `total_exec_time` / `mean_exec_time` / `stddev_exec_time` (`*_time` below 13), `rows`, `shared_blks_hit`, `shared_blks_read`, `temp_blks_written`, `queryid`, `query`; join `pg_roles` and `pg_database` for user and database names.
- **Processing Logic**: Interval delta key `(userid, dbid, queryid, toplevel)` (`toplevel` on 14+). Cache hit ratio = hit / (hit + read). If `pg_stat_statements_info.dealloc` (14+) increases between two samples → warn that statements were evicted and deltas are incomplete.
- **Sort Dimensions**: Total Time, Mean Time, Stddev (jitter), Physical Block Reads, Temp Disk Writes, Hit Ratio (ascending).

## 4. Replication Slots and WAL

```sql
SELECT slot_name, slot_type, database, active, wal_status, safe_wal_size,
       pg_wal_lsn_diff(pg_current_wal_lsn(), restart_lsn) AS retained_wal_bytes
FROM pg_replication_slots;

SELECT application_name, client_addr, state, sync_state,
       pg_wal_lsn_diff(sent_lsn, replay_lsn) AS replay_lag_bytes,
       write_lag, flush_lag, replay_lag
FROM pg_stat_replication;
```

- On standbys, `pg_current_wal_lsn()` raises an error; use `pg_last_wal_receive_lsn()` instead.
- Alerts: `active = false` and `retained_wal_bytes > 1 GB` → pinned red alert; `wal_status = 'lost'` → slot invalidated; `'unreserved'` → at risk of invalidation.
- Action: generate `pg_drop_replication_slot` statement (destructive, requires typing slot name to confirm).

## 5. Index Governance and Partition Tree

- Invalid indexes: `SELECT indexrelid::regclass FROM pg_index WHERE NOT indisvalid` → `REINDEX INDEX CONCURRENTLY` or `DROP INDEX CONCURRENTLY`.
- Zero-scan indexes: `pg_stat_user_indexes.idx_scan = 0`, excluding primary keys, unique constraints, and indexes backing foreign keys. Display two caveats above results: stats reset age (`pg_stat_database.stats_reset`) should exceed 7 days; `idx_scan` tracks only the local node and the index may be in use on standbys.
- Redundant indexes: same table, `indkey` is a prefix of another index, matching operator classes and collations, and identical predicates and expressions.
- Creating indexes on partitioned tables: `CREATE INDEX CONCURRENTLY` is not supported on a partitioned parent table. The plan generator emits a three-step workflow: `CREATE INDEX … ON ONLY <parent>` (parent index starts invalid) → `CREATE INDEX CONCURRENTLY` on each partition → `ALTER INDEX <parent_idx> ATTACH PARTITION <part_idx>`; once all partitions are attached, the parent index automatically becomes valid.
- Partition tree: `SELECT relid, parentrelid, isleaf, level FROM pg_partition_tree('<parent>')`, bounds via `pg_get_expr(c.relpartbound, c.oid)`, strategy via `pg_partitioned_table.partstrat`. `ATTACH` / `DETACH … CONCURRENTLY` cannot run inside a transaction block, and `CONCURRENTLY` is disallowed when a default partition exists; the plan generator splits steps out of the transaction and enforces both checks.

## 6. Lock Blocking Tree

- **Collection**:

```sql
SELECT a.pid, a.usename, a.application_name, a.state, a.wait_event_type, a.wait_event,
       now() - a.xact_start AS xact_dur, now() - a.state_change AS state_dur,
       left(a.query, 300) AS query, pg_blocking_pids(a.pid) AS blocked_by
FROM pg_stat_activity a
WHERE a.wait_event_type = 'Lock' OR a.pid IN (
  SELECT unnest(pg_blocking_pids(pid)) FROM pg_stat_activity WHERE wait_event_type = 'Lock');
```

  Then query `pg_locks` (`granted = false`) to retrieve the requested lock mode and target object for each waiter.
- **Processing Logic**: `pg_blocking_pids` returns both processes holding conflicting locks and processes ahead in the lock queue requesting conflicting locks, so cascading waits caused by queued DDL naturally form a tree. Because `pg_blocking_pids` carries overhead, invoke it only for sessions with `wait_event_type = 'Lock'`.
- **Output**: Root-cause session (state, transaction duration, held locks, latest query) + downstream tree; collapse downstream nodes beyond 5.
- **Actions**: `pg_cancel_backend(pid)` (cancel query), `pg_terminate_backend(pid)` (disconnect, requires double confirmation); canceling another user's session requires the `pg_signal_backend` role.

## 7. Parameters and Security

- Parameters: `name, setting, unit, context, source, sourcefile, sourceline, pending_restart` from `pg_settings`. Reading `sourcefile` requires superuser or `pg_read_all_settings`. Edits generate `ALTER SYSTEM SET …;` + `SELECT pg_reload_conf();`, flagging `context = 'postmaster'` parameters as "Restart required".
- Security: role attributes from `pg_roles`, role inheritance from `pg_auth_members`; table privileges via `aclexplode(relacl)`; default privileges via `pg_default_acl`; RLS policies via `pg_policies`; client auth rules via `pg_hba_file_rules` (highlight `trust`). See [20-cross-engine.md](./20-cross-engine.md#4-privilege-audit) for risk rules.
