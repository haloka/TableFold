import { useState } from 'react';
import { Icon } from './Icon';
import { ConfirmDialog } from './ConfirmDialog';
import {
  type ConnectionProfile,
  type ConnectionSecrets,
  type Dialect,
  type EnvTag,
  type TestConnectionResult,
  deleteConnection,
  saveConnection,
  testConnection,
} from '../api/client';
import { useI18n } from '../i18n';

interface ConnectionModalProps {
  connections: ConnectionProfile[];
  initialEdit?: ConnectionProfile | null;
  onSaved: (saved: ConnectionProfile) => void;
  onDeleted: (id: string) => void;
  onClose: () => void;
}

function emptyProfile(): ConnectionProfile {
  return {
    id: '',
    name: '',
    dialect: 'mysql',
    env: 'DEV',
    host: '127.0.0.1',
    port: 3306,
    user: 'root',
    database: '',
    sslMode: 'preferred',
    readOnly: true,
    credentialRef: '',
    ssh: { enabled: false, host: '', port: 22, user: '', authMethod: 'key', privateKeyPath: '~/.ssh/id_ed25519' },
  };
}

function cloneProfileForEdit(p: ConnectionProfile): ConnectionProfile {
  return {
    ...p,
    ssh: p.ssh ? { ...p.ssh } : { enabled: false, host: '', port: 22, user: '', authMethod: 'key', privateKeyPath: '' },
    sqlite: p.sqlite
      ? { ...p.sqlite, attachments: p.sqlite.attachments ? [...p.sqlite.attachments] : [] }
      : p.dialect === 'sqlite'
        ? { filePath: p.host, mode: p.readOnly ? 'ro' : 'rw', attachments: [] }
        : undefined,
    mongo: p.mongo
      ? { ...p.mongo }
      : p.dialect === 'mongodb'
        ? { authSource: 'admin', readPreference: p.env === 'PROD' && p.readOnly ? 'secondaryPreferred' : 'primary' }
        : undefined,
    redis: p.redis
      ? { ...p.redis, addrs: p.redis.addrs ? [...p.redis.addrs] : undefined, addrMap: p.redis.addrMap ? { ...p.redis.addrMap } : undefined }
      : p.dialect === 'redis'
        ? { mode: 'standalone', db: 0, respProtocol: 3, keySeparators: ':', scanSampleBudget: 10000, readFromReplica: p.env === 'PROD' && p.readOnly }
        : undefined,
  };
}

type ConnTab = 'general' | 'auth' | 'ssh' | 'safety';

export function ConnectionModal({ connections, initialEdit, onSaved, onDeleted, onClose }: ConnectionModalProps) {
  const { locale, t } = useI18n();
  const [selectedId, setSelectedId] = useState<string>(initialEdit?.id ?? '');
  const [form, setForm] = useState<ConnectionProfile>(() => (initialEdit ? cloneProfileForEdit(initialEdit) : emptyProfile()));
  const [secrets, setSecrets] = useState<ConnectionSecrets>({ password: '', sshPassword: '', sshPassphrase: '', sentinelPassword: '' });
  const [connTab, setConnTab] = useState<ConnTab>('general');
  const [testing, setTesting] = useState(false);
  const [saving, setSaving] = useState(false);
  const [confirmDeleteId, setConfirmDeleteId] = useState<string | null>(null);
  const [testRes, setTestRes] = useState<TestConnectionResult | null>(null);
  const [errMsg, setErrMsg] = useState<string | null>(null);

  const pickExisting = (p: ConnectionProfile) => {
    setSelectedId(p.id);
    setForm(cloneProfileForEdit(p));
    setSecrets({ password: '', sshPassword: '', sshPassphrase: '', sentinelPassword: '' });
    setConnTab('general');
    setTestRes(null);
    setErrMsg(null);
  };

  const startNew = () => {
    setSelectedId('');
    setForm(emptyProfile());
    setSecrets({ password: '', sshPassword: '', sshPassphrase: '', sentinelPassword: '' });
    setConnTab('general');
    setTestRes(null);
    setErrMsg(null);
  };

  const setDialect = (dialect: Dialect) => {
    setTestRes(null);
    setErrMsg(null);
    setConnTab('general');
    setForm((f) => {
      if (dialect === 'sqlite') {
        const mode: 'immutable' | 'ro' | 'rw' = f.env === 'PROD' ? 'ro' : f.readOnly ? 'ro' : 'rw';
        return {
          ...f,
          dialect: 'sqlite',
          port: 0,
          database: 'main',
          readOnly: mode !== 'rw',
          sqlite: f.sqlite ?? { filePath: '', mode, attachments: [] },
        };
      }
      if (dialect === 'mongodb') {
        const defaultRp = f.env === 'PROD' && f.readOnly ? 'secondaryPreferred' : f.readOnly ? 'primaryPreferred' : 'primary';
        return {
          ...f,
          dialect: 'mongodb',
          port: f.port === 3306 || f.port === 5432 || f.port === 6379 || f.port === 0 ? 27017 : f.port,
          host: f.host || '127.0.0.1',
          user: f.user === 'root' || f.user === 'postgres' ? '' : f.user,
          database: f.database || 'app',
          mongo: f.mongo ?? { authSource: 'admin', authMechanism: '', readPreference: defaultRp, maxStalenessSeconds: 0 },
        };
      }
      if (dialect === 'redis') {
        return {
          ...f,
          dialect: 'redis',
          port: f.port === 3306 || f.port === 5432 || f.port === 27017 || f.port === 0 ? 6379 : f.port,
          host: f.host || '127.0.0.1',
          user: f.user === 'root' || f.user === 'postgres' ? '' : f.user,
          database: f.database || 'db0',
          redis: f.redis ?? {
            mode: 'standalone',
            db: 0,
            respProtocol: 3,
            keySeparators: ':',
            scanSampleBudget: 10000,
            readFromReplica: f.env === 'PROD' && f.readOnly,
          },
        };
      }
      return {
        ...f,
        dialect,
        port: dialect === 'postgres' ? (f.port === 3306 || f.port === 27017 || f.port === 6379 || f.port === 0 ? 5432 : f.port) : f.port === 5432 || f.port === 27017 || f.port === 6379 || f.port === 0 ? 3306 : f.port,
        user: dialect === 'postgres' && f.user === 'root' ? 'postgres' : dialect === 'mysql' && f.user === 'postgres' ? 'root' : f.user,
        host: f.host || '127.0.0.1',
      };
    });
  };

  const updateMongo = (patch: Partial<NonNullable<ConnectionProfile['mongo']>>) => {
    setForm((f) => {
      const cur = f.mongo ?? { authSource: 'admin', readPreference: f.env === 'PROD' && f.readOnly ? 'secondaryPreferred' : 'primary' };
      const next = { ...cur, ...patch };
      return {
        ...f,
        host: next.uri && !f.host ? next.uri : f.host,
        mongo: next,
      };
    });
  };

  const updateRedis = (patch: Partial<NonNullable<ConnectionProfile['redis']>>) => {
    setForm((f) => {
      const cur = f.redis ?? {
        mode: 'standalone',
        db: 0,
        respProtocol: 3,
        keySeparators: ':',
        scanSampleBudget: 10000,
        readFromReplica: f.env === 'PROD' && f.readOnly,
      };
      const next = { ...cur, ...patch };
      return {
        ...f,
        host: next.uri && !f.host ? next.uri : f.host,
        database: next.mode === 'cluster' ? 'db0' : f.database || `db${next.db ?? 0}`,
        redis: next,
      };
    });
  };

  const updateSqlite = (patch: Partial<NonNullable<ConnectionProfile['sqlite']>>) => {
    setForm((f) => {
      const cur = f.sqlite ?? { filePath: '', mode: f.readOnly ? 'ro' : 'rw', attachments: [] };
      const next = { ...cur, ...patch };
      const ro = next.mode !== 'rw';
      return {
        ...f,
        host: next.filePath || f.host,
        database: 'main',
        readOnly: ro,
        sqlite: next,
      };
    });
  };

  const validateMongoForm = (): string | null => {
    if (form.dialect !== 'mongodb') return null;
    const ms = form.mongo?.maxStalenessSeconds ?? 0;
    if (ms > 0 && ms < 90) {
      return t('modals.connMongoErrStalenessMin');
    }
    const rp = form.mongo?.readPreference ?? 'primary';
    if (ms > 0 && rp === 'primary') {
      return t('modals.connMongoErrStalenessPrimary');
    }
    return null;
  };

  const handleTest = async () => {
    const mErr = validateMongoForm();
    if (mErr) {
      setErrMsg(mErr);
      return;
    }
    setTesting(true);
    setTestRes(null);
    setErrMsg(null);
    try {
      const res = await testConnection(form, secrets);
      setTestRes(res);
      if (res.ok) {
        setForm((f) => {
          const nextDbs = res.databases?.length ? res.databases : f.databases;
          let nextDb = f.database;
          if (f.dialect === 'postgres') {
            const poisonedPublic = nextDb === 'public' && Boolean(nextDbs?.length) && !nextDbs!.includes('public');
            if (!nextDb || poisonedPublic) {
              nextDb = res.effectiveDatabase || nextDbs?.find((d) => d === 'postgres') || nextDbs?.[0] || 'postgres';
            }
          } else {
            nextDb = f.database || nextDbs?.[0] || '';
          }
          return {
            ...f,
            serverVersion: res.serverVersion || f.serverVersion,
            databases: nextDbs,
            database: nextDb,
          };
        });
      }
    } catch (err) {
      setErrMsg(err instanceof Error ? err.message : String(err));
    } finally {
      setTesting(false);
    }
  };

  const handleSave = async () => {
    const mErr = validateMongoForm();
    if (mErr) {
      setErrMsg(mErr);
      return;
    }
    setSaving(true);
    setErrMsg(null);
    try {
      const saved = await saveConnection(form, secrets);
      onSaved(saved);
      onClose();
    } catch (err) {
      setErrMsg(err instanceof Error ? err.message : String(err));
    } finally {
      setSaving(false);
    }
  };

  const handleDelete = (id: string) => {
    setConfirmDeleteId(id);
  };

  const performDelete = async (id: string) => {
    try {
      await deleteConnection(id);
      onDeleted(id);
      if (selectedId === id) startNew();
    } catch (err) {
      setErrMsg(err instanceof Error ? err.message : String(err));
    }
  };

  return (
    <div className="scrim">
      <div className="dialog conn-dialog" role="dialog" aria-label={t('modals.connDialogAria')}>
        <div className="modal-head">
          <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
            <Icon name="database" size={17} style={{ color: 'var(--accent-text)' }} />
            <h2>{t('modals.connDialogTitle')}</h2>
          </div>
          <button className="icon-btn" onClick={onClose} aria-label={t('modals.connCloseAria')}>
            <Icon name="x" size={16} />
          </button>
        </div>

        <div className="conn-layout">
          <aside className="conn-list">
            <button className="btn primary" style={{ width: '100%', justifyContent: 'center' }} onClick={startNew}>
              <Icon name="plus" size={14} />
              {t('modals.connNewBtn')}
            </button>
            <div className="conn-items">
              {connections.length === 0 && <div className="muted" style={{ padding: 10, fontSize: 12 }}>{t('modals.connEmptyList')}</div>}
              {connections.map((c) => (
                <div
                  key={c.id}
                  className={`conn-item env-${c.env} ${selectedId === c.id ? 'active' : ''}`}
                  onClick={() => pickExisting(c)}
                >
                  <span className="env-dot" />
                  <div style={{ flex: 1, minWidth: 0 }}>
                    <div className="mono" style={{ fontSize: 12.5, overflow: 'hidden', textOverflow: 'ellipsis' }}>
                      {c.name}
                    </div>
                    <div className="muted" style={{ fontSize: 11 }}>
                      {c.dialect === 'sqlite' ? `sqlite · ${c.sqlite?.mode || 'ro'} · ${c.sqlite?.filePath || c.host}` : `${c.dialect} · ${c.host}:${c.port}`}
                    </div>
                  </div>
                  {c.readOnly && <Icon name="lock" size={12} style={{ color: 'var(--muted)' }} />}
                </div>
              ))}
            </div>
          </aside>

          <div className="conn-form">
            <div className="engine-cards" role="radiogroup" aria-label={t('modals.connEngineGroupAria')}>
              {(
                [
                  { id: 'mysql', title: 'MySQL', sub: '8.x / 5.7 / MariaDB' },
                  { id: 'postgres', title: 'PostgreSQL', sub: t('modals.connEnginePgSub') },
                  { id: 'sqlite', title: 'SQLite', sub: t('modals.connEngineSqliteSub') },
                  { id: 'mongodb', title: 'MongoDB', sub: t('modals.connEngineMongoSub') },
                  { id: 'redis', title: 'Redis / Valkey', sub: t('modals.connEngineRedisSub') },
                ] as const
              ).map((eng) => (
                <button
                  key={eng.id}
                  type="button"
                  role="radio"
                  aria-checked={form.dialect === eng.id}
                  className={`engine-card ${form.dialect === eng.id ? 'active' : ''}`}
                  title={eng.title}
                  onClick={() => setDialect(eng.id)}
                >
                  <div className="mono" style={{ fontWeight: 600, fontSize: 12.5 }}>{eng.title}</div>
                  <div className="muted" style={{ fontSize: 11 }}>{eng.sub}</div>
                </button>
              ))}
            </div>

            <div className="form-grid">
              <label>
                {t('modals.connNameLabel')}
                <input
                  className="field"
                  value={form.name}
                  placeholder={
                    form.dialect === 'sqlite'
                      ? t('modals.connNamePlaceholderSqlite')
                      : form.dialect === 'mongodb'
                        ? t('modals.connNamePlaceholderMongo')
                        : form.dialect === 'redis'
                          ? t('modals.connNamePlaceholderRedis')
                          : t('modals.connNamePlaceholderSql')
                  }
                  onChange={(e) => setForm({ ...form, name: e.target.value })}
                />
              </label>
              <label>
                {t('modals.connEnvLabel')}
                <select
                  className="select"
                  value={form.env}
                  onChange={(e) => {
                    const nextEnv = e.target.value as EnvTag;
                    if (form.dialect === 'sqlite' && nextEnv === 'PROD') {
                      updateSqlite({ mode: 'ro' });
                    }
                    if (form.dialect === 'mongodb' && nextEnv === 'PROD') {
                      updateMongo({ readPreference: 'secondaryPreferred' });
                    }
                    if (form.dialect === 'redis' && nextEnv === 'PROD') {
                      updateRedis({ readFromReplica: true });
                    }
                    setForm((prev) => ({ ...prev, env: nextEnv, readOnly: nextEnv === 'PROD' ? true : prev.readOnly }));
                  }}
                >
                  <option value="PROD">{t('modals.connEnvProd')}</option>
                  <option value="STAGING">{t('modals.connEnvStaging')}</option>
                  <option value="DEV">{t('modals.connEnvDev')}</option>
                  <option value="LOCAL">{t('modals.connEnvLocal')}</option>
                </select>
              </label>
            </div>

            {form.dialect === 'sqlite' ? (
              <div style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
                <label>
                  {t('modals.connSqlitePathLabel')}
                  <input
                    className="field mono"
                    value={form.sqlite?.filePath ?? ''}
                    placeholder={t('modals.connSqlitePathPlaceholder')}
                    onChange={(e) => updateSqlite({ filePath: e.target.value })}
                  />
                </label>

                <div>
                  <div style={{ fontSize: 12, color: 'var(--muted)', marginBottom: 6 }}>{t('modals.connSqliteModeLabel')}</div>
                  <div className="sqlite-modes">
                    {(
                      [
                        { id: 'immutable', title: t('modals.connSqliteImmutableTitle'), desc: t('modals.connSqliteImmutableDesc') },
                        { id: 'ro', title: t('modals.connSqliteRoTitle'), desc: t('modals.connSqliteRoDesc') },
                        { id: 'rw', title: t('modals.connSqliteRwTitle'), desc: t('modals.connSqliteRwDesc') },
                      ] as const
                    ).map((m) => (
                      <button
                        key={m.id}
                        type="button"
                        className={`sqlite-mode-btn ${(form.sqlite?.mode ?? 'ro') === m.id ? 'active' : ''}`}
                        onClick={() => updateSqlite({ mode: m.id, copyTempWal: m.id === 'immutable' ? form.sqlite?.copyTempWal : false })}
                      >
                        <div style={{ fontWeight: 600, fontSize: 12 }}>{m.title}</div>
                        <div className="muted" style={{ fontSize: 11 }}>{m.desc}</div>
                      </button>
                    ))}
                  </div>
                </div>

                {testRes?.walWarning && (
                  <div className="notice" style={{ flexDirection: 'column', alignItems: 'flex-start', gap: 8 }}>
                    <div style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
                      <Icon name="warning" size={14} style={{ color: 'var(--warn)' }} />
                      <span>{t('modals.connWalWarning', { bytes: (testRes.walBytes ?? 0).toLocaleString(locale) })}</span>
                    </div>
                    <div style={{ display: 'flex', gap: 8, flexWrap: 'wrap' }}>
                      <button
                        type="button"
                        className="btn sm primary"
                        onClick={() => updateSqlite({ copyTempWal: true })}
                      >
                        {t('modals.connWalCopyTempBtn')}
                      </button>
                      <button
                        type="button"
                        className="btn sm"
                        onClick={() => updateSqlite({ copyTempWal: false })}
                      >
                        {t('modals.connWalKeepImmutableBtn')}
                      </button>
                    </div>
                  </div>
                )}

                {form.sqlite?.copyTempWal && (
                  <div className="notice ok" style={{ fontSize: 12 }}>
                    <Icon name="check" size={13} />
                    <span>{t('modals.connWalTempEnabled')}</span>
                  </div>
                )}

                <div className="ssh-box">
                  <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: 6 }}>
                    <span style={{ fontSize: 12, fontWeight: 600 }}>{t('modals.connAttachTitle')}</span>
                    <button
                      type="button"
                      className="btn sm"
                      disabled={(form.sqlite?.attachments?.length ?? 0) >= 10}
                      onClick={() =>
                        updateSqlite({
                          attachments: [...(form.sqlite?.attachments ?? []), { alias: `extra_${(form.sqlite?.attachments?.length ?? 0) + 1}`, filePath: '', readOnly: true }],
                        })
                      }
                    >
                      <Icon name="plus" size={12} />
                      {t('modals.connAttachAdd')}
                    </button>
                  </div>
                  {(form.sqlite?.attachments ?? []).map((att, idx) => (
                    <div key={idx} style={{ display: 'grid', gridTemplateColumns: '110px 1fr auto auto', gap: 6, marginTop: 6, alignItems: 'center' }}>
                      <input
                        className="field mono"
                        placeholder="alias"
                        value={att.alias}
                        onChange={(e) => {
                          const next = [...(form.sqlite?.attachments ?? [])];
                          next[idx] = { ...att, alias: e.target.value };
                          updateSqlite({ attachments: next });
                        }}
                      />
                      <input
                        className="field mono"
                        placeholder="/path/to/archive.db"
                        value={att.filePath}
                        onChange={(e) => {
                          const next = [...(form.sqlite?.attachments ?? [])];
                          next[idx] = { ...att, filePath: e.target.value };
                          updateSqlite({ attachments: next });
                        }}
                      />
                      <label style={{ display: 'flex', alignItems: 'center', gap: 4, fontSize: 11.5 }}>
                        <input
                          type="checkbox"
                          checked={att.readOnly}
                          onChange={(e) => {
                            const next = [...(form.sqlite?.attachments ?? [])];
                            next[idx] = { ...att, readOnly: e.target.checked };
                            updateSqlite({ attachments: next });
                          }}
                        />
                        {t('modals.connAttachRo')}
                      </label>
                      <button
                        type="button"
                        className="icon-btn sm"
                        onClick={() => updateSqlite({ attachments: (form.sqlite?.attachments ?? []).filter((_, i) => i !== idx) })}
                        title={t('modals.connAttachRemoveTitle')}
                      >
                        <Icon name="x" size={12} />
                      </button>
                    </div>
                  ))}
                </div>
              </div>
            ) : (
              <>
                <div className="conn-seg-tabs" role="tablist" aria-label={t('modals.connDialogAria')}>
                  {(
                    [
                      { id: 'general', label: t('modals.connTabGeneral') },
                      { id: 'auth', label: t('modals.connTabAuth') },
                      { id: 'ssh', label: t('modals.connTabSsh') },
                      { id: 'safety', label: t('modals.connTabSafety') },
                    ] as const
                  ).map((tb) => (
                    <button
                      key={tb.id}
                      type="button"
                      role="tab"
                      aria-selected={connTab === tb.id}
                      className={`conn-seg-tab ${connTab === tb.id ? 'active' : ''}`}
                      onClick={() => setConnTab(tb.id)}
                    >
                      {tb.label}
                    </button>
                  ))}
                </div>

                {connTab === 'general' && (
                  <>
                    {form.dialect === 'redis' && (
                      <div>
                        <div style={{ fontSize: 12, color: 'var(--muted)', marginBottom: 6 }}>{t('modals.connRedisModeLabel')}</div>
                        <div className="sqlite-modes">
                          {(
                            [
                              { id: 'standalone', title: t('modals.connRedisModeStandalone') },
                              { id: 'sentinel', title: t('modals.connRedisModeSentinel') },
                              { id: 'cluster', title: t('modals.connRedisModeCluster') },
                            ] as const
                          ).map((m) => (
                            <button
                              key={m.id}
                              type="button"
                              className={`sqlite-mode-btn ${(form.redis?.mode ?? 'standalone') === m.id ? 'active' : ''}`}
                              onClick={() => {
                                updateRedis({ mode: m.id });
                                if (m.id === 'cluster') {
                                  setForm((f) => ({ ...f, database: 'db0', redis: { ...(f.redis ?? {}), mode: 'cluster' } }));
                                }
                              }}
                            >
                              <div style={{ fontWeight: 600, fontSize: 12 }}>{m.title}</div>
                            </button>
                          ))}
                        </div>
                      </div>
                    )}

                    <div className="form-grid" style={{ marginTop: 4 }}>
                      <label>
                        {form.dialect === 'mongodb'
                          ? t('modals.connHostMongoLabel')
                          : form.dialect === 'redis' && (form.redis?.mode ?? 'standalone') !== 'standalone'
                            ? t('modals.connRedisAddrsLabel')
                            : t('modals.connHostLabel')}
                        <input
                          className="field mono"
                          value={form.host}
                          placeholder={form.dialect === 'mongodb' ? 'rs-a:27017,rs-b:27017' : form.dialect === 'redis' && (form.redis?.mode ?? 'standalone') !== 'standalone' ? '198.51.100.21:6379,198.51.100.22:6379' : '127.0.0.1'}
                          onChange={(e) => setForm({ ...form, host: e.target.value })}
                        />
                      </label>
                      <label>
                        {t('modals.connPortLabel')}
                        <input className="field mono" type="number" value={form.port} onChange={(e) => setForm({ ...form, port: Number(e.target.value) })} />
                      </label>
                      <label style={{ gridColumn: form.dialect === 'redis' && (form.redis?.mode ?? 'standalone') === 'sentinel' ? undefined : '1 / -1' }}>
                        {t('modals.connDefaultDbLabel')}
                        {form.dialect === 'postgres'
                          ? t('modals.connDefaultDbPgHint')
                          : form.dialect === 'mongodb'
                            ? t('modals.connDefaultDbMongoHint')
                            : form.dialect === 'redis'
                              ? t('modals.connDefaultDbRedisHint')
                              : t('modals.connDefaultDbOptHint')}
                        <input
                          className="field mono"
                          list="tf-discovered-dbs"
                          disabled={form.dialect === 'redis' && (form.redis?.mode ?? 'standalone') === 'cluster'}
                          value={form.dialect === 'redis' && (form.redis?.mode ?? 'standalone') === 'cluster' ? 'db0' : form.database}
                          placeholder={
                            form.dialect === 'postgres'
                              ? 'postgres'
                              : form.dialect === 'mongodb'
                                ? 'app'
                                : form.dialect === 'redis'
                                  ? (form.redis?.mode ?? 'standalone') === 'cluster'
                                    ? t('modals.connClusterDbLocked')
                                    : 'db0'
                                  : 'app_db'
                          }
                          onChange={(e) => setForm({ ...form, database: e.target.value })}
                        />
                        {form.dialect === 'redis' && (form.redis?.mode ?? 'standalone') === 'cluster' && (
                          <div className="muted" style={{ fontSize: 11, marginTop: 3 }}>
                            {t('modals.connClusterDbLocked')}
                          </div>
                        )}
                        <datalist id="tf-discovered-dbs">
                          {(testRes?.databases?.length ? testRes.databases : form.databases ?? []).map((db) => (
                            <option key={db} value={db} />
                          ))}
                        </datalist>
                        {(() => {
                          const candDbs = (testRes?.databases?.length ? testRes.databases : form.databases) ?? [];
                          if (candDbs.length <= 1) return null;
                          return (
                            <div style={{ display: 'flex', flexWrap: 'wrap', gap: 4, marginTop: 4 }}>
                              {candDbs.slice(0, 12).map((db) => (
                                <button
                                  key={db}
                                  type="button"
                                  className={`btn sm ${form.database === db ? 'primary' : 'ghost'}`}
                                  style={{ padding: '1px 7px', fontSize: 11 }}
                                  onClick={() => setForm((f) => ({ ...f, database: db }))}
                                >
                                  {db}
                                </button>
                              ))}
                            </div>
                          );
                        })()}
                      </label>
                      {form.dialect === 'redis' && (form.redis?.mode ?? 'standalone') === 'sentinel' && (
                        <label>
                          {t('modals.connRedisMasterNameLabel')}
                          <input
                            className="field mono"
                            value={form.redis?.masterName ?? ''}
                            placeholder="mymaster"
                            onChange={(e) => updateRedis({ masterName: e.target.value })}
                          />
                        </label>
                      )}
                      {form.dialect === 'redis' && (
                        <label style={{ gridColumn: '1 / -1' }}>
                          {t('modals.connRedisUriLabel')}
                          <input
                            className="field mono"
                            value={form.redis?.uri ?? ''}
                            placeholder="redis://user@127.0.0.1:6379/0"
                            onChange={(e) => updateRedis({ uri: e.target.value })}
                          />
                        </label>
                      )}
                      {form.dialect === 'mongodb' && (
                        <label style={{ gridColumn: '1 / -1' }}>
                          {t('modals.connMongoUriLabel')}
                          <input
                            className="field mono"
                            value={form.mongo?.uri ?? ''}
                            placeholder="mongodb://user@rs1:27017,rs2:27017/app?replicaSet=rs0"
                            onChange={(e) => updateMongo({ uri: e.target.value })}
                          />
                        </label>
                      )}
                    </div>
                  </>
                )}

                {connTab === 'auth' && (
                  <div style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
                    <div className="form-grid">
                      <label>
                        {t('modals.connSslLabel')}
                        <select className="select" value={form.sslMode} onChange={(e) => setForm({ ...form, sslMode: e.target.value })}>
                          <option value="preferred">{t('modals.connSslPreferred')}</option>
                          <option value="require">{t('modals.connSslRequire')}</option>
                          <option value="skip-verify">{t('modals.connSslSkipVerify')}</option>
                          <option value="disable">{t('modals.connSslDisable')}</option>
                        </select>
                      </label>
                      <label>
                        {t('modals.connUserLabel')}
                        <input className="field mono" value={form.user} onChange={(e) => setForm({ ...form, user: e.target.value })} />
                      </label>
                      <label style={{ gridColumn: '1 / -1' }}>
                        {t('modals.connPasswordLabel')}{selectedId ? t('modals.connPasswordKeepHint') : ''}
                        <input
                          className="field mono"
                          type="password"
                          value={secrets.password ?? ''}
                          placeholder={t('modals.connPasswordPlaceholder')}
                          onChange={(e) => setSecrets({ ...secrets, password: e.target.value })}
                        />
                      </label>
                      {form.dialect === 'redis' && (form.redis?.mode ?? 'standalone') === 'sentinel' && (
                        <>
                          <label>
                            {t('modals.connRedisSentinelUserLabel')}
                            <input
                              className="field mono"
                              value={form.redis?.sentinelUser ?? ''}
                              onChange={(e) => updateRedis({ sentinelUser: e.target.value })}
                            />
                          </label>
                          <label>
                            {t('modals.connRedisSentinelPassLabel')}
                            <input
                              className="field mono"
                              type="password"
                              value={secrets.sentinelPassword ?? ''}
                              onChange={(e) => setSecrets({ ...secrets, sentinelPassword: e.target.value })}
                            />
                          </label>
                        </>
                      )}
                    </div>

                    {form.dialect === 'mongodb' && (
                      <div className="ssh-box" style={{ display: 'flex', flexDirection: 'column', gap: 8 }}>
                        <div style={{ fontSize: 12, fontWeight: 600 }}>{t('modals.connMongoSectionTitle')}</div>
                        <div className="form-grid">
                          <label>
                            authSource
                            <input
                              className="field mono"
                              value={form.mongo?.authSource ?? 'admin'}
                              placeholder="admin"
                              onChange={(e) => updateMongo({ authSource: e.target.value })}
                            />
                          </label>
                          <label>
                            {t('modals.connMongoAuthMechanism')}
                            <select
                              className="select"
                              value={form.mongo?.authMechanism ?? ''}
                              onChange={(e) => updateMongo({ authMechanism: e.target.value })}
                            >
                              <option value="">{t('modals.connMongoAuthAuto')}</option>
                              <option value="SCRAM-SHA-256">SCRAM-SHA-256</option>
                              <option value="SCRAM-SHA-1">SCRAM-SHA-1</option>
                              <option value="MONGODB-X509">MONGODB-X509</option>
                            </select>
                          </label>
                          <label>
                            {t('modals.connMongoReplicaSet')}
                            <input
                              className="field mono"
                              value={form.mongo?.replicaSet ?? ''}
                              placeholder="rs0"
                              onChange={(e) => updateMongo({ replicaSet: e.target.value })}
                            />
                          </label>
                        </div>
                      </div>
                    )}
                  </div>
                )}

                {connTab === 'ssh' && (
                  <div className="ssh-box">
                    <label className="check-row" style={{ marginBottom: form.ssh.enabled ? 10 : 0 }}>
                      <input type="checkbox" checked={form.ssh.enabled} onChange={(e) => setForm({ ...form, ssh: { ...form.ssh, enabled: e.target.checked } })} />
                      <span>{t('modals.connSshToggle')}</span>
                    </label>
                    {form.ssh.enabled && (
                      <div className="form-grid">
                        <label>
                          {t('modals.connSshHost')}
                          <input className="field mono" value={form.ssh.host} placeholder="bastion.internal" onChange={(e) => setForm({ ...form, ssh: { ...form.ssh, host: e.target.value } })} />
                        </label>
                        <label>
                          {t('modals.connSshPort')}
                          <input className="field mono" type="number" value={form.ssh.port || 22} onChange={(e) => setForm({ ...form, ssh: { ...form.ssh, port: Number(e.target.value) } })} />
                        </label>
                        <label>
                          {t('modals.connSshUser')}
                          <input className="field mono" value={form.ssh.user} onChange={(e) => setForm({ ...form, ssh: { ...form.ssh, user: e.target.value } })} />
                        </label>
                        <label>
                          {t('modals.connSshAuthMethod')}
                          <select className="select" value={form.ssh.authMethod} onChange={(e) => setForm({ ...form, ssh: { ...form.ssh, authMethod: e.target.value as 'key' | 'password' } })}>
                            <option value="key">{t('modals.connSshAuthKey')}</option>
                            <option value="password">{t('modals.connSshAuthPassword')}</option>
                          </select>
                        </label>
                        {form.ssh.authMethod === 'key' ? (
                          <>
                            <label>
                              {t('modals.connSshKeyPath')}
                              <input className="field mono" value={form.ssh.privateKeyPath ?? ''} onChange={(e) => setForm({ ...form, ssh: { ...form.ssh, privateKeyPath: e.target.value } })} />
                            </label>
                            <label>
                              {t('modals.connSshPassphrase')}
                              <input className="field mono" type="password" value={secrets.sshPassphrase ?? ''} onChange={(e) => setSecrets({ ...secrets, sshPassphrase: e.target.value })} />
                            </label>
                          </>
                        ) : (
                          <label style={{ gridColumn: '1 / -1' }}>
                            {t('modals.connSshAuthPassword')}
                            <input className="field mono" type="password" value={secrets.sshPassword ?? ''} onChange={(e) => setSecrets({ ...secrets, sshPassword: e.target.value })} />
                          </label>
                        )}
                      </div>
                    )}
                    {form.dialect === 'mongodb' && form.ssh.enabled && (form.mongo?.uri ?? '').trim().toLowerCase().startsWith('mongodb+srv://') && (
                      <div className="notice" style={{ fontSize: 12, marginTop: 8 }}>
                        <Icon name="warning" size={14} style={{ color: 'var(--warn)' }} />
                        <span>{t('modals.connMongoSrvWarning')}</span>
                      </div>
                    )}
                  </div>
                )}

                {connTab === 'safety' && (
                  <div style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
                    <label className="check-row">
                      <input type="checkbox" checked={form.readOnly} onChange={(e) => setForm({ ...form, readOnly: e.target.checked })} />
                      <span>
                        <b>{t('modals.connReadOnlyTitle')}</b>
                        {t('modals.connReadOnlyDesc')}
                      </span>
                    </label>

                    {form.dialect === 'mongodb' && (
                      <div className="ssh-box form-grid">
                        <label>
                          {t('modals.connMongoReadPref')}
                          <select
                            className="select"
                            value={form.mongo?.readPreference ?? (form.env === 'PROD' && form.readOnly ? 'secondaryPreferred' : 'primary')}
                            onChange={(e) => updateMongo({ readPreference: e.target.value })}
                          >
                            <option value="primary">{t('modals.connMongoRpPrimary')}</option>
                            <option value="primaryPreferred">primaryPreferred</option>
                            <option value="secondaryPreferred">{t('modals.connMongoRpSecondaryPreferred')}</option>
                            <option value="secondary">{t('modals.connMongoRpSecondary')}</option>
                            <option value="nearest">{t('modals.connMongoRpNearest')}</option>
                          </select>
                        </label>
                        <label>
                          {t('modals.connMongoMaxStaleness')}
                          <input
                            className="field mono"
                            type="number"
                            min={0}
                            value={form.mongo?.maxStalenessSeconds ?? 0}
                            onChange={(e) => updateMongo({ maxStalenessSeconds: Number(e.target.value) })}
                          />
                        </label>
                        <label className="check-row" style={{ gridColumn: '1 / -1' }}>
                          <input
                            type="checkbox"
                            checked={Boolean(form.mongo?.directConnection)}
                            onChange={(e) => updateMongo({ directConnection: e.target.checked })}
                          />
                          <span>{t('modals.connMongoDirect')}</span>
                        </label>
                      </div>
                    )}

                    {form.dialect === 'redis' && (
                      <div className="ssh-box" style={{ display: 'flex', flexDirection: 'column', gap: 8 }}>
                        <div style={{ fontSize: 12, fontWeight: 600 }}>{t('modals.connRedisSectionTitle')}</div>
                        <div className="form-grid">
                          <label>
                            {t('modals.connRedisKeySepsLabel')}
                            <input
                              className="field mono"
                              value={form.redis?.keySeparators ?? ':'}
                              placeholder=":"
                              onChange={(e) => updateRedis({ keySeparators: e.target.value })}
                            />
                          </label>
                          <label>
                            {t('modals.connRedisScanBudgetLabel')}
                            <input
                              className="field mono"
                              type="number"
                              min={500}
                              max={100000}
                              value={form.redis?.scanSampleBudget ?? 10000}
                              onChange={(e) => updateRedis({ scanSampleBudget: Number(e.target.value) })}
                            />
                          </label>
                          <label>
                            {t('modals.connRedisRespLabel')}
                            <select
                              className="select"
                              value={form.redis?.respProtocol ?? 3}
                              onChange={(e) => updateRedis({ respProtocol: Number(e.target.value) })}
                            >
                              <option value={3}>RESP3 (Redis 6.0+)</option>
                              <option value={2}>RESP2 (Legacy / Proxy)</option>
                            </select>
                          </label>
                          <label className="check-row" style={{ alignSelf: 'end', marginBottom: 4 }}>
                            <input
                              type="checkbox"
                              checked={Boolean(form.redis?.readFromReplica)}
                              onChange={(e) => updateRedis({ readFromReplica: e.target.checked })}
                            />
                            <span>{t('modals.connRedisReadReplicaLabel')}</span>
                          </label>
                        </div>
                      </div>
                    )}
                  </div>
                )}
              </>
            )}

            {testRes && (
              <div className={`notice ${testRes.ok ? 'ok' : 'error'}`}>
                <Icon name={testRes.ok ? 'check' : 'error'} size={14} />
                {testRes.ok
                  ? t('modals.connTestSuccess', {
                      version: testRes.serverVersion,
                      latency: testRes.latencyMs,
                      count: testRes.databases?.length ?? 0,
                    })
                  : t('modals.connTestFail', { error: testRes.error ?? '' })}
              </div>
            )}
            {errMsg && (
              <div className="notice error">
                <Icon name="error" size={14} />
                {errMsg}
              </div>
            )}

            <div className="modal-foot">
              {selectedId && (
                <button className="btn danger" onClick={() => handleDelete(selectedId)}>
                  {t('modals.connDeleteBtn')}
                </button>
              )}
              <span style={{ marginLeft: 'auto', display: 'flex', gap: 8 }}>
                <button className="btn" onClick={handleTest} disabled={testing}>
                  {testing ? t('modals.connTestingBtn') : t('modals.connTestBtn')}
                </button>
                <button className="btn ghost" onClick={onClose}>
                  {t('modals.connCancelBtn')}
                </button>
                <button
                  className="btn primary"
                  onClick={handleSave}
                  disabled={saving || !form.name.trim() || (form.dialect === 'sqlite' ? !(form.sqlite?.filePath ?? '').trim() : form.dialect === 'mongodb' ? !(form.host.trim() || (form.mongo?.uri ?? '').trim()) : form.dialect === 'redis' ? !(form.host.trim() || (form.redis?.uri ?? '').trim() || (form.redis?.addrs?.length ?? 0) > 0) : !form.host.trim())}
                >
                  {saving ? t('modals.connSavingBtn') : t('modals.connSaveBtn')}
                </button>
              </span>
            </div>
          </div>
        </div>
      </div>
      {confirmDeleteId && (
        <ConfirmDialog
          req={{
            title: t('modals.connDeleteTitle'),
            message: t('modals.connDeleteConfirm'),
            tone: 'danger',
            confirmLabel: t('query.actionDelete'),
            confirmVariant: 'danger',
            cancelLabel: t('modals.connCancelBtn'),
            onConfirm: () => void performDelete(confirmDeleteId),
          }}
          onClose={() => setConfirmDeleteId(null)}
        />
      )}
    </div>
  );
}
