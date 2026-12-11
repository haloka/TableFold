# 12 · SQLite

Dependency: existing `modernc.org/sqlite v1.64.0`, bundling SQLite 3.54.1. Verified on 2026-12-08 via `PRAGMA compile_options`: `ENABLE_DBSTAT_VTAB`, `ENABLE_FTS5`, `ENABLE_RTREE`, `ENABLE_GEOPOLY`, `ENABLE_SESSION`, `ENABLE_STAT4`, and `ENABLE_MATH_FUNCTIONS` are enabled, with `MAX_ATTACHED=10`. JSON functions are built-in since 3.38.

## 1. Open Modes and Mounting

- **DSN** (modernc supports `_pragma=` parameters):
  - Read-only snapshot: `file:/data/app.db?mode=ro&immutable=1`
  - Read-only: `file:/data/app.db?mode=ro&_pragma=busy_timeout(5000)`
  - Read-write: `file:/data/app.db?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)`
- **Pre-open check for immutable snapshots**: Run `os.Stat` on `<file>-wal` before opening. If it exists and is non-empty, the snapshot contains transactions not yet checkpointed into the main database file, which may be invisible in immutable mode. Show a prompt offering two options:
  1. Copy `.db` and `.db-wal` to a temporary directory and open the copy with `mode=ro` (non-immutable);
  2. Proceed in immutable mode anyway (UI displays a warning badge: "WAL data may be missing").

  Empirical verification (2026-12-08, `modernc.org/sqlite v1.64.0` / SQLite 3.54.1, `TestSQLiteUnmergedWALAndCopyTempRO`): when an 8,272-byte uncheckpointed `-wal` exists, opening directly with `immutable=1` ignores `-wal` completely (only 1 row visible from the main file); selecting "Copy to temp directory and open with `mode=ro`" makes the unmerged `-wal` transactions visible (2 rows total) without modifying the original files.
- **ATTACH**: `ATTACH DATABASE 'file:/data/archive.db?mode=ro' AS archive`. Attachments are per-connection, so replay the attached database list on every new connection using modernc's connection hook; limit 10 attached databases.
- **Headless mode**: File paths must fall within server-configured allowlisted directories to prevent arbitrary file reads.
- **PROD files**: SQLite connections tagged as PROD open read-only by default.

## 2. Catalog

- Run `PRAGMA <schema>.table_list` (3.37+) for each mounted database: returns `schema, name, type, ncol, wr, strict`, where `type` is `table / view / virtual / shadow`.
- Nest `shadow` tables directly under their owning virtual table (no longer guessing by name suffix); parse the virtual table module name from `USING fts5(` / `USING rtree(` in `sqlite_schema.sql`.
- Badges: `WITHOUT ROWID` (`wr = 1`), `STRICT` (`strict = 1`), `FTS5`, `R*Tree`.
- Indexes and triggers: `SELECT type, name, tbl_name, sql FROM <schema>.sqlite_schema WHERE type IN ('index', 'trigger')`.

## 3. File and WAL Panel

- **Collection**: `os.Stat` on main file, `-wal`, and `-shm`; `PRAGMA page_size`, `page_count`, `freelist_count`, `journal_mode`, `auto_vacuum`.
- **Output**: Four cards—Main file size, `-wal` size (with "Checkpoint" button), `page_size × page_count`, and Free page ratio (with "VACUUM INTO Backup" button).
- **Checkpoint**: `PRAGMA wal_checkpoint(PASSIVE | FULL | RESTART | TRUNCATE)`, returning `(busy, log, checkpointed)` displayed verbatim. `PASSIVE` is non-blocking; the other modes wait for readers and may block writers, requiring confirmation on PROD. `busy = 1` indicates an active reader blocked full checkpointing.
- **VACUUM INTO**: `VACUUM INTO '<target_path>'`, where the target file must not already exist; requires only a read transaction on the source database. Automatically runs `PRAGMA quick_check` on the output artifact upon completion. Runs as a long-running job (cannot report percentage progress; shows elapsed time and a Cancel button).

## 4. `dbstat` Page-Level Analysis

- **Collection**: Aggregate mode (one row per B-tree):

```sql
SELECT name, ncell, payload, unused, mx_payload, pgsize
FROM dbstat('main', 1);          -- Aggregate mode: one row per B-tree, pagetype is NULL
```

  Both the queries above and the `shadow` type in `PRAGMA table_list` have been verified on the bundled SQLite 3.54.1.

  To inspect leaf, interior, and overflow pages separately, use non-aggregate mode and group explicitly:

```sql
SELECT name, pagetype, count(*) AS pages, sum(payload) AS payload, sum(unused) AS unused
FROM dbstat WHERE schema = 'main' GROUP BY name, pagetype;
```

- **Processing Logic**: Fill ratio = (pages × page_size − unused) / (pages × page_size); overflow page ratio = overflow pages / total pages; highlight values > 20% and call out tables with large blobs/columns.
- **Guardrails**: `dbstat` reads every page; for files > 1 GB, prompt for confirmation and run as a cancellable long-running job (query interrupt).

## 5. PRAGMA Console

| PRAGMA | Scope | Modification Rules |
| :--- | :--- | :--- |
| `journal_mode` | Persistent (WAL) | Switching requires no other active connections; report lock contention on failure |
| `synchronous` | Connection | Display durability semantics for OFF / NORMAL / FULL / EXTRA |
| `foreign_keys` | Connection | Cannot be changed inside a transaction; ON by default on TableFold connections |
| `busy_timeout` | Connection | Default 5000 ms |
| `mmap_size` / `cache_size` / `temp_store` | Connection | Affects only the current connection |
| `page_size` / `auto_vacuum` | Persistent | Takes effect after VACUUM; plan automatically appends a VACUUM step |
| `user_version` / `application_id` | Persistent | Displayed as "Schema Version" in connection info |

All modifications produce a `ChangePlan`; persistent PRAGMAs are flagged as high risk.

## 6. One-Click Health Check

| Check | Statement | Result Handling |
| :--- | :--- | :--- |
| Quick check | `PRAGMA quick_check(100)` | `ok` or up to 100 errors |
| Integrity check | `PRAGMA integrity_check(100)` | Also verifies index-to-table consistency; takes longer |
| Foreign key orphans | `PRAGMA foreign_key_check` | Returns `(table, rowid, parent, fkid)` |

Jump to foreign key violation: when a rowid exists, open `SELECT * FROM "<table>" WHERE rowid = ?`; for `WITHOUT ROWID` tables where rowid is NULL, build a `LEFT JOIN` query using `PRAGMA foreign_key_list("<table>")` to locate orphan rows:

```sql
SELECT c.* FROM "<child>" c LEFT JOIN "<parent>" p ON p."<pcol>" = c."<ccol>"
WHERE c."<ccol>" IS NOT NULL AND p."<pcol>" IS NULL;
```

Health checks run as a long-running job with results grouped by table.

## 7. Affinity Audit

- **Collection** (single scan across all non-BLOB affinity columns of the selected table):

```sql
SELECT 'amount' AS col, typeof("amount") AS cls, count(*) AS n FROM "orders" GROUP BY 2
UNION ALL
SELECT 'qty', typeof("qty"), count(*) FROM "orders" GROUP BY 2;
```

- **Modes**: Sampled (default, ~100k rows sampled across rowid intervals) or Full (requires confirmation on large tables).
- **Classification**: Same rules as [02-type-envelope.md §2.3](./02-type-envelope.md): TEXT or BLOB values in INTEGER / REAL / NUMERIC affinity columns are flagged as drifted rows.
- **Output**: Per-column storage class distribution bar; drifted rows offer an "Open in Grid" action (`WHERE typeof(col) = 'text'`); STRICT table conversion pre-checks reuse these results.

## 8. 12-Step Safe Table Rebuild

SQLite's `ALTER TABLE` supports only renaming tables, renaming columns, adding columns, and dropping columns (3.35+). Changing column types, constraints, primary keys, foreign keys, or column order requires rebuilding the table. The generator emits a script following the official 12-step procedure:

1. `PRAGMA foreign_keys = OFF;` (must be outside a transaction)
2. `BEGIN;`
3. Query `SELECT type, name, sql FROM sqlite_schema WHERE tbl_name = '<t>' AND type IN ('index', 'trigger')`.
4. Find views referencing the table and triggers on other tables: scan the `sql` of all views and triggers, matching the table name as an identifier (including quoted variants). Mark results "Heuristic match, please verify".
5. `DROP VIEW` for views found in step 4. Since SQLite 3.26, `ALTER TABLE … RENAME` validates all views and triggers; renaming fails if a view references a dropped old table, so views must be dropped first.
6. `CREATE TABLE "new_<t>" (…new definition…);`
7. `INSERT INTO "new_<t>" (cols) SELECT <mapping expressions> FROM "<t>";` — apply `CAST` to columns with type changes, and generate a pre-check for cast failures first: `SELECT count(*) FROM "<t>" WHERE CAST("<c>" AS INTEGER) || '' <> "<c>"`.
8. `DROP TABLE "<t>";`
9. `ALTER TABLE "new_<t>" RENAME TO "<t>";`
10. Recreate the indexes and triggers from step 3 and the views dropped in step 5.
11. `PRAGMA foreign_key_check;` — `ROLLBACK` if any rows are returned.
12. `COMMIT;` followed by `PRAGMA foreign_keys = ON;`

Output as a `ChangePlan`: high risk (rewrites entire table, holds write lock); temporary disk space required is roughly equal to the table size (estimated via `dbstat` or page count). Delivered to the editor for manual review by default, or executable after confirmation in the Plan panel.
