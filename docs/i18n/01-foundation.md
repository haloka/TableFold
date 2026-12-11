# Phase 1 Design: i18n Foundation, Logic Decoupling & Shell Localization

## 1. Phase Objectives

Complete four foundational engineering tasks without disrupting any existing core functionality:
1. **Eliminate business logic coupled to Chinese substrings** (backend audit-interception classification + frontend execution-plan tag/diagnostic classification).
2. **Build the Go backend `internal/i18n` package**: BCP 47/POSIX normalization, OS locale detection, `Accept-Language` / `X-TableFold-Locale` context propagation, `/api/locale` endpoints, and Wails `SetLocale`.
3. **Build the frontend `frontend/src/i18n/` layer**: zero-dependency 2-level flat namespace architecture using TypeScript `satisfies` to guarantee 100% compile-time key parity between `en` and `zh-CN`.
4. **Ship initial UI & locale switcher**: `index.html`, `ErrorBoundary.tsx`, `Shell.tsx` (TopBar locale switcher button and menu, ActivityRail, DocTabs, OpenDocsList, StatusBar), plus auth prompt and HTTP header propagation in `client.ts`.

---

## 2. Decoupling Business Logic from Display Copy

### 2.1 Go Executor & Audit Status Classification

Current issues:
- Line 886 of `internal/app/service.go` uses `strings.Contains(m.Text, ...)` against legacy Chinese keywords (`"blocked"`, `"read-only"`, `"forbidden"`) to decide whether an execution counts as `audit_log.result = "rejected"`.
- Line 1084 of `internal/app/service.go` performs Chinese substring matching on the `error` returned by `ApplyEdits`.

Refactoring plan:
1. Add two optional JSON fields to the `Message` struct in `internal/executor/engine.go`:
   ```go
   Code     string `json:"code,omitempty"`
   Rejected bool   `json:"rejected,omitempty"`
   ```
2. Define sentinel error `ErrReadOnly = errors.New("read-only connection")` and wrap it via `fmt.Errorf("%w: ...", ErrReadOnly)` on read-only rejections in `ApplyEdits`.
3. Explicitly set `Rejected: true` and the corresponding `Code` (`ERR_READ_ONLY`, `ERR_PROD_UNBOUNDED_WRITE`, `ERR_PROD_COPY_DDL`) on `Message` values emitted by `ExecuteScript` preflight read-only blocks, PROD unbounded writes without `WHERE`, and `service.go` PROD `> 1GB COPY DDL` blocks.
4. Update `service.go` to check `m.Rejected` and `errors.Is(err, executor.ErrReadOnly) || errors.Is(err, mongoql.ErrReadOnlyViolation) || errors.Is(err, mongoql.ErrProdEmptyFilter)` first; Phase 1 retains the legacy Chinese substring check as a compatibility fallback until all backend errors are structured in Phase 4.

### 2.2 Execution Plan (`EXPLAIN`) Structured Tags & Diagnostic Codes

Current issues:
- Line 522 of `internal/executor/explain.go` compares `n.Tag` against the legacy Chinese `"Full Table Scan"` label to trigger full-scan diagnostics.
- Line 88 of `frontend/src/components/PlanView.tsx` checks `node.tag.includes(...)` against the legacy Chinese `"heap fetch"` label to apply yellow warning badge styling; line 166 checks `d.title.includes(...)` against the legacy Chinese `"skew"` label to decide whether to render the "View Capacity & Skew" button.

Refactoring plan:
1. Add `TagKind string` (`json:"tagKind,omitempty"` / TS `tagKind?: string`) to `PlanNode`:
   - `"full_scan"` (MySQL Table Scan, PG Seq Scan, SQLite SCAN without index)
   - `"filesort"` / `"sort"` / `"temp_btree"`
   - `"heap_fetch"` (PG `Index Only Scan` falling back to heap fetch)
2. Add `Code string` (`json:"code,omitempty"` / TS `code?: string`) to `PlanDiagnostic`:
   - `"full_scan"`, `"misestimate"`, `"heap_fetch"`, `"external_sort"`, `"fanout_skew"`, `"collscan"`, `"index_hit"`, `"ok"`
3. Update `internal/executor/explain.go` and the frontend demo engine `frontend/src/demo/engine.ts` in lockstep.
4. Update `PlanView.tsx` to check `node.tagKind === 'heap_fetch'` and `d.code === 'fanout_skew'` first (falling back to legacy checks for older payloads).

---

## 3. Go Backend `internal/i18n` & Dual-Channel Transport

### 3.1 Package Layout & Core APIs

```text
internal/i18n/
  i18n.go              # Locale type, normalization, Accept-Language parser, Context read/write, go:embed catalogs & T()
  oslocale_windows.go  # //go:build windows: env vars + kernel32.GetUserDefaultLocaleName
  oslocale_other.go    # //go:build !windows: env vars TABLEFOLD_LOCALE / LC_ALL / LC_MESSAGES / LANG
  i18n_test.go         # Unit tests for normalization, q-weight parsing, fallback, and en.json/zh-CN.json key & verb parity
  locales/
    en.json            # Default locale catalog
    zh-CN.json         # Simplified Chinese locale catalog
```

Normalization rules:
- Trim leading/trailing whitespace, strip `.UTF-8` charset suffixes and `@modifier` suffixes, convert `_` to `-`, and lowercase.
- `en` or `en-*` → `LocaleEN ("en")`
- `zh` or `zh-*` → `LocaleZhCN ("zh-CN")`
- Any other tag (such as `ja-JP`, `fr-FR`, `C`, `POSIX`, or empty string) → returns `("", false)` so callers fall back to `"en"` by default.

### 3.2 `TableFoldService` & HTTP / Wails Integration

- Add `OSLocale string` (raw host locale tag) and `Locale string` (current default locale) to `AppInfo`.
- Add thread-safe `defaultLocale` field to `TableFoldService` (initialized from `i18n.DetectOSLocale()` in desktop mode, or `TABLEFOLD_LOCALE` in server mode, falling back to `"en"` when unset), and expose:
  - `DefaultLocale() i18n.Locale`
  - `GetLocale() string`
  - `SetLocale(locale string) string`
  - `localeCtx(ctx context.Context) context.Context`
- `apiGuard` middleware in `cmd/server/main.go` resolves locale per `/api/` request:
  1. `X-TableFold-Locale` (used if valid)
  2. `Accept-Language` (used if weighted match hits a supported locale)
  3. Otherwise falls back to `svc.DefaultLocale()`
  and injects it via `i18n.WithLocale(r.Context(), loc)`.
- Expose `GET /api/locale` and `POST /api/locale`, and verify header resolution and fallback behavior in `cmd/server/main_test.go`.

---

## 4. Frontend `frontend/src/i18n/` Design

### 4.1 Directory Structure & Type Constraints (Avoiding TS Recursive Type Explosion)

Adopts a strict two-level `Messages[Namespace][Key]` structure where each namespace file is a flat `Record<string, string>`:

```text
frontend/src/i18n/
  types.ts             # Locale = 'en' | 'zh-CN'; LocalePreference = 'system' | Locale
  resolve.ts           # normalizeLocaleTag, resolveSystemLocale, resolveEffectiveLocale, storage helpers
  index.tsx            # I18nProvider, useI18n(), getT(), getLocale(), getPreference(), setOsLocaleFallback()
  locales/
    en/
      common.ts        # Common actions, language names, ErrorBoundary, Auth Prompt
      shell.ts         # TopBar, ActivityRail, DocTabs, OpenDocsList, StatusBar
      index.ts
    zh-CN/
      common.ts        # satisfies Record<keyof typeof enCommon, string>
      shell.ts         # satisfies Record<keyof typeof enShell, string>
      index.ts         # satisfies EnMessages
```

- **Compile-time anti-omission**: Every `zh-CN` slice is constrained via TypeScript `satisfies` to match the exact key set of its `en` counterpart; missing or misspelled keys fail immediately during `tsc`.
- **Circular dependency isolation**: `api/client.ts` does not depend directly on the React component tree; it stays decoupled via `setClientLocale(loc)` and pure callback `setLocalePromptProvider`, or reads current translations via `getLocale()` / registered prompt getters.
- **Runtime synchronization**:
  - On `I18nProvider` mount and whenever `locale` changes, automatically updates `document.documentElement.lang` and `document.title`, and calls `setClientLocale(locale)` and `syncBackendLocale(locale)`.
  - When `preference === 'system'`, listens for browser `languagechange` events to react to live OS/browser locale changes.
  - After `App.tsx` mounts and calls `fetchAppInfo()`, it injects `info.osLocale` into `setOsLocaleFallback(info.osLocale)` as a host-locale fallback for Linux WebView environments that omit `navigator.language`.

### 4.2 TopBar Locale Switcher & 960px Layout Constraint

- Add a `globe` vector icon in `Icon.tsx`.
- Place a locale button in the right tool area of `Shell.tsx` `TopBar` (next to the theme toggle) that opens a `ContextMenu`:
  - `Follow System (<system language>)` (prefixed with `● ` when `preference === 'system'`)
  - `English`
  - `简体中文`
- Short English labels follow the glossary (`Connect DB`, `Read-Only`, `Auto-commit`, `Manual`, `Demo`, `SSMS Keys`, `Jobs (N)`), ensuring TopBar and StatusBar remain single-line without wrapping at the minimum window width of `960px`.

---

## 5. Phase 1 Acceptance Criteria

1. `npm --prefix frontend run build` (`tsc && vite build`) exits with code `0` and produces an up-to-date `frontend/dist`.
2. `go test ./...` passes completely (including new tests in `internal/i18n` and `cmd/server`).
3. Scanning `frontend/index.html`, `frontend/src/components/Shell.tsx`, and `frontend/src/components/ErrorBoundary.tsx` finds zero hardcoded Chinese UI strings.
