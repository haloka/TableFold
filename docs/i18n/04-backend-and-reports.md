# Phase 4 Design: Go Backend Localization, Job Isolation & Substring Decoupling

Phase 4 completes full-stack multi-language support (`en` default fallback, `zh-CN`) across all 42 non-test Go source files under `internal/`, `cmd/`, and `main.go`, eliminates every remaining Chinese substring comparison in Go control flow, and guarantees strict per-request locale isolation on the HTTP server alongside single-process default locale tracking for Wails Desktop.

---

## 1. Modular Embedded Catalog Architecture (`internal/i18n`)

Instead of maintaining a single monolithic JSON file for ~865 backend strings, `internal/i18n` uses Go `embed.FS` across partitioned JSON catalogs:

- Embed directive in [i18n.go](../../internal/i18n/i18n.go):
  ```go
  //go:embed locales/*.json locales/*/*.json
  var localeFS embed.FS
  ```
- Loader walks `locales/en.json` + `locales/en/*.json` into `LocaleEN`, and `locales/zh-CN.json` + `locales/zh-CN/*.json` into `LocaleZhCN`.
- Startup (`init` / `loadCatalogs`) **panics immediately on duplicate keys** across files within the same locale so accidental overwrites fail fast.
- Partition layout under `internal/i18n/locales/{en,zh-CN}/`:

| File | Key Prefixes | Packages Covered |
| :--- | :--- | :--- |
| `locales/{en,zh-CN}.json` *(Phase 1)* | `app.description`, `guard.*` | Base Phase 1 keys (preserved for backwards compatibility) |
| `locales/{en,zh-CN}/exec_monitor.json` | `jobs.*`, `audit.*`, `executor.*`, `explain.*`, `stats.*`, `monitor.*` | `internal/jobs`, `internal/audit`, `internal/executor`, `internal/stats`, `internal/monitor` |
| `locales/{en,zh-CN}/driver_mongo_sharding.json` | `driver.*`, `sharding.*`, `mongoql.*` | `internal/driver`, `internal/sharding`, `internal/mongoql` |
| `locales/{en,zh-CN}/dba_engines.json` | `dba.reports.*`, `dba.sqlite.*`, `dba.mysql.*`, `dba.pg.*`, `dba.mongo.*`, `dba.toolkit.*`, `dba.inspector.*`, `dba.cell.*`, `dba.settings.*`, `dba.plan.*` | `internal/dba/{reports,sqlite_dba,mysql_dba,postgres_dba,mongo_dba,toolkit,inspector_detail,cell_loader,settings_diff,changeplan}.go` |
| `locales/{en,zh-CN}/dba_app.json` | `dba.diff.*`, `dba.priv.*`, `dba.transfer.*`, `dba.backup.*`, `dba.designer.*`, `dba.shard.*`, `app.*` | `internal/dba/{schema_diff,privilege_editor,transfer,backup_restore,table_designer,shard_audit}.go`, `internal/app/service.go` |

---

## 2. Context & Non-Context Propagation Rules

### 2.1 HTTP Requests & Wails Desktop
- HTTP server requests receive a derived `context.Context` via `apiGuard` (`X-TableFold-Locale` → `Accept-Language` → server default), never mutating shared state across concurrent users.
- Wails Desktop service methods normalize via `ctx = s.localeCtx(ctx)` (or `ctx := s.localeCtx(context.Background())` on context-less exported bindings), using `s.DefaultLocale()`.

### 2.2 Background Jobs (`internal/jobs/manager.go`)
- Add `StartCtx(parentCtx context.Context, connID, kind, title string, fn func(ctx context.Context, rep *Reporter) (any, error)) Job`.
- **Lifetime vs. Locale decoupling**:
  ```go
  loc := i18n.FromContext(parentCtx)
  ctx, cancel := context.WithCancel(i18n.WithLocale(context.Background(), loc))
  ```
  Wait/HTTP request cancellation must NEVER abort a background job (`parentCtx` is only read for its `Locale` and intentionally not linked to `context.WithCancel`).
- Emit `"jobs.started"` and `"jobs.cancelled"` via `i18n.TLocale(loc, ...)`. Keep `Start(...)` delegating to `StartCtx(context.Background(), ...)`.

### 2.3 Context-Free Value Types & Pure Parsers
- `driver.ErrNotSupported`: add `Locale i18n.Locale` (`Error()` delegates to `i18n.TLocale(e.Locale, ...)`). Callers with `ctx` populate `Locale: i18n.FromContext(ctx)`.
- `executor.CellUpdateRequest` and `mongoql.GenerateSetRequest`: add `Locale i18n.Locale \`json:"-"\``, set in `service.go` from `i18n.FromContext(ctx)`.
- Pure parsers/formatters without `ctx` (`sharding/template.go`, `sharding/router.go`, `mongoql/parser.go`, `mongoql/guard.go`, `audit/redact.go`): add `*WithLocale(..., loc i18n.Locale)` / `*Context(ctx, ...)` helpers for `ctx`-aware callers, while original no-`ctx` signatures default cleanly to `i18n.LocaleEN` so existing unit tests stay source-compatible.
- Static package-level slices holding descriptions (`sqliteSettingsCatalog` in `internal/dba/sqlite_dba.go`) store i18n description keys instead of translated strings and resolve via `i18n.T(ctx, spec.DescKey)` at request time.

---

## 3. Formatting & Unwrapping Invariant (`%w` Guard)

Because `i18n.T` and `i18n.TLocale` format messages via `fmt.Sprintf`, `%w` is **forbidden** inside JSON locale templates (`fmt.Sprintf` renders `%!w(...)`).
- Whenever sentinel/error wrapping (`errors.Is` / `errors.As`) is needed, use:
  - `fmt.Errorf("%s: %w", i18n.T(ctx, "..."), err)` or
  - `fmt.Errorf("%w: %s", sentinelErr, i18n.T(ctx, "..."))`.
- For non-wrapped error text inside a template, use `%v`.

---

## 4. Logic Decoupling (Eliminating Legacy Chinese Substring Checks)

- Define `executor.ErrGuardRejected = errors.New("guard rejected")` for `ApplyEdits` safety rejections (non-`UPDATE` / missing top-level `WHERE`).
- Ensure every write-guard or safety rejection across `internal/executor`, `internal/mongoql`, and `internal/app/service.go` marks `Message.Rejected = true` or wraps a typed sentinel error (`ErrReadOnly`, `ErrGuardRejected`, `ErrReadOnlyViolation`, `ErrProdEmptyFilter`).
- Delete the legacy Chinese keyword checks for `"blocked" / "read-only" / "forbidden"` in [service.go](../../internal/app/service.go).

---

## 5. Verification Gate

1. **Zero CJK in Non-Test Go Source**: `cmd/`, `internal/`, and `main.go` (excluding `*_test.go`) contain **0** CJK characters.
2. **Go Catalog Parity Check (`internal/i18n/i18n_test.go`)**:
   - 100% key and format-verb parity between `LocaleEN` and `LocaleZhCN`.
   - Zero `%w` format verbs in any catalog entry.
   - Zero CJK characters in any `LocaleEN` catalog entry.
3. **Bilingual Go Tests**: `executor`, `cmd/server` (`TestServerLocaleResolution` + error-path locale check), and all workspace tests (`go test -count=1 ./...`) pass under both default `en` and explicit `zh-CN`.
