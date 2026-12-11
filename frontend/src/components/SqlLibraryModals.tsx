import { useEffect, useRef, useState } from 'react';
import type { Dialect } from '../api/client';
import type { ConnectionInfo } from '../demo/catalog';
import { useI18n } from '../i18n';
import { tokenizeRedisArgs } from '../lib/sql';
import { Icon } from './Icon';

export function suggestQueryTitle(currentTitle: string, sql: string): string {
  const trimmedTitle = currentTitle.trim();
  if (trimmedTitle && !/^(Query \d+|历史查询|History Query)$/i.test(trimmedTitle)) {
    return trimmedTitle.replace(/\.sql$/i, '');
  }
  const lines = sql
    .split(/\r?\n/)
    .map((l) => l.trim())
    .filter(Boolean);
  for (const line of lines) {
    if (line.startsWith('--')) {
      const comment = line.replace(/^--+\s*/, '').trim();
      if (comment && !comment.startsWith('!')) {
        return comment.slice(0, 48);
      }
    } else if (!line.startsWith('/*')) {
      break;
    }
  }
  const clean = sql.replace(/\/\*[\s\S]*?\*\//g, ' ').replace(/--[^\n]*/g, ' ').trim();
  const m = /\b(SELECT|UPDATE|DELETE|INSERT|WITH|SCAN|VIEW|HSCAN|ZREVRANGE|XREVRANGE)\b[\s\S]*?\b(?:FROM|INTO|UPDATE)\s+([@`"\w.]+)/i.exec(clean);
  if (m) {
    return `${m[1].toUpperCase()} ${m[2].replace(/[`"]/g, '')}`.slice(0, 48);
  }
  const mongoM = /\bdb\.(?:getCollection\(\s*["']([^"']+)["']\s*\)|([A-Za-z_]\w*))\s*\.\s*([A-Za-z_]\w*)/.exec(clean);
  if (mongoM) {
    const coll = mongoM[1] || mongoM[2];
    return `${coll}.${mongoM[3]}`.slice(0, 48);
  }
  const firstCodeLine = lines.find((l) => !l.startsWith('#') && !l.startsWith('--') && !l.startsWith('//') && !l.startsWith('/*'));
  if (firstCodeLine) {
    const parts = tokenizeRedisArgs(firstCodeLine);
    const head = (parts[0] ?? '').toUpperCase();
    if (head === 'SCAN') {
      const matchIdx = parts.findIndex((p, idx) => idx > 0 && p.toUpperCase() === 'MATCH');
      const pat = matchIdx >= 0 && parts[matchIdx + 1] ? parts[matchIdx + 1] : '*';
      return `SCAN ${pat}`.slice(0, 48);
    }
    if (['VIEW', 'GET', 'JSON.GET', 'HSCAN', 'HGETALL', 'LRANGE', 'SSCAN', 'SMEMBERS', 'ZSCAN', 'ZRANGE', 'ZREVRANGE', 'XRANGE', 'XREVRANGE'].includes(head) && parts[1]) {
      return parts[1].slice(0, 48);
    }
    if (
      ['SET', 'HSET', 'LPUSH', 'RPUSH', 'SADD', 'ZADD', 'XADD', 'DEL', 'UNLINK', 'EXPIRE', 'PEXPIRE', 'PERSIST', 'RENAMENX', 'INFO', 'SLOWLOG', 'TTL', 'PTTL', 'TYPE', 'MEMORY', 'OBJECT'].includes(head) &&
      parts[1]
    ) {
      return `${head} ${parts[1]}`.slice(0, 48);
    }
  }
  return trimmedTitle || 'Query';
}

export interface SaveQueryModalInitial {
  id?: string;
  title: string;
  description?: string;
  pinned?: boolean;
  bindConn?: boolean;
  sql: string;
}

interface SaveQueryModalProps {
  initial: SaveQueryModalInitial;
  conn: ConnectionInfo;
  db: string;
  saving?: boolean;
  onSave: (data: { id?: string; title: string; description: string; pinned: boolean; bindConn: boolean; sql: string }) => Promise<void> | void;
  onSaveLocalFile: () => void;
  onClose: () => void;
}

export function SaveQueryModal({ initial, conn, db, saving, onSave, onSaveLocalFile, onClose }: SaveQueryModalProps) {
  const { t } = useI18n();
  const [title, setTitle] = useState(() => suggestQueryTitle(initial.title, initial.sql));
  const [description, setDescription] = useState(initial.description ?? '');
  const [pinned, setPinned] = useState(Boolean(initial.pinned));
  const [bindConn, setBindConn] = useState(initial.bindConn ?? true);
  const titleRef = useRef<HTMLInputElement | null>(null);

  useEffect(() => {
    titleRef.current?.focus();
    titleRef.current?.select();
  }, []);

  const canSave = Boolean(title.trim()) && !saving;

  const submit = () => {
    if (!canSave) return;
    void onSave({
      id: initial.id,
      title: title.trim(),
      description: description.trim(),
      pinned,
      bindConn,
      sql: initial.sql,
    });
  };

  return (
    <div className="scrim" onMouseDown={(e) => e.target === e.currentTarget && !saving && onClose()}>
      <div
        className="dialog confirm"
        role="dialog"
        aria-modal="true"
        aria-labelledby="sq-modal-title"
        onKeyDown={(e) => {
          if (e.key === 'Escape' && !saving) {
            e.stopPropagation();
            onClose();
          }
        }}
      >
        <div className="modal-head">
          <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
            <Icon name="save" size={16} style={{ color: 'var(--accent-text)' }} />
            <h2 id="sq-modal-title">{initial.id ? t('modals.sqModalEditTitle') : t('modals.sqModalNewTitle')}</h2>
          </div>
          <button type="button" className="icon-btn" onClick={onClose} disabled={saving} aria-label={t('modals.connCloseAria')}>
            <Icon name="x" size={16} />
          </button>
        </div>

        <div className="confirm-body">
          <div className="form-grid-2">
            <label className="full">
              {t('modals.sqTitleLabel')}
              <input
                ref={titleRef}
                className="field"
                value={title}
                placeholder={t('modals.sqTitlePlaceholder')}
                onChange={(e) => setTitle(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === 'Enter') {
                    e.preventDefault();
                    submit();
                  }
                }}
              />
            </label>
            <label className="full">
              {t('modals.sqScopeLabel')}
              <select className="select" value={bindConn ? 'bound' : 'global'} onChange={(e) => setBindConn(e.target.value === 'bound')}>
                <option value="bound">{t('modals.sqScopeBound', { conn: conn.name, db: db || '-' })}</option>
                <option value="global">{t('modals.sqScopeGlobal', { dialect: conn.dialect.toUpperCase() })}</option>
              </select>
            </label>
            <label className="full">
              {t('modals.sqDescLabel')}
              <input
                className="field"
                value={description}
                placeholder={t('modals.sqDescPlaceholder')}
                onChange={(e) => setDescription(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === 'Enter') {
                    e.preventDefault();
                    submit();
                  }
                }}
              />
            </label>
          </div>

          <label className="check-row">
            <input type="checkbox" checked={pinned} onChange={(e) => setPinned(e.target.checked)} />
            <span>{t('modals.sqPinLabel')}</span>
          </label>

          {initial.sql.trim() && <pre className="confirm-preview">{initial.sql.trim().slice(0, 400)}</pre>}

          <div className="confirm-actions" style={{ justifyContent: 'space-between' }}>
            <button
              type="button"
              className="btn ghost"
              disabled={saving}
              onClick={() => {
                onClose();
                onSaveLocalFile();
              }}
            >
              <Icon name="file" size={14} />
              {t('modals.sqSaveDiskBtn')}
            </button>
            <span style={{ display: 'inline-flex', alignItems: 'center', gap: 8 }}>
              <button type="button" className="btn ghost" onClick={onClose} disabled={saving}>
                {t('app.btnCancel')}
              </button>
              <button type="button" className="btn primary" disabled={!canSave} onClick={submit}>
                {saving ? t('modals.sqSavingBtn') : t('modals.sqSaveBtn')}
              </button>
            </span>
          </div>
        </div>
      </div>
    </div>
  );
}

export interface SnippetModalInitial {
  id?: string;
  title: string;
  description?: string;
  dialect?: string;
  tags?: string;
  body: string;
  isBuiltinOverride?: boolean;
}

interface SnippetModalProps {
  initial: SnippetModalInitial;
  editorSampleSql?: string;
  saving?: boolean;
  onSave: (data: { id?: string; title: string; description: string; dialect: string; tags: string; body: string }) => Promise<void> | void;
  onClose: () => void;
}

const SNIPPET_DIALECTS: { value: '' | Dialect; label?: string }[] = [
  { value: '' },
  { value: 'mysql', label: 'MySQL / MariaDB' },
  { value: 'postgres', label: 'PostgreSQL' },
  { value: 'sqlite', label: 'SQLite' },
  { value: 'mongodb', label: 'MongoDB' },
  { value: 'redis', label: 'Redis / Valkey' },
];

export function SnippetModal({ initial, editorSampleSql, saving, onSave, onClose }: SnippetModalProps) {
  const { t } = useI18n();
  const [title, setTitle] = useState(initial.title);
  const [description, setDescription] = useState(initial.description ?? '');
  const [dialect, setDialect] = useState(initial.dialect ?? '');
  const [tags, setTags] = useState(initial.tags ?? '');
  const [body, setBody] = useState(initial.body);
  const titleRef = useRef<HTMLInputElement | null>(null);

  useEffect(() => {
    titleRef.current?.focus();
  }, []);

  const canSave = Boolean(title.trim() && body.trim()) && !saving;

  return (
    <div className="scrim" onMouseDown={(e) => e.target === e.currentTarget && !saving && onClose()}>
      <div
        className="dialog confirm"
        style={{ width: 'min(620px, 94vw)' }}
        role="dialog"
        aria-modal="true"
        aria-labelledby="sn-modal-title"
        onKeyDown={(e) => {
          if (e.key === 'Escape' && !saving) {
            e.stopPropagation();
            onClose();
          }
        }}
      >
        <div className="modal-head">
          <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
            <Icon name="braces" size={16} style={{ color: 'var(--accent-text)' }} />
            <h2 id="sn-modal-title">{initial.id ? t('modals.snModalEditTitle') : t('modals.snModalNewTitle')}</h2>
          </div>
          <button type="button" className="icon-btn" onClick={onClose} disabled={saving} aria-label={t('modals.connCloseAria')}>
            <Icon name="x" size={16} />
          </button>
        </div>

        <div className="confirm-body">
          {initial.isBuiltinOverride && (
            <div className="notice">
              <Icon name="warning" size={14} />
              <span>{t('modals.snBuiltinNotice')}</span>
            </div>
          )}

          <div className="form-grid-2">
            <label>
              {t('modals.snTitleLabel')}
              <input
                ref={titleRef}
                className="field"
                value={title}
                placeholder={t('modals.snTitlePlaceholder')}
                onChange={(e) => setTitle(e.target.value)}
              />
            </label>
            <label>
              {t('modals.snDialectLabel')}
              <select className="select" value={dialect} onChange={(e) => setDialect(e.target.value)}>
                {SNIPPET_DIALECTS.map((d) => (
                  <option key={d.value || 'all'} value={d.value}>
                    {d.label ?? t('modals.snDialectUniversal')}
                  </option>
                ))}
              </select>
            </label>
            <label>
              {t('modals.snDescLabel')}
              <input
                className="field"
                value={description}
                placeholder={t('modals.snDescPlaceholder')}
                onChange={(e) => setDescription(e.target.value)}
              />
            </label>
            <label>
              {t('modals.snTagsLabel')}
              <input
                className="field"
                value={tags}
                placeholder={t('modals.snTagsPlaceholder')}
                onChange={(e) => setTags(e.target.value)}
              />
            </label>
          </div>

          <label style={{ display: 'flex', flexDirection: 'column', gap: 6, fontSize: 12, color: 'var(--muted)' }}>
            <span style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between' }}>
              <span>{t('modals.snBodyLabel')}</span>
              {editorSampleSql?.trim() && (
                <button
                  type="button"
                  className="btn sm ghost"
                  onClick={() => setBody(editorSampleSql)}
                >
                  {t('modals.snFillFromEditorBtn')}
                </button>
              )}
            </span>
            <textarea
              className="field mono"
              rows={8}
              style={{ height: 'auto', padding: '8px 10px', lineHeight: 1.45, resize: 'vertical' }}
              value={body}
              onChange={(e) => setBody(e.target.value)}
            />
          </label>

          <div className="confirm-actions">
            <button type="button" className="btn ghost" onClick={onClose} disabled={saving}>
              {t('app.btnCancel')}
            </button>
            <button
              type="button"
              className="btn primary"
              disabled={!canSave}
              onClick={() =>
                void onSave({
                  id: initial.id,
                  title: title.trim(),
                  description: description.trim(),
                  dialect,
                  tags: tags.trim(),
                  body,
                })
              }
            >
              {saving ? t('modals.snSavingBtn') : t('modals.snSaveBtn')}
            </button>
          </div>
        </div>
      </div>
    </div>
  );
}
