# TableFold Multi-Language (i18n) Architecture & Phased Design

This specification suite defines TableFold's full-stack internationalization design, covering **Wails v3 Desktop**, **Headless / Bastion HTTP Server**, and **Frontend-Only Demo Mode**.

## 1. Design Goals & Core Principles

1. **Default Locale Policy**: Read the OS/client locale first; when the system locale is not in the supported list or cannot be detected, **fall back to English (`en`) by default**.
2. **Supported Locales**: Initial support covers `en` (English, baseline language and default fallback) and `zh-CN` (Simplified Chinese). The architecture cleanly accommodates future additions such as `ja` and `zh-TW`.
3. **Tri-State Locale Preference**: Stored in `localStorage['tf.locale']` (JSON-serialized for consistency with `tf.theme`), defaulting to `'system'`:
   - `'system'`: Follows the OS/browser locale with automatic normalization, falling back to `'en'` if unmatched.
   - `'en'`: Forces English.
   - `'zh-CN'`: Forces Simplified Chinese.
4. **Dual-Mode Coordination & Per-Request Isolation**:
   - Desktop runs as a single-user process: it probes the OS locale at startup and syncs frontend switches to `TableFoldService` via Wails RPC `SetLocale`.
   - The HTTP server may serve concurrent users with different languages, so the locale context must be bound to each request's `context.Context` (via `X-TableFold-Locale` or standard `Accept-Language` headers) and must never degrade into process-wide global state that overwrites other requests.
5. **Strict Decoupling of Business Logic from Display Copy**:
   - All conditional logic previously driven by localized substrings (such as audit rejection detection and execution-plan highlight/action-button checks) must migrate to structured fields (`rejected`, `code`, `tagKind`) and sentinel errors (`errors.Is`). Driving control flow via localized strings (such as legacy Chinese labels for `"blocked"` / `"heap fetch"` / `"skew"`) is strictly forbidden.
6. **Language-Neutral Persisted Data**:
   - Local SQLite tables (`audit_log`, `query_history`, `catalog_nodes`, `connections`) persist language-neutral enum values (`ok` / `rejected` / `PROD` / `table`, etc.) alongside raw SQL and object names; the rendering layer translates them at display time so history entries never appear mixed in Chinese and English after switching locales.
   - When the default demo workspace is created for the first time (`tf.docs` empty), sample tab titles and SQL comments are generated in the initial resolved locale; existing or user-edited documents are never overwritten on locale changes.
7. **Keep SQL Syntax & Engine Keywords Untranslated**:
   - SQL keywords, system variable names, PRAGMA names, BSON operators (`$match`, `$group`, etc.), and external tool commands (`gh-ost`, `pt-online-schema-change`) remain verbatim; only surrounding explanations, headings, warnings, and hints are localized.

---

## 2. Locale Resolution & Fallback Flow

```text
localStorage['tf.locale']
  ├─ 'en' / 'zh-CN' ─────────────────────────────► Use user-specified locale directly
  └─ Unset / 'system' / invalid value
        └─ Probe in order: navigator.languages → navigator.language → AppInfo.osLocale
              └─ Normalize:
                   ├─ 'zh' / 'zh-*' / 'zh_*' ──► 'zh-CN'
                   ├─ 'en' / 'en-*' / 'en_*' ──► 'en'
                   └─ Other locales / empty / POSIX C ──► Default fallback 'en'
```

On the HTTP server, per-request resolution follows this priority order:
1. `X-TableFold-Locale` request header (explicitly sent by the frontend with the resolved `locale`)
2. Standard `Accept-Language` request header (matched by RFC 9110 `;q=` quality weights)
3. Server default locale (initialized from the `TABLEFOLD_LOCALE` environment variable, defaulting to `'en'`)

---

## 3. Standard Cross-End DBA Glossary

All frontend and backend translations across every phase must strictly follow this unified glossary to avoid synonym drift and ensure the TopBar / StatusBar fit without wrapping at `MinWidth: 960px`:

| Concept | English (`en`) | `zh-CN` Locale Scope | Compact Badge / Button (`en`) |
| :--- | :--- | :--- | :--- |
| Logical shard group | Table Group / Shard Group | Canonical Simplified Chinese table/shard group term (`zh-CN`) | Group |
| Physical shard table | Physical Shard / Shard | Canonical Simplified Chinese physical shard term (`zh-CN`) | Shard |
| Sharding rule pack | Rule Pack | Canonical Simplified Chinese sharding rule pack term (`zh-CN`) | Rules / Rule Bound |
| Object tree sidebar | Object Explorer | Canonical Simplified Chinese object explorer term (`zh-CN`) | Explorer |
| Schema & storage inspector | Object Inspector | Canonical Simplified Chinese object inspector term (`zh-CN`) | Inspector |
| Table structure editor | Visual Table Designer | Canonical Simplified Chinese visual table designer term (`zh-CN`) | Designer |
| Staged DDL execution plan | Change Plan | Canonical Simplified Chinese change plan term (`zh-CN`) | Change Plan |
| Intra-group schema drift check | Shard Drift Audit | Canonical Simplified Chinese shard drift audit term (`zh-CN`) | Drift Audit |
| Cross-env schema comparison | Schema Diff | Canonical Simplified Chinese schema diff term with `(Schema Diff)` suffix (`zh-CN`) | Schema Diff |
| Settings, replication & health | Instance Internals & Health Check | Canonical Simplified Chinese internals & DB health check term (`zh-CN`) | Internals |
| Active sessions & lock tree | Session & Lock Monitor | Canonical Simplified Chinese session & lock monitor term (`zh-CN`) | Monitor |
| Storage, MVCC bloat & WAL | Capacity, Bloat & WAL | Canonical Simplified Chinese capacity, bloat & WAL storage term (`zh-CN`) | Capacity |
| Export, import & dump/restore | Data Transfer & Backup | Canonical Simplified Chinese transfer & backup/restore term (`zh-CN`) | Transfer |
| Local write audit history | Audit Log Center | Canonical Simplified Chinese audit log center term (`zh-CN`) | Audit Log |
| Non-mutating session mode | Read-Only Session | Canonical Simplified Chinese read-only session term (`zh-CN`) | Read-Only |
| Transaction commit mode | Auto-commit / Manual Commit | Canonical Simplified Chinese auto/manual commit terms (`zh-CN`) | Auto-commit / Manual |
| Index-only fallback to heap | Heap Fetch / Table Lookup | Canonical Simplified Chinese heap-fetch term (`zh-CN`) | Heap Fetches |
| Sequential table scan | Full Table Scan | Canonical Simplified Chinese full table scan term (`zh-CN`) | Full Scan |
| Uneven data across shards | Shard Skew | Canonical Simplified Chinese shard skew term (`zh-CN`) | Skew |

---

## 4. Phased Implementation Roadmap

| Phase | Design Document | Core Scope | Acceptance Gate |
| :--- | :--- | :--- | :--- |
| **Phase 1** | [01-foundation.md](./01-foundation.md) | Decouple logic from display strings; Go `internal/i18n` & OS locale detection; HTTP/Wails locale sync; frontend `src/i18n` foundation; `index.html`, `Shell.tsx`, `ErrorBoundary.tsx`; TopBar locale switcher | `npm run build` & `go test ./...` pass; zero hardcoded Chinese in Shell/ErrorBoundary |
| **Phase 2** | [02-workbench-core.md](./02-workbench-core.md) | Main workbench (`App.tsx`), Object Explorer, query bars, editor, result grid, execution plan, cell inspector, connection/QuickOpen/export/confirm modals, sidebars, Job Center, Demo engine | Zero hardcoded Chinese in Phase 2 files; initial workspace follows resolved locale without overwriting saved state |
| **Phase 3** | [03-dba-views.md](./03-dba-views.md) | Capacity & Rules views, Object Inspector, Internals & Health Check, Lock & Session Monitor, Table Designer, Schema Diff, Transfer & Backup, Audit Log, MongoDB Pipeline Studio & BSON tree | Zero CJK characters across all of `frontend/src/` outside `locales/zh-CN/` |
| **Phase 4** | [04-backend-and-reports.md](./04-backend-and-reports.md) | Migrate all Go backend user-visible errors/diagnostics/Job titles/offline HTML reports to `internal/i18n`; remove legacy Chinese substring fallbacks; update bilingual unit tests & key parity checks | 100% key and format-verb parity in `internal/i18n`; `go test ./...` all green |
