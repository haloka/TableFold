import { useEffect, useMemo, useRef, useState } from 'react';
import { getT, useI18n } from '../i18n';
import { Icon } from './Icon';
import { ChangePlanBar } from './ChangePlanBar';
import {
  type DesignerColumnSpec,
  type DesignerDiffItem,
  type DesignerIndexSpec,
  type TableDesignPreview,
  type TableDesignRequest,
  inspectTableDesignBackend,
  planTableDesignBackend,
  previewTableDesignBackend,
} from '../api/client';
import type { ConnectionInfo, GroupInfo } from '../demo/catalog';
import { isMySQLFamily } from '../lib/cell';
import type { ChangePlan, Job } from '../types';

interface TableDesignerViewProps {
  conn: ConnectionInfo;
  db: string;
  initialTable?: string;
  initialGroupKey?: string;
  initialMode?: 'create' | 'alter';
  groups?: GroupInfo[];
  demoMode: boolean;
  onOpenSql: (sql: string, title: string, autoRun?: boolean) => void;
  onOpenInspector: (table: string, tab?: string) => void;
  onCopy: (text: string, what: string) => void;
  onJobTrack?: (job: Job) => void;
}

function getDemoColumnsMysql(): DesignerColumnSpec[] {
  const t = getT();
  return [
    { id: 'c1', origName: 'id', name: 'id', type: 'bigint unsigned', nullable: false, autoIncrement: true, primaryKey: true, comment: t('dbaTools.designerColCommentId') },
    { id: 'c2', origName: 'order_no', name: 'order_no', type: 'varchar(64)', nullable: false, comment: t('dbaTools.designerColCommentOrderNo') },
    { id: 'c3', origName: 'user_id', name: 'user_id', type: 'bigint', nullable: false, comment: t('dbaTools.designerColCommentUserId') },
    { id: 'c4', origName: 'remark', name: 'remark', type: 'varchar(40)', nullable: true, comment: t('dbaTools.designerColCommentRemark') },
    { id: 'c5', origName: 'status', name: 'status', type: 'tinyint', nullable: false, hasDefault: true, defaultExpr: '0', comment: t('dbaTools.designerColCommentStatus') },
  ];
}

const DEMO_INDEXES_MYSQL: DesignerIndexSpec[] = [
  { id: 'i1', origName: 'uk_order_no', name: 'uk_order_no', columns: ['order_no'], unique: true, method: 'BTREE' },
  { id: 'i2', origName: 'idx_user_status', name: 'idx_user_status', columns: ['user_id', 'status'], method: 'BTREE' },
];

const DEMO_COLUMNS_PG: DesignerColumnSpec[] = [
  { id: 'c1', origName: 'id', name: 'id', type: 'bigint', nullable: false, autoIncrement: true, primaryKey: true },
  { id: 'c2', origName: 'order_no', name: 'order_no', type: 'varchar(64)', nullable: false },
  { id: 'c3', origName: 'amount_cents', name: 'amount_cents', type: 'bigint', nullable: false, hasDefault: true, defaultExpr: '0' },
  { id: 'c4', origName: 'payload', name: 'payload', type: 'jsonb', nullable: true },
];

const DEMO_INDEXES_PG: DesignerIndexSpec[] = [
  { id: 'i1', origName: 'idx_orders_payload_gin', name: 'idx_orders_payload_gin', columns: ['payload'], method: 'GIN' },
];

function newColumnId(): string {
  return `col_${Date.now().toString(36)}_${Math.random().toString(36).slice(2, 6)}`;
}

function newIndexId(): string {
  return `idx_${Date.now().toString(36)}_${Math.random().toString(36).slice(2, 6)}`;
}

function algorithmBadgeStyle(algo: string): { bg: string; color: string; border: string } {
  const up = (algo || '').toUpperCase();
  if (up === 'INSTANT') {
    return { bg: 'var(--env-bg, #12261c)', color: '#30a46c', border: 'rgba(48, 164, 108, 0.35)' };
  }
  if (up === 'COPY' || up === 'TABLE_REWRITE') {
    return { bg: 'var(--danger-bg, #2a1417)', color: 'var(--danger, #e5484d)', border: 'var(--danger-border, #5a2328)' };
  }
  return { bg: 'rgba(47, 107, 255, 0.12)', color: 'var(--accent-text, #6ba3ff)', border: 'var(--accent-border, #2f6bff)' };
}

function computeDemoPreview(conn: ConnectionInfo, req: TableDesignRequest): TableDesignPreview {
  const t = getT();
  const isPG = conn.dialect === 'postgres';
  const tbl = req.table.trim() || 'new_table';
  const sch = req.schema || (isPG ? 'public' : conn.databases[0] || 'app_core');
  const qTbl = isPG ? `"${sch}"."${tbl}"` : `\`${sch}\`.\`${tbl}\``;
  const hostOnly = conn.host.split(':')[0] || conn.host;
  const portNum = conn.host.split(':')[1] || (isPG ? '5432' : '3306');
  const items: DesignerDiffItem[] = [];

  if (req.mode === 'create') {
    const colLines = req.columns
      .filter((c) => c.name.trim() !== '')
      .map((c) => {
        const q = isPG ? `"${c.name}"` : `\`${c.name}\``;
        return `  ${q} ${c.type || (isPG ? 'text' : 'varchar(64)')}${c.nullable ? '' : ' NOT NULL'}`;
      });
    items.push({
      target: 'table',
      action: 'create',
      name: tbl,
      statement: `CREATE TABLE ${qTbl} (\n${colLines.join(',\n')}\n);`,
      rollbackSql: `DROP TABLE IF EXISTS ${qTbl};`,
      algorithm: 'METADATA_ONLY',
      lock: 'metadata',
      risk: 'high',
      reason: t('dbaTools.designerReasonCreateTable'),
    });
  } else {
    const baseCols = isPG ? DEMO_COLUMNS_PG : getDemoColumnsMysql();
    const origByName = new Map(baseCols.map((c) => [c.name, c]));
    const keptOrigs = new Set<string>();
    for (const c of req.columns) {
      if (!c.name.trim()) continue;
      if (!c.origName) {
        items.push({
          target: 'column',
          action: 'add',
          name: c.name,
          statement: `ALTER TABLE ${qTbl} ADD COLUMN ${isPG ? `"${c.name}"` : `\`${c.name}\``} ${c.type || 'varchar(64)'}${c.nullable ? '' : ' NOT NULL'};`,
          rollbackSql: `ALTER TABLE ${qTbl} DROP COLUMN ${isPG ? `"${c.name}"` : `\`${c.name}\``};`,
          algorithm: 'INSTANT',
          lock: 'none',
          risk: 'high',
          reason: isPG ? t('dbaTools.designerReasonAddColPg') : t('dbaTools.designerReasonAddColMysql'),
        });
      } else {
        keptOrigs.add(c.origName);
        const orig = origByName.get(c.origName);
        if (c.origName !== c.name) {
          items.push({
            target: 'column',
            action: 'rename',
            name: `${c.origName} → ${c.name}`,
            statement: `ALTER TABLE ${qTbl} RENAME COLUMN ${isPG ? `"${c.origName}" TO "${c.name}"` : `\`${c.origName}\` TO \`${c.name}\``};`,
            rollbackSql: `ALTER TABLE ${qTbl} RENAME COLUMN ${isPG ? `"${c.name}" TO "${c.origName}"` : `\`${c.name}\` TO \`${c.origName}\``};`,
            algorithm: isPG ? 'METADATA_ONLY' : 'INSTANT',
            lock: 'metadata',
            risk: 'high',
            reason: t('dbaTools.designerReasonRenameCol'),
          });
        } else if (orig && (orig.type !== c.type || orig.nullable !== c.nullable)) {
          const heavy = !isPG && orig.type !== c.type;
          const algo = heavy ? 'COPY' : isPG ? 'TABLE_REWRITE' : 'INPLACE';
          const blocked = heavy && conn.env === 'PROD';
          items.push({
            target: 'column',
            action: 'modify',
            name: c.name,
            statement: isPG
              ? `ALTER TABLE ${qTbl} ALTER COLUMN "${c.name}" TYPE ${c.type};`
              : `ALTER TABLE ${qTbl} MODIFY COLUMN \`${c.name}\` ${c.type}${c.nullable ? ' NULL' : ' NOT NULL'};`,
            algorithm: algo,
            lock: heavy ? 'exclusive_table' : 'metadata',
            risk: 'high',
            prodBlocked: blocked,
            reason: heavy
              ? t('dbaTools.designerReasonCopyMysql')
              : t('dbaTools.designerReasonModifyAttr'),
            ghostCommand: heavy
              ? `gh-ost --host="${hostOnly}" --port=${portNum} --user="dba" --ask-pass --database="${sch}" --table="${tbl}" --alter="MODIFY COLUMN ${c.name} ${c.type}" --execute`
              : undefined,
            ptOscCommand: heavy
              ? `pt-online-schema-change --host=${hostOnly} --port=${portNum} --user=dba --ask-pass D=${sch},t=${tbl} --alter="MODIFY COLUMN ${c.name} ${c.type}" --execute`
              : undefined,
          });
        }
      }
    }
    for (const orig of baseCols) {
      if (!keptOrigs.has(orig.name)) {
        items.push({
          target: 'column',
          action: 'drop',
          name: orig.name,
          statement: `ALTER TABLE ${qTbl} DROP COLUMN ${isPG ? `"${orig.name}"` : `\`${orig.name}\``};`,
          algorithm: isPG ? 'METADATA_ONLY' : 'INSTANT',
          lock: 'none',
          risk: 'destructive',
          reason: t('dbaTools.designerReasonDropCol'),
        });
      }
    }
    const baseIdxs = isPG ? DEMO_INDEXES_PG : DEMO_INDEXES_MYSQL;
    const keptIdxs = new Set<string>();
    for (const ix of req.indexes) {
      if (!ix.name.trim() || ix.columns.length === 0) continue;
      if (!ix.origName) {
        items.push({
          target: 'index',
          action: 'add',
          name: ix.name,
          statement: isPG
            ? `CREATE ${ix.unique ? 'UNIQUE ' : ''}INDEX CONCURRENTLY "${ix.name}" ON ${qTbl} (${ix.columns.map((c) => `"${c}"`).join(', ')});`
            : `ALTER TABLE ${qTbl} ADD ${ix.unique ? 'UNIQUE ' : ''}INDEX \`${ix.name}\` (${ix.columns.map((c) => `\`${c}\``).join(', ')}), ALGORITHM=INPLACE, LOCK=NONE;`,
          rollbackSql: isPG ? `DROP INDEX CONCURRENTLY IF EXISTS "${sch}"."${ix.name}";` : `ALTER TABLE ${qTbl} DROP INDEX \`${ix.name}\`;`,
          algorithm: isPG ? 'CONCURRENTLY' : 'INPLACE',
          lock: 'none',
          risk: 'low',
          outsideTx: isPG,
          reason: isPG ? t('dbaTools.designerReasonAddIdxPg') : t('dbaTools.designerReasonAddIdxMysql'),
        });
      } else {
        keptIdxs.add(ix.origName);
      }
    }
    for (const orig of baseIdxs) {
      if (!keptIdxs.has(orig.name)) {
        items.push({
          target: 'index',
          action: 'drop',
          name: orig.name,
          statement: isPG ? `DROP INDEX CONCURRENTLY IF EXISTS "${sch}"."${orig.name}";` : `ALTER TABLE ${qTbl} DROP INDEX \`${orig.name}\`;`,
          algorithm: isPG ? 'CONCURRENTLY' : 'INPLACE',
          lock: 'none',
          risk: 'destructive',
          outsideTx: isPG,
          reason: t('dbaTools.designerReasonDropIdx'),
        });
      }
    }
  }

  return {
    schema: sch,
    table: tbl,
    mode: req.mode,
    targetTables: req.batchGroup && req.groupKey ? [`${tbl}_00`, `${tbl}_01`, `${tbl}_02`, `${tbl}_03`] : [tbl],
    items,
    overallRisk: items.some((i) => i.risk === 'destructive') ? 'destructive' : items.length > 0 ? 'high' : 'read',
    prodBlocked: items.some((i) => i.prodBlocked),
    warnings: items.some((i) => i.prodBlocked) ? [t('dbaTools.designerProdCopyBlockedWarn')] : undefined,
    combinedScript: items.map((i) => i.statement).join('\n'),
    rollbackScript: items.map((i) => i.rollbackSql).filter(Boolean).join('\n'),
  };
}

export function TableDesignerView({
  conn,
  db,
  initialTable,
  initialGroupKey,
  initialMode,
  groups,
  demoMode,
  onOpenSql,
  onOpenInspector,
  onCopy,
  onJobTrack,
}: TableDesignerViewProps) {
  const { t, locale } = useI18n();
  const isSQLite = conn.dialect === 'sqlite';
  const isMongo = conn.dialect === 'mongodb';
  const supportsVisualDesigner = isMySQLFamily(conn.dialect) || conn.dialect === 'postgres';

  const matchingGroup = useMemo(() => {
    if (!groups || groups.length === 0) return undefined;
    if (initialGroupKey) return groups.find((g) => g.key === initialGroupKey || g.displayName === initialGroupKey);
    if (initialTable) return groups.find((g) => g.templateName === initialTable || g.key === initialTable);
    return undefined;
  }, [groups, initialGroupKey, initialTable]);

  const [mode, setMode] = useState<'create' | 'alter'>(initialMode ?? (initialTable ? 'alter' : 'create'));
  const [table, setTable] = useState(initialTable || (matchingGroup?.templateName ?? 'orders'));
  const [groupKey, setGroupKey] = useState(initialGroupKey || matchingGroup?.key || '');
  const [batchGroup, setBatchGroup] = useState(Boolean(initialGroupKey));
  const [tableComment, setTableComment] = useState('');
  const [columns, setColumns] = useState<DesignerColumnSpec[]>(() =>
    conn.dialect === 'postgres' ? [...DEMO_COLUMNS_PG] : getDemoColumnsMysql()
  );
  const [indexes, setIndexes] = useState<DesignerIndexSpec[]>(() =>
    conn.dialect === 'postgres' ? [...DEMO_INDEXES_PG] : [...DEMO_INDEXES_MYSQL]
  );
  const [subTab, setSubTab] = useState<'columns' | 'indexes' | 'ddl'>('columns');
  const [loading, setLoading] = useState(false);
  const [preview, setPreview] = useState<TableDesignPreview | null>(null);
  const [previewErr, setPreviewErr] = useState<string | null>(null);
  const [activePlan, setActivePlan] = useState<ChangePlan | null>(null);
  const [planBusy, setPlanBusy] = useState(false);
  const [planErr, setPlanErr] = useState<string | null>(null);
  const debounceRef = useRef<number | null>(null);

  const schema = db || conn.databases[0] || (conn.dialect === 'postgres' ? 'public' : '');

  const loadExistingTable = async (tbl: string) => {
    if (!supportsVisualDesigner || !tbl.trim()) return;
    setLoading(true);
    setPlanErr(null);
    setActivePlan(null);
    try {
      if (demoMode) {
        setColumns((conn.dialect === 'postgres' ? DEMO_COLUMNS_PG : getDemoColumnsMysql()).map((c) => ({ ...c })));
        setIndexes((conn.dialect === 'postgres' ? DEMO_INDEXES_PG : DEMO_INDEXES_MYSQL).map((i) => ({ ...i })));
        return;
      }
      const st = await inspectTableDesignBackend(conn.id, schema, tbl);
      setColumns(st.columns || []);
      setIndexes(st.indexes || []);
      setTableComment(st.tableComment || '');
    } catch (e) {
      setPlanErr(e instanceof Error ? e.message : String(e));
    } finally {
      setLoading(false);
    }
  };

  useEffect(() => {
    if (!supportsVisualDesigner) return;
    if (mode === 'alter' && table.trim()) {
      void loadExistingTable(table);
    } else if (mode === 'create') {
      setColumns([
        {
          id: newColumnId(),
          name: 'id',
          type: conn.dialect === 'postgres' ? 'bigint' : 'bigint unsigned',
          nullable: false,
          autoIncrement: true,
          primaryKey: true,
          comment: t('dbaTools.designerColCommentId'),
        },
      ]);
      setIndexes([]);
      setTableComment('');
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [conn.id, mode]);

  const designRequest: TableDesignRequest = useMemo(
    () => ({
      connId: conn.id,
      schema,
      mode,
      table: table.trim(),
      groupKey: batchGroup ? groupKey || matchingGroup?.key || '' : undefined,
      batchGroup,
      columns,
      indexes,
      tableComment,
    }),
    [conn.id, schema, mode, table, batchGroup, groupKey, matchingGroup, columns, indexes, tableComment]
  );

  useEffect(() => {
    if (!supportsVisualDesigner || !designRequest.table) {
      setPreview(null);
      return;
    }
    if (debounceRef.current) window.clearTimeout(debounceRef.current);
    debounceRef.current = window.setTimeout(async () => {
      setPreviewErr(null);
      try {
        if (demoMode) {
          setPreview(computeDemoPreview(conn, designRequest));
          return;
        }
        const p = await previewTableDesignBackend(designRequest);
        setPreview(p);
      } catch (e) {
        setPreviewErr(e instanceof Error ? e.message : String(e));
      }
    }, 260);
    return () => {
      if (debounceRef.current) window.clearTimeout(debounceRef.current);
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [conn.id, demoMode, designRequest, locale]);

  const previewItems = preview?.items ?? [];
  const previewTargets = preview?.targetTables ?? [];

  const itemByColumn = useMemo(() => {
    const map = new Map<string, DesignerDiffItem>();
    for (const it of previewItems) {
      if (it.target === 'column') {
        map.set(it.name.toLowerCase(), it);
        const origPart = it.name.split(' → ')[0]?.trim().toLowerCase();
        if (origPart) map.set(origPart, it);
      }
    }
    return map;
  }, [previewItems]);

  const itemByIndex = useMemo(() => {
    const map = new Map<string, DesignerDiffItem>();
    for (const it of previewItems) {
      if (it.target === 'index') map.set(it.name.toLowerCase(), it);
    }
    return map;
  }, [previewItems]);

  if (!supportsVisualDesigner) {
    return (
      <div style={{ padding: 20, maxWidth: 820 }}>
        <div className="card">
          <div className="card-head">
            <h2 className="card-title">
              <Icon name="layers" size={16} /> {t('dbaTools.designerUnsupportedTitle')}
            </h2>
            <span className={`env-tag env-${conn.env}`}>{conn.env}</span>
          </div>
          <p className="card-sub" style={{ lineHeight: 1.7 }}>
            {isSQLite
              ? t('dbaTools.designerUnsupportedSqlite')
              : isMongo
                ? t('dbaTools.designerUnsupportedMongo')
                : t('dbaTools.designerUnsupportedOther')}
          </p>
          <div style={{ display: 'flex', gap: 10, marginTop: 14 }}>
            <button
              className="btn primary"
              onClick={() => onOpenInspector(initialTable || '', isSQLite ? 'rebuild' : 'schema')}
            >
              <Icon name="layers" size={14} />
              {isSQLite ? t('dbaTools.designerGotoRebuildBtn') : t('dbaTools.designerGotoMongoSchemaBtn')}
            </button>
          </div>
        </div>
      </div>
    );
  }

  const generateChangePlan = async () => {
    setPlanErr(null);
    setPlanBusy(true);
    try {
      if (demoMode) {
        const pv = preview ?? computeDemoPreview(conn, designRequest);
        const pvItems = pv.items ?? [];
        if (!pvItems.length) {
          setPlanErr(t('dbaTools.designerNoChangesErr'));
          return;
        }
        setActivePlan({
          id: `demo-designer-plan-${Date.now()}`,
          connId: conn.id,
          kind: 'table_design',
          schema,
          engine: conn.dialect,
          env: conn.env,
          title: mode === 'create' ? t('dbaTools.designerPlanCreateTitle', { table }) : t('dbaTools.designerPlanAlterTitle', { table }),
          targetObject: table,
          risk: pv.overallRisk,
          confirmMode: conn.env === 'PROD' ? (pv.overallRisk === 'destructive' ? 'conn_and_object' : 'conn_name') : 'click',
          warnings: pv.warnings,
          steps: pvItems.map((it, idx) => ({
            index: idx + 1,
            title: `${it.action} ${it.name}`,
            statement: it.statement,
            lock: it.lock,
            outsideTx: it.outsideTx,
            note: `${it.algorithm}${it.reason ? ` · ${it.reason}` : ''}`,
          })),
          combinedScript: pv.combinedScript,
          rollbackScript: pv.rollbackScript,
          createdAt: Date.now(),
        });
        return;
      }
      const plan = await planTableDesignBackend(designRequest);
      setActivePlan(plan);
    } catch (e) {
      setPlanErr(e instanceof Error ? e.message : String(e));
    } finally {
      setPlanBusy(false);
    }
  };

  return (
    <div style={{ padding: 16, display: 'flex', flexDirection: 'column', gap: 12, overflowY: 'auto', height: '100%' }}>
      {/* Top Designer Control Bar */}
      <div className="card">
        <div className="card-head" style={{ marginBottom: 10 }}>
          <div style={{ display: 'flex', alignItems: 'center', gap: 10 }}>
            <Icon name="pencil" size={16} />
            <h2 className="card-title">{t('dbaTools.designerTitle')}</h2>
            <span className={`env-tag env-${conn.env}`}>{conn.env}</span>
            <span className="card-sub">{conn.dialect.toUpperCase()} · {schema || t('dbaTools.designerDefaultSchema')}</span>
          </div>
          <div style={{ display: 'flex', gap: 8, alignItems: 'center' }}>
            {preview && (
              <span
                className="btn sm"
                style={{
                  pointerEvents: 'none',
                  borderColor: preview.prodBlocked ? 'var(--danger-border)' : 'var(--border)',
                  color: preview.prodBlocked ? 'var(--danger)' : 'var(--text)',
                }}
              >
                {t('dbaTools.designerPreviewBadge', { items: previewItems.length, tables: previewTargets.length })}
              </span>
            )}
            <button
              className="btn sm"
              disabled={mode !== 'alter' || loading || !table.trim()}
              onClick={() => void loadExistingTable(table)}
            >
              <Icon name="refresh" size={13} />
              {t('dbaTools.designerReloadBtn')}
            </button>
            <button
              className="btn primary sm"
              disabled={planBusy || !table.trim() || !preview || previewItems.length === 0 || Boolean(preview.prodBlocked)}
              onClick={() => void generateChangePlan()}
            >
              <Icon name="plan" size={13} />
              {planBusy ? t('dbaTools.designerGeneratingPlanBtn') : t('dbaTools.designerGeneratePlanBtn')}
            </button>
          </div>
        </div>

        <div style={{ display: 'flex', flexWrap: 'wrap', gap: 10, alignItems: 'center' }}>
          <label style={{ display: 'flex', alignItems: 'center', gap: 6, fontSize: 12.5 }}>
            <span style={{ color: 'var(--muted)' }}>{t('dbaTools.designerModeLabel')}</span>
            <select
              value={mode}
              onChange={(e) => setMode(e.target.value as 'create' | 'alter')}
              style={{ height: 28, padding: '0 8px' }}
            >
              <option value="alter">{t('dbaTools.designerModeAlter')}</option>
              <option value="create">{t('dbaTools.designerModeCreate')}</option>
            </select>
          </label>

          <label style={{ display: 'flex', alignItems: 'center', gap: 6, fontSize: 12.5 }}>
            <span style={{ color: 'var(--muted)' }}>{t('dbaTools.designerTargetTableLabel')}</span>
            <input
              value={table}
              onChange={(e) => setTable(e.target.value)}
              placeholder={t('dbaTools.designerTargetTablePlaceholder')}
              style={{ height: 28, width: 190, padding: '0 8px' }}
            />
          </label>

          {mode === 'alter' && (
            <button className="btn sm" disabled={loading || !table.trim()} onClick={() => void loadExistingTable(table)}>
              {t('dbaTools.designerLoadStructureBtn')}
            </button>
          )}

          {groups && groups.length > 0 && (
            <label style={{ display: 'flex', alignItems: 'center', gap: 6, fontSize: 12.5 }}>
              <input
                type="checkbox"
                checked={batchGroup}
                onChange={(e) => setBatchGroup(e.target.checked)}
              />
              <span>{t('dbaTools.designerBatchGroupLabel')}</span>
              {batchGroup && (
                <select
                  value={groupKey}
                  onChange={(e) => setGroupKey(e.target.value)}
                  style={{ height: 28, padding: '0 8px' }}
                >
                  <option value="">{t('dbaTools.designerBatchAutoMatch')}</option>
                  {groups.map((g) => (
                    <option key={g.key} value={g.key}>
                      {t('dbaTools.designerBatchGroupCount', { name: g.displayName, count: g.count.toLocaleString(locale) })}
                    </option>
                  ))}
                </select>
              )}
            </label>
          )}

          <label style={{ display: 'flex', alignItems: 'center', gap: 6, fontSize: 12.5, flex: 1, minWidth: 180 }}>
            <span style={{ color: 'var(--muted)' }}>{t('dbaTools.designerTableCommentLabel')}</span>
            <input
              value={tableComment}
              onChange={(e) => setTableComment(e.target.value)}
              placeholder={t('dbaTools.designerTableCommentPlaceholder')}
              style={{ height: 28, flex: 1, padding: '0 8px' }}
            />
          </label>
        </div>

        {preview?.prodBlocked && (
          <div
            style={{
              marginTop: 10,
              padding: '10px 12px',
              borderRadius: 8,
              border: '1px solid var(--danger-border)',
              background: 'var(--danger-bg)',
              color: 'var(--danger)',
              fontSize: 12.5,
              display: 'flex',
              flexDirection: 'column',
              gap: 6,
            }}
          >
            <div style={{ display: 'flex', alignItems: 'center', gap: 6, fontWeight: 600 }}>
              <Icon name="warning" size={14} />
              <span>{t('dbaTools.designerProdBlockBanner')}</span>
            </div>
            {previewItems
              .filter((i) => i.prodBlocked)
              .map((it, idx) => (
                <div key={idx} style={{ display: 'flex', flexDirection: 'column', gap: 4 }}>
                  {it.ghostCommand && (
                    <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
                      <code style={{ flex: 1, fontSize: 11.5, background: 'var(--bg)', padding: '4px 8px', borderRadius: 4, overflowX: 'auto' }}>
                        {it.ghostCommand}
                      </code>
                      <button className="btn sm" onClick={() => onCopy(it.ghostCommand!, t('dbaTools.designerCopyGhostWhat'))}>
                        <Icon name="copy" size={12} /> {t('dbaTools.designerCopyGhostBtn')}
                      </button>
                    </div>
                  )}
                  {it.ptOscCommand && (
                    <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
                      <code style={{ flex: 1, fontSize: 11.5, background: 'var(--bg)', padding: '4px 8px', borderRadius: 4, overflowX: 'auto' }}>
                        {it.ptOscCommand}
                      </code>
                      <button className="btn sm" onClick={() => onCopy(it.ptOscCommand!, t('dbaTools.designerCopyPtOscWhat'))}>
                        <Icon name="copy" size={12} /> {t('dbaTools.designerCopyPtOscBtn')}
                      </button>
                    </div>
                  )}
                </div>
              ))}
          </div>
        )}

        {(planErr || previewErr) && (
          <div style={{ marginTop: 8, color: 'var(--danger)', fontSize: 12.5 }}>
            {planErr || previewErr}
          </div>
        )}
      </div>

      {/* Sub-navigation Tabs */}
      <div style={{ display: 'flex', gap: 8, alignItems: 'center' }}>
        <button className={`btn sm ${subTab === 'columns' ? 'primary' : ''}`} onClick={() => setSubTab('columns')}>
          <Icon name="columns" size={13} /> {t('dbaTools.designerSubtabColumns', { count: columns.length })}
        </button>
        <button className={`btn sm ${subTab === 'indexes' ? 'primary' : ''}`} onClick={() => setSubTab('indexes')}>
          <Icon name="index" size={13} /> {t('dbaTools.designerSubtabIndexes', { count: indexes.length })}
        </button>
        <button className={`btn sm ${subTab === 'ddl' ? 'primary' : ''}`} onClick={() => setSubTab('ddl')}>
          <Icon name="braces" size={13} /> {t('dbaTools.designerSubtabDdl', { count: previewItems.length })}
        </button>
      </div>

      {/* Columns Grid */}
      {subTab === 'columns' && (
        <div className="card">
          <div className="card-head">
            <span className="card-title">{t('dbaTools.designerColCardTitle')}</span>
            <button
              className="btn sm"
              onClick={() =>
                setColumns((prev) => [
                  ...prev,
                  {
                    id: newColumnId(),
                    name: `new_col_${prev.length + 1}`,
                    type: conn.dialect === 'postgres' ? 'varchar(64)' : 'varchar(64)',
                    nullable: true,
                  },
                ])
              }
            >
              <Icon name="plus" size={13} /> {t('dbaTools.designerAddColumnBtn')}
            </button>
          </div>
          <div style={{ overflowX: 'auto' }}>
            <table className="table">
              <thead>
                <tr>
                  <th>{t('dbaTools.designerThIndex')}</th>
                  <th>{t('dbaTools.designerThColName')}</th>
                  <th>{t('dbaTools.designerThDataType')}</th>
                  <th>{t('dbaTools.designerThNullable')}</th>
                  <th>{t('dbaTools.designerThPk')}</th>
                  <th>{t('dbaTools.designerThAutoInc')}</th>
                  <th>{t('dbaTools.designerThDefault')}</th>
                  <th>{t('dbaTools.designerThComment')}</th>
                  <th>{t('dbaTools.designerThLockEstimate')}</th>
                  <th>{t('dbaTools.designerThActions')}</th>
                </tr>
              </thead>
              <tbody>
                {columns.map((col, idx) => {
                  const diff = itemByColumn.get(col.name.toLowerCase()) || (col.origName ? itemByColumn.get(col.origName.toLowerCase()) : undefined);
                  const badge = diff ? algorithmBadgeStyle(diff.algorithm) : null;
                  return (
                    <tr key={col.id}>
                      <td style={{ color: 'var(--muted)' }}>{idx + 1}</td>
                      <td>
                        <input
                          value={col.name}
                          onChange={(e) =>
                            setColumns((prev) => prev.map((c) => (c.id === col.id ? { ...c, name: e.target.value } : c)))
                          }
                          style={{ width: 130, height: 26, padding: '0 6px' }}
                        />
                        {col.origName && col.origName !== col.name && (
                          <div style={{ fontSize: 11, color: 'var(--muted)' }}>{t('dbaTools.designerOrigNamePrefix', { name: col.origName })}</div>
                        )}
                      </td>
                      <td>
                        <input
                          value={col.type}
                          onChange={(e) =>
                            setColumns((prev) => prev.map((c) => (c.id === col.id ? { ...c, type: e.target.value } : c)))
                          }
                          style={{ width: 140, height: 26, padding: '0 6px', fontFamily: 'var(--mono)' }}
                        />
                      </td>
                      <td>
                        <input
                          type="checkbox"
                          checked={col.nullable}
                          onChange={(e) =>
                            setColumns((prev) => prev.map((c) => (c.id === col.id ? { ...c, nullable: e.target.checked } : c)))
                          }
                        />
                      </td>
                      <td>
                        <input
                          type="checkbox"
                          checked={Boolean(col.primaryKey)}
                          onChange={(e) =>
                            setColumns((prev) => prev.map((c) => (c.id === col.id ? { ...c, primaryKey: e.target.checked } : c)))
                          }
                        />
                      </td>
                      <td>
                        <input
                          type="checkbox"
                          checked={Boolean(col.autoIncrement)}
                          onChange={(e) =>
                            setColumns((prev) => prev.map((c) => (c.id === col.id ? { ...c, autoIncrement: e.target.checked } : c)))
                          }
                        />
                      </td>
                      <td>
                        <input
                          value={col.defaultExpr ?? ''}
                          placeholder={t('dbaTools.designerDefaultNonePlaceholder')}
                          onChange={(e) =>
                            setColumns((prev) =>
                              prev.map((c) =>
                                c.id === col.id ? { ...c, defaultExpr: e.target.value, hasDefault: e.target.value !== '' } : c
                              )
                            )
                          }
                          style={{ width: 95, height: 26, padding: '0 6px' }}
                        />
                      </td>
                      <td>
                        <input
                          value={col.comment ?? ''}
                          onChange={(e) =>
                            setColumns((prev) => prev.map((c) => (c.id === col.id ? { ...c, comment: e.target.value } : c)))
                          }
                          style={{ width: 130, height: 26, padding: '0 6px' }}
                        />
                      </td>
                      <td>
                        {diff && badge ? (
                          <span
                            title={diff.reason}
                            style={{
                              display: 'inline-block',
                              padding: '2px 7px',
                              borderRadius: 99,
                              fontSize: 11,
                              fontWeight: 600,
                              background: badge.bg,
                              color: badge.color,
                              border: `1px solid ${badge.border}`,
                            }}
                          >
                            {diff.algorithm} · {diff.lock}
                          </span>
                        ) : (
                          <span style={{ fontSize: 11, color: 'var(--muted)' }}>{t('dbaTools.designerUnmodified')}</span>
                        )}
                      </td>
                      <td>
                        <button
                          className="btn ghost sm"
                          title={t('dbaTools.designerDeleteColTitle')}
                          onClick={() => setColumns((prev) => prev.filter((c) => c.id !== col.id))}
                        >
                          <Icon name="trash" size={13} />
                        </button>
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        </div>
      )}

      {/* Indexes Grid */}
      {subTab === 'indexes' && (
        <div className="card">
          <div className="card-head">
            <span className="card-title">{t('dbaTools.designerIdxCardTitle')}</span>
            <button
              className="btn sm"
              onClick={() =>
                setIndexes((prev) => [
                  ...prev,
                  {
                    id: newIndexId(),
                    name: `idx_${table || 'tbl'}_${prev.length + 1}`,
                    columns: [columns[0]?.name || 'id'],
                    method: conn.dialect === 'postgres' ? 'btree' : 'BTREE',
                  },
                ])
              }
            >
              <Icon name="plus" size={13} /> {t('dbaTools.designerAddIdxBtn')}
            </button>
          </div>
          <div style={{ overflowX: 'auto' }}>
            <table className="table">
              <thead>
                <tr>
                  <th>{t('dbaTools.designerIdxThName')}</th>
                  <th>{t('dbaTools.designerIdxThCols')}</th>
                  <th>{t('dbaTools.designerIdxThUnique')}</th>
                  <th>{t('dbaTools.designerIdxThMethod')}</th>
                  {conn.dialect === 'postgres' && <th>{t('dbaTools.designerIdxThPartialWhere')}</th>}
                  <th>{t('dbaTools.designerIdxThLockCost')}</th>
                  <th>{t('dbaTools.designerIdxThActions')}</th>
                </tr>
              </thead>
              <tbody>
                {indexes.map((ix) => {
                  const diff = itemByIndex.get(ix.name.toLowerCase());
                  const badge = diff ? algorithmBadgeStyle(diff.algorithm) : null;
                  return (
                    <tr key={ix.id}>
                      <td>
                        <input
                          value={ix.name}
                          onChange={(e) =>
                            setIndexes((prev) => prev.map((r) => (r.id === ix.id ? { ...r, name: e.target.value } : r)))
                          }
                          style={{ width: 170, height: 26, padding: '0 6px' }}
                        />
                      </td>
                      <td>
                        <input
                          value={(ix.columns ?? []).join(', ')}
                          onChange={(e) =>
                            setIndexes((prev) =>
                              prev.map((r) =>
                                r.id === ix.id
                                  ? {
                                      ...r,
                                      columns: e.target.value
                                        .split(',')
                                        .map((s) => s.trim())
                                        .filter(Boolean),
                                    }
                                  : r
                              )
                            )
                          }
                          style={{ width: 200, height: 26, padding: '0 6px', fontFamily: 'var(--mono)' }}
                        />
                      </td>
                      <td>
                        <input
                          type="checkbox"
                          checked={Boolean(ix.unique)}
                          onChange={(e) =>
                            setIndexes((prev) => prev.map((r) => (r.id === ix.id ? { ...r, unique: e.target.checked } : r)))
                          }
                        />
                      </td>
                      <td>
                        <input
                          value={ix.method ?? ''}
                          onChange={(e) =>
                            setIndexes((prev) => prev.map((r) => (r.id === ix.id ? { ...r, method: e.target.value } : r)))
                          }
                          style={{ width: 90, height: 26, padding: '0 6px' }}
                        />
                      </td>
                      {conn.dialect === 'postgres' && (
                        <td>
                          <input
                            value={ix.partialWhere ?? ''}
                            placeholder={t('dbaTools.designerPartialWherePlaceholder')}
                            onChange={(e) =>
                              setIndexes((prev) => prev.map((r) => (r.id === ix.id ? { ...r, partialWhere: e.target.value } : r)))
                            }
                            style={{ width: 140, height: 26, padding: '0 6px' }}
                          />
                        </td>
                      )}
                      <td>
                        {diff && badge ? (
                          <span
                            title={diff.reason}
                            style={{
                              display: 'inline-block',
                              padding: '2px 7px',
                              borderRadius: 99,
                              fontSize: 11,
                              fontWeight: 600,
                              background: badge.bg,
                              color: badge.color,
                              border: `1px solid ${badge.border}`,
                            }}
                          >
                            {diff.algorithm}
                            {diff.outsideTx ? t('dbaTools.designerOutsideTxSuffix') : ''}
                          </span>
                        ) : (
                          <span style={{ fontSize: 11, color: 'var(--muted)' }}>{t('dbaTools.designerUnmodified')}</span>
                        )}
                      </td>
                      <td>
                        <button
                          className="btn ghost sm"
                          onClick={() => setIndexes((prev) => prev.filter((r) => r.id !== ix.id))}
                        >
                          <Icon name="trash" size={13} />
                        </button>
                      </td>
                    </tr>
                  );
                })}
                {indexes.length === 0 && (
                  <tr>
                    <td colSpan={conn.dialect === 'postgres' ? 7 : 6} style={{ color: 'var(--muted)', textAlign: 'center', padding: 14 }}>
                      {t('dbaTools.designerNoIndexesEmpty')}
                    </td>
                  </tr>
                )}
              </tbody>
            </table>
          </div>
        </div>
      )}

      {/* Real-time DDL & Rollback Preview */}
      {subTab === 'ddl' && (
        <div style={{ display: 'grid', gridTemplateColumns: '1fr 1fr', gap: 12 }}>
          <div className="card">
            <div className="card-head">
              <span className="card-title">{t('dbaTools.designerDdlForwardTitle', { count: previewTargets.length })}</span>
              {preview?.combinedScript && (
                <div style={{ display: 'flex', gap: 6 }}>
                  <button className="btn sm" onClick={() => onCopy(preview.combinedScript, t('dbaTools.designerCopyForwardWhat'))}>
                    <Icon name="copy" size={12} /> {t('dbaTools.designerCopyDdlBtn')}
                  </button>
                  <button className="btn sm" onClick={() => onOpenSql(preview.combinedScript, t('dbaTools.designerScriptTitleSuffix', { table }))}>
                    {t('dbaTools.designerOpenEditorBtn')}
                  </button>
                </div>
              )}
            </div>
            <pre style={{ margin: 0, fontFamily: 'var(--mono)', fontSize: 12, whiteSpace: 'pre-wrap', lineHeight: 1.55 }}>
              {preview?.combinedScript || t('dbaTools.designerEmptyForwardSql')}
            </pre>
          </div>
          <div className="card">
            <div className="card-head">
              <span className="card-title">{t('dbaTools.designerDdlRollbackTitle')}</span>
              {preview?.rollbackScript && (
                <button className="btn sm" onClick={() => onCopy(preview.rollbackScript!, t('dbaTools.designerCopyRollbackWhat'))}>
                  <Icon name="copy" size={12} /> {t('dbaTools.designerCopyDdlBtn')}
                </button>
              )}
            </div>
            <pre style={{ margin: 0, fontFamily: 'var(--mono)', fontSize: 12, whiteSpace: 'pre-wrap', lineHeight: 1.55 }}>
              {preview?.rollbackScript || t('dbaTools.designerEmptyRollbackSql')}
            </pre>
          </div>
        </div>
      )}

      {activePlan && (
        <ChangePlanBar
          plan={activePlan}
          connName={conn.name}
          readOnly={conn.readOnly}
          demoMode={demoMode}
          onOpenInEditor={(sql, title) => onOpenSql(sql, title)}
          onJobTrack={onJobTrack}
          onApplied={() => {
            setActivePlan(null);
            if (mode === 'alter') void loadExistingTable(table);
          }}
          onClear={() => setActivePlan(null)}
        />
      )}
    </div>
  );
}
