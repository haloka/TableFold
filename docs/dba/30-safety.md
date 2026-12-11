# 30 · Safety Guardrails & Auditing

The more capable the tool becomes, the more front-loaded its guardrails must be: every action carries a risk level, the risk level combined with the connection environment determines the confirmation workflow, and all writes are recorded in a local audit log.

## 1. Action Risk Classification

| Level | Examples | DEV / LOCAL | STAGING | PROD |
| :--- | :--- | :--- | :--- | :--- |
| Read-only | Browsing, estimated EXPLAIN, viewing stats, drift audits | Execute directly | Execute directly | Execute directly |
| Low-risk write | `ANALYZE`, refresh materialized view, hide index, single-row PK update, `wal_checkpoint(PASSIVE)` | Execute directly | Single-click confirm | Show plan + single-click confirm |
| High-risk write | Multi-row UPDATE / DELETE, DDL, GRANT / REVOKE, alter settings, KILL / killOp, persistent PRAGMA, `collMod` | Single-click confirm | Show plan + confirm | Show plan + type connection name (existing mechanism) |
| Destructive | `DROP`, `TRUNCATE`, `DROP PARTITION`, drop replication slot, drop user, `VACUUM FULL`, overwrite restore | Show plan + confirm | Type object name | Type connection name + object name |

Special rules:

- UPDATE / DELETE without a top-level `WHERE`, `updateMany` / `deleteMany` with an empty filter, and Redis `KEYS *` / `FLUSHDB` / `FLUSHALL` / `SHUTDOWN`: rejected outright on PROD with no confirmation bypass.
- `EXPLAIN ANALYZE` actually executes the statement, so it is governed by the underlying statement's risk level.
- Batch DDL on a shard group: inherits the single-table risk level, while the confirmation dialog displays the affected table count.

## 2. Pre-Execution Preflight Checks

| Preflight Check | Implementation | Failure Handling |
| :--- | :--- | :--- |
| Affected rows | `SELECT count(*)` with the same `WHERE`, 5 s timeout; Mongo `countDocuments` | Displays "Unknown" on timeout; does not block |
| Lock holders | MySQL `metadata_locks` and long-running transactions; PG `pg_locks` and long-running transactions on target table | When holders exist, warns "DDL will queue and block subsequent queries" |
| Lock timeout injection | MySQL `SET SESSION lock_wait_timeout = 5`; PG `SET lock_timeout = '5s'` | Fails immediately if lock cannot be acquired instead of queuing |
| Table size | Single-table size query | Triggers online DDL interception (see 10 §4) |
| Replication impact | Large batch writes or DDL on a primary | Displays current replication lag as an advisory notice |

## 3. Engine Implementations of Read-Only Mode

| Engine | Session Layer | TableFold Layer |
| :--- | :--- | :--- |
| MySQL | `SET SESSION TRANSACTION READ ONLY` (existing) | Guard blocks writes and DDL (existing) |
| PostgreSQL | `SET SESSION CHARACTERISTICS AS TRANSACTION READ ONLY` (existing) | Same as above |
| SQLite | DSN `mode=ro` (or `immutable=1`) | Same as above |
| MongoDB | No session-level read-only switch | Command allowlist (see 13 §2.1) + default read from secondary; using a read-only role account is recommended |
| Redis | `READONLY` on Sentinel/Cluster replicas | Read-only command allowlist (`@read`, `EVAL_RO`, `FCALL_RO`, read-only module cmds) + blocks `SUBSCRIBE`/`MONITOR`/`BLOCK 0` |

## 4. Default Statement Timeouts

| Engine | Read-Only Connection | Read-Write Connection |
| :--- | :--- | :--- |
| MySQL | `SET SESSION max_execution_time = 30000` (applies to SELECT only) | Unset; rely on cancel button |
| PostgreSQL | `SET statement_timeout = '30s'` | Unset |
| SQLite | Cancel button (interrupt) | Same as left |
| MongoDB | `maxTimeMS: 10000` | `maxTimeMS: 30000` |
| Redis | Context timeout 10 s (`maxBlockingMs: 5000`) | Context timeout 30 s (`BLOCK 0` disallowed) |

Overridable per tab.

## 5. Audit Log

Local SQLite table:

```sql
CREATE TABLE audit_log (
  id            INTEGER PRIMARY KEY,
  at            DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
  os_user       TEXT NOT NULL,
  connection_id TEXT NOT NULL,
  env           TEXT NOT NULL,
  action        TEXT NOT NULL,      -- exec / applyPlan / kill / setPragma / checkpoint / ...
  risk          TEXT NOT NULL,      -- read / low / high / destructive
  statement     TEXT NOT NULL,      -- redacted
  stmt_hash     TEXT NOT NULL,
  affected      INTEGER,
  result        TEXT NOT NULL,      -- ok / error / cancelled / rejected
  error         TEXT,
  duration_ms   INTEGER
);
```

- Read-only statements are not logged by default (can be enabled in settings); all low-risk writes and above are logged, including rejected attempts.
- Redaction: passwords in `CREATE USER … IDENTIFIED BY`, `ALTER USER … IDENTIFIED BY`, `ALTER ROLE … PASSWORD`, Mongo `createUser` / `updateUser` `pwd` fields, and Redis `AUTH` / `ACL SETUSER ... ><pwd>` / `CONFIG SET requirepass|masterauth` / `MIGRATE ... AUTH` / `redis://` URIs are always replaced with `***`; query history and audit logs share the same redaction function.
- Export: export CSV / JSONL by time range.
- In headless mode, audit logs are written on the server side and record the client IP address that initiated each request.

## 6. Credentials

- Continues to use the existing OS keychain / Argon2id + AES-256-GCM encrypted store.
- Passwords in MongoDB connection strings are extracted on save and stored in the keychain, leaving only `<password>` placeholder in config.
- External tool commands (`gh-ost`, `pt-osc`, `mongodump`, etc.) always use `--ask-pass` or environment variable placeholders so plaintext passwords never appear in command text.
- Headless / Web mode: external tool commands are generated only and never executed, preventing Web mode from becoming a remote command execution vector; SQLite file paths are restricted to allowlisted directories.
