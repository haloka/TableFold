# Phase 2 Design: Main Workbench, Query Pipeline, Modals & Demo Mode

## 1. Phase Objectives & Scope

Following Phase 1's foundation and Shell localization, Phase 2 covers the main workbench interaction layer and core query/display pipeline across **21 frontend files**:

| Group | File Inventory |
| :--- | :--- |
| **Workbench Controller & Sidebars** | `App.tsx`, `SidePanels.tsx`, `ChangePlanBar.tsx`, `JobCenter.tsx` |
| **Object Explorer & Quick Open** | `ObjectExplorer.tsx`, `CatalogDiffModal.tsx`, `QuickOpen.tsx` |
| **Editor, Templates & Query Bars** | `QueryBars.tsx`, `SqlEditor.tsx`, `lib/templates.ts`, `lib/sql.ts` |
| **Result Grid, Plan & Cell Inspector** | `ResultsPanel.tsx`, `ResultGrid.tsx`, `CellInspector.tsx`, `PlanView.tsx` |
| **Connection, Confirm & Export Modals** | `ConnectionModal.tsx`, `ConfirmWrite.tsx`, `ExportDialog.tsx` |
| **Demo Data & API Client Consolidation** | `demo/catalog.ts`, `demo/engine.ts`, `api/client.ts` |

---

## 2. Key Technical Design Decisions

### 2.1 Pure TS Runtime Split (`src/i18n/runtime.ts`)

`frontend/tests/sql-completion.test.ts` runs directly under Node.js native `node --test`, importing `src/lib/sql.ts` and `src/demo/catalog.ts`. Node's native TypeScript type-stripping mode imposes two constraints:
1. Relative imports must include explicit `.ts` extensions (`tsconfig.json` enables `allowImportingTsExtensions` + `noEmit`).
2. Pure-logic test chains cannot directly import `.tsx` (JSX) files or `api/client.ts` (which depends on `@wailsio/runtime`).

Therefore `frontend/src/i18n/` is split into two layers:
- **`src/i18n/runtime.ts` (Pure TS)**: Holds `CATALOGS`, `I18nKey`, `translate()`, `getLocale()`, `getPreference()`, `getT()`, `setOsLocaleFallback()`, `setLocalePreference()`, and `subscribeLocale()`. All non-React modules (`lib/sql.ts`, `lib/templates.ts`, `demo/catalog.ts`, `demo/engine.ts`) import exclusively from `../i18n/runtime.ts`.
- **`src/i18n/index.tsx` (React + Browser Bridge)**: Subscribes to locale changes from `./runtime.ts`, updates `document.documentElement.lang` and `document.title`, notifies `api/client.ts` to update `X-TableFold-Locale` and call `syncBackendLocale`, and exports `I18nProvider` and `useI18n()`.

### 2.2 Seven New Two-Level Namespace Slices

Building on `common` and `shell`, seven flat namespace slices are added, each enforced at compile time by `Record<keyof typeof enSlice, string>` in `zh-CN`:

- `common`: Adds the 4 remaining prompts from `api/client.ts` (rule pack save/clear/validation, manual `WHERE` SQL template when no PK exists).
- `app`: Confirmation dialogs, toast notifications, tool tab titles, QuickOpen commands, Mongo toolbar, splitter labels, and editor hints in `App.tsx`.
- `explorer`: `ObjectExplorer.tsx` and `CatalogDiffModal.tsx` (node labels, sync status, drift banner, context menus, catalog diff modal).
- `query`: `QueryBars.tsx`, `SqlEditor.tsx`, `lib/sql.ts`, `lib/templates.ts`, `SidePanels.tsx`, `ChangePlanBar.tsx`, `JobCenter.tsx`.
- `results`: `ResultsPanel.tsx`, `ResultGrid.tsx`, `CellInspector.tsx` (result tabs, Mongo BSON/EJSON toolbar, grid copy/edit hints, polymorphic cell decoders).
- `plan`: `PlanView.tsx` (EXPLAIN / ANALYZE controls, node tags, PG BUFFERS, diagnostics panel).
- `modals`: `ConnectionModal.tsx`, `ConfirmWrite.tsx`, `ExportDialog.tsx`, `QuickOpen.tsx`.
- `demo`: `demo/catalog.ts` and `demo/engine.ts` (demo table group names, execution messages, EXPLAIN nodes/diagnostics).

### 2.3 Initial Workspace Setup & Live Tool Tab Translation

1. **First Launch (`tf.docs` empty)**:
   - `initialDocs()` reads `getT()`: if the initial resolved locale is `en`, it generates `Order Reconciliation.sql` with English comments; if `zh-CN`, it generates the localized Simplified Chinese filename and comments.
   - **Saved-state protection**: Once `tf.docs` exists locally (edited or saved), switching locales never overwrites user query scripts or custom tab titles.
2. **Live Tool Tab Localization**:
   - Non-`query` tabs (`rules`, `capacity`, `monitor`, `internals`, `schema-diff`, `designer`, `transfer`, `audit`, `inspector`) compute titles uniformly via `toolDocTitle(kind, connName, inspectTarget, optTable)`; `App.tsx` watches `locale` changes and refreshes open tool tab `title`s in real time (supporting both plain `inspector` tabs without `inspectTarget` and targeted tabs with `inspectTarget.name`).
   - `QuickOpen` command list adds language-switching commands (`Follow System / English / 简体中文`) for keyboard-first navigation.

### 2.4 Bilingual SQL Routing Placeholders & Number Formatting

1. **Routing parameter placeholders in `lib/sql.ts`**:
   - `formatBindingLiteral` emits `/* fill {param} */` (`en`) or its localized `zh-CN` placeholder comment.
   - `singleValPat` in `computeRoutingChanges` matches both the legacy Chinese placeholder comment and `/* fill ... */` (`(?:\s*\/\*\s*(?:<zh-fill>|fill\b)[^*]*\*\/)?`), ensuring templates created under either locale synchronize bidirectionally with the routing bar.
2. **`formatCount(n)` in `demo/catalog.ts`**:
   - Under `zh-CN`, retains the 100-million (`10^8`) / 10-thousand (`10^4`) compact units;
   - Under `en`, uses international compact units `B` (>= 1e9) / `M` (>= 1e6) / `K` (>= 1e4).

### 2.5 Reactive CodeMirror Completions

`SqlEditor.tsx` completion sources (`tableFoldCompletion` and `mongoCompletionSource`) invoke `getT()` dynamically on each completion trigger to resolve `detail` / `info` descriptions (such as `Logical Table`, `Shard`, `Column`, and their `zh-CN` equivalents), taking effect immediately upon locale change without rebuilding the entire `EditorState`.

---

## 3. Phase 2 Acceptance Criteria

1. `node --test frontend/tests/sql-completion.test.ts frontend/tests/i18n.test.ts` passes completely (covering locale resolution, fallback, bilingual routing placeholder sync, and `formatCount`).
2. Scanning all 21 Phase 2 files for CJK characters (`[\u4e00-\u9fff]`): **zero hardcoded Chinese UI strings** remain (aside from the single legacy Chinese placeholder character inside the `lib/sql.ts` regex).
3. `npm --prefix frontend run build` (`tsc && vite build`) exits `0`, verifying 100% key parity across all `en` and `zh-CN` namespace slices.
4. `go test ./...` passes completely.
