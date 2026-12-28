import { useEffect, useRef, useState } from 'react';
import { Icon } from './Icon';
import { ContextMenu, type MenuItem } from './ContextMenu';
import { type GroupInfo, routeTargets } from '../demo/catalog';
import { type Statement, type TextChange, computeRoutingChanges, crc16Slot, extractHashTag, extractWhereParams, logicalTableIn, parseShardHint } from '../lib/sql';
import { type RoutePreviewResult, previewRouteBackend } from '../api/client';
import { useI18n } from '../i18n';
import type { TxStatus } from '../types';

// ---------- toolbar ----------

export interface RoutePillInfo {
  logical: string;
  hits: number;
  total: number;
  complete: boolean;
  hasConflict: boolean;
  drawerOpen: boolean;
  onOpenDrawer: () => void;
}

interface QueryToolbarProps {
  running: boolean;
  hasSelection: boolean;
  isDirty?: boolean;
  limit: number;
  txMode: 'auto' | 'manual';
  txStatus?: TxStatus;
  resultsHidden: boolean;
  isMongo?: boolean;
  isRedis?: boolean;
  redisKey?: string;
  routePill?: RoutePillInfo;
  canCollapseEditor?: boolean;
  onCollapseEditor?: () => void;
  onLimit: (n: number) => void;
  onTxMode: (m: 'auto' | 'manual') => void;
  onCommitTx: () => void;
  onRollbackTx: () => void;
  onRunCurrent: () => void;
  onRunAll: () => void;
  onStop: () => void;
  onExplain: () => void;
  onFormat: () => void;
  onSave?: () => void;
  onSaveAs?: () => void;
  onSaveAsSnippet?: () => void;
  onOpenFile?: () => void;
  onSaveLocalFile?: () => void;
  onToggleResults: () => void;
}

interface SaveButtonGroupProps {
  compact?: boolean;
  isDirty?: boolean;
  onSave: () => void;
  onSaveAs?: () => void;
  onSaveAsSnippet?: () => void;
  onOpenFile?: () => void;
  onSaveLocalFile?: () => void;
}

function SaveButtonGroup({
  compact,
  isDirty,
  onSave,
  onSaveAs,
  onSaveAsSnippet,
  onOpenFile,
  onSaveLocalFile,
}: SaveButtonGroupProps) {
  const { t } = useI18n();
  const [saveMenu, setSaveMenu] = useState<{ anchor: HTMLElement; x: number; y: number } | null>(null);
  const saveMenuBtnRef = useRef<HTMLButtonElement | null>(null);
  const cls = compact ? 'btn sm ghost' : 'btn ghost';

  return (
    <div className="save-group">
      <button type="button" className={cls} onClick={onSave} title={t('query.saveBtnTitle')}>
        {isDirty && <span className="save-dirty-dot" />}
        <Icon name="save" size={compact ? 12 : 14} />
        {t('query.saveBtn')}
        {!compact && <kbd>Ctrl+S</kbd>}
      </button>
      <button
        ref={saveMenuBtnRef}
        type="button"
        className={cls}
        aria-label={t('query.saveMenuAria')}
        aria-expanded={Boolean(saveMenu)}
        onClick={() => {
          if (saveMenu) {
            setSaveMenu(null);
            return;
          }
          const r = saveMenuBtnRef.current?.getBoundingClientRect();
          if (r && saveMenuBtnRef.current) {
            setSaveMenu({ anchor: saveMenuBtnRef.current, x: r.left, y: r.bottom + 4 });
          }
        }}
      >
        <Icon name="chevronDown" size={12} />
      </button>
      {saveMenu && (
        <ContextMenu
          x={saveMenu.x}
          y={saveMenu.y}
          anchor={saveMenu.anchor}
          label={t('query.saveMenuAria')}
          items={[
            { label: t('query.saveQueryMenu'), kbd: 'Ctrl+S', onSelect: onSave },
            { label: t('query.saveQueryAsMenu'), kbd: 'Ctrl+Shift+S', onSelect: () => onSaveAs?.() },
            { label: t('query.saveAsSnippetMenu'), onSelect: () => onSaveAsSnippet?.() },
            { separator: true },
            { label: t('query.openLocalSqlMenu'), kbd: 'Ctrl+O', onSelect: () => onOpenFile?.() },
            { label: t('query.saveLocalSqlMenu'), onSelect: () => onSaveLocalFile?.() },
          ]}
          onClose={() => setSaveMenu(null)}
        />
      )}
    </div>
  );
}

export function QueryToolbar(p: QueryToolbarProps) {
  const { t } = useI18n();
  const [txSecs, setTxSecs] = useState(0);

  useEffect(() => {
    if (!p.txStatus?.active || !p.txStatus.startedAt) {
      setTxSecs(0);
      return;
    }
    const tick = () => setTxSecs(Math.max(0, Math.floor((Date.now() - p.txStatus!.startedAt!) / 1000)));
    tick();
    const id = setInterval(tick, 1000);
    return () => clearInterval(id);
  }, [p.txStatus?.active, p.txStatus?.startedAt]);

  return (
    <div className="toolbar" role="toolbar" aria-label={t('query.toolbarAria')}>
      <button className="btn primary" onClick={p.onRunCurrent} disabled={p.running} title={t('query.runCurrentTitle')}>
        <Icon name="play" size={13} />
        {p.hasSelection ? t('query.runSelection') : t('query.runCurrent')}
        <kbd>Ctrl+Enter</kbd>
      </button>
      <button className="btn" onClick={p.onRunAll} disabled={p.running} title={t('query.runAllTitle')}>
        <Icon name="playAll" size={14} />
        {t('query.runAll')}
        <kbd>F5</kbd>
      </button>
      <button
        className="btn"
        onClick={p.onStop}
        disabled={!p.running}
        title={p.isRedis ? t('query.stopTitleRedis') : p.isMongo ? t('query.stopTitleMongo') : t('query.stopTitleSql')}
      >
        <Icon name="stop" size={12} />
        {t('query.stop')}
      </button>
      <span className="sep" />
      <button className="btn ghost" onClick={p.onExplain} disabled={p.running}>
        <Icon name="plan" size={15} />
        {p.isRedis ? t('query.redisPlanBtn') : t('query.explain')}
        <kbd>Ctrl+L</kbd>
      </button>
      <button className="btn ghost" onClick={p.onFormat} title={p.isRedis ? t('query.formatTitleRedis') : t('query.formatTitle')}>
        <Icon name="format" size={15} />
        {t('query.format')}
      </button>
      {p.onSave && (
        <SaveButtonGroup
          isDirty={p.isDirty}
          onSave={p.onSave}
          onSaveAs={p.onSaveAs}
          onSaveAsSnippet={p.onSaveAsSnippet}
          onOpenFile={p.onOpenFile}
          onSaveLocalFile={p.onSaveLocalFile}
        />
      )}
      <span className="sep" />
      <label>
        {p.isRedis ? t('query.redisCountLabel') : t('query.limitLabel')}
        <select className="select" value={p.limit} onChange={(e) => p.onLimit(Number(e.target.value))} aria-label={t('query.limitAria')}>
          <option value={200}>200</option>
          <option value={1000}>1,000</option>
          <option value={5000}>5,000</option>
          <option value={0}>{t('query.limitUnlimited')}</option>
        </select>
      </label>
      {!p.isMongo && !p.isRedis && (
        <label>
          {t('query.txLabel')}
          <select
            className="select"
            value={p.txMode}
            disabled={Boolean(p.txStatus?.active)}
            onChange={(e) => p.onTxMode(e.target.value as 'auto' | 'manual')}
            aria-label={t('query.txAria')}
          >
            <option value="auto">{t('query.txAuto')}</option>
            <option value="manual">{t('query.txManual')}</option>
          </select>
        </label>
      )}
      {p.isRedis && p.redisKey && (
        <span
          className="hits"
          style={{ marginLeft: 4 }}
          title={`${p.redisKey} -> ${t('query.redisHashTagLabel', { tag: extractHashTag(p.redisKey) })}`}
        >
          <span className="mono">{p.redisKey}</span> · <b>{t('query.redisSlotBadge', { slot: crc16Slot(p.redisKey) })}</b>
        </span>
      )}
      {!p.isMongo && !p.isRedis && p.txStatus?.active && (
        <span className={`tx-pill ${txSecs >= 60 ? 'warn' : ''}`} title={t('query.txPillTitle')}>
          <Icon name="clock" size={13} />
          {t('query.txElapsed', { secs: txSecs })}
          <button className="btn sm primary" onClick={p.onCommitTx}>
            COMMIT
          </button>
          <button className="btn sm danger" onClick={p.onRollbackTx}>
            ROLLBACK
          </button>
        </span>
      )}
      {p.isRedis && p.onCollapseEditor && !p.resultsHidden && (
        <button
          type="button"
          className="btn sm ghost"
          style={{ marginLeft: 'auto' }}
          disabled={!p.canCollapseEditor}
          title={t('query.redisCollapseConsoleTitle')}
          onClick={p.onCollapseEditor}
        >
          <Icon name="chevronDown" size={12} style={{ transform: 'rotate(180deg)' }} />
          {t('query.redisCollapseConsoleBtn')}
        </button>
      )}
      <button
        className="icon-btn"
        style={p.isRedis && p.onCollapseEditor && !p.resultsHidden ? undefined : { marginLeft: 'auto' }}
        aria-label={p.resultsHidden ? t('query.showResultsTitle') : t('query.hideResultsTitle')}
        title={p.resultsHidden ? t('query.showResultsTitle') : t('query.hideResultsTitle')}
        aria-pressed={!p.resultsHidden}
        onClick={p.onToggleResults}
      >
        <Icon name="columns" size={15} style={{ transform: 'rotate(90deg)' }} />
      </button>
    </div>
  );
}

/**
 * Compact single-row query action cluster rendered inline on the right side of the
 * merged SQL tab strip (v3 Phase 1), reclaiming a full 40px vertical toolbar row.
 */
export function QueryStripActions(p: QueryToolbarProps) {
  const { t } = useI18n();
  const [txSecs, setTxSecs] = useState(0);
  const [menu, setMenu] = useState<{ which: 'run' | 'opts'; anchor: HTMLElement; x: number; y: number } | null>(null);
  const runMenuRef = useRef<HTMLButtonElement | null>(null);
  const optsBtnRef = useRef<HTMLButtonElement | null>(null);

  useEffect(() => {
    if (!p.txStatus?.active || !p.txStatus.startedAt) {
      setTxSecs(0);
      return;
    }
    const tick = () => setTxSecs(Math.max(0, Math.floor((Date.now() - p.txStatus!.startedAt!) / 1000)));
    tick();
    const id = setInterval(tick, 1000);
    return () => clearInterval(id);
  }, [p.txStatus?.active, p.txStatus?.startedAt]);

  const toggleMenu = (which: 'run' | 'opts', anchor: HTMLElement | null) => {
    if (menu?.which === which) {
      setMenu(null);
      return;
    }
    if (!anchor) return;
    const r = anchor.getBoundingClientRect();
    setMenu({ which, anchor, x: r.left, y: r.bottom + 4 });
  };

  const limitShort = p.limit === 0 ? t('query.limitUnlimited') : p.limit.toLocaleString();
  const txShort = p.txMode === 'auto' ? t('query.txAuto') : t('query.txManual');
  const optsSummary = p.isMongo || p.isRedis ? `${p.isRedis ? 'COUNT' : 'LIMIT'} ${limitShort}` : `${limitShort} · ${txShort}`;

  const runMenuItems: MenuItem[] = [
    {
      label: p.hasSelection ? t('query.runSelection') : t('query.runCurrent'),
      kbd: 'Ctrl+Enter',
      disabled: p.running,
      onSelect: p.onRunCurrent,
    },
    {
      label: t('shell.execOptsRunAllItem'),
      kbd: 'F5',
      disabled: p.running,
      onSelect: p.onRunAll,
    },
  ];

  const optsMenuItems: MenuItem[] = [
    { heading: p.isRedis ? t('query.redisCountLabel') : t('shell.execOptsLimitHeading') },
    ...[200, 1000, 5000, 0].map((v) => ({
      label: `${p.limit === v ? '● ' : ''}${v === 0 ? t('query.limitUnlimited') : v.toLocaleString()}`,
      onSelect: () => p.onLimit(v),
    })),
    ...(!p.isMongo && !p.isRedis
      ? [
          { separator: true } satisfies MenuItem,
          { heading: t('shell.execOptsTxHeading') } satisfies MenuItem,
          {
            label: `${p.txMode === 'auto' ? '● ' : ''}${t('query.txAuto')}`,
            disabled: Boolean(p.txStatus?.active),
            onSelect: () => p.onTxMode('auto'),
          },
          {
            label: `${p.txMode === 'manual' ? '● ' : ''}${t('query.txManual')}`,
            disabled: Boolean(p.txStatus?.active),
            onSelect: () => p.onTxMode('manual'),
          },
        ]
      : []),
  ];

  const formatCompactTotal = (n: number) => (n >= 10_000 ? `${(n / 1000).toFixed(1)}k` : n.toLocaleString());

  return (
    <div className="query-strip-actions" role="toolbar" aria-label={t('query.toolbarAria')}>
      {p.routePill && (
        <button
          type="button"
          className={`btn sm route-pill${p.routePill.hasConflict || !p.routePill.complete ? ' warn' : ' ok'}${p.routePill.drawerOpen ? ' active' : ''}`}
          aria-expanded={p.routePill.drawerOpen}
          title={t('query.routePillTitle', { logical: p.routePill.logical })}
          onClick={p.routePill.onOpenDrawer}
        >
          <Icon name={p.routePill.hasConflict || !p.routePill.complete ? 'warning' : 'route'} size={12} />
          <span className="mono">
            {p.routePill.hasConflict
              ? t('query.routePillConflict')
              : p.routePill.complete
                ? t('query.routePillLabel', {
                    hits: p.routePill.hits.toLocaleString(),
                    total: formatCompactTotal(p.routePill.total),
                  })
                : t('query.routePillIncomplete')}
          </span>
        </button>
      )}
      {p.isRedis && p.redisKey && (
        <span
          className="hits strip-slot-badge"
          title={`${p.redisKey} -> ${t('query.redisHashTagLabel', { tag: extractHashTag(p.redisKey) })}`}
        >
          <b>{t('query.redisSlotBadge', { slot: crc16Slot(p.redisKey) })}</b>
        </span>
      )}
      {!p.isMongo && !p.isRedis && p.txStatus?.active && (
        <span className={`tx-pill ${txSecs >= 60 ? 'warn' : ''}`} title={t('query.txPillTitle')}>
          <Icon name="clock" size={12} />
          {t('query.txElapsed', { secs: txSecs })}
          <button type="button" className="btn sm primary" onClick={p.onCommitTx}>
            COMMIT
          </button>
          <button type="button" className="btn sm danger" onClick={p.onRollbackTx}>
            ROLLBACK
          </button>
        </span>
      )}
      <button
        ref={optsBtnRef}
        type="button"
        className="btn sm ghost exec-opts-btn"
        aria-label={t('shell.execOptsAria')}
        aria-expanded={menu?.which === 'opts'}
        title={t('shell.execOptsAria')}
        onClick={() => toggleMenu('opts', optsBtnRef.current)}
      >
        <span className="mono">{optsSummary}</span>
        <Icon name="chevronDown" size={11} />
      </button>
      <button
        type="button"
        className="btn sm ghost"
        onClick={p.onExplain}
        disabled={p.running}
        title={`${p.isRedis ? t('query.redisPlanBtn') : t('query.explain')} (Ctrl+L)`}
      >
        <Icon name="plan" size={13} />
        <span className="strip-label">{p.isRedis ? t('query.redisPlanBtn') : t('query.explain')}</span>
      </button>
      <button
        type="button"
        className="icon-btn sm"
        onClick={p.onFormat}
        aria-label={t('query.format')}
        title={p.isRedis ? t('query.formatTitleRedis') : t('query.formatTitle')}
      >
        <Icon name="format" size={14} />
      </button>
      {p.onSave && (
        <SaveButtonGroup
          compact
          isDirty={p.isDirty}
          onSave={p.onSave}
          onSaveAs={p.onSaveAs}
          onSaveAsSnippet={p.onSaveAsSnippet}
          onOpenFile={p.onOpenFile}
          onSaveLocalFile={p.onSaveLocalFile}
        />
      )}
      {p.isRedis && p.onCollapseEditor && !p.resultsHidden && (
        <button
          type="button"
          className="icon-btn sm"
          disabled={!p.canCollapseEditor}
          aria-label={t('query.redisCollapseConsoleBtn')}
          title={t('query.redisCollapseConsoleTitle')}
          onClick={p.onCollapseEditor}
        >
          <Icon name="chevronDown" size={13} style={{ transform: 'rotate(180deg)' }} />
        </button>
      )}
      <span className="sep" />
      {p.running ? (
        <button
          type="button"
          className="btn sm danger"
          onClick={p.onStop}
          title={p.isRedis ? t('query.stopTitleRedis') : p.isMongo ? t('query.stopTitleMongo') : t('query.stopTitleSql')}
        >
          <Icon name="stop" size={11} />
          {t('query.stop')}
        </button>
      ) : (
        <div className="run-split">
          <button
            type="button"
            className="btn sm primary"
            onClick={p.onRunCurrent}
            title={t('query.runCurrentTitle')}
          >
            <Icon name="play" size={11} />
            <span>{p.hasSelection ? t('query.runSelection') : t('query.runCurrent')}</span>
          </button>
          <button
            ref={runMenuRef}
            type="button"
            className="btn sm primary run-split-caret"
            aria-label={t('shell.runMenuAria')}
            aria-expanded={menu?.which === 'run'}
            title={`${t('query.runAll')} (F5)`}
            onClick={() => toggleMenu('run', runMenuRef.current)}
          >
            <Icon name="chevronDown" size={11} />
          </button>
        </div>
      )}
      <button
        type="button"
        className="icon-btn sm"
        aria-label={p.resultsHidden ? t('query.showResultsTitle') : t('query.hideResultsTitle')}
        title={p.resultsHidden ? t('query.showResultsTitle') : t('query.hideResultsTitle')}
        aria-pressed={!p.resultsHidden}
        onClick={p.onToggleResults}
      >
        <Icon name="columns" size={14} style={{ transform: 'rotate(90deg)' }} />
      </button>
      {menu && (
        <ContextMenu
          x={menu.x}
          y={menu.y}
          anchor={menu.anchor}
          label={menu.which === 'run' ? t('shell.runMenuAria') : t('shell.execOptsAria')}
          items={menu.which === 'run' ? runMenuItems : optsMenuItems}
          onClose={() => setMenu(null)}
        />
      )}
    </div>
  );
}

export function RedisNativeCommandBar(p: {
  running: boolean;
  commandText: string;
  redisKey?: string;
  isDirty?: boolean;
  variant?: 'toolbar' | 'drawer';
  onChange: (next: string) => void;
  onRun: () => void;
  onStop: () => void;
  onCopy: (text: string) => void;
  onSave?: () => void;
  onSaveAs?: () => void;
  onSaveAsSnippet?: () => void;
  onOpenFile?: () => void;
  onSaveLocalFile?: () => void;
  onExpandConsole: () => void;
}) {
  const { t } = useI18n();
  const cmdTrimmed = p.commandText.trim();
  const isDrawer = p.variant === 'drawer';
  return (
    <div className={isDrawer ? 'toolbar redis-cmd-drawer' : 'toolbar'} role="toolbar" aria-label={t('query.toolbarAria')} style={{ gap: 8 }}>
      {p.running ? (
        <button
          type="button"
          className="btn sm danger"
          onClick={p.onStop}
          title={t('query.stopTitleRedis')}
        >
          <Icon name="stop" size={12} />
          {t('query.stop')}
        </button>
      ) : (
        <button
          type="button"
          className="btn sm primary"
          disabled={!cmdTrimmed}
          title={t('query.redisCmdBarRunTitle')}
          onClick={p.onRun}
        >
          <Icon name="play" size={12} />
        </button>
      )}
      <input
        className="field mono"
        style={{ flex: '1 1 260px', minWidth: 160, height: 26, fontSize: 12.5 }}
        value={p.commandText}
        placeholder={t('query.redisCmdBarPlaceholder')}
        onChange={(e) => p.onChange(e.target.value)}
        onKeyDown={(e) => {
          if (e.key === 'Enter' && !e.nativeEvent.isComposing) {
            e.preventDefault();
            if (!p.running && cmdTrimmed) p.onRun();
          }
        }}
        onPaste={(e) => {
          const text = e.clipboardData.getData('text');
          if (text.includes('\n')) {
            e.preventDefault();
            p.onChange(text);
            p.onExpandConsole();
          }
        }}
      />
      {p.redisKey && !isDrawer && (
        <span
          className="hits"
          title={`${p.redisKey} -> ${t('query.redisHashTagLabel', { tag: extractHashTag(p.redisKey) })}`}
        >
          {t('query.redisSlotBadge', { slot: crc16Slot(p.redisKey) })}
        </span>
      )}
      <button
        type="button"
        className="btn sm ghost"
        disabled={!cmdTrimmed}
        onClick={() => p.onCopy(cmdTrimmed)}
      >
        <Icon name="copy" size={12} />
        {t('query.redisCmdBarCopyBtn')}
      </button>
      {p.onSave && (
        <SaveButtonGroup
          compact
          isDirty={p.isDirty}
          onSave={p.onSave}
          onSaveAs={p.onSaveAs}
          onSaveAsSnippet={p.onSaveAsSnippet}
          onOpenFile={p.onOpenFile}
          onSaveLocalFile={p.onSaveLocalFile}
        />
      )}
      <button
        type="button"
        className="btn sm route"
        onClick={p.onExpandConsole}
      >
        <Icon name="braces" size={12} />
        {t('query.redisExpandConsoleBtn')} ▾
      </button>
    </div>
  );
}

// ---------- routing bar ----------

interface RoutingBarProps {
  statement: Statement | null;
  groups: GroupInfo[];
  connId: string;
  db: string;
  demoMode: boolean;
  onApplyChanges: (changes: TextChange[]) => void;
  onUnionAll: (group: GroupInfo, tables: string[], stmt: Statement) => void;
}

export function RoutingBar({ statement, groups, connId, db, demoMode, onApplyChanges, onUnionAll }: RoutingBarProps) {
  const { locale, t } = useI18n();
  const [preview, setPreview] = useState(false);
  const [liveRoute, setLiveRoute] = useState<RoutePreviewResult | null>(null);
  const popRef = useRef<HTMLDivElement | null>(null);

  const logical = statement ? logicalTableIn(statement.text) : null;
  const group = logical ? groups.find((g) => g.key === logical) : undefined;
  const spec = group?.route ?? { strategy: 'mod', params: [] };
  const bindings = spec.whereBindings ?? [];
  const hint = statement ? parseShardHint(statement.text) : null;
  const hintParams = hint?.params ?? {};
  const whereParams = statement ? extractWhereParams(statement.text, bindings) : {};
  const effectiveParams: Record<string, string> = {};
  for (const [k, v] of Object.entries(whereParams)) {
    if (v) effectiveParams[k] = v;
  }
  for (const [k, v] of Object.entries(hintParams)) {
    if (v) effectiveParams[k] = v;
  }
  const conflicts = Object.keys(whereParams).filter(
    (k) => whereParams[k] && hintParams[k] && whereParams[k] !== hintParams[k]
  );
  const paramKey = JSON.stringify(effectiveParams);

  useEffect(() => {
    if (!preview) return;
    const close = (e: MouseEvent) => {
      if (popRef.current && !popRef.current.contains(e.target as Node)) setPreview(false);
    };
    window.addEventListener('mousedown', close);
    return () => window.removeEventListener('mousedown', close);
  }, [preview]);

  useEffect(() => {
    if (demoMode || !logical || !group) {
      setLiveRoute(null);
      return;
    }
    let alive = true;
    const t = setTimeout(() => {
      previewRouteBackend({ connId, schema: db, logicalTable: logical.replace(/^@/, ''), params: effectiveParams })
        .then((res) => {
          if (alive) setLiveRoute(res);
        })
        .catch(() => {
          if (alive) setLiveRoute(null);
        });
    }, 150);
    return () => {
      alive = false;
      clearTimeout(t);
    };
  }, [demoMode, connId, db, logical, group, paramKey]);

  if (!statement || !logical || !group) return null;
  const paramList = spec.params.length > 0 ? spec.params : Object.keys(effectiveParams);
  const route = liveRoute ?? routeTargets(group, effectiveParams);
  const fromWhere = Object.keys(whereParams).some((k) => !hintParams[k] && Boolean(whereParams[k]));

  const setParam = (name: string, value: string) => {
    const next: Record<string, string> = { ...effectiveParams, [name]: value.trim() };
    const changes = computeRoutingChanges(statement.text, statement.from, paramList, next, bindings, name);
    if (changes.length > 0) onApplyChanges(changes);
  };

  const alignHintToWhere = () => {
    const next: Record<string, string> = { ...effectiveParams, ...whereParams };
    const changes = computeRoutingChanges(statement.text, statement.from, paramList, next, bindings);
    if (changes.length > 0) onApplyChanges(changes);
  };

  const routeTables = Array.isArray(route.tables) ? route.tables : [];
  const routeHits = typeof route.hits === 'number' ? route.hits : routeTables.length;
  const routeTotal = typeof route.total === 'number' ? route.total : group.count;
  const unionDisabled = !route.complete || routeTables.length === 0 || routeTables.length > 64;
  const hitTooltip = [
    route.complete
      ? t('query.hitTooltipFull', { hits: routeHits.toLocaleString(locale), total: routeTotal.toLocaleString(locale) })
      : t('query.hitTooltipPartial', { hits: routeHits.toLocaleString(locale), total: routeTotal.toLocaleString(locale) }),
    fromWhere ? t('query.hitFromWhere') : '',
    liveRoute && liveRoute.missing > 0 ? t('query.hitSkippedEmpty', { count: liveRoute.missing }) : '',
    route.note || '',
  ]
    .filter(Boolean)
    .join(' · ');

  return (
    <div className="routebar" aria-label={t('query.routingBarAria', { logical })}>
      <div className="route-scroll">
        <span className="route-title" title={t('query.logicalTableTitle', { logical })}>
          <Icon name="layers" size={14} />
          {logical}
        </span>
        {paramList.map((paramName, idx) => {
          const b = bindings.find((x) => x.param === paramName);
          const branchOptions = idx === 0 && spec.branches && spec.branches.length > 0 ? spec.branches : null;
          return (
            <label key={paramName}>
              {paramName}
              {branchOptions ? (
                <select
                  className="field mono"
                  value={effectiveParams[paramName] ?? ''}
                  onChange={(e) => setParam(paramName, e.target.value)}
                  style={{ width: 76 }}
                >
                  <option value="">{t('query.branchDefault')}</option>
                  {branchOptions.map((opt) => (
                    <option key={opt} value={opt}>
                      {opt}
                    </option>
                  ))}
                </select>
              ) : (
                <input
                  className="field mono"
                  value={effectiveParams[paramName] ?? ''}
                  placeholder={
                    b?.placeholder ||
                    (b?.type === 'date' || paramName.endsWith('date')
                      ? t('query.placeholderDateRange')
                      : b?.optional
                        ? t('query.placeholderOptional')
                        : t('query.placeholderRequired'))
                  }
                  style={{
                    width:
                      (effectiveParams[paramName] ?? '').includes('..') || (effectiveParams[paramName] ?? '').includes('|')
                        ? 156
                        : b?.type === 'date' || paramName.endsWith('date') || paramName.endsWith('_at')
                          ? 120
                          : paramName.includes('id') || paramName.endsWith('_no') || paramName === 'issue'
                            ? 104
                            : 80,
                  }}
                  onChange={(e) => setParam(paramName, e.target.value)}
                />
              )}
            </label>
          );
        })}
        {conflicts.length > 0 && (
          <span className="hits warn" style={{ display: 'inline-flex', alignItems: 'center', gap: 5, flex: 'none' }} title={t('query.conflictTitle', { cols: conflicts.join(', ') })}>
            <Icon name="warning" size={13} />
            {t('query.conflictBadge')}
            <button className="btn sm" onClick={alignHintToWhere}>
              {t('query.alignBtn')}
            </button>
          </span>
        )}
        <span className={`hits ${route.complete ? '' : 'warn'}`} title={hitTooltip}>
          {route.complete ? (
            routeHits === 1 && routeTables[0] ? (
              <>
                {t('query.hitOne')} <b>1</b>/{routeTotal.toLocaleString(locale)} · <span className="mono">{routeTables[0]}</span>
              </>
            ) : (
              <>
                {t('query.hitShards')} <b>{routeHits.toLocaleString(locale)}</b>/{routeTotal.toLocaleString(locale)} {t('query.hitShardsSuffix')}
              </>
            )
          ) : (
            <>
              {t('query.pendingParams')} <b>{routeHits.toLocaleString(locale)}</b>/{routeTotal.toLocaleString(locale)}
            </>
          )}
        </span>
      </div>
      <span className="route-actions">
        <button className="btn sm route" onClick={() => setPreview((v) => !v)} aria-expanded={preview}>
          {t('query.targetTablesBtn')}
        </button>
        <button
          className="btn sm route"
          disabled={unionDisabled}
          title={unionDisabled ? t('query.unionDisabledTitle') : t('query.unionEnabledTitle')}
          onClick={() => onUnionAll(group, routeTables, statement)}
        >
          {t('query.unionAllBtn')}
        </button>
      </span>
      {preview && (
        <div className="route-popover" ref={popRef} role="dialog" aria-label={t('query.targetTablesDialogAria')}>
          {routeTables.length > 0 ? (
            <>
              <div className="muted" style={{ padding: '2px 8px 6px', fontSize: 12 }}>
                {hitTooltip}
                {routeTables.length > 100 ? t('query.first100Only') : ''}
              </div>
              {routeTables.slice(0, 100).map((tbl) => (
                <div key={tbl} className="item">
                  {tbl}
                </div>
              ))}
            </>
          ) : (
            <div className="muted" style={{ padding: 8 }}>
              {t('query.incompleteParamsDetail', { hits: routeHits.toLocaleString(locale), params: spec.params.join(', ') })}
            </div>
          )}
        </div>
      )}
    </div>
  );
}
