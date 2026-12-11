import { useEffect, useState } from 'react';
import { Icon } from './Icon';
import { cancelJobBackend } from '../api/client';
import { useI18n } from '../i18n';
import type { Job } from '../types';

interface JobCenterProps {
  jobs: Job[];
  demoMode: boolean;
  onRefresh: () => void;
  onCancelLocal?: (id: string) => void;
  onClose: () => void;
}

export function JobCenter({ jobs, demoMode, onRefresh, onCancelLocal, onClose }: JobCenterProps) {
  const { locale, t } = useI18n();
  const [expandedId, setExpandedId] = useState<string | null>(() => jobs[0]?.id ?? null);

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') onClose();
    };
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  }, [onClose]);

  const handleCancel = async (id: string) => {
    if (demoMode) {
      onCancelLocal?.(id);
      return;
    }
    await cancelJobBackend(id).catch(() => {});
    onRefresh();
  };

  const runningCount = jobs.filter((j) => j.state === 'running' || j.state === 'queued').length;

  return (
    <div className="job-popover" role="dialog" aria-label={t('query.jobsDialogAria')}>
      <div className="job-popover-head">
        <div style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
          <Icon name="activity" size={14} style={{ color: 'var(--accent-text)' }} />
          <b>{t('query.jobsTitle')}</b>
          <span className="muted" style={{ fontSize: 11.5 }}>
            {t('query.jobsSummary', { running: runningCount.toLocaleString(locale), total: jobs.length.toLocaleString(locale) })}
          </span>
        </div>
        <div style={{ display: 'flex', gap: 4 }}>
          {!demoMode && (
            <button className="icon-btn sm" onClick={onRefresh} title={t('query.jobsRefreshTitle')}>
              <Icon name="refresh" size={13} />
            </button>
          )}
          <button className="icon-btn sm" onClick={onClose} aria-label={t('query.jobsCloseAria')}>
            <Icon name="x" size={13} />
          </button>
        </div>
      </div>

      <div className="job-list">
        {jobs.length === 0 && (
          <div className="muted" style={{ padding: '20px 14px', textAlign: 'center', fontSize: 12 }}>
            {t('query.jobsEmpty')}
          </div>
        )}
        {jobs.map((j) => {
          const active = j.state === 'running' || j.state === 'queued';
          const open = expandedId === j.id;
          const pct = j.progress >= 0 ? Math.min(100, Math.round(j.progress * 100)) : null;
          const elapsedMs = (j.finishedAt || Date.now()) - j.startedAt;
          return (
            <div key={j.id} className={`job-item state-${j.state}`}>
              <div className="job-item-head" onClick={() => setExpandedId(open ? null : j.id)}>
                {active ? (
                  <span className="spinner" />
                ) : (
                  <Icon
                    name={j.state === 'done' ? 'check' : j.state === 'cancelled' ? 'warning' : 'error'}
                    size={13}
                    style={{ color: j.state === 'done' ? 'var(--ok)' : j.state === 'cancelled' ? 'var(--warn)' : 'var(--danger)' }}
                  />
                )}
                <div style={{ flex: 1, minWidth: 0 }}>
                  <div style={{ fontSize: 12.5, fontWeight: 500, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>
                    {j.title}
                  </div>
                  <div className="muted" style={{ fontSize: 11 }}>
                    {j.kind} · {Math.max(0, elapsedMs)} ms
                    {pct !== null ? ` · ${pct}%` : ''}
                  </div>
                </div>
                {active && (
                  <button
                    className="btn sm"
                    onClick={(e) => {
                      e.stopPropagation();
                      void handleCancel(j.id);
                    }}
                  >
                    {t('query.jobsCancel')}
                  </button>
                )}
              </div>
              {active && (
                <div className="job-progress-track">
                  <div className={`job-progress-fill ${pct === null ? 'indeterminate' : ''}`} style={{ width: pct === null ? '40%' : `${pct}%` }} />
                </div>
              )}
              {j.error && (
                <div style={{ color: 'var(--danger)', fontSize: 11.5, marginTop: 4 }}>{j.error}</div>
              )}
              {open && j.logs && j.logs.length > 0 && (
                <pre className="job-log mono">{j.logs.slice(-40).join('\n')}</pre>
              )}
            </div>
          );
        })}
      </div>
    </div>
  );
}
