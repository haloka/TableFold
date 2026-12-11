import { Fragment, useEffect, useState } from 'react';
import { getT, useI18n } from '../i18n';
import { Icon } from './Icon';
import {
  type AuditFilter,
  type AuditRecord,
  exportAuditBackend,
  getAuditReadOnlyBackend,
  listAuditBackend,
  setAuditReadOnlyBackend,
} from '../api/client';
import type { ConnectionInfo } from '../demo/catalog';

interface AuditLogViewProps {
  connections: ConnectionInfo[];
  defaultConnId?: string;
  demoMode: boolean;
  onCopy: (text: string, what: string) => void;
}

function getDemoAuditRecords(): AuditRecord[] {
  const t = getT();
  return [
    {
      id: 105,
      at: '2026-12-09 13:42:18',
      osUser: 'dba_lead',
      clientAddr: '198.51.100.22',
      connId: 'prod-mysql-1',
      env: 'PROD',
      action: 'applyPlan:privilege_create_user',
      risk: 'high',
      statement: "CREATE USER 'app_ro'@'192.0.2.%' IDENTIFIED BY '***'; GRANT SELECT ON `app_core`.* TO 'app_ro'@'192.0.2.%';",
      stmtHash: '7a91e4c2',
      affected: 0,
      result: 'ok',
      durationMs: 18,
    },
    {
      id: 104,
      at: '2026-12-09 13:35:04',
      osUser: 'dev_ops',
      clientAddr: '203.0.113.12',
      connId: 'prod-mysql-ro',
      env: 'PROD',
      action: 'applyPlan:table_design',
      risk: 'destructive',
      statement: 'ALTER TABLE `app_core`.`orders` DROP COLUMN `legacy_tag`;',
      stmtHash: '3b12f990',
      affected: 0,
      result: 'rejected',
      error: t('dbaTools.auditDemoReadOnlyErr'),
      durationMs: 2,
    },
    {
      id: 103,
      at: '2026-12-09 13:10:49',
      osUser: 'dba_lead',
      clientAddr: 'local',
      connId: 'stg-pg-1',
      env: 'STAGING',
      action: 'logical_restore',
      risk: 'high',
      statement: 'RESTORE tablefold-logical-backup/v1 INTO app_restored (3 tables, 1280 rows)',
      stmtHash: '91bc041a',
      affected: 1280,
      result: 'ok',
      durationMs: 142,
    },
    {
      id: 102,
      at: '2026-12-09 12:51:11',
      osUser: 'dba_lead',
      clientAddr: '198.51.100.22',
      connId: 'prod-mongo-1',
      env: 'PROD',
      action: 'applyPlan:privilege_alter_password',
      risk: 'high',
      statement: 'db.adminCommand({ updateUser: "analytics", pwd: "***" })',
      stmtHash: '5c8e210b',
      affected: 0,
      result: 'ok',
      durationMs: 14,
    },
  ];
}

function downloadBlob(filename: string, text: string, mime: string) {
  const blob = new Blob([text], { type: mime });
  const url = URL.createObjectURL(blob);
  const a = document.createElement('a');
  a.href = url;
  a.download = filename;
  a.click();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}

export function AuditLogView({ connections, defaultConnId, demoMode, onCopy }: AuditLogViewProps) {
  const { t, locale } = useI18n();
  const [preset, setPreset] = useState<'all' | 'high_plus' | 'rejected' | 'error'>('all');
  const [connId, setConnId] = useState('');
  const [env, setEnv] = useState('');
  const [query, setQuery] = useState('');
  const [from, setFrom] = useState('');
  const [to, setTo] = useState('');
  const [auditReadOnly, setAuditReadOnly] = useState(false);
  const [records, setRecords] = useState<AuditRecord[]>([]);
  const [loading, setLoading] = useState(false);
  const [err, setErr] = useState<string | null>(null);
  const [expandedId, setExpandedId] = useState<number | null>(null);

  const filter: AuditFilter = {
    connId: connId || undefined,
    env: env || undefined,
    risk: preset === 'high_plus' ? 'high_plus' : undefined,
    result: preset === 'rejected' || preset === 'error' ? preset : undefined,
    from: from || undefined,
    to: to || undefined,
    query: query.trim() || undefined,
    limit: 300,
  };

  const load = async () => {
    setErr(null);
    setLoading(true);
    try {
      if (demoMode) {
        const filtered = getDemoAuditRecords().filter((r) => {
          if (filter.connId && r.connId !== filter.connId) return false;
          if (filter.env && r.env !== filter.env) return false;
          if (filter.risk === 'high_plus' && r.risk !== 'high' && r.risk !== 'destructive') return false;
          if (filter.result && r.result !== filter.result) return false;
          if (filter.query && !`${r.statement} ${r.action} ${r.clientAddr}`.toLowerCase().includes(filter.query.toLowerCase())) {
            return false;
          }
          return true;
        });
        setRecords(filtered);
        return;
      }
      const [rows, roFlag] = await Promise.all([
        listAuditBackend(filter),
        getAuditReadOnlyBackend().catch(() => false),
      ]);
      setRecords(rows || []);
      setAuditReadOnly(Boolean(roFlag));
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
    } finally {
      setLoading(false);
    }
  };

  useEffect(() => {
    void load();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [preset, connId, env, demoMode, locale]);

  const toggleReadOnlyAudit = async (next: boolean) => {
    setAuditReadOnly(next);
    if (demoMode) return;
    try {
      await setAuditReadOnlyBackend(next);
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
    }
  };

  const handleExport = async (format: 'csv' | 'jsonl') => {
    try {
      if (demoMode) {
        const body =
          format === 'jsonl'
            ? records.map((r) => JSON.stringify(r)).join('\n') + '\n'
            : '\uFEFFid,at,osUser,clientAddr,connId,env,action,risk,result,statement\n' +
              records.map((r) => `${r.id},"${r.at}","${r.osUser}","${r.clientAddr || ''}","${r.connId}","${r.env}","${r.action}","${r.risk}","${r.result}","${r.statement.replace(/"/g, '""')}"`).join('\n');
        downloadBlob(`tablefold-audit.${format}`, body, format === 'csv' ? 'text/csv;charset=utf-8' : 'application/x-ndjson');
        return;
      }
      const text = await exportAuditBackend(filter, format);
      downloadBlob(`tablefold-audit.${format}`, text, format === 'csv' ? 'text/csv;charset=utf-8' : 'application/x-ndjson');
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
    }
  };

  return (
    <div style={{ padding: 16, display: 'flex', flexDirection: 'column', gap: 12, overflowY: 'auto', height: '100%' }}>
      <div className="card">
        <div className="card-head">
          <div style={{ display: 'flex', alignItems: 'center', gap: 10 }}>
            <Icon name="shield" size={16} />
            <h2 className="card-title">{t('dbaTools.auditTitle')}</h2>
            <span className="card-sub">{t('dbaTools.auditSubtitle')}</span>
          </div>
          <div style={{ display: 'flex', gap: 8, alignItems: 'center' }}>
            <label style={{ display: 'flex', alignItems: 'center', gap: 6, fontSize: 12 }}>
              <input
                type="checkbox"
                checked={auditReadOnly}
                onChange={(e) => void toggleReadOnlyAudit(e.target.checked)}
              />
              <span>{t('dbaTools.auditRecordRoLabel')}</span>
            </label>
            <button className="btn sm" onClick={() => void handleExport('csv')}>
              <Icon name="download" size={13} /> {t('dbaTools.auditExportCsv')}
            </button>
            <button className="btn sm" onClick={() => void handleExport('jsonl')}>
              <Icon name="download" size={13} /> {t('dbaTools.auditExportJsonl')}
            </button>
            <button className="btn primary sm" disabled={loading} onClick={() => void load()}>
              <Icon name="refresh" size={13} /> {loading ? t('dbaTools.auditSearching') : t('dbaTools.auditRefresh')}
            </button>
          </div>
        </div>

        {/* Filters */}
        <div style={{ display: 'flex', flexWrap: 'wrap', gap: 8, alignItems: 'center' }}>
          <button className={`btn sm ${preset === 'all' ? 'primary' : ''}`} onClick={() => setPreset('all')}>
            {t('dbaTools.auditFilterAll')}
          </button>
          <button className={`btn sm ${preset === 'high_plus' ? 'primary' : ''}`} onClick={() => setPreset('high_plus')}>
            {t('dbaTools.auditFilterHigh')}
          </button>
          <button className={`btn sm ${preset === 'rejected' ? 'primary' : ''}`} onClick={() => setPreset('rejected')}>
            {t('dbaTools.auditFilterRejected')}
          </button>
          <button className={`btn sm ${preset === 'error' ? 'primary' : ''}`} onClick={() => setPreset('error')}>
            {t('dbaTools.auditFilterError')}
          </button>

          <select value={connId} onChange={(e) => setConnId(e.target.value)} style={{ height: 28, padding: '0 8px' }}>
            <option value="">{t('dbaTools.auditAllConnections')}</option>
            {connections.map((c) => (
              <option key={c.id} value={c.id}>
                [{c.env}] {c.name}
              </option>
            ))}
          </select>

          <select value={env} onChange={(e) => setEnv(e.target.value)} style={{ height: 28, padding: '0 8px' }}>
            <option value="">{t('dbaTools.auditAllEnvs')}</option>
            <option value="PROD">PROD</option>
            <option value="STAGING">STAGING</option>
            <option value="DEV">DEV</option>
            <option value="LOCAL">LOCAL</option>
          </select>

          <input
            value={from}
            onChange={(e) => setFrom(e.target.value)}
            placeholder={t('dbaTools.auditFromPlaceholder')}
            style={{ height: 28, width: 135, padding: '0 8px' }}
          />
          <input
            value={to}
            onChange={(e) => setTo(e.target.value)}
            placeholder={t('dbaTools.auditToPlaceholder')}
            style={{ height: 28, width: 135, padding: '0 8px' }}
          />
          <input
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === 'Enter') void load();
            }}
            placeholder={t('dbaTools.auditSearchPlaceholder')}
            style={{ height: 28, flex: 1, minWidth: 160, padding: '0 8px' }}
          />
          <button className="btn sm" onClick={() => void load()}>
            <Icon name="search" size={13} /> {t('dbaTools.auditFilterBtn')}
          </button>
        </div>

        {err && <div style={{ marginTop: 8, color: 'var(--danger)', fontSize: 12.5 }}>{err}</div>}
      </div>

      {/* Audit Table */}
      <div className="card">
        <div style={{ overflowX: 'auto' }}>
          <table className="table">
            <thead>
              <tr>
                <th>{t('dbaTools.auditColTime')}</th>
                <th>{t('dbaTools.auditColEnvConn')}</th>
                <th>{t('dbaTools.auditColClient')}</th>
                <th>{t('dbaTools.auditColAction')}</th>
                <th>{t('dbaTools.auditColRisk')}</th>
                <th>{t('dbaTools.auditColResult')}</th>
                <th className="num">{t('dbaTools.auditColImpact')}</th>
                <th>{t('dbaTools.auditColStatement')}</th>
              </tr>
            </thead>
            <tbody>
              {records.map((r) => {
                const open = expandedId === r.id;
                const bad = r.result === 'rejected' || r.result === 'error';
                return (
                  <Fragment key={r.id}>
                    <tr
                      onClick={() => setExpandedId(open ? null : r.id)}
                      style={{ cursor: 'pointer', background: open ? 'var(--raised)' : undefined }}
                    >
                      <td style={{ whiteSpace: 'nowrap', fontSize: 12, color: 'var(--muted)' }}>{r.at}</td>
                      <td style={{ whiteSpace: 'nowrap' }}>
                        <span className={`env-tag env-${r.env || 'LOCAL'}`} style={{ marginRight: 6 }}>{r.env || 'LOCAL'}</span>
                        <span>{r.connId}</span>
                      </td>
                      <td style={{ fontSize: 12 }}>
                        {r.osUser} · <code>{r.clientAddr || 'local'}</code>
                      </td>
                      <td><code>{r.action}</code></td>
                      <td>
                        <span style={{ color: r.risk === 'destructive' ? 'var(--danger)' : r.risk === 'high' ? '#f5a524' : 'var(--muted)', fontWeight: 600 }}>
                          {r.risk}
                        </span>
                      </td>
                      <td>
                        <span style={{ color: bad ? 'var(--danger)' : '#30a46c', fontWeight: 600 }}>
                          {r.result}
                        </span>
                      </td>
                      <td className="num" style={{ fontSize: 12, color: 'var(--muted)' }}>
                        {t('dbaTools.auditRowsDuration', { affected: r.affected.toLocaleString(locale), ms: r.durationMs })}
                      </td>
                      <td style={{ maxWidth: 360, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap', fontFamily: 'var(--mono)', fontSize: 12 }}>
                        {r.statement}
                      </td>
                    </tr>
                    {open && (
                      <tr>
                        <td colSpan={8} style={{ background: 'var(--bg)', padding: '10px 14px' }}>
                          <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: 6 }}>
                            <span style={{ fontSize: 12, color: 'var(--muted)' }}>
                              {t('dbaTools.auditHashLabel')} <code>{r.stmtHash}</code>
                              {r.error ? t('dbaTools.auditFailureReason', { error: r.error }) : ''}
                            </span>
                            <button className="btn sm" onClick={() => onCopy(r.statement, t('dbaTools.auditCopyStmtWhat'))}>
                              <Icon name="copy" size={12} /> {t('dbaTools.auditCopyStmtBtn')}
                            </button>
                          </div>
                          <pre style={{ margin: 0, fontFamily: 'var(--mono)', fontSize: 12, whiteSpace: 'pre-wrap' }}>
                            {r.statement}
                          </pre>
                        </td>
                      </tr>
                    )}
                  </Fragment>
                );
              })}
              {records.length === 0 && (
                <tr>
                  <td colSpan={8} style={{ textAlign: 'center', color: 'var(--muted)', padding: 20 }}>
                    {t('dbaTools.auditEmpty')}
                  </td>
                </tr>
              )}
            </tbody>
          </table>
        </div>
      </div>
    </div>
  );
}
