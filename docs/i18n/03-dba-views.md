# Phase 3 Design: DBA Tooling Views & MongoDB Studio

Phase 3 eliminates every remaining hardcoded UI string across TableFold's 10 specialized DBA and MongoDB views so the entire frontend (`frontend/src/`) achieves 100% English (`en`) / Simplified Chinese (`zh-CN`) localization with runtime language switching.

## 1. Scope & File Inventory

| File | Domain Slice | Key Features Covered |
| :--- | :--- | :--- |
| `frontend/src/components/MongoBsonTree.tsx` | `mongo` | BSON tree inspector, expand/collapse/copy controls, extended JSON type badges |
| `frontend/src/components/MongoPipelineStudio.tsx` | `mongo` | Aggregation pipeline builder, stage add/reorder/toggle, sample stage presets, execution preview |
| `frontend/src/components/AuditLogView.tsx` | `dbaTools` | Audit log filter bar, status/env badges, detail drawer, demo audit records |
| `frontend/src/components/SchemaDiffView.tsx` | `dbaTools` | Cross-env schema diff, forward/rollback migration plan review & execution guard |
| `frontend/src/components/TransferView.tsx` | `dbaTools` | CSV/JSON/SQL data import wizard, column mapping, backup/dump/restore runner |
| `frontend/src/components/TableDesignerView.tsx` | `dbaTools` | Visual column/index/constraint editor, MySQL/PG/SQLite dialect forms, DDL preview & confirm |
| `frontend/src/components/MonitorView.tsx` | `monitor` | Active sessions, Top SQL summary, lock/deadlock SVG graph, kill query vs terminate backend |
| `frontend/src/components/InternalsView.tsx` | `internals` | Runtime variables/PRAGMA editor, settings diff, replication/replica-set status, user/role privilege audit |
| `frontend/src/components/InspectorView.tsx` | `inspector` | Columns/affinity, indexes (visibility/drop/create), FK/triggers, storage/partitions, SVG ERD, `$jsonSchema` sampler, SQLite 12-step safe rebuild |
| `frontend/src/components/DocViews.tsx` | `docViews` | HealthCheck, Capacity/Bloat/WAL, Online DDL (`gh-ost`/`pt-osc`), Partition Lifecycle, Lock Tree, SQLite Ops (`VACUUM INTO`/`dbstat`), Sharding Rule Pack Studio |

---

## 2. Locale Slice Architecture (`en` & `zh-CN`)

Six new domain slices are added under `frontend/src/i18n/locales/{en,zh-CN}/` and wired into `frontend/src/i18n/locales/{en,zh-CN}/index.ts` (all relative imports MUST include explicit `.ts` extensions for Node native `--test` execution):

1. `mongo.ts` (`mongo.*`): `MongoBsonTree.tsx` + `MongoPipelineStudio.tsx`
2. `dbaTools.ts` (`dbaTools.*`): `AuditLogView.tsx` + `SchemaDiffView.tsx` + `TransferView.tsx` + `TableDesignerView.tsx`
3. `monitor.ts` (`monitor.*`): `MonitorView.tsx`
4. `internals.ts` (`internals.*`): `InternalsView.tsx`
5. `inspector.ts` (`inspector.*`): `InspectorView.tsx`
6. `docViews.ts` (`docViews.*`): `DocViews.tsx`

Every `zh-CN/*.ts` slice enforces strict compile-time key parity via `satisfies Record<keyof typeof enSlice, string>`, matching existing Phase 1/2 slices.

---

## 3. Module-Scope Demo Fixtures & Template Lifecycle

Several DBA views currently define module-level fixture constants containing localized labels, descriptions, or YAML comments. Static module constants capture only the startup language and become stale when switching languages in the TopBar or Command Palette:

- **`AuditLogView.tsx`**: `DEMO_AUDIT_RECORDS` -> `getDemoAuditRecords()`
- **`TableDesignerView.tsx`**: `DEMO_COLUMNS_MYSQL` (column comments) -> `getDemoColumnsMysql()`
- **`MonitorView.tsx`**: `DEMO_MONITOR` & `DEMO_DEADLOCK` -> `getDemoMonitor()` & `getDemoDeadlock()`
- **`InternalsView.tsx`**: `DEMO_SQLITE_SETTINGS` & `buildDemo*` helpers -> `getDemoSqliteSettings()` & locale-aware `buildDemo*`
- **`SchemaDiffView.tsx` / `TransferView.tsx` / `InspectorView.tsx` / `DocViews.tsx`**: all `buildDemo*` builders and fallback messages -> invoke `t(...)` at call time (`getT()` or hook `t`)
- **Live reactivity**:
  - `useEffect` / `useMemo` hooks that populate demo state or compute derived localized views include `locale` in their dependency array so switching language refreshes demo fixtures immediately without reloading the app.
- **`RulesView` default YAML (`DocViews.tsx`)**:
  - Replace static `DEFAULT_RULE_YAML` with `getDefaultRuleYaml()` (producing English comments in `'en'` and Simplified Chinese comments in `'zh-CN'`).
  - When no saved rule YAML exists, initialize editor text from `getDefaultRuleYaml()`.
  - When `locale` changes, **only** refresh editor text if the current buffer still matches another locale's untouched default YAML (`isUntouchedDefaultRuleYaml(text)`). User-modified YAML is never overwritten.

---

## 4. DBA Terminology & Technical Invariants

1. **Preserve SQL / Engine / BSON Identifiers**:
   - Never translate SQL keywords (`SELECT`, `ALTER TABLE`, `ALGORITHM=INPLACE`, `LOCK=NONE`, `VACUUM INTO`), SQLite PRAGMA names (`journal_mode`, `synchronous`, `foreign_keys`, `dbstat`), MySQL/PG runtime variable names (`innodb_buffer_pool_size`, `work_mem`), or MongoDB operators/BSON types (`$match`, `$group`, `$unwind`, `$lookup`, `$out`, `$merge`, `$jsonSchema`, `ObjectId`, `Decimal128`, `COLLSCAN`, `IXSCAN`, `ESR`).
   - Keep external tool names and flags verbatim (`gh-ost`, `pt-online-schema-change`, `mysqldump`, `pg_dump`, `pg_terminate_backend`, `KILL CONNECTION`).
2. **Preserve Enumerations & Control Flow**:
   - TypeScript unions and API discriminators (`'forward' | 'rollback'`, `'create' | 'alter'`, `'drop' | 'hide' | 'unhide'`, `'full' | 'partial' | 'none'`, `'primary' | 'replica' | 'standalone'`) must never be localized; localize only their display labels.
3. **Number Formatting**:
   - Format table counts, row counts, scan counts, and shard match counts using `.toLocaleString(locale)` rather than unparameterized `.toLocaleString()`.
4. **Glossary Alignment**:
   - Follow [docs/i18n/README.md](./README.md) terminology consistently (`Heap Fetch`, `Full Scan`, `Shard Skew`, `Rule Pack`, `Schema Diff`, `Object Inspector`, `Table Designer`, `Internals`, `Monitor`, `Audit Log`).

---

## 5. Verification Gate

Phase 3 completes only when all of the following pass:

1. **Dictionary parity test**: `frontend/tests/i18n.test.ts` asserts 1:1 namespace and key parity + non-empty values across all `en` and `zh-CN` slices (`node --test` passes 100%).
2. **Strict TypeScript + Vite build**: `npm --prefix frontend run build` (`tsc && vite build`) exits `0` with `noUnusedLocals` and `satisfies` satisfied.
3. **Full Frontend CJK Zero-Leakage Audit**:
   - Scanning all `*.ts` / `*.tsx` under `frontend/src/` (excluding `frontend/src/i18n/locales/zh-CN/`) returns **zero** CJK matches except:
     - the two intentional `'简体中文'` language-name endonyms in `en/common.ts` and `en/app.ts`;
     - the single bilateral `(?:填|fill\b)` regex in `frontend/src/lib/sql.ts`.
4. **Go Test Suite**: `go test ./...` passes against the rebuilt embedded `frontend/dist`.
