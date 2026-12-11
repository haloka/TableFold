# 10 · MySQL / MariaDB

## 0. Version Thresholds

| Feature | Minimum Version | Fallback Below Threshold |
| :--- | :--- | :--- |
| `performance_schema.data_locks` / `data_lock_waits` | MySQL 8.0 | Use `information_schema.INNODB_LOCK_WAITS` on 5.7; use `information_schema.INNODB_LOCK_WAITS` on MariaDB |
| `EXPLAIN ANALYZE` | 8.0.18 | Estimated plan only |
| `SHOW REPLICA STATUS`, `Source_*` column names | 8.0.22 | `SHOW SLAVE STATUS`, with `Master_*` columns mapped to unified names |
| `QUERY_SAMPLE_TEXT` (sample SQL for digest) | 8.0.3 | Only normalized text with `?`; user must fill parameters before EXPLAIN |
| `ALGORITHM=INSTANT` add column (trailing) | 8.0.12 | — |
| `ALGORITHM=INSTANT` add column at any position, drop column | 8.0.29 | Predicted as INPLACE / COPY |
| `INNODB_TABLES.TOTAL_ROW_VERSIONS` | 8.0.29 | — |
| `VECTOR` type | 9.0 | — |

MariaDB is treated as an independent flavor: `performance_schema` is disabled by default (the capability manifest provides instructions to enable it), execution plans use `ANALYZE FORMAT=JSON`, `data_locks` does not exist, and sequences and system-versioned tables are supported.

## 1. InnoDB Status Panel

- **Purpose**: Transform the long text output of `SHOW ENGINE INNODB STATUS` into readable metric cards and a deadlock graph.
- **Entry Points**: Capacity v2 → InnoDB subpage; Session War Room → "Latest Deadlock" tab.
- **Collection**:
  - The `Status` column of `SHOW ENGINE INNODB STATUS` (requires `PROCESS` privilege).
  - Two samples of `SHOW GLOBAL STATUS` (interval = refresh cycle): `Innodb_buffer_pool_read_requests`, `Innodb_buffer_pool_reads`, `Innodb_buffer_pool_pages_dirty`, `Innodb_buffer_pool_pages_total`, `Innodb_row_lock_waits`, `Innodb_row_lock_time`.
- **Processing Logic**:
  - Split status text by section headers formatted as `------------\nTRANSACTIONS\n------------`. Required sections: `LATEST DETECTED DEADLOCK`, `TRANSACTIONS`, `LOG`, `BUFFER POOL AND MEMORY`.
  - History list length: `History list length (\d+)` from the `TRANSACTIONS` section.
  - Checkpoint age: `Log sequence number` minus `Last checkpoint at` in the `LOG` section; compare against `innodb_redo_log_capacity` (8.0.30+, previously `innodb_log_file_size × innodb_log_files_in_group`) to compute the watermark percentage.
  - Buffer pool hit ratio = 1 − Δ`reads` / Δ`read_requests` (interval delta, more meaningful than cumulative values in the text output); dirty page ratio = `pages_dirty / pages_total`.
- **Output**: 4 metric cards (Hit Ratio, Dirty Page Ratio, History List Length, Checkpoint Watermark) + Deadlock Replay.
- **Guardrails & Degradation**: Without the `PROCESS` privilege, display only `GLOBAL STATUS` metrics and gray out the Deadlock tab. History list length defaults to yellow above 1,000,000 and red above 5,000,000.

### 1.1 Deadlock Parsing

`LATEST DETECTED DEADLOCK` section structure (8.0.18+ includes `HOLDS THE LOCK(S)`):

```text
2026-12-08 09:41:12 0x7f…
*** (1) TRANSACTION:
TRANSACTION 421337, ACTIVE 3 sec starting index read
mysql tables in use 1, locked 1
LOCK WAIT 3 lock struct(s), heap size 1128, 2 row lock(s)
MySQL thread id 1842, OS thread handle …, query id 99 198.51.100.21 app_billing updating
UPDATE orders_012 SET status = 'PAID' WHERE id = 10086
*** (1) HOLDS THE LOCK(S):
RECORD LOCKS space id 58 page no 4 n bits 80 index PRIMARY of table `app`.`orders_012` trx id 421337 lock_mode X locks rec but not gap
*** (1) WAITING FOR THIS LOCK TO BE GRANTED:
RECORD LOCKS … index idx_user of table `app`.`orders_012` … lock_mode X waiting
*** (2) TRANSACTION:
…
*** WE ROLL BACK TRANSACTION (2)
```

Parsed line by line via a state machine into:

```go
type DeadlockReport struct {
    At      time.Time
    Txns    []DeadlockTxn // Usually 2
    Victim  int           // Index of the rolled-back transaction
}
type DeadlockTxn struct {
    TrxID, ThreadID, Host, User, SQL string
    ActiveSec int
    Holds []LockDesc
    Waits *LockDesc
}
type LockDesc struct{ Table, Index string; Mode []string } // Mode: X / S / GAP / REC_NOT_GAP / INSERT_INTENTION
```

Lock mode text mapping: `lock_mode X locks rec but not gap` → `X, REC_NOT_GAP`; `lock_mode X locks gap before rec` → `X, GAP`; `lock_mode X` (no suffix) → `X` (next-key); `… insert intention` → append `INSERT_INTENTION`; `lock mode S` → `S`.

UI: Two-column timeline with one transaction on the left and one on the right, drawing crossing arrows for "Holds → Waiting For", with the rolled-back victim highlighted in red. Retaining only the latest deadlock is a MySQL limitation; the page prompts users to enable `innodb_print_all_deadlocks` to log all deadlocks to the error log.

## 2. Row Locks, Gap Locks, and MDL

- **Purpose**: Distinguish between InnoDB row locks and metadata locks (MDL), and identify the root cause of blocking chains.
- **Collection** (8.0):

```sql
-- Row lock waits
SELECT w.REQUESTING_ENGINE_TRANSACTION_ID AS waiting_trx,
       w.BLOCKING_ENGINE_TRANSACTION_ID   AS blocking_trx,
       rt.PROCESSLIST_ID AS waiting_pid, bt.PROCESSLIST_ID AS blocking_pid,
       rl.OBJECT_SCHEMA, rl.OBJECT_NAME, rl.INDEX_NAME,
       rl.LOCK_MODE AS waiting_mode, bl.LOCK_MODE AS blocking_mode, bl.LOCK_DATA
FROM performance_schema.data_lock_waits w
JOIN performance_schema.data_locks rl ON rl.ENGINE_LOCK_ID = w.REQUESTING_ENGINE_LOCK_ID
JOIN performance_schema.data_locks bl ON bl.ENGINE_LOCK_ID = w.BLOCKING_ENGINE_LOCK_ID
JOIN performance_schema.threads rt ON rt.THREAD_ID = w.REQUESTING_THREAD_ID
JOIN performance_schema.threads bt ON bt.THREAD_ID = w.BLOCKING_THREAD_ID;

-- MDL (sys schema pre-computes wait pairs)
SELECT object_schema, object_name, waiting_pid, waiting_lock_type, waiting_query,
       blocking_pid, blocking_lock_type, waiting_query_secs
FROM sys.schema_table_lock_waits;
```

- **Processing Logic**: Edge = `waiting_pid → blocking_pid` (row locks and MDL combined, with lock type labeled on the edge). Root cause = a session that is not waiting on anything itself, but is blocking others; group by root cause, and collapse downstream waiters beyond 5 into "N more sessions queued". Typical MDL cascade: a long-running transaction holds `SHARED_READ` → DDL waits for `EXCLUSIVE` → all subsequent SELECTs queue behind the DDL.
- **Output**: Lock blocking dependency tree (Session War Room).
- **Degradation**: Without `performance_schema` read privileges → list waiters using `information_schema.PROCESSLIST` where `State = 'Waiting for table metadata lock'` without drawing edges; on 5.7, use `information_schema.INNODB_LOCK_WAITS`.

## 3. Top SQL (Statement Digest)

- **Collection**:

```sql
SELECT SCHEMA_NAME, DIGEST, DIGEST_TEXT, QUERY_SAMPLE_TEXT, COUNT_STAR,
       SUM_TIMER_WAIT, SUM_ROWS_EXAMINED, SUM_ROWS_SENT,
       SUM_CREATED_TMP_DISK_TABLES, SUM_SELECT_SCAN, SUM_NO_INDEX_USED, FIRST_SEEN, LAST_SEEN
FROM performance_schema.events_statements_summary_by_digest
WHERE SCHEMA_NAME IS NOT NULL;
```

- **Processing Logic**:
  - Interval mode: compute deltas between two samples keyed by `(SCHEMA_NAME, DIGEST)`; if a row's `COUNT_STAR` decreases or `FIRST_SEEN` changes, treat the digest table as reset and use the second sample directly.
  - Timer units are picoseconds: milliseconds = value / 1e9. Average latency = Δ`SUM_TIMER_WAIT` / Δ`COUNT_STAR`.
  - Scan amplification ratio = Δ`SUM_ROWS_EXAMINED` / max(Δ`SUM_ROWS_SENT`, 1).
  - Sort dimensions: Total Time / Avg Time / Scan Amplification / Disk Temp Tables / Full Table Scans.
  - Merge by logical table group (enabled by default): digests do not normalize table names, so 128 shards produce 128 nearly identical summaries. Apply folding rules to replace physical table names in `DIGEST_TEXT` with the group name (`orders_094` → `@orders_*`) and re-aggregate by the rewritten text, labeling rows with "N merged"; expanding reveals per-shard breakdowns to spot queries that degrade only on specific shards.
- **Send to EXPLAIN**: Prefer `QUERY_SAMPLE_TEXT` (with real parameter values); if truncated (length reaches `performance_schema_max_sql_text_length`) or missing, open the editor for the user to fill in `?` placeholders.
- **Guardrails**: When `Performance_schema_digest_lost > 0`, warn that the digest summary table is full (`performance_schema_digests_size`) and some statements were not recorded.

## 4. Online DDL Pre-check

- **Purpose**: Predict whether an `ALTER TABLE` will use INSTANT / INPLACE / COPY before execution, and block COPY on gigabyte-scale tables.
- **Entry Points**: Automatically triggered before executing `ALTER TABLE` in the editor; shard drift inspection remediation DDL; Table Designer (Phase 9).
- **Processing Logic**:
  1. Lightweight parsing of `ALTER TABLE` clause list (split clauses on top-level commas and identify action verbs without pulling in a full SQL parser).
  2. Look up each clause in the rule table; the overall algorithm is the worst-case across all clauses:

| Clause | Prediction | Notes |
| :--- | :--- | :--- |
| `ADD COLUMN` (trailing, 8.0.12+; any position, 8.0.29+) | INSTANT | Degrades to INPLACE rebuild when the row version limit of 64 is reached; determined by reading `INNODB_TABLES.TOTAL_ROW_VERSIONS` |
| `DROP COLUMN` (8.0.29+) | INSTANT | Same as above |
| `ADD INDEX` / `DROP INDEX` / `RENAME INDEX` | INPLACE, LOCK=NONE | |
| Extend `VARCHAR` without changing length byte count | INPLACE | Crossing the 255-byte boundary → COPY |
| Change default value, rename column | INSTANT | |
| Change primary key | INPLACE (table rebuild) | Duration scales proportionally with table size |
| Change column type, change charset, `CONVERT TO CHARACTER SET` | COPY | Rewrites entire table, blocks writes |
| `ADD FULLTEXT` / `ADD SPATIAL INDEX` | INPLACE, LOCK=SHARED | Blocks writes |

  3. Size check: `SELECT DATA_LENGTH + INDEX_LENGTH FROM information_schema.TABLES WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ?` (single-table lookup, permitted).
  4. Explicitly append `ALGORITHM=… , LOCK=…` when generating statements so the server errors out rather than silently degrading if the predicted algorithm is unsupported.
- **Blocking**: Predicted COPY with table size > 1 GB → hard-block on PROD, warn on other environments, and generate alternative commands (always use `--ask-pass`, never embed passwords in commands):

```bash
gh-ost --host=<host> --port=<port> --user=<user> --ask-pass \
  --database=<db> --table=<table> --alter="<clause>" \
  --chunk-size=1000 --max-load=Threads_running=25 --critical-load=Threads_running=1000 \
  --exact-rowcount --concurrent-rowcount --cut-over=default --verbose --execute

pt-online-schema-change --alter "<clause>" D=<db>,t=<table>,h=<host>,P=<port>,u=<user> --ask-pass --execute
```

  gh-ost requires `binlog_format=ROW` and a primary key or non-null unique key; if pre-checks fail, offer only pt-osc.

## 5. Partition Manager

- **Collection**:

```sql
SELECT PARTITION_NAME, PARTITION_ORDINAL_POSITION, PARTITION_METHOD, PARTITION_EXPRESSION,
       PARTITION_DESCRIPTION, TABLE_ROWS, DATA_LENGTH + INDEX_LENGTH AS bytes
FROM information_schema.PARTITIONS
WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ? ORDER BY PARTITION_ORDINAL_POSITION;
```

- **Processing Logic**:
  - RANGE partitions: infer interval from differences between adjacent `PARTITION_DESCRIPTION` values (`TO_DAYS()` diff of 1 → daily, ~30 → monthly; `UNIX_TIMESTAMP()` diff of 86400 → daily).
  - `MAXVALUE` catch-all partition row count > 0 → red alert: "Data has landed in the catch-all partition; extending partitions requires REORGANIZE".
  - Extend N future periods: if a `MAXVALUE` partition exists, generate `ALTER TABLE t REORGANIZE PARTITION pmax INTO (PARTITION p20261209 VALUES LESS THAN (…), …, PARTITION pmax VALUES LESS THAN MAXVALUE)`; otherwise generate `ADD PARTITION`.
  - Retention cleanup: generate `DROP PARTITION` (destructive) or `TRUNCATE PARTITION` based on retention policy.
- **Output**: Partition size bars + boundary values + generated `ChangePlan`.

## 6. Replication and GTID

- **Collection**: `SHOW REPLICA STATUS`; `SELECT * FROM performance_schema.replication_applier_status_by_worker`; Group Replication via `performance_schema.replication_group_members`.
- **Processing Logic**:
  - Field name unification: map `Source_*` / `Master_*` and `Replica_*` / `Slave_*` to a single unified struct.
  - Offload GTID set difference to the server: `SELECT GTID_SUBTRACT(?, ?)` (parameters: `Retrieved_Gtid_Set` and `Executed_Gtid_Set`); a non-empty result indicates transactions that are "retrieved but not yet applied".
  - Parallel replication: list each worker's `APPLYING_TRANSACTION`, `LAST_ERROR_NUMBER`, and `LAST_ERROR_MESSAGE`.
- **Output**: Replication status card + worker table + error details; when `Seconds_Behind_Source` is NULL, display "Replication thread not running" instead of 0.
- **Guardrails**: Expose only `STOP / START REPLICA` and "GTID empty-transaction skip" script generation; do not perform primary failover.
