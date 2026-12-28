import { useEffect, useMemo, useState } from 'react';
import { Icon } from './Icon';
import { type GroupInfo, routeTargets } from '../demo/catalog';
import {
  type Statement,
  type TextChange,
  computeRoutingChanges,
  extractWhereParams,
  logicalTableIn,
  parseShardHint,
} from '../lib/sql';
import { type RoutePreviewResult, previewRouteBackend } from '../api/client';
import { useI18n } from '../i18n';

export interface ActiveRoutingState {
  statement: Statement;
  logical: string;
  group: GroupInfo;
  paramList: string[];
  effectiveParams: Record<string, string>;
  whereParams: Record<string, string>;
  conflicts: string[];
  fromWhere: boolean;
  complete: boolean;
  routeTables: string[];
  routeHits: number;
  routeTotal: number;
  missingCount: number;
  note?: string;
  unionDisabled: boolean;
  setParam: (name: string, value: string) => void;
  alignHintToWhere: () => void;
}

export function useRoutingState(opts: {
  enabled: boolean;
  statement: Statement | null;
  groups: GroupInfo[];
  connId: string;
  db: string;
  demoMode: boolean;
  onApplyChanges: (changes: TextChange[]) => void;
}): ActiveRoutingState | null {
  const { enabled, statement, groups, connId, db, demoMode, onApplyChanges } = opts;
  const [liveRoute, setLiveRoute] = useState<RoutePreviewResult | null>(null);

  const logical = enabled && statement ? logicalTableIn(statement.text) : null;
  const group = logical ? groups.find((g) => g.key === logical) : undefined;
  const spec = group?.route ?? { strategy: 'mod', params: [] };
  const bindings = spec.whereBindings ?? [];
  const hint = statement ? parseShardHint(statement.text) : null;
  const hintParams = hint?.params ?? {};
  const whereParams = statement ? extractWhereParams(statement.text, bindings) : {};

  const effectiveParams = useMemo(() => {
    const out: Record<string, string> = {};
    for (const [k, v] of Object.entries(whereParams)) {
      if (v) out[k] = v;
    }
    for (const [k, v] of Object.entries(hintParams)) {
      if (v) out[k] = v;
    }
    return out;
  }, [JSON.stringify(whereParams), JSON.stringify(hintParams)]);

  const conflicts = useMemo(
    () =>
      Object.keys(whereParams).filter(
        (k) => whereParams[k] && hintParams[k] && whereParams[k] !== hintParams[k]
      ),
    [JSON.stringify(whereParams), JSON.stringify(hintParams)]
  );

  const paramKey = JSON.stringify(effectiveParams);

  useEffect(() => {
    if (!enabled || demoMode || !logical || !group) {
      setLiveRoute(null);
      return;
    }
    let alive = true;
    const timer = setTimeout(() => {
      previewRouteBackend({
        connId,
        schema: db,
        logicalTable: logical.replace(/^@/, ''),
        params: effectiveParams,
      })
        .then((res) => {
          if (alive) setLiveRoute(res);
        })
        .catch(() => {
          if (alive) setLiveRoute(null);
        });
    }, 150);
    return () => {
      alive = false;
      clearTimeout(timer);
    };
  }, [enabled, demoMode, connId, db, logical, group, paramKey]);

  if (!enabled || !statement || !logical || !group) return null;

  const paramList = spec.params.length > 0 ? spec.params : Object.keys(effectiveParams);
  const route = liveRoute ?? routeTargets(group, effectiveParams);
  const fromWhere = Object.keys(whereParams).some((k) => !hintParams[k] && Boolean(whereParams[k]));
  const routeTables = Array.isArray(route.tables) ? route.tables : [];
  const routeHits = typeof route.hits === 'number' ? route.hits : routeTables.length;
  const routeTotal = typeof route.total === 'number' ? route.total : group.count;
  const unionDisabled = !route.complete || routeTables.length === 0 || routeTables.length > 64;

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

  return {
    statement,
    logical,
    group,
    paramList,
    effectiveParams,
    whereParams,
    conflicts,
    fromWhere,
    complete: Boolean(route.complete),
    routeTables,
    routeHits,
    routeTotal,
    missingCount: liveRoute?.missing ?? 0,
    note: route.note,
    unionDisabled,
    setParam,
    alignHintToWhere,
  };
}

interface ShardRouteDrawerProps {
  routing: ActiveRoutingState;
  onCopyTables: (text: string) => void;
  onUnionAll: (group: GroupInfo, tables: string[], stmt: Statement) => void;
  onClose: () => void;
}

export function ShardRouteDrawer({ routing, onCopyTables, onUnionAll, onClose }: ShardRouteDrawerProps) {
  const { locale, t } = useI18n();
  const [tableFilter, setTableFilter] = useState('');

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        e.preventDefault();
        e.stopPropagation();
        onClose();
      }
    };
    window.addEventListener('keydown', onKey, true);
    return () => window.removeEventListener('keydown', onKey, true);
  }, [onClose]);

  const {
    statement,
    logical,
    group,
    paramList,
    effectiveParams,
    conflicts,
    fromWhere,
    complete,
    routeTables,
    routeHits,
    routeTotal,
    missingCount,
    note,
    unionDisabled,
    setParam,
    alignHintToWhere,
  } = routing;

  const spec = group.route ?? { strategy: 'mod', params: [] };
  const bindings = spec.whereBindings ?? [];
  const prunedCount = Math.max(0, routeTotal - routeHits);
  const prunePct = routeTotal > 0 ? ((prunedCount / routeTotal) * 100).toFixed(routeTotal >= 1000 ? 3 : 1) : '0';
  const fanoutLimit = 64;
  const fanoutPct = Math.min(100, Math.round((routeHits / fanoutLimit) * 100));
  const overBudget = routeHits > fanoutLimit;
  const bannerTone = conflicts.length > 0 || !complete || overBudget ? 'warn' : 'ok';

  const filteredTables = useMemo(() => {
    const q = tableFilter.trim().toLowerCase();
    const slice = routeTables.slice(0, 100);
    if (!q) return slice;
    return slice.filter((tbl) => tbl.toLowerCase().includes(q));
  }, [routeTables, tableFilter]);

  return (
    <div
      className="drawer-scrim"
      onMouseDown={(e) => {
        if (e.target === e.currentTarget) onClose();
      }}
    >
      <aside
        className="prefs-drawer route-drawer"
        role="dialog"
        aria-modal="true"
        aria-label={t('query.routeDrawerAria', { logical })}
      >
        <header className="prefs-head">
          <div className="prefs-head-text">
            <h2 className="route-drawer-title">
              <Icon name="route" size={16} style={{ color: 'var(--accent-text)' }} />
              <span>{t('query.routeDrawerTitle', { logical })}</span>
            </h2>
            <p>{t('query.routeDrawerSubtitle')}</p>
          </div>
          <button type="button" className="icon-btn" aria-label={t('common.close')} onClick={onClose}>
            <Icon name="x" size={16} />
          </button>
        </header>

        <div className="prefs-body">
          <div className={`route-banner ${bannerTone}`}>
            <Icon name={bannerTone === 'ok' ? 'check' : 'warning'} size={15} />
            <div className="route-banner-text">
              <div className="route-banner-title">
                {complete
                  ? t('query.routeBannerComplete', {
                      hits: routeHits.toLocaleString(locale),
                      total: routeTotal.toLocaleString(locale),
                    })
                  : t('query.routeBannerIncomplete', {
                      hits: routeHits.toLocaleString(locale),
                      total: routeTotal.toLocaleString(locale),
                    })}
              </div>
              <div className="route-banner-desc">
                {complete
                  ? t('query.routeBannerPrunedDesc', {
                      pruned: prunedCount.toLocaleString(locale),
                      pct: prunePct,
                    })
                  : t('query.incompleteParamsDetail', {
                      hits: routeHits.toLocaleString(locale),
                      params: paramList.join(', '),
                    })}
                {fromWhere ? ` · ${t('query.hitFromWhere')}` : ''}
                {missingCount > 0 ? ` · ${t('query.hitSkippedEmpty', { count: missingCount })}` : ''}
                {note ? ` · ${note}` : ''}
              </div>
              {conflicts.length > 0 && (
                <div className="route-conflict-row">
                  <span>{t('query.conflictTitle', { cols: conflicts.join(', ') })}</span>
                  <button type="button" className="btn sm" onClick={alignHintToWhere}>
                    {t('query.alignBtn')}
                  </button>
                </div>
              )}
            </div>
          </div>

          <section className="prefs-section">
            <div className="prefs-label">
              <span>{t('query.routeParamsSection')}</span>
              <span className="mono muted">{group.namePattern || group.key}</span>
            </div>
            <div className="route-param-grid">
              {paramList.map((paramName, idx) => {
                const b = bindings.find((x) => x.param === paramName);
                const branchOptions = idx === 0 && spec.branches && spec.branches.length > 0 ? spec.branches : null;
                return (
                  <label key={paramName} className="route-param-field">
                    <span>{paramName}</span>
                    {branchOptions ? (
                      <select
                        className="field mono"
                        value={effectiveParams[paramName] ?? ''}
                        onChange={(e) => setParam(paramName, e.target.value)}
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
                        onChange={(e) => setParam(paramName, e.target.value)}
                      />
                    )}
                  </label>
                );
              })}
            </div>
          </section>

          <section className="prefs-section">
            <div className="prefs-label">
              <span>{t('query.routeFanoutBudgetLabel')}</span>
              <span className={`mono ${overBudget ? 'route-over' : 'muted'}`}>
                {t('query.routeFanoutBudgetVal', {
                  hits: routeHits.toLocaleString(locale),
                  limit: fanoutLimit,
                  pct: fanoutPct,
                })}
              </span>
            </div>
            <div className="route-budget-track">
              <div
                className={`route-budget-fill ${overBudget ? 'danger' : routeHits > 32 ? 'warn' : 'ok'}`}
                style={{ width: `${Math.max(routeHits > 0 ? 4 : 0, fanoutPct)}%` }}
              />
            </div>
          </section>

          <section className="prefs-section route-tables-section">
            <div className="prefs-label">
              <span>
                {t('query.routeMatchedTablesLabel', { count: routeTables.length.toLocaleString(locale) })}
                {routeTables.length > 100 ? t('query.first100Only') : ''}
              </span>
            </div>
            {routeTables.length > 10 && (
              <label className="route-table-filter">
                <Icon name="search" size={12} />
                <input
                  value={tableFilter}
                  onChange={(e) => setTableFilter(e.target.value)}
                  placeholder={t('query.routeFilterTablesPlaceholder')}
                />
              </label>
            )}
            <div className="route-table-list">
              {filteredTables.length > 0 ? (
                filteredTables.map((tbl, idx) => (
                  <div key={tbl} className="route-table-row">
                    <span className="route-table-idx mono">{idx + 1}</span>
                    <span className="route-table-name mono" title={tbl}>
                      {tbl}
                    </span>
                    <span className="tag ok">{t('query.routeWillExecTag')}</span>
                  </div>
                ))
              ) : (
                <div className="route-table-empty">
                  {routeTables.length > 0
                    ? t('query.routeFilterNoMatch')
                    : t('query.incompleteParamsDetail', {
                        hits: routeHits.toLocaleString(locale),
                        params: paramList.join(', '),
                      })}
                </div>
              )}
            </div>
          </section>
        </div>

        <footer className="prefs-foot">
          <button type="button" className="btn ghost" onClick={onClose}>
            {t('query.routeCloseDrawerBtn')}
          </button>
          <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
            <button
              type="button"
              className="btn"
              disabled={routeTables.length === 0}
              onClick={() => onCopyTables(routeTables.join('\n'))}
            >
              <Icon name="copy" size={13} />
              {t('query.routeCopyTablesBtn')}
            </button>
            <button
              type="button"
              className="btn primary"
              disabled={unionDisabled}
              title={unionDisabled ? t('query.unionDisabledTitle') : t('query.unionEnabledTitle')}
              onClick={() => {
                onUnionAll(group, routeTables, statement);
                onClose();
              }}
            >
              <Icon name="route" size={13} />
              {t('query.routeRewriteUnionBtn')}
            </button>
          </div>
        </footer>
      </aside>
    </div>
  );
}
