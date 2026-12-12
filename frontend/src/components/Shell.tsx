import {
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type KeyboardEvent as ReactKeyboardEvent,
  type MouseEvent as ReactMouseEvent,
  type WheelEvent as ReactWheelEvent,
} from 'react';
import { Icon, type IconName } from './Icon';
import { ContextMenu, type MenuItem } from './ContextMenu';
import type { ConnectionInfo } from '../demo/catalog';
import { buildConnScopeOptions, splitPgScope } from '../lib/cell';
import { formatRedisTabKey } from '../lib/redisTree';
import { sortRedisDbs } from '../lib/sql';
import { useI18n } from '../i18n';
import type { Doc, SelectionStats } from '../types';

// ---------- top bar ----------

interface TopBarProps {
  conn: ConnectionInfo;
  db: string;
  connections: ConnectionInfo[];
  theme: 'dark' | 'light';
  uiZoom?: number;
  activeDocKind: Doc['kind'];
  ruleConfiguredDbs?: ReadonlySet<string>;
  demoMode: boolean;
  pgSchemasByDb?: Record<string, string[]>;
  onPickConnection: (connId: string, db: string) => void;
  onPickDb: (db: string) => void;
  onRefreshDbs?: (connId: string) => void;
  onManageConnections: () => void;
  onQuickOpen: () => void;
  onToggleTheme: () => void;
  onSetZoom?: (pct: number) => void;
  onHistory: () => void;
  onInternals?: () => void;
  onOpenOverview?: () => void;
}

const ZOOM_PRESETS = [80, 90, 100, 110, 115, 125, 135, 150] as const;

export function TopBar(p: TopBarProps) {
  const { preference, systemLocale, setPreference, t } = useI18n();
  const [menu, setMenu] = useState<{ which: 'conn' | 'db' | 'lang' | 'zoom'; anchor: HTMLElement; x: number; y: number; items: MenuItem[] } | null>(
    null
  );
  // Clicking the same button again closes its menu instead of re-opening it.
  const openMenu = (which: 'conn' | 'db' | 'lang' | 'zoom', e: ReactMouseEvent, items: MenuItem[]) => {
    if (menu?.which === which) return setMenu(null);
    const anchor = e.currentTarget as HTMLElement;
    const r = anchor.getBoundingClientRect();
    setMenu({ which, anchor, x: r.left, y: r.bottom + 4, items });
  };
  const dbHint = p.activeDocKind === 'monitor' ? t('shell.dbHintMonitor') : t('shell.dbHintDefault');

  const connMenu = (e: ReactMouseEvent) => {
    const groups: Record<string, ConnectionInfo[]> = {};
    for (const c of p.connections) (groups[c.env] ??= []).push(c);
    const items: MenuItem[] = [];
    for (const [env, list] of Object.entries(groups)) {
      items.push({ heading: env });
      for (const c of list) {
        const defaultScope =
          !p.demoMode && c.dialect === 'postgres'
            ? splitPgScope('', c.defaultDatabase, c.databases).canonical
            : (p.db && c.databases.includes(p.db) ? p.db : (c.databases[0] ?? ''));
        items.push({
          label: `${c.id === p.conn.id ? '● ' : ''}${c.name}`,
          hint: `${c.serverVersion}${c.readOnly ? t('shell.connReadOnlyHint') : ''}`,
          onSelect: () => p.onPickConnection(c.id, defaultScope),
        });
      }
    }
    items.push({ separator: true }, { label: t('shell.manageConnectionsItem'), onSelect: p.onManageConnections });
    openMenu('conn', e, items);
  };

  const dbMenu = (e: ReactMouseEvent) => {
    const items: MenuItem[] = [];
    if (!p.demoMode && p.conn.dialect === 'postgres') {
      const scopes = buildConnScopeOptions(p.conn, p.pgSchemasByDb, p.demoMode, p.db);
      let lastDb = '';
      for (const s of scopes) {
        const { database, schema } = splitPgScope(s, p.conn.defaultDatabase, p.conn.databases);
        if (p.conn.databases.length > 1 && database !== lastDb) {
          items.push({ heading: database });
          lastDb = database;
        }
        items.push({
          label: `${s === p.db ? '● ' : ''}${p.conn.databases.length > 1 ? schema : s}`,
          hint: p.ruleConfiguredDbs?.has(s) ? t('shell.ruleBoundHint') : undefined,
          onSelect: () => p.onPickDb(s),
        });
      }
    } else {
      const dbList = p.conn.dialect === 'redis' ? sortRedisDbs(p.conn.databases) : p.conn.databases;
      for (const d of dbList) {
        items.push({
          label: `${d === p.db ? '● ' : ''}${d}`,
          hint: p.ruleConfiguredDbs?.has(d) ? t('shell.ruleBoundHint') : undefined,
          onSelect: () => p.onPickDb(d),
        });
      }
    }
    if (items.length === 0) items.push({ label: t('shell.noAvailableDbs'), disabled: true });
    if (!p.demoMode && p.onRefreshDbs) {
      items.push({ separator: true }, { label: t('shell.refreshDbList'), onSelect: () => p.onRefreshDbs!(p.conn.id) });
    }
    openMenu('db', e, items);
  };

  const langMenu = (e: ReactMouseEvent) => {
    const sysLangLabel = systemLocale === 'zh-CN' ? t('common.langZhCN') : t('common.langEnglish');
    const items: MenuItem[] = [
      { heading: t('shell.languageMenuLabel') },
      {
        label: `${preference === 'system' ? '● ' : ''}${t('common.followSystem', { lang: sysLangLabel })}`,
        onSelect: () => setPreference('system'),
      },
      {
        label: `${preference === 'en' ? '● ' : ''}${t('common.langEnglish')}`,
        onSelect: () => setPreference('en'),
      },
      {
        label: `${preference === 'zh-CN' ? '● ' : ''}${t('common.langZhCN')}`,
        onSelect: () => setPreference('zh-CN'),
      },
    ];
    openMenu('lang', e, items);
  };

  const curZoom = p.uiZoom ?? 100;
  const zoomMenu = (e: ReactMouseEvent) => {
    const onSetZoom = p.onSetZoom;
    if (!onSetZoom) return;
    const step = (dir: 1 | -1) => {
      if (dir > 0) return ZOOM_PRESETS.find((z) => z > curZoom) ?? ZOOM_PRESETS[ZOOM_PRESETS.length - 1];
      for (let i = ZOOM_PRESETS.length - 1; i >= 0; i--) {
        if (ZOOM_PRESETS[i] < curZoom) return ZOOM_PRESETS[i];
      }
      return ZOOM_PRESETS[0];
    };
    const items: MenuItem[] = [
      { heading: t('shell.zoomMenuLabel') },
      { label: t('shell.zoomInItem'), kbd: 'Ctrl+=', disabled: curZoom >= 150, onSelect: () => onSetZoom(step(1)) },
      { label: t('shell.zoomOutItem'), kbd: 'Ctrl+-', disabled: curZoom <= 80, onSelect: () => onSetZoom(step(-1)) },
      { label: t('shell.zoomResetItem'), kbd: 'Ctrl+0', disabled: curZoom === 100, onSelect: () => onSetZoom(100) },
      { separator: true },
      ...ZOOM_PRESETS.map((z) => ({
        label: `${z === curZoom ? '● ' : ''}${z}%`,
        hint: z === 100 ? t('shell.zoomDefaultHint') : undefined,
        onSelect: () => onSetZoom(z),
      })),
    ];
    openMenu('zoom', e, items);
  };

  const dialectLabel =
    p.conn.dialect === 'postgres'
      ? 'PG'
      : p.conn.dialect === 'mongodb'
        ? 'MONGO'
        : p.conn.dialect === 'redis'
          ? 'REDIS'
          : p.conn.dialect.toUpperCase();

  return (
    <header className={`topbar env-${p.conn.env}`}>
      <div className="brand">
        <img
          src="/logo.png"
          width={22}
          height={22}
          alt=""
          aria-hidden="true"
          style={{ display: 'block', flexShrink: 0 }}
        />
        <h1>TableFold</h1>
      </div>
      <button
        className={`conn-btn env-${p.conn.env}`}
        onClick={connMenu}
        aria-label={t('shell.switchConnAria', { name: p.conn.name })}
        aria-expanded={menu?.which === 'conn'}
        title={t('shell.switchConnTitle')}
      >
        <span className="env-label">{p.conn.env}</span>
        <span className="topbar-label mono" style={{ fontSize: 12.5 }}>
          {p.conn.name}
        </span>
        <Icon name="chevronDown" size={14} />
      </button>
      <button
        type="button"
        className={`engine-pill eng-${p.conn.dialect}`}
        title={t('shell.engineOverviewTitle', { version: p.conn.serverVersion || dialectLabel })}
        onClick={p.onOpenOverview}
        style={{ cursor: p.onOpenOverview ? 'pointer' : undefined }}
      >
        <span className="eng-dot" />
        <span>{dialectLabel}</span>
      </button>
      <button
        className="db-btn"
        onClick={dbMenu}
        aria-label={t('shell.switchDbAria', { db: p.db || t('shell.noDbSelected') })}
        aria-expanded={menu?.which === 'db'}
        title={dbHint}
      >
        <Icon name="database" size={15} style={{ color: 'var(--muted)' }} />
        <span className="topbar-label mono" style={{ fontSize: 12.5 }}>
          {p.db || t('shell.noDbSelected')}
        </span>
        <Icon name="chevronDown" size={14} />
      </button>
      <button className="search-btn" onClick={p.onQuickOpen}>
        <Icon name="search" size={15} />
        <span className="topbar-label" style={{ flex: 1 }}>
          {p.conn.dialect === 'redis' ? t('shell.quickOpenPlaceholderRedis') : t('shell.quickOpenPlaceholder')}
        </span>
        <kbd>Ctrl P</kbd>
      </button>
      <div style={{ marginLeft: 'auto', display: 'flex', alignItems: 'center', gap: 6, flexShrink: 0 }}>
        {p.demoMode && (
          <button className="btn sm" onClick={p.onManageConnections} title={t('shell.connectRealDbTitle')}>
            <Icon name="plus" size={13} />
            {t('shell.connectRealDb')}
          </button>
        )}
        {p.conn.readOnly && (
          <span className="ro-chip" title={t('shell.readOnlyChipTitle')}>
            <Icon name="lock" size={13} />
            {t('shell.readOnlyChip')}
          </span>
        )}
        {p.onSetZoom && (
          <button
            className={`zoom-btn mono${curZoom !== 100 ? ' active' : ''}`}
            aria-label={t('shell.zoomMenuLabel')}
            aria-expanded={menu?.which === 'zoom'}
            title={t('shell.zoomBtnTitle', { pct: curZoom })}
            onClick={zoomMenu}
          >
            {curZoom}%
          </button>
        )}
        <button className="icon-btn" aria-label={t('shell.queryHistory')} title={t('shell.queryHistory')} onClick={p.onHistory}>
          <Icon name="clock" size={16} />
        </button>
        <button
          className="icon-btn"
          aria-label={t('shell.languageMenuLabel')}
          aria-expanded={menu?.which === 'lang'}
          title={t('shell.languageMenuLabel')}
          onClick={langMenu}
        >
          <Icon name="globe" size={16} />
        </button>
        <button
          className="icon-btn"
          aria-label={p.theme === 'dark' ? t('shell.switchToLight') : t('shell.switchToDark')}
          title={p.theme === 'dark' ? t('shell.switchToLight') : t('shell.switchToDark')}
          onClick={p.onToggleTheme}
        >
          <Icon name={p.theme === 'dark' ? 'sun' : 'moon'} size={16} />
        </button>
        {p.onInternals && (
          <button className="icon-btn" aria-label={t('shell.internalsBtnAria')} title={t('shell.internalsBtnTitle')} onClick={p.onInternals}>
            <Icon name="settings" size={16} />
          </button>
        )}
      </div>
      {menu && <ContextMenu x={menu.x} y={menu.y} items={menu.items} anchor={menu.anchor} onClose={() => setMenu(null)} />}
    </header>
  );
}

// ---------- activity rail (v2: 8-icon unified layout) ----------

export type SidePanel = 'explorer' | 'history' | 'snippets';

interface RailProps {
  side: SidePanel | null;
  activeDocKind: Doc['kind'];
  dialect?: ConnectionInfo['dialect'];
  onSide: (p: SidePanel) => void;
  onQuickOpen: () => void;
  onInspector: () => void;
  onRules: () => void;
  onCapacity: () => void;
  onMonitor: () => void;
  onInternals: () => void;
  onDesigner?: () => void;
  onTransfer?: () => void;
  onAudit?: () => void;
  monitorDisabledReason?: string;
}

export function ActivityRail({
  side,
  activeDocKind,
  dialect,
  onSide,
  onQuickOpen,
  onInspector,
  onRules,
  onCapacity,
  onMonitor,
  onInternals,
  onDesigner,
  onTransfer,
  onAudit,
  monitorDisabledReason,
}: RailProps) {
  const { t } = useI18n();
  const item = (label: string, icon: IconName, onClick: () => void, pressed?: boolean, titleOverride?: string) => (
    <button aria-label={label} title={titleOverride || label} aria-pressed={pressed} onClick={onClick}>
      <Icon name={icon} size={18} />
    </button>
  );
  const designerLabel = dialect === 'redis' ? t('shell.railNewRedisKey') : t('shell.railDesigner');
  return (
    <nav className="rail" aria-label={t('shell.activityBarAria')}>
      {item(t('shell.railExplorer'), 'database', () => onSide('explorer'), side === 'explorer')}
      {item(t('shell.railQuickOpen'), 'search', onQuickOpen, false)}
      {item(t('shell.railSnippets'), 'braces', () => onSide('snippets'), side === 'snippets')}
      <span className="rail-sep" aria-hidden="true" />
      {item(t('shell.railInspector'), 'layers', onInspector, activeDocKind === 'inspector')}
      {onDesigner && dialect !== 'mongodb' && item(designerLabel, 'pencil', onDesigner, activeDocKind === 'designer')}
      {item(t('shell.railRules'), 'route', onRules, activeDocKind === 'rules')}
      {onTransfer && item(t('shell.railTransfer'), 'download', onTransfer, activeDocKind === 'transfer')}
      <span className="rail-sep" aria-hidden="true" />
      {item(t('shell.railCapacity'), 'pie', onCapacity, activeDocKind === 'capacity')}
      {item(t('shell.railMonitor'), 'activity', onMonitor, activeDocKind === 'monitor', monitorDisabledReason)}
      {item(t('shell.railInternals'), 'sliders', onInternals, activeDocKind === 'internals')}
      {onAudit && (
        <>
          <span className="rail-spacer" aria-hidden="true" />
          <span className="rail-sep" aria-hidden="true" />
          {item(t('shell.railAudit'), 'shield', onAudit, activeDocKind === 'audit')}
        </>
      )}
    </nav>
  );
}

// ---------- document tabs ----------

interface DocTabsProps {
  docs: Doc[];
  activeId: string;
  connections: ConnectionInfo[];
  dirtyDocIds?: ReadonlySet<string>;
  onSelect: (id: string) => void;
  onClose: (id: string) => void;
  onNew: () => void;
  onRename?: (id: string, title: string) => void;
  onSaveTab?: (id: string) => void;
  onSaveTabAs?: (id: string) => void;
  onSaveTabAsSnippet?: (id: string) => void;
  onSaveTabLocalFile?: (id: string) => void;
  onCloseOthers?: (id: string) => void;
  onCloseClean?: () => void;
}

const docIcon = (d: Doc): IconName =>
  d.kind === 'overview'
    ? 'info'
    : d.kind === 'capacity'
      ? 'pie'
      : d.kind === 'monitor'
        ? 'activity'
        : d.kind === 'inspector'
          ? 'layers'
          : d.kind === 'internals'
            ? 'sliders'
            : d.kind === 'schema-diff'
              ? 'columns'
              : d.kind === 'designer'
                ? 'pencil'
                : d.kind === 'transfer'
                  ? 'download'
                  : d.kind === 'audit'
                    ? 'shield'
                    : d.kind === 'mongo-watch'
                      ? 'radio'
                      : 'route';
const isDirty = (d: Doc, dirtyDocIds?: ReadonlySet<string>) =>
  (d.kind === 'query' && d.sql !== d.savedSql) || Boolean(dirtyDocIds?.has(d.id));

export function DocTabs({
  docs,
  activeId,
  connections,
  dirtyDocIds,
  onSelect,
  onClose,
  onNew,
  onRename,
  onSaveTab,
  onSaveTabAs,
  onSaveTabAsSnippet,
  onSaveTabLocalFile,
  onCloseOthers,
  onCloseClean,
}: DocTabsProps) {
  const { t } = useI18n();
  const scrollRef = useRef<HTMLDivElement | null>(null);
  const listBtnRef = useRef<HTMLButtonElement | null>(null);
  const [listOpen, setListOpen] = useState(false);
  const [overflow, setOverflow] = useState({ left: false, right: false, hidden: 0 });
  const [editingTabId, setEditingTabId] = useState<string | null>(null);
  const [draftTitle, setDraftTitle] = useState('');
  const [tabMenu, setTabMenu] = useState<{ x: number; y: number; doc: Doc } | null>(null);
  const skipBlurCommitRef = useRef(false);
  const connOf = useCallback((d: Doc) => connections.find((c) => c.id === d.connId) ?? connections[0], [connections]);

  // Which edges have more tabs beyond them, and how many tabs are not fully visible.
  const measure = useCallback(() => {
    const el = scrollRef.current;
    if (!el) return;
    const box = el.getBoundingClientRect();
    let hidden = 0;
    for (const t of el.querySelectorAll<HTMLElement>('.doctab')) {
      const r = t.getBoundingClientRect();
      if (r.left < box.left - 2 || r.right > box.right + 2) hidden++;
    }
    const left = el.scrollLeft > 1;
    const right = el.scrollLeft + el.clientWidth < el.scrollWidth - 1;
    setOverflow((o) => (o.left === left && o.right === right && o.hidden === hidden ? o : { left, right, hidden }));
  }, []);

  useLayoutEffect(measure, [docs, measure]);
  useEffect(() => {
    const el = scrollRef.current;
    if (!el) return;
    const ro = new ResizeObserver(measure);
    ro.observe(el);
    return () => ro.disconnect();
  }, [measure]);

  // Keep the active tab in view (clear of the edge fades).
  useEffect(() => {
    const sc = scrollRef.current;
    const t = sc?.querySelector<HTMLElement>('.doctab.active');
    if (!sc || !t) return;
    const pad = 28;
    const l = t.offsetLeft;
    const r = l + t.offsetWidth;
    if (l - pad < sc.scrollLeft) sc.scrollTo({ left: Math.max(0, l - pad), behavior: 'smooth' });
    else if (r + pad > sc.scrollLeft + sc.clientWidth) sc.scrollTo({ left: r + pad - sc.clientWidth, behavior: 'smooth' });
  }, [activeId, docs.length]);

  // A plain mouse wheel scrolls the strip sideways; there is no visible scrollbar.
  const onWheel = (e: ReactWheelEvent) => {
    const el = scrollRef.current;
    if (el && Math.abs(e.deltaY) > Math.abs(e.deltaX)) el.scrollLeft += e.deltaY;
  };

  const closeList = useCallback(() => setListOpen(false), []);

  return (
    <div className="doctabs">
      <div
        ref={scrollRef}
        className={`doctabs-scroll ${overflow.left ? 'fade-l' : ''} ${overflow.right ? 'fade-r' : ''}`}
        role="tablist"
        aria-label={t('shell.openDocsAria')}
        onScroll={measure}
        onWheel={onWheel}
      >
        {docs.map((d) => {
          const conn = connOf(d);
          const active = d.id === activeId;
          const dirty = isDirty(d, dirtyDocIds);
          const iconName = docIcon(d);
          const showDb = d.kind !== 'monitor' && d.kind !== 'overview' && Boolean(d.db);
          const displayTitle =
            d.kind === 'query' && conn.dialect === 'redis' && d.title.includes(':') && !d.title.startsWith('SCAN ')
              ? formatRedisTabKey(d.title, 28)
              : d.title;
          const isEditing = editingTabId === d.id;
          const badgeTitle = d.filePath
            ? t('shell.savedBadgeFile', { path: d.filePath })
            : d.savedQueryId
              ? t('shell.savedBadgeLibrary')
              : undefined;
          const tabTooltip = [
            showDb ? `${d.title} · ${conn.name} / ${d.db}` : `${d.title} · ${conn.name}`,
            badgeTitle,
          ]
            .filter(Boolean)
            .join(' · ');
          const commitRename = () => {
            if (skipBlurCommitRef.current) return;
            skipBlurCommitRef.current = true;
            const next = draftTitle.trim();
            setEditingTabId(null);
            if (next && next !== d.title) onRename?.(d.id, next);
          };
          return (
            <div
              key={d.id}
              className={`doctab env-${conn.env} ${active ? 'active' : ''}`}
              role="tab"
              aria-selected={active}
              tabIndex={active ? 0 : -1}
              onClick={() => onSelect(d.id)}
              onAuxClick={(e) => e.button === 1 && onClose(d.id)}
              onContextMenu={(e) => {
                e.preventDefault();
                setTabMenu({ x: e.clientX, y: e.clientY, doc: d });
              }}
              onKeyDown={(e) => !isEditing && (e.key === 'Enter' || e.key === ' ') && onSelect(d.id)}
              title={tabTooltip}
            >
              {d.kind === 'query' ? (
                <>
                  <span className="env-dot" />
                  {d.filePath ? (
                    <Icon name="file" size={12} style={{ color: 'var(--accent-text)', flex: 'none' }} />
                  ) : d.savedQueryId ? (
                    <Icon name="pin" size={11} style={{ color: 'var(--accent-text)', flex: 'none' }} />
                  ) : null}
                </>
              ) : (
                <Icon name={iconName} size={14} />
              )}
              {isEditing ? (
                <input
                  className="tab-rename-input"
                  value={draftTitle}
                  autoFocus
                  onClick={(e) => e.stopPropagation()}
                  onChange={(e) => setDraftTitle(e.target.value)}
                  onBlur={commitRename}
                  onKeyDown={(e) => {
                    e.stopPropagation();
                    if (e.key === 'Enter') commitRename();
                    else if (e.key === 'Escape') {
                      skipBlurCommitRef.current = true;
                      setEditingTabId(null);
                    }
                  }}
                />
              ) : (
                <span
                  className="title"
                  onDoubleClick={(e) => {
                    if (d.kind === 'query' && onRename) {
                      e.stopPropagation();
                      skipBlurCommitRef.current = false;
                      setEditingTabId(d.id);
                      setDraftTitle(d.title);
                    }
                  }}
                >
                  {displayTitle}
                </span>
              )}
              {showDb && <span className="db">{d.db}</span>}
              {d.kind === 'overview' && <span className="db">{t('shell.tabKindOverview')}</span>}
              {dirty && <span className="dirty" title={t('shell.unsavedChanges')} />}
              <button
                className="close"
                aria-label={t('shell.closeTabAria', { title: d.title })}
                onClick={(e) => {
                  e.stopPropagation();
                  onClose(d.id);
                }}
              >
                <Icon name="x" size={12} />
              </button>
            </div>
          );
        })}
      </div>
      <button className="doctab-add" aria-label={t('shell.newQueryTitle')} title={t('shell.newQueryTitle')} onClick={onNew}>
        <Icon name="plus" size={15} />
      </button>
      <button
        ref={listBtnRef}
        className={`doctab-list ${overflow.hidden > 0 ? 'has-hidden' : ''}`}
        aria-label={
          overflow.hidden > 0
            ? t('shell.allTabsHiddenAria', { total: docs.length, hidden: overflow.hidden })
            : t('shell.allTabsAria', { total: docs.length })
        }
        title={
          overflow.hidden > 0
            ? t('shell.allTabsHiddenTitle', { total: docs.length, hidden: overflow.hidden })
            : t('shell.allTabsTitle', { total: docs.length })
        }
        aria-haspopup="listbox"
        aria-expanded={listOpen}
        onClick={() => setListOpen((o) => !o)}
      >
        {overflow.hidden > 0 && <span className="count">{overflow.hidden > 99 ? '99+' : `+${overflow.hidden}`}</span>}
        <Icon name="chevronDown" size={14} />
      </button>
      {listOpen && (
        <OpenDocsList
          docs={docs}
          activeId={activeId}
          connOf={connOf}
          dirtyDocIds={dirtyDocIds}
          anchor={listBtnRef.current}
          onSelect={onSelect}
          onCloseDoc={onClose}
          onClose={closeList}
        />
      )}
      {tabMenu && (
        <ContextMenu
          x={tabMenu.x}
          y={tabMenu.y}
          items={[
            ...(tabMenu.doc.kind === 'query'
              ? [
                  ...(onSaveTab ? [{ label: t('shell.ctxSaveTab'), kbd: 'Ctrl+S', onSelect: () => onSaveTab(tabMenu.doc.id) }] : []),
                  ...(onSaveTabAs ? [{ label: t('shell.ctxSaveTabAs'), kbd: 'Ctrl+Shift+S', onSelect: () => onSaveTabAs(tabMenu.doc.id) }] : []),
                  ...(onSaveTabAsSnippet ? [{ label: t('shell.ctxSaveAsSnippet'), onSelect: () => onSaveTabAsSnippet(tabMenu.doc.id) }] : []),
                  ...(onRename
                    ? [
                        {
                          label: t('shell.ctxRenameTab'),
                          onSelect: () => {
                            skipBlurCommitRef.current = false;
                            setEditingTabId(tabMenu.doc.id);
                            setDraftTitle(tabMenu.doc.title);
                          },
                        },
                      ]
                    : []),
                  ...(onSaveTabLocalFile ? [{ label: t('shell.ctxSaveLocalFile'), onSelect: () => onSaveTabLocalFile(tabMenu.doc.id) }] : []),
                  { separator: true } satisfies MenuItem,
                ]
              : []),
            { label: t('shell.ctxCloseTab'), onSelect: () => onClose(tabMenu.doc.id) },
            ...(onCloseOthers ? [{ label: t('shell.ctxCloseOtherTabs'), disabled: docs.length <= 1, onSelect: () => onCloseOthers(tabMenu.doc.id) }] : []),
            ...(onCloseClean ? [{ label: t('shell.ctxCloseCleanTabs'), onSelect: onCloseClean }] : []),
          ]}
          onClose={() => setTabMenu(null)}
        />
      )}
    </div>
  );
}

// Dropdown listing every open tab (like SSMS / Visual Studio's "active files" list), with a filter.
interface OpenDocsListProps {
  docs: Doc[];
  activeId: string;
  connOf: (d: Doc) => ConnectionInfo;
  dirtyDocIds?: ReadonlySet<string>;
  anchor: HTMLElement | null;
  onSelect: (id: string) => void;
  onCloseDoc: (id: string) => void;
  onClose: () => void;
}

function OpenDocsList({ docs, activeId, connOf, dirtyDocIds, anchor, onSelect, onCloseDoc, onClose }: OpenDocsListProps) {
  const { t } = useI18n();
  const ref = useRef<HTMLDivElement | null>(null);
  const listRef = useRef<HTMLDivElement | null>(null);
  const [q, setQ] = useState('');
  const [hi, setHi] = useState(() => Math.max(0, docs.findIndex((d) => d.id === activeId)));
  const [pos] = useState(() => {
    const r = anchor?.getBoundingClientRect();
    return { top: (r?.bottom ?? 40) + 4, right: Math.max(4, window.innerWidth - (r?.right ?? window.innerWidth)) };
  });

  const list = useMemo(() => {
    const s = q.trim().toLowerCase();
    if (!s) return docs;
    return docs.filter((d) => `${d.title} ${d.db} ${connOf(d).name}`.toLowerCase().includes(s));
  }, [docs, q, connOf]);
  const cur = Math.min(hi, list.length - 1);

  useEffect(() => {
    const onDown = (e: MouseEvent) => {
      const t = e.target as Node;
      if (ref.current?.contains(t) || anchor?.contains(t)) return;
      onClose();
    };
    window.addEventListener('mousedown', onDown, true);
    window.addEventListener('resize', onClose);
    return () => {
      window.removeEventListener('mousedown', onDown, true);
      window.removeEventListener('resize', onClose);
    };
  }, [anchor, onClose]);

  useEffect(() => {
    listRef.current?.querySelector<HTMLElement>(`[data-i="${cur}"]`)?.scrollIntoView({ block: 'nearest' });
  }, [cur]);

  const pick = (id: string) => {
    onSelect(id);
    onClose();
  };

  const onKeyDown = (e: ReactKeyboardEvent) => {
    if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
      e.preventDefault();
      if (list.length) setHi((cur + (e.key === 'ArrowDown' ? 1 : -1) + list.length) % list.length);
    } else if (e.key === 'Enter') {
      e.preventDefault();
      const d = list[cur];
      if (d) pick(d.id);
    } else if (e.key === 'Escape') {
      e.preventDefault();
      e.stopPropagation();
      onClose();
      anchor?.focus();
    }
  };

  return (
    <div ref={ref} className="menu opendocs" style={pos}>
      <label className="opendocs-filter">
        <Icon name="search" size={14} />
        <input
          autoFocus
          value={q}
          placeholder={t('shell.filterTabsPlaceholder', { count: docs.length })}
          aria-label={t('shell.filterTabsAria')}
          aria-controls="opendocs-list"
          aria-activedescendant={list[cur] ? `opendoc-${list[cur].id}` : undefined}
          onChange={(e) => {
            setQ(e.target.value);
            setHi(0);
          }}
          onKeyDown={onKeyDown}
        />
      </label>
      <div ref={listRef} id="opendocs-list" className="opendocs-list" role="listbox" aria-label={t('shell.openTabsListboxAria')}>
        {list.map((d, i) => {
          const conn = connOf(d);
          return (
            <div
              key={d.id}
              id={`opendoc-${d.id}`}
              data-i={i}
              role="option"
              aria-selected={d.id === activeId}
              className={`opendoc env-${conn.env} ${i === cur ? 'hi' : ''} ${d.id === activeId ? 'current' : ''}`}
              onMouseMove={() => i !== cur && setHi(i)}
              onClick={() => pick(d.id)}
            >
              {d.kind === 'query' ? <span className="env-dot" /> : <Icon name={docIcon(d)} size={14} />}
              <span className="title">{d.title}</span>
              <span className="sub">{d.kind === 'query' ? `${conn.name} / ${d.db}` : d.db}</span>
              {isDirty(d, dirtyDocIds) && <span className="dirty" title={t('shell.unsavedChanges')} />}
              <button
                className="close"
                tabIndex={-1}
                aria-label={t('shell.closeTabAria', { title: d.title })}
                onClick={(e) => {
                  e.stopPropagation();
                  onCloseDoc(d.id);
                }}
              >
                <Icon name="x" size={12} />
              </button>
            </div>
          );
        })}
        {list.length === 0 && <div className="opendocs-empty">{t('shell.noMatchingTabs')}</div>}
      </div>
      <div className="opendocs-foot">{t('shell.openDocsFooter')}</div>
    </div>
  );
}

// ---------- status bar ----------

interface StatusBarProps {
  conn: ConnectionInfo;
  db: string;
  line: number;
  col: number;
  selectedChars: number;
  stats: SelectionStats | null;
  lastRun: string | null;
  txMode: 'auto' | 'manual';
  showCursor: boolean;
  demoMode: boolean;
  runningJobs: number;
  totalJobs: number;
  jobsOpen: boolean;
  onToggleJobs: () => void;
  onOpenOverview?: () => void;
}

const fmt = (n: number, locale: string) => n.toLocaleString(locale, { maximumFractionDigits: 2 });

export function StatusBar({
  conn,
  db,
  line,
  col,
  selectedChars,
  stats,
  lastRun,
  txMode,
  showCursor,
  demoMode,
  runningJobs,
  totalJobs,
  jobsOpen,
  onToggleJobs,
  onOpenOverview,
}: StatusBarProps) {
  const { locale, t } = useI18n();
  return (
    <footer className={`statusbar env-${conn.env}`}>
      <span className="env-seg">
        <span className="env-dot" />
        {conn.env} · {conn.name}
      </span>
      <span
        className="sb-trunc sb-optional-sm"
        onClick={onOpenOverview}
        title={onOpenOverview ? t('shell.statusVersionOverviewTitle') : undefined}
        style={onOpenOverview ? { cursor: 'pointer', textDecoration: 'underline', textDecorationStyle: 'dotted', textUnderlineOffset: 2 } : undefined}
      >
        {conn.serverVersion || conn.dialect.toUpperCase()}
      </span>
      <span className="sb-trunc">{db}</span>
      {conn.readOnly && <span>{t('shell.statusReadOnly')}</span>}
      {conn.dialect !== 'redis' && conn.dialect !== 'mongodb' && (
        <span className="sb-optional-sm">{txMode === 'auto' ? t('shell.txAutoCommit') : t('shell.txManualCommit')}</span>
      )}
      {demoMode && (
        <span className="demo" title={t('shell.demoModeTitle')}>
          {t('shell.demoModeChip')}
        </span>
      )}
      <span className="right" />
      {showCursor && (
        <span>
          {t('shell.cursorPos', { line, col })}
          {selectedChars > 0 ? t('shell.cursorSelected', { chars: selectedChars }) : ''}
        </span>
      )}
      {stats && stats.cells > 1 && (
        <span className="agg sb-trunc">
          {t('shell.selectedCells', { cells: stats.cells.toLocaleString(locale) })}
          {stats.numeric > 0 &&
            t('shell.selectedAgg', {
              sum: fmt(stats.sum, locale),
              avg: fmt(stats.avg, locale),
              max: fmt(stats.max, locale),
            })}
        </span>
      )}
      {lastRun && <span className="sb-trunc">{lastRun}</span>}
      <span className="sb-optional">UTF-8</span>
      {conn.dialect !== 'redis' && <span className="sb-optional" title={t('shell.ssmsKeysTitle')}>{t('shell.ssmsKeys')}</span>}
      <button
        className={`job-pill ${runningJobs > 0 ? 'active' : ''}`}
        aria-expanded={jobsOpen}
        onClick={onToggleJobs}
        title={t('shell.jobsBtnTitle')}
      >
        {runningJobs > 0 && <span className="spinner" />}
        <span>
          {runningJobs > 0
            ? t('shell.jobsRunning', { count: runningJobs })
            : totalJobs > 0
              ? t('shell.jobsTotal', { count: totalJobs })
              : t('shell.jobsEmpty')}
        </span>
      </button>
    </footer>
  );
}
