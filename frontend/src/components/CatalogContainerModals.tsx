import { useCallback, useEffect, useMemo, useState } from 'react';
import { Icon } from './Icon';
import {
  type CatalogContainerDetail,
  type CreateCatalogContainerRequest,
  applyPlanBackend,
  inspectCatalogContainerBackend,
  planCreateCatalogContainerBackend,
  waitForJob,
} from '../api/client';
import { type ConnectionInfo, formatBytes } from '../demo/catalog';
import { isMySQLFamily } from '../lib/cell';
import { getT, useI18n } from '../i18n';
import type { CatalogPath, Job } from '../types';

function quotePGIdent(id: string): string {
  return `"${id.replace(/"/g, '""')}"`;
}

function quoteMySQLIdent(id: string): string {
  return `\`${id.replace(/`/g, '``')}\``;
}

function escapeSQLStr(s: string): string {
  return s.replace(/'/g, "''");
}

function buildDemoContainerDetail(conn: ConnectionInfo, path: CatalogPath): CatalogContainerDetail {
  const t = getT();
  const isSchema = conn.dialect === 'postgres' && (path.kind === 'schema' || Boolean(path.namespace));
  const catalog = path.catalog || conn.defaultDatabase || conn.databases[0] || 'main';
  const namespace = isSchema ? path.namespace || path.name || 'public' : undefined;
  const displayName = isSchema ? `${catalog}/${namespace}` : catalog;

  if (conn.dialect === 'postgres') {
    if (isSchema) {
      return {
        engine: 'postgres',
        kind: 'schema',
        catalog,
        namespace,
        displayName,
        owner: 'postgres',
        encoding: 'UTF8',
        collation: 'en_US.UTF-8',
        sizeBytes: 420 * 1024 * 1024,
        tableCount: 14,
        viewCount: 3,
        matViewCount: 1,
        routineCount: 6,
        sequenceCount: 4,
        triggerCount: 2,
        indexCount: 28,
        properties: [
          { key: 'database', label: t('explorer.createTargetPgDbLabel'), value: catalog, mono: true },
          { key: 'schema', label: 'Schema', value: namespace!, mono: true },
          { key: 'owner', label: 'Owner', value: 'postgres', mono: true },
          { key: 'encoding', label: 'Encoding', value: 'UTF8', mono: true },
          { key: 'collation', label: 'LC_COLLATE', value: 'en_US.UTF-8', mono: true },
        ],
        createSql: `CREATE SCHEMA IF NOT EXISTS ${quotePGIdent(namespace!)}\n  AUTHORIZATION "postgres";`,
        inspectedAt: new Date().toISOString(),
        durationMs: 12,
      };
    }
    return {
      engine: 'postgres',
      kind: 'database',
      catalog,
      displayName,
      owner: 'postgres',
      encoding: 'UTF8',
      collation: 'en_US.UTF-8',
      ctype: 'en_US.UTF-8',
      tablespace: 'pg_default',
      connLimit: -1,
      activeBackends: 6,
      sizeBytes: 1.84 * 1024 ** 3,
      tableCount: 28,
      viewCount: 5,
      matViewCount: 2,
      routineCount: 11,
      sequenceCount: 9,
      schemaCount: 3,
      properties: [
        { key: 'database', label: 'Database', value: catalog, mono: true },
        { key: 'owner', label: 'Owner', value: 'postgres', mono: true },
        { key: 'encoding', label: 'Encoding', value: 'UTF8', mono: true },
        { key: 'collation', label: 'LC_COLLATE', value: 'en_US.UTF-8', mono: true },
        { key: 'ctype', label: 'LC_CTYPE', value: 'en_US.UTF-8', mono: true },
        { key: 'tablespace', label: 'Tablespace', value: 'pg_default', mono: true },
      ],
      children: [
        { name: 'public', kind: 'schema', owner: 'postgres', tableCount: 18, extra: '3 views · 4 seq' },
        { name: 'analytics', kind: 'schema', owner: 'bi_role', tableCount: 7, extra: '2 views' },
        { name: 'archive', kind: 'schema', owner: 'postgres', tableCount: 3 },
      ],
      extensions: [
        { name: 'plpgsql', kind: 'extension', extra: 'v1.0 (pg_catalog)' },
        { name: 'pg_stat_statements', kind: 'extension', extra: 'v1.10 (public)' },
      ],
      createSql: `CREATE DATABASE ${quotePGIdent(catalog)}\n  WITH OWNER = "postgres"\n       ENCODING = 'UTF8'\n       LC_COLLATE = 'en_US.UTF-8'\n       LC_CTYPE = 'en_US.UTF-8'\n       TABLESPACE = "pg_default"\n       CONNECTION LIMIT = -1;`,
      inspectedAt: new Date().toISOString(),
      durationMs: 18,
    };
  }

  if (conn.dialect === 'mongodb') {
    return {
      engine: 'mongodb',
      kind: 'database',
      catalog,
      displayName,
      sizeBytes: 680 * 1024 ** 2,
      dataBytes: 512 * 1024 ** 2,
      indexBytes: 168 * 1024 ** 2,
      tableCount: 12,
      viewCount: 1,
      indexCount: 27,
      objectCount: 1_240_500,
      properties: [
        { key: 'database', label: 'Database', value: catalog, mono: true },
        { key: 'dataBytes', label: 'Data Size', value: formatBytes(512 * 1024 ** 2) },
        { key: 'indexBytes', label: 'Index Size', value: formatBytes(168 * 1024 ** 2) },
      ],
      createSql: `// MongoDB Database: ${catalog}\nuse ${catalog}\ndb.stats();`,
      inspectedAt: new Date().toISOString(),
      durationMs: 14,
    };
  }

  if (conn.dialect === 'redis') {
    return {
      engine: 'redis',
      kind: 'database',
      catalog,
      displayName,
      sizeBytes: 2.21 * 1024 ** 2,
      tableCount: 230,
      viewCount: 0,
      indexCount: 180,
      properties: [
        { key: 'database', label: 'Database', value: catalog, mono: true },
        { key: 'mode', label: 'Topology', value: 'standalone', mono: true },
        { key: 'keys', label: 'Keys', value: '230', mono: true },
        { key: 'expires', label: 'With TTL', value: '180', mono: true },
        { key: 'immortalPct', label: 'No-TTL %', value: '21.7%', mono: true },
        { key: 'avgTtl', label: 'Avg TTL', value: '6h 12m', mono: true },
        { key: 'used_memory', label: 'Used Memory', value: '2.21 MB', mono: true },
        { key: 'peak_memory', label: 'Peak Memory', value: '3.45 MB', mono: true },
      ],
      createSql: `SELECT ${catalog.replace(/^db/, '') || '0'}\nINFO keyspace`,
      inspectedAt: new Date().toISOString(),
      durationMs: 4,
    };
  }

  if (conn.dialect === 'sqlite') {
    return {
      engine: 'sqlite',
      kind: 'database',
      catalog,
      displayName,
      encoding: 'UTF-8',
      sizeBytes: 42 * 1024 ** 2,
      freeBytes: 3.1 * 1024 ** 2,
      tableCount: 9,
      viewCount: 2,
      indexCount: 14,
      triggerCount: 3,
      properties: [
        { key: 'alias', label: 'Alias', value: catalog, mono: true },
        { key: 'filePath', label: 'File', value: conn.host || 'demo.db', mono: true },
        { key: 'encoding', label: 'Encoding', value: 'UTF-8', mono: true },
        { key: 'journalMode', label: 'Journal Mode', value: 'wal', mono: true },
      ],
      createSql: `-- SQLite ${catalog}\nPRAGMA encoding; -- UTF-8\nPRAGMA journal_mode; -- wal`,
      inspectedAt: new Date().toISOString(),
      durationMs: 5,
    };
  }

  return {
    engine: conn.dialect,
    kind: 'database',
    catalog,
    displayName,
    encoding: 'utf8mb4',
    collation: 'utf8mb4_0900_ai_ci',
    sizeBytes: 2.15 * 1024 ** 3,
    dataBytes: 1.6 * 1024 ** 3,
    indexBytes: 550 * 1024 ** 2,
    freeBytes: 64 * 1024 ** 2,
    tableCount: 32,
    viewCount: 4,
    routineCount: 7,
    triggerCount: 2,
    properties: [
      { key: 'database', label: 'Database', value: catalog, mono: true },
      { key: 'charset', label: 'Default Charset', value: 'utf8mb4', mono: true },
      { key: 'collation', label: 'Collation', value: 'utf8mb4_0900_ai_ci', mono: true },
      { key: 'dataBytes', label: 'Data Size', value: formatBytes(1.6 * 1024 ** 3) },
      { key: 'indexBytes', label: 'Index Size', value: formatBytes(550 * 1024 ** 2) },
    ],
    children: [
      { name: 'utf8mb4_0900_ai_ci', kind: 'collation', tableCount: 29, sizeBytes: 2.0 * 1024 ** 3 },
      { name: 'utf8mb4_general_ci', kind: 'collation', tableCount: 3, sizeBytes: 150 * 1024 ** 2 },
    ],
    createSql: `CREATE DATABASE ${quoteMySQLIdent(catalog)} /*!40100 DEFAULT CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_ai_ci */;`,
    inspectedAt: new Date().toISOString(),
    durationMs: 16,
  };
}

interface CatalogDetailModalProps {
  conn: ConnectionInfo;
  path: CatalogPath;
  demoMode: boolean;
  onClose: () => void;
  onCopy: (text: string, what: string) => void;
  onOpenSql: (sql: string, title: string) => void;
  onSwitchScope?: (scope: string) => void;
  onInspectSubSchema?: (schemaName: string) => void;
  onOpenNewSchema?: (pgDb: string) => void;
  onOpenNewTable?: (scopeDb: string) => void;
  onOpenCapacity?: (scopeDb: string) => void;
  onOpenOverview?: () => void;
}

export function CatalogDetailModal({
  conn,
  path,
  demoMode,
  onClose,
  onCopy,
  onOpenSql,
  onSwitchScope,
  onInspectSubSchema,
  onOpenNewSchema,
  onOpenNewTable,
  onOpenCapacity,
  onOpenOverview,
}: CatalogDetailModalProps) {
  const { locale, t } = useI18n();
  const [detail, setDetail] = useState<CatalogContainerDetail | null>(null);
  const [loading, setLoading] = useState(true);
  const [err, setErr] = useState<string | null>(null);
  const [tab, setTab] = useState<'overview' | 'ddl'>('overview');

  const isSchemaTarget = conn.dialect === 'postgres' && (path.kind === 'schema' || Boolean(path.namespace));
  const titleLabel = isSchemaTarget ? t('explorer.detailSchemaTitle') : t('explorer.detailDbTitle');
  const headerTarget = isSchemaTarget
    ? `${path.catalog || conn.defaultDatabase || 'postgres'}/${path.namespace || path.name || 'public'}`
    : path.catalog || path.name || conn.defaultDatabase || 'main';

  const load = useCallback(async () => {
    setLoading(true);
    setErr(null);
    try {
      if (demoMode) {
        setDetail(buildDemoContainerDetail(conn, path));
      } else {
        const res = await inspectCatalogContainerBackend(conn.id, path);
        setDetail(res);
      }
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
    } finally {
      setLoading(false);
    }
  }, [conn, path, demoMode]);

  useEffect(() => {
    setTab('overview');
    void load();
  }, [load]);

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') onClose();
    };
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  }, [onClose]);

  const scopeForActions =
    conn.dialect === 'postgres'
      ? `${detail?.catalog || path.catalog || conn.defaultDatabase || 'postgres'}/${detail?.namespace || path.namespace || 'public'}`
      : detail?.catalog || path.catalog || path.name || '';

  return (
    <div className="scrim" onMouseDown={(e) => e.target === e.currentTarget && onClose()}>
      <div className="dialog diff-dialog" role="dialog" aria-label={titleLabel}>
        <div className="modal-head">
          <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
            <Icon name={isSchemaTarget ? 'layers' : 'database'} size={16} style={{ color: 'var(--accent-text)' }} />
            <h2>
              {titleLabel} · <span className="mono">{conn.name} / {headerTarget}</span>
            </h2>
          </div>
          <div style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
            {(onOpenCapacity || onOpenOverview) && (
              <button
                className="btn sm primary"
                onClick={() => {
                  onClose();
                  if (conn.dialect === 'redis' && onOpenOverview) onOpenOverview();
                  else if (onOpenCapacity) onOpenCapacity(scopeForActions);
                  else onOpenOverview?.();
                }}
              >
                {t('explorer.detailOpenFullStatsBtn')}
              </button>
            )}
            <button className="btn sm" onClick={() => void load()} disabled={loading}>
              <Icon name="refresh" size={12} />
              {t('explorer.detailRefresh')}
            </button>
            <button className="icon-btn" onClick={onClose} aria-label={t('explorer.diffClose')}>
              <Icon name="x" size={16} />
            </button>
          </div>
        </div>

        <div className="diff-body">
          {err && (
            <div className="notice error" style={{ marginBottom: 10 }}>
              <Icon name="error" size={14} />
              <span>{err}</span>
            </div>
          )}

          {loading && !detail && (
            <div className="muted" style={{ padding: '28px 0', textAlign: 'center' }}>
              {t('explorer.detailLoading')}
            </div>
          )}

          {detail && (
            <>
              <div className="diff-kpis">
                <div className="kpi">
                  <div className="kpi-label">{t('explorer.detailKpiSize')}</div>
                  <div className="kpi-value">
                    {detail.sizeBytes !== undefined && detail.sizeBytes !== null ? formatBytes(detail.sizeBytes) : t('explorer.detailKpiNotScanned')}
                  </div>
                </div>
                <div className="kpi">
                  <div className="kpi-label">
                    {detail.engine === 'redis'
                      ? t('explorer.detailKpiKeys')
                      : detail.engine === 'mongodb'
                        ? t('explorer.detailKpiCollections')
                        : t('explorer.detailKpiTables')}
                  </div>
                  <div className="kpi-value">{detail.tableCount.toLocaleString(locale)}</div>
                </div>
                <div className="kpi">
                  <div className="kpi-label">
                    {detail.engine === 'redis' ? t('explorer.detailKpiExpires') : t('explorer.detailKpiViews')}
                  </div>
                  <div className="kpi-value">
                    {detail.engine === 'redis'
                      ? (detail.properties.find((p) => p.key === 'expires')?.value ?? '0')
                      : (detail.viewCount + (detail.matViewCount ?? 0)).toLocaleString(locale)}
                  </div>
                </div>
                <div className="kpi">
                  <div className="kpi-label">
                    {detail.engine === 'redis'
                      ? t('explorer.detailKpiAvgTtl')
                      : detail.engine === 'postgres' && detail.kind === 'database'
                        ? t('explorer.detailKpiSchemas')
                        : detail.engine === 'mongodb'
                          ? t('explorer.detailKpiObjects')
                          : t('explorer.detailKpiRoutines')}
                  </div>
                  <div className="kpi-value">
                    {detail.engine === 'redis'
                      ? (detail.properties.find((p) => p.key === 'avgTtl')?.value ?? '—')
                      : detail.engine === 'postgres' && detail.kind === 'database'
                        ? (detail.schemaCount ?? detail.children?.length ?? 0).toLocaleString(locale)
                        : detail.engine === 'mongodb'
                          ? `${(detail.objectCount ?? 0).toLocaleString(locale)} / ${(detail.indexCount ?? 0).toLocaleString(locale)}`
                          : ((detail.routineCount ?? 0) + (detail.triggerCount ?? 0)).toLocaleString(locale)}
                  </div>
                </div>
              </div>

              <div className="diff-meta" style={{ marginBottom: 10 }}>
                <span>
                  {t('explorer.detailInspectedMeta', {
                    time: new Date(detail.inspectedAt).toLocaleTimeString(),
                    ms: detail.durationMs,
                  })}
                </span>
              </div>

              <div className="subtabs" style={{ marginBottom: 10 }}>
                <button className={`subtab ${tab === 'overview' ? 'active' : ''}`} onClick={() => setTab('overview')}>
                  {t('explorer.detailTabOverview')}
                </button>
                <button className={`subtab ${tab === 'ddl' ? 'active' : ''}`} onClick={() => setTab('ddl')}>
                  {t('explorer.detailTabDdl')}
                </button>
              </div>

              {tab === 'overview' && (
                <div style={{ display: 'flex', flexDirection: 'column', gap: 14 }}>
                  {detail.warnings && detail.warnings.length > 0 && (
                    <div style={{ display: 'flex', flexDirection: 'column', gap: 6 }}>
                      {detail.warnings.map((w, i) => (
                        <div key={i} className="notice warn">
                          <Icon name="warning" size={14} />
                          <span>{w}</span>
                        </div>
                      ))}
                    </div>
                  )}

                  <div className="prop-grid">
                    {detail.properties.map((p) => (
                      <div key={p.key} className="prop-item">
                        <span className="prop-label">{p.label}</span>
                        <span className={`prop-value ${p.mono ? 'mono' : ''}`}>{p.value || '—'}</span>
                      </div>
                    ))}
                  </div>

                  {detail.children && detail.children.length > 0 && (
                    <div>
                      <div style={{ fontSize: 12, fontWeight: 600, marginBottom: 6 }}>
                        {detail.engine === 'postgres'
                          ? t('explorer.detailSchemasHeading', { count: detail.children.length })
                          : t('explorer.detailCollationsHeading')}
                      </div>
                      <table className="table">
                        <thead>
                          <tr>
                            <th>{t('explorer.detailColName')}</th>
                            {detail.engine === 'postgres' && <th>{t('explorer.detailColOwner')}</th>}
                            <th>{t('explorer.detailColTables')}</th>
                            {detail.engine !== 'postgres' && <th>{t('explorer.detailColSize')}</th>}
                            {detail.engine === 'postgres' && <th>{t('explorer.detailColExtra')}</th>}
                            {detail.engine === 'postgres' && (onSwitchScope || onInspectSubSchema) && <th>{t('explorer.detailColActions')}</th>}
                          </tr>
                        </thead>
                        <tbody>
                          {detail.children.map((ch) => (
                            <tr key={`${ch.kind}:${ch.name}`}>
                              <td className="mono">{ch.name}</td>
                              {detail.engine === 'postgres' && <td className="mono">{ch.owner || '—'}</td>}
                              <td>{(ch.tableCount ?? 0).toLocaleString(locale)}</td>
                              {detail.engine !== 'postgres' && (
                                <td>{ch.sizeBytes !== undefined && ch.sizeBytes !== null ? formatBytes(ch.sizeBytes) : '—'}</td>
                              )}
                              {detail.engine === 'postgres' && <td className="muted">{ch.extra || '—'}</td>}
                              {detail.engine === 'postgres' && (onSwitchScope || onInspectSubSchema) && (
                                <td>
                                  <div style={{ display: 'flex', gap: 4 }}>
                                    {onSwitchScope && (
                                      <button
                                        className="btn sm"
                                        onClick={() => {
                                          onSwitchScope(`${detail.catalog}/${ch.name}`);
                                          onClose();
                                        }}
                                      >
                                        {t('explorer.detailSwitchSchemaBtn')}
                                      </button>
                                    )}
                                    {onInspectSubSchema && (
                                      <button className="btn sm ghost" onClick={() => onInspectSubSchema(ch.name)}>
                                        {t('explorer.detailInspectSchemaBtn')}
                                      </button>
                                    )}
                                  </div>
                                </td>
                              )}
                            </tr>
                          ))}
                        </tbody>
                      </table>
                    </div>
                  )}

                  {detail.extensions && detail.extensions.length > 0 && (
                    <div>
                      <div style={{ fontSize: 12, fontWeight: 600, marginBottom: 6 }}>
                        {t('explorer.detailExtensionsHeading', { count: detail.extensions.length })}
                      </div>
                      <div className="ext-badges">
                        {detail.extensions.map((ext) => (
                          <span key={ext.name} className="ext-badge">
                            <span className="mono" style={{ fontWeight: 600 }}>{ext.name}</span>
                            {ext.extra && <span className="muted">{ext.extra}</span>}
                          </span>
                        ))}
                      </div>
                    </div>
                  )}
                </div>
              )}

              {tab === 'ddl' && (
                <div style={{ display: 'flex', flexDirection: 'column', gap: 8 }}>
                  <div style={{ display: 'flex', justifyContent: 'flex-end', gap: 8 }}>
                    <button
                      className="btn sm"
                      onClick={() => onCopy(detail.createSql, t('explorer.detailCopiedDdl'))}
                      disabled={!detail.createSql}
                    >
                      <Icon name="copy" size={12} />
                      {t('explorer.detailCopyDdl')}
                    </button>
                    <button
                      className="btn sm primary"
                      onClick={() => {
                        onOpenSql(detail.createSql + '\n', `${detail.displayName} DDL`);
                        onClose();
                      }}
                      disabled={!detail.createSql}
                    >
                      <Icon name="external" size={12} />
                      {t('explorer.detailOpenDdlInEditor')}
                    </button>
                  </div>
                  <pre className="pending-sql mono" style={{ maxHeight: 340, margin: 0 }}>
                    {detail.createSql || '—'}
                  </pre>
                </div>
              )}
            </>
          )}
        </div>

        <div className="modal-foot" style={{ justifyContent: 'space-between', flexWrap: 'wrap', gap: 8 }}>
          <div style={{ display: 'flex', gap: 6, flexWrap: 'wrap' }}>
            {conn.dialect === 'postgres' && onOpenNewSchema && (
              <button
                className="btn sm"
                onClick={() => {
                  const targetPgDb = detail?.catalog || path.catalog || conn.defaultDatabase || 'postgres';
                  onClose();
                  onOpenNewSchema(targetPgDb);
                }}
              >
                <Icon name="plus" size={12} />
                {t('explorer.detailNewSchemaShortcut')}
              </button>
            )}
            {(isMySQLFamily(conn.dialect) || isSchemaTarget) && onOpenNewTable && scopeForActions && (
              <button
                className="btn sm"
                onClick={() => {
                  onClose();
                  onOpenNewTable(scopeForActions);
                }}
              >
                <Icon name="table" size={12} />
                {t('explorer.detailNewTableShortcut')}
              </button>
            )}
            {onOpenCapacity && scopeForActions && (
              <button
                className="btn sm"
                onClick={() => {
                  onClose();
                  onOpenCapacity(scopeForActions);
                }}
              >
                <Icon name="pie" size={12} />
                {t('explorer.detailCapacityShortcut')}
              </button>
            )}
          </div>
          <button className="btn" onClick={onClose}>
            {t('explorer.diffClose')}
          </button>
        </div>
      </div>
    </div>
  );
}

const MYSQL_COLLATIONS = [
  'utf8mb4_0900_ai_ci',
  'utf8mb4_unicode_ci',
  'utf8mb4_general_ci',
  'utf8mb4_bin',
  'utf8mb3_general_ci',
  'latin1_swedish_ci',
];

const MYSQL_CHARSETS = ['utf8mb4', 'utf8mb3', 'latin1', 'ascii'];

interface CreateContainerModalProps {
  conn: ConnectionInfo;
  kind: 'database' | 'schema' | 'collection';
  initialCatalog?: string;
  pgDatabases?: string[];
  demoMode: boolean;
  onJobTrack?: (job: Job) => void;
  onOpenSql: (sql: string, title: string) => void;
  onCopy: (text: string, what: string) => void;
  onEditConnection?: (connId: string) => void;
  onCreated: (created: { kind: 'database' | 'schema' | 'collection'; catalog?: string; name: string }) => void | Promise<void>;
  onClose: () => void;
}

export function CreateContainerModal({
  conn,
  kind,
  initialCatalog,
  pgDatabases,
  demoMode,
  onJobTrack,
  onOpenSql,
  onCopy,
  onEditConnection,
  onCreated,
  onClose,
}: CreateContainerModalProps) {
  const { t } = useI18n();
  const isPG = conn.dialect === 'postgres';
  const isMySQL = isMySQLFamily(conn.dialect);
  const isMongo = conn.dialect === 'mongodb';

  const defaultPgDb = initialCatalog || conn.defaultDatabase || pgDatabases?.[0] || conn.databases[0] || 'postgres';
  const [targetCatalog, setTargetCatalog] = useState<string>(defaultPgDb);
  const [name, setName] = useState('');
  const [ifNotExists, setIfNotExists] = useState(true);
  const [charset, setCharset] = useState('utf8mb4');
  const [collationChoice, setCollationChoice] = useState('');
  const [customCollation, setCustomCollation] = useState('');
  const [owner, setOwner] = useState('');
  const [encoding, setEncoding] = useState('UTF8');
  const [lcCollate, setLcCollate] = useState('');
  const [lcCtype, setLcCtype] = useState('');
  const [template, setTemplate] = useState('');
  const [tablespace, setTablespace] = useState('');
  const [connLimit, setConnLimit] = useState('');
  const [comment, setComment] = useState('');
  const [mongoInitColl, setMongoInitColl] = useState('init');
  const [capped, setCapped] = useState(false);
  const [maxBytes, setMaxBytes] = useState('10485760');
  const [maxDocuments, setMaxDocuments] = useState('');
  const [confirmInput, setConfirmInput] = useState('');
  const [submitting, setSubmitting] = useState(false);
  const [err, setErr] = useState<string | null>(null);

  const effectiveCollation = collationChoice === '__custom__' ? customCollation.trim() : collationChoice;

  const previewScript = useMemo(() => {
    const n = name.trim() || (kind === 'schema' ? 'app_schema' : kind === 'collection' ? 'my_collection' : 'new_db');
    if (isPG) {
      if (kind === 'schema') {
        const ine = ifNotExists ? 'IF NOT EXISTS ' : '';
        const auth = owner.trim() ? ` AUTHORIZATION ${quotePGIdent(owner.trim())}` : '';
        const base = `CREATE SCHEMA ${ine}${quotePGIdent(n)}${auth};`;
        return comment.trim()
          ? `${base}\nCOMMENT ON SCHEMA ${quotePGIdent(n)} IS '${escapeSQLStr(comment.trim())}';`
          : base;
      }
      const opts: string[] = [];
      if (owner.trim()) opts.push(`OWNER = ${quotePGIdent(owner.trim())}`);
      if (template.trim()) opts.push(`TEMPLATE = ${quotePGIdent(template.trim())}`);
      if (encoding.trim()) opts.push(`ENCODING = '${escapeSQLStr(encoding.trim())}'`);
      if (lcCollate.trim()) opts.push(`LC_COLLATE = '${escapeSQLStr(lcCollate.trim())}'`);
      if (lcCtype.trim()) opts.push(`LC_CTYPE = '${escapeSQLStr(lcCtype.trim())}'`);
      if (tablespace.trim()) opts.push(`TABLESPACE = ${quotePGIdent(tablespace.trim())}`);
      if (connLimit.trim() && !Number.isNaN(Number(connLimit.trim()))) {
        opts.push(`CONNECTION LIMIT = ${Math.trunc(Number(connLimit.trim()))}`);
      }
      const head = `CREATE DATABASE ${quotePGIdent(n)}${opts.length ? `\n  WITH ${opts.join('\n       ')}` : ''};`;
      return comment.trim()
        ? `${head}\nCOMMENT ON DATABASE ${quotePGIdent(n)} IS '${escapeSQLStr(comment.trim())}';`
        : head;
    }
    if (isMySQL) {
      const ine = ifNotExists ? 'IF NOT EXISTS ' : '';
      const cs = charset.trim() ? ` DEFAULT CHARACTER SET ${charset.trim()}` : '';
      const coll = effectiveCollation ? ` DEFAULT COLLATE ${effectiveCollation}` : '';
      return `CREATE DATABASE ${ine}${quoteMySQLIdent(n)}${cs}${coll};`;
    }
    if (isMongo) {
      const dbLabel = kind === 'database' ? n : (targetCatalog.trim() || conn.defaultDatabase || 'test');
      const collLabel = kind === 'database' ? (mongoInitColl.trim() || 'init') : n;
      if (capped) {
        const sizeVal = Math.max(1024, Number(maxBytes) || 10485760);
        const maxPart = maxDocuments.trim() && Number(maxDocuments) > 0 ? `, max: ${Math.trunc(Number(maxDocuments))}` : '';
        return `use ${dbLabel}\ndb.createCollection(${JSON.stringify(collLabel)}, { capped: true, size: ${sizeVal}${maxPart} });`;
      }
      return `use ${dbLabel}\ndb.createCollection(${JSON.stringify(collLabel)});`;
    }
    return '';
  }, [
    name,
    kind,
    isPG,
    isMySQL,
    isMongo,
    ifNotExists,
    owner,
    comment,
    template,
    encoding,
    lcCollate,
    lcCtype,
    tablespace,
    connLimit,
    charset,
    effectiveCollation,
    targetCatalog,
    mongoInitColl,
    capped,
    maxBytes,
    maxDocuments,
    conn.defaultDatabase,
  ]);

  const title =
    kind === 'schema'
      ? t('explorer.createSchemaTitle')
      : kind === 'collection'
        ? t('explorer.createMongoCollTitle')
        : isMongo
          ? t('explorer.createMongoDbTitle')
          : t('explorer.createDbTitle');

  const needsProdConfirm = !conn.readOnly && conn.env === 'PROD';
  const nameValid = name.trim().length > 0;
  const prodConfirmOk = !needsProdConfirm || confirmInput.trim() === conn.name;

  const handleSubmit = async () => {
    if (!nameValid || conn.readOnly) return;
    if (demoMode) {
      setErr(t('explorer.createDemoBlockedNote'));
      return;
    }
    setErr(null);
    setSubmitting(true);
    try {
      const trimmedName = name.trim();
      const parsedConnLimit = connLimit.trim() !== '' && !Number.isNaN(Number(connLimit.trim())) ? Math.trunc(Number(connLimit.trim())) : undefined;
      const req: CreateCatalogContainerRequest = {
        connId: conn.id,
        kind,
        catalog:
          isPG && kind === 'schema'
            ? targetCatalog.trim()
            : isMongo && kind === 'collection'
              ? targetCatalog.trim()
              : isMongo && kind === 'database'
                ? trimmedName
                : undefined,
        name: isMongo && kind === 'database' ? (mongoInitColl.trim() || 'init') : trimmedName,
        ifNotExists,
        charset: isMySQL ? charset.trim() || undefined : undefined,
        collation: isMySQL ? effectiveCollation || undefined : undefined,
        owner: isPG ? owner.trim() || undefined : undefined,
        encoding: isPG && kind === 'database' ? encoding.trim() || undefined : undefined,
        lcCollate: isPG && kind === 'database' ? lcCollate.trim() || undefined : undefined,
        lcCtype: isPG && kind === 'database' ? lcCtype.trim() || undefined : undefined,
        template: isPG && kind === 'database' ? template.trim() || undefined : undefined,
        tablespace: isPG && kind === 'database' ? tablespace.trim() || undefined : undefined,
        connLimit: isPG && kind === 'database' ? parsedConnLimit : undefined,
        comment: isPG ? comment.trim() || undefined : undefined,
        capped: isMongo ? capped : undefined,
        maxBytes: isMongo && capped ? Math.max(1024, Number(maxBytes) || 10485760) : undefined,
        maxDocuments: isMongo && capped && maxDocuments.trim() ? Math.max(1, Math.trunc(Number(maxDocuments))) : undefined,
      };
      const plan = await planCreateCatalogContainerBackend(req);
      const job = await applyPlanBackend(plan.id, confirmInput);
      onJobTrack?.(job);
      const done = await waitForJob(job, onJobTrack);
      if (done.state === 'failed') {
        throw new Error(done.error || t('query.cpExecFailed'));
      }
      await onCreated({
        kind,
        catalog: isPG && kind === 'schema' ? targetCatalog.trim() : isMongo && kind === 'collection' ? targetCatalog.trim() : undefined,
        name: trimmedName,
      });
      onClose();
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
    } finally {
      setSubmitting(false);
    }
  };

  const pgDbOptions = useMemo(
    () => Array.from(new Set([targetCatalog, ...(pgDatabases && pgDatabases.length > 0 ? pgDatabases : conn.databases)].filter(Boolean))),
    [targetCatalog, pgDatabases, conn.databases]
  );
  const mongoDbOptions = useMemo(
    () => Array.from(new Set([targetCatalog, ...conn.databases].filter(Boolean))),
    [targetCatalog, conn.databases]
  );

  return (
    <div className="scrim">
      <div className="dialog diff-dialog" style={{ width: 'min(620px, 92vw)' }} role="dialog" aria-label={title}>
        <div className="modal-head">
          <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
            <Icon name={kind === 'schema' ? 'layers' : 'database'} size={16} style={{ color: 'var(--accent-text)' }} />
            <h2>
              {title} · <span className="mono">{conn.name}</span>
            </h2>
          </div>
          <button className="icon-btn" onClick={onClose} aria-label={t('explorer.diffClose')}>
            <Icon name="x" size={16} />
          </button>
        </div>

        <div className="diff-body" style={{ display: 'flex', flexDirection: 'column', gap: 12 }}>
          {conn.readOnly && (
            <div className="notice warn" style={{ justifyContent: 'space-between', flexWrap: 'wrap', gap: 8 }}>
              <div style={{ display: 'flex', alignItems: 'center', gap: 6, flex: 1 }}>
                <Icon name="lock" size={14} style={{ flexShrink: 0 }} />
                <span>{t('explorer.createReadOnlyNotice')}</span>
              </div>
              {onEditConnection && (
                <button
                  className="btn sm"
                  onClick={() => {
                    onClose();
                    onEditConnection(conn.id);
                  }}
                >
                  <Icon name="settings" size={12} />
                  {t('explorer.createOpenConnSettingsBtn')}
                </button>
              )}
            </div>
          )}

          {err && (
            <div className="notice error">
              <Icon name="error" size={14} />
              <span>{err}</span>
            </div>
          )}

          <div className="form-grid-2">
            {isPG && kind === 'schema' && (
              <label>
                {t('explorer.createTargetPgDbLabel')}
                <select className="select mono" value={targetCatalog} onChange={(e) => setTargetCatalog(e.target.value)}>
                  {pgDbOptions.map((dbName) => (
                    <option key={dbName} value={dbName}>
                      {dbName}
                    </option>
                  ))}
                </select>
              </label>
            )}

            {isMongo && kind === 'collection' && (
              <label>
                {t('explorer.createTargetMongoDbLabel')}
                <select className="select mono" value={targetCatalog} onChange={(e) => setTargetCatalog(e.target.value)}>
                  {mongoDbOptions.map((dbName) => (
                    <option key={dbName} value={dbName}>
                      {dbName}
                    </option>
                  ))}
                </select>
              </label>
            )}

            <label className={isPG && kind === 'database' ? 'full' : undefined}>
              {kind === 'schema'
                ? t('explorer.createSchemaNameLabel')
                : kind === 'collection'
                  ? t('explorer.createCollNameLabel')
                  : t('explorer.createDbNameLabel')}
              <input
                className="field mono"
                autoFocus
                value={name}
                onChange={(e) => setName(e.target.value)}
                placeholder={kind === 'schema' ? 'app_schema' : kind === 'collection' ? 'events' : 'app_db'}
              />
            </label>

            {isMongo && kind === 'database' && (
              <label>
                {t('explorer.createInitialCollLabel')}
                <input className="field mono" value={mongoInitColl} onChange={(e) => setMongoInitColl(e.target.value)} placeholder="init" />
              </label>
            )}

            {isMySQL && (
              <>
                <label>
                  {t('explorer.createCharsetLabel')}
                  <select className="select mono" value={charset} onChange={(e) => setCharset(e.target.value)}>
                    {MYSQL_CHARSETS.map((c) => (
                      <option key={c} value={c}>
                        {c}
                      </option>
                    ))}
                  </select>
                </label>
                <label>
                  {t('explorer.createCollationLabel')}
                  <select className="select mono" value={collationChoice} onChange={(e) => setCollationChoice(e.target.value)}>
                    <option value="">{t('explorer.createCollationServerDefault')}</option>
                    {MYSQL_COLLATIONS.map((c) => (
                      <option key={c} value={c}>
                        {c}
                      </option>
                    ))}
                    <option value="__custom__">{t('explorer.createCollationCustom')}</option>
                  </select>
                </label>
                {collationChoice === '__custom__' && (
                  <label className="full">
                    {t('explorer.createCollationLabel')}
                    <input
                      className="field mono"
                      value={customCollation}
                      onChange={(e) => setCustomCollation(e.target.value)}
                      placeholder={t('explorer.createCollationCustomPlaceholder')}
                    />
                  </label>
                )}
              </>
            )}

            {isPG && (
              <>
                <label>
                  {t('explorer.createOwnerLabel')}
                  <input className="field mono" value={owner} onChange={(e) => setOwner(e.target.value)} placeholder="postgres" />
                </label>
                {kind === 'database' && (
                  <>
                    <label>
                      {t('explorer.createEncodingLabel')}
                      <input className="field mono" value={encoding} onChange={(e) => setEncoding(e.target.value)} placeholder="UTF8" />
                    </label>
                    <label>
                      {t('explorer.createTemplateLabel')}
                      <input className="field mono" value={template} onChange={(e) => setTemplate(e.target.value)} placeholder="template0" />
                    </label>
                    <label>
                      {t('explorer.createLcCollateLabel')}
                      <input className="field mono" value={lcCollate} onChange={(e) => setLcCollate(e.target.value)} placeholder="en_US.UTF-8" />
                    </label>
                    <label>
                      {t('explorer.createLcCtypeLabel')}
                      <input className="field mono" value={lcCtype} onChange={(e) => setLcCtype(e.target.value)} placeholder="en_US.UTF-8" />
                    </label>
                    <label>
                      {t('explorer.createTablespaceLabel')}
                      <input className="field mono" value={tablespace} onChange={(e) => setTablespace(e.target.value)} placeholder="pg_default" />
                    </label>
                    <label>
                      {t('explorer.createConnLimitLabel')}
                      <input className="field mono" value={connLimit} onChange={(e) => setConnLimit(e.target.value)} placeholder="-1" />
                    </label>
                  </>
                )}
                <label className="full">
                  {t('explorer.createCommentLabel')}
                  <input className="field" value={comment} onChange={(e) => setComment(e.target.value)} />
                </label>
              </>
            )}

            {((isPG && kind === 'schema') || isMySQL) && (
              <label className="full" style={{ flexDirection: 'row', alignItems: 'center', gap: 6, cursor: 'pointer', color: 'var(--text)' }}>
                <input type="checkbox" checked={ifNotExists} onChange={(e) => setIfNotExists(e.target.checked)} />
                <span>{t('explorer.createIfNotExistsLabel')}</span>
              </label>
            )}

            {isMongo && (
              <>
                <label className="full" style={{ flexDirection: 'row', alignItems: 'center', gap: 6, cursor: 'pointer', color: 'var(--text)' }}>
                  <input type="checkbox" checked={capped} onChange={(e) => setCapped(e.target.checked)} />
                  <span>{t('explorer.createCappedLabel')}</span>
                </label>
                {capped && (
                  <>
                    <label>
                      {t('explorer.createCappedSizeLabel')}
                      <input className="field mono" value={maxBytes} onChange={(e) => setMaxBytes(e.target.value)} />
                    </label>
                    <label>
                      {t('explorer.createCappedMaxDocsLabel')}
                      <input className="field mono" value={maxDocuments} onChange={(e) => setMaxDocuments(e.target.value)} placeholder="10000" />
                    </label>
                  </>
                )}
              </>
            )}
          </div>

          <div>
            <div style={{ fontSize: 12, fontWeight: 600, marginBottom: 4 }}>{t('explorer.createPreviewHeading')}</div>
            <pre className="pending-sql mono" style={{ maxHeight: 150, margin: 0 }}>{previewScript}</pre>
          </div>

          {needsProdConfirm && (
            <label style={{ display: 'flex', flexDirection: 'column', gap: 4, fontSize: 12.5 }}>
              <span style={{ color: 'var(--warn)' }}>{t('explorer.createProdConfirmPrompt', { conn: conn.name })}</span>
              <input className="field mono" value={confirmInput} onChange={(e) => setConfirmInput(e.target.value)} placeholder={conn.name} />
            </label>
          )}
        </div>

        <div className="modal-foot" style={{ justifyContent: 'space-between', flexWrap: 'wrap', gap: 8 }}>
          <div style={{ display: 'flex', gap: 6 }}>
            <button className="btn sm" onClick={() => onCopy(previewScript, t('explorer.createCopiedScript'))}>
              <Icon name="copy" size={12} />
              {t('explorer.createCopyScriptBtn')}
            </button>
            <button
              className="btn sm"
              onClick={() => {
                onOpenSql(previewScript + '\n', title);
                onClose();
              }}
            >
              <Icon name="external" size={12} />
              {t('explorer.createSendToEditorBtn')}
            </button>
          </div>
          <div style={{ display: 'flex', gap: 8 }}>
            <button className="btn ghost" onClick={onClose}>
              {t('explorer.createCancelBtn')}
            </button>
            <button
              className="btn primary"
              disabled={submitting || conn.readOnly || !nameValid || !prodConfirmOk}
              onClick={() => void handleSubmit()}
            >
              {submitting ? t('explorer.createSubmittingBtn') : t('explorer.createSubmitBtn')}
            </button>
          </div>
        </div>
      </div>
    </div>
  );
}
