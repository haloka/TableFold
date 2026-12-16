import { useEffect, useState } from 'react';
import { useI18n } from '../i18n';
import { Icon } from './Icon';
import {
  type BackupCommandResult,
  type ImportJobResult,
  type ImportPreviewResult,
  type LogicalBackupBundle,
  type LogicalRestoreResult,
  buildBackupCommandBackend,
  getExportStatus,
  getLogicalBackupJsonBackend,
  isWailsRuntime,
  previewImportBackend,
  startFileExport,
  startImportBackend,
  startLogicalBackupBackend,
  startLogicalRestoreBackend,
  streamDownloadExport,
  waitForJob,
} from '../api/client';
import type { ConnectionInfo } from '../demo/catalog';
import { formatMongoCollRef } from '../lib/mongoHelpers';
import type { Job } from '../types';

interface TransferViewProps {
  conn: ConnectionInfo;
  connections: ConnectionInfo[];
  db: string;
  initialTab?: 'export' | 'import' | 'backup';
  initialTable?: string;
  demoMode: boolean;
  onCopy: (text: string, what: string) => void;
  onOpenSchemaDiff?: (scopeGroup?: string) => void;
  onJobTrack?: (job: Job) => void;
}

const SAMPLE_CSV = `id,order_no,user_id,amount,status
1001,ORD-2026-01,8801,19900,1
1002,ORD-2026-02,bad_int,29900,0
1003,ORD-2026-03,8803,4500,1`;

function triggerTextDownload(filename: string, content: string, mime = 'text/plain;charset=utf-8') {
  const blob = new Blob([content], { type: mime });
  const url = URL.createObjectURL(blob);
  const a = document.createElement('a');
  a.href = url;
  a.download = filename;
  a.click();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}

export function TransferView({
  conn,
  connections,
  db,
  initialTab,
  initialTable,
  demoMode,
  onCopy,
  onOpenSchemaDiff,
  onJobTrack,
}: TransferViewProps) {
  const { t, locale } = useI18n();
  const isMongo = conn.dialect === 'mongodb';
  const isRedis = conn.dialect === 'redis';
  const [subTab, setSubTab] = useState<'export' | 'import' | 'backup'>(
    initialTab && !(isRedis && initialTab === 'import') ? initialTab : isRedis ? 'export' : 'import'
  );
  useEffect(() => {
    if (isRedis && subTab === 'import') {
      setSubTab('export');
    }
  }, [isRedis, subTab]);
  const schema = db || conn.databases[0] || (conn.dialect === 'postgres' ? 'public' : conn.dialect === 'sqlite' ? 'main' : 'app_core');

  // --- Subtab 1: Streaming Export ---
  const [expTable, setExpTable] = useState(initialTable || (isRedis ? 'user:10086:profile' : 'orders'));
  const [expSql, setExpSql] = useState(() =>
    isMongo ? `${formatMongoCollRef(initialTable || 'orders')}.find({})` : isRedis ? `SCAN 0 MATCH ${initialTable || '*'} COUNT 200` : `SELECT * FROM ${initialTable || 'orders'}`
  );
  const [expFormat, setExpFormat] = useState<'csv' | 'jsonl' | 'ejson' | 'sql' | 'redis'>(isMongo ? 'ejson' : isRedis ? 'jsonl' : 'csv');
  const [expOutputPath, setExpOutputPath] = useState(() => `${(initialTable || 'orders').replace(/[^\w-]/g, '_')}.${isMongo ? 'ejson' : isRedis ? 'jsonl' : 'csv'}`);
  const [expBusy, setExpBusy] = useState(false);
  const [expMsg, setExpMsg] = useState<string | null>(null);

  // --- Subtab 2: Import + 50-Row Dry-Run ---
  const [impTable, setImpTable] = useState(initialTable || 'orders');
  const [impFormat, setImpFormat] = useState<'auto' | 'csv' | 'jsonl' | 'ejson'>('auto');
  const [impDelimiter, setImpDelimiter] = useState(',');
  const [impPolicy, setImpPolicy] = useState<'isolate' | 'abort'>('isolate');
  const [impContent, setImpContent] = useState(SAMPLE_CSV);
  const [impPreview, setImpPreview] = useState<ImportPreviewResult | null>(null);
  const [impJobRes, setImpJobRes] = useState<ImportJobResult | null>(null);
  const [impBusy, setImpBusy] = useState(false);
  const [impErr, setImpErr] = useState<string | null>(null);

  // --- Subtab 3: Backup & Restore + Zero-Plaintext CLI ---
  const [cliOutput, setCliOutput] = useState('');
  const [cliWithOplog, setCliWithOplog] = useState(true);
  const [cliGzip, setCliGzip] = useState(true);
  const [cliSingleTx, setCliSingleTx] = useState(true);
  const [cliCmdRes, setCliCmdRes] = useState<BackupCommandResult | null>(null);

  const [bakIncludeData, setBakIncludeData] = useState(true);
  const [bakBusy, setBakBusy] = useState(false);
  const [bakBundle, setBakBundle] = useState<LogicalBackupBundle | null>(null);
  const [bakErr, setBakErr] = useState<string | null>(null);

  const [restoreConnId, setRestoreConnId] = useState(conn.id);
  const [restoreTargetSchema, setRestoreTargetSchema] = useState(schema + '_restored');
  const [restoreBundleJson, setRestoreBundleJson] = useState('');
  const [restoreOverwrite, setRestoreOverwrite] = useState(false);
  const [restoreConfirm, setRestoreConfirm] = useState('');
  const [restoreBusy, setRestoreBusy] = useState(false);
  const [restoreRes, setRestoreRes] = useState<LogicalRestoreResult | null>(null);
  const [restoreErr, setRestoreErr] = useState<string | null>(null);

  const runStreamExport = async () => {
    setExpMsg(null);
    setExpBusy(true);
    try {
      if (demoMode) {
        triggerTextDownload(`${expTable || 'export'}.${expFormat}`, SAMPLE_CSV, 'text/csv;charset=utf-8');
        setExpMsg(t('dbaTools.transferDemoExportedMsg', { file: `${expTable || 'export'}.${expFormat}` }));
        return;
      }
      if (isWailsRuntime()) {
        const targetPath = expOutputPath.trim() || `${(expTable || 'export').replace(/[^\w-]/g, '_')}.${expFormat}`;
        let st = await startFileExport({
          connId: conn.id,
          schema,
          sql: expSql,
          tableName: expTable,
          format: expFormat,
          outputPath: targetPath,
          includeBom: expFormat === 'csv',
        });
        while (st.state === 'running') {
          setExpMsg(t('dbaTools.transferStreamWritingMsg', { path: st.outputPath, rows: st.rowsWritten.toLocaleString(locale) }));
          await new Promise((r) => setTimeout(r, 300));
          st = await getExportStatus(st.jobId);
        }
        if (st.state === 'error') {
          throw new Error(st.error || t('dbaTools.transferExportFailedErr'));
        }
        if (st.state === 'cancelled') {
          setExpMsg(t('dbaTools.transferExportCancelledMsg', { path: st.outputPath }));
        } else {
          setExpMsg(t('dbaTools.transferExportDoneMsg', { rows: st.rowsWritten.toLocaleString(locale), path: st.outputPath }));
        }
        return;
      }
      await streamDownloadExport({
        connId: conn.id,
        schema,
        sql: expSql,
        tableName: expTable,
        format: expFormat,
        includeBom: expFormat === 'csv',
      });
      setExpMsg(t('dbaTools.transferStreamDownloadMsg', { file: `${expTable || 'export'}.${expFormat}` }));
    } catch (e) {
      setExpMsg(e instanceof Error ? e.message : String(e));
    } finally {
      setExpBusy(false);
    }
  };

  const runDryRunPreview = async () => {
    setImpErr(null);
    setImpJobRes(null);
    setImpBusy(true);
    try {
      if (demoMode) {
        const lines = impContent.trim().split(/\r?\n/).filter(Boolean);
        const rows = Math.max(0, lines.length - 1);
        const dirty = lines.slice(1).filter((l) => l.includes('bad_int')).length;
        setImpPreview({
          schema,
          table: impTable,
          format: 'csv',
          sampledRows: Math.min(50, rows),
          validRows: Math.max(0, rows - dirty),
          dirtyRows: dirty,
          sourceFields: (lines[0] || '').split(impDelimiter),
          targetColumns: [],
          mappings: [],
          columnStats: [
            { sourceField: 'user_id', targetCol: 'user_id', targetType: 'bigint', passCount: Math.max(0, rows - dirty), failCount: dirty, sampleErrors: dirty ? [t('dbaTools.transferDemoBadIntErr')] : [] },
          ],
          samplePreview: [{ id: 1001, order_no: 'ORD-2026-01', user_id: 8801 }],
          dirtyRowsExport: dirty ? `row,column,value,error\n2,user_id,bad_int,${t('dbaTools.transferDemoDirtyCsvErr')}` : undefined,
        });
        return;
      }
      const pv = await previewImportBackend({
        connId: conn.id,
        schema,
        table: impTable,
        format: impFormat,
        delimiter: impDelimiter,
        content: impContent,
        dirtyPolicy: impPolicy,
      });
      setImpPreview(pv);
    } catch (e) {
      setImpErr(e instanceof Error ? e.message : String(e));
    } finally {
      setImpBusy(false);
    }
  };

  const runFullImport = async () => {
    setImpErr(null);
    setImpBusy(true);
    try {
      if (demoMode) {
        const lines = impContent.trim().split(/\r?\n/).filter(Boolean);
        const total = Math.max(0, lines.length - 1);
        const dirty = lines.slice(1).filter((l) => l.includes('bad_int')).length;
        if (impPolicy === 'abort' && dirty > 0) {
          throw new Error(t('dbaTools.transferDemoAbortDirtyErr'));
        }
        setImpJobRes({
          schema,
          table: impTable,
          totalRows: total,
          insertedRows: total - dirty,
          dirtyRows: dirty,
          dirtyRowsExport: dirty ? `row,column,value,error\n2,user_id,bad_int,${t('dbaTools.transferDemoDirtyCsvErr')}` : undefined,
          durationMs: 42,
        });
        return;
      }
      const job = await startImportBackend({
        connId: conn.id,
        schema,
        table: impTable,
        format: impFormat,
        delimiter: impDelimiter,
        content: impContent,
        mappings: impPreview?.mappings,
        dirtyPolicy: impPolicy,
      });
      onJobTrack?.(job);
      const done = await waitForJob(job, onJobTrack);
      if (done.state === 'failed') {
        setImpErr(done.error || t('dbaTools.transferImportFailedErr'));
      } else {
        setImpJobRes((done.result as ImportJobResult) || null);
      }
    } catch (e) {
      setImpErr(e instanceof Error ? e.message : String(e));
    } finally {
      setImpBusy(false);
    }
  };

  const generateCliCommand = async () => {
    setBakErr(null);
    try {
      if (demoMode) {
        const out = cliOutput || `${schema}_backup.${conn.dialect === 'mongodb' ? 'archive.gz' : 'sql'}`;
        const hostOnly = conn.host.split(':')[0] || conn.host;
        const portPart = conn.host.split(':')[1];
        if (conn.dialect === 'mongodb') {
          const port = portPart || '27017';
          setCliCmdRes({
            engine: conn.dialect,
            backupCommand: `mongodump --host="${hostOnly}" --port=${port} --username="dba" --authenticationDatabase="admin" --db="${schema}" ${cliWithOplog ? '--oplog ' : ''}${cliGzip ? '--gzip ' : ''}--archive="${out}"`,
            restoreCommand: `mongorestore --host="${hostOnly}" --port=${port} --username="dba" --authenticationDatabase="admin" ${cliGzip ? '--gzip ' : ''}--archive="${out}"`,
            notes: [t('dbaTools.transferDemoMongoNote')],
            zeroSecretVerified: true,
          });
        } else if (conn.dialect === 'postgres') {
          const port = portPart || '5432';
          setCliCmdRes({
            engine: conn.dialect,
            backupCommand: `pg_dump --host="${hostOnly}" --port=${port} --username="postgres" --format=custom --no-password --file="${out}" "${schema}"`,
            restoreCommand: `pg_restore --host="${hostOnly}" --port=${port} --username="postgres" --dbname="${schema}_restored" --no-password "${out}"`,
            notes: [t('dbaTools.transferDemoPgNote')],
            zeroSecretVerified: true,
          });
        } else if (conn.dialect === 'redis') {
          const port = portPart || '6379';
          setCliCmdRes({
            engine: conn.dialect,
            backupCommand: `REDISCLI_AUTH="<password>" redis-cli -h ${hostOnly} -p ${port} --rdb "${out.replace(/\.(sql|archive\.gz)$/, '.rdb')}"`,
            restoreCommand: `REDISCLI_AUTH="<password>" redis-cli -h ${hostOnly} -p ${port} --pipe < dump_commands.redis`,
            notes: [t('dbaTools.transferDemoRedisNote')],
            zeroSecretVerified: true,
          });
        } else {
          const port = portPart || '3306';
          setCliCmdRes({
            engine: conn.dialect,
            backupCommand: `mysqldump --host="${hostOnly}" --port=${port} --user="root" --password ${cliSingleTx ? '--single-transaction ' : ''}--routines --triggers "${schema}" > "${out}"`,
            restoreCommand: `mysql --host="${hostOnly}" --port=${port} --user="root" -p "${schema}_restored" < "${out}"`,
            notes: [t('dbaTools.transferDemoMysqlNote')],
            zeroSecretVerified: true,
          });
        }
        return;
      }
      const res = await buildBackupCommandBackend({
        connId: conn.id,
        schema,
        outputPath: cliOutput || undefined,
        withOplog: cliWithOplog,
        gzip: cliGzip,
        singleTx: cliSingleTx,
      });
      setCliCmdRes(res);
    } catch (e) {
      setBakErr(e instanceof Error ? e.message : String(e));
    }
  };

  const runLogicalBackup = async () => {
    setBakErr(null);
    setBakBusy(true);
    try {
      if (demoMode) {
        setBakBundle({
          format: 'tablefold-logical-backup/v1',
          backupId: `demo-bak-${Date.now()}`,
          engine: conn.dialect,
          sourceSchema: schema,
          createdAt: new Date().toISOString(),
          includeData: bakIncludeData,
          rowCount: 1280,
          tables: [{ name: 'orders' }, { name: 'order_items' }],
          views: [{ name: 'v_recent_orders' }],
          triggers: [],
        });
        return;
      }
      const job = await startLogicalBackupBackend({
        connId: conn.id,
        schema,
        includeData: bakIncludeData,
      });
      onJobTrack?.(job);
      const done = await waitForJob(job, onJobTrack);
      if (done.state === 'failed') {
        setBakErr(done.error || t('dbaTools.transferBackupFailedErr'));
      } else {
        setBakBundle((done.result as LogicalBackupBundle) || null);
      }
    } catch (e) {
      setBakErr(e instanceof Error ? e.message : String(e));
    } finally {
      setBakBusy(false);
    }
  };

  const downloadBackupBundle = async () => {
    if (!bakBundle) return;
    if (demoMode) {
      const json = JSON.stringify(bakBundle, null, 2);
      setRestoreBundleJson(json);
      triggerTextDownload(`${bakBundle.backupId}.tfbak.json`, json, 'application/json;charset=utf-8');
      return;
    }
    const raw = await getLogicalBackupJsonBackend(bakBundle.backupId);
    setRestoreBundleJson(raw);
    triggerTextDownload(`${bakBundle.backupId}.tfbak.json`, raw, 'application/json;charset=utf-8');
  };

  const runLogicalRestore = async () => {
    setRestoreErr(null);
    setRestoreBusy(true);
    try {
      if (demoMode) {
        setRestoreRes({
          targetSchema: restoreTargetSchema,
          restoredTables: bakBundle?.tables?.length ?? 2,
          restoredViews: bakBundle?.views?.length ?? 1,
          restoredTriggers: bakBundle?.triggers?.length ?? 0,
          restoredRows: bakBundle?.rowCount ?? 1280,
          durationMs: 95,
        });
        return;
      }
      const job = await startLogicalRestoreBackend({
        connId: restoreConnId,
        targetSchema: restoreTargetSchema,
        backupId: restoreBundleJson.trim() ? undefined : bakBundle?.backupId,
        bundleJson: restoreBundleJson.trim() || undefined,
        overwrite: restoreOverwrite,
        confirmText: restoreConfirm,
      });
      onJobTrack?.(job);
      const done = await waitForJob(job, onJobTrack);
      if (done.state === 'failed') {
        setRestoreErr(done.error || t('dbaTools.transferRestoreFailedErr'));
      } else {
        setRestoreRes((done.result as LogicalRestoreResult) || null);
      }
    } catch (e) {
      setRestoreErr(e instanceof Error ? e.message : String(e));
    } finally {
      setRestoreBusy(false);
    }
  };

  const targetConnObj = connections.find((c) => c.id === restoreConnId) || conn;

  return (
    <div style={{ padding: 16, display: 'flex', flexDirection: 'column', gap: 12, overflowY: 'auto', height: '100%' }}>
      <div className="card">
        <div className="card-head" style={{ marginBottom: 8 }}>
          <div style={{ display: 'flex', alignItems: 'center', gap: 10 }}>
            <Icon name="download" size={16} />
            <h2 className="card-title">{t('dbaTools.transferTitle')}</h2>
            <span className={`env-tag env-${conn.env}`}>{conn.env}</span>
            <span className="card-sub">{conn.name} · {schema}</span>
          </div>
          <div style={{ display: 'flex', gap: 6 }}>
            <button className={`btn sm ${subTab === 'export' ? 'primary' : ''}`} onClick={() => setSubTab('export')}>
              {t('dbaTools.transferTabExport')}
            </button>
            {!isRedis && (
              <button className={`btn sm ${subTab === 'import' ? 'primary' : ''}`} onClick={() => setSubTab('import')}>
                {t('dbaTools.transferTabImport')}
              </button>
            )}
            <button className={`btn sm ${subTab === 'backup' ? 'primary' : ''}`} onClick={() => setSubTab('backup')}>
              {t('dbaTools.transferTabBackup')}
            </button>
          </div>
        </div>
      </div>

      {/* Subtab 1: Streaming Export */}
      {subTab === 'export' && (
        <div className="card" style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
          <div className="card-head">
            <span className="card-title">{t('dbaTools.transferExportTitle')}</span>
          </div>
          <div style={{ display: 'flex', gap: 10, flexWrap: 'wrap' }}>
            <label style={{ fontSize: 12.5 }}>
              {t('dbaTools.transferFilenamePrefixLabel')}
              <input value={expTable} onChange={(e) => setExpTable(e.target.value)} style={{ marginLeft: 6, height: 28, padding: '0 8px' }} />
            </label>
            <label style={{ fontSize: 12.5 }}>
              {t('dbaTools.transferExportFormatLabel')}
              <select
                value={expFormat}
                onChange={(e) => {
                  const nextFmt = e.target.value as typeof expFormat;
                  setExpFormat(nextFmt);
                  setExpOutputPath((prev) => prev.replace(/\.(csv|jsonl|ejson|sql|redis)$/i, '') + '.' + nextFmt);
                }}
                style={{ marginLeft: 6, height: 28, padding: '0 8px' }}
              >
                <option value="csv">{t('dbaTools.transferFormatCsv')}</option>
                <option value="jsonl">{t('dbaTools.transferFormatJsonl')}</option>
                {isMongo && <option value="ejson">{t('dbaTools.transferFormatEjson')}</option>}
                {isRedis && <option value="redis">{t('dbaTools.transferFormatRedis')}</option>}
                {!isMongo && !isRedis && <option value="sql">{t('dbaTools.transferFormatSql')}</option>}
              </select>
            </label>
            {isWailsRuntime() && (
              <label style={{ fontSize: 12.5 }}>
                {t('dbaTools.transferOutputPathLabel')}
                <input
                  value={expOutputPath}
                  onChange={(e) => setExpOutputPath(e.target.value)}
                  style={{ marginLeft: 6, height: 28, width: 220, padding: '0 8px' }}
                />
              </label>
            )}
          </div>
          <textarea
            rows={4}
            value={expSql}
            onChange={(e) => setExpSql(e.target.value)}
            style={{ width: '100%', fontFamily: 'var(--mono)', fontSize: 12.5, padding: 8 }}
          />
          <div style={{ display: 'flex', gap: 10, alignItems: 'center' }}>
            <button className="btn primary" disabled={expBusy} onClick={() => void runStreamExport()}>
              <Icon name="download" size={14} /> {expBusy ? t('dbaTools.transferExportingBtn') : t('dbaTools.transferStartDownloadBtn')}
            </button>
            {expMsg && <span style={{ fontSize: 12.5, color: 'var(--muted)' }}>{expMsg}</span>}
          </div>
        </div>
      )}

      {/* Subtab 2: Import + 50-row Dry-Run */}
      {subTab === 'import' && (
        <div style={{ display: 'flex', flexDirection: 'column', gap: 12 }}>
          <div className="card" style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
            <div className="card-head">
              <span className="card-title">{t('dbaTools.transferImpStep1Title')}</span>
              {conn.readOnly && <span style={{ color: 'var(--danger)', fontSize: 12 }}>{t('dbaTools.transferImpReadOnlyWarn')}</span>}
            </div>
            <div style={{ display: 'flex', flexWrap: 'wrap', gap: 10, alignItems: 'center' }}>
              <label style={{ fontSize: 12.5 }}>
                {t('dbaTools.transferImpTargetLabel')}
                <input value={impTable} onChange={(e) => setImpTable(e.target.value)} style={{ marginLeft: 6, height: 28, width: 150, padding: '0 8px' }} />
              </label>
              <label style={{ fontSize: 12.5 }}>
                {t('dbaTools.transferImpFormatLabel')}
                <select value={impFormat} onChange={(e) => setImpFormat(e.target.value as typeof impFormat)} style={{ marginLeft: 6, height: 28, padding: '0 8px' }}>
                  <option value="auto">{t('dbaTools.transferImpFormatAuto')}</option>
                  <option value="csv">CSV</option>
                  <option value="jsonl">JSONL</option>
                  <option value="ejson">{t('dbaTools.transferImpFormatEjson')}</option>
                </select>
              </label>
              <label style={{ fontSize: 12.5 }}>
                {t('dbaTools.transferImpDelimLabel')}
                <select value={impDelimiter} onChange={(e) => setImpDelimiter(e.target.value)} style={{ marginLeft: 6, height: 28, padding: '0 8px' }}>
                  <option value=",">{t('dbaTools.transferImpDelimComma')}</option>
                  <option value="\t">{t('dbaTools.transferImpDelimTab')}</option>
                  <option value=";">{t('dbaTools.transferImpDelimSemi')}</option>
                </select>
              </label>
              <label style={{ fontSize: 12.5 }}>
                {t('dbaTools.transferImpPolicyLabel')}
                <select value={impPolicy} onChange={(e) => setImpPolicy(e.target.value as 'isolate' | 'abort')} style={{ marginLeft: 6, height: 28, padding: '0 8px' }}>
                  <option value="isolate">{t('dbaTools.transferImpPolicyIsolate')}</option>
                  <option value="abort">{t('dbaTools.transferImpPolicyAbort')}</option>
                </select>
              </label>
              <label className="btn sm" style={{ cursor: 'pointer' }}>
                {t('dbaTools.transferImpChooseFileBtn')}
                <input
                  type="file"
                  accept=".csv,.tsv,.jsonl,.json,.txt"
                  style={{ display: 'none' }}
                  onChange={async (e) => {
                    const f = e.target.files?.[0];
                    if (f) setImpContent(await f.text());
                  }}
                />
              </label>
            </div>
            <textarea
              rows={6}
              value={impContent}
              onChange={(e) => setImpContent(e.target.value)}
              placeholder={t('dbaTools.transferImpPlaceholder')}
              style={{ width: '100%', fontFamily: 'var(--mono)', fontSize: 12, padding: 8 }}
            />
            <div style={{ display: 'flex', gap: 8, alignItems: 'center' }}>
              <button className="btn primary" disabled={impBusy || !impTable.trim() || !impContent.trim()} onClick={() => void runDryRunPreview()}>
                <Icon name="check" size={14} /> {t('dbaTools.transferImpDryRunBtn')}
              </button>
              <button
                className="btn"
                disabled={impBusy || conn.readOnly || !impTable.trim() || !impContent.trim()}
                onClick={() => void runFullImport()}
              >
                <Icon name="play" size={14} /> {t('dbaTools.transferImpRunBtn')}
              </button>
              {impErr && <span style={{ color: 'var(--danger)', fontSize: 12.5 }}>{impErr}</span>}
            </div>
          </div>

          {impPreview && (
            <div className="card">
              <div className="card-head">
                <span className="card-title">
                  {t('dbaTools.transferImpReportTitle', {
                    sampled: impPreview.sampledRows,
                    valid: impPreview.validRows,
                    dirty: impPreview.dirtyRows,
                  })}
                </span>
                {impPreview.dirtyRowsExport && (
                  <button
                    className="btn sm"
                    onClick={() => triggerTextDownload(`${impTable}_dirty_rows.csv`, impPreview.dirtyRowsExport!, 'text/csv;charset=utf-8')}
                  >
                    <Icon name="download" size={13} /> {t('dbaTools.transferImpDownloadDirtyBtn')}
                  </button>
                )}
              </div>
              <table className="table">
                <thead>
                  <tr>
                    <th>{t('dbaTools.transferImpColSource')}</th>
                    <th>{t('dbaTools.transferImpColTarget')}</th>
                    <th>{t('dbaTools.transferImpColType')}</th>
                    <th className="num">{t('dbaTools.transferImpColPass')}</th>
                    <th className="num">{t('dbaTools.transferImpColFail')}</th>
                    <th>{t('dbaTools.transferImpColSampleErr')}</th>
                  </tr>
                </thead>
                <tbody>
                  {(impPreview.columnStats ?? []).map((cs, i) => (
                    <tr key={i}>
                      <td><code>{cs.sourceField}</code></td>
                      <td><code>{cs.targetCol}</code></td>
                      <td>{cs.targetType || '-'}</td>
                      <td className="num" style={{ color: '#30a46c' }}>{cs.passCount}</td>
                      <td className="num" style={{ color: cs.failCount > 0 ? 'var(--danger)' : 'var(--muted)' }}>{cs.failCount}</td>
                      <td style={{ fontSize: 11.5, color: cs.failCount > 0 ? 'var(--danger)' : 'var(--muted)' }}>
                        {cs.sampleErrors?.join('; ') || t('dbaTools.transferImpAllPassed')}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}

          {impJobRes && (
            <div className="card" style={{ borderColor: 'rgba(48, 164, 108, 0.4)' }}>
              <div className="card-head" style={{ marginBottom: 4 }}>
                <span className="card-title">{t('dbaTools.transferImpDoneTitle', { ms: impJobRes.durationMs })}</span>
                {impJobRes.dirtyRowsExport && (
                  <button
                    className="btn sm"
                    onClick={() => triggerTextDownload(`${impTable}_failed_rows.csv`, impJobRes.dirtyRowsExport!, 'text/csv;charset=utf-8')}
                  >
                    {t('dbaTools.transferImpDownloadFailedBtn')}
                  </button>
                )}
              </div>
              <div style={{ fontSize: 12.5 }}>
                {t('dbaTools.transferImpTotalRows')} <b>{impJobRes.totalRows}</b> · {t('dbaTools.transferImpInsertedRows')} <b>{impJobRes.insertedRows}</b> · {t('dbaTools.transferImpDirtyRows')} <b>{impJobRes.dirtyRows}</b>
              </div>
            </div>
          )}
        </div>
      )}

      {/* Subtab 3: Logical Backup/Restore + Zero-Plaintext CLI */}
      {subTab === 'backup' && (
        <div style={{ display: 'flex', flexDirection: 'column', gap: 12 }}>
          {/* Pure Go Built-in Logical Backup & Restore (SQL / Mongo only) */}
          {!isRedis && (
          <div className="card" style={{ display: 'flex', flexDirection: 'column', gap: 12 }}>
            <div className="card-head" style={{ marginBottom: 0 }}>
              <span className="card-title">{t('dbaTools.transferBakTitle')}</span>
              <span className="card-sub">{t('dbaTools.transferBakSubtitle')}</span>
            </div>
            <div style={{ display: 'flex', flexWrap: 'wrap', gap: 10, alignItems: 'center' }}>
              <label style={{ display: 'flex', alignItems: 'center', gap: 6, fontSize: 12.5 }}>
                <input type="checkbox" checked={bakIncludeData} onChange={(e) => setBakIncludeData(e.target.checked)} />
                <span>{t('dbaTools.transferBakIncludeData')}</span>
              </label>
              <button className="btn primary sm" disabled={bakBusy} onClick={() => void runLogicalBackup()}>
                <Icon name="download" size={13} /> {bakBusy ? t('dbaTools.transferBakExportingBtn') : t('dbaTools.transferBakRunBtn', { conn: conn.name, schema })}
              </button>
              {bakBundle && (
                <button className="btn sm" onClick={() => void downloadBackupBundle()}>
                  <Icon name="download" size={13} /> {t('dbaTools.transferBakDownloadBtn', { id: bakBundle.backupId, tables: bakBundle.tables?.length ?? 0, rows: bakBundle.rowCount.toLocaleString(locale) })}
                </button>
              )}
              {bakErr && <span style={{ color: 'var(--danger)', fontSize: 12 }}>{bakErr}</span>}
            </div>

            <div style={{ borderTop: '1px solid var(--border)', paddingTop: 10, display: 'flex', flexDirection: 'column', gap: 8 }}>
              <div style={{ fontWeight: 600, fontSize: 12.5 }}>{t('dbaTools.transferRestoreHeader')}</div>
              <div style={{ display: 'flex', flexWrap: 'wrap', gap: 10, alignItems: 'center' }}>
                <label style={{ fontSize: 12.5 }}>
                  {t('dbaTools.transferRestoreTargetConn')}
                  <select value={restoreConnId} onChange={(e) => setRestoreConnId(e.target.value)} style={{ marginLeft: 6, height: 28, padding: '0 8px' }}>
                    {connections.map((c) => (
                      <option key={c.id} value={c.id}>
                        [{c.env}] {c.name} ({c.dialect})
                      </option>
                    ))}
                  </select>
                </label>
                <label style={{ fontSize: 12.5 }}>
                  {t('dbaTools.transferRestoreTargetSchema')}
                  <input value={restoreTargetSchema} onChange={(e) => setRestoreTargetSchema(e.target.value)} style={{ marginLeft: 6, height: 28, width: 160, padding: '0 8px' }} />
                </label>
                <label style={{ display: 'flex', alignItems: 'center', gap: 6, fontSize: 12.5 }}>
                  <input type="checkbox" checked={restoreOverwrite} onChange={(e) => setRestoreOverwrite(e.target.checked)} />
                  <span>{t('dbaTools.transferRestoreOverwrite')}</span>
                </label>
                <label className="btn sm" style={{ cursor: 'pointer' }}>
                  {t('dbaTools.transferRestoreLoadFileBtn')}
                  <input
                    type="file"
                    accept=".json,.tfbak.json"
                    style={{ display: 'none' }}
                    onChange={async (e) => {
                      const f = e.target.files?.[0];
                      if (f) setRestoreBundleJson(await f.text());
                    }}
                  />
                </label>
              </div>
              {(targetConnObj.env === 'PROD' || restoreOverwrite) && (
                <label style={{ fontSize: 12.5, color: 'var(--danger)' }}>
                  {t('dbaTools.transferRestoreConfirmLabel')}<code>{targetConnObj.name}</code>{t('dbaTools.transferRestoreConfirmSuffix')}
                  <input
                    value={restoreConfirm}
                    onChange={(e) => setRestoreConfirm(e.target.value)}
                    placeholder={targetConnObj.name}
                    style={{ marginLeft: 8, height: 26, width: 180, padding: '0 8px' }}
                  />
                </label>
              )}
              <div style={{ display: 'flex', gap: 8, alignItems: 'center', flexWrap: 'wrap' }}>
                <button
                  className="btn danger sm"
                  disabled={restoreBusy || (!bakBundle && !restoreBundleJson.trim())}
                  onClick={() => void runLogicalRestore()}
                >
                  <Icon name="refresh" size={13} /> {restoreBusy ? t('dbaTools.transferRestoreBusyBtn') : t('dbaTools.transferRestoreRunBtn')}
                </button>
                {onOpenSchemaDiff && (
                  <button className="btn sm" onClick={() => onOpenSchemaDiff()}>
                    <Icon name="route" size={13} /> {t('dbaTools.transferRestoreOpenDiffBtn')}
                  </button>
                )}
                {restoreErr && <span style={{ color: 'var(--danger)', fontSize: 12 }}>{restoreErr}</span>}
              </div>
              {restoreRes && (
                <div style={{ fontSize: 12.5, color: '#30a46c' }}>
                  {t('dbaTools.transferRestoreDone', {
                    schema: restoreRes.targetSchema,
                    tables: restoreRes.restoredTables,
                    views: restoreRes.restoredViews,
                    triggers: restoreRes.restoredTriggers,
                    rows: restoreRes.restoredRows.toLocaleString(locale),
                    ms: restoreRes.durationMs,
                  })}
                </div>
              )}
            </div>
          </div>
          )}

          {/* Zero-Plaintext Native CLI Generator */}
          <div className="card" style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
            <div className="card-head" style={{ marginBottom: 0 }}>
              <span className="card-title">{t('dbaTools.transferCliTitle')}</span>
              <span className="card-sub">{t('dbaTools.transferCliSubtitle')}</span>
            </div>
            <div style={{ display: 'flex', flexWrap: 'wrap', gap: 10, alignItems: 'center' }}>
              <label style={{ fontSize: 12.5 }}>
                {t('dbaTools.transferCliOutputPathLabel')}
                <input value={cliOutput} onChange={(e) => setCliOutput(e.target.value)} placeholder={t('dbaTools.transferCliOutputPlaceholder')} style={{ marginLeft: 6, height: 28, width: 190, padding: '0 8px' }} />
              </label>
              {!isRedis && (
                <label style={{ display: 'flex', alignItems: 'center', gap: 6, fontSize: 12.5 }}>
                  <input type="checkbox" checked={cliSingleTx} onChange={(e) => setCliSingleTx(e.target.checked)} />
                  <span>{t('dbaTools.transferCliSingleTx')}</span>
                </label>
              )}
              {!isRedis && (
                <label style={{ display: 'flex', alignItems: 'center', gap: 6, fontSize: 12.5 }}>
                  <input type="checkbox" checked={cliWithOplog} onChange={(e) => setCliWithOplog(e.target.checked)} />
                  <span>{t('dbaTools.transferCliMongoOplog')}</span>
                </label>
              )}
              {!isRedis && (
                <label style={{ display: 'flex', alignItems: 'center', gap: 6, fontSize: 12.5 }}>
                  <input type="checkbox" checked={cliGzip} onChange={(e) => setCliGzip(e.target.checked)} />
                  <span>{t('dbaTools.transferCliGzip')}</span>
                </label>
              )}
              <button className="btn primary sm" onClick={() => void generateCliCommand()}>
                {t('dbaTools.transferCliGenerateBtn')}
              </button>
            </div>
            {cliCmdRes && (
              <div style={{ display: 'flex', flexDirection: 'column', gap: 8 }}>
                <div>
                  <div style={{ fontSize: 12, color: 'var(--muted)', marginBottom: 4 }}>{t('dbaTools.transferCliBackupLabel')}</div>
                  <div style={{ display: 'flex', gap: 8, alignItems: 'center' }}>
                    <code style={{ flex: 1, padding: '6px 10px', background: 'var(--bg)', borderRadius: 6, fontSize: 12, overflowX: 'auto' }}>
                      {cliCmdRes.backupCommand}
                    </code>
                    <button className="btn sm" onClick={() => onCopy(cliCmdRes.backupCommand, t('dbaTools.transferCliCopyBackupWhat'))}>
                      <Icon name="copy" size={12} /> {t('dbaTools.transferCliCopyBtn')}
                    </button>
                  </div>
                </div>
                <div>
                  <div style={{ fontSize: 12, color: 'var(--muted)', marginBottom: 4 }}>{t('dbaTools.transferCliRestoreLabel')}</div>
                  <div style={{ display: 'flex', gap: 8, alignItems: 'center' }}>
                    <code style={{ flex: 1, padding: '6px 10px', background: 'var(--bg)', borderRadius: 6, fontSize: 12, overflowX: 'auto' }}>
                      {cliCmdRes.restoreCommand}
                    </code>
                    <button className="btn sm" onClick={() => onCopy(cliCmdRes.restoreCommand, t('dbaTools.transferCliCopyRestoreWhat'))}>
                      <Icon name="copy" size={12} /> {t('dbaTools.transferCliCopyBtn')}
                    </button>
                  </div>
                </div>
                {cliCmdRes.notes && (
                  <ul style={{ margin: 0, paddingLeft: 18, fontSize: 12, color: 'var(--muted)' }}>
                    {cliCmdRes.notes.map((n, i) => <li key={i}>{n}</li>)}
                  </ul>
                )}
              </div>
            )}
          </div>
        </div>
      )}
    </div>
  );
}
