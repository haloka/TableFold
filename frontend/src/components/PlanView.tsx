import { useState } from 'react';
import { Icon } from './Icon';
import { useI18n } from '../i18n';
import type { Dialect } from '../api/client';
import type { PlanNode, PlanResult } from '../types';

interface PlanViewProps {
  plan: PlanResult | undefined;
  dialect?: Dialect;
  onMode: (mode: 'estimate' | 'analyze') => void;
  onCopy: (text: string, what: string) => void;
  onOpenSql: (sql: string, title: string) => void;
  onCapacity: () => void;
}

function flatten(node: PlanNode, depth = 0, out: { node: PlanNode; depth: number }[] = []) {
  out.push({ node, depth });
  for (const c of node.children ?? []) flatten(c, depth + 1, out);
  return out;
}

export function PlanView({ plan, dialect, onMode, onCopy, onOpenSql, onCapacity }: PlanViewProps) {
  const { locale, t } = useI18n();
  const [showRaw, setShowRaw] = useState(false);
  const isRedis = dialect === 'redis';

  if (!plan) {
    return (
      <div className="empty-state">
        <Icon name="plan" size={22} />
        <div className="big">{isRedis ? t('plan.redisEmptyTitle') : t('plan.emptyTitle')}</div>
        <div>
          {isRedis ? t('plan.redisEmptyDescPre') : t('plan.emptyDescPre')}
          <kbd>Ctrl+L</kbd>
          {isRedis ? t('plan.redisEmptyDescPost') : t('plan.emptyDescPost')}
        </div>
        <div style={{ display: 'flex', gap: 8 }}>
          <button className="btn" onClick={() => onMode('estimate')}>
            {isRedis ? t('plan.redisBtnAnalyze') : t('plan.btnEstimate')}
          </button>
          {!isRedis && (
            <button className="btn" onClick={() => onMode('analyze')}>
              {t('plan.btnAnalyze')}
            </button>
          )}
        </div>
      </div>
    );
  }

  const nodes = flatten(plan.root);
  const total = nodes.reduce((s, n) => s + (n.node.selfMs ?? 0), 0) || 1;
  const maxReadBlocks = nodes.reduce((m, n) => Math.max(m, n.node.sharedReadBlocks ?? 0), 0);
  const hasAnyBuffers = nodes.some(
    ({ node }) =>
      node.sharedHitBlocks !== undefined ||
      node.sharedReadBlocks !== undefined ||
      node.tempWrittenBlocks !== undefined ||
      node.heapFetches !== undefined
  );
  const analyze = plan.mode === 'analyze';
  const viewingRaw = showRaw && Boolean(plan.rawText);

  return (
    <div className="plan">
      <div className="plan-tree">
        <div className="plan-meta">
          <strong>{plan.stmtLabel}</strong>
          <span>
            {isRedis ? t('plan.redisTargetDb') : t('plan.repShard')} <code>{plan.shard}</code>
            {plan.shardMs !== null && ` · ${plan.shardMs} ms`}
          </span>
          {!isRedis && plan.fanout > 1 && <span>{t('plan.fanoutShards', { count: plan.fanout.toLocaleString(locale) })}</span>}
          {plan.totalMs !== null && <span>{t('plan.totalTimeEst', { ms: plan.totalMs })}</span>}
          {!isRedis && (
            <span style={{ marginLeft: 'auto', display: 'inline-flex', gap: 6 }}>
              {plan.rawText && (
                <button
                  className={`btn sm ${viewingRaw ? 'route' : ''}`}
                  aria-pressed={viewingRaw}
                  onClick={() => setShowRaw((v) => !v)}
                >
                  {t('plan.btnRaw')}
                </button>
              )}
              {viewingRaw && plan.rawText && (
                <button className="btn sm" onClick={() => onCopy(plan.rawText!, t('plan.copiedRawToast'))}>
                  {t('plan.copyRawBtn')}
                </button>
              )}
              <button className={`btn sm ${!analyze ? 'route' : ''}`} aria-pressed={!analyze} onClick={() => onMode('estimate')}>
                {t('plan.btnEstimate')}
              </button>
              <button className={`btn sm ${analyze ? 'route' : ''}`} aria-pressed={analyze} onClick={() => onMode('analyze')}>
                {t('plan.btnAnalyze')}
              </button>
            </span>
          )}
        </div>
        {viewingRaw ? (
          <pre className="plan-raw">{plan.rawText}</pre>
        ) : (
          nodes.map(({ node, depth }, i) => {
            const pct = node.selfMs !== null ? Math.round((node.selfMs / total) * 100) : null;
            const readBlks = node.sharedReadBlocks ?? 0;
            const hitBlks = node.sharedHitBlocks ?? 0;
            const tempW = node.tempWrittenBlocks ?? 0;
            const hasNodeBuf =
              node.sharedHitBlocks !== undefined ||
              node.sharedReadBlocks !== undefined ||
              node.tempWrittenBlocks !== undefined ||
              node.heapFetches !== undefined;
            const ioHeatPct = maxReadBlocks > 0 && readBlks > 0 ? Math.max(4, Math.round((readBlks / maxReadBlocks) * 100)) : 0;

            const card = (
              <div className={`plan-card ${node.hot ? 'hot' : ''} ${node.misestimate ? 'skewed' : ''}`}>
                <div className="head">
                  <b>{node.op}</b>
                  <code>{node.detail}</code>
                  {node.tag && <span className={`tag ${node.hot || node.tagKind === 'heap_fetch' ? 'warn' : ''}`}>{node.tag}</span>}
                  {node.sortSpaceType === 'Disk' && (
                    <span className="tag warn">
                      {t('plan.diskSortTag')} {node.sortSpaceKb ? `${Math.round(node.sortSpaceKb / 1024)} MB` : ''}
                    </span>
                  )}
                  <span className="time">
                    {node.selfMs !== null
                      ? `${node.selfMs} ms · ${pct}%`
                      : isRedis
                        ? (node.tag ?? '')
                        : t('plan.estRowsLabel', { rows: (node.estRows ?? 0).toLocaleString(locale) })}
                  </span>
                </div>
                {pct !== null && (
                  <div className="plan-bar">
                    <div style={{ width: `${Math.max(1, pct)}%` }} />
                  </div>
                )}
                {(!isRedis || node.rows !== null || Boolean(node.misestimate) || hasNodeBuf) && (
                  <div className="stats">
                    {node.rows !== null
                      ? isRedis
                        ? t('plan.actualRowsPrefix', { rows: node.rows.toLocaleString(locale) }).replace(/\s*·\s*$/, '')
                        : t('plan.actualRowsPrefix', { rows: node.rows.toLocaleString(locale) })
                      : ''}
                    {!isRedis && t('plan.estRowsLabel', { rows: (node.estRows ?? 0).toLocaleString(locale) })}
                    {node.misestimate ? <span className="bad">{t('plan.misestimateBadge', { factor: node.misestimate })}</span> : null}
                    {hasNodeBuf && (
                      <span className="mono" style={{ marginLeft: 8, fontSize: 11, color: 'var(--text-2)' }}>
                        · BUFFERS(self): hit={hitBlks.toLocaleString(locale)} read={readBlks.toLocaleString(locale)}
                        {tempW > 0 ? <span style={{ color: 'var(--warn)', fontWeight: 600 }}> temp_w={tempW.toLocaleString(locale)}</span> : ''}
                        {node.heapFetches !== undefined && ` · heap_fetches=${node.heapFetches.toLocaleString(locale)}`}
                      </span>
                    )}
                    {node.workersPlanned ? t('plan.workersLabel', { launched: node.workersLaunched ?? 0, planned: node.workersPlanned }) : ''}
                  </div>
                )}
                {analyze && hasNodeBuf && maxReadBlocks > 0 && (
                  <div style={{ marginTop: 4, display: 'flex', alignItems: 'center', gap: 6, fontSize: 10.5 }} title={t('plan.diskReadHeatTitle')}>
                    <span className="muted">{t('plan.diskReadHeatLabel')}</span>
                    <div style={{ flex: 1, height: 4, background: 'var(--border)', borderRadius: 3, overflow: 'hidden' }}>
                      <div style={{ width: `${ioHeatPct}%`, height: '100%', background: ioHeatPct >= 70 ? 'var(--danger)' : 'var(--warn-solid)' }} />
                    </div>
                  </div>
                )}
              </div>
            );
            return i === 0 ? (
              <div key={i}>{card}</div>
            ) : (
              <div key={i} className="plan-node" style={{ paddingLeft: (depth - 1) * 22 }}>
                <div className="connector" aria-hidden="true" />
                {card}
              </div>
            );
          })
        )}
        <div className="muted" style={{ fontSize: 12 }}>
          {isRedis
            ? t('plan.redisNote')
            : (
              <>
                {analyze
                  ? hasAnyBuffers
                    ? t('plan.legendAnalyzeBuffers')
                    : t('plan.legendAnalyze')
                  : t('plan.legendEstimate')}
                {t('plan.legendEngineNote')}
              </>
            )}
        </div>
      </div>
      <aside className="plan-diag" aria-label={t('plan.diagSidebarAria')}>
        <div style={{ fontSize: 12, fontWeight: 600, color: 'var(--text-2)' }}>{t('plan.diagSidebarTitle')}</div>
        {(plan.diagnostics ?? []).map((d, i) => (
          <div key={i} className="diag">
            <div className="t">
              <Icon name={d.level === 'warn' ? 'warning' : 'layers'} size={15} style={{ color: d.level === 'warn' ? 'var(--warn-solid)' : 'var(--accent-text)' }} />
              {d.title}
            </div>
            <div className="d">{d.detail}</div>
            {d.sql && <pre>{d.sql}</pre>}
            <div style={{ display: 'flex', flexWrap: 'wrap', gap: 6, marginTop: d.sql ? 0 : 6 }}>
              {d.sql && (
                <button className="btn sm" onClick={() => onCopy(d.sql!, t('plan.copiedSqlToast'))}>
                  {t('plan.copySqlBtn')}
                </button>
              )}
              {d.sql && d.fanoutTables && (
                <button
                  className="btn sm"
                  onClick={() =>
                    onOpenSql(
                      d.fanoutTables!.map((tbl) => d.sql!.replace(plan.shard, tbl)).join('\n\n') + '\n',
                      t('plan.fanoutIndexTabTitle', { count: d.fanoutTables!.length })
                    )
                  }
                >
                  {t('plan.genFanoutIndexes', { count: d.fanoutTables.length })}
                </button>
              )}
              {!d.sql && plan.fanout > 1 && d.code === 'fanout_skew' && (
                <button className="btn sm" onClick={onCapacity}>
                  {t('plan.viewCapacitySkew')}
                </button>
              )}
            </div>
          </div>
        ))}
      </aside>
    </div>
  );
}
