import { useEffect, useMemo, useRef, useState } from 'react';
import { Icon } from './Icon';
import type { ConnectionInfo } from '../demo/catalog';
import { useI18n } from '../i18n';

export interface WriteRequest {
  conn: ConnectionInfo;
  db: string;
  title: string;
  statements: string[];
  /** Short description of how rows are located, e.g. "by primary key id, LIMIT 1". */
  locate: string;
  skipped: number;
  onConfirm: () => void;
}

interface ConfirmWriteProps {
  req: WriteRequest;
  onClose: () => void;
}

function extractTargetTables(statements: string[]): string[] {
  const seen = new Set<string>();
  const re = /\b(?:UPDATE|DELETE\s+FROM|INSERT\s+INTO|REPLACE\s+INTO|ALTER\s+TABLE|DROP\s+TABLE|TRUNCATE\s+(?:TABLE\s+)?)\s+(?:[`"\[]?[\w-]+[`"\]]?\.)?[`"\[]?([@\w.-]+)[`"\]]?/gi;
  for (const sql of statements) {
    let m: RegExpExecArray | null;
    while ((m = re.exec(sql)) !== null) {
      if (m[1]) seen.add(m[1]);
    }
  }
  return Array.from(seen);
}

export function ConfirmWrite({ req, onClose }: ConfirmWriteProps) {
  const { locale, t } = useI18n();
  const [typed, setTyped] = useState('');
  const [copied, setCopied] = useState(false);
  const inputRef = useRef<HTMLInputElement | null>(null);
  const ok = typed.trim() === req.conn.name;

  useEffect(() => {
    inputRef.current?.focus();
  }, []);

  const analysis = useMemo(() => {
    const dmlStatements = req.statements.filter((s) => /^\s*(UPDATE|DELETE)\b/i.test(s));
    const allHaveWhere = dmlStatements.every((s) => /\bWHERE\b/i.test(s));
    const allBounded = dmlStatements.length === 0 || dmlStatements.every((s) => /\bLIMIT\s+\d+/i.test(s));
    const hasDeletes = req.statements.some((s) => /^\s*(DELETE|DROP|TRUNCATE)\b/i.test(s));
    const hasDdl = req.statements.some((s) => /^\s*(ALTER|DROP|CREATE|TRUNCATE|RENAME)\b/i.test(s));
    const targets = extractTargetTables(req.statements);

    const checks: Array<{ ok: boolean; label: string; badge: string }> = [
      {
        ok: allHaveWhere,
        label: t('modals.cwCheckWhereLabel'),
        badge: allHaveWhere ? t('modals.cwCheckWherePass') : t('modals.cwCheckWhereWarn'),
      },
      {
        ok: allBounded,
        label: t('modals.cwCheckBoundLabel'),
        badge: allBounded ? t('modals.cwCheckBoundPass') : t('modals.cwCheckBoundWarn'),
      },
      {
        ok: !hasDeletes && !hasDdl,
        label: t('modals.cwCheckLockLabel'),
        badge: hasDdl
          ? t('modals.cwCheckLockDdl')
          : hasDeletes
            ? t('modals.cwCheckLockDelete')
            : t('modals.cwCheckLockRow'),
      },
      {
        ok: req.skipped === 0,
        label: t('modals.cwCheckTargetLabel'),
        badge:
          targets.length > 0
            ? t('modals.cwCheckTargetCount', { count: targets.length.toLocaleString(locale) })
            : req.locate,
      },
      {
        ok: true,
        label: t('modals.cwCheckTxLabel'),
        badge: t('modals.cwTxDesc'),
      },
    ];

    const passed = checks.filter((c) => c.ok).length;
    const highRisk = hasDeletes || hasDdl || !allHaveWhere;
    return {
      allHaveWhere,
      allBounded,
      hasDeletes,
      hasDdl,
      targets,
      checks,
      passed,
      highRisk,
    };
  }, [req.statements, req.locate, req.skipped, locale, t]);

  const scriptText = useMemo(() => req.statements.join('\n\n'), [req.statements]);

  const copyScript = () => {
    void navigator.clipboard?.writeText(scriptText).then(() => {
      setCopied(true);
      window.setTimeout(() => setCopied(false), 1600);
    });
  };

  return (
    <div className="scrim" onMouseDown={(e) => e.target === e.currentTarget && onClose()}>
      <div
        className={`dialog confirm confirm-v3 env-${req.conn.env}`}
        role="alertdialog"
        aria-modal="true"
        aria-labelledby="confirm-title"
        onKeyDown={(e) => {
          if (e.key === 'Escape') {
            e.preventDefault();
            onClose();
          }
        }}
      >
        <header className="confirm-v3-head">
          <div className="confirm-v3-title-wrap">
            <span className={`confirm-v3-shield ${analysis.highRisk ? 'danger' : 'warn'}`}>
              <Icon name="shield" size={16} />
            </span>
            <div>
              <h2 id="confirm-title">{req.title}</h2>
              <p>{t('modals.cwSubtitle')}</p>
            </div>
          </div>
          <button type="button" className="icon-btn" aria-label={t('common.close')} onClick={onClose}>
            <Icon name="x" size={16} />
          </button>
        </header>

        <div className="confirm-body">
          <div className={`confirm-impact-banner ${analysis.highRisk ? 'danger' : 'warn'}`}>
            <Icon name="warning" size={16} />
            <div className="confirm-impact-text">
              <div className="confirm-impact-title">
                {t('modals.cwImpactHeading', {
                  env: req.conn.env,
                  count: req.statements.length.toLocaleString(locale),
                  lock: analysis.hasDdl
                    ? t('modals.cwCheckLockDdl')
                    : analysis.hasDeletes
                      ? t('modals.cwCheckLockDelete')
                      : t('modals.cwCheckLockRow'),
                })}
              </div>
              <div className="confirm-impact-desc">
                {t('modals.cwImpactDesc', {
                  conn: req.conn.name,
                  db: req.db,
                  locate: req.locate,
                })}
                {analysis.targets.length > 0
                  ? ` · ${t('modals.cwImpactTargets', {
                      tables:
                        analysis.targets.slice(0, 3).join(', ') +
                        (analysis.targets.length > 3 ? ` +${analysis.targets.length - 3}` : ''),
                    })}`
                  : ''}
                {req.skipped > 0 ? req.skipped > 0 && t('modals.cwSkippedSuffix', { skipped: req.skipped }) : ''}
              </div>
            </div>
          </div>

          <div className="confirm-stepper" aria-hidden="true">
            <span className="confirm-step done">
              <b>1</b>
              {t('modals.cwStepPreflight')}
            </span>
            <span className="confirm-step-sep">›</span>
            <span className="confirm-step done">
              <b>2</b>
              {t('modals.cwStepReview')}
            </span>
            <span className="confirm-step-sep">›</span>
            <span className={`confirm-step ${ok ? 'done' : 'active'}`}>
              <b>3</b>
              {t('modals.cwStepSignoff')}
            </span>
          </div>

          <section className="confirm-card">
            <div className="confirm-card-head">
              <span>{t('modals.cwPreflightTitle')}</span>
              <span className={`tag ${analysis.passed === analysis.checks.length ? 'ok' : 'warn'}`}>
                {t('modals.cwPreflightScore', { passed: analysis.passed, total: analysis.checks.length })}
              </span>
            </div>
            <div className="confirm-check-rows">
              {analysis.checks.map((c, idx) => (
                <div key={idx} className="confirm-check-row">
                  <span className="confirm-check-label">
                    <span className="muted mono">{idx + 1}.</span> {c.label}
                  </span>
                  <span className={`tag ${c.ok ? 'ok' : 'warn'}`}>{c.badge}</span>
                </div>
              ))}
              {req.skipped > 0 && (
                <div className="confirm-check-warn">
                  <Icon name="warning" size={13} />
                  <span>{t('modals.cwSkippedWarning', { skipped: req.skipped })}</span>
                </div>
              )}
              {analysis.hasDeletes && (
                <div className="confirm-check-warn">
                  <Icon name="warning" size={13} />
                  <span>{t('modals.cwDeleteAuditWarning')}</span>
                </div>
              )}
            </div>
          </section>

          <section className="confirm-card">
            <div className="confirm-card-head">
              <span>
                {t('modals.cwScriptTitle')} ({t('modals.cwStmtCount', { count: req.statements.length })})
              </span>
              <button type="button" className="btn sm ghost" onClick={copyScript}>
                <Icon name={copied ? 'check' : 'copy'} size={12} />
                {copied ? t('modals.cwCopiedScript') : t('modals.cwCopyScript')}
              </button>
            </div>
            <pre className="confirm-sql-pre">{scriptText}</pre>
          </section>

          <label className="confirm-signoff-box">
            <div className="confirm-signoff-label">
              <span>
                {t('modals.cwTypeConfirmPre')}
                <code style={{ color: 'var(--danger)' }}>{req.conn.name}</code>
                {t('modals.cwTypeConfirmPost')}
              </span>
              {ok && (
                <span className="tag ok">
                  <Icon name="check" size={11} /> {t('modals.cwUnlockedBadge')}
                </span>
              )}
            </div>
            <input
              ref={inputRef}
              className="field mono"
              autoComplete="off"
              spellCheck={false}
              value={typed}
              placeholder={t('modals.cwInputPlaceholder', { conn: req.conn.name })}
              onChange={(e) => setTyped(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === 'Enter' && ok) {
                  onClose();
                  req.onConfirm();
                }
              }}
            />
            <span className="confirm-signoff-hint">{t('modals.cwAntiMisclickHint', { conn: req.conn.name })}</span>
          </label>
        </div>

        <footer className="confirm-v3-foot">
          <div className={`confirm-v3-meta env-${req.conn.env}`}>
            <span className="env-tag">{req.conn.env}</span>
            <span className="muted">{t('modals.cwAuditNote')}</span>
          </div>
          <div className="confirm-actions">
            <button type="button" className="btn ghost" onClick={onClose}>
              {t('modals.cwCancel')}
            </button>
            <button
              type="button"
              className="btn danger"
              disabled={!ok}
              onClick={() => {
                onClose();
                req.onConfirm();
              }}
            >
              <Icon name="shield" size={13} />
              {t('modals.cwConfirmBtn')}
            </button>
          </div>
        </footer>
      </div>
    </div>
  );
}
