# 20 · Cross-Engine Modules

## 1. Intra-Group Shard Schema Drift Audit

TableFold's core differentiator: pinpointing the few structurally inconsistent shards among tens of thousands of homogeneous sharded tables.

- **Entry**: Object Inspector → "Shard Drift Audit" tab (logical table group); Ctrl+P command "Audit Current Table Group".
- **Principle**: Fingerprints are computed on the server, returning only "table name + fingerprint" to the client; full schema definitions are fetched only for anomalous shards.

### 1.1 Fingerprint Collection

MySQL (500 tables per batch via `IN` list; session first executes `SET SESSION group_concat_max_len = 1048576`):

```sql
SELECT c.TABLE_NAME,
       MD5(GROUP_CONCAT(CONCAT_WS(':', c.COLUMN_NAME, c.COLUMN_TYPE, c.IS_NULLABLE,
                                  IFNULL(c.COLUMN_DEFAULT, '∅'), IFNULL(c.COLLATION_NAME, '∅'), c.EXTRA)
                        ORDER BY c.ORDINAL_POSITION SEPARATOR '|')) AS col_fp
FROM information_schema.COLUMNS c
WHERE c.TABLE_SCHEMA = ? AND c.TABLE_NAME IN (…)
GROUP BY c.TABLE_NAME;

SELECT s.TABLE_NAME,
       MD5(GROUP_CONCAT(CONCAT_WS(':', REPLACE(s.INDEX_NAME, s.TABLE_NAME, '_T_'), s.NON_UNIQUE,
                                  s.SEQ_IN_INDEX, s.COLUMN_NAME, IFNULL(s.SUB_PART, ''))
                        ORDER BY s.INDEX_NAME, s.SEQ_IN_INDEX SEPARATOR '|')) AS idx_fp
FROM information_schema.STATISTICS s
WHERE s.TABLE_SCHEMA = ? AND s.TABLE_NAME IN (…)
GROUP BY s.TABLE_NAME;
```

PostgreSQL:

```sql
SELECT c.relname,
       md5(string_agg(a.attname || ':' || format_type(a.atttypid, a.atttypmod) || ':' || a.attnotnull
                      || ':' || coalesce(pg_get_expr(d.adbin, d.adrelid), '∅') || ':' || coalesce(co.collname, '∅'),
                      '|' ORDER BY a.attnum)) AS col_fp
FROM pg_class c
JOIN pg_namespace n ON n.oid = c.relnamespace
JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped
LEFT JOIN pg_attrdef d ON d.adrelid = c.oid AND d.adnum = a.attnum
LEFT JOIN pg_collation co ON co.oid = a.attcollation AND a.attcollation <> 0
WHERE n.nspname = $1 AND c.relname = ANY($2)
GROUP BY c.relname;

-- Indexes: replace the table name inside index definitions (including within index names) with a placeholder before computing the fingerprint; otherwise every shard will differ
SELECT tablename, md5(string_agg(replace(indexdef, tablename, '_T_'), '|' ORDER BY replace(indexname, tablename, '_T_')))
FROM pg_indexes WHERE schemaname = $1 AND tablename = ANY($2) GROUP BY tablename;
```

SQLite: run `PRAGMA table_xinfo` and `PRAGMA index_list` + `index_info` per table, then compute fingerprints in Go (local file, zero network overhead).

MongoDB (date-bucketed collections matching rule-pack `collections:` entries such as `app_logs: ~_{ts:yyyyMMdd}`): compare `listIndexes` keys/options and `options.validator`, replacing the collection name with `_T_` in Go before computing the fingerprint.

Note: Index names frequently embed the table name (`idx_orders_012_user`), so direct comparison would make every shard differ. The two queries above replace the physical table name with the `_T_` placeholder on the server before computing fingerprints; SQLite and MongoDB perform the same replacement in Go.

### 1.2 Comparison

1. Fetch fingerprints in batches at concurrency 4 (configurable 1–16); Job progress = completed batches / total batches.
2. Cluster tables by `(col_fp, idx_fp)`.
3. Baseline: defaults to the cluster containing the representative table; switchable to "Majority" (the cluster with the most members) — useful when the representative table itself happens to be anomalous.
4. For non-baseline clusters, fetch full schemas (columns and indexes) for only one sample table per cluster and compare item-by-item against the baseline to derive drift types: missing column, extra column, column type / default / collation mismatch, missing index, extra index, and index column mismatch.
5. Apply the same diff to all other tables in the same cluster.

### 1.3 Output & Remediation

- Output: baseline fingerprint, consistent count / total count, and anomalous shards table (shard, drift type, details). Results are cached locally in `shard_audit_runs` and can be compared against the previous audit run.
- Remediation: select anomalous shards → `ShardAuditFixPlan` → one remedial DDL statement per table (MySQL appends `ALGORITHM=INPLACE, LOCK=NONE` and passes through online DDL preflight checks; PG creates indexes with `CONCURRENTLY`). Only missing items are generated; **extra items are reported only and never dropped automatically**.

## 2. Cross-Environment Schema Diff

- **Entry**: ActivityRail "Schema & Drift" → New Comparison; choose source connection (e.g., STAGING), target connection (e.g., PROD), and scope (database / schema / table group).
- **Processing Logic**:
  1. Fetch object inventories and definitions from both sides and normalize into a unified model: columns (name, type, nullability, default, collation), indexes, constraints, partitions, view definitions, and function signatures with body hashes.
  2. Pair objects by name; pair logical table groups by group name, comparing only the representative table plus drift audit results within each group.
  3. Noise reduction during normalization: MySQL `int(11)` and `int`, or PG `character varying` and `varchar`, are treated as equivalent; current `AUTO_INCREMENT` values and table comments (optional) are ignored.
  4. Diff classification: added / removed / modified, with forward and rollback DDL provided for each item.
  5. DDL ordering: drop dependents first (views, foreign keys) → alter tables → create indexes → recreate dependents; PG generates a transactional script, with `CONCURRENTLY` steps isolated separately.
- **Output**: side-by-side Diff + checkable diff list + forward / rollback `ChangePlan`.
- **Guardrail**: when the target is PROD, destructive diffs (dropping columns or dropping tables) are unchecked by default.

## 3. Instance Settings Comparison

| Engine | Source | Normalization |
| :--- | :--- | :--- |
| MySQL | `performance_schema.global_variables` + `variables_info` (`VARIABLE_SOURCE`, whether dynamic) | `ON/OFF` treated as equivalent to `1/0` |
| PostgreSQL | `pg_settings` | Converted to bytes or milliseconds using `unit` before comparison (`shared_buffers` has `unit = 8kB`) |
| SQLite | PRAGMA list | — |
| MongoDB | `getParameter: "*"` + `getCmdLineOpts` | — |

- Ignored by default: MySQL `server_id`, `server_uuid`, `hostname`, `port`, `datadir`, `pid_file`, `gtid_executed`; PG `data_directory`, `hba_file`, `config_file`, `port`, `cluster_name`. The ignore list is editable.
- When "Show Differences Only" is enabled, only differing entries are listed; each entry displays whether it can be modified online (MySQL dynamic variable, PG `context`).

## 4. Privilege Audit

Read-only audit aggregated by engine into a unified matrix: rows = accounts / roles, columns = scope (global / database / table) × privilege category (read / write / DDL / admin). Risk rules:

| Engine | Rule | Severity |
| :--- | :--- | :--- |
| MySQL | `host = '%'` with global write or `ALL PRIVILEGES` | High |
| MySQL | Non-DBA account with `SUPER`, `GRANT OPTION`, or `CONNECTION_ADMIN` | Medium |
| MySQL | Authentication plugin is `mysql_native_password` (disabled by default in 8.4, removed in 9.0) | Medium |
| MySQL | Empty `authentication_string` | High |
| PostgreSQL | Superuser count > 2 | Medium |
| PostgreSQL | `trust` entry present in `pg_hba_file_rules` | High |
| PostgreSQL | `CREATE` granted to `PUBLIC` on `public` schema (default prior to PG 15) | Medium |
| PostgreSQL | Login role with `BYPASSRLS` | Medium |
| MongoDB | Non-admin account holding `root` / `userAdminAnyDatabase` / `dbAdminAnyDatabase` | High |
| MongoDB | Account supporting only `SCRAM-SHA-1` | Low |

Output: matrix + risk findings list (click to jump to the corresponding account); export CSV for security team review.
