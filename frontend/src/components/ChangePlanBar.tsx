import { useState } from 'react';
import { Icon } from './Icon';
import { applyPlanBackend, waitForJob } from '../api/client';
import { useI18n, type I18nKey } from '../i18n';
import type { ChangePlan, Job } from '../types';

interface ChangePlanBarProps {
  plan: ChangePlan;
  connName: string;
  readOnly: boolean;
  demoMode: boolean;
  onOpenInEditor: (sql: string, title: string) => void;
  onJobTrack?: (job: Job) => void;
  onApplied?: (job: Job) => void;
  onClear?: () => void;
}

const RISK_KEY: Record<ChangePlan['risk'], I18nKey> = {
  read: 'query.cpRiskRead',
  low: 'query.cpRiskLow',
  high: 'query.cpRiskHigh',
  destructive: 'query.cpRiskDestructive',
};

const LOCK_KEY: Record<string, I18nKey> = {
  none: 'query.cpLockNone',
  metadata: 'query.cpLockMetadata',
  exclusive_table: 'query.cpLockExclusiveTable',
  exclusive_db: 'query.cpLockExclusiveDb',
};

export function ChangePlanBar({ plan, connName, readOnly, demoMode, onOpenInEditor, onJobTrack, onApplied, onClear }: ChangePlanBarProps) {
  const { t } = useI18n();
  const [expanded, setExpanded] = useState(false);
  const [confirmOpen, setConfirmOpen] = useState(false);
  const [confirmInput, setConfirmInput] = useState('');
  const [running, setRunning] = useState(false);
  const [err, setErr] = useState<string | null>(null);

  const needsTextInput = plan.confirmMode === 'conn_name' || plan.confirmMode === 'object_name' || plan.confirmMode === 'conn_and_object';
  const expectedConfirm =
    plan.confirmMode === 'conn_name'
      ? connName
      : plan.confirmMode === 'object_name'
        ? plan.targetObject ?? ''
        : plan.confirmMode === 'conn_and_object'
          ? `${connName}/${plan.targetObject ?? ''}`
          : '';

  const runPlan = async () => {
    setErr(null);
    setRunning(true);
    try {
      if (demoMode) {
        const fakeJob: Job = {
          id: `demo-job-${Date.now()}`,
          kind: 'apply_plan',
          title: plan.title,
          connId: plan.connId,
          state: 'done',
          progress: 1,
          done: plan.steps.length,
          total: plan.steps.length,
          logs: [t('query.cpDemoLog', { title: plan.title })],
          startedAt: Date.now() - 120,
          finishedAt: Date.now(),
        };
        onJobTrack?.(fakeJob);
        onApplied?.(fakeJob);
        setConfirmOpen(false);
        return;
      }
      const initial = await applyPlanBackend(plan.id, confirmInput);
      onJobTrack?.(initial);
      const done = await waitForJob(initial, onJobTrack);
      if (done.state === 'failed') {
        setErr(done.error || t('query.cpExecFailed'));
      } else {
        setConfirmOpen(false);
        onApplied?.(done);
      }
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
    } finally {
      setRunning(false);
    }
  };

  return (
    <div className="change-plan-bar" role="region" aria-label={t('query.cpBarAria')}>
      <div className="change-plan-head">
        <span className={`risk-badge risk-${plan.risk}`}>{t(RISK_KEY[plan.risk])}</span>
        <b style={{ fontSize: 12.5 }}>{plan.title}</b>
        <span className="muted" style={{ fontSize: 11.5 }}>
          {t('query.cpStepsCount', { count: plan.steps.length })}
          {plan.estimatedBytes ? t('query.cpTempSize', { kb: (plan.estimatedBytes / 1024).toFixed(1) }) : ''}
        </span>
        <div style={{ marginLeft: 'auto', display: 'flex', gap: 6, alignItems: 'center' }}>
          <button className="btn sm" onClick={() => setExpanded((v) => !v)}>
            {expanded ? t('query.cpHideDetail') : t('query.cpShowDetail', { count: plan.steps.length })}
          </button>
          <button className="btn sm" onClick={() => onOpenInEditor(plan.combinedScript + '\n', plan.title)}>
            {t('query.cpSendToEditor')}
          </button>
          {readOnly ? (
            <span className="ro-note">
              <Icon name="lock" size={12} />
              {t('query.cpReadOnlyNote')}
            </span>
          ) : (
            <button
              className="btn sm primary"
              disabled={running}
              onClick={() => {
                if (needsTextInput || plan.confirmMode === 'click') {
                  setConfirmInput('');
                  setErr(null);
                  setConfirmOpen(true);
                } else {
                  void runPlan();
                }
              }}
            >
              {running ? t('query.cpExecuting') : t('query.cpConfirmAndRun')}
            </button>
          )}
          {onClear && (
            <button className="icon-btn sm" onClick={onClear} title={t('query.cpCloseBarTitle')}>
              <Icon name="x" size={13} />
            </button>
          )}
        </div>
      </div>

      {plan.warnings && plan.warnings.length > 0 && (
        <div className="change-plan-warnings">
          {plan.warnings.map((w, i) => (
            <div key={i} className="notice" style={{ padding: '4px 8px', fontSize: 11.5 }}>
              <Icon name="warning" size={13} />
              <span>{w}</span>
            </div>
          ))}
        </div>
      )}

      {err && (
        <div className="notice error" style={{ marginTop: 6, padding: '6px 10px', fontSize: 12 }}>
          <Icon name="error" size={13} />
          <span>{err}</span>
        </div>
      )}

      {expanded && (
        <div className="change-plan-detail">
          {plan.prechecks && plan.prechecks.length > 0 && (
            <div className="muted" style={{ fontSize: 11.5, marginBottom: 6 }}>
              {t('query.cpPrechecks', { items: plan.prechecks.join(' · ') })}
            </div>
          )}
          <div className="plan-steps-list">
            {plan.steps.map((st) => (
              <div key={st.index} className="plan-step-row">
                <span className="mono muted" style={{ width: 28 }}>#{st.index}</span>
                <span className={`lock-badge lock-${st.lock}`}>{LOCK_KEY[st.lock] ? t(LOCK_KEY[st.lock]) : st.lock}</span>
                <span style={{ flex: 1 }}>{st.title}</span>
                {st.outsideTx && <span className="muted" style={{ fontSize: 11 }}>{t('query.cpOutsideTx')}</span>}
              </div>
            ))}
          </div>
          <pre className="pending-sql mono" style={{ maxHeight: 220, marginTop: 8 }}>{plan.combinedScript}</pre>
        </div>
      )}

      {confirmOpen && (
        <div className="scrim" onMouseDown={(e) => e.target === e.currentTarget && setConfirmOpen(false)}>
          <div className="dialog" style={{ maxWidth: 460 }} role="dialog" aria-label={t('query.cpConfirmDialogAria')}>
            <div className="modal-head">
              <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
                <Icon name="shield" size={16} style={{ color: 'var(--warn)' }} />
                <h2>{t('query.cpConfirmTitle', { title: plan.title })}</h2>
              </div>
              <button className="icon-btn" onClick={() => setConfirmOpen(false)}>
                <Icon name="x" size={15} />
              </button>
            </div>
            <div style={{ padding: 16, display: 'flex', flexDirection: 'column', gap: 10 }}>
              <div style={{ fontSize: 12.5 }}>
                {t('query.cpConfirmEnvRisk', { env: plan.env })}
                <span className={`risk-badge risk-${plan.risk}`}>{t(RISK_KEY[plan.risk])}</span>
              </div>
              {needsTextInput && (
                <label style={{ fontSize: 12.5 }}>
                  {t('query.cpConfirmTypePrompt', { target: expectedConfirm })}
                  <input
                    className="field mono"
                    autoFocus
                    value={confirmInput}
                    placeholder={expectedConfirm}
                    onChange={(e) => setConfirmInput(e.target.value)}
                  />
                </label>
              )}
              {err && (
                <div className="notice error">
                  <Icon name="error" size={13} />
                  {err}
                </div>
              )}
              <div style={{ display: 'flex', justifyContent: 'flex-end', gap: 8, marginTop: 6 }}>
                <button className="btn ghost" onClick={() => setConfirmOpen(false)}>
                  {t('query.cpCancel')}
                </button>
                <button
                  className="btn primary"
                  disabled={running || (needsTextInput && confirmInput.trim() !== expectedConfirm)}
                  onClick={() => void runPlan()}
                >
                  {running ? t('query.cpExecuting') : t('query.cpExecuteNow')}
                </button>
              </div>
            </div>
          </div>
        </div>
      )}
    </div>
  );
}
