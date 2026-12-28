import { useEffect, useMemo, useState } from 'react';
import { Icon } from './Icon';
import { cancelJobBackend } from '../api/client';
import { useI18n } from '../i18n';
import type { HistoryEntry, Job, PendingEdit, ResultSet } from '../types';

export type BottomDockTab = 'changes' | 'jobs' | 'history' | null;

export interface PendingResultSummary {
  rsId: string;
  rsIndex: number;
  title: string;
  sourceTable?: string;
  edits: PendingEdit[];
  deletes: number[];
}

interface BottomDockBarProps {
  activeTab: BottomDockTab;
  onChangeTab: (tab: BottomDockTab) => void;
  pendingSummaries: PendingResultSummary[];
  resultSets: ResultSet[];
  jobs: Job[];
  history: HistoryEntry[];
  demoMode: boolean;
  onLocateResultSet: (rsIndex: number) => void;
  onDiscardResultChanges: (rsId: string) => void;
  onRefreshJobs: () => void;
  onCancelLocalJob: (id: string) => void;
  onInsertHistory: (sql: string) => void;
  onOpenHistory: (entry: HistoryEntry) => void;
  onClearHistory: () => void;
}

export function BottomDockBar({
  activeTab,
  onChangeTab,
  pendingSummaries,
  jobs,
  history,
  demoMode,
  onLocateResultSet,
  onDiscardResultChanges,
  onRefreshJobs,
  onCancelLocalJob,
  onInsertHistory,
  onOpenHistory,
  onClearHistory,
}: BottomDockBarProps) {
  const { locale, t } = useI18n();
  const [expandedJobId, setExpandedJobId] = useState<string | null>(null);
  const [historyFilter, setHistoryFilter] = useState('');

  useEffect(() => {
    if (!activeTab) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape' && document.activeElement?.closest('.bottom-dock-wrap')) {
        onChangeTab(null);
      }
    };
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  }, [activeTab, onChangeTab]);

  const totalEdits = useMemo(() => pendingSummaries.reduce((acc, s) => acc + s.edits.length, 0), [pendingSummaries]);
  const totalDeletes = useMemo(() => pendingSummaries.reduce((acc, s) => acc + s.deletes.length, 0), [pendingSummaries]);
  const totalPending = totalEdits + totalDeletes;

  const runningJobs = useMemo(
    () => jobs.filter((j) => j.state === 'running' || j.state === 'queued').length,
    [jobs]
  );

  const filteredHistory = useMemo(() => {
    const q = historyFilter.trim().toLowerCase();
    if (!q) return history.slice(0, 60);
    return history
      .filter((h) => h.sql.toLowerCase().includes(q) || h.connId.toLowerCase().includes(q))
      .slice(0, 60);
  }, [history, historyFilter]);

  const toggleTab = (tab: Exclude<BottomDockTab, null>) => {
    onChangeTab(activeTab === tab ? null : tab);
  };

  const handleCancelJob = async (id: string) => {
    if (demoMode) {
      onCancelLocalJob(id);
      return;
    }
    await cancelJobBackend(id).catch(() => {});
    onRefreshJobs();
  };

  return (
    <div className="bottom-dock-wrap" aria-label={t('shell.bottomDockAria')}>
      {activeTab && (
        <section className="bottom-dock-drawer">
          {activeTab === 'changes' && (
            <div className="bottom-dock-pane">
              <div className="bottom-dock-pane-head">
                <span className="bottom-dock-pane-title">
                  <Icon name="pencil" size={13} style={{ color: totalPending > 0 ? 'var(--warn)' : 'var(--muted)' }} />
                  {t('shell.bottomTabChanges')}
                </span>
                {totalPending > 0 && (
                  <span className="muted" style={{ fontSize: 12 }}>
                    {t('shell.bottomChangesSummary', {
                      edits: totalEdits.toLocaleString(locale),
                      deletes: totalDeletes.toLocaleString(locale),
                      sets: pendingSummaries.length,
                    })}
                  </span>
                )}
              </div>
              <div className="bottom-dock-scroll">
                {totalPending === 0 ? (
                  <div className="bottom-dock-empty">{t('shell.bottomChangesEmpty')}</div>
                ) : (
                  <div className="bottom-changes-list">
                    {pendingSummaries.map((sum) => (
                      <div key={sum.rsId} className="bottom-change-group">
                        <div className="bottom-change-group-head">
                          <span className="mono" style={{ fontWeight: 600 }}>
                            {sum.sourceTable || sum.title}
                          </span>
                          <span className="muted" style={{ fontSize: 11.5 }}>
                            {sum.edits.length > 0 ? `${sum.edits.length} UPDATE` : ''}
                            {sum.edits.length > 0 && sum.deletes.length > 0 ? ' · ' : ''}
                            {sum.deletes.length > 0 ? `${sum.deletes.length} DELETE` : ''}
                          </span>
                          <div style={{ marginLeft: 'auto', display: 'flex', gap: 6 }}>
                            <button
                              type="button"
                              className="btn sm"
                              onClick={() => onLocateResultSet(sum.rsIndex)}
                            >
                              {t('shell.bottomChangesLocateBtn')}
                            </button>
                            <button
                              type="button"
                              className="btn sm ghost"
                              onClick={() => onDiscardResultChanges(sum.rsId)}
                            >
                              {t('shell.bottomChangesDiscardBtn')}
                            </button>
                          </div>
                        </div>
                        <div className="bottom-change-rows">
                          {sum.edits.slice(0, 20).map((ed, idx) => (
                            <div key={`${ed.rowIndex}:${ed.column}:${idx}`} className="bottom-change-row edit">
                              <span className="tag warn">UPDATE</span>
                              <span className="mono">
                                {t('shell.bottomChangesEditRow', { row: ed.rowIndex + 1, col: ed.column })}
                              </span>
                              <span className="mono muted">{String(ed.oldValue ?? 'NULL')}</span>
                              <span className="muted">→</span>
                              <span className="mono" style={{ color: 'var(--edit)' }}>
                                {String(ed.newValue ?? 'NULL')}
                              </span>
                            </div>
                          ))}
                          {sum.deletes.slice(0, 20).map((rowIdx) => (
                            <div key={`del:${rowIdx}`} className="bottom-change-row del">
                              <span className="tag danger">DELETE</span>
                              <span className="mono">{t('shell.bottomChangesDeleteRow', { row: rowIdx + 1 })}</span>
                            </div>
                          ))}
                        </div>
                      </div>
                    ))}
                  </div>
                )}
              </div>
            </div>
          )}

          {activeTab === 'jobs' && (
            <div className="bottom-dock-pane">
              <div className="bottom-dock-pane-head">
                <span className="bottom-dock-pane-title">
                  <Icon name="activity" size={13} style={{ color: 'var(--accent-text)' }} />
                  {t('query.jobsTitle')}
                </span>
                <span className="muted" style={{ fontSize: 12 }}>
                  {t('query.jobsSummary', {
                    running: runningJobs.toLocaleString(locale),
                    total: jobs.length.toLocaleString(locale),
                  })}
                </span>
                {!demoMode && (
                  <button
                    type="button"
                    className="icon-btn sm"
                    style={{ marginLeft: 'auto' }}
                    onClick={onRefreshJobs}
                    title={t('query.jobsRefreshTitle')}
                  >
                    <Icon name="refresh" size={13} />
                  </button>
                )}
              </div>
              <div className="bottom-dock-scroll">
                {jobs.length === 0 ? (
                  <div className="bottom-dock-empty">{t('query.jobsEmpty')}</div>
                ) : (
                  <div className="bottom-jobs-list">
                    {jobs.map((j) => {
                      const active = j.state === 'running' || j.state === 'queued';
                      const open = expandedJobId === j.id;
                      const pct = j.progress >= 0 ? Math.min(100, Math.round(j.progress * 100)) : null;
                      const elapsedMs = (j.finishedAt || Date.now()) - j.startedAt;
                      return (
                        <div key={j.id} className={`job-item state-${j.state}`}>
                          <div className="job-item-head" onClick={() => setExpandedJobId(open ? null : j.id)}>
                            {active ? (
                              <span className="spinner" />
                            ) : (
                              <Icon
                                name={j.state === 'done' ? 'check' : j.state === 'cancelled' ? 'warning' : 'error'}
                                size={13}
                                style={{
                                  color:
                                    j.state === 'done'
                                      ? 'var(--ok)'
                                      : j.state === 'cancelled'
                                        ? 'var(--warn)'
                                        : 'var(--danger)',
                                }}
                              />
                            )}
                            <div style={{ flex: 1, minWidth: 0 }}>
                              <div style={{ fontSize: 12.5, fontWeight: 500, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>
                                {j.title}
                              </div>
                              <div className="muted" style={{ fontSize: 11.5 }}>
                                {j.kind} · {Math.max(0, elapsedMs)} ms
                                {pct !== null ? ` · ${pct}%` : ''}
                              </div>
                            </div>
                            {active && (
                              <button
                                type="button"
                                className="btn sm"
                                onClick={(e) => {
                                  e.stopPropagation();
                                  void handleCancelJob(j.id);
                                }}
                              >
                                {t('query.jobsCancel')}
                              </button>
                            )}
                          </div>
                          {active && (
                            <div className="job-progress-track">
                              <div
                                className={`job-progress-fill ${pct === null ? 'indeterminate' : ''}`}
                                style={{ width: pct === null ? '40%' : `${pct}%` }}
                              />
                            </div>
                          )}
                          {j.error && <div style={{ color: 'var(--danger)', fontSize: 12, marginTop: 4 }}>{j.error}</div>}
                          {open && j.logs && j.logs.length > 0 && (
                            <pre className="job-log mono">{j.logs.slice(-40).join('\n')}</pre>
                          )}
                        </div>
                      );
                    })}
                  </div>
                )}
              </div>
            </div>
          )}

          {activeTab === 'history' && (
            <div className="bottom-dock-pane">
              <div className="bottom-dock-pane-head">
                <span className="bottom-dock-pane-title">
                  <Icon name="clock" size={13} style={{ color: 'var(--muted)' }} />
                  {t('query.historyTitle')}
                </span>
                <label className="bottom-history-filter">
                  <Icon name="search" size={12} />
                  <input
                    value={historyFilter}
                    onChange={(e) => setHistoryFilter(e.target.value)}
                    placeholder={t('shell.bottomHistoryFilterPlaceholder')}
                    aria-label={t('query.searchHistoryAria')}
                  />
                </label>
                <button
                  type="button"
                  className="btn sm ghost"
                  style={{ marginLeft: 'auto' }}
                  disabled={history.length === 0}
                  onClick={onClearHistory}
                >
                  {t('query.clearHistory')}
                </button>
              </div>
              <div className="bottom-dock-scroll">
                {filteredHistory.length === 0 ? (
                  <div className="bottom-dock-empty">
                    {history.length ? t('query.historyNoMatch') : t('query.historyEmpty')}
                  </div>
                ) : (
                  <div className="bottom-history-rows">
                    {filteredHistory.map((h) => (
                      <button
                        key={h.id}
                        type="button"
                        className="bottom-history-row"
                        title={t('query.historyItemTitle')}
                        onClick={() => onInsertHistory(h.sql)}
                        onDoubleClick={() => onOpenHistory(h)}
                      >
                        <Icon
                          name={h.ok ? 'check' : 'error'}
                          size={12}
                          style={{ color: h.ok ? 'var(--ok)' : 'var(--danger)' }}
                        />
                        <span className="mono muted" style={{ fontSize: 11.5, flex: 'none' }}>
                          {new Date(h.at).toLocaleTimeString(locale, { hour: '2-digit', minute: '2-digit', second: '2-digit' })}
                        </span>
                        <span className="tag" style={{ flex: 'none' }}>
                          {h.connId}
                        </span>
                        <span className="bottom-history-sql mono">{h.sql.replace(/\s+/g, ' ')}</span>
                        <span className="muted mono" style={{ fontSize: 11.5, flex: 'none' }}>
                          {t('query.historyRows', { count: h.rows.toLocaleString(locale) })} · {h.durationMs} ms
                        </span>
                      </button>
                    ))}
                  </div>
                )}
              </div>
            </div>
          )}
        </section>
      )}

      <div className="bottom-dock-bar" role="tablist" aria-label={t('shell.bottomDockAria')}>
        <div className="bottom-dock-tabs">
          <button
            type="button"
            role="tab"
            aria-selected={activeTab === 'changes'}
            className={`bottom-dock-tab${activeTab === 'changes' ? ' active' : ''}`}
            onClick={() => toggleTab('changes')}
          >
            <Icon name="pencil" size={12} />
            <span>{t('shell.bottomTabChanges')}</span>
            {totalPending > 0 && (
              <span className={`bottom-dock-badge${totalDeletes > 0 ? ' danger' : ' warn'}`}>
                {totalPending}
              </span>
            )}
          </button>
          <button
            type="button"
            role="tab"
            aria-selected={activeTab === 'jobs'}
            className={`bottom-dock-tab${activeTab === 'jobs' ? ' active' : ''}`}
            onClick={() => toggleTab('jobs')}
          >
            <Icon name="activity" size={12} />
            <span>{t('shell.bottomTabJobs')}</span>
            {runningJobs > 0 ? (
              <span className="bottom-dock-badge accent">
                {t('shell.bottomJobsRunningBadge', { count: runningJobs })}
              </span>
            ) : jobs.length > 0 ? (
              <span className="bottom-dock-badge">{jobs.length}</span>
            ) : null}
          </button>
          <button
            type="button"
            role="tab"
            aria-selected={activeTab === 'history'}
            className={`bottom-dock-tab${activeTab === 'history' ? ' active' : ''}`}
            onClick={() => toggleTab('history')}
          >
            <Icon name="clock" size={12} />
            <span>{t('shell.bottomTabHistory')}</span>
            {history.length > 0 && <span className="bottom-dock-badge">{history.length}</span>}
          </button>
        </div>

        <div className="bottom-dock-extra">
          {activeTab ? (
            <button
              type="button"
              className="bottom-dock-collapse"
              onClick={() => onChangeTab(null)}
            >
              <Icon name="chevronDown" size={12} />
              <span>{t('shell.bottomDockCollapse')}</span>
            </button>
          ) : (
            <span className="bottom-dock-hint">{t('shell.bottomDockHint')}</span>
          )}
        </div>
      </div>
    </div>
  );
}
