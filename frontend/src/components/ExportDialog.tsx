import { useEffect, useState } from 'react';
import { Icon } from './Icon';
import {
  type Dialect,
  type ExportStatus,
  cancelExport,
  getExportStatus,
  isWailsRuntime,
  startFileExport,
  streamDownloadExport,
} from '../api/client';
import { formatBytes } from '../demo/catalog';
import { useI18n } from '../i18n';

interface ExportDialogProps {
  connId: string;
  schema: string;
  sql: string;
  tableName?: string;
  dialect?: Dialect;
  demoMode: boolean;
  onClose: () => void;
}

export function ExportDialog({ connId, schema, sql, tableName, dialect, demoMode, onClose }: ExportDialogProps) {
  const { locale, t } = useI18n();
  const isMongo = dialect === 'mongodb';
  const isRedis = dialect === 'redis';
  const [format, setFormat] = useState<'csv' | 'jsonl' | 'ejson' | 'json' | 'sql' | 'redis'>(() => (isMongo ? 'ejson' : isRedis ? 'jsonl' : 'csv'));
  const [includeBom, setIncludeBom] = useState(true);
  const [outputPath, setOutputPath] = useState(() => `${(tableName || 'tablefold_export').replace(/[^\w-]/g, '_')}.${isMongo ? 'ejson' : isRedis ? 'jsonl' : 'csv'}`);
  const [maxRows, setMaxRows] = useState(0);
  const [status, setStatus] = useState<ExportStatus | null>(null);
  const [running, setRunning] = useState(false);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    setOutputPath((prev) => prev.replace(/\.(csv|jsonl|ejson|json|sql|redis)$/i, '') + '.' + format);
  }, [format]);

  useEffect(() => {
    if (!status || status.state !== 'running') return;
    const timer = setInterval(async () => {
      try {
        const next = await getExportStatus(status.jobId);
        setStatus(next);
        if (next.state !== 'running') setRunning(false);
      } catch {
        clearInterval(timer);
      }
    }, 500);
    return () => clearInterval(timer);
  }, [status]);

  const handleStart = async () => {
    if (demoMode) {
      setError(t('modals.expDemoError'));
      return;
    }
    setError(null);
    setRunning(true);
    try {
      if (!isWailsRuntime()) {
        // Headless web mode: stream directly as browser file download without writing temp disk files.
        await streamDownloadExport({ connId, schema, sql, tableName, format, includeBom, maxRows });
        setStatus({
          jobId: 'stream',
          state: 'done',
          rowsWritten: 0,
          bytesWritten: 0,
          outputPath: `${tableName || 'export'}.${format}`,
          elapsedMs: 0,
        });
        setRunning(false);
      } else {
        const st = await startFileExport({ connId, schema, sql, tableName, format, outputPath, includeBom, maxRows });
        setStatus(st);
      }
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
      setRunning(false);
    }
  };

  return (
    <div className="scrim" onMouseDown={(e) => e.target === e.currentTarget && !running && onClose()}>
      <div className="dialog confirm" role="dialog" aria-label={t('modals.expDialogAria')}>
        <div className="modal-head">
          <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
            <Icon name="download" size={16} style={{ color: 'var(--accent-text)' }} />
            <h2>{t('modals.expDialogTitle')}</h2>
          </div>
          <button className="icon-btn" onClick={onClose} aria-label={t('modals.connCloseAria')}>
            <Icon name="x" size={16} />
          </button>
        </div>

        <div className="confirm-body">
          <div className="form-grid">
            <label>
              {t('modals.expFormatLabel')}
              <select className="select" value={format} onChange={(e) => setFormat(e.target.value as typeof format)} disabled={running}>
                <option value="csv">{t('modals.expFormatCsv')}</option>
                {isMongo && <option value="ejson">{t('modals.expFormatEjson')}</option>}
                <option value="jsonl">{t('modals.expFormatJsonl')}</option>
                <option value="json">{t('modals.expFormatJson')}</option>
                {isRedis && <option value="redis">{t('modals.expFormatRedis')}</option>}
                {!isMongo && !isRedis && <option value="sql">{t('modals.expFormatSql')}</option>}
              </select>
            </label>
            <label>
              {t('modals.expMaxRowsLabel')}
              <input className="field mono" type="number" min={0} value={maxRows} onChange={(e) => setMaxRows(Number(e.target.value))} disabled={running} />
            </label>
            {isWailsRuntime() && (
              <label style={{ gridColumn: '1 / -1' }}>
                {t('modals.expOutputPathLabel')}
                <input className="field mono" value={outputPath} onChange={(e) => setOutputPath(e.target.value)} disabled={running} />
              </label>
            )}
          </div>

          {format === 'csv' && (
            <label className="check-row">
              <input type="checkbox" checked={includeBom} onChange={(e) => setIncludeBom(e.target.checked)} disabled={running} />
              <span>{t('modals.expIncludeBom')}</span>
            </label>
          )}

          <pre style={{ maxHeight: 100 }}>{sql}</pre>

          {status && (
            <div className={`notice ${status.state === 'error' ? 'error' : status.state === 'done' ? 'ok' : ''}`}>
              <Icon name={status.state === 'done' ? 'check' : status.state === 'error' ? 'error' : 'clock'} size={14} />
              {status.state === 'running' &&
                t('modals.expStateRunning', { rows: status.rowsWritten.toLocaleString(locale), bytes: formatBytes(status.bytesWritten) })}
              {status.state === 'done' &&
                `${t('modals.expStateDone')}${status.rowsWritten > 0 ? t('modals.expStateDoneMetrics', { rows: status.rowsWritten.toLocaleString(locale), bytes: formatBytes(status.bytesWritten) }) : ''}${status.outputPath}`}
              {status.state === 'cancelled' && t('modals.expStateCancelled', { rows: status.rowsWritten.toLocaleString(locale) })}
              {status.state === 'error' && t('modals.expStateError', { error: status.error ?? '' })}
            </div>
          )}

          {error && (
            <div className="notice error">
              <Icon name="error" size={14} />
              {error}
            </div>
          )}

          <div className="confirm-actions">
            {running && status?.jobId && status.jobId !== 'stream' && (
              <button className="btn danger" onClick={() => void cancelExport(status.jobId)}>
                {t('modals.expAbortBtn')}
              </button>
            )}
            <button className="btn ghost" onClick={onClose}>
              {t('modals.expCloseBtn')}
            </button>
            <button className="btn primary" onClick={handleStart} disabled={running}>
              {running ? t('modals.expExportingBtn') : t('modals.expStartBtn')}
            </button>
          </div>
        </div>
      </div>
    </div>
  );
}
