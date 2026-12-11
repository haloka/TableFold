import { useEffect, useRef, useState } from 'react';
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

export function ConfirmWrite({ req, onClose }: ConfirmWriteProps) {
  const { t } = useI18n();
  const [typed, setTyped] = useState('');
  const inputRef = useRef<HTMLInputElement | null>(null);
  const ok = typed.trim() === req.conn.name;

  useEffect(() => inputRef.current?.focus(), []);

  const allHaveWhere = req.statements.every((s) => /\bWHERE\b/i.test(s) || !/^\s*(UPDATE|DELETE)\b/i.test(s));
  const hasDeletes = req.statements.some((s) => /^\s*DELETE\b/i.test(s));

  return (
    <div className="scrim" onMouseDown={(e) => e.target === e.currentTarget && onClose()}>
      <div
        className="dialog confirm"
        role="alertdialog"
        aria-labelledby="confirm-title"
        onKeyDown={(e) => {
          if (e.key === 'Escape') onClose();
        }}
      >
        <div className="confirm-head">
          <Icon name="warning" size={17} />
          <h2 id="confirm-title">{req.title}</h2>
        </div>
        <div className="confirm-body">
          <dl className="kv">
            <dt>{t('modals.cwConnLabel')}</dt>
            <dd className={`env-${req.conn.env}`}>
              <span className="env-tag">{req.conn.env}</span> <code>{req.conn.name} · {req.db}</code>
            </dd>
            <dt>{t('modals.cwStmtLabel')}</dt>
            <dd>
              {t('modals.cwStmtCount', { count: req.statements.length })}
              {req.skipped > 0 ? t('modals.cwSkippedSuffix', { skipped: req.skipped }) : ''}
            </dd>
            <dt>{t('modals.cwLocateLabel')}</dt>
            <dd>{req.locate}</dd>
            <dt>{t('modals.cwTxLabel')}</dt>
            <dd>{t('modals.cwTxDesc')}</dd>
          </dl>
          <pre>{req.statements.join('\n\n')}</pre>
          <div className="checklist">
            <span className={allHaveWhere ? 'ok' : 'warn'}>
              <Icon name={allHaveWhere ? 'check' : 'warning'} size={14} />
              {allHaveWhere ? t('modals.cwAllHaveWhere') : t('modals.cwMissingWhere')}
            </span>
            {hasDeletes && (
              <span className="warn">
                <Icon name="warning" size={14} />
                {t('modals.cwDeleteAuditWarning')}
              </span>
            )}
            {req.skipped > 0 && (
              <span className="warn">
                <Icon name="warning" size={14} />
                {t('modals.cwSkippedWarning', { skipped: req.skipped })}
              </span>
            )}
          </div>
          <label style={{ display: 'flex', flexDirection: 'column', gap: 6, fontSize: 12.5 }}>
            <span>
              {t('modals.cwTypeConfirmPre')}
              <code style={{ color: 'var(--danger)' }}>{req.conn.name}</code>
              {t('modals.cwTypeConfirmPost')}
            </span>
            <input
              ref={inputRef}
              className="field mono"
              style={{ height: 32 }}
              value={typed}
              placeholder={req.conn.name}
              onChange={(e) => setTyped(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === 'Enter' && ok) {
                  onClose();
                  req.onConfirm();
                }
              }}
            />
          </label>
          <div className="confirm-actions">
            <button className="btn ghost" onClick={onClose}>
              {t('modals.cwCancel')}
            </button>
            <button
              className="btn danger"
              disabled={!ok}
              onClick={() => {
                onClose();
                req.onConfirm();
              }}
            >
              {t('modals.cwConfirmBtn')}
            </button>
          </div>
        </div>
      </div>
    </div>
  );
}
