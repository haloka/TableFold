import { useCallback, useEffect, useMemo, useRef, useState, type MouseEvent as ReactMouseEvent } from 'react';
import { Window as WailsWindow } from '@wailsio/runtime';
import { TopBar, DocTabs, ModeSubNav, SideSwitcher, StatusBar, workspaceModeOfDoc, type SidePanel, type WorkspaceMode } from './components/Shell';
import { ObjectExplorer, type RevealRequest, type TableRef } from './components/ObjectExplorer';
import { SqlEditor, type CursorInfo, type SqlEditorHandle } from './components/SqlEditor';
import { QueryStripActions, RedisNativeCommandBar } from './components/QueryBars';
import { ShardRouteDrawer, useRoutingState } from './components/ShardRouteDrawer';
import { PreferencesDrawer, type UiDensity } from './components/PreferencesDrawer';
import { ResultsPanel } from './components/ResultsPanel';
import { QuickOpen, type Command, type RecentTable, type TableAction } from './components/QuickOpen';
import { ConfirmWrite, type WriteRequest } from './components/ConfirmWrite';
import { ConfirmDialog, type ConfirmDialogRequest } from './components/ConfirmDialog';
import { SaveQueryModal, SnippetModal, suggestQueryTitle, type SnippetModalInitial } from './components/SqlLibraryModals';
import { ConnectionModal } from './components/ConnectionModal';
import { ExportDialog } from './components/ExportDialog';
import { CatalogDiffModal } from './components/CatalogDiffModal';
import { CatalogDetailModal, CreateContainerModal } from './components/CatalogContainerModals';
import { HistoryPanel, SqlLibraryPanel } from './components/SidePanels';
import { CapacityView, RulesView } from './components/DocViews';
import { MonitorView } from './components/MonitorView';
import { InspectorView } from './components/InspectorView';
import { InternalsView } from './components/InternalsView';
import { SchemaDiffView } from './components/SchemaDiffView';
import { TableDesignerView } from './components/TableDesignerView';
import { TransferView } from './components/TransferView';
import { AuditLogView } from './components/AuditLogView';
import { ServerOverviewView } from './components/ServerOverviewView';
import { MongoPipelineStudio } from './components/MongoPipelineStudio';
import { MongoFilterBar } from './components/MongoFilterBar';
import { MongoCodeGenView } from './components/MongoCodeGenView';
import { MongoWatchView } from './components/MongoWatchView';
import { MongoCollectionActionModal, MongoCreateIndexModal, MongoDocModal } from './components/MongoModals';
import { BottomDockBar, type BottomDockTab, type PendingResultSummary } from './components/BottomDockBar';
import { ExplorerQuickDock } from './components/ExplorerQuickDock';
import { CreateRedisKeyModal, type RedisMutationAction } from './components/RedisWorkbench';
import { ErrorBoundary } from './components/ErrorBoundary';
import { CONNECTIONS as DEMO_CONNECTIONS, demoRedisKeyspace, groupsFor as demoGroupsFor, resolveTable, type ColumnInfo, type ConnectionInfo, type GroupInfo } from './demo/catalog';
import {
  applyUpdates as demoApplyUpdates,
  demoNativeCommandForKey,
  exactCount as demoExactCount,
  executeStatements as demoExecuteStatements,
  explainStatement as demoExplainStatement,
  loadMore as demoLoadMore,
  preflight,
  type ExecContext,
} from './demo/engine';
import {
  type CatalogDriftResult,
  type ConnectionProfile,
  type SavedRulePackInfo,
  type TableGroup,
  applyEditsBackend,
  cancelQueryBackend,
  checkCatalogDrift,
  clearQueryHistoryBackend,
  commitTxBackend,
  deleteSavedQueryBackend,
  deleteSnippetBackend,
  exactCountBackend,
  executeScriptBackend,
  expandUnionAllBackend,
  explainBackend,
  fetchAppInfo,
  getCapabilities,
  getGroupSchema,
  isWailsRuntime,
  listChildrenBackend,
  listConnections,
  listDatabases,
  listGroups,
  listJobsBackend,
  listQueryHistoryBackend,
  listSavedQueriesBackend,
  listSavedRulePacks,
  listSnippetsBackend,
  loadMoreKeysetBackend,
  mongoExplainBackend,
  mongoLoadMoreBackend,
  mongoRunBackend,
  openLocalSqlFileBackend,
  redisKeyspaceBackend,
  redisLoadMoreBackend,
  redisViewKeyBackend,
  rollbackTxBackend,
  saveLocalSqlFileBackend,
  saveQueryBackend,
  saveSnippetBackend,
  searchCatalog,
  syncCatalog,
} from './api/client';
import { selectTemplate } from './lib/templates';
import { getT, setOsLocaleFallback, translate, useI18n } from './i18n';
import { pgSqlNamespace, splitPgScope } from './lib/cell';
import { type Statement, classifyRedisScript, extractRedisCommandKey, formatSQL, lineOf, logicalTableIn, parseShardHint, quoteRedisArg, splitStatements, statementKind, unionAllSQL } from './lib/sql';
import type {
  ApplyMutationItem,
  CapabilityManifest,
  CatalogPath,
  CustomSnippet,
  Doc,
  ExecOutcome,
  HistoryEntry,
  InspectTarget,
  Job,
  Message,
  OverviewSubTab,
  PendingEdit,
  PendingUndoAction,
  QueryRunState,
  ResultSet,
  ResultsView,
  SavedQuery,
  SelectionStats,
} from './types';

// ---------- persistence ----------

function load<T>(key: string, fallback: T): T {
  try {
    const raw = localStorage.getItem(key);
    return raw ? (JSON.parse(raw) as T) : fallback;
  } catch {
    return fallback;
  }
}

function save(key: string, value: unknown) {
  try {
    localStorage.setItem(key, JSON.stringify(value));
  } catch {
    // Storage unavailable
  }
}

function makeDemoSql(): string {
  return `${getT()('app.demoDocComment1')}
/*+ SHARD(channel_id=101, start_date=20261201, end_date=20261207) */
SELECT id, channel_id, status, amount, created_at, note
FROM @biz_detail_log
WHERE status = 'pending'
ORDER BY id DESC
LIMIT 200;

SELECT COUNT(*) FROM sys_config;
`;
}

const DEMO_SQL_2 = `/*+ SHARD(user_id=1000037) */
SELECT id, user_id, tx_type, amount, created_at
FROM @wallet_transactions
WHERE created_at >= '2026-12-01'
ORDER BY id DESC
LIMIT 200;
`;

function initialDocs(): Doc[] {
  const stored = load<Doc[]>('tf.docs', []);
  if (stored.length) return stored;
  const demoSql = makeDemoSql();
  return [
    { id: 'ov1', kind: 'overview', title: 'prod-mysql-01', connId: 'prod-mysql-01', db: 'app_db', sql: '', savedSql: '', overviewSubTab: 'overview' },
    { id: 'q1', kind: 'query', title: getT()('app.demoDocTitle1'), connId: 'prod-mysql-01', db: 'app_db', sql: demoSql, savedSql: demoSql, limit: 200, txMode: 'auto' },
    { id: 'q2', kind: 'query', title: 'Query 2', connId: 'staging-pg', db: 'app', sql: DEMO_SQL_2, savedSql: DEMO_SQL_2, limit: 200, txMode: 'auto' },
  ];
}

const EMPTY_RUN: QueryRunState = { running: false, outcome: null, view: { kind: 'result', index: 0 }, pending: {}, pendingDeletes: {}, pendingUndo: {} };

const UI_ZOOM_STEPS = [80, 90, 100, 110, 115, 125, 135, 150] as const;

function normalizeUiZoom(v: unknown): number {
  const n = typeof v === 'number' ? v : Number(v);
  if (!Number.isFinite(n)) return 100;
  return Math.max(80, Math.min(150, Math.round(n)));
}

function stepUiZoom(cur: number, dir: 1 | -1): number {
  if (dir > 0) {
    const next = UI_ZOOM_STEPS.find((s) => s > cur);
    return next ?? UI_ZOOM_STEPS[UI_ZOOM_STEPS.length - 1];
  }
  for (let i = UI_ZOOM_STEPS.length - 1; i >= 0; i--) {
    if (UI_ZOOM_STEPS[i] < cur) return UI_ZOOM_STEPS[i];
  }
  return UI_ZOOM_STEPS[0];
}

function applyZoomToRuntime(pct: number) {
  if (isWailsRuntime()) {
    void WailsWindow.SetZoom(pct / 100).catch(() => {});
  }
}

function copyText(text: string): Promise<void> {
  if (navigator.clipboard?.writeText) return navigator.clipboard.writeText(text).catch(() => fallbackCopy(text));
  fallbackCopy(text);
  return Promise.resolve();
}

function fallbackCopy(text: string) {
  const ta = document.createElement('textarea');
  ta.value = text;
  ta.style.position = 'fixed';
  ta.style.opacity = '0';
  document.body.appendChild(ta);
  ta.select();
  document.execCommand('copy');
  ta.remove();
}

function triggerSqlDownload(filename: string, content: string) {
  const blob = new Blob([content], { type: 'text/plain;charset=utf-8' });
  const url = URL.createObjectURL(blob);
  const a = document.createElement('a');
  a.href = url;
  a.download = filename;
  document.body.appendChild(a);
  a.click();
  a.remove();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}

function sanitizeSqlFilename(title: string, dialect?: string): string {
  const ext = dialect === 'redis' ? '.redis' : dialect === 'mongodb' ? '.js' : '.sql';
  const base = (title || 'query').trim().replace(/[\\/:*?"<>|]+/g, '_');
  if (/\.(sql|redis|js|mql|txt)$/i.test(base)) return base;
  return `${base || 'query'}${ext}`;
}

function viewAfterRun(o: ExecOutcome): ResultsView {
  if (o.messages.some((m) => m.level === 'error') || o.resultSets.length === 0) return { kind: 'messages' };
  return { kind: 'result', index: 0 };
}

function profileToConnInfo(p: ConnectionProfile): ConnectionInfo {
  if (p.dialect === 'postgres') {
    const defDb =
      (p.database && p.database !== 'public' ? p.database : '') ||
      p.databases?.find((d) => d && d !== 'public') ||
      'postgres';
    const rawDbs = (p.databases ?? []).filter(Boolean);
    const cleanedDbs = rawDbs.length === 1 && rawDbs[0] === 'public' ? [] : rawDbs;
    const dbs = cleanedDbs.length > 0 ? (cleanedDbs.includes(defDb) ? cleanedDbs : [defDb, ...cleanedDbs]) : [defDb];
    return {
      id: p.id,
      name: p.name,
      dialect: p.dialect,
      env: p.env,
      host: `${p.host}:${p.port}`,
      serverVersion: p.serverVersion || p.dialect.toUpperCase(),
      readOnly: p.readOnly,
      databases: dbs,
      defaultDatabase: defDb,
    };
  }
  const defaultDb = p.dialect === 'sqlite' ? 'main' : p.dialect === 'mongodb' ? 'test' : p.dialect === 'redis' ? 'db0' : '';
  const dbs = p.databases?.length ? p.databases : p.database ? [p.database] : [defaultDb];
  const rawUri = p.mongo?.uri || p.redis?.uri || '';
  const maskedUri = rawUri ? rawUri.replace(/\/\/([^:/@]*):([^@]+)@/, '//$1:***@') : '';
  return {
    id: p.id,
    name: p.name,
    dialect: p.dialect,
    env: p.env,
    host: p.dialect === 'sqlite' ? p.sqlite?.filePath || p.host : (p.dialect === 'mongodb' || p.dialect === 'redis') && maskedUri ? maskedUri : `${p.host}:${p.port}`,
    serverVersion: p.serverVersion || p.dialect.toUpperCase(),
    readOnly: p.readOnly,
    databases: dbs.filter(Boolean),
  };
}

function buildGroupMatcher(g: TableGroup): RegExp {
  const base = g.key.replace(/^@/, '').replace(/_\*$/, '');
  const esc = base.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
  if (g.kind === 'rule' && g.groupPattern) {
    const cleaned = g.groupPattern.replace(/^\(\?[a-zA-Z-]+\)/, '');
    try {
      return new RegExp(cleaned, 'i');
    } catch {
      return new RegExp(`^${esc}(?:_|$)`, 'i');
    }
  }
  if (g.kind === 'auto' || g.key.endsWith('_*')) {
    return new RegExp(`^${esc}(_[0-9][0-9.]*)+$`, 'i');
  }
  return new RegExp(`^${esc}$`, 'i');
}

function backendGroupToInfo(g: TableGroup): GroupInfo {
  return {
    key: g.key,
    displayName: g.displayName || g.key,
    kind: g.kind || (g.count > 1 ? 'auto' : 'single'),
    ruleId: g.ruleId,
    count: g.count,
    templateName: g.templateName,
    namePattern: g.key,
    matcher: buildGroupMatcher(g),
    columns: (g.columns ?? []).map((c) => ({ name: c.name, type: c.type, pk: c.pk, nullable: c.nullable })),
    indexes: [],
    route: g.route,
    estimatedRows: g.estimatedRows ?? 0,
    dataBytes: 0,
    indexBytes: 0,
    noPK: g.noPK,
    badges: g.badges,
    collectionType: g.collectionType,
    hasValidator: g.hasValidator,
    validationLevel: g.validationLevel,
    indexCount: g.indexCount,
  };
}

export default function App() {
  const { locale, setPreference, t } = useI18n();
  const [theme, setTheme] = useState<'dark' | 'light'>(() =>
    load('tf.theme', window.matchMedia?.('(prefers-color-scheme: light)').matches ? 'light' : 'dark')
  );
  const [realProfiles, setRealProfiles] = useState<ConnectionProfile[]>([]);
  const [catalogGroups, setCatalogGroups] = useState<Record<string, GroupInfo[]>>({});
  const [loadedDbs, setLoadedDbs] = useState<Set<string>>(() => new Set());
  const [syncingDbs, setSyncingDbs] = useState<Set<string>>(() => new Set());
  const [refreshingConns, setRefreshingConns] = useState<Set<string>>(() => new Set());
  const [pgSchemasByDb, setPgSchemasByDb] = useState<Record<string, string[]>>({});
  const [loadingPgDbs, setLoadingPgDbs] = useState<Set<string>>(() => new Set());
  const [driftByDb, setDriftByDb] = useState<Record<string, CatalogDriftResult>>({});
  const [dismissedDrift, setDismissedDrift] = useState<Record<string, string>>(() => load('tf.drift.dismissed', {}));
  const [mutedDriftDbs, setMutedDriftDbs] = useState<string[]>(() => load('tf.drift.muted', []));
  const [diffTarget, setDiffTarget] = useState<{ connId: string; connName: string; db: string } | null>(null);
  const [redisKeyspace, setRedisKeyspace] = useState<Record<string, Record<string, number>>>({});
  const [dbSizesByConn, setDbSizesByConn] = useState<Record<string, Record<string, number>>>({});
  const [createRedisKeyTarget, setCreateRedisKeyTarget] = useState<{ connId: string; db: string; initialPrefix?: string } | null>(null);
  const [redisScanBackByDoc, setRedisScanBackByDoc] = useState<Record<string, { sql: string; outcome: ExecOutcome; editorCollapsed?: boolean }>>({});
  const [docs, setDocs] = useState<Doc[]>(initialDocs);
  const docsRef = useRef(docs);
  docsRef.current = docs;
  const [activeId, setActiveId] = useState<string>(() => {
    const storedActive = load<string>('tf.active', '');
    if (storedActive) return storedActive;
    const storedDocs = load<Doc[]>('tf.docs', []);
    return storedDocs.length > 0 ? storedDocs[0].id : 'ov1';
  });
  const activeIdRef = useRef(activeId);
  activeIdRef.current = activeId;
  const [runs, setRuns] = useState<Record<string, QueryRunState>>({});
  const [history, setHistory] = useState<HistoryEntry[]>(() => load('tf.history', []));
  const [recent, setRecent] = useState<RecentTable[]>(() => load('tf.recent', []));
  const layout0 = useMemo(() => load('tf.layout', { side: 'explorer' as SidePanel | null, sideWidth: 300, editorHeight: 280 }), []);
  const [side, setSide] = useState<SidePanel | null>(layout0.side);
  const lastSideRef = useRef<SidePanel>(layout0.side ?? 'explorer');
  if (side) lastSideRef.current = side;
  const [uiDensity, setUiDensity] = useState<UiDensity>(() =>
    load<string>('tf.uiDensity', 'compact') === 'comfortable' ? 'comfortable' : 'compact'
  );
  const [prefsOpen, setPrefsOpen] = useState(false);
  const [routeDrawerOpen, setRouteDrawerOpen] = useState(false);
  const lastDocByModeRef = useRef<Partial<Record<WorkspaceMode, string>>>({});
  const [sideWidth, setSideWidth] = useState(layout0.sideWidth);
  const [editorHeight, setEditorHeight] = useState(layout0.editorHeight);
  const [uiZoom, setUiZoomState] = useState<number>(() => normalizeUiZoom(load('tf.uiZoom', 100)));
  const [desktopRuntime, setDesktopRuntime] = useState<boolean>(() => isWailsRuntime());
  const uiZoomRef = useRef(uiZoom);
  uiZoomRef.current = uiZoom;
  const lastWheelZoomAtRef = useRef(0);
  const [viewportWidth, setViewportWidth] = useState<number>(() => (typeof window !== 'undefined' ? window.innerWidth : 1280));
  const [workspaceHeight, setWorkspaceHeight] = useState<number>(() =>
    typeof window !== 'undefined' ? Math.max(320, window.innerHeight - 105) : 640
  );
  const [cursor, setCursor] = useState<CursorInfo>({ line: 1, col: 1, selectedChars: 0, statement: null, statementCount: 0 });
  const [selStats, setSelStats] = useState<SelectionStats | null>(null);
  const [quick, setQuick] = useState<string | null>(null);
  const [confirm, setConfirm] = useState<WriteRequest | null>(null);
  const [confirmDialog, setConfirmDialog] = useState<ConfirmDialogRequest | null>(null);
  const [savedQueries, setSavedQueries] = useState<SavedQuery[]>(() => load('tf.demo.savedQueries', []));
  const [customSnippets, setCustomSnippets] = useState<CustomSnippet[]>(() => load('tf.demo.snippets', []));
  const [saveQueryModal, setSaveQueryModal] = useState<{
    docId?: string;
    editingQuery?: SavedQuery;
    afterSaveCloseId?: string;
  } | null>(null);
  const [snippetModal, setSnippetModal] = useState<SnippetModalInitial | null>(null);
  const [librarySaving, setLibrarySaving] = useState(false);
  const sqlFileInputRef = useRef<HTMLInputElement | null>(null);
  const [connModalOpen, setConnModalOpen] = useState(false);
  const [connEditId, setConnEditId] = useState<string | null>(null);
  const [containerDetailTarget, setContainerDetailTarget] = useState<{ connId: string; path: CatalogPath } | null>(null);
  const [createContainerTarget, setCreateContainerTarget] = useState<{ connId: string; kind: 'database' | 'schema' | 'collection'; catalog?: string } | null>(null);
  const [exportTarget, setExportTarget] = useState<{ sql: string; tableName?: string } | null>(null);
  const [toast, setToast] = useState<string | null>(null);
  const [reveal, setReveal] = useState<RevealRequest | null>(null);
  const [autoRun, setAutoRun] = useState<string | null>(null);
  const [dragging, setDragging] = useState<'x' | 'y' | null>(null);
  const [capabilitiesByConn, setCapabilitiesByConn] = useState<Record<string, CapabilityManifest>>({});
  const [jobs, setJobs] = useState<Job[]>([]);
  const [bottomDockTab, setBottomDockTab] = useState<BottomDockTab>(null);
  const [savedRulePacks, setSavedRulePacks] = useState<SavedRulePackInfo[]>([]);
  const [mongoUiByDoc, setMongoUiByDoc] = useState<Record<string, { mode: 'mql' | 'pipeline' | 'code'; readPref: string; maxTimeMs: number; filterBarCollapsed?: boolean }>>({});
  const [mongoDocModal, setMongoDocModal] = useState<{
    connId: string;
    db: string;
    collection: string;
    mode: 'insertOne' | 'replaceOne';
    selectedDocEjson?: string;
    group?: GroupInfo;
  } | null>(null);
  const [mongoCreateIdxModal, setMongoCreateIdxModal] = useState<{
    connId: string;
    db: string;
    collection: string;
    fields?: string[];
  } | null>(null);
  const [mongoCollActionModal, setMongoCollActionModal] = useState<{
    connId: string;
    db: string;
    collection: string;
    action: 'rename' | 'duplicate' | 'createView' | 'validate' | 'compact' | 'clear' | 'drop';
  } | null>(null);
  const [dirtyRuleDocs, setDirtyRuleDocs] = useState<Set<string>>(() => new Set());
  const dirtyRuleDocsRef = useRef(dirtyRuleDocs);
  dirtyRuleDocsRef.current = dirtyRuleDocs;

  const editorRef = useRef<SqlEditorHandle | null>(null);
  const aborts = useRef(new Map<string, { ctrl: AbortController; runId: string }>());
  const workspaceRef = useRef<HTMLDivElement | null>(null);
  const syncedOnceRef = useRef<Set<string>>(new Set());
  const syncingRef = useRef<Set<string>>(new Set());
  const lastDriftCheckRef = useRef<Map<string, number>>(new Map());
  const catalogGroupsRef = useRef(catalogGroups);
  catalogGroupsRef.current = catalogGroups;
  const schemaInFlightRef = useRef(new Map<string, Promise<ColumnInfo[]>>());
  const schemaFailAtRef = useRef(new Map<string, number>());
  const pgSchemasByDbRef = useRef(pgSchemasByDb);
  pgSchemasByDbRef.current = pgSchemasByDb;
  const pgSchemasInFlightRef = useRef(new Map<string, Promise<string[]>>());
  const pgDbsBootstrappedRef = useRef<Set<string>>(new Set());
  const hydratedRedisDocsRef = useRef<Set<string>>(new Set());
  const dismissedDriftRef = useRef(dismissedDrift);
  dismissedDriftRef.current = dismissedDrift;
  const mutedDriftRef = useRef(mutedDriftDbs);
  mutedDriftRef.current = mutedDriftDbs;

  const demoMode = realProfiles.length === 0;
  const connections: ConnectionInfo[] = useMemo(
    () => (demoMode ? DEMO_CONNECTIONS : realProfiles.map(profileToConnInfo)),
    [demoMode, realProfiles]
  );

  const connById = useCallback(
    (id: string): ConnectionInfo => connections.find((c) => c.id === id) ?? connections[0],
    [connections]
  );

  const groupsForDb = useCallback(
    (connId: string, db: string): GroupInfo[] => {
      if (demoMode) return demoGroupsFor(db);
      return catalogGroups[`${connId}:${db}`] ?? [];
    },
    [demoMode, catalogGroups, locale]
  );

  const doc = docs.find((d) => d.id === activeId) ?? docs[0];
  const lastQueryId = useRef(doc.kind === 'query' ? doc.id : docs.find((d) => d.kind === 'query')?.id ?? '');
  if (doc.kind === 'query') lastQueryId.current = doc.id;
  const editorDoc = docs.find((d) => d.id === lastQueryId.current) ?? doc;
  const conn = connById(doc.connId);

  const refreshRedisKeyspace = useCallback(
    async (connId: string) => {
      if (!connId) return;
      if (demoMode) {
        setRedisKeyspace((prev) => ({ ...prev, [connId]: demoRedisKeyspace(connId) }));
        return;
      }
      try {
        const counts = await redisKeyspaceBackend(connId);
        if (counts) {
          setRedisKeyspace((prev) => ({ ...prev, [connId]: counts }));
        }
      } catch {
        // ignore transient keyspace failures
      }
    },
    [demoMode]
  );

  useEffect(() => {
    if (conn.dialect === 'redis' && !redisKeyspace[conn.id]) {
      void refreshRedisKeyspace(conn.id);
    }
  }, [conn.dialect, conn.id, redisKeyspace, refreshRedisKeyspace]);
  const groups = useMemo(() => groupsForDb(doc.connId, doc.db), [groupsForDb, doc.connId, doc.db]);
  const editorConn = connById(editorDoc.connId);
  const editorGroups = useMemo(() => groupsForDb(editorDoc.connId, editorDoc.db), [groupsForDb, editorDoc.connId, editorDoc.db]);
  const run = runs[doc.id] ?? EMPTY_RUN;
  const isQuery = doc.kind === 'query';

  // Per-Tab execution guardrails (P0-3 fix)
  const docLimit = doc.limit ?? 200;
  const docTxMode = doc.txMode ?? 'auto';
  const docIncludePlan = doc.includePlan ?? false;
  const docResultsHidden = doc.resultsHidden ?? false;
  const isRedisCollapsed = conn.dialect === 'redis' && (doc.editorCollapsed ?? false) && !docResultsHidden;
  const canCollapseRedisEditor = conn.dialect === 'redis' && !docResultsHidden && !doc.sql.trim().includes('\n');
  const singleRedisResultSet =
    conn.dialect === 'redis' &&
    (run.outcome?.resultSets?.length ?? 0) === 1 &&
    run.outcome?.resultSets?.[0]?.redisKey &&
    run.outcome.resultSets[0].redisKey.type !== 'none'
      ? run.outcome.resultSets[0]
      : undefined;
  const isSingleRedisKeyView = Boolean(singleRedisResultSet);
  const hideTopRedisCommandBar =
    isRedisCollapsed &&
    (isSingleRedisKeyView || (run.running && !run.outcome && !doc.redisCmdBarOpen));

  const getMongoUi = useCallback(
    (d: Doc, c: ConnectionInfo) =>
      mongoUiByDoc[d.id] ?? { mode: 'mql' as const, readPref: '', maxTimeMs: c.readOnly ? 10000 : 30000 },
    [mongoUiByDoc]
  );

  const patchMongoUi = useCallback(
    (docId: string, c: ConnectionInfo, patch: Partial<{ mode: 'mql' | 'pipeline' | 'code'; readPref: string; maxTimeMs: number; filterBarCollapsed?: boolean }>) => {
      setMongoUiByDoc((prev) => {
        const cur = prev[docId] ?? { mode: 'mql' as const, readPref: '', maxTimeMs: c.readOnly ? 10000 : 30000 };
        return { ...prev, [docId]: { ...cur, ...patch } };
      });
    },
    []
  );

  const patchDoc = useCallback((id: string, fn: (d: Doc) => Doc) => {
    setDocs((ds) => ds.map((d) => (d.id === id ? fn(d) : d)));
  }, []);

  const setRuleDocDirty = useCallback((docId: string, dirty: boolean) => {
    setDirtyRuleDocs((prev) => {
      if (prev.has(docId) === dirty) return prev;
      const next = new Set(prev);
      if (dirty) next.add(docId);
      else next.delete(docId);
      return next;
    });
  }, []);

  const refreshSavedRulePacks = useCallback(async () => {
    try {
      const packs = await listSavedRulePacks();
      setSavedRulePacks(Array.isArray(packs) ? packs : []);
    } catch {
      // Standalone preview or backend unavailable
    }
  }, []);

  // ---------- load real connections & history from Go SQLite ----------

  const refreshConnections = useCallback(async () => {
    try {
      const list = await listConnections();
      setRealProfiles(list);
      if (list.length > 0) {
        const first = list[0];
        const firstScope =
          first.dialect === 'postgres'
            ? splitPgScope('', first.database || first.databases?.[0] || 'postgres', first.databases).canonical
            : first.database || first.databases?.[0] || (first.dialect === 'sqlite' ? 'main' : first.dialect === 'redis' ? 'db0' : '');
        setDocs((prev) => {
          let changed = false;
          const next = prev.map((d) => {
            if (d.kind === 'overview' && !list.some((p) => p.id === d.connId)) {
              changed = true;
              return { ...d, connId: first.id, db: firstScope, title: first.name };
            }
            return d;
          });
          return changed ? next : prev;
        });
        const hist = await listQueryHistoryBackend(200).catch(() => []);
        if (hist.length > 0) setHistory(hist);
        void refreshSavedRulePacks();
      } else {
        setSavedRulePacks([]);
      }
    } catch {
      // Standalone Vite preview without backend stays in demoMode cleanly.
    }
  }, [refreshSavedRulePacks]);

  useEffect(() => {
    void refreshConnections();
    void fetchAppInfo().then((info) => {
      setOsLocaleFallback(info.osLocale ?? null, info.mode === 'desktop');
      if (info.mode === 'desktop') {
        setDesktopRuntime(true);
        applyZoomToRuntime(uiZoomRef.current);
      }
    });
  }, [refreshConnections]);

  const refreshSqlLibrary = useCallback(async () => {
    if (demoMode) {
      setSavedQueries(load('tf.demo.savedQueries', []));
      setCustomSnippets(load('tf.demo.snippets', []));
      return;
    }
    try {
      const [sq, sn] = await Promise.all([listSavedQueriesBackend(), listSnippetsBackend()]);
      setSavedQueries(sq);
      setCustomSnippets(sn);
    } catch {
      // ignore transient startup failure
    }
  }, [demoMode]);

  useEffect(() => {
    void refreshSqlLibrary();
  }, [refreshSqlLibrary]);

  // Load cached SQLite catalog groups; if a real database has never been synced yet, auto-sync it once.
  const loadGroupsFromCache = useCallback(async (connId: string, db: string): Promise<GroupInfo[]> => {
    const list = await listGroups(connId, db);
    const mapped = list.map(backendGroupToInfo);
    const key = `${connId}:${db}`;
    setCatalogGroups((prev) => {
      const existingByKey = new Map((prev[key] ?? []).map((g) => [g.key, g]));
      const merged = mapped.map((g) => {
        const old = existingByKey.get(g.key);
        if (!old) return g;
        return {
          ...g,
          columns: g.columns.length > 0 ? g.columns : old.columns,
          indexes: g.indexes.length > 0 ? g.indexes : old.indexes,
          noPK: g.columns.length > 0 ? g.noPK : old.noPK,
          estimatedRows: g.estimatedRows > 0 ? g.estimatedRows : old.estimatedRows,
          badges: g.badges ?? old.badges,
          collectionType: g.collectionType ?? old.collectionType,
          hasValidator: g.hasValidator ?? old.hasValidator,
          validationLevel: g.validationLevel ?? old.validationLevel,
          indexCount: g.indexCount ?? old.indexCount,
        };
      });
      return { ...prev, [key]: merged };
    });
    if (mapped.length > 0) {
      setLoadedDbs((prev) => {
        if (prev.has(key)) return prev;
        const next = new Set(prev);
        next.add(key);
        return next;
      });
    }
    return mapped;
  }, []);

  const checkDriftFor = useCallback(async (connId: string, db: string, force = false) => {
    if (!connId || !db) return;
    const key = `${connId}:${db}`;
    if (syncingRef.current.has(key)) return;
    if (!force && mutedDriftRef.current.includes(key)) return;
    const now = Date.now();
    const last = lastDriftCheckRef.current.get(key) ?? 0;
    if (!force && now - last < 600_000) return;
    lastDriftCheckRef.current.set(key, now);
    try {
      const res = await checkCatalogDrift(connId, db);
      if (res.changed) {
        // Respect persisted dismissal for this exact remote fingerprint unless user ran DDL (force).
        if (!force && res.remoteFingerprint && dismissedDriftRef.current[key] === res.remoteFingerprint) {
          return;
        }
        setDriftByDb((prev) => ({ ...prev, [key]: res }));
      } else {
        setDriftByDb((prev) => {
          if (!prev[key]) return prev;
          const next = { ...prev };
          delete next[key];
          return next;
        });
      }
    } catch {
      // Quietly ignore transient drift check errors so we never interrupt normal browsing.
    }
  }, []);

  const dismissDriftFor = useCallback((connId: string, db: string, fingerprint?: string) => {
    const key = `${connId}:${db}`;
    setDriftByDb((prev) => {
      if (!prev[key]) return prev;
      const next = { ...prev };
      delete next[key];
      return next;
    });
    if (fingerprint) {
      setDismissedDrift((prev) => {
        const next = { ...prev, [key]: fingerprint };
        save('tf.drift.dismissed', next);
        return next;
      });
    }
  }, []);

  const toggleMuteDrift = useCallback((connId: string, db: string, mute: boolean) => {
    const key = `${connId}:${db}`;
    setMutedDriftDbs((prev) => {
      const next = mute ? Array.from(new Set([...prev, key])) : prev.filter((k) => k !== key);
      save('tf.drift.muted', next);
      return next;
    });
    if (mute) {
      setDriftByDb((prev) => {
        if (!prev[key]) return prev;
        const next = { ...prev };
        delete next[key];
        return next;
      });
    }
  }, []);

  const handleRefreshDatabases = useCallback(
    async (connId: string) => {
      if (!connId) return;
      setRefreshingConns((prev) => {
        const next = new Set(prev);
        next.add(connId);
        return next;
      });
      setPgSchemasByDb((prev) => {
        const next = { ...prev };
        for (const k of Object.keys(next)) {
          if (k.startsWith(`${connId}:`)) delete next[k];
        }
        return next;
      });
      try {
        const dbs = await listDatabases(connId);
        setRealProfiles((prev) => prev.map((p) => (p.id === connId ? { ...p, databases: dbs } : p)));
        if (dbs.length > 0) {
          const tc = realProfiles.find((p) => p.id === connId);
          const isPg = tc?.dialect === 'postgres';
          if (tc?.dialect === 'redis') void refreshRedisKeyspace(connId);
          const fallbackScope = isPg ? `${dbs[0]}/public` : dbs[0];
          setDocs((ds) => ds.map((d) => (d.connId === connId && !d.db ? { ...d, db: fallbackScope } : d)));
          notify(t('app.refreshedDbs', { count: dbs.length }));
        } else {
          notify(t('app.noVisibleDbs'));
        }
      } catch (e) {
        notify(t('app.fetchDbsFailed', { error: e instanceof Error ? e.message : String(e) }));
      } finally {
        setRefreshingConns((prev) => {
          if (!prev.has(connId)) return prev;
          const next = new Set(prev);
          next.delete(connId);
          return next;
        });
      }
    },
    [realProfiles, t]
  );

  const ensurePgSchemas = useCallback(
    async (connId: string, pgDb: string, force = false): Promise<string[]> => {
      if (demoMode || !connId || !pgDb) return [];
      const key = `${connId}:${pgDb}`;
      if (!force) {
        const cached = pgSchemasByDbRef.current[key];
        if (cached && cached.length > 0) return cached;
      }
      const inflight = pgSchemasInFlightRef.current.get(key);
      if (inflight) return inflight;

      setLoadingPgDbs((prev) => {
        const next = new Set(prev);
        next.add(key);
        return next;
      });
      const p = (async () => {
        try {
          const nodes = await listChildrenBackend(connId, { catalog: pgDb });
          const schemas = (nodes ?? []).map((n) => n.path?.namespace || n.displayName).filter(Boolean);
          const resolved = schemas.length > 0 ? schemas : ['public'];
          setPgSchemasByDb((prev) => ({ ...prev, [key]: resolved }));
          return resolved;
        } catch (e) {
          if (force) {
            notify(t('app.fetchPgSchemasFailed', { db: pgDb, error: e instanceof Error ? e.message : String(e) }));
          }
          return pgSchemasByDbRef.current[key] ?? ['public'];
        } finally {
          pgSchemasInFlightRef.current.delete(key);
          setLoadingPgDbs((prev) => {
            if (!prev.has(key)) return prev;
            const next = new Set(prev);
            next.delete(key);
            return next;
          });
        }
      })();
      pgSchemasInFlightRef.current.set(key, p);
      return p;
    },
    [demoMode, t]
  );

  const syncDbCatalog = useCallback(
    async (connId: string, db: string, opts?: { refreshDbList?: boolean; silentStart?: boolean }) => {
      if (!connId || !db) return;
      const key = `${connId}:${db}`;
      if (syncingRef.current.has(key)) return;
      syncingRef.current.add(key);
      syncedOnceRef.current.add(key);
      setSyncingDbs((prev) => {
        const next = new Set(prev);
        next.add(key);
        return next;
      });
      if (!opts?.silentStart) {
        notify(t('app.syncingCatalogToast', { db }));
      }
      try {
        if (opts?.refreshDbList) {
          const dbs = await listDatabases(connId).catch(() => null);
          if (dbs && dbs.length > 0) {
            setRealProfiles((prev) => prev.map((p) => (p.id === connId ? { ...p, databases: dbs } : p)));
          }
        }
        const res = await syncCatalog(connId, db);
        await loadGroupsFromCache(connId, db);
        if (connById(connId).dialect === 'redis') {
          void refreshRedisKeyspace(connId);
        }
        setLoadedDbs((prev) => {
          const next = new Set(prev);
          next.add(key);
          return next;
        });
        lastDriftCheckRef.current.set(key, Date.now());
        setDriftByDb((prev) => {
          if (!prev[key]) return prev;
          const next = { ...prev };
          delete next[key];
          return next;
        });
        setDismissedDrift((prev) => {
          if (!prev[key]) return prev;
          const next = { ...prev };
          delete next[key];
          save('tf.drift.dismissed', next);
          return next;
        });
        notify(t('app.syncedCatalogToast', { db, tables: res.totalTables.toLocaleString(locale), groups: res.totalGroups, ms: res.durationMs }));
      } catch (e) {
        syncedOnceRef.current.delete(key);
        notify(t('app.syncCatalogFailedToast', { db, error: e instanceof Error ? e.message : String(e) }));
      } finally {
        syncingRef.current.delete(key);
        setSyncingDbs((prev) => {
          if (!prev.has(key)) return prev;
          const next = new Set(prev);
          next.delete(key);
          return next;
        });
      }
    },
    [loadGroupsFromCache, locale, t]
  );

  const ensureDbLoaded = useCallback(
    async (connId: string, db: string) => {
      if (!connId || !db) return;
      const key = `${connId}:${db}`;
      if (syncingRef.current.has(key)) return;
      try {
        const cached = await loadGroupsFromCache(connId, db);
        if (cached.length === 0 && !syncedOnceRef.current.has(key)) {
          await syncDbCatalog(connId, db, { silentStart: false });
        } else if (cached.length > 0) {
          void checkDriftFor(connId, db);
        }
      } catch {
        if (!syncedOnceRef.current.has(key)) {
          await syncDbCatalog(connId, db, { silentStart: false });
        }
      }
    },
    [loadGroupsFromCache, syncDbCatalog, checkDriftFor]
  );

  const refreshJobs = useCallback(async () => {
    if (demoMode) return;
    try {
      const list = await listJobsBackend();
      setJobs(list);
    } catch {
      // ignore
    }
  }, [demoMode]);

  const trackJob = useCallback((job: Job) => {
    setJobs((prev) => {
      const idx = prev.findIndex((x) => x.id === job.id);
      if (idx >= 0) {
        const next = [...prev];
        next[idx] = job;
        return next;
      }
      return [job, ...prev].slice(0, 64);
    });
  }, []);

  useEffect(() => {
    if (demoMode) return;
    void refreshJobs();
    if (isWailsRuntime()) return;
    const es = new EventSource('/api/events');
    const onEv = (ev: MessageEvent) => {
      try {
        const parsed = JSON.parse(ev.data) as { job?: Job };
        if (parsed?.job) trackJob(parsed.job);
      } catch {
        // ignore
      }
    };
    es.addEventListener('job:progress', onEv);
    es.addEventListener('job:done', onEv);
    return () => es.close();
  }, [demoMode, refreshJobs, trackJob]);

  const prevLocaleRef = useRef(locale);
  useEffect(() => {
    if (prevLocaleRef.current === locale) return;
    prevLocaleRef.current = locale;
    setCapabilitiesByConn({});
    if (!demoMode && doc.connId && doc.db) {
      void loadGroupsFromCache(doc.connId, doc.db);
    }
  }, [locale, demoMode, doc.connId, doc.db, loadGroupsFromCache]);

  useEffect(() => {
    if (demoMode || !doc.connId || capabilitiesByConn[doc.connId]) return;
    getCapabilities(doc.connId)
      .then((cap) => setCapabilitiesByConn((prev) => ({ ...prev, [doc.connId]: cap })))
      .catch(() => {});
  }, [demoMode, doc.connId, capabilitiesByConn, locale]);

  useEffect(() => {
    if (demoMode || !doc.connId) return;
    const activeProfile = realProfiles.find((p) => p.id === doc.connId);
    if (!activeProfile || activeProfile.dialect !== 'postgres' || pgDbsBootstrappedRef.current.has(activeProfile.id)) return;
    pgDbsBootstrappedRef.current.add(activeProfile.id);
    void listDatabases(activeProfile.id)
      .then((dbs) => {
        if (dbs?.length) {
          setRealProfiles((prev) => prev.map((x) => (x.id === activeProfile.id ? { ...x, databases: dbs } : x)));
        }
      })
      .catch(() => {});
  }, [demoMode, doc.connId, realProfiles]);

  useEffect(() => {
    if (demoMode || conn.dialect !== 'postgres' || !doc.connId) return;
    const pg = splitPgScope(doc.db, conn.defaultDatabase, conn.databases);
    if (!doc.db || !doc.db.includes('/')) {
      patchDoc(doc.id, (d) => (d.connId === doc.connId && d.db !== pg.canonical ? { ...d, db: pg.canonical } : d));
    }
    void ensurePgSchemas(doc.connId, pg.database);
  }, [demoMode, conn.dialect, conn.defaultDatabase, conn.databases, doc.id, doc.connId, doc.db, ensurePgSchemas, patchDoc]);

  useEffect(() => {
    if (!demoMode && doc.connId && doc.db) {
      if (conn.dialect === 'postgres' && !doc.db.includes('/')) return;
      void ensureDbLoaded(doc.connId, doc.db);
    }
  }, [demoMode, conn.dialect, doc.connId, doc.db, ensureDbLoaded]);

  // ---------- effects: theme & persistence ----------

  useEffect(() => {
    document.documentElement.dataset.theme = theme;
    save('tf.theme', theme);
  }, [theme]);

  useEffect(() => {
    document.documentElement.dataset.density = uiDensity;
    save('tf.uiDensity', uiDensity);
  }, [uiDensity]);

  useEffect(() => {
    const t = setTimeout(() => save('tf.docs', docs), 300);
    return () => clearTimeout(t);
  }, [docs]);

  useEffect(() => save('tf.active', activeId), [activeId]);
  useEffect(() => save('tf.history', history.slice(0, 200)), [history]);
  useEffect(() => save('tf.recent', recent.slice(0, 20)), [recent]);
  useEffect(() => save('tf.layout', { side, sideWidth, editorHeight }), [side, sideWidth, editorHeight]);
  useEffect(() => {
    save('tf.uiZoom', uiZoom);
    applyZoomToRuntime(uiZoom);
  }, [uiZoom]);

  useEffect(() => {
    const onResize = () => {
      setViewportWidth(window.innerWidth);
      if (!workspaceRef.current || workspaceRef.current.clientHeight <= 0) {
        setWorkspaceHeight(Math.max(320, window.innerHeight - 105));
      }
    };
    window.addEventListener('resize', onResize);
    return () => window.removeEventListener('resize', onResize);
  }, []);

  useEffect(() => {
    const el = workspaceRef.current;
    if (!el || typeof ResizeObserver === 'undefined') return;
    const update = () => {
      const h = el.clientHeight;
      if (h > 0) setWorkspaceHeight(h);
    };
    update();
    const ro = new ResizeObserver(update);
    ro.observe(el);
    return () => ro.disconnect();
  }, [isQuery]);

  useEffect(() => {
    if (!toast) return;
    const t = setTimeout(() => setToast(null), 2400);
    return () => clearTimeout(t);
  }, [toast]);

  useEffect(() => {
    setSelStats(null);
    if (isQuery) setTimeout(() => editorRef.current?.focus(), 0);
  }, [activeId, isQuery]);

  // ---------- helpers ----------

  const notify = (text: string) => setToast(text);

  const setUiZoom = useCallback(
    (pct: number, showToast = false) => {
      const next = normalizeUiZoom(pct);
      setUiZoomState(next);
      if (showToast) {
        setToast(t('app.zoomToast', { pct: next }));
      }
    },
    [t]
  );

  const zoomIn = useCallback(() => {
    setUiZoom(stepUiZoom(uiZoomRef.current, 1), true);
  }, [setUiZoom]);

  const zoomOut = useCallback(() => {
    setUiZoom(stepUiZoom(uiZoomRef.current, -1), true);
  }, [setUiZoom]);

  const zoomReset = useCallback(() => {
    setUiZoom(100, true);
  }, [setUiZoom]);

  const zoomActionsRef = useRef({ zoomIn, zoomOut, zoomReset });
  zoomActionsRef.current = { zoomIn, zoomOut, zoomReset };

  const patchRun = useCallback((docId: string, fn: (r: QueryRunState) => QueryRunState) => {
    setRuns((all) => ({ ...all, [docId]: fn(all[docId] ?? EMPTY_RUN) }));
  }, []);

  const ctxFor = (d: Doc, signal: AbortSignal, text = ''): ExecContext => ({
    conn: connById(d.connId),
    db: d.db,
    limit: d.limit ?? 200,
    signal,
    lineOf: (o) => lineOf(text, o),
  });

  const openDoc = (partial: Partial<Doc> & { title: string; kind?: Doc['kind'] }) => {
    const id = `d${Date.now().toString(36)}${Math.random().toString(36).slice(2, 6)}`;
    const base = doc;
    const targetConnId = partial.connId ?? base.connId;
    const targetConn = connById(targetConnId);
    const next: Doc = {
      id,
      kind: partial.kind ?? 'query',
      title: partial.title,
      connId: targetConnId,
      db: partial.db ?? base.db,
      sql: partial.sql ?? '',
      savedSql: partial.sql ?? '',
      savedQueryId: partial.savedQueryId,
      filePath: partial.filePath,
      // Safe per-tab defaults: PROD always starts at LIMIT 200 + auto-commit.
      limit: partial.limit ?? 200,
      txMode: targetConn.env === 'PROD' ? 'auto' : partial.txMode ?? 'auto',
      includePlan: false,
      resultsHidden: false,
      editorCollapsed: partial.editorCollapsed ?? false,
      inspectTarget: partial.inspectTarget,
      designerTarget: partial.designerTarget,
      schemaDiffScopeGroup: partial.schemaDiffScopeGroup,
      watchTarget: partial.watchTarget,
      monitorTarget: partial.monitorTarget,
    };
    setDocs((ds) => [...ds, next]);
    setActiveId(id);
    return id;
  };

  const newQuery = () => {
    const n = docs.filter((d) => d.kind === 'query').reduce((m, d) => Math.max(m, Number(/^Query (\d+)$/.exec(d.title)?.[1] ?? 0)), 1) + 1;
    openDoc({ title: `Query ${n}` });
  };

  const performCloseDoc = useCallback(
    (id: string) => {
      const currentDocs = docsRef.current;
      const d = currentDocs.find((x) => x.id === id);
      if (!d) return;
      setRuleDocDirty(id, false);
      if (!demoMode && d.kind === 'query') void rollbackTxBackend(id);
      const activeRun = aborts.current.get(id);
      if (activeRun) {
        activeRun.ctrl.abort();
        if (!demoMode) void cancelQueryBackend(activeRun.runId);
      }
      hydratedRedisDocsRef.current.delete(id);
      editorRef.current?.forget(id);
      setRuns(({ [id]: _drop, ...rest }) => rest);

      let nextActive: string | null = null;
      setDocs((prev) => {
        const closed = prev.find((x) => x.id === id) ?? d;
        const remaining = prev.filter((x) => x.id !== id);
        if (!remaining.some((x) => x.kind === 'query')) {
          remaining.push({
            id: `d${Date.now().toString(36)}`,
            kind: 'query',
            title: 'Query 1',
            connId: closed.connId,
            db: closed.db,
            sql: '',
            savedSql: '',
            limit: 200,
            txMode: 'auto',
          });
        }
        if (id === activeIdRef.current) {
          const i = prev.findIndex((x) => x.id === id);
          nextActive = (remaining[Math.min(i, remaining.length - 1)] ?? remaining[0]).id;
        }
        return remaining;
      });
      if (nextActive) setActiveId(nextActive);
    },
    [demoMode, setRuleDocDirty]
  );

  const closeCleanDocs = useCallback(() => {
    const cleanDocs = docsRef.current.filter((d) => {
      if (runs[d.id]?.txStatus?.active) return false;
      if (d.kind === 'query') return d.sql === d.savedSql;
      if (d.kind === 'rules') return !dirtyRuleDocsRef.current.has(d.id);
      return true;
    });
    if (cleanDocs.length === 0) return;
    const cleanSet = new Set(cleanDocs.map((d) => d.id));
    for (const d of cleanDocs) {
      setRuleDocDirty(d.id, false);
      if (!demoMode && d.kind === 'query') void rollbackTxBackend(d.id);
      const activeRun = aborts.current.get(d.id);
      if (activeRun) {
        activeRun.ctrl.abort();
        if (!demoMode) void cancelQueryBackend(activeRun.runId);
      }
      hydratedRedisDocsRef.current.delete(d.id);
      editorRef.current?.forget(d.id);
    }
    setRuns((prev) => {
      const next = { ...prev };
      for (const id of cleanSet) delete next[id];
      return next;
    });
    let nextActive: string | null = null;
    setDocs((prev) => {
      const remaining = prev.filter((x) => !cleanSet.has(x.id));
      if (!remaining.some((x) => x.kind === 'query')) {
        const baseDoc = prev.find((x) => x.id === activeIdRef.current) ?? prev[0];
        remaining.push({
          id: `d${Date.now().toString(36)}`,
          kind: 'query',
          title: 'Query 1',
          connId: baseDoc.connId,
          db: baseDoc.db,
          sql: '',
          savedSql: '',
          limit: 200,
          txMode: 'auto',
        });
      }
      if (!remaining.some((x) => x.id === activeIdRef.current)) {
        nextActive = remaining[0].id;
      }
      return remaining;
    });
    if (nextActive) setActiveId(nextActive);
  }, [runs, demoMode, setRuleDocDirty]);

  const closeOtherDocs = useCallback(
    (keepId: string) => {
      const others = docsRef.current.filter((d) => d.id !== keepId);
      const cleanOtherDocs = others.filter((d) => {
        if (runs[d.id]?.txStatus?.active) return false;
        if (d.kind === 'query') return d.sql === d.savedSql;
        if (d.kind === 'rules') return !dirtyRuleDocsRef.current.has(d.id);
        return true;
      });
      const cleanSet = new Set(cleanOtherDocs.map((d) => d.id));
      if (cleanSet.size > 0) {
        for (const d of cleanOtherDocs) {
          setRuleDocDirty(d.id, false);
          if (!demoMode && d.kind === 'query') void rollbackTxBackend(d.id);
          const activeRun = aborts.current.get(d.id);
          if (activeRun) {
            activeRun.ctrl.abort();
            if (!demoMode) void cancelQueryBackend(activeRun.runId);
          }
          hydratedRedisDocsRef.current.delete(d.id);
          editorRef.current?.forget(d.id);
        }
        setRuns((prev) => {
          const next = { ...prev };
          for (const id of cleanSet) delete next[id];
          return next;
        });
        setDocs((ds) => ds.filter((x) => !cleanSet.has(x.id)));
        setActiveId(keepId);
      }
      const firstDirty = others.find((d) => !cleanSet.has(d.id));
      if (firstDirty) {
        setActiveId(firstDirty.id);
        if (firstDirty.kind === 'query') {
          setConfirmDialog({
            title: t('app.unsavedQueryCloseTitle', { title: firstDirty.title }),
            message: t('app.unsavedQueryCloseDesc'),
            detail: firstDirty.sql.trim().slice(0, 260),
            tone: 'warn',
            confirmLabel: t('app.btnSaveAndClose'),
            confirmVariant: 'primary',
            secondaryLabel: t('app.btnDiscardAndClose'),
            secondaryVariant: 'danger',
            cancelLabel: t('app.btnCancel'),
            onConfirm: () => void saveDocRef.current(firstDirty.id, true),
            onSecondary: () => {
              performCloseDoc(firstDirty.id);
              setActiveId(keepId);
            },
          });
        } else {
          setConfirmDialog({
            title: t('app.unsavedRulesCloseTitle'),
            message: t('app.confirmCloseUnsavedRules', { title: firstDirty.title }),
            tone: 'warn',
            confirmLabel: t('app.btnDiscardAndClose'),
            confirmVariant: 'danger',
            cancelLabel: t('app.btnCancel'),
            onConfirm: () => {
              performCloseDoc(firstDirty.id);
              setActiveId(keepId);
            },
          });
        }
      }
    },
    [runs, demoMode, setRuleDocDirty, t, performCloseDoc]
  );

  const closeDoc = (id: string) => {
    const d = docs.find((x) => x.id === id);
    if (!d) return;
    const tabRun = runs[id];
    if (d.kind === 'query' && !d.savedQueryId && !d.filePath && d.sql.trim() === '' && !tabRun?.txStatus?.active) {
      performCloseDoc(id);
      return;
    }
    if (tabRun?.txStatus?.active) {
      setConfirmDialog({
        title: t('app.unsavedManualTxTitle', { title: d.title }),
        message: t('app.confirmCloseManualTx', { title: d.title }),
        tone: 'danger',
        confirmLabel: t('app.btnRollbackAndClose'),
        confirmVariant: 'danger',
        cancelLabel: t('app.btnCancel'),
        onConfirm: () => performCloseDoc(id),
      });
      return;
    }
    if (d.kind === 'query' && d.sql !== d.savedSql) {
      setConfirmDialog({
        title: t('app.unsavedQueryCloseTitle', { title: d.title }),
        message: t('app.unsavedQueryCloseDesc'),
        detail: d.sql.trim().slice(0, 260),
        tone: 'warn',
        confirmLabel: t('app.btnSaveAndClose'),
        confirmVariant: 'primary',
        secondaryLabel: t('app.btnDiscardAndClose'),
        secondaryVariant: 'danger',
        cancelLabel: t('app.btnCancel'),
        onConfirm: () => void saveDoc(d.id, true),
        onSecondary: () => performCloseDoc(id),
      });
      return;
    }
    if (d.kind === 'rules' && dirtyRuleDocsRef.current.has(id)) {
      setConfirmDialog({
        title: t('app.unsavedRulesCloseTitle'),
        message: t('app.confirmCloseUnsavedRules', { title: `${d.title}${d.db ? ` / ${d.db}` : ''}` }),
        tone: 'warn',
        confirmLabel: t('app.btnDiscardAndClose'),
        confirmVariant: 'danger',
        cancelLabel: t('app.btnCancel'),
        onConfirm: () => performCloseDoc(id),
      });
      return;
    }
    performCloseDoc(id);
  };

  const toolDocTitle = useCallback(
    (kind: Doc['kind'], connName: string, inspectTarget?: InspectTarget, table?: string): string | null => {
      if (kind === 'overview') return connName;
      if (kind === 'rules') return t('app.toolTitleRules', { conn: connName });
      if (kind === 'capacity') return t('app.toolTitleCapacity', { conn: connName });
      if (kind === 'monitor') return t('app.toolTitleMonitor', { conn: connName });
      if (kind === 'internals') return t('app.toolTitleInternals', { conn: connName });
      if (kind === 'schema-diff') return t('app.toolTitleSchemaDiff', { conn: connName });
      if (kind === 'designer') return t('app.toolTitleDesigner', { target: table || connName });
      if (kind === 'transfer') return t('app.toolTitleTransfer', { conn: connName });
      if (kind === 'audit') return t('app.toolTitleAudit');
      if (kind === 'mongo-watch') return t('app.tabTitleMongoWatch', { coll: table || connName });
      if (kind === 'inspector') {
        return inspectTarget ? t('app.toolTitleInspectTarget', { target: inspectTarget.name }) : t('app.toolTitleInspector', { conn: connName });
      }
      return null;
    },
    [t]
  );

  useEffect(() => {
    const enTitle1 = translate('en', 'app.demoDocTitle1');
    const zhTitle1 = translate('zh-CN', 'app.demoDocTitle1');
    const enComment1 = translate('en', 'app.demoDocComment1');
    const zhComment1 = translate('zh-CN', 'app.demoDocComment1');
    const nextTitle1 = t('app.demoDocTitle1');
    const nextSql1 = makeDemoSql();
    let syncActiveQ1 = false;
    setDocs((ds) => {
      let changed = false;
      const next = ds.map((d) => {
        if (d.kind === 'query') {
          if (
            d.id === 'q1' &&
            d.sql === d.savedSql &&
            (d.title === enTitle1 || d.title === zhTitle1) &&
            (d.sql.startsWith(enComment1) || d.sql.startsWith(zhComment1)) &&
            (d.title !== nextTitle1 || d.sql !== nextSql1)
          ) {
            changed = true;
            if (d.id === activeId) syncActiveQ1 = true;
            return { ...d, title: nextTitle1, sql: nextSql1, savedSql: nextSql1 };
          }
          return d;
        }
        const c = connById(d.connId);
        const targetLabel = d.kind === 'mongo-watch' ? d.watchTarget?.collection : d.designerTarget?.table;
        const nextTitle = toolDocTitle(d.kind, c.name, d.inspectTarget, targetLabel);
        if (!nextTitle || nextTitle === d.title) return d;
        changed = true;
        return { ...d, title: nextTitle };
      });
      return changed ? next : ds;
    });
    if (syncActiveQ1) {
      setTimeout(() => editorRef.current?.replaceAll(nextSql1), 0);
    }
  }, [locale, activeId, t, toolDocTitle, connById]);

  const normalizeConnScope = useCallback(
    (c: ConnectionInfo, rawDb?: string): string => {
      if (!demoMode && c.dialect === 'postgres') {
        return splitPgScope(rawDb ?? '', c.defaultDatabase, c.databases).canonical;
      }
      return rawDb || c.databases[0] || '';
    },
    [demoMode, t]
  );

  const applySwitchDocContext = useCallback(
    (docId: string, nextConnId: string, resolvedDb: string) => {
      const targetDoc = docs.find((d) => d.id === docId);
      if (!targetDoc) return;
      const targetConn = connById(nextConnId);
      if (targetDoc.kind !== 'query' && nextConnId !== targetDoc.connId) {
        const existing = docs.find((x) => x.id !== targetDoc.id && x.kind === targetDoc.kind && x.connId === nextConnId);
        if (existing) {
          if (resolvedDb && existing.db !== resolvedDb) {
            if (existing.kind === 'rules' && dirtyRuleDocsRef.current.has(existing.id)) {
              setConfirmDialog({
                title: t('app.unsavedRulesSwitchTitle'),
                message: t('app.confirmDiscardRulesDbSwitch', { title: `${existing.title}${existing.db ? ` / ${existing.db}` : ''}` }),
                tone: 'warn',
                confirmLabel: t('app.btnConfirm'),
                confirmVariant: 'danger',
                cancelLabel: t('app.btnCancel'),
                onConfirm: () => {
                  setRuleDocDirty(existing.id, false);
                  patchDoc(existing.id, (d) => ({ ...d, db: resolvedDb }));
                  setActiveId(existing.id);
                },
              });
              return;
            }
            patchDoc(existing.id, (d) => ({ ...d, db: resolvedDb }));
          }
          setActiveId(existing.id);
          return;
        }
      }

      patchDoc(targetDoc.id, (d) => {
        const connChanged = d.connId !== nextConnId;
        const nextInspectTarget = d.kind === 'inspector' && (connChanged || d.db !== resolvedDb) ? undefined : d.inspectTarget;
        const targetLabel = d.kind === 'mongo-watch' ? d.watchTarget?.collection : d.designerTarget?.table;
        const nextTitle = toolDocTitle(d.kind, targetConn.name, nextInspectTarget, targetLabel) ?? d.title;
        return {
          ...d,
          connId: nextConnId,
          db: resolvedDb,
          title: nextTitle,
          inspectTarget: nextInspectTarget,
          txMode: d.kind === 'query' && targetConn.env === 'PROD' ? 'auto' : d.txMode,
        };
      });
    },
    [docs, connById, patchDoc, setRuleDocDirty, t, toolDocTitle]
  );

  const switchDocContext = (docId: string, nextConnId: string, nextDb?: string) => {
    const targetDoc = docs.find((d) => d.id === docId);
    if (!targetDoc || targetDoc.kind === 'mongo-watch') return;
    const targetConn = connById(nextConnId);
    let resolvedDb: string;
    if (nextDb !== undefined) {
      resolvedDb = normalizeConnScope(targetConn, nextDb);
    } else if (nextConnId === targetDoc.connId && targetDoc.db) {
      resolvedDb = normalizeConnScope(targetConn, targetDoc.db);
    } else if (!demoMode && targetConn.dialect === 'postgres') {
      resolvedDb = splitPgScope('', targetConn.defaultDatabase, targetConn.databases).canonical;
    } else {
      resolvedDb = targetDoc.db && targetConn.databases.includes(targetDoc.db) ? targetDoc.db : (targetConn.databases[0] ?? '');
    }
    if (targetDoc.connId === nextConnId && targetDoc.db === resolvedDb) return;

    if (targetDoc.kind === 'rules' && dirtyRuleDocsRef.current.has(targetDoc.id)) {
      setConfirmDialog({
        title: t('app.unsavedRulesSwitchTitle'),
        message: t('app.confirmDiscardRulesSwitch', { title: `${targetDoc.title}${targetDoc.db ? ` / ${targetDoc.db}` : ''}` }),
        tone: 'warn',
        confirmLabel: t('app.btnConfirm'),
        confirmVariant: 'danger',
        cancelLabel: t('app.btnCancel'),
        onConfirm: () => {
          setRuleDocDirty(targetDoc.id, false);
          applySwitchDocContext(docId, nextConnId, resolvedDb);
        },
      });
      return;
    }

    applySwitchDocContext(docId, nextConnId, resolvedDb);
  };

  const openSingleton = (kind: 'capacity' | 'rules' | 'monitor' | 'internals', connId?: string, targetDb?: string) => {
    const cid = connId ?? doc.connId;
    const c = connById(cid);
    const resolvedDb = normalizeConnScope(c, targetDb ?? (cid === doc.connId && doc.db ? doc.db : (c.databases[0] ?? '')));
    const existing = docs.find((d) => d.kind === kind && d.connId === cid);
    if (existing) {
      if (resolvedDb && existing.db !== resolvedDb) {
        if (kind === 'rules' && dirtyRuleDocsRef.current.has(existing.id)) {
          setActiveId(existing.id);
          setConfirmDialog({
            title: t('app.unsavedRulesSwitchTitle'),
            message: t('app.confirmDiscardRulesDbSwitch', { title: `${existing.title}${existing.db ? ` / ${existing.db}` : ''}` }),
            tone: 'warn',
            confirmLabel: t('app.btnConfirm'),
            confirmVariant: 'danger',
            cancelLabel: t('app.btnCancel'),
            onConfirm: () => {
              setRuleDocDirty(existing.id, false);
              patchDoc(existing.id, (d) => ({ ...d, db: resolvedDb }));
            },
          });
          return;
        }
        patchDoc(existing.id, (d) => ({ ...d, db: resolvedDb }));
      }
      setActiveId(existing.id);
      return;
    }
    const title = toolDocTitle(kind, c.name) ?? c.name;
    openDoc({ kind, title, connId: cid, db: resolvedDb });
  };

  const openOverview = (connId?: string, subTab?: OverviewSubTab) => {
    const cid = connId ?? doc.connId;
    const c = connById(cid);
    const resolvedDb = normalizeConnScope(c, cid === doc.connId && doc.db ? doc.db : (c.databases[0] ?? ''));
    const existing = docsRef.current.find((d) => d.kind === 'overview' && d.connId === cid);
    if (existing) {
      if (subTab) {
        patchDoc(existing.id, (d) => ({
          ...d,
          overviewSubTab: subTab,
          overviewSubTabSeq: Date.now(),
          db: resolvedDb || d.db,
        }));
      }
      setActiveId(existing.id);
      return;
    }
    openDoc({
      kind: 'overview',
      title: c.name,
      connId: cid,
      db: resolvedDb,
      overviewSubTab: subTab ?? 'overview',
      overviewSubTabSeq: Date.now(),
    });
  };

  const firstOpenHandledRef = useRef(false);
  useEffect(() => {
    if (firstOpenHandledRef.current) return;
    firstOpenHandledRef.current = true;
    const seen = load<boolean>('tf.overview.seenFirstOpen', false);
    if (!seen) {
      save('tf.overview.seenFirstOpen', true);
      if (doc.kind !== 'overview') {
        openOverview(doc.connId, 'overview');
      }
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  const openInspector = (target?: InspectTarget, connId?: string, targetDb?: string) => {
    const cid = connId ?? doc.connId;
    const c = connById(cid);
    const dbName = normalizeConnScope(c, targetDb ?? (cid === doc.connId ? doc.db : '') ?? c.databases[0] ?? '');
    let normalizedTarget = target;
    if (normalizedTarget && !demoMode && c.dialect === 'postgres') {
      const pg = splitPgScope(normalizedTarget.catalog?.includes('/') ? normalizedTarget.catalog : dbName, c.defaultDatabase);
      const nsp = normalizedTarget.namespace?.includes('/')
        ? splitPgScope(normalizedTarget.namespace, pg.database).schema
        : normalizedTarget.namespace || pg.schema;
      normalizedTarget = { ...normalizedTarget, catalog: pg.database, namespace: nsp };
    }
    const stampedTarget = normalizedTarget ? { ...normalizedTarget, requestSeq: normalizedTarget.requestSeq ?? Date.now() } : undefined;
    const existing = docs.find((d) => d.kind === 'inspector' && d.connId === cid);
    if (existing) {
      if (stampedTarget) {
        patchDoc(existing.id, (d) => ({
          ...d,
          db: dbName,
          title: t('app.toolTitleInspectTarget', { target: stampedTarget.name }),
          inspectTarget: stampedTarget,
        }));
      } else if (existing.inspectTarget) {
        patchDoc(existing.id, (d) => ({
          ...d,
          inspectTarget: d.inspectTarget ? { ...d.inspectTarget, requestSeq: Date.now() } : undefined,
        }));
      }
      setActiveId(existing.id);
      return;
    }
    openDoc({
      kind: 'inspector',
      title: stampedTarget ? t('app.toolTitleInspectTarget', { target: stampedTarget.name }) : t('app.toolTitleInspector', { conn: c.name }),
      connId: cid,
      db: dbName,
      inspectTarget: stampedTarget,
    });
  };

  const openSchemaDiff = (connId?: string, targetDb?: string, scopeGroup?: string) => {
    const cid = connId ?? doc.connId;
    const c = connById(cid);
    const dbName = normalizeConnScope(c, targetDb ?? (cid === doc.connId ? doc.db : '') ?? c.databases[0] ?? '');
    const existing = docs.find((d) => d.kind === 'schema-diff' && d.connId === cid);
    if (existing) {
      patchDoc(existing.id, (d) => ({
        ...d,
        db: dbName,
        schemaDiffScopeGroup: scopeGroup ?? d.schemaDiffScopeGroup,
      }));
      setActiveId(existing.id);
      return;
    }
    openDoc({
      kind: 'schema-diff',
      title: t('app.toolTitleSchemaDiff', { conn: c.name }),
      connId: cid,
      db: dbName,
      schemaDiffScopeGroup: scopeGroup,
    });
  };

  const openDesigner = (opts?: { connId?: string; db?: string; table?: string; groupKey?: string; mode?: 'create' | 'alter' }) => {
    const cid = opts?.connId ?? doc.connId;
    const c = connById(cid);
    const dbName = normalizeConnScope(c, opts?.db ?? (cid === doc.connId ? doc.db : '') ?? c.databases[0] ?? '');
    const targetObj = {
      table: opts?.table,
      groupKey: opts?.groupKey,
      mode: opts?.mode,
      requestSeq: Date.now(),
    };
    const existing = docs.find((d) => d.kind === 'designer' && d.connId === cid);
    if (existing) {
      patchDoc(existing.id, (d) => ({
        ...d,
        db: dbName,
        title: t('app.toolTitleDesigner', { target: opts?.table || c.name }),
        designerTarget: targetObj,
      }));
      setActiveId(existing.id);
      return;
    }
    openDoc({
      kind: 'designer',
      title: t('app.toolTitleDesigner', { target: opts?.table || c.name }),
      connId: cid,
      db: dbName,
      designerTarget: targetObj,
    });
  };

  const openTransfer = (opts?: { connId?: string; db?: string; tab?: 'export' | 'import' | 'backup'; table?: string }) => {
    const cid = opts?.connId ?? doc.connId;
    const c = connById(cid);
    const dbName = normalizeConnScope(c, opts?.db ?? (cid === doc.connId ? doc.db : '') ?? c.databases[0] ?? '');
    const targetObj = {
      tab: opts?.tab,
      table: opts?.table,
      requestSeq: Date.now(),
    };
    const existing = docs.find((d) => d.kind === 'transfer' && d.connId === cid);
    if (existing) {
      patchDoc(existing.id, (d) => ({
        ...d,
        db: dbName,
        transferTarget: targetObj,
      }));
      setActiveId(existing.id);
      return;
    }
    openDoc({
      kind: 'transfer',
      title: t('app.toolTitleTransfer', { conn: c.name }),
      connId: cid,
      db: dbName,
      transferTarget: targetObj,
    });
  };

  const openAudit = () => {
    const existing = docs.find((d) => d.kind === 'audit');
    if (existing) {
      setActiveId(existing.id);
      return;
    }
    openDoc({
      kind: 'audit',
      title: t('app.toolTitleAudit'),
      connId: doc.connId,
      db: doc.db,
    });
  };

  // P1-5 fix: seamlessly switch back to query tab and insert text automatically on next tick.
  const insertText = (text: string) => {
    if (!isQuery) {
      const qId = lastQueryId.current;
      const qDoc = docsRef.current.find((x) => x.id === qId);
      if (qDoc?.editorCollapsed) {
        patchDoc(qId, (d) => ({ ...d, editorCollapsed: false }));
      }
      setActiveId(qId);
      setTimeout(() => editorRef.current?.insertAtCursor(text), 20);
      return;
    }
    if (doc.editorCollapsed) {
      patchDoc(doc.id, (d) => ({ ...d, editorCollapsed: false }));
    }
    editorRef.current?.insertAtCursor(text);
  };

  const addRecent = (g: GroupInfo, physical: string | null) =>
    setRecent((r) => [{ groupKey: g.key, physical, at: Date.now() }, ...r.filter((x) => !(x.groupKey === g.key && x.physical === physical))].slice(0, 20));

  const viewRedisKey = async (
    docId: string,
    connId: string,
    targetDb: string,
    keyName: string,
    limit = 200,
    markClean = false
  ) => {
    const ctrl = new AbortController();
    const runId = `redis-view-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 6)}`;
    aborts.current.set(docId, { ctrl, runId });
    patchRun(docId, (r) => ({ ...r, running: true, runId }));

    try {
      let nativeCmd = '';
      let outcome: ExecOutcome;
      if (demoMode) {
        nativeCmd = demoNativeCommandForKey(keyName, limit);
        const st: Statement = { text: nativeCmd, from: 0, to: nativeCmd.length, index: 0 };
        const fakeDoc: Doc = {
          id: docId,
          kind: 'query',
          title: keyName,
          connId,
          db: targetDb,
          sql: nativeCmd + '\n',
          savedSql: nativeCmd + '\n',
          limit,
        };
        outcome = await demoExecuteStatements([st], ctxFor(fakeDoc, ctrl.signal, nativeCmd + '\n'));
      } else {
        const res = await redisViewKeyBackend({
          runId,
          tabId: docId,
          connId,
          db: targetDb,
          key: keyName,
          limit,
        });
        nativeCmd = res.nativeCommand || `GET ${quoteRedisArg(keyName)}`;
        outcome = res.outcome;
        outcome.messages = Array.isArray(outcome.messages) ? outcome.messages : [];
        outcome.resultSets = (Array.isArray(outcome.resultSets) ? outcome.resultSets : []).map((rs) => ({
          ...rs,
          columns: Array.isArray(rs.columns) ? rs.columns : [],
          rows: Array.isArray(rs.rows) ? rs.rows : [],
          docsEjson: Array.isArray(rs.docsEjson) ? rs.docsEjson : undefined,
          primaryKeys: Array.isArray(rs.primaryKeys) ? rs.primaryKeys : [],
          uniqueKeys: Array.isArray(rs.uniqueKeys) ? rs.uniqueKeys : [],
          backendCursor: (rs as unknown as { cursor?: ResultSet['backendCursor'] }).cursor,
          baseSql: nativeCmd,
        }));
      }

      const cmdSql = nativeCmd.trim() + '\n';
      patchDoc(docId, (d) => ({
        ...d,
        title: !d.savedQueryId && (d.title === keyName || !d.title) ? keyName : d.title,
        sql: cmdSql,
        savedSql: markClean ? cmdSql : d.savedSql,
      }));
      setTimeout(() => {
        if (lastQueryId.current === docId) {
          editorRef.current?.replaceAll(cmdSql);
        } else {
          editorRef.current?.forget(docId);
        }
      }, 0);
      patchRun(docId, (r) => ({
        running: false,
        outcome,
        view: viewAfterRun(outcome),
        pending: {},
        pendingDeletes: {},
        pendingUndo: {},
        txStatus: outcome.txStatus ?? r.txStatus,
        lastRunAt: Date.now(),
      }));
      const ok = !outcome.messages.some((m) => m.level === 'error');
      setHistory((h) => [
        {
          id: `h${Date.now().toString(36)}`,
          at: Date.now(),
          docId,
          connId,
          db: targetDb,
          sql: nativeCmd.trim(),
          ok,
          durationMs: outcome.durationMs,
          rows: outcome.rowsTotal,
        },
        ...h,
      ]);
    } catch (e) {
      const msg: Message = {
        id: `m-${Date.now()}`,
        time: new Date().toTimeString().slice(0, 8),
        level: 'error',
        text: e instanceof Error ? e.message : String(e),
      };
      patchRun(docId, (r) => ({
        ...r,
        running: false,
        outcome: { resultSets: [], messages: [msg], durationMs: 0, rowsTotal: 0 },
        view: { kind: 'messages' },
      }));
    } finally {
      aborts.current.delete(docId);
    }
  };

  const openSelect = (tRef: TableRef, opts?: { skipAutoExec?: boolean }) => {
    addRecent(tRef.group, tRef.physical);
    const c = connById(tRef.connId);
    if (c.dialect === 'redis' && (tRef.physical || tRef.group.kind === 'single')) {
      openRedisKey(tRef.connId, tRef.db, tRef.physical ?? (tRef.group.templateName || tRef.group.key), false);
      return;
    }
    const id = openDoc({ title: tRef.physical ?? tRef.group.key.replace(/^@/, ''), connId: tRef.connId, db: tRef.db, sql: selectTemplate(tRef.group, tRef.physical, c.dialect) });
    if (c.dialect === 'redis' || (c.dialect === 'mongodb' && !opts?.skipAutoExec)) {
      setAutoRun(id);
    }
  };

  const openMongoPipeline = (tRef: TableRef) => {
    const coll = tRef.physical ?? (tRef.group.templateName || tRef.group.key.replace(/^@/, ''));
    const accessor = /^[A-Za-z_]\w*$/.test(coll) ? `db.${coll}` : `db.getCollection(${JSON.stringify(coll)})`;
    const mql = `${accessor}.aggregate([\n  { $match: {} },\n  { $limit: 50 }\n])`;
    const c = connById(tRef.connId);
    const id = openDoc({ title: `Aggregate · ${coll}`, connId: tRef.connId, db: tRef.db, sql: mql });
    patchMongoUi(id, c, { mode: 'pipeline' });
  };

  const openMongoWatch = (connId: string, targetDb: string, collection: string) => {
    const existing = docsRef.current.find(
      (d) => d.kind === 'mongo-watch' && d.connId === connId && d.db === targetDb && d.watchTarget?.collection === collection
    );
    if (existing) {
      setActiveId(existing.id);
      return;
    }
    openDoc({
      kind: 'mongo-watch',
      title: t('app.tabTitleMongoWatch', { coll: collection }),
      connId,
      db: targetDb,
      watchTarget: { db: targetDb, collection },
    });
  };

  const openMonitorNs = (connId: string, targetDb: string, collection: string) => {
    const ns = targetDb ? `${targetDb}.${collection}` : collection;
    const c = connById(connId);
    const existing = docsRef.current.find((d) => d.kind === 'monitor' && d.connId === connId);
    if (existing) {
      patchDoc(existing.id, (d) => ({
        ...d,
        db: targetDb || d.db,
        monitorTarget: { ns, requestSeq: Date.now() },
      }));
      setActiveId(existing.id);
      return;
    }
    const title = toolDocTitle('monitor', c.name) ?? c.name;
    openDoc({
      kind: 'monitor',
      title,
      connId,
      db: targetDb,
      monitorTarget: { ns, requestSeq: Date.now() },
    });
  };

  const openRedisKey = (connId: string, targetDb: string, keyName: string, fromScanGrid = false) => {
    if (fromScanGrid && isQuery && doc.connId === connId && doc.db === targetDb && run.outcome) {
      const prevSql = editorRef.current?.getText() || doc.sql;
      setRedisScanBackByDoc((prev) => ({
        ...prev,
        [doc.id]: { sql: prevSql, outcome: run.outcome!, editorCollapsed: doc.editorCollapsed },
      }));
      patchDoc(doc.id, (d) => ({ ...d, editorCollapsed: true, redisCmdBarOpen: false }));
      void viewRedisKey(doc.id, connId, targetDb, keyName, doc.limit ?? 200, false);
      return;
    }
    const id = openDoc({ title: keyName, connId, db: targetDb, sql: '', editorCollapsed: true, redisCmdBarOpen: false });
    hydratedRedisDocsRef.current.add(id);
    void viewRedisKey(id, connId, targetDb, keyName, 200, true);
  };

  const backToRedisScan = (docId: string) => {
    const prev = redisScanBackByDoc[docId];
    if (!prev) return;
    setRedisScanBackByDoc((m) => {
      const next = { ...m };
      delete next[docId];
      return next;
    });
    patchDoc(docId, (d) => ({ ...d, sql: prev.sql, editorCollapsed: prev.editorCollapsed ?? false }));
    if (doc.id === docId && isQuery) editorRef.current?.replaceAll(prev.sql);
    patchRun(docId, (r) => ({ ...r, running: false, outcome: prev.outcome, view: { kind: 'result', index: 0 }, pending: {}, pendingDeletes: {}, pendingUndo: {} }));
  };

  const scanRedisPrefix = (connId: string, targetDb: string, pattern: string) => {
    const pat = pattern.trim() || '*';
    const cmd = `SCAN 0 MATCH ${quoteRedisArg(pat)} COUNT 200\n`;
    const id = openDoc({ title: `SCAN ${pat}`, connId, db: targetDb, sql: cmd });
    setAutoRun(id);
  };

  const runRedisMutation = (action: RedisMutationAction, targetConnId = doc.connId, targetDb = doc.db) => {
    const targetConn = connById(targetConnId);
    if (targetConn.readOnly) {
      notify(t('results.readOnlyApplyHint'));
      return;
    }
    const execNow = async () => {
      try {
        if (demoMode) {
          const msg = await demoApplyUpdates([action.statement], ctxFor({ ...doc, connId: targetConnId, db: targetDb }, new AbortController().signal));
          notify(msg.text);
        } else {
          const out = await executeScriptBackend({
            runId: `redis-mut-${Date.now().toString(36)}`,
            tabId: doc.id,
            connId: targetConnId,
            schema: targetDb,
            sql: action.statement,
            limit: 200,
            txMode: 'auto',
            includePlan: false,
          });
          const errMsg = out.messages.find((m) => m.level === 'error');
          if (errMsg) throw new Error(errMsg.text);
          const okMsg = out.messages[out.messages.length - 1];
          notify(okMsg?.text ?? t('demo.appliedUpdatesOk', { count: 1, conn: targetConn.name }));
        }
        void refreshRedisKeyspace(targetConnId);
        action.afterSuccess?.();
      } catch (e) {
        notify(t('app.applyEditsFailed', { error: e instanceof Error ? e.message : String(e) }));
      }
    };
    if (targetConn.env === 'PROD' || action.alwaysConfirm) {
      setConfirm({
        conn: targetConn,
        db: targetDb,
        title: action.title,
        statements: [action.statement],
        locate: targetDb || 'db0',
        skipped: 0,
        onConfirm: () => void execNow(),
      });
    } else {
      void execNow();
    }
  };

  const deleteRedisKey = (connId: string, targetDb: string, keyName: string) => {
    runRedisMutation(
      {
        title: t('results.redisConfirmDeleteKeyTitle'),
        statement: `UNLINK ${quoteRedisArg(keyName)}`,
        alwaysConfirm: true,
        afterSuccess: () => {
          if (!demoMode) void syncDbCatalog(connId, targetDb, { silentStart: true });
        },
      },
      connId,
      targetDb
    );
  };

  const describe = (tRef: TableRef) => {
    addRecent(tRef.group, tRef.physical);
    const tbl = tRef.physical ?? tRef.group.templateName;
    const c = connById(tRef.connId);
    if (c.dialect === 'mongodb') {
      openInspector({ catalog: tRef.db, namespace: tRef.db, kind: 'table', name: tbl, tab: 'schema_profile' }, tRef.connId, tRef.db);
      return;
    }
    if (c.dialect === 'redis') {
      openInspector({ catalog: tRef.db, namespace: tRef.db, kind: 'table', name: tbl, tab: 'columns' }, tRef.connId, tRef.db);
      return;
    }
    const escStr = (v: string) => v.replace(/'/g, "''");
    const pgSchema = c.dialect === 'postgres' ? pgSqlNamespace(tRef.db) : tRef.db;
    const sql =
      c.dialect === 'postgres'
        ? `SELECT column_name, data_type, is_nullable, column_default\nFROM information_schema.columns\nWHERE table_schema = '${escStr(pgSchema)}' AND table_name = '${escStr(tbl)}'\nORDER BY ordinal_position;\n`
        : `DESC \`${tbl.replace(/`/g, '``')}\`;\n`;
    const id = openDoc({ title: t('app.tabTitleStruct', { table: tbl }), connId: tRef.connId, db: tRef.db, sql });
    setAutoRun(id);
  };

  const ensureGroupColumns = useCallback(
    async (connId: string, db: string, groupKey: string, opts?: { throwOnError?: boolean }): Promise<ColumnInfo[]> => {
      if (demoMode || !connId || !db || !groupKey) return [];
      const dbKey = `${connId}:${db}`;
      const existing = (catalogGroupsRef.current[dbKey] ?? []).find((g) => g.key === groupKey);
      if (existing && existing.columns.length > 0) return existing.columns;

      const cacheKey = `${dbKey}:${groupKey}`;
      const inflight = schemaInFlightRef.current.get(cacheKey);
      if (inflight) return inflight;

      const failAt = schemaFailAtRef.current.get(cacheKey) ?? 0;
      if (!opts?.throwOnError && Date.now() - failAt < 15_000) return [];

      const p = (async (): Promise<ColumnInfo[]> => {
        try {
          const det = await getGroupSchema(connId, db, groupKey, false);
          schemaFailAtRef.current.delete(cacheKey);
          const cols: ColumnInfo[] = det.columns.map((c) => ({
            name: c.name,
            type: c.type,
            pk: c.primaryKey,
            nullable: c.nullable,
          }));
          setCatalogGroups((prev) => {
            const list = prev[dbKey] ?? [];
            return {
              ...prev,
              [dbKey]: list.map((g) =>
                g.key === groupKey
                  ? {
                      ...g,
                      noPK: det.noPK,
                      estimatedRows: det.estimatedRows,
                      columns: cols,
                      indexes: det.indexes.map((ix) => ({ name: ix.name, columns: ix.columns, unique: ix.unique })),
                      indexCount: det.indexes.length,
                    }
                  : g
              ),
            };
          });
          return cols;
        } catch (e) {
          schemaFailAtRef.current.set(cacheKey, Date.now());
          if (opts?.throwOnError) throw e;
          return [];
        } finally {
          schemaInFlightRef.current.delete(cacheKey);
        }
      })();

      schemaInFlightRef.current.set(cacheKey, p);
      return p;
    },
    [demoMode, t]
  );

  const handleLoadSchema = async (connId: string, db: string, groupKey: string) => {
    if (demoMode) return;
    try {
      await ensureGroupColumns(connId, db, groupKey, { throwOnError: true });
    } catch (e) {
      notify(t('app.loadSchemaFailed', { error: e instanceof Error ? e.message : String(e) }));
    }
  };

  const handleSyncCatalog = async (targetConnId?: string, targetSchema?: string) => {
    if (demoMode) {
      notify(t('app.demoCatalogUpToDate'));
      return;
    }
    const cid = targetConnId || conn.id;
    const targetConn = connById(cid);
    const targetDb = normalizeConnScope(targetConn, targetSchema || (cid === doc.connId ? doc.db : '') || targetConn.databases[0] || '');
    if (!targetDb) {
      notify(t('app.selectDbFirst'));
      return;
    }
    await syncDbCatalog(cid, targetDb, { refreshDbList: !targetSchema });
  };

  // ---------- run / explain / cancel / tx ----------

  const execute = async (d: Doc, stmts: Statement[], text: string, confirmFanout = false) => {
    const ctrl = new AbortController();
    const runId = `run-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 6)}`;
    aborts.current.set(d.id, { ctrl, runId });
    patchRun(d.id, (r) => ({ ...r, running: true, runId }));

    try {
      let outcome: ExecOutcome;
      if (demoMode) {
        const ctx = ctxFor(d, ctrl.signal, text);
        outcome = await demoExecuteStatements(stmts, ctx);
        if ((d.includePlan ?? false) && !outcome.cancelled) {
          const q = stmts.find((s) => statementKind(s.text, connById(d.connId).dialect) === 'query');
          if (q) {
            const ex = await demoExplainStatement(q, ctx, 'analyze').catch(() => null);
            if (ex?.plan) outcome.plan = ex.plan;
          }
        }
        if ((d.txMode ?? 'auto') === 'manual') {
          outcome.txStatus = { active: true, connId: d.connId, schema: d.db, startedAt: Date.now() };
        }
      } else {
        const scriptSQL = stmts.map((s) => s.text).join('\n');
        const targetConn = connById(d.connId);
        if (targetConn.dialect === 'mongodb') {
          const mui = getMongoUi(d, targetConn);
          outcome = await mongoRunBackend({
            runId,
            tabId: d.id,
            connId: d.connId,
            db: d.db,
            script: scriptSQL,
            limit: d.limit ?? 200,
            readPref: mui.readPref || undefined,
            maxTimeMs: mui.maxTimeMs,
          });
        } else {
          outcome = await executeScriptBackend({
            runId,
            tabId: d.id,
            connId: d.connId,
            schema: d.db,
            sql: scriptSQL,
            limit: d.limit ?? 200,
            txMode: d.txMode ?? 'auto',
            includePlan: d.includePlan ?? false,
            concurrency: 4,
            confirmFanout,
          });
        }
        // Normalize Go slices defensively (prevent null-slice crashes) and attach cursor/baseSql.
        outcome.messages = Array.isArray(outcome.messages) ? outcome.messages : [];
        outcome.resultSets = (Array.isArray(outcome.resultSets) ? outcome.resultSets : []).map((rs, i) => ({
          ...rs,
          columns: Array.isArray(rs.columns) ? rs.columns : [],
          rows: Array.isArray(rs.rows) ? rs.rows : [],
          docsEjson: Array.isArray(rs.docsEjson) ? rs.docsEjson : undefined,
          primaryKeys: Array.isArray(rs.primaryKeys) ? rs.primaryKeys : [],
          uniqueKeys: Array.isArray(rs.uniqueKeys) ? rs.uniqueKeys : [],
          backendCursor: (rs as unknown as { cursor?: ResultSet['backendCursor'] }).cursor,
          baseSql: stmts[rs.stmtIndex ?? i]?.text ?? scriptSQL,
        }));
        if (outcome.needsFanoutConfirm) {
          patchRun(d.id, (r) => ({ ...r, running: false, outcome, view: { kind: 'messages' } }));
          setConfirmDialog({
            title: t('app.fanoutConfirmTitle'),
            message: t('app.confirmFanoutExec', { count: outcome.fanoutCount ?? 0 }),
            tone: 'warn',
            confirmLabel: t('app.btnContinueExec'),
            cancelLabel: t('app.btnCancel'),
            onConfirm: () => void execute(d, stmts, text, true),
          });
          return;
        }
      }

      patchRun(d.id, (r) => ({
        running: false,
        outcome,
        view: viewAfterRun(outcome),
        pending: {},
        pendingDeletes: {},
        pendingUndo: {},
        txStatus: outcome.txStatus ?? r.txStatus,
        lastRunAt: Date.now(),
      }));
      const ok = !outcome.messages.some((m) => m.level === 'error');
      if (ok && !demoMode && stmts.some((s) => statementKind(s.text, connById(d.connId).dialect) === 'ddl')) {
        void checkDriftFor(d.connId, d.db, true);
      }
      setHistory((h) => [
        {
          id: `h${Date.now().toString(36)}`,
          at: Date.now(),
          docId: d.id,
          connId: d.connId,
          db: d.db,
          sql: stmts.map((s) => s.text.trim()).join('\n\n'),
          ok,
          durationMs: outcome.durationMs,
          rows: outcome.rowsTotal,
        },
        ...h,
      ]);
    } catch (e) {
      const msg: Message = {
        id: `m-${Date.now()}`,
        time: new Date().toTimeString().slice(0, 8),
        level: 'error',
        text: e instanceof Error ? e.message : String(e),
      };
      patchRun(d.id, (r) => ({
        ...r,
        running: false,
        outcome: { resultSets: [], messages: [msg], durationMs: 0, rowsTotal: 0 },
        view: { kind: 'messages' },
      }));
    } finally {
      aborts.current.delete(d.id);
    }
  };

  const runDocScriptWithGuards = (targetDoc: Doc, nextSql: string) => {
    const targetRun = runs[targetDoc.id];
    if (targetRun?.running) return;
    const targetConn = connById(targetDoc.connId);
    const stmts = splitStatements(nextSql, targetConn.dialect);
    if (stmts.length === 0) {
      notify(t('app.noExecutableStmt'));
      return;
    }
    const nextDoc: Doc = { ...targetDoc, sql: nextSql };
    const blocked = preflight(stmts, {
      conn: targetConn,
      db: targetDoc.db,
      limit: targetDoc.limit ?? 200,
      lineOf: (o) => lineOf(nextSql, o),
    });
    if (blocked) {
      patchRun(targetDoc.id, (r) => ({
        ...r,
        running: false,
        outcome: blocked,
        view: { kind: 'messages' },
        pending: {},
        pendingDeletes: {},
        pendingUndo: {},
      }));
      return;
    }
    const writes = stmts.filter((s) => ['write', 'ddl'].includes(statementKind(s.text, targetConn.dialect)));
    if (writes.length > 0 && targetConn.env === 'PROD' && !targetConn.readOnly) {
      setConfirm({
        conn: targetConn,
        db: targetDoc.db,
        title: t('app.confirmProdWriteTitle'),
        statements: writes.map((s) => s.text.trim()),
        locate: t('app.confirmProdWriteLocate'),
        skipped: 0,
        onConfirm: () => void execute(nextDoc, stmts, nextSql),
      });
      return;
    }
    void execute(nextDoc, stmts, nextSql);
  };

  const runQuery = (mode: 'current' | 'all') => {
    if (!isQuery || run.running) return;
    const ed = editorRef.current;
    const collapsedRedis = conn.dialect === 'redis' && (doc.editorCollapsed ?? false) && !(doc.resultsHidden ?? false);
    const isMongoPipeline = conn.dialect === 'mongodb' && getMongoUi(doc, conn).mode === 'pipeline';
    if (!ed && !collapsedRedis && !isMongoPipeline) return;
    const text = collapsedRedis || isMongoPipeline ? doc.sql : (ed?.getText() ?? doc.sql);
    const sel = collapsedRedis || isMongoPipeline ? null : (ed?.getSelection() ?? null);
    let stmts: Statement[];
    if (sel) {
      stmts = splitStatements(sel.text, conn.dialect).map((s) => ({ ...s, from: s.from + sel.from, to: s.to + sel.from }));
    } else if (mode === 'current' && !collapsedRedis && !isMongoPipeline && ed) {
      const s = ed.getCursorStatement();
      stmts = s ? [s] : [];
    } else {
      stmts = splitStatements(text, conn.dialect);
    }
    if (stmts.length === 0) {
      notify(t('app.noExecutableStmt'));
      return;
    }
    const blocked = preflight(stmts, { conn, db: doc.db, limit: docLimit, lineOf: (o) => lineOf(text, o) });
    if (blocked) {
      patchRun(doc.id, (r) => ({ ...r, running: false, outcome: blocked, view: { kind: 'messages' }, pending: {}, pendingDeletes: {}, pendingUndo: {} }));
      return;
    }
    const writes = stmts.filter((s) => ['write', 'ddl'].includes(statementKind(s.text, conn.dialect)));
    if (writes.length > 0 && conn.env === 'PROD' && !conn.readOnly) {
      setConfirm({
        conn,
        db: doc.db,
        title: t('app.confirmProdWriteTitle'),
        statements: writes.map((s) => s.text.trim()),
        locate: t('app.confirmProdWriteLocate'),
        skipped: 0,
        onConfirm: () => void execute(doc, stmts, text),
      });
      return;
    }
    void execute(doc, stmts, text);
  };

  const explain = async (mode: 'estimate' | 'analyze') => {
    if (!isQuery || run.running) return;
    if (conn.dialect === 'mongodb' && getMongoUi(doc, conn).mode === 'pipeline') {
      await explainMongoCode(doc.sql);
      return;
    }
    const ed = editorRef.current;
    const collapsedRedis = conn.dialect === 'redis' && (doc.editorCollapsed ?? false) && !(doc.resultsHidden ?? false);
    if (!ed && !collapsedRedis) return;
    const text = collapsedRedis ? doc.sql : (ed?.getText() ?? doc.sql);
    const sel = collapsedRedis ? null : (ed?.getSelection() ?? null);
    const stmt = sel
      ? splitStatements(sel.text, conn.dialect).map((s) => ({ ...s, from: s.from + sel.from, to: s.to + sel.from }))[0]
      : collapsedRedis
        ? splitStatements(text, conn.dialect)[0]
        : ed?.getCursorStatement();
    if (!stmt) {
      notify(t('app.explainSelectOnlyToast'));
      return;
    }
    const d = doc;
    const ctrl = new AbortController();
    const runId = `exp-${Date.now().toString(36)}`;
    aborts.current.set(d.id, { ctrl, runId });
    patchRun(d.id, (r) => ({ ...r, running: true, runId }));
    try {
      if (demoMode) {
        const ex = await demoExplainStatement(stmt, ctxFor(d, ctrl.signal, text), mode);
        patchRun(d.id, (r) => {
          const prev = r.outcome ?? { resultSets: [], messages: [], durationMs: 0, rowsTotal: 0 };
          return {
            ...r,
            running: false,
            outcome: { ...prev, plan: ex.plan ?? prev.plan, messages: [...prev.messages, ...ex.messages] },
            view: ex.plan ? { kind: 'plan' } : { kind: 'messages' },
          };
        });
      } else {
        const plan = await explainBackend({
          connId: d.connId,
          schema: d.db,
          stmtLabel: t('app.stmtLabelLine', { index: stmt.index + 1, line: lineOf(text, stmt.from) }),
          sql: stmt.text,
          mode,
        });
        patchRun(d.id, (r) => {
          const prev = r.outcome ?? { resultSets: [], messages: [], durationMs: 0, rowsTotal: 0 };
          return { ...r, running: false, outcome: { ...prev, plan }, view: { kind: 'plan' } };
        });
      }
    } catch (e) {
      const errMsg: Message = {
        id: `m-${Date.now()}`,
        time: new Date().toTimeString().slice(0, 8),
        level: 'error',
        text: t('app.explainFailedMsg', { error: e instanceof Error ? e.message : String(e) }),
      };
      patchRun(d.id, (r) => {
        const prev = r.outcome ?? { resultSets: [], messages: [], durationMs: 0, rowsTotal: 0 };
        return { ...r, running: false, outcome: { ...prev, messages: [...prev.messages, errMsg] }, view: { kind: 'messages' } };
      });
    } finally {
      aborts.current.delete(d.id);
    }
  };

  const stop = () => {
    const active = aborts.current.get(doc.id);
    if (!active) return;
    active.ctrl.abort();
    if (!demoMode) void cancelQueryBackend(active.runId);
  };

  const handleCommitTx = async () => {
    if (demoMode) {
      patchRun(doc.id, (r) => ({ ...r, txStatus: { active: false } }));
      notify(t('app.txCommittedManual'));
      return;
    }
    try {
      const st = await commitTxBackend(doc.id);
      patchRun(doc.id, (r) => ({ ...r, txStatus: st }));
      notify(t('app.txCommitted'));
    } catch (e) {
      notify(t('app.commitFailed', { error: e instanceof Error ? e.message : String(e) }));
    }
  };

  const handleRollbackTx = async () => {
    if (demoMode) {
      patchRun(doc.id, (r) => ({ ...r, txStatus: { active: false } }));
      notify(t('app.txRolledBackManual'));
      return;
    }
    try {
      const st = await rollbackTxBackend(doc.id);
      patchRun(doc.id, (r) => ({ ...r, txStatus: st }));
      notify(t('app.txRolledBack'));
    } catch (e) {
      notify(t('app.rollbackFailed', { error: e instanceof Error ? e.message : String(e) }));
    }
  };

  const format = () => {
    if (!isQuery) return;
    if (isRedisCollapsed) {
      try {
        const formatted = formatSQL(doc.sql, editorConn.dialect) + '\n';
        patchDoc(doc.id, (d) => ({ ...d, sql: formatted }));
        editorRef.current?.replaceAll(formatted);
      } catch (err) {
        notify(t('app.formatFailed', { error: err instanceof Error ? err.message.split('\n')[0] : String(err) }));
      }
      return;
    }
    const ed = editorRef.current;
    if (!ed) return;
    const sel = ed.getSelection();
    try {
      if (sel) ed.replaceRange(sel.from, sel.to, formatSQL(sel.text, editorConn.dialect));
      else ed.replaceAll(formatSQL(ed.getText(), editorConn.dialect) + '\n');
    } catch (err) {
      notify(t('app.formatFailed', { error: err instanceof Error ? err.message.split('\n')[0] : String(err) }));
    }
  };

  const persistDemoSavedQueries = (next: SavedQuery[]) => {
    setSavedQueries(next);
    save('tf.demo.savedQueries', next);
  };

  const persistDemoSnippets = (next: CustomSnippet[]) => {
    setCustomSnippets(next);
    save('tf.demo.snippets', next);
  };

  const upsertSavedQuery = async (req: {
    id?: string;
    title: string;
    description: string;
    dialect: string;
    connId: string;
    db: string;
    sql: string;
    pinned: boolean;
    viewMode?: '' | 'structured' | 'console';
  }): Promise<SavedQuery> => {
    if (demoMode) {
      const now = new Date().toISOString();
      const existing = req.id ? savedQueries.find((x) => x.id === req.id) : undefined;
      const rec: SavedQuery = {
        id: existing?.id ?? `sq-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 6)}`,
        title: req.title,
        description: req.description,
        dialect: req.dialect,
        connId: req.connId,
        db: req.db,
        sql: req.sql,
        pinned: req.pinned,
        viewMode: req.viewMode ?? '',
        createdAt: existing?.createdAt ?? now,
        updatedAt: now,
      };
      const next = [rec, ...savedQueries.filter((x) => x.id !== rec.id)].sort((a, b) => Number(b.pinned) - Number(a.pinned));
      persistDemoSavedQueries(next);
      return rec;
    }
    const saved = await saveQueryBackend(req);
    await refreshSqlLibrary();
    return saved;
  };

  const docViewMode = (d: Doc): '' | 'structured' | 'console' =>
    connById(d.connId).dialect === 'redis' ? (d.editorCollapsed ? 'structured' : 'console') : '';

  const isSqlDialect = (d: string) => ['mysql', 'mariadb', 'postgres', 'sqlite'].includes(d);

  const resolveTargetConnAndDb = (
    preferredConnId?: string,
    preferredDb?: string,
    preferredDialect?: string
  ): { connId: string; db: string } => {
    if (preferredConnId && connections.some((c) => c.id === preferredConnId)) {
      const c = connById(preferredConnId);
      return { connId: c.id, db: normalizeConnScope(c, preferredDb) };
    }
    let targetConn = conn;
    if (preferredDialect && targetConn.dialect !== preferredDialect) {
      const matched =
        connections.find((c) => c.dialect === preferredDialect) ??
        (isSqlDialect(preferredDialect) ? connections.find((c) => isSqlDialect(c.dialect)) : undefined);
      if (matched) targetConn = matched;
    }
    const canReuseDb =
      Boolean(preferredDb) &&
      (!preferredConnId || !preferredDialect || targetConn.dialect === preferredDialect) &&
      (targetConn.databases.includes(preferredDb!) || targetConn.dialect === 'postgres');
    const resolvedDb = canReuseDb
      ? normalizeConnScope(targetConn, preferredDb)
      : normalizeConnScope(targetConn, targetConn.id === doc.connId ? doc.db : '');
    return { connId: targetConn.id, db: resolvedDb };
  };

  const planRedisDocOpen = (
    sql: string,
    savedViewMode?: '' | 'structured' | 'console'
  ): { editorCollapsed: boolean; autoRunReadOnly: boolean } => {
    const info = classifyRedisScript(sql);
    if (!info.singleLine) {
      return { editorCollapsed: false, autoRunReadOnly: false };
    }
    const isSafeAutoRead = info.kind === 'key-read' || info.kind === 'scan-read';
    if (savedViewMode === 'structured') {
      return {
        editorCollapsed: true,
        autoRunReadOnly: info.kind !== 'write-or-multi' && info.kind !== 'empty',
      };
    }
    if (savedViewMode === 'console') {
      return { editorCollapsed: false, autoRunReadOnly: isSafeAutoRead };
    }
    if (info.kind === 'key-read') {
      return { editorCollapsed: true, autoRunReadOnly: true };
    }
    if (info.kind === 'scan-read') {
      return { editorCollapsed: false, autoRunReadOnly: true };
    }
    return { editorCollapsed: false, autoRunReadOnly: false };
  };

  const renameQueryTab = (id: string, nextTitle: string) => {
    const target = docs.find((x) => x.id === id);
    if (!target || target.kind !== 'query') return;
    patchDoc(id, (d) => ({ ...d, title: nextTitle }));
    if (target.savedQueryId) {
      const sq = savedQueries.find((x) => x.id === target.savedQueryId);
      if (sq) {
        void upsertSavedQuery({
          id: sq.id,
          title: nextTitle,
          description: sq.description,
          dialect: sq.dialect,
          connId: sq.connId,
          db: sq.db,
          sql: target.sql === target.savedSql ? target.sql : sq.sql,
          pinned: sq.pinned,
          viewMode: sq.viewMode ?? docViewMode(target),
        });
      }
    }
  };

  const saveLocalSqlFile = async (targetDocId = doc.id, forceSaveAs = false, closeAfter = false) => {
    const target = docs.find((x) => x.id === targetDocId);
    if (!target || target.kind !== 'query') return;
    const targetConn = connById(target.connId);
    const suggestedName = sanitizeSqlFilename(target.title, targetConn.dialect);
    try {
      if (isWailsRuntime()) {
        const res = await saveLocalSqlFileBackend({
          path: forceSaveAs ? '' : target.filePath,
          suggestedName,
          content: target.sql,
          forceSaveAs,
        });
        if (!res) return;
        patchDoc(target.id, (d) => ({
          ...d,
          title: res.name,
          filePath: res.path,
          savedSql: d.sql,
        }));
        notify(t('app.savedLocalFileToast', { name: res.name }));
        if (closeAfter) performCloseDoc(target.id);
      } else {
        triggerSqlDownload(suggestedName, target.sql);
        patchDoc(target.id, (d) => ({ ...d, savedSql: d.sql }));
        notify(t('app.savedLocalFileToast', { name: suggestedName }));
        if (closeAfter) performCloseDoc(target.id);
      }
    } catch (e) {
      notify(t('app.saveLocalFileFailed', { error: e instanceof Error ? e.message : String(e) }));
    }
  };

  const openLocalContentInTab = (name: string, content: string, filePath?: string) => {
    const ext = name.split('.').pop()?.toLowerCase() ?? '';
    const fileDialect = ext === 'redis' ? 'redis' : ext === 'js' || ext === 'mql' ? 'mongodb' : undefined;
    const { connId: targetConnId, db: targetDb } = fileDialect
      ? resolveTargetConnAndDb(undefined, undefined, fileDialect)
      : { connId: doc.connId, db: doc.db };
    const { editorCollapsed, autoRunReadOnly } =
      connById(targetConnId).dialect === 'redis'
        ? planRedisDocOpen(content)
        : { editorCollapsed: false, autoRunReadOnly: false };
    const id = openDoc({ title: name, connId: targetConnId, db: targetDb, sql: content, filePath, editorCollapsed });
    if (autoRunReadOnly) {
      hydratedRedisDocsRef.current.add(id);
      setAutoRun(id);
    }
  };

  const openLocalSqlFile = async () => {
    try {
      if (isWailsRuntime()) {
        const file = await openLocalSqlFileBackend(t('query.openLocalSqlMenu'));
        if (!file) return;
        const existing = docs.find((x) => x.kind === 'query' && x.filePath === file.path);
        if (existing) {
          setActiveId(existing.id);
          return;
        }
        openLocalContentInTab(file.name, file.content, file.path);
        notify(t('app.openedLocalFileToast', { name: file.name }));
      } else {
        sqlFileInputRef.current?.click();
      }
    } catch (e) {
      notify(t('app.openLocalFileFailed', { error: e instanceof Error ? e.message : String(e) }));
    }
  };

  const handleBrowserSqlFilePicked = (file?: File | null) => {
    if (!file) return;
    const reader = new FileReader();
    reader.onload = () => {
      const content = (typeof reader.result === 'string' ? reader.result : '').replace(/^\uFEFF/, '');
      openLocalContentInTab(file.name, content);
      notify(t('app.openedLocalFileToast', { name: file.name }));
    };
    reader.readAsText(file, 'utf-8');
  };

  const saveDoc = async (targetDocId = doc.id, closeAfter = false) => {
    const target = docsRef.current.find((x) => x.id === targetDocId);
    if (!target || target.kind !== 'query') {
      notify(t('query.saveCurrentTabDisabledTip'));
      return;
    }
    if (target.savedQueryId) {
      const existing = savedQueries.find((x) => x.id === target.savedQueryId);
      if (existing) {
        try {
          const updated = await upsertSavedQuery({
            id: existing.id,
            title: target.title.trim() || existing.title,
            description: existing.description,
            dialect: existing.dialect || connById(target.connId).dialect,
            connId: existing.connId,
            db: existing.db,
            sql: target.sql,
            pinned: existing.pinned,
            viewMode: docViewMode(target),
          });
          patchDoc(target.id, (d) => ({ ...d, title: updated.title, savedSql: target.sql, savedQueryId: updated.id }));
          notify(t('app.savedQueryUpdatedToast', { title: updated.title }));
          if (closeAfter) performCloseDoc(target.id);
          return;
        } catch (e) {
          notify(t('app.saveQueryFailed', { error: e instanceof Error ? e.message : String(e) }));
          return;
        }
      }
    }
    if (target.filePath && isWailsRuntime()) {
      await saveLocalSqlFile(target.id, false, closeAfter);
      return;
    }
    setSaveQueryModal({ docId: target.id, afterSaveCloseId: closeAfter ? target.id : undefined });
  };
  const saveDocRef = useRef(saveDoc);
  saveDocRef.current = saveDoc;

  const saveDocAs = (targetDocId = doc.id) => {
    const target = docs.find((x) => x.id === targetDocId);
    if (!target || target.kind !== 'query') return;
    setSaveQueryModal({ docId: target.id });
  };

  const openSaveAsSnippet = (targetDocId = doc.id) => {
    const target = docs.find((x) => x.id === targetDocId) ?? editorDoc;
    if (!target || target.kind !== 'query') return;
    const sel = target.id === editorDoc.id ? editorRef.current?.getSelection()?.text : '';
    const body = (sel && sel.trim()) || target.sql;
    const tc = connById(target.connId);
    setSnippetModal({
      title: target.title && !/^Query \d+$/i.test(target.title) ? target.title : '',
      description: '',
      dialect: tc.dialect,
      tags: '',
      body,
    });
  };

  const handleSaveQueryModalSubmit = async (data: {
    id?: string;
    title: string;
    description: string;
    pinned: boolean;
    bindConn: boolean;
    sql: string;
  }) => {
    if (!saveQueryModal) return;
    setLibrarySaving(true);
    try {
      const targetDoc = saveQueryModal.docId ? docs.find((x) => x.id === saveQueryModal.docId) : undefined;
      const editing = saveQueryModal.editingQuery;
      const openLinkedDoc = editing ? docs.find((d) => d.kind === 'query' && d.savedQueryId === editing.id) : undefined;
      const targetConn = targetDoc ? connById(targetDoc.connId) : editing?.connId ? connById(editing.connId) : conn;
      const targetDb = targetDoc ? targetDoc.db : (editing?.db ?? doc.db);
      const saved = await upsertSavedQuery({
        id: data.id,
        title: data.title,
        description: data.description,
        dialect: editing?.dialect || targetConn.dialect,
        connId: data.bindConn ? (targetDoc?.connId ?? editing?.connId ?? doc.connId) : '',
        db: data.bindConn ? targetDb : '',
        sql: data.sql,
        pinned: data.pinned,
        viewMode: targetDoc
          ? docViewMode(targetDoc)
          : (editing?.viewMode || (openLinkedDoc ? docViewMode(openLinkedDoc) : '')),
      });
      if (targetDoc) {
        patchDoc(targetDoc.id, (d) => ({
          ...d,
          title: saved.title,
          savedQueryId: saved.id,
          savedSql: d.sql,
        }));
      } else {
        setDocs((ds) =>
          ds.map((d) => (d.savedQueryId === saved.id ? { ...d, title: saved.title } : d))
        );
      }
      const closeId = saveQueryModal.afterSaveCloseId;
      setSaveQueryModal(null);
      notify(data.id ? t('app.savedQueryUpdatedToast', { title: saved.title }) : t('app.savedQueryCreatedToast', { title: saved.title }));
      if (closeId) performCloseDoc(closeId);
    } catch (e) {
      notify(t('app.saveQueryFailed', { error: e instanceof Error ? e.message : String(e) }));
    } finally {
      setLibrarySaving(false);
    }
  };

  const handleSaveSnippetSubmit = async (data: {
    id?: string;
    title: string;
    description: string;
    dialect: string;
    tags: string;
    body: string;
  }) => {
    setLibrarySaving(true);
    try {
      if (demoMode) {
        const now = new Date().toISOString();
        const existing = data.id ? customSnippets.find((x) => x.id === data.id) : undefined;
        const rec: CustomSnippet = {
          id: data.id || `snip-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 6)}`,
          title: data.title,
          description: data.description,
          dialect: data.dialect,
          tags: data.tags,
          body: data.body,
          createdAt: existing?.createdAt ?? now,
          updatedAt: now,
        };
        persistDemoSnippets([rec, ...customSnippets.filter((x) => x.id !== rec.id)]);
      } else {
        await saveSnippetBackend(data);
        await refreshSqlLibrary();
      }
      setSnippetModal(null);
      notify(t('app.snippetSavedToast', { title: data.title }));
    } catch (e) {
      notify(t('app.snippetSaveFailed', { error: e instanceof Error ? e.message : String(e) }));
    } finally {
      setLibrarySaving(false);
    }
  };

  const openSavedQueryInTab = (q: SavedQuery) => {
    const existing = docs.find((d) => d.kind === 'query' && d.savedQueryId === q.id);
    if (existing) {
      setActiveId(existing.id);
      if (connById(existing.connId).dialect === 'redis' && !runs[existing.id]?.outcome && !runs[existing.id]?.running) {
        if (planRedisDocOpen(existing.sql, q.viewMode).autoRunReadOnly) {
          hydratedRedisDocsRef.current.add(existing.id);
          setAutoRun(existing.id);
        }
      }
      return;
    }
    const { connId: targetConnId, db: targetDb } = resolveTargetConnAndDb(q.connId, q.db, q.dialect);
    const { editorCollapsed, autoRunReadOnly } =
      connById(targetConnId).dialect === 'redis'
        ? planRedisDocOpen(q.sql, q.viewMode)
        : { editorCollapsed: false, autoRunReadOnly: false };
    const id = openDoc({
      title: q.title,
      connId: targetConnId,
      db: targetDb,
      sql: q.sql,
      savedQueryId: q.id,
      editorCollapsed,
    });
    if (autoRunReadOnly) {
      hydratedRedisDocsRef.current.add(id);
      setAutoRun(id);
    }
  };

  const openHistoryEntryInTab = (h: HistoryEntry) => {
    const { connId: targetConnId, db: targetDb } = resolveTargetConnAndDb(h.connId, h.db);
    const targetConn = connById(targetConnId);
    const { editorCollapsed, autoRunReadOnly } =
      targetConn.dialect === 'redis' ? planRedisDocOpen(h.sql) : { editorCollapsed: false, autoRunReadOnly: false };
    const title = targetConn.dialect === 'redis' ? suggestQueryTitle('', h.sql) : t('app.tabTitleHistoryQuery');
    const id = openDoc({
      title,
      connId: targetConnId,
      db: targetDb,
      sql: h.sql.endsWith('\n') ? h.sql : h.sql + '\n',
      editorCollapsed,
    });
    if (autoRunReadOnly) {
      hydratedRedisDocsRef.current.add(id);
      setAutoRun(id);
    }
  };

  const runMongoSnippet = (mql: string, targetDb?: string) => {
    if (!isQuery || run.running) return;
    const d = doc;
    const effectiveDb = targetDb || d.db;
    const stmt: Statement = { text: mql, from: 0, to: mql.length, index: 0 };
    const blocked = preflight([stmt], { conn, db: effectiveDb, limit: docLimit, lineOf: () => 1 });
    if (blocked) {
      patchRun(d.id, (r) => ({ ...r, running: false, outcome: blocked, view: { kind: 'messages' }, pending: {}, pendingDeletes: {}, pendingUndo: {} }));
      return;
    }

    const execWrite = async () => {
      const curRun = runs[d.id];
      const activeRs =
        curRun?.view.kind === 'result'
          ? curRun.outcome?.resultSets[curRun.view.index] ?? curRun.outcome?.resultSets[0]
          : curRun?.outcome?.resultSets[0];
      const refreshSql = (activeRs?.baseSql?.trim() || editorRef.current?.getText()?.trim() || d.sql.trim());
      const canAutoRefresh = Boolean(
        activeRs &&
          /\.(?:find|findOne|aggregate)\s*\(/.test(refreshSql) &&
          !/\.(?:insertOne|insertMany|updateOne|updateMany|replaceOne|deleteOne|deleteMany|drop|renameCollection|compact)\s*\(/.test(refreshSql) &&
          !/["']\$(?:out|merge)["']|\$(?:out|merge)\s*:/.test(refreshSql)
      );

      if (!canAutoRefresh) {
        await execute(effectiveDb === d.db ? d : { ...d, db: effectiveDb }, [stmt], mql);
        return;
      }

      const ctrl = new AbortController();
      const runId = `mwrite-${Date.now().toString(36)}`;
      aborts.current.set(d.id, { ctrl, runId });
      patchRun(d.id, (r) => ({ ...r, running: true, runId }));
      try {
        let writeOut: ExecOutcome;
        if (demoMode) {
          writeOut = await demoExecuteStatements([stmt], ctxFor({ ...d, db: effectiveDb }, ctrl.signal, mql));
        } else {
          const mui = getMongoUi(d, connById(d.connId));
          writeOut = await mongoRunBackend({
            runId,
            tabId: d.id,
            connId: d.connId,
            db: effectiveDb,
            script: mql,
            limit: d.limit ?? 200,
            readPref: mui.readPref || undefined,
            maxTimeMs: mui.maxTimeMs,
          });
        }
        const errMsg = writeOut.messages.find((m) => m.level === 'error');
        const warnMsg = writeOut.messages.find((m) => m.level === 'warn');
        const lastMsg = writeOut.messages[writeOut.messages.length - 1];
        setHistory((prev) => [
          {
            id: `h${Date.now().toString(36)}`,
            at: Date.now(),
            docId: d.id,
            connId: d.connId,
            db: effectiveDb,
            sql: mql.trim(),
            ok: !errMsg && !writeOut.cancelled,
            durationMs: writeOut.durationMs,
            rows: writeOut.rowsTotal,
          },
          ...prev.slice(0, 199),
        ]);
        if (errMsg) {
          patchRun(d.id, (r) => ({
            ...r,
            running: false,
            outcome: {
              ...(r.outcome ?? { resultSets: [], durationMs: 0, rowsTotal: 0, messages: [] }),
              messages: [...(r.outcome?.messages ?? []), ...writeOut.messages],
            },
            view: { kind: 'messages' },
          }));
          notify(errMsg.text);
          return;
        }
        if (lastMsg?.text) {
          notify(lastMsg.text);
        }
        if (warnMsg) {
          patchRun(d.id, (r) => ({
            ...r,
            running: false,
            outcome: r.outcome
              ? { ...r.outcome, messages: [...r.outcome.messages, ...writeOut.messages] }
              : writeOut,
          }));
          return;
        }
      } catch (e) {
        patchRun(d.id, (r) => ({ ...r, running: false }));
        notify(e instanceof Error ? e.message : String(e));
        return;
      } finally {
        aborts.current.delete(d.id);
      }

      const rStmts = splitStatements(refreshSql, 'mongodb');
      if (rStmts.length > 0) {
        await execute(d, rStmts, refreshSql);
      }
    };

    if (conn.env === 'PROD' && !conn.readOnly) {
      setConfirm({
        conn,
        db: effectiveDb,
        title: t('app.confirmProdMqlTitle'),
        statements: [mql],
        locate: t('app.confirmProdMqlLocate'),
        skipped: 0,
        onConfirm: () => void execWrite(),
      });
      return;
    }
    void execWrite();
  };

  const explainMongoCode = async (code: string) => {
    if (!isQuery || run.running) return;
    const d = doc;
    const ctrl = new AbortController();
    const runId = `exp-${Date.now().toString(36)}`;
    aborts.current.set(d.id, { ctrl, runId });
    patchRun(d.id, (r) => ({ ...r, running: true, runId }));
    try {
      if (demoMode) {
        const stmt: Statement = { text: code, from: 0, to: code.length, index: 0 };
        const ex = await demoExplainStatement(stmt, ctxFor(d, ctrl.signal, code), 'analyze');
        patchRun(d.id, (r) => {
          const prev = r.outcome ?? { resultSets: [], messages: [], durationMs: 0, rowsTotal: 0 };
          return {
            ...r,
            running: false,
            outcome: { ...prev, plan: ex.plan ?? prev.plan, messages: [...prev.messages, ...ex.messages] },
            view: ex.plan ? { kind: 'plan' } : { kind: 'messages' },
          };
        });
      } else {
        const plan = await mongoExplainBackend(d.connId, d.db, code, 'analyze');
        patchRun(d.id, (r) => {
          const prev = r.outcome ?? { resultSets: [], messages: [], durationMs: 0, rowsTotal: 0 };
          return { ...r, running: false, outcome: { ...prev, plan }, view: { kind: 'plan' } };
        });
      }
    } catch (e) {
      const errMsg: Message = {
        id: `m-${Date.now()}`,
        time: new Date().toTimeString().slice(0, 8),
        level: 'error',
        text: t('app.mongoExplainFailed', { error: e instanceof Error ? e.message : String(e) }),
      };
      patchRun(d.id, (r) => {
        const prev = r.outcome ?? { resultSets: [], messages: [], durationMs: 0, rowsTotal: 0 };
        return { ...r, running: false, outcome: { ...prev, messages: [...prev.messages, errMsg] }, view: { kind: 'messages' } };
      });
    } finally {
      aborts.current.delete(d.id);
    }
  };

  const describeAtCursor = () => {
    if (conn.dialect === 'redis') {
      const redisTargetKey =
        run.outcome?.resultSets?.[0]?.redisKey?.key ||
        extractRedisCommandKey(isRedisCollapsed ? doc.sql : (cursor.statement?.text ?? doc.sql));
      if (redisTargetKey) {
        openInspector({
          catalog: doc.db,
          namespace: doc.db,
          kind: 'table',
          name: redisTargetKey,
          tab: 'columns',
        });
        return;
      }
    }
    const word = editorRef.current?.wordAtCursor();
    const res = word ? resolveTable(word, groups) : null;
    const defaultTab = conn.dialect === 'mongodb' ? 'schema_profile' : 'columns';
    if (res) {
      openInspector({
        catalog: doc.db,
        namespace: doc.db,
        kind: 'table',
        name: res.physical ?? res.group.templateName,
        tab: defaultTab,
      });
      return;
    }
    openInspector(groups[0] ? { catalog: doc.db, namespace: doc.db, kind: 'table', name: groups[0].templateName, tab: defaultTab } : undefined);
  };

  useEffect(() => {
    if (autoRun && autoRun === activeId) {
      setAutoRun(null);
      setTimeout(() => runQuery('all'), 0);
    }
  }, [autoRun, activeId]);

  useEffect(() => {
    if (
      !isQuery ||
      conn.dialect !== 'redis' ||
      !doc.editorCollapsed ||
      run.outcome ||
      run.running ||
      autoRun === doc.id ||
      hydratedRedisDocsRef.current.has(doc.id)
    ) {
      return;
    }
    const info = classifyRedisScript(doc.sql);
    if (info.kind === 'key-read') {
      hydratedRedisDocsRef.current.add(doc.id);
      setAutoRun(doc.id);
    }
  }, [isQuery, conn.dialect, doc.id, doc.editorCollapsed, doc.sql, run.outcome, run.running, autoRun]);

  // ---------- result-set actions ----------

  const replaceResultSet = (docId: string, rsId: string, fn: (rs: ResultSet) => ResultSet, extra: Message[] = []) =>
    patchRun(docId, (r) =>
      r.outcome
        ? {
            ...r,
            outcome: {
              ...r.outcome,
              resultSets: r.outcome.resultSets.map((s) => (s.id === rsId ? fn(s) : s)),
              messages: [...r.outcome.messages, ...extra],
            },
          }
        : r
    );

  const stageEdit = (rsId: string, e: PendingEdit) =>
    patchRun(doc.id, (r) => {
      const prevList = r.pending[rsId] ?? [];
      const existing = prevList.find((p) => p.rowIndex === e.rowIndex && p.column === e.column) ?? null;
      const list = prevList.filter((p) => !(p.rowIndex === e.rowIndex && p.column === e.column));
      if (!Object.is(e.newValue, e.oldValue)) list.push(e);
      const undoList: PendingUndoAction[] = [...(r.pendingUndo?.[rsId] ?? []), { kind: 'edit', rowIndex: e.rowIndex, column: e.column, prev: existing }];
      return {
        ...r,
        pending: { ...r.pending, [rsId]: list },
        pendingUndo: { ...(r.pendingUndo ?? {}), [rsId]: undoList },
      };
    });

  const stageDeleteRows = (rsId: string, rowIndices: number[], mode: 'toggle' | 'mark' | 'unmark') => {
    if (rowIndices.length === 0) return;
    patchRun(doc.id, (r) => {
      const curSet = new Set(r.pendingDeletes?.[rsId] ?? []);
      const changed: number[] = [];
      let added = true;
      if (mode === 'toggle') {
        const allIn = rowIndices.every((idx) => curSet.has(idx));
        added = !allIn;
        for (const idx of rowIndices) {
          if (allIn) {
            if (curSet.delete(idx)) changed.push(idx);
          } else {
            if (!curSet.has(idx)) {
              curSet.add(idx);
              changed.push(idx);
            }
          }
        }
      } else if (mode === 'mark') {
        added = true;
        for (const idx of rowIndices) {
          if (!curSet.has(idx)) {
            curSet.add(idx);
            changed.push(idx);
          }
        }
      } else {
        added = false;
        for (const idx of rowIndices) {
          if (curSet.delete(idx)) changed.push(idx);
        }
      }
      if (changed.length === 0) return r;
      const nextDeletes = Array.from(curSet).sort((a, b) => a - b);
      const undoList = [...(r.pendingUndo?.[rsId] ?? []), { kind: 'delete' as const, rowIndices: changed, added }];
      return {
        ...r,
        pendingDeletes: { ...(r.pendingDeletes ?? {}), [rsId]: nextDeletes },
        pendingUndo: { ...(r.pendingUndo ?? {}), [rsId]: undoList },
      };
    });
  };

  const undoPending = (rsId: string) => {
    patchRun(doc.id, (r) => {
      const undoList = r.pendingUndo?.[rsId] ?? [];
      if (undoList.length === 0) return r;
      const last = undoList[undoList.length - 1];
      const nextUndo = undoList.slice(0, -1);
      if (last.kind === 'edit') {
        const nextList = (r.pending[rsId] ?? []).filter((p) => !(p.rowIndex === last.rowIndex && p.column === last.column));
        if (last.prev) nextList.push(last.prev);
        return {
          ...r,
          pending: { ...r.pending, [rsId]: nextList },
          pendingUndo: { ...(r.pendingUndo ?? {}), [rsId]: nextUndo },
        };
      }
      const curSet = new Set(r.pendingDeletes?.[rsId] ?? []);
      for (const idx of last.rowIndices) {
        if (last.added) curSet.delete(idx);
        else curSet.add(idx);
      }
      return {
        ...r,
        pendingDeletes: { ...(r.pendingDeletes ?? {}), [rsId]: Array.from(curSet).sort((a, b) => a - b) },
        pendingUndo: { ...(r.pendingUndo ?? {}), [rsId]: nextUndo },
      };
    });
  };

  const applyEdits = (rsId: string, items: ApplyMutationItem[], skipped: number) => {
    const d = doc;
    const go = async () => {
      try {
        const targetConn = connById(d.connId);
        let msg: Message;
        if (demoMode) {
          msg = await demoApplyUpdates(items.map((i) => i.sql), ctxFor(d, new AbortController().signal));
        } else if (targetConn.dialect === 'redis') {
          const out = await executeScriptBackend({
            runId: `redis-edit-${Date.now().toString(36)}`,
            tabId: d.id,
            connId: d.connId,
            schema: d.db,
            sql: items.map((i) => i.sql).join('\n'),
            limit: 200,
            txMode: 'auto',
            includePlan: false,
          });
          const errMsg = out.messages.find((m) => m.level === 'error');
          if (errMsg) throw new Error(errMsg.text);
          msg = out.messages[out.messages.length - 1] ?? {
            id: `m-${Date.now()}`,
            time: new Date().toTimeString().slice(0, 8),
            level: 'ok',
            text: t('demo.appliedUpdatesOk', { count: items.length, conn: targetConn.name }),
          };
        } else {
          msg = await applyEditsBackend(d.connId, d.db, items.map((i) => i.sql));
        }
        const updateItems = items.filter((i) => i.kind === 'update' && i.edit);
        const deletedSet = new Set(items.filter((i) => i.kind === 'delete').map((i) => i.rowIndex));
        const deletedSorted = Array.from(deletedSet).sort((a, b) => a - b);
        const remapIndex = (idx: number) => {
          let shift = 0;
          for (const dIdx of deletedSorted) {
            if (dIdx < idx) shift++;
            else break;
          }
          return idx - shift;
        };

        replaceResultSet(
          d.id,
          rsId,
          (rs) => {
            const nextRows = rs.rows
              .map((row, idx) => {
                if (deletedSet.has(idx)) return null;
                const mine = updateItems.filter((i) => i.rowIndex === idx);
                if (!mine.length) return row;
                const next = { ...row };
                for (const m of mine) {
                  if (m.edit) next[m.edit.column] = m.edit.newValue;
                }
                return next;
              })
              .filter((r): r is NonNullable<typeof r> => r !== null);
            const nextDocs = rs.docsEjson ? rs.docsEjson.filter((_, idx) => !deletedSet.has(idx)) : undefined;
            return {
              ...rs,
              rows: nextRows,
              docsEjson: nextDocs,
            };
          },
          [msg]
        );
        patchRun(d.id, (r) => {
          const appliedEdits = new Set(updateItems.map((i) => i.edit));
          const remainingEdits = (r.pending[rsId] ?? [])
            .filter((p) => !appliedEdits.has(p) && !deletedSet.has(p.rowIndex))
            .map((p) => ({ ...p, rowIndex: remapIndex(p.rowIndex) }));
          const remainingDeletes = (r.pendingDeletes?.[rsId] ?? [])
            .filter((idx) => !deletedSet.has(idx))
            .map(remapIndex);
          return {
            ...r,
            pending: { ...r.pending, [rsId]: remainingEdits },
            pendingDeletes: { ...(r.pendingDeletes ?? {}), [rsId]: remainingDeletes },
            pendingUndo: { ...(r.pendingUndo ?? {}), [rsId]: [] },
          };
        });
        notify(msg.text);
      } catch (e) {
        notify(t('app.applyEditsFailed', { error: e instanceof Error ? e.message : String(e) }));
      }
    };
    const deleteCount = items.filter((i) => i.kind === 'delete').length;
    const updateCount = items.length - deleteCount;
    const locate = items.every((i) => i.keySource === 'primary_key') ? t('app.confirmApplyPkLocate') : t('app.confirmApplyUkLocate');
    if (conn.env === 'PROD') {
      setConfirm({
        conn,
        db: d.db,
        title: deleteCount > 0 ? t('app.confirmProdWriteDeleteTitle') : t('app.confirmProdWriteTitle'),
        statements: items.map((i) => i.sql),
        locate,
        skipped,
        onConfirm: () => void go(),
      });
    } else if (deleteCount > 0) {
      setConfirmDialog({
        title: t('app.confirmDeleteDialogTitle', { count: items.length, deletes: deleteCount }),
        message:
          updateCount > 0
            ? t('app.confirmDeleteMixedMsg', { deletes: deleteCount, updates: updateCount, conn: conn.name, db: d.db })
            : t('app.confirmDeleteOnlyMsg', { deletes: deleteCount, conn: conn.name, db: d.db }),
        detail: items.map((i) => i.sql).join('\n\n'),
        tone: 'danger',
        confirmLabel: t('app.confirmDeleteSubmitBtn', { count: items.length }),
        confirmVariant: 'danger',
        cancelLabel: t('app.btnCancel'),
        onConfirm: () => void go(),
      });
    } else {
      void go();
    }
  };

  const refreshResultSet = (rs: ResultSet) => {
    const baseSql = rs.baseSql?.trim();
    if (!baseSql) return;
    const hasPending =
      Object.values(run.pending).some((list) => list.length > 0) ||
      Object.values(run.pendingDeletes ?? {}).some((list) => list.length > 0);
    const runAgain = () => {
      const targetConn = connById(doc.connId);
      const stmts = splitStatements(baseSql, targetConn.dialect);
      if (stmts.length > 0) void execute(doc, stmts, baseSql);
    };
    if (hasPending) {
      setConfirmDialog({
        title: t('app.confirmRefreshDiscardTitle'),
        message: t('app.confirmRefreshDiscardMsg'),
        tone: 'warn',
        confirmLabel: t('app.confirmRefreshBtn'),
        confirmVariant: 'primary',
        cancelLabel: t('app.btnCancel'),
        onConfirm: runAgain,
      });
      return;
    }
    runAgain();
  };

  const loadMoreRows = async (rsId: string) => {
    const rs = run.outcome?.resultSets?.find((s) => s.id === rsId);
    if (!rs) return;
    const d = doc;
    if (demoMode) {
      const next = await demoLoadMore(rs, ctxFor(d, new AbortController().signal));
      replaceResultSet(d.id, rsId, () => next);
      return;
    }
    if (!rs.backendCursor) return;
    try {
      const targetConn = connById(d.connId);
      const more =
        targetConn.dialect === 'mongodb'
          ? await mongoLoadMoreBackend(rs.backendCursor)
          : targetConn.dialect === 'redis'
            ? await redisLoadMoreBackend(rs.backendCursor)
            : await loadMoreKeysetBackend(rs.backendCursor);
      replaceResultSet(d.id, rsId, (prev) => ({
        ...prev,
        rows: [...prev.rows, ...more.rows],
        docsEjson: (more as { docsEjson?: string[] }).docsEjson
          ? [...(prev.docsEjson ?? []), ...((more as { docsEjson?: string[] }).docsEjson ?? [])]
          : prev.docsEjson,
        backendCursor: more.cursor,
        hasMore: more.hasMore,
      }));
    } catch (e) {
      notify(t('app.loadMoreFailed', { error: e instanceof Error ? e.message : String(e) }));
    }
  };

  const countRows = async (rsId: string) => {
    const rs = run.outcome?.resultSets?.find((s) => s.id === rsId);
    if (!rs) return null;
    if (demoMode) return demoExactCount(rs, ctxFor(doc, new AbortController().signal));
    if (!rs.baseSql) return null;
    try {
      const res = await exactCountBackend(doc.connId, doc.db, rs.baseSql);
      return { count: res.count, ms: res.durationMs };
    } catch (e) {
      notify(t('app.exactCountFailed', { error: e instanceof Error ? e.message : String(e) }));
      return null;
    }
  };

  // ---------- keyboard ----------

  const keys = useRef<(e: KeyboardEvent) => boolean>(() => false);
  keys.current = (e) => {
    if (
      quick !== null ||
      confirm ||
      confirmDialog ||
      saveQueryModal ||
      snippetModal ||
      connModalOpen ||
      exportTarget ||
      diffTarget ||
      createRedisKeyTarget !== null ||
      mongoDocModal !== null ||
      mongoCreateIdxModal !== null ||
      mongoCollActionModal !== null ||
      containerDetailTarget !== null ||
      createContainerTarget !== null ||
      (typeof document !== 'undefined' && document.querySelector('.modal-backdrop') !== null)
    ) {
      return false;
    }
    const mod = e.ctrlKey || e.metaKey;
    const k = e.key.toLowerCase();
    if (mod && !e.shiftKey && k === 'p') setQuick('');
    else if (mod && e.shiftKey && k === 'p') setQuick('>');
    else if (mod && k === 'enter') runQuery('current');
    else if (e.key === 'F5' || (mod && k === 'e')) runQuery('all');
    else if (mod && k === 'r') patchDoc(doc.id, (d) => ({ ...d, resultsHidden: !(d.resultsHidden ?? false) }));
    else if (mod && k === 'l') void explain('estimate');
    else if (mod && !e.shiftKey && k === 'm') {
      const next = !docIncludePlan;
      patchDoc(doc.id, (d) => ({ ...d, includePlan: next }));
      notify(next ? t('app.includePlanEnabled') : t('app.includePlanDisabled'));
    } else if (mod && k === 'n') newQuery();
    else if (mod && !e.shiftKey && k === 'b') setSide((s) => (s ? null : lastSideRef.current));
    else if (mod && !e.shiftKey && k === 's') void saveDoc();
    else if (mod && e.shiftKey && k === 's') saveDocAs();
    else if (mod && !e.shiftKey && k === 'o') void openLocalSqlFile();
    else if (e.altKey && e.shiftKey && k === 'f') format();
    else if (e.altKey && (e.key === 'Pause' || e.key === 'Cancel')) stop();
    else if ((mod && k === 'i' && !e.shiftKey) || (e.altKey && e.key === 'F1')) describeAtCursor();
    else if (mod && e.shiftKey && k === 'i') openSchemaDiff();
    else if (mod && e.shiftKey && k === 'o') openOverview();
    else if (mod && e.shiftKey && k === 'm') openSingleton('monitor');
    else if (mod && e.shiftKey && k === 'a' && conn.dialect === 'mongodb') {
      if (isQuery) {
        patchMongoUi(doc.id, conn, { mode: 'pipeline' });
      } else if (groups[0]) {
        openMongoPipeline({ connId: doc.connId, db: doc.db, group: groups[0], physical: null });
      }
    }
    else return false;
    return true;
  };

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (isWailsRuntime() && (e.ctrlKey || e.metaKey) && !e.altKey) {
        if (e.key === '+' || e.key === '=' || e.code === 'NumpadAdd') {
          e.preventDefault();
          e.stopPropagation();
          zoomActionsRef.current.zoomIn();
          return;
        }
        if (e.key === '-' || e.key === '_' || e.code === 'NumpadSubtract') {
          e.preventDefault();
          e.stopPropagation();
          zoomActionsRef.current.zoomOut();
          return;
        }
        if (e.key === '0' || e.code === 'Numpad0') {
          e.preventDefault();
          e.stopPropagation();
          zoomActionsRef.current.zoomReset();
          return;
        }
      }
      if (keys.current(e)) {
        e.preventDefault();
        e.stopPropagation();
      }
    };
    const onWheel = (e: WheelEvent) => {
      if (!isWailsRuntime() || !(e.ctrlKey || e.metaKey) || e.altKey || e.deltaY === 0) return;
      e.preventDefault();
      const now = Date.now();
      if (now - lastWheelZoomAtRef.current < 120) return;
      lastWheelZoomAtRef.current = now;
      if (e.deltaY < 0) zoomActionsRef.current.zoomIn();
      else zoomActionsRef.current.zoomOut();
    };
    window.addEventListener('keydown', onKey, true);
    window.addEventListener('wheel', onWheel, { passive: false, capture: true });
    return () => {
      window.removeEventListener('keydown', onKey, true);
      window.removeEventListener('wheel', onWheel, true);
    };
  }, []);

  // ---------- splitters ----------

  const routingStatement = useMemo(() => {
    if (cursor.statement && logicalTableIn(cursor.statement.text)) return cursor.statement;
    if (!editorDoc.sql || !editorDoc.sql.includes('@')) return null;
    return splitStatements(editorDoc.sql, editorConn.dialect).find((s) => Boolean(logicalTableIn(s.text))) ?? null;
  }, [cursor.statement, editorDoc.sql, editorConn.dialect]);

  const maxSideWidth = Math.max(
    180,
    Math.min(560, Math.floor(viewportWidth * 0.42), viewportWidth - 380)
  );
  const effectiveSideWidth = Math.max(180, Math.min(sideWidth, maxSideWidth));

  const hasMongoBar = conn.dialect === 'mongodb';
  const workspaceChromeH = (isRedisCollapsed && !hideTopRedisCommandBar ? 40 : 0) + (hasMongoBar ? 40 : 0) + 6;
  const maxEditorHeight = Math.max(90, workspaceHeight - workspaceChromeH - 160);
  const effectiveEditorHeight = Math.max(90, Math.min(editorHeight, maxEditorHeight));
  const renderedEditorHeight =
    editorConn.dialect === 'mongodb' && getMongoUi(editorDoc, editorConn).mode === 'pipeline'
      ? Math.min(maxEditorHeight, Math.max(effectiveEditorHeight, Math.min(340, maxEditorHeight)))
      : effectiveEditorHeight;

  const startDrag = (axis: 'x' | 'y', e: ReactMouseEvent) => {
    e.preventDefault();
    setDragging(axis);
    const start = axis === 'x' ? e.clientX : e.clientY;
    const startVal = axis === 'x' ? effectiveSideWidth : effectiveEditorHeight;
    const maxX = maxSideWidth;
    const liveWorkspaceH = workspaceRef.current?.clientHeight || workspaceHeight;
    const maxY = Math.max(90, liveWorkspaceH - workspaceChromeH - 160);
    const move = (ev: MouseEvent) => {
      if (axis === 'x') setSideWidth(Math.max(180, Math.min(maxX, startVal + ev.clientX - start)));
      else setEditorHeight(Math.max(90, Math.min(maxY, startVal + ev.clientY - start)));
    };
    const up = () => {
      setDragging(null);
      window.removeEventListener('mousemove', move);
      window.removeEventListener('mouseup', up);
    };
    window.addEventListener('mousemove', move);
    window.addEventListener('mouseup', up);
  };

  // ---------- quick open ----------

  const commands: Command[] = [
    { id: 'new', label: t('app.cmdNewQuery'), kbd: 'Ctrl+N', run: newQuery },
    { id: 'save-query', label: t('app.cmdSaveQuery'), kbd: 'Ctrl+S', run: () => void saveDoc() },
    { id: 'save-query-as', label: t('app.cmdSaveQueryAs'), kbd: 'Ctrl+Shift+S', run: () => saveDocAs() },
    { id: 'save-as-snippet', label: t('app.cmdSaveAsSnippet'), run: () => openSaveAsSnippet() },
    { id: 'open-local-sql', label: t('app.cmdOpenLocalSql'), kbd: 'Ctrl+O', run: () => void openLocalSqlFile() },
    { id: 'save-local-sql', label: t('app.cmdSaveLocalSql'), run: () => void saveLocalSqlFile(doc.id, true) },
    { id: 'open-library', label: t('app.cmdOpenLibrary'), run: () => setSide('snippets') },
    { id: 'conn-mgr', label: t('app.cmdManageConns'), run: () => setConnModalOpen(true) },
    { id: 'sync', label: t('app.cmdSyncCatalog'), run: () => void handleSyncCatalog() },
    { id: 'run', label: t('app.cmdRunCurrent'), kbd: 'Ctrl+Enter', run: () => runQuery('current') },
    { id: 'runall', label: t('app.cmdRunAll'), kbd: 'F5', run: () => runQuery('all') },
    { id: 'explain', label: t('app.cmdExplainEstimate'), kbd: 'Ctrl+L', run: () => void explain('estimate') },
    { id: 'analyze', label: t('app.cmdExplainAnalyze'), run: () => void explain('analyze') },
    { id: 'format', label: t('app.cmdFormatSql'), kbd: 'Shift+Alt+F', run: format },
    { id: 'results', label: t('app.cmdToggleResults'), kbd: 'Ctrl+R', run: () => patchDoc(doc.id, (d) => ({ ...d, resultsHidden: !docResultsHidden })) },
    { id: 'theme', label: theme === 'dark' ? t('app.cmdSwitchLight') : t('app.cmdSwitchDark'), run: () => setTheme((th) => (th === 'dark' ? 'light' : 'dark')) },
    { id: 'prefs', label: t('shell.prefsBtn'), run: () => setPrefsOpen(true) },
    ...(desktopRuntime
      ? [
          { id: 'zoom-in', label: t('app.cmdZoomIn'), kbd: 'Ctrl+=', run: zoomIn },
          { id: 'zoom-out', label: t('app.cmdZoomOut'), kbd: 'Ctrl+-', run: zoomOut },
          { id: 'zoom-reset', label: t('app.cmdZoomReset'), kbd: 'Ctrl+0', run: zoomReset },
        ]
      : []),
    { id: 'lang-system', label: t('app.cmdLangSystem'), run: () => setPreference('system') },
    { id: 'lang-en', label: t('app.cmdLangEn'), run: () => setPreference('en') },
    { id: 'lang-zh', label: t('app.cmdLangZh'), run: () => setPreference('zh-CN') },
    { id: 'overview', label: t('app.cmdServerOverview'), kbd: 'Ctrl+Shift+O', run: () => openOverview() },
    { id: 'rules', label: t('app.cmdOpenRules'), run: () => openSingleton('rules') },
    { id: 'inspector', label: t('app.cmdOpenInspector'), kbd: 'Ctrl+I', run: () => describeAtCursor() },
    { id: 'shard-drift', label: t('app.cmdShardDrift'), run: () => openInspector({ catalog: doc.db, namespace: doc.db, kind: 'table', name: groups[0]?.templateName || '', tab: 'drift' }) },
    { id: 'schema-diff', label: t('app.cmdSchemaDiff'), kbd: 'Ctrl+Shift+I', run: () => openSchemaDiff() },
    { id: 'designer', label: t('app.cmdDesigner'), run: () => openDesigner() },
    { id: 'transfer', label: t('app.cmdTransfer'), run: () => openTransfer() },
    { id: 'audit', label: t('app.cmdAuditLog'), run: () => openAudit() },
    { id: 'capacity', label: t('app.cmdCapacity'), run: () => openSingleton('capacity') },
    { id: 'monitor', label: t('app.cmdMonitor'), run: () => openSingleton('monitor') },
    { id: 'internals', label: t('app.cmdInternals'), run: () => openSingleton('internals') },
    ...connections
      .filter((c) => c.id !== doc.connId)
      .map((c) => ({
        id: `conn-${c.id}`,
        label: t('app.cmdSwitchConn', { name: c.name, env: c.env }),
        run: () => switchDocContext(doc.id, c.id),
      })),
    { id: 'close', label: t('app.cmdCloseTab'), run: () => closeDoc(doc.id) },
  ];

  const onQuickTable = (g: GroupInfo, physical: string | null, action: TableAction) => {
    const t: TableRef = { connId: doc.connId, db: doc.db, group: g, physical };
    if (action === 'select') openSelect(t);
    else if (action === 'describe') {
      openInspector({
        catalog: doc.db,
        namespace: doc.db,
        kind: 'table',
        name: physical ?? g.templateName,
        tab: 'columns',
      });
    } else {
      addRecent(g, physical);
      setSide('explorer');
      setReveal({ connId: doc.connId, db: doc.db, groupKey: g.key, physical, nonce: Date.now() });
    }
  };

  const searchTablesForEditor = useMemo(() => {
    if (demoMode) return undefined;
    return async (prefix: string) => {
      const res = await searchCatalog({ connId: editorDoc.connId, schema: editorDoc.db, query: prefix, limit: 40 });
      return res.hits;
    };
  }, [demoMode, editorDoc.connId, editorDoc.db]);

  const ensureColumnsForEditor = useMemo(() => {
    if (demoMode) return undefined;
    return (groupKey: string) => ensureGroupColumns(editorDoc.connId, editorDoc.db, groupKey);
  }, [demoMode, editorDoc.connId, editorDoc.db, ensureGroupColumns]);

  const searchCatalogForQuickOpen = useMemo(() => {
    if (demoMode) return undefined;
    return (q: string, lim: number) => searchCatalog({ connId: doc.connId, schema: doc.db, query: q, limit: lim });
  }, [demoMode, doc.connId, doc.db]);

  // ---------- render ----------

  const outcome = run.outcome;
  const lastRun = outcome && run.lastRunAt ? t('app.lastRunStatus', { rows: outcome.rowsTotal.toLocaleString(locale), ms: outcome.durationMs }) : null;
  const docHistory = history.filter((h) => h.docId === doc.id);

  const ruleConfiguredDbsForActiveConn = useMemo(
    () => new Set(savedRulePacks.filter((p) => p.connId === doc.connId && p.ruleCount > 0).map((p) => p.schema)),
    [savedRulePacks, doc.connId]
  );

  const pendingSummaries = useMemo<PendingResultSummary[]>(() => {
    const out: PendingResultSummary[] = [];
    const results = run.outcome?.resultSets ?? [];
    results.forEach((rs, rsIndex) => {
      const edits = run.pending[rs.id] ?? [];
      const deletes = run.pendingDeletes?.[rs.id] ?? [];
      if (edits.length > 0 || deletes.length > 0) {
        out.push({
          rsId: rs.id,
          rsIndex,
          title: rs.title,
          sourceTable: rs.sourceTable,
          edits,
          deletes,
        });
      }
    });
    return out;
  }, [run.outcome, run.pending, run.pendingDeletes]);

  const activeRouting = useRoutingState({
    enabled: isQuery && conn.dialect !== 'mongodb' && conn.dialect !== 'redis',
    statement: routingStatement,
    groups: editorGroups,
    connId: editorDoc.connId,
    db: editorDoc.db,
    demoMode,
    onApplyChanges: (changes) => editorRef.current?.applyChanges(changes),
  });

  useEffect(() => {
    if (!activeRouting && routeDrawerOpen) setRouteDrawerOpen(false);
  }, [activeRouting, routeDrawerOpen]);

  const workspaceMode = workspaceModeOfDoc(doc.kind);
  lastDocByModeRef.current[workspaceMode] = doc.id;
  const queryDocs = useMemo(() => docs.filter((d) => d.kind === 'query'), [docs]);
  const mongoWatchDoc = useMemo(() => docs.find((d) => d.kind === 'mongo-watch'), [docs]);

  const handleSelectWorkspaceMode = (mode: WorkspaceMode) => {
    if (mode === workspaceMode) return;
    if (mode === 'query') {
      const target =
        docs.find((d) => d.id === lastQueryId.current && d.kind === 'query') ??
        docs.find((d) => d.kind === 'query');
      if (target) setActiveId(target.id);
      else newQuery();
      return;
    }
    const rememberedId = lastDocByModeRef.current[mode];
    const remembered = rememberedId
      ? docs.find((d) => d.id === rememberedId && workspaceModeOfDoc(d.kind) === mode)
      : undefined;
    if (remembered) {
      setActiveId(remembered.id);
      return;
    }
    const existing = docs.find((d) => workspaceModeOfDoc(d.kind) === mode);
    if (existing) {
      setActiveId(existing.id);
      return;
    }
    if (mode === 'schema') {
      openSingleton('rules');
    } else if (mode === 'diagnostics') {
      const monitorDisabled = Boolean(capabilitiesByConn[doc.connId]?.features['monitor.sessions']?.reason);
      if (monitorDisabled) openOverview();
      else openSingleton('monitor');
    } else {
      openAudit();
    }
  };

  const toggleSidebar = () => setSide((s) => (s ? null : lastSideRef.current));

  return (
    <div className="app" style={dragging ? { cursor: dragging === 'x' ? 'col-resize' : 'row-resize', userSelect: 'none' } : undefined}>
      <TopBar
        conn={conn}
        db={doc.db}
        connections={connections}
        activeDocKind={doc.kind}
        workspaceMode={workspaceMode}
        sidebarOpen={Boolean(side)}
        prefsOpen={prefsOpen}
        ruleConfiguredDbs={ruleConfiguredDbsForActiveConn}
        demoMode={demoMode}
        pgSchemasByDb={pgSchemasByDb}
        onSelectWorkspaceMode={handleSelectWorkspaceMode}
        onToggleSidebar={toggleSidebar}
        onPickConnection={(connId, db) => switchDocContext(doc.id, connId, db)}
        onPickDb={(db) => switchDocContext(doc.id, doc.connId, db)}
        onRefreshDbs={(cid) => void handleRefreshDatabases(cid)}
        onManageConnections={() => {
          setConnEditId(null);
          setConnModalOpen(true);
        }}
        onQuickOpen={() => setQuick('')}
        onOpenPreferences={() => setPrefsOpen((o) => !o)}
        onOpenOverview={() => openOverview()}
      />
      <div className="body">
        {side && (
          <>
            <aside className="side" style={{ width: effectiveSideWidth }} aria-label={t('app.sidebarAria')}>
              <SideSwitcher side={side} onSelect={setSide} onCollapse={() => setSide(null)} />
              {side === 'explorer' && (
                <>
                  <div className="side-explorer-main">
                    <ObjectExplorer
                  connections={connections}
                  activeConnId={doc.connId}
                  activeDb={doc.db}
                  demoMode={demoMode}
                  groupsForDb={groupsForDb}
                  loadedDbs={loadedDbs}
                  syncingDbs={syncingDbs}
                  refreshingConns={refreshingConns}
                  pgSchemasByDb={pgSchemasByDb}
                  loadingPgDbs={loadingPgDbs}
                  driftByDb={driftByDb}
                  redisKeyspace={redisKeyspace}
                  dbSizesByConn={dbSizesByConn}
                  capabilitiesByConn={capabilitiesByConn}
                  rowHeight={26}
                  reveal={reveal}
                  onUseConnection={(connId, db) => switchDocContext(doc.id, connId, db)}
                  onEnsureDb={(cid, db) => void ensureDbLoaded(cid, db)}
                  onEnsurePgSchemas={(cid, pgDb, force) => void ensurePgSchemas(cid, pgDb, force)}
                  onSyncDb={(cid, db) => void handleSyncCatalog(cid, db)}
                  onInspectDiff={(cid, db) => setDiffTarget({ connId: cid, connName: connById(cid).name, db })}
                  onRefreshDbs={(cid) => void handleRefreshDatabases(cid)}
                  onDismissDrift={(cid, db, fp) => dismissDriftFor(cid, db, fp)}
                  onNewConnection={() => {
                    setConnEditId(null);
                    setConnModalOpen(true);
                  }}
                  onEditConnection={(cid) => {
                    setConnEditId(cid);
                    setConnModalOpen(true);
                  }}
                  onInspectContainer={(cid, path) => setContainerDetailTarget({ connId: cid, path })}
                  onCreateContainer={(cid, kind, catalog) => setCreateContainerTarget({ connId: cid, kind, catalog })}
                  onLoadSchema={(cid, db, gk) => void handleLoadSchema(cid, db, gk)}
                  onOpenSelect={openSelect}
                  onOpenPipeline={openMongoPipeline}
                  onOpenMongoWatch={openMongoWatch}
                  onOpenMonitorNs={openMonitorNs}
                  onMongoInsertDoc={(cid, targetDb, coll) =>
                    setMongoDocModal({
                      connId: cid,
                      db: targetDb,
                      collection: coll,
                      mode: 'insertOne',
                      group: groupsForDb(cid, targetDb).find((g) => (g.templateName || g.key.replace(/^@/, '')) === coll),
                    })
                  }
                  onMongoCreateIndex={(cid, targetDb, coll, fields) =>
                    setMongoCreateIdxModal({ connId: cid, db: targetDb, collection: coll, fields })
                  }
                  onMongoCollectionAction={(cid, targetDb, coll, action) =>
                    setMongoCollActionModal({ connId: cid, db: targetDb, collection: coll, action })
                  }
                  onDescribe={describe}
                  onInspectObject={(t, tab) => {
                    const tc = connById(t.connId);
                    const pg = !demoMode && tc.dialect === 'postgres' ? splitPgScope(t.db, tc.defaultDatabase, tc.databases) : null;
                    openInspector(
                      {
                        catalog: pg?.database ?? t.db,
                        namespace: pg?.schema ?? t.db,
                        kind: 'table',
                        name: t.physical ?? t.group.templateName,
                        tab: tab ?? 'columns',
                      },
                      t.connId,
                      t.db
                    );
                  }}
                  onOpenSchemaDiff={(cid, targetDb, scope) => openSchemaDiff(cid, targetDb, scope)}
                  onDesignTable={(cid, targetDb, tbl, mode, gk) => openDesigner({ connId: cid, db: targetDb, table: tbl, mode, groupKey: gk })}
                  onOpenTransfer={(cid, targetDb, tab, tbl) => openTransfer({ connId: cid, db: targetDb, tab, table: tbl })}
                  onNewRedisKey={(cid, targetDb, prefix) => setCreateRedisKeyTarget({ connId: cid, db: targetDb, initialPrefix: prefix })}
                  onOpenRedisKey={(cid, targetDb, keyName) => openRedisKey(cid, targetDb, keyName, false)}
                  onScanRedisPrefix={scanRedisPrefix}
                  onDeleteRedisKey={deleteRedisKey}
                  onInsert={insertText}
                  onCopy={(txt) => copyText(txt).then(() => notify(t('app.copiedToast', { what: txt })))}
                  onCapacity={(cid, targetDb) => openSingleton('capacity', cid, targetDb)}
                  onOverview={(cid, subTab) => openOverview(cid, subTab)}
                      onRules={(cid, targetDb) => openSingleton('rules', cid, targetDb)}
                      onRefresh={() => void handleSyncCatalog()}
                    />
                  </div>
                  <ExplorerQuickDock
                    activeConnId={doc.connId}
                    activeDb={doc.db}
                    dialect={conn.dialect}
                    savedQueries={savedQueries}
                    customSnippets={customSnippets}
                    recentTables={recent}
                    onOpenSavedQuery={openSavedQueryInTab}
                    onSelectRecentTable={(cid, targetDb, groupKey) => {
                      const list = groupsForDb(cid, targetDb);
                      const grp = list.find((g) => g.key === groupKey || g.templateName === groupKey);
                      if (grp) {
                        openSelect({ connId: cid, db: targetDb, group: grp, physical: null });
                      } else {
                        setReveal({ connId: cid, db: targetDb, groupKey, physical: null, nonce: Date.now() });
                      }
                    }}
                    onInsertSnippet={insertText}
                    onOpenFullLibrary={() => setSide('snippets')}
                  />
                </>
              )}
              {side === 'history' && (
                <HistoryPanel
                  history={history}
                  onInsert={insertText}
                  onOpen={openHistoryEntryInTab}
                  onClear={() => {
                    setHistory([]);
                    if (!demoMode) void clearQueryHistoryBackend();
                  }}
                />
              )}
              {side === 'snippets' && (
                <SqlLibraryPanel
                  savedQueries={savedQueries}
                  customSnippets={customSnippets}
                  connections={connections}
                  activeConnId={doc.connId}
                  activeDb={doc.db}
                  dialect={conn.dialect}
                  canSaveCurrentTab={isQuery}
                  openSavedIds={new Set(docs.map((d) => d.savedQueryId).filter((x): x is string => Boolean(x)))}
                  onOpenSavedQuery={openSavedQueryInTab}
                  onInsertSql={insertText}
                  onOpenSnippetInTab={(title, body) => openDoc({ title, sql: body })}
                  onSaveCurrentTab={() => void saveDoc()}
                  onOpenLocalFile={() => void openLocalSqlFile()}
                  onEditSavedQuery={(q) => setSaveQueryModal({ editingQuery: q })}
                  onTogglePinSavedQuery={(q) => {
                    void upsertSavedQuery({
                      id: q.id,
                      title: q.title,
                      description: q.description,
                      dialect: q.dialect,
                      connId: q.connId,
                      db: q.db,
                      sql: q.sql,
                      pinned: !q.pinned,
                      viewMode: q.viewMode ?? '',
                    });
                  }}
                  onExportSavedQuerySql={(q) => {
                    const name = sanitizeSqlFilename(q.title, q.dialect);
                    if (isWailsRuntime()) {
                      void saveLocalSqlFileBackend({ suggestedName: name, content: q.sql, forceSaveAs: true }).then((res) => {
                        if (res) notify(t('app.savedLocalFileToast', { name: res.name }));
                      });
                    } else {
                      triggerSqlDownload(name, q.sql);
                      notify(t('app.savedLocalFileToast', { name }));
                    }
                  }}
                  onDeleteSavedQuery={(q) => {
                    setConfirmDialog({
                      title: t('query.actionDelete'),
                      message: t('query.deleteSavedQueryConfirm', { title: q.title }),
                      tone: 'danger',
                      confirmLabel: t('query.actionDelete'),
                      confirmVariant: 'danger',
                      cancelLabel: t('app.btnCancel'),
                      onConfirm: () => {
                        void (async () => {
                          if (demoMode) {
                            persistDemoSavedQueries(savedQueries.filter((x) => x.id !== q.id));
                          } else {
                            await deleteSavedQueryBackend(q.id);
                            await refreshSqlLibrary();
                          }
                          setDocs((ds) =>
                            ds.map((d) =>
                              d.savedQueryId === q.id
                                ? { ...d, savedQueryId: undefined, savedSql: d.filePath ? d.savedSql : '' }
                                : d
                            )
                          );
                          notify(t('app.savedQueryDeletedToast', { title: q.title }));
                        })();
                      },
                    });
                  }}
                  onNewSnippet={() =>
                    setSnippetModal({
                      title: '',
                      description: '',
                      dialect: conn.dialect,
                      tags: '',
                      body: '',
                    })
                  }
                  onEditSnippet={(draft) => setSnippetModal(draft)}
                  onDeleteCustomSnippet={(s, isBuiltinReset) => {
                    setConfirmDialog({
                      title: isBuiltinReset ? t('query.actionResetBuiltin') : t('query.actionDelete'),
                      message: isBuiltinReset
                        ? t('query.resetBuiltinSnippetConfirm', { title: s.title })
                        : t('query.deleteSnippetConfirm', { title: s.title }),
                      tone: isBuiltinReset ? 'warn' : 'danger',
                      confirmLabel: isBuiltinReset ? t('query.actionResetBuiltin') : t('query.actionDelete'),
                      confirmVariant: isBuiltinReset ? 'primary' : 'danger',
                      cancelLabel: t('app.btnCancel'),
                      onConfirm: () => {
                        void (async () => {
                          if (demoMode) {
                            persistDemoSnippets(customSnippets.filter((x) => x.id !== s.id));
                          } else {
                            await deleteSnippetBackend(s.id);
                            await refreshSqlLibrary();
                          }
                          notify(isBuiltinReset ? t('app.snippetResetToast') : t('app.snippetDeletedToast'));
                        })();
                      },
                    });
                  }}
                  onRequestHideBuiltin={(_builtinId, title, onConfirm) => {
                    setConfirmDialog({
                      title: t('query.actionDelete'),
                      message: t('query.hideBuiltinSnippetConfirm', { title }),
                      tone: 'warn',
                      confirmLabel: t('query.actionDelete'),
                      confirmVariant: 'danger',
                      cancelLabel: t('app.btnCancel'),
                      onConfirm,
                    });
                  }}
                />
              )}
            </aside>
            <div className={`resizer-x ${dragging === 'x' ? 'dragging' : ''}`} onMouseDown={(e) => startDrag('x', e)} role="separator" aria-orientation="vertical" aria-label={t('app.resizerSidebarAria')} />
          </>
        )}

        <main className={`main env-${conn.env}`}>
          {workspaceMode === 'query' ? (
            <DocTabs
              docs={queryDocs}
              activeId={doc.id}
              connections={connections}
              dirtyDocIds={dirtyRuleDocs}
              actions={
                !isRedisCollapsed ? (
                  <QueryStripActions
                    running={run.running}
                    hasSelection={cursor.selectedChars > 0}
                    isDirty={isQuery && doc.sql !== doc.savedSql}
                    limit={docLimit}
                    txMode={docTxMode}
                    txStatus={run.txStatus}
                    resultsHidden={docResultsHidden}
                    isMongo={conn.dialect === 'mongodb'}
                    isRedis={conn.dialect === 'redis'}
                    routePill={
                      activeRouting
                        ? {
                            logical: activeRouting.logical,
                            hits: activeRouting.routeHits,
                            total: activeRouting.routeTotal,
                            complete: activeRouting.complete,
                            hasConflict: activeRouting.conflicts.length > 0,
                            drawerOpen: routeDrawerOpen,
                            onOpenDrawer: () => setRouteDrawerOpen((o) => !o),
                          }
                        : undefined
                    }
                    redisKey={
                      conn.dialect === 'redis'
                        ? extractRedisCommandKey(cursor.statement?.text ?? splitStatements(editorDoc.sql, 'redis')[0]?.text ?? '')
                        : undefined
                    }
                    canCollapseEditor={canCollapseRedisEditor}
                    onCollapseEditor={() => patchDoc(doc.id, (d) => ({ ...d, editorCollapsed: true, redisCmdBarOpen: false }))}
                    onLimit={(n) => patchDoc(doc.id, (d) => ({ ...d, limit: n }))}
                    onTxMode={(m) => patchDoc(doc.id, (d) => ({ ...d, txMode: m }))}
                    onCommitTx={() => void handleCommitTx()}
                    onRollbackTx={() => void handleRollbackTx()}
                    onRunCurrent={() => runQuery('current')}
                    onRunAll={() => runQuery('all')}
                    onStop={stop}
                    onExplain={() => void explain('estimate')}
                    onFormat={format}
                    onSave={() => void saveDoc()}
                    onSaveAs={() => saveDocAs()}
                    onSaveAsSnippet={() => openSaveAsSnippet()}
                    onOpenFile={() => void openLocalSqlFile()}
                    onSaveLocalFile={() => void saveLocalSqlFile(doc.id, true)}
                    onToggleResults={() => patchDoc(doc.id, (d) => ({ ...d, resultsHidden: !docResultsHidden }))}
                  />
                ) : undefined
              }
              onSelect={setActiveId}
              onClose={closeDoc}
              onNew={newQuery}
              onRename={renameQueryTab}
              onSaveTab={(id) => void saveDoc(id)}
              onSaveTabAs={(id) => saveDocAs(id)}
              onSaveTabAsSnippet={(id) => openSaveAsSnippet(id)}
              onSaveTabLocalFile={(id) => void saveLocalSqlFile(id, true)}
              onCloseOthers={closeOtherDocs}
              onCloseClean={closeCleanDocs}
            />
          ) : (
            <ModeSubNav
              mode={workspaceMode}
              activeDocKind={doc.kind}
              dialect={conn.dialect}
              hasMongoWatch={Boolean(mongoWatchDoc)}
              monitorDisabledReason={capabilitiesByConn[doc.connId]?.features['monitor.sessions']?.reason}
              onRules={() => openSingleton('rules')}
              onInspector={() => openInspector()}
              onDesigner={() =>
                conn.dialect === 'redis'
                  ? setCreateRedisKeyTarget({ connId: doc.connId, db: doc.db || 'db0' })
                  : openDesigner()
              }
              onSchemaDiff={() => openSchemaDiff()}
              onTransfer={() => openTransfer()}
              onMonitor={() => openSingleton('monitor')}
              onCapacity={() => openSingleton('capacity')}
              onOverview={() => openOverview()}
              onMongoWatch={mongoWatchDoc ? () => setActiveId(mongoWatchDoc.id) : undefined}
              onAudit={() => openAudit()}
              onInternals={() => openSingleton('internals')}
              onBackToQuery={() => handleSelectWorkspaceMode('query')}
            />
          )}

          <ErrorBoundary variant="panel" resetKey={doc.id} onCloseTab={() => closeDoc(doc.id)}>
            <div className="workspace" ref={workspaceRef} style={{ display: isQuery ? undefined : 'none' }}>
            {(() => {
              const barCmd = doc.sql.replace(/\r\n/g, '\n').split('\n')[0] ?? '';
              const barKey = extractRedisCommandKey(barCmd);
              const makeRedisCmdBar = (variant: 'toolbar' | 'drawer') => (
                <RedisNativeCommandBar
                  variant={variant}
                  running={run.running}
                  commandText={barCmd}
                  redisKey={barKey}
                  isDirty={isQuery && doc.sql !== doc.savedSql}
                  onChange={(next) => {
                    const nextSql = next.includes('\n') ? next : next + '\n';
                    patchDoc(doc.id, (d) => ({ ...d, sql: nextSql }));
                    editorRef.current?.replaceAll(nextSql);
                  }}
                  onRun={() => runQuery('all')}
                  onStop={stop}
                  onCopy={(text) => void copyText(text).then(() => notify(t('query.redisCmdBarCopiedToast')))}
                  onSave={() => void saveDoc()}
                  onSaveAs={() => saveDocAs()}
                  onSaveAsSnippet={() => openSaveAsSnippet()}
                  onOpenFile={() => void openLocalSqlFile()}
                  onSaveLocalFile={() => void saveLocalSqlFile(doc.id, true)}
                  onExpandConsole={() => {
                    patchDoc(doc.id, (d) => ({ ...d, editorCollapsed: false, redisCmdBarOpen: false }));
                    if (editorRef.current && editorRef.current.getText().trim() !== doc.sql.trim()) {
                      editorRef.current.replaceAll(doc.sql);
                    }
                  }}
                />
              );
              const redisDrawerNode = isRedisCollapsed && isSingleRedisKeyView ? makeRedisCmdBar('drawer') : undefined;
              return (
                <>
                  {isRedisCollapsed && !hideTopRedisCommandBar ? makeRedisCmdBar('toolbar') : null}
            {conn.dialect === 'mongodb' && (() => {
              const mui = getMongoUi(doc, conn);
              return (
                <>
                  <div className="toolbar" style={{ gap: 10, borderTop: 'none', paddingTop: 4, paddingBottom: 4 }}>
                    <div style={{ display: 'inline-flex', gap: 4 }}>
                      <button
                        type="button"
                        className={`btn sm ${mui.mode === 'mql' ? 'route' : ''}`}
                        onClick={() => patchMongoUi(doc.id, conn, { mode: 'mql' })}
                      >
                        {t('app.mqlScriptMode')}
                      </button>
                      <button
                        type="button"
                        className={`btn sm ${mui.mode === 'pipeline' ? 'route' : ''}`}
                        onClick={() => patchMongoUi(doc.id, conn, { mode: 'pipeline' })}
                      >
                        {t('app.pipelineStudioMode')}
                      </button>
                      <button
                        type="button"
                        className={`btn sm ${mui.mode === 'code' ? 'route' : ''}`}
                        onClick={() => patchMongoUi(doc.id, conn, { mode: 'code' })}
                      >
                        {t('app.driverCodeMode')}
                      </button>
                    </div>
                    <label style={{ fontSize: 12 }}>
                      {t('app.readPrefLabel')}
                      <select
                        className="select"
                        value={mui.readPref}
                        onChange={(e) => patchMongoUi(doc.id, conn, { readPref: e.target.value })}
                      >
                        <option value="">{t('app.readPrefFollowConn')}</option>
                        <option value="primary">primary</option>
                        <option value="secondaryPreferred">secondaryPreferred</option>
                        <option value="secondary">secondary</option>
                        <option value="nearest">nearest</option>
                      </select>
                    </label>
                    <label style={{ fontSize: 12 }}>
                      maxTimeMS
                      <select
                        className="select"
                        value={mui.maxTimeMs}
                        onChange={(e) => patchMongoUi(doc.id, conn, { maxTimeMs: Number(e.target.value) })}
                      >
                        <option value={5000}>5,000 ms</option>
                        <option value={10000}>10,000 ms</option>
                        <option value={30000}>30,000 ms</option>
                        <option value={60000}>60,000 ms</option>
                      </select>
                    </label>
                  </div>
                  {mui.mode === 'mql' && (
                    <MongoFilterBar
                      sql={editorDoc.sql}
                      collapsed={mui.filterBarCollapsed}
                      onToggleCollapse={() =>
                        patchMongoUi(doc.id, conn, { filterBarCollapsed: !mui.filterBarCollapsed })
                      }
                      onApplySql={(next) => {
                        patchDoc(editorDoc.id, (d) => ({ ...d, sql: next }));
                        editorRef.current?.replaceAll(next);
                      }}
                      onRunSql={(next) => {
                        if (run.running) return;
                        patchDoc(editorDoc.id, (d) => ({ ...d, sql: next }));
                        editorRef.current?.replaceAll(next);
                        runDocScriptWithGuards(editorDoc, next);
                      }}
                    />
                  )}
                </>
              );
            })()}
            <div
              className={`editor-host ${docResultsHidden ? 'fill' : ''}`}
              style={
                isRedisCollapsed
                  ? { display: 'none' }
                  : docResultsHidden
                    ? undefined
                    : {
                        height: renderedEditorHeight,
                      }
              }
            >
              {editorConn.dialect === 'mongodb' && getMongoUi(editorDoc, editorConn).mode === 'pipeline' ? (
                <MongoPipelineStudio
                  conn={editorConn}
                  db={editorDoc.db}
                  groups={editorGroups}
                  demoMode={demoMode}
                  initialCode={editorDoc.sql}
                  onDraftChange={(code) => patchDoc(editorDoc.id, (d) => ({ ...d, sql: code }))}
                  onSyncCode={(code) => {
                    patchDoc(editorDoc.id, (d) => ({ ...d, sql: code }));
                    patchMongoUi(editorDoc.id, editorConn, { mode: 'mql' });
                    setTimeout(() => editorRef.current?.replaceAll(code), 0);
                  }}
                  onRunFull={(code) => {
                    if (run.running) return;
                    patchDoc(editorDoc.id, (d) => ({ ...d, sql: code }));
                    runDocScriptWithGuards(editorDoc, code);
                  }}
                  onExplain={(code) => {
                    patchDoc(editorDoc.id, (d) => ({ ...d, sql: code }));
                    void explainMongoCode(code);
                  }}
                  onCopy={(text, what) => copyText(text).then(() => notify(what))}
                />
              ) : editorConn.dialect === 'mongodb' && getMongoUi(editorDoc, editorConn).mode === 'code' ? (
                <MongoCodeGenView
                  db={editorDoc.db}
                  script={editorDoc.sql}
                  demoMode={demoMode}
                  onCopy={(text, what) => copyText(text).then(() => notify(what))}
                />
              ) : (
                <>
                  <SqlEditor
                    ref={editorRef}
                    docId={editorDoc.id}
                    initialDoc={editorDoc.sql}
                    dialect={editorConn.dialect}
                    theme={theme}
                    schemaName={!demoMode && editorConn.dialect === 'postgres' ? pgSqlNamespace(editorDoc.db) : editorDoc.db}
                    groups={editorGroups}
                    onSearchTables={searchTablesForEditor}
                    onEnsureColumns={ensureColumnsForEditor}
                    onChange={(id, text) => patchDoc(id, (d) => ({ ...d, sql: text }))}
                    onCursor={setCursor}
                  />
                  {cursor.statementCount > 1 && cursor.selectedChars === 0 && <span className="editor-hint">{t('app.editorHighlightHint')}</span>}
                </>
              )}
            </div>
            {!docResultsHidden && (
              <>
                {!isRedisCollapsed && (
                <div
                  className={`resizer-y ${dragging === 'y' ? 'dragging' : ''}`}
                  onMouseDown={(e) => startDrag('y', e)}
                  onDoubleClick={() => setEditorHeight(280)}
                  role="separator"
                  aria-orientation="horizontal"
                  aria-label={t('app.resizerEditorAria')}
                >
                  <span />
                </div>
                )}
                <ResultsPanel
                  run={run}
                  conn={conn}
                  db={doc.db}
                  demoMode={demoMode}
                  rowHeight={26}
                  history={docHistory}
                  onView={(v) => patchRun(doc.id, (r) => ({ ...r, view: v }))}
                  onStageEdit={stageEdit}
                  onStageDeleteRows={stageDeleteRows}
                  onUndoPending={undoPending}
                  onDiscard={(rsId) =>
                    patchRun(doc.id, (r) => ({
                      ...r,
                      pending: { ...r.pending, [rsId]: [] },
                      pendingDeletes: { ...(r.pendingDeletes ?? {}), [rsId]: [] },
                      pendingUndo: { ...(r.pendingUndo ?? {}), [rsId]: [] },
                    }))
                  }
                  onApply={applyEdits}
                  onRefreshResult={refreshResultSet}
                  onLoadMore={(rsId) => void loadMoreRows(rsId)}
                  onExactCount={countRows}
                  onStreamExport={(rs) => setExportTarget({ sql: rs.baseSql || (isRedisCollapsed ? doc.sql : editorRef.current?.getText()) || doc.sql || '', tableName: rs.sourceTable })}
                  onGotoLine={(line) => {
                    if (doc.editorCollapsed) {
                      patchDoc(doc.id, (d) => ({ ...d, editorCollapsed: false }));
                    }
                    setTimeout(() => editorRef.current?.gotoLine(line), 0);
                  }}
                  onOpenSql={(sql, title) => openDoc({ title, sql })}
                  onOpenHistoryEntry={openHistoryEntryInTab}
                  onInsertSql={insertText}
                  onRunMongoSnippet={conn.dialect === 'mongodb' ? runMongoSnippet : undefined}
                  onMongoInsertDoc={
                    conn.dialect === 'mongodb'
                      ? (coll, initialDocEjson, targetDb) =>
                          setMongoDocModal({
                            connId: doc.connId,
                            db: targetDb || doc.db,
                            collection: coll,
                            mode: 'insertOne',
                            selectedDocEjson: initialDocEjson,
                            group: groups.find((g) => (g.templateName || g.key.replace(/^@/, '')) === coll),
                          })
                      : undefined
                  }
                  onMongoCloneDoc={
                    conn.dialect === 'mongodb'
                      ? (coll, docEjson, targetDb) =>
                          setMongoDocModal({
                            connId: doc.connId,
                            db: targetDb || doc.db,
                            collection: coll,
                            mode: 'insertOne',
                            selectedDocEjson: docEjson,
                            group: groups.find((g) => (g.templateName || g.key.replace(/^@/, '')) === coll),
                          })
                      : undefined
                  }
                  onMongoReplaceDoc={
                    conn.dialect === 'mongodb'
                      ? (coll, docEjson, targetDb) =>
                          setMongoDocModal({
                            connId: doc.connId,
                            db: targetDb || doc.db,
                            collection: coll,
                            mode: 'replaceOne',
                            selectedDocEjson: docEjson,
                            group: groups.find((g) => (g.templateName || g.key.replace(/^@/, '')) === coll),
                          })
                      : undefined
                  }
                  hasRedisScanBack={Boolean(redisScanBackByDoc[doc.id])}
                  onBackToRedisScan={() => backToRedisScan(doc.id)}
                  onOpenRedisKey={(keyName) => openRedisKey(doc.connId, doc.db, keyName, true)}
                  onRefreshRedisKey={(keyName, isRename) => {
                    if (isRename) {
                      const prevKey = run.outcome?.resultSets?.[0]?.redisKey?.key;
                      if (!doc.savedQueryId || doc.title === prevKey) {
                        patchDoc(doc.id, (d) => ({ ...d, title: keyName }));
                      }
                      void viewRedisKey(doc.id, doc.connId, doc.db, keyName, doc.limit ?? 200, false);
                      return;
                    }
                    const info = classifyRedisScript(doc.sql);
                    if (info.kind === 'key-read' && info.key === keyName) {
                      const stmts = splitStatements(doc.sql, 'redis');
                      if (stmts.length > 0) {
                        void execute(doc, stmts, doc.sql);
                        return;
                      }
                    }
                    void viewRedisKey(doc.id, doc.connId, doc.db, keyName, doc.limit ?? 200, false);
                  }}
                  onRunRedisMutation={(act) => runRedisMutation(act)}
                  onApplyRedisSuggestion={(cmd) => {
                    const cmdSql = cmd.trim() + '\n';
                    patchDoc(doc.id, (d) => ({ ...d, sql: cmdSql }));
                    editorRef.current?.replaceAll(cmdSql);
                    const st: Statement = { text: cmd.trim(), from: 0, to: cmd.trim().length, index: 0 };
                    void execute({ ...doc, sql: cmdSql }, [st], cmdSql);
                  }}
                  redisCommandDrawer={redisDrawerNode}
                  redisCmdDrawerOpen={isRedisCollapsed ? Boolean(doc.redisCmdBarOpen) : isSingleRedisKeyView}
                  redisNativeCommand={barCmd.trim()}
                  onToggleRedisCmdDrawer={
                    conn.dialect === 'redis' && (isRedisCollapsed || canCollapseRedisEditor)
                      ? () => {
                          if (isRedisCollapsed) {
                            patchDoc(doc.id, (d) => ({ ...d, redisCmdBarOpen: !d.redisCmdBarOpen }));
                          } else if (canCollapseRedisEditor) {
                            patchDoc(doc.id, (d) => ({ ...d, editorCollapsed: true, redisCmdBarOpen: false }));
                          }
                        }
                      : undefined
                  }
                  onCopyRedisCommand={
                    conn.dialect === 'redis'
                      ? () => {
                          const cmd = doc.sql.trim();
                          if (cmd) void copyText(cmd).then(() => notify(t('query.redisCmdBarCopiedToast')));
                        }
                      : undefined
                  }
                  onSaveRedisQuery={conn.dialect === 'redis' ? () => void saveDoc() : undefined}
                  onExplain={(m) => void explain(m)}
                  onSelectionStats={setSelStats}
                  onCopy={(text, what) => (text ? copyText(text).then(() => notify(what)) : notify(what))}
                  onNotify={notify}
                  onCapacity={() => openSingleton('capacity')}
                  onCancel={stop}
                />
              </>
            )}
                </>
              );
            })()}
          </div>

          {doc.kind === 'overview' && (
            <ServerOverviewView
              key={`${doc.id}:${doc.connId}`}
              conn={conn}
              connections={connections}
              db={doc.db}
              initialSubTab={doc.overviewSubTab}
              initialSubTabSeq={doc.overviewSubTabSeq}
              onSubTabChange={(nextTab) =>
                patchDoc(doc.id, (d) => (d.overviewSubTab === nextTab ? d : { ...d, overviewSubTab: nextTab }))
              }
              demoMode={demoMode}
              capabilities={capabilitiesByConn[doc.connId]}
              onPickDb={(nextDb) => switchDocContext(doc.id, doc.connId, nextDb)}
              onScanRedisDb={(targetDb) => scanRedisPrefix(doc.connId, targetDb, '*')}
              onInspectDb={(path) => setContainerDetailTarget({ connId: doc.connId, path })}
              onOpenCapacity={(targetDb) => openSingleton('capacity', doc.connId, targetDb)}
              onOpenInternals={() => openSingleton('internals', doc.connId)}
              onOpenSql={(sql, title, runNow) => {
                const id = openDoc({ title, sql, connId: doc.connId, db: doc.db });
                if (runNow) setAutoRun(id);
              }}
              onOpenAudit={() => openAudit()}
              onCopy={(text, what) => copyText(text).then(() => notify(what))}
              onJobTrack={trackJob}
              onDatabasesLoaded={(cid, sizes) =>
                setDbSizesByConn((prev) => ({ ...prev, [cid]: { ...(prev[cid] ?? {}), ...sizes } }))
              }
            />
          )}
          {doc.kind === 'inspector' && (
            <InspectorView
              key={`${doc.id}:${doc.connId}:${doc.db}`}
              conn={conn}
              db={doc.db}
              target={doc.inspectTarget}
              groups={groups}
              demoMode={demoMode}
              capabilities={capabilitiesByConn[doc.connId]}
              onChangeTarget={(targetObj) => patchDoc(doc.id, (d) => ({ ...d, title: t('app.toolTitleInspectTarget', { target: targetObj.name }), inspectTarget: targetObj }))}
              onOpenSql={(sql, title) => openDoc({ title, sql, connId: doc.connId, db: doc.db })}
              onOpenRedisKey={conn.dialect === 'redis' ? (keyName) => openRedisKey(doc.connId, doc.db || 'db0', keyName, false) : undefined}
              onCopy={(text, what) => copyText(text).then(() => notify(what))}
              onJobTrack={trackJob}
              onRefreshCatalog={() => void handleSyncCatalog(doc.connId, doc.db)}
              onOpenSchemaDiff={(scope) => openSchemaDiff(doc.connId, doc.db, scope)}
              onOpenDesigner={(tbl, gk) => openDesigner({ connId: doc.connId, db: doc.db, table: tbl, mode: 'alter', groupKey: gk })}
              onOpenTransfer={(tbl) => openTransfer({ connId: doc.connId, db: doc.db, tab: 'import', table: tbl })}
            />
          )}
          {doc.kind === 'schema-diff' && (
            <SchemaDiffView
              key={`${doc.id}:${doc.connId}`}
              connections={connections}
              defaultSourceConn={conn}
              defaultSourceDb={doc.db}
              pgSchemasByDb={pgSchemasByDb}
              initialScopeGroup={doc.schemaDiffScopeGroup}
              demoMode={demoMode}
              onCopy={(text, what) => copyText(text).then(() => notify(what))}
              onOpenSql={(sql, title, targetConnId, targetDb) =>
                openDoc({ title, sql, connId: targetConnId ?? doc.connId, db: targetDb ?? doc.db })
              }
              onJobTrack={trackJob}
            />
          )}
          {doc.kind === 'capacity' && (
            <CapacityView
              key={conn.dialect === 'redis' ? `${doc.id}:${doc.connId}` : `${doc.id}:${doc.connId}:${doc.db}`}
              conn={conn}
              db={doc.db}
              demoMode={demoMode}
              capabilities={capabilitiesByConn[doc.connId]}
              onPickDb={(nextDb) => switchDocContext(doc.id, doc.connId, nextDb)}
              onCopy={(text, what) => copyText(text).then(() => notify(what))}
              onOpenSql={(sql, title, runNow) => {
                const id = openDoc({ title, sql, connId: doc.connId, db: doc.db });
                if (runNow) setAutoRun(id);
              }}
              onOpenRedisKey={conn.dialect === 'redis' ? (keyName, targetDb) => openRedisKey(doc.connId, targetDb || doc.db || 'db0', keyName, false) : undefined}
              onJobTrack={trackJob}
            />
          )}
          {doc.kind === 'rules' && (
            <RulesView
              key={`${doc.id}:${doc.connId}:${doc.db}`}
              conn={conn}
              db={doc.db}
              demoMode={demoMode}
              savedPacks={savedRulePacks}
              pgSchemasByDb={pgSchemasByDb}
              syncingDb={syncingDbs.has(`${doc.connId}:${doc.db}`)}
              onPickDb={(nextDb) => switchDocContext(doc.id, doc.connId, nextDb)}
              onSyncDb={() => void handleSyncCatalog(doc.connId, doc.db)}
              onDirtyChange={(dirty) => setRuleDocDirty(doc.id, dirty)}
              onRulesSaved={() => {
                void loadGroupsFromCache(doc.connId, doc.db);
                void refreshSavedRulePacks();
              }}
            />
          )}
          {doc.kind === 'monitor' && (
            <MonitorView
              key={`${doc.id}:${doc.connId}`}
              conn={conn}
              db={doc.db}
              demoMode={demoMode}
              capabilities={capabilitiesByConn[doc.connId]}
              initialNsFilter={doc.monitorTarget?.ns}
              initialNsRequestSeq={doc.monitorTarget?.requestSeq}
              onCopy={(text, what) => copyText(text).then(() => notify(what))}
              onOpenSql={(sql, title, runNow) => {
                const id = openDoc({ title, sql, connId: doc.connId, db: doc.db });
                if (runNow) setAutoRun(id);
              }}
            />
          )}
          {doc.kind === 'mongo-watch' && (() => {
            const watchDb = doc.watchTarget?.db || doc.db;
            return (
              <MongoWatchView
                key={`${doc.id}:${doc.connId}:${watchDb}:${doc.watchTarget?.collection ?? ''}`}
                conn={conn}
                db={watchDb}
                collection={doc.watchTarget?.collection || ''}
                demoMode={demoMode}
                capabilities={capabilitiesByConn[doc.connId]}
                onOpenSql={(sql, title, runNow) => {
                  const id = openDoc({ title, sql, connId: doc.connId, db: watchDb });
                  if (runNow) setAutoRun(id);
                }}
                onCopy={(text, what) => copyText(text).then(() => notify(what))}
              />
            );
          })()}
          {doc.kind === 'internals' && (
            <InternalsView
              key={`${doc.id}:${doc.connId}`}
              conn={conn}
              connections={connections}
              db={doc.db}
              demoMode={demoMode}
              capabilities={capabilitiesByConn[doc.connId]}
              onOpenSql={(sql, title, runNow) => {
                const id = openDoc({ title, sql, connId: doc.connId, db: doc.db });
                if (runNow) setAutoRun(id);
              }}
              onOpenAudit={() => openAudit()}
              onCopy={(text, what) => copyText(text).then(() => notify(what))}
              onJobTrack={trackJob}
            />
          )}
          {doc.kind === 'designer' && (
            <TableDesignerView
              key={`${doc.id}:${doc.connId}:${doc.db}:${doc.designerTarget?.requestSeq ?? 0}`}
              conn={conn}
              db={doc.db}
              initialTable={doc.designerTarget?.table}
              initialGroupKey={doc.designerTarget?.groupKey}
              initialMode={doc.designerTarget?.mode}
              groups={groups}
              demoMode={demoMode}
              onOpenSql={(sql, title, runNow) => {
                const id = openDoc({ title, sql, connId: doc.connId, db: doc.db });
                if (runNow) setAutoRun(id);
              }}
              onOpenInspector={(tbl, tab) =>
                openInspector({ catalog: doc.db, namespace: doc.db, kind: 'table', name: tbl, tab })
              }
              onCopy={(text, what) => copyText(text).then(() => notify(what))}
              onJobTrack={trackJob}
            />
          )}
          {doc.kind === 'transfer' && (
            <TransferView
              key={`${doc.id}:${doc.connId}:${doc.db}:${doc.transferTarget?.requestSeq ?? 0}`}
              conn={conn}
              connections={connections}
              db={doc.db}
              initialTab={doc.transferTarget?.tab}
              initialTable={doc.transferTarget?.table}
              demoMode={demoMode}
              onCopy={(text, what) => copyText(text).then(() => notify(what))}
              onOpenSchemaDiff={(scope) => openSchemaDiff(doc.connId, doc.db, scope)}
              onJobTrack={trackJob}
            />
          )}
          {doc.kind === 'audit' && (
            <AuditLogView
              key={doc.id}
              connections={connections}
              defaultConnId={doc.connId}
              demoMode={demoMode}
              onCopy={(text, what) => copyText(text).then(() => notify(what))}
            />
          )}
          </ErrorBoundary>
          <BottomDockBar
            activeTab={bottomDockTab}
            onChangeTab={setBottomDockTab}
            pendingSummaries={pendingSummaries}
            resultSets={run.outcome?.resultSets ?? []}
            jobs={jobs}
            history={history}
            demoMode={demoMode}
            onLocateResultSet={(rsIndex) => {
              if (!isQuery) handleSelectWorkspaceMode('query');
              patchDoc(doc.id, (d) => ({ ...d, resultsHidden: false }));
              patchRun(doc.id, (r) => ({ ...r, view: { kind: 'result', index: rsIndex } }));
            }}
            onDiscardResultChanges={(rsId) => {
              patchRun(doc.id, (r) => ({
                ...r,
                pending: { ...r.pending, [rsId]: [] },
                pendingDeletes: { ...(r.pendingDeletes ?? {}), [rsId]: [] },
                pendingUndo: { ...(r.pendingUndo ?? {}), [rsId]: [] },
              }));
            }}
            onRefreshJobs={() => void refreshJobs()}
            onCancelLocalJob={(id) =>
              setJobs((prev) => prev.map((j) => (j.id === id ? { ...j, state: 'cancelled', finishedAt: Date.now() } : j)))
            }
            onInsertHistory={insertText}
            onOpenHistory={openHistoryEntryInTab}
            onClearHistory={() => {
              setHistory([]);
              if (!demoMode) void clearQueryHistoryBackend();
            }}
          />
        </main>
      </div>
      <StatusBar
        conn={conn}
        db={doc.db}
        line={cursor.line}
        col={cursor.col}
        selectedChars={cursor.selectedChars}
        stats={selStats}
        lastRun={docIncludePlan ? `${lastRun ?? ''}${lastRun ? ' · ' : ''}${t('app.lastRunWithPlan')}` : lastRun}
        txMode={docTxMode}
        showCursor={isQuery}
        demoMode={demoMode}
        runningJobs={jobs.filter((j) => j.state === 'running' || j.state === 'queued').length}
        totalJobs={jobs.length}
        jobsOpen={bottomDockTab === 'jobs'}
        onToggleJobs={() => setBottomDockTab((cur) => (cur === 'jobs' ? null : 'jobs'))}
        onOpenOverview={() => openOverview()}
      />

      {quick !== null && (
        <QuickOpen
          initial={quick}
          groups={groups}
          recent={recent}
          commands={commands}
          isRedis={conn.dialect === 'redis'}
          activeDb={doc.db || 'db0'}
          onSearchBackend={searchCatalogForQuickOpen}
          onOpenExactRedisKey={(k) => openRedisKey(doc.connId, doc.db || 'db0', k, false)}
          onScanRedisPattern={(pat) => scanRedisPrefix(doc.connId, doc.db || 'db0', pat)}
          onTable={onQuickTable}
          onColumn={(_g, c) => insertText(c.name)}
          onClose={() => {
            setQuick(null);
            if (isQuery) setTimeout(() => editorRef.current?.focus(), 0);
          }}
        />
      )}
      {confirm && <ConfirmWrite req={confirm} onClose={() => setConfirm(null)} />}
      {confirmDialog && <ConfirmDialog req={confirmDialog} onClose={() => setConfirmDialog(null)} />}
      {saveQueryModal && (() => {
        const targetDoc = saveQueryModal.docId ? docs.find((x) => x.id === saveQueryModal.docId) : undefined;
        const eq = saveQueryModal.editingQuery;
        const modalConn = targetDoc ? connById(targetDoc.connId) : eq?.connId ? connById(eq.connId) : conn;
        const modalDb = targetDoc ? targetDoc.db : (eq?.db ?? doc.db);
        return (
          <SaveQueryModal
            initial={
              eq
                ? {
                    id: eq.id,
                    title: eq.title,
                    description: eq.description,
                    pinned: eq.pinned,
                    bindConn: Boolean(eq.connId),
                    sql: eq.sql,
                  }
                : {
                    title: targetDoc?.title ?? doc.title,
                    sql: targetDoc?.sql ?? doc.sql,
                    bindConn: true,
                  }
            }
            conn={modalConn}
            db={modalDb}
            saving={librarySaving}
            onSave={handleSaveQueryModalSubmit}
            onSaveLocalFile={() => {
              if (targetDoc) {
                void saveLocalSqlFile(targetDoc.id, true, Boolean(saveQueryModal.afterSaveCloseId));
              } else if (eq) {
                const name = sanitizeSqlFilename(eq.title, eq.dialect);
                if (isWailsRuntime()) {
                  void saveLocalSqlFileBackend({ suggestedName: name, content: eq.sql, forceSaveAs: true }).then((res) => {
                    if (res) notify(t('app.savedLocalFileToast', { name: res.name }));
                  });
                } else {
                  triggerSqlDownload(name, eq.sql);
                  notify(t('app.savedLocalFileToast', { name }));
                }
              }
            }}
            onClose={() => setSaveQueryModal(null)}
          />
        );
      })()}
      {snippetModal && (
        <SnippetModal
          initial={snippetModal}
          editorSampleSql={editorRef.current?.getSelection()?.text || editorDoc.sql}
          saving={librarySaving}
          onSave={handleSaveSnippetSubmit}
          onClose={() => setSnippetModal(null)}
        />
      )}
      <input
        ref={sqlFileInputRef}
        type="file"
        accept=".sql,.redis,.js,.mql,.txt"
        style={{ display: 'none' }}
        onChange={(e) => {
          handleBrowserSqlFilePicked(e.target.files?.[0]);
          e.target.value = '';
        }}
      />
      {createRedisKeyTarget && (
        <CreateRedisKeyModal
          conn={connById(createRedisKeyTarget.connId)}
          db={createRedisKeyTarget.db}
          initialPrefix={createRedisKeyTarget.initialPrefix}
          demoMode={demoMode}
          onSubmit={(keyName, statement) => {
            const cid = createRedisKeyTarget.connId;
            const tdb = createRedisKeyTarget.db;
            runRedisMutation(
              {
                title: t('modals.rkTitle'),
                statement,
                afterSuccess: () => {
                  setCreateRedisKeyTarget(null);
                  openRedisKey(cid, tdb, keyName, false);
                  if (!demoMode) void syncDbCatalog(cid, tdb, { silentStart: true });
                },
              },
              cid,
              tdb
            );
          }}
          onClose={() => setCreateRedisKeyTarget(null)}
        />
      )}
      {mongoDocModal && (
        <MongoDocModal
          conn={connById(mongoDocModal.connId)}
          db={mongoDocModal.db}
          collection={mongoDocModal.collection}
          initialMode={mongoDocModal.mode}
          selectedDocEjson={mongoDocModal.selectedDocEjson}
          group={mongoDocModal.group}
          demoMode={demoMode}
          onInsertToEditor={(mql) => {
            if (isQuery && doc.connId === mongoDocModal.connId && doc.db === mongoDocModal.db) {
              insertText(mql);
            } else {
              openDoc({ title: `${mongoDocModal.mode} · ${mongoDocModal.collection}`, connId: mongoDocModal.connId, db: mongoDocModal.db, sql: mql });
            }
          }}
          onExecute={(mql) => {
            setMongoDocModal(null);
            if (isQuery && doc.connId === mongoDocModal.connId && doc.db === mongoDocModal.db && !run.running) {
              runMongoSnippet(mql);
            } else {
              const id = openDoc({ title: `${mongoDocModal.mode} · ${mongoDocModal.collection}`, connId: mongoDocModal.connId, db: mongoDocModal.db, sql: mql });
              setAutoRun(id);
            }
          }}
          onClose={() => setMongoDocModal(null)}
        />
      )}
      {mongoCreateIdxModal && (
        <MongoCreateIndexModal
          conn={connById(mongoCreateIdxModal.connId)}
          db={mongoCreateIdxModal.db}
          collection={mongoCreateIdxModal.collection}
          fieldSuggestions={mongoCreateIdxModal.fields}
          demoMode={demoMode}
          onOpenInEditor={(mql, title) =>
            openDoc({ title, connId: mongoCreateIdxModal.connId, db: mongoCreateIdxModal.db, sql: mql })
          }
          onJobTrack={trackJob}
          onApplied={() => {
            const cid = mongoCreateIdxModal.connId;
            const tdb = mongoCreateIdxModal.db;
            setMongoCreateIdxModal(null);
            if (!demoMode) void syncDbCatalog(cid, tdb, { silentStart: true });
          }}
          onClose={() => setMongoCreateIdxModal(null)}
        />
      )}
      {mongoCollActionModal && (
        <MongoCollectionActionModal
          conn={connById(mongoCollActionModal.connId)}
          db={mongoCollActionModal.db}
          collection={mongoCollActionModal.collection}
          action={mongoCollActionModal.action}
          demoMode={demoMode}
          onOpenInEditor={(mql, title) =>
            openDoc({ title, connId: mongoCollActionModal.connId, db: mongoCollActionModal.db, sql: mql })
          }
          onJobTrack={trackJob}
          onApplied={() => {
            const cid = mongoCollActionModal.connId;
            const tdb = mongoCollActionModal.db;
            setMongoCollActionModal(null);
            if (!demoMode) void syncDbCatalog(cid, tdb, { silentStart: true });
          }}
          onClose={() => setMongoCollActionModal(null)}
        />
      )}
      {connModalOpen && (
        <ConnectionModal
          connections={realProfiles}
          initialEdit={connEditId ? (realProfiles.find((p) => p.id === connEditId) ?? null) : null}
          onSaved={async (saved) => {
            await refreshConnections();
            const firstDb =
              saved.dialect === 'postgres'
                ? `${(saved.database && saved.database !== 'public' ? saved.database : '') || saved.databases?.find((d) => d && d !== 'public') || 'postgres'}/public`
                : saved.database || saved.databases?.[0] || (saved.dialect === 'sqlite' ? 'main' : '');
            patchDoc(doc.id, (d) => ({ ...d, connId: saved.id, db: firstDb }));
            notify(t('app.connSavedToast', { name: saved.name }));
            if (!saved.databases?.length) {
              void handleRefreshDatabases(saved.id);
            }
            if (firstDb) {
              void syncDbCatalog(saved.id, firstDb);
            }
          }}
          onDeleted={async () => {
            await refreshConnections();
            notify(t('app.connDeletedToast'));
          }}
          onClose={() => {
            setConnEditId(null);
            setConnModalOpen(false);
          }}
        />
      )}
      {containerDetailTarget && (
        <CatalogDetailModal
          conn={connById(containerDetailTarget.connId)}
          path={containerDetailTarget.path}
          demoMode={demoMode}
          onCopy={(text, what) => copyText(text).then(() => notify(what))}
          onOpenSql={(sql, title) => {
            const tc = connById(containerDetailTarget.connId);
            const scope =
              tc.dialect === 'postgres'
                ? `${containerDetailTarget.path.catalog || tc.defaultDatabase || 'postgres'}/${containerDetailTarget.path.namespace || 'public'}`
                : (containerDetailTarget.path.catalog || containerDetailTarget.path.name || '');
            openDoc({ title, sql, connId: tc.id, db: scope });
          }}
          onSwitchScope={(scope) => switchDocContext(doc.id, containerDetailTarget.connId, scope)}
          onInspectSubSchema={(schemaName) =>
            setContainerDetailTarget({
              connId: containerDetailTarget.connId,
              path: {
                catalog: containerDetailTarget.path.catalog,
                namespace: schemaName,
                kind: 'schema',
                name: schemaName,
              },
            })
          }
          onOpenNewSchema={(pgDb) =>
            setCreateContainerTarget({
              connId: containerDetailTarget.connId,
              kind: 'schema',
              catalog: pgDb,
            })
          }
          onOpenNewTable={(scopeDb) =>
            openDesigner({ connId: containerDetailTarget.connId, db: scopeDb, table: '', mode: 'create' })
          }
          onOpenCapacity={(scopeDb) => openSingleton('capacity', containerDetailTarget.connId, scopeDb)}
          onOpenOverview={() => openOverview(containerDetailTarget.connId, 'databases')}
          onClose={() => setContainerDetailTarget(null)}
        />
      )}
      {createContainerTarget && (
        <CreateContainerModal
          conn={connById(createContainerTarget.connId)}
          kind={createContainerTarget.kind}
          initialCatalog={createContainerTarget.catalog}
          pgDatabases={connById(createContainerTarget.connId).databases}
          demoMode={demoMode}
          onJobTrack={trackJob}
          onCopy={(text, what) => copyText(text).then(() => notify(what))}
          onOpenSql={(sql, title) => {
            const tc = connById(createContainerTarget.connId);
            const scope =
              tc.dialect === 'postgres'
                ? `${createContainerTarget.catalog || tc.defaultDatabase || tc.databases[0] || 'postgres'}/public`
                : (createContainerTarget.catalog || tc.databases[0] || '');
            openDoc({ title, sql, connId: tc.id, db: scope });
          }}
          onEditConnection={(cid) => {
            setConnEditId(cid);
            setConnModalOpen(true);
          }}
          onCreated={async (created) => {
            const targetLabel = created.catalog ? `${created.catalog}.${created.name}` : created.name;
            const cid = createContainerTarget.connId;
            const tc = connById(cid);
            if (created.kind === 'database') {
              await handleRefreshDatabases(cid);
              const nextScope = tc.dialect === 'postgres' ? `${created.name}/public` : created.name;
              switchDocContext(doc.id, cid, nextScope);
              if (tc.dialect === 'mongodb') {
                void syncDbCatalog(cid, created.name);
              }
            } else if (created.kind === 'schema') {
              const pgDb = created.catalog || tc.defaultDatabase || 'postgres';
              await ensurePgSchemas(cid, pgDb, true);
              switchDocContext(doc.id, cid, `${pgDb}/${created.name}`);
            } else if (created.kind === 'collection') {
              const targetDb = created.catalog || tc.defaultDatabase || 'test';
              await syncDbCatalog(cid, targetDb);
            }
            notify(t('explorer.createSuccessToast', { target: targetLabel }));
          }}
          onClose={() => setCreateContainerTarget(null)}
        />
      )}
      {exportTarget && (
        <ExportDialog
          connId={doc.connId}
          schema={doc.db}
          sql={exportTarget.sql}
          tableName={exportTarget.tableName}
          dialect={conn.dialect}
          demoMode={demoMode}
          onClose={() => setExportTarget(null)}
        />
      )}
      {diffTarget && (
        <CatalogDiffModal
          connId={diffTarget.connId}
          connName={diffTarget.connName}
          db={diffTarget.db}
          muted={mutedDriftDbs.includes(`${diffTarget.connId}:${diffTarget.db}`)}
          onToggleMute={(m) => toggleMuteDrift(diffTarget.connId, diffTarget.db, m)}
          onSync={() => syncDbCatalog(diffTarget.connId, diffTarget.db)}
          onDismiss={(fp) => dismissDriftFor(diffTarget.connId, diffTarget.db, fp)}
          onCopy={(text, what) => copyText(text).then(() => notify(what))}
          onClose={() => setDiffTarget(null)}
        />
      )}
      {routeDrawerOpen && activeRouting && (
        <ShardRouteDrawer
          routing={activeRouting}
          onCopyTables={(text) =>
            void copyText(text).then(() =>
              notify(t('query.routeCopiedTablesToast', { count: activeRouting.routeTables.length }))
            )
          }
          onUnionAll={async (g, tables, stmt) => {
            if (!demoMode) {
              try {
                const hint = parseShardHint(stmt.text);
                const expanded = await expandUnionAllBackend({
                  connId: editorDoc.connId,
                  schema: editorDoc.db,
                  logicalTable: g.key,
                  sql: stmt.text,
                  params: hint?.params ?? {},
                });
                openDoc({ title: `UNION ALL · ${g.key.replace(/^@/, '')}`, sql: expanded });
                return;
              } catch {
                // Fallback to local rewrite
              }
            }
            openDoc({ title: `UNION ALL · ${g.key.replace(/^@/, '')}`, sql: unionAllSQL(stmt.text, g.key, tables) });
          }}
          onClose={() => setRouteDrawerOpen(false)}
        />
      )}
      {prefsOpen && (
        <PreferencesDrawer
          theme={theme}
          density={uiDensity}
          uiZoom={uiZoom}
          sidebarVisible={Boolean(side)}
          onTheme={setTheme}
          onDensity={setUiDensity}
          onSetZoom={desktopRuntime ? (pct) => setUiZoom(pct, false) : undefined}
          onToggleSidebar={(show) => setSide(show ? lastSideRef.current : null)}
          onResetDefaults={() => {
            setTheme('dark');
            setUiDensity('compact');
            setPreference('system');
            if (desktopRuntime) setUiZoom(100, false);
            setSide('explorer');
          }}
          onClose={() => setPrefsOpen(false)}
        />
      )}
      {toast && (
        <div className="toast" role="status">
          {toast}
        </div>
      )}
    </div>
  );
}
