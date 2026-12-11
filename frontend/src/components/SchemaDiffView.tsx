import { useEffect, useMemo, useState } from 'react';
import { getT, useI18n } from '../i18n';
import { Icon } from './Icon';
import { ChangePlanBar } from './ChangePlanBar';
import {
  type SchemaDiffEntry,
  type SchemaDiffIgnore,
  type SchemaDiffReport,
  schemaDiffPlanBackend,
  schemaDiffResultBackend,
  startSchemaDiffBackend,
  waitForJob,
} from '../api/client';
import type { ConnectionInfo } from '../demo/catalog';
import { buildConnScopeOptions, isMySQLFamily } from '../lib/cell';
import type { ChangePlan, Job } from '../types';

interface SchemaDiffViewProps {
  connections: ConnectionInfo[];
  defaultSourceConn: ConnectionInfo;
  defaultSourceDb: string;
  pgSchemasByDb?: Record<string, string[]>;
  initialScopeGroup?: string;
  demoMode: boolean;
  onCopy: (text: string, what: string) => void;
  onOpenSql: (sql: string, title: string, connId?: string, db?: string) => void;
  onJobTrack?: (job: Job) => void;
}

function sameDialectFamily(a: string, b: string): boolean {
  if (isMySQLFamily(a) && isMySQLFamily(b)) return true;
  return a === b;
}

function buildDemoDiffReport(
  src: ConnectionInfo,
  srcSchema: string,
  dst: ConnectionInfo,
  dstSchema: string,
  scopeGroup?: string
): SchemaDiffReport {
  const t = getT();
  const targetIsProd = dst.env === 'PROD';
  const tblPrefix = scopeGroup ? scopeGroup.replace(/^@/, '') : 'orders';
  const entries: SchemaDiffEntry[] = [
    {
      id: 'add:index:orders:idx_orders_status_ctime',
      objectKind: 'index',
      objectName: 'idx_orders_status_ctime',
      tableName: tblPrefix,
      action: 'add',
      destructive: false,
      defaultSelected: true,
      summary: t('dbaTools.diffDemoMissingIdxSummary', { table: tblPrefix }),
      sourceDdl: `CREATE INDEX idx_orders_status_ctime ON ${tblPrefix} (status, created_at);`,
      targetDdl: '',
      forwardSteps: [
        {
          phase: 40,
          title: t('dbaTools.diffDemoCreateIdxTitle'),
          statement:
            src.dialect === 'postgres'
              ? `CREATE INDEX CONCURRENTLY idx_orders_status_ctime ON "${dstSchema || 'public'}"."${tblPrefix}" ("status", "created_at");`
              : `ALTER TABLE \`${tblPrefix}\` ADD INDEX \`idx_orders_status_ctime\` (\`status\`, \`created_at\`);`,
          lock: src.dialect === 'postgres' ? 'none' : 'metadata',
          outsideTx: src.dialect === 'postgres',
        },
      ],
      rollbackSteps: [
        {
          phase: 10,
          title: t('dbaTools.diffDemoRollbackIdxTitle'),
          statement:
            src.dialect === 'postgres'
              ? `DROP INDEX IF EXISTS "${dstSchema || 'public'}"."idx_orders_status_ctime";`
              : `DROP INDEX \`idx_orders_status_ctime\` ON \`${tblPrefix}\`;`,
          lock: 'metadata',
        },
      ],
    },
    {
      id: 'add:column:orders.currency',
      objectKind: 'column',
      objectName: `${tblPrefix}.currency`,
      tableName: tblPrefix,
      action: 'add',
      destructive: false,
      defaultSelected: true,
      summary: t('dbaTools.diffDemoAddColSummary'),
      sourceDdl: `\`currency\` VARCHAR(8) NOT NULL DEFAULT 'USD'`,
      targetDdl: '',
      forwardSteps: [
        {
          phase: 30,
          title: t('dbaTools.diffDemoAddColTitle', { table: tblPrefix }),
          statement: `ALTER TABLE \`${tblPrefix}\` ADD COLUMN \`currency\` VARCHAR(8) NOT NULL DEFAULT 'USD';`,
          lock: 'metadata',
        },
      ],
      rollbackSteps: [
        {
          phase: 30,
          title: t('dbaTools.diffDemoRollbackAddColTitle', { table: tblPrefix }),
          statement: `ALTER TABLE \`${tblPrefix}\` DROP COLUMN \`currency\`;`,
          lock: 'exclusive_table',
        },
      ],
    },
    {
      id: 'add:view:v_orders_daily_summary',
      objectKind: 'view',
      objectName: 'v_orders_daily_summary',
      action: 'add',
      destructive: false,
      defaultSelected: true,
      summary: t('dbaTools.diffDemoAddViewSummary'),
      sourceDdl: `CREATE VIEW v_orders_daily_summary AS SELECT DATE(created_at) AS d, COUNT(*) AS cnt FROM ${tblPrefix} GROUP BY 1;`,
      targetDdl: '',
      forwardSteps: [
        {
          phase: 50,
          title: t('dbaTools.diffDemoCreateViewTitle'),
          statement: `CREATE VIEW \`v_orders_daily_summary\` AS SELECT DATE(created_at) AS d, COUNT(*) AS cnt FROM ${tblPrefix} GROUP BY 1;`,
          lock: 'metadata',
        },
      ],
      rollbackSteps: [
        {
          phase: 10,
          title: t('dbaTools.diffDemoRollbackViewTitle'),
          statement: `DROP VIEW IF EXISTS \`v_orders_daily_summary\`;`,
          lock: 'metadata',
        },
      ],
    },
    {
      id: 'drop:column:orders.legacy_remark',
      objectKind: 'column',
      objectName: `${tblPrefix}.legacy_remark`,
      tableName: tblPrefix,
      action: 'drop',
      destructive: true,
      defaultSelected: !targetIsProd,
      summary: t('dbaTools.diffDemoDropColSummary'),
      sourceDdl: '',
      targetDdl: `\`legacy_remark\` TEXT NULL`,
      forwardSteps: [
        {
          phase: 30,
          title: t('dbaTools.diffDemoDropColTitle', { table: tblPrefix }),
          statement: `ALTER TABLE \`${tblPrefix}\` DROP COLUMN \`legacy_remark\`;`,
          lock: 'exclusive_table',
        },
      ],
      rollbackSteps: [
        {
          phase: 30,
          title: t('dbaTools.diffDemoRestoreColTitle', { table: tblPrefix }),
          statement: `ALTER TABLE \`${tblPrefix}\` ADD COLUMN \`legacy_remark\` TEXT NULL;`,
          lock: 'metadata',
        },
      ],
    },
  ];
  return {
    diffId: `demo-diff-${Date.now()}`,
    engine: src.dialect,
    sourceConnId: src.id,
    sourceConnName: src.name,
    sourceSchema: srcSchema || src.databases[0] || 'main',
    targetConnId: dst.id,
    targetConnName: dst.name,
    targetSchema: dstSchema || dst.databases[0] || 'main',
    targetEnv: dst.env,
    addedCount: 3,
    modifiedCount: 0,
    droppedCount: 1,
    destructiveCount: 1,
    identicalCount: 18,
    durationMs: 42,
    entries,
  };
}

export function SchemaDiffView({
  connections,
  defaultSourceConn,
  defaultSourceDb,
  pgSchemasByDb,
  initialScopeGroup,
  demoMode,
  onCopy,
  onOpenSql,
  onJobTrack,
}: SchemaDiffViewProps) {
  const { t, locale } = useI18n();
  const [srcConnId, setSrcConnId] = useState(defaultSourceConn.id);
  const srcConn = useMemo(
    () => connections.find((c) => c.id === srcConnId) ?? defaultSourceConn,
    [connections, srcConnId, defaultSourceConn]
  );

  const compatibleTargets = useMemo(
    () => connections.filter((c) => sameDialectFamily(c.dialect, srcConn.dialect)),
    [connections, srcConn.dialect]
  );

  const [dstConnId, setDstConnId] = useState(() => {
    const peer = connections.find((c) => c.id !== defaultSourceConn.id && sameDialectFamily(c.dialect, defaultSourceConn.dialect));
    return peer?.id ?? defaultSourceConn.id;
  });
  const dstConn = useMemo(
    () => connections.find((c) => c.id === dstConnId) ?? compatibleTargets[0] ?? srcConn,
    [connections, dstConnId, compatibleTargets, srcConn]
  );

  const srcOptions = useMemo(
    () => buildConnScopeOptions(srcConn, pgSchemasByDb, demoMode, defaultSourceDb),
    [srcConn, pgSchemasByDb, demoMode, defaultSourceDb]
  );
  const dstOptions = useMemo(
    () => buildConnScopeOptions(dstConn, pgSchemasByDb, demoMode),
    [dstConn, pgSchemasByDb, demoMode]
  );

  const [srcSchema, setSrcSchema] = useState(defaultSourceDb || srcOptions[0] || defaultSourceConn.databases[0] || '');
  const [dstSchema, setDstSchema] = useState(() => dstOptions[0] || dstConn.databases[0] || '');
  const [scopeGroup, setScopeGroup] = useState(initialScopeGroup || '');
  const [ignore, setIgnore] = useState<SchemaDiffIgnore>({
    autoIncrement: true,
    comments: true,
    collation: true,
    foldShards: true,
  });

  const [running, setRunning] = useState(false);
  const [err, setErr] = useState<string | null>(null);
  const [report, setReport] = useState<SchemaDiffReport | null>(null);
  const [selectedIds, setSelectedIds] = useState<Record<string, boolean>>({});
  const [activeEntryId, setActiveEntryId] = useState<string | null>(null);
  const [buildingPlan, setBuildingPlan] = useState(false);
  const [activePlan, setActivePlan] = useState<ChangePlan | null>(null);

  useEffect(() => {
    if (initialScopeGroup !== undefined) {
      setScopeGroup(initialScopeGroup);
    }
  }, [initialScopeGroup]);

  useEffect(() => {
    if (defaultSourceDb) {
      setSrcSchema(defaultSourceDb);
    }
  }, [defaultSourceDb]);

  useEffect(() => {
    if (!sameDialectFamily(dstConn.dialect, srcConn.dialect)) {
      const next = compatibleTargets.find((c) => c.id !== srcConn.id) ?? compatibleTargets[0];
      if (next) {
        setDstConnId(next.id);
        const nextOpts = buildConnScopeOptions(next, pgSchemasByDb, demoMode);
        setDstSchema(nextOpts[0] || next.databases[0] || '');
      }
    }
  }, [srcConn, dstConn.dialect, compatibleTargets]);

  const selectedList = useMemo(
    () => (report?.entries ?? []).filter((e) => Boolean(selectedIds[e.id])).map((e) => e.id),
    [report, selectedIds]
  );

  const activeEntry = useMemo(
    () => report?.entries?.find((e) => e.id === activeEntryId) ?? report?.entries?.[0] ?? null,
    [report, activeEntryId]
  );

  const runDiff = async () => {
    setErr(null);
    setActivePlan(null);
    setRunning(true);
    try {
      if (demoMode) {
        const demo = buildDemoDiffReport(srcConn, srcSchema, dstConn, dstSchema, scopeGroup.trim() || undefined);
        setReport(demo);
        const initSel: Record<string, boolean> = {};
        for (const e of demo.entries) initSel[e.id] = e.defaultSelected;
        setSelectedIds(initSel);
        setActiveEntryId(demo.entries[0]?.id ?? null);
        return;
      }
      const initialJob = await startSchemaDiffBackend({
        sourceConnId: srcConn.id,
        sourceSchema: srcSchema || srcOptions[0] || srcConn.databases[0] || '',
        targetConnId: dstConn.id,
        targetSchema: dstSchema || dstOptions[0] || dstConn.databases[0] || '',
        scopeGroup: scopeGroup.trim() || undefined,
        ignore,
      });
      const finished = await waitForJob(initialJob, onJobTrack);
      if (finished.state === 'failed') {
        throw new Error(finished.error || t('dbaTools.diffFailedErr'));
      }
      const rep = await schemaDiffResultBackend(finished.id);
      setReport(rep);
      const initSel: Record<string, boolean> = {};
      for (const e of rep.entries ?? []) initSel[e.id] = e.defaultSelected;
      setSelectedIds(initSel);
      setActiveEntryId(rep.entries?.[0]?.id ?? null);
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
    } finally {
      setRunning(false);
    }
  };

  const generatePlan = async (direction: 'forward' | 'rollback') => {
    if (!report || selectedList.length === 0) return;
    setErr(null);
    setBuildingPlan(true);
    try {
      if (demoMode) {
        const picked = report.entries.filter((e) => selectedIds[e.id]);
        const steps = picked
          .flatMap((e) => (direction === 'forward' ? e.forwardSteps ?? [] : e.rollbackSteps ?? []))
          .sort((a, b) => a.phase - b.phase)
          .map((s, idx) => ({
            index: idx + 1,
            title: s.title,
            statement: s.statement,
            lock: s.lock as ChangePlan['steps'][number]['lock'],
            outsideTx: s.outsideTx,
          }));
        const hasDestructive =
          direction === 'forward' ? picked.some((e) => e.destructive) : picked.some((e) => e.action === 'add');
        setActivePlan({
          id: `demo-diff-plan-${Date.now()}`,
          connId: report.targetConnId,
          kind: `schema_diff_${direction}`,
          schema: report.targetSchema,
          engine: report.engine,
          env: report.targetEnv,
          title: t('dbaTools.diffPlanTitle', {
            dir: direction === 'forward' ? t('dbaTools.diffDirForward') : t('dbaTools.diffDirRollback'),
            conn: report.targetConnName,
            schema: report.targetSchema,
            count: picked.length.toLocaleString(locale),
          }),
          targetObject: report.targetSchema,
          risk: hasDestructive ? 'destructive' : 'high',
          confirmMode: report.targetEnv === 'PROD' ? (hasDestructive ? 'conn_and_object' : 'conn_name') : 'click',
          warnings: hasDestructive ? [t('dbaTools.diffDestructiveWarn')] : undefined,
          steps,
          combinedScript: steps.map((s) => `-- Step ${s.index}: ${s.title}\n${s.statement}`).join('\n\n'),
          createdAt: Date.now(),
        });
        return;
      }
      const plan = await schemaDiffPlanBackend(report.diffId, selectedList, direction);
      setActivePlan(plan);
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
    } finally {
      setBuildingPlan(false);
    }
  };

  return (
    <div className="doc-page" style={{ paddingBottom: activePlan ? 115 : 24 }}>
      <section className="card">
        <div className="card-head">
          <div style={{ display: 'flex', alignItems: 'center', gap: 10 }}>
            <Icon name="route" size={18} style={{ color: 'var(--accent-text)' }} />
            <div>
              <h2 className="card-title" style={{ margin: 0 }}>
                {t('dbaTools.diffTitle')}
              </h2>
              <div className="muted" style={{ fontSize: 12 }}>
                {t('dbaTools.diffSubtitle')}
              </div>
            </div>
          </div>
          <button className="btn primary" disabled={running} onClick={() => void runDiff()}>
            {running ? t('dbaTools.diffComparing') : t('dbaTools.diffStartBtn')}
          </button>
        </div>

        <div
          style={{
            display: 'grid',
            gridTemplateColumns: 'repeat(auto-fit, minmax(260px, 1fr))',
            gap: 10,
            marginTop: 12,
          }}
        >
          <div className="panel-soft" style={{ padding: 10 }}>
            <div style={{ fontSize: 12, fontWeight: 600, marginBottom: 6 }}>{t('dbaTools.diffSourceHeader')}</div>
            <div style={{ display: 'flex', gap: 6, flexWrap: 'wrap' }}>
              <select
                className="select"
                style={{ flex: 1, minWidth: 140 }}
                value={srcConn.id}
                onChange={(e) => {
                  const next = connections.find((c) => c.id === e.target.value);
                  setSrcConnId(e.target.value);
                  if (next) {
                    const opts = buildConnScopeOptions(next, pgSchemasByDb, demoMode);
                    setSrcSchema(opts[0] || next.databases[0] || '');
                  }
                }}
              >
                {connections.map((c) => (
                  <option key={c.id} value={c.id}>
                    {c.name} ({c.env} · {c.dialect})
                  </option>
                ))}
              </select>
              {srcOptions.length > 0 ? (
                <select className="select mono" value={srcSchema} onChange={(e) => setSrcSchema(e.target.value)}>
                  {srcOptions.map((d) => (
                    <option key={d} value={d}>
                      {d}
                    </option>
                  ))}
                </select>
              ) : (
                <input
                  className="field mono"
                  style={{ width: 120 }}
                  placeholder="schema / db"
                  value={srcSchema}
                  onChange={(e) => setSrcSchema(e.target.value)}
                />
              )}
            </div>
          </div>

          <div className="panel-soft" style={{ padding: 10 }}>
            <div style={{ fontSize: 12, fontWeight: 600, marginBottom: 6 }}>{t('dbaTools.diffTargetHeader')}</div>
            <div style={{ display: 'flex', gap: 6, flexWrap: 'wrap' }}>
              <select
                className="select"
                style={{ flex: 1, minWidth: 140 }}
                value={dstConn.id}
                onChange={(e) => {
                  const next = connections.find((c) => c.id === e.target.value);
                  setDstConnId(e.target.value);
                  if (next) {
                    const opts = buildConnScopeOptions(next, pgSchemasByDb, demoMode);
                    setDstSchema(opts[0] || next.databases[0] || '');
                  }
                }}
              >
                {compatibleTargets.map((c) => (
                  <option key={c.id} value={c.id}>
                    {c.name} ({c.env} · {c.dialect})
                  </option>
                ))}
              </select>
              {dstOptions.length > 0 ? (
                <select className="select mono" value={dstSchema} onChange={(e) => setDstSchema(e.target.value)}>
                  {dstOptions.map((d) => (
                    <option key={d} value={d}>
                      {d}
                    </option>
                  ))}
                </select>
              ) : (
                <input
                  className="field mono"
                  style={{ width: 120 }}
                  placeholder="schema / db"
                  value={dstSchema}
                  onChange={(e) => setDstSchema(e.target.value)}
                />
              )}
            </div>
          </div>

          <div className="panel-soft" style={{ padding: 10 }}>
            <div style={{ fontSize: 12, fontWeight: 600, marginBottom: 6 }}>{t('dbaTools.diffOptionsHeader')}</div>
            <input
              className="field mono"
              style={{ width: '100%', marginBottom: 6 }}
              placeholder={t('dbaTools.diffScopePlaceholder')}
              value={scopeGroup}
              onChange={(e) => setScopeGroup(e.target.value)}
            />
            <div style={{ display: 'flex', gap: 10, flexWrap: 'wrap', fontSize: 12 }}>
              <label style={{ display: 'flex', alignItems: 'center', gap: 4 }}>
                <input
                  type="checkbox"
                  checked={ignore.autoIncrement}
                  onChange={(e) => setIgnore((g) => ({ ...g, autoIncrement: e.target.checked }))}
                />
                {t('dbaTools.diffIgnoreAutoInc')}
              </label>
              <label style={{ display: 'flex', alignItems: 'center', gap: 4 }}>
                <input
                  type="checkbox"
                  checked={ignore.comments}
                  onChange={(e) => setIgnore((g) => ({ ...g, comments: e.target.checked }))}
                />
                {t('dbaTools.diffIgnoreComments')}
              </label>
              <label style={{ display: 'flex', alignItems: 'center', gap: 4 }}>
                <input
                  type="checkbox"
                  checked={ignore.collation}
                  onChange={(e) => setIgnore((g) => ({ ...g, collation: e.target.checked }))}
                />
                {t('dbaTools.diffIgnoreCollation')}
              </label>
              <label style={{ display: 'flex', alignItems: 'center', gap: 4 }}>
                <input
                  type="checkbox"
                  checked={ignore.foldShards}
                  onChange={(e) => setIgnore((g) => ({ ...g, foldShards: e.target.checked }))}
                />
                {t('dbaTools.diffFoldShards')}
              </label>
            </div>
          </div>
        </div>

        {err && (
          <div className="notice error" style={{ marginTop: 10 }}>
            <Icon name="error" size={14} />
            {err}
          </div>
        )}
      </section>

      {report && (
        <section className="card" style={{ marginTop: 12 }}>
          <div className="kpi-grid">
            <div className="kpi">
              <div className="kpi-label">{t('dbaTools.diffKpiAdd')}</div>
              <div className="kpi-value" style={{ color: 'var(--ok)' }}>
                {report.addedCount}
              </div>
            </div>
            <div className="kpi">
              <div className="kpi-label">{t('dbaTools.diffKpiModify')}</div>
              <div className="kpi-value" style={{ color: 'var(--warn)' }}>
                {report.modifiedCount}
              </div>
            </div>
            <div className="kpi">
              <div className="kpi-label">{t('dbaTools.diffKpiDrop')}</div>
              <div className="kpi-value" style={{ color: report.droppedCount > 0 ? 'var(--danger)' : undefined }}>
                {report.droppedCount}
              </div>
            </div>
            <div className="kpi">
              <div className="kpi-label">{t('dbaTools.diffKpiIdentical')}</div>
              <div className="kpi-value">{report.identicalCount}</div>
            </div>
            <div className="kpi">
              <div className="kpi-label">{t('dbaTools.diffKpiDuration')}</div>
              <div className="kpi-value">{report.durationMs} ms</div>
            </div>
          </div>

          {report.targetEnv === 'PROD' && report.destructiveCount > 0 && (
            <div className="notice warn" style={{ marginTop: 10 }}>
              <Icon name="warning" size={14} />
              {t('dbaTools.diffProdDestructiveNotice', { count: report.destructiveCount.toLocaleString(locale) })}
            </div>
          )}

          {report.entries.length === 0 ? (
            <div className="empty-state" style={{ minHeight: 140 }}>
              <Icon name="check" size={22} style={{ color: 'var(--ok)' }} />
              <div className="big">{t('dbaTools.diffZeroTitle')}</div>
              <div className="muted">
                {t('dbaTools.diffZeroSubtitle', {
                  srcConn: report.sourceConnName,
                  srcSchema: report.sourceSchema,
                  dstConn: report.targetConnName,
                  dstSchema: report.targetSchema,
                })}
              </div>
            </div>
          ) : (
            <>
              <div className="toolbar-inline" style={{ marginTop: 12 }}>
                <span className="muted" style={{ fontSize: 12 }}>
                  {t('dbaTools.diffSelectedCount', {
                    selected: selectedList.length.toLocaleString(locale),
                    total: report.entries.length.toLocaleString(locale),
                  })}
                </span>
                <button
                  className="btn sm"
                  onClick={() => {
                    const next: Record<string, boolean> = {};
                    for (const e of report.entries) next[e.id] = !e.destructive;
                    setSelectedIds(next);
                  }}
                >
                  {t('dbaTools.diffSelectSafeBtn')}
                </button>
                <button
                  className="btn sm"
                  onClick={() => {
                    const next: Record<string, boolean> = {};
                    for (const e of report.entries) next[e.id] = true;
                    setSelectedIds(next);
                  }}
                >
                  {t('dbaTools.diffSelectAllBtn')}
                </button>
                <button className="btn sm" onClick={() => setSelectedIds({})}>
                  {t('dbaTools.diffClearBtn')}
                </button>
                <div style={{ marginLeft: 'auto', display: 'flex', gap: 6 }}>
                  <button
                    className="btn sm primary"
                    disabled={buildingPlan || selectedList.length === 0}
                    onClick={() => void generatePlan('forward')}
                  >
                    {buildingPlan ? t('dbaTools.diffGeneratingBtn') : t('dbaTools.diffGenForwardBtn', { count: selectedList.length })}
                  </button>
                  <button
                    className="btn sm"
                    disabled={buildingPlan || selectedList.length === 0}
                    onClick={() => void generatePlan('rollback')}
                  >
                    {t('dbaTools.diffGenRollbackBtn')}
                  </button>
                </div>
              </div>

              <div
                style={{
                  display: 'grid',
                  gridTemplateColumns: 'repeat(auto-fit, minmax(min(280px, 100%), 1fr))',
                  gap: 12,
                  marginTop: 10,
                }}
              >
                <div style={{ maxHeight: 420, overflowY: 'auto', border: '1px solid var(--border)', borderRadius: 6, minWidth: 0 }}>
                  <table className="table">
                    <thead>
                      <tr>
                        <th style={{ width: 32 }}>{t('dbaTools.diffColSel')}</th>
                        <th>{t('dbaTools.diffColAction')}</th>
                        <th>{t('dbaTools.diffColObject')}</th>
                        <th>{t('dbaTools.diffColSummary')}</th>
                      </tr>
                    </thead>
                    <tbody>
                      {report.entries.map((e) => {
                        const isActive = activeEntry?.id === e.id;
                        return (
                          <tr
                            key={e.id}
                            onClick={() => setActiveEntryId(e.id)}
                            style={{
                              cursor: 'pointer',
                              background: isActive ? 'var(--bg-hover)' : undefined,
                            }}
                          >
                            <td onClick={(ev) => ev.stopPropagation()}>
                              <input
                                type="checkbox"
                                checked={Boolean(selectedIds[e.id])}
                                onChange={(ev) => setSelectedIds((s) => ({ ...s, [e.id]: ev.target.checked }))}
                              />
                            </td>
                            <td style={{ whiteSpace: 'nowrap' }}>
                              <span
                                className={`tag ${
                                  e.action === 'drop' ? 'danger' : e.action === 'modify' ? 'warn' : 'ok'
                                }`}
                              >
                                {e.action.toUpperCase()}
                              </span>
                              {e.destructive && (
                                <span className="tag danger" style={{ marginLeft: 4 }}>
                                  {t('dbaTools.diffDestructiveTag')}
                                </span>
                              )}
                            </td>
                            <td className="mono" style={{ fontSize: 12 }}>
                              <div>{e.objectName}</div>
                              <div className="muted" style={{ fontSize: 11 }}>
                                {e.objectKind}
                              </div>
                            </td>
                            <td style={{ fontSize: 12 }}>{e.summary}</td>
                          </tr>
                        );
                      })}
                    </tbody>
                  </table>
                </div>

                <div className="panel-soft" style={{ padding: 12, display: 'flex', flexDirection: 'column', gap: 10, minWidth: 0 }}>
                  {activeEntry ? (
                    <>
                      <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
                        <span className="mono" style={{ fontWeight: 600 }}>
                          {activeEntry.objectName}
                        </span>
                        <span className="tag">{activeEntry.objectKind}</span>
                        <span className="muted" style={{ fontSize: 12 }}>
                          {activeEntry.summary}
                        </span>
                      </div>

                      <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(min(220px, 100%), 1fr))', gap: 8 }}>
                        <div style={{ minWidth: 0 }}>
                          <div className="muted" style={{ fontSize: 11.5, marginBottom: 4 }}>
                            {t('dbaTools.diffSourceDdlHeader')}
                          </div>
                          <pre className="pending-sql mono" style={{ maxHeight: 150 }}>
                            {activeEntry.sourceDdl || t('dbaTools.diffSourceMissingComment')}
                          </pre>
                        </div>
                        <div style={{ minWidth: 0 }}>
                          <div className="muted" style={{ fontSize: 11.5, marginBottom: 4 }}>
                            {t('dbaTools.diffTargetDdlHeader')}
                          </div>
                          <pre className="pending-sql mono" style={{ maxHeight: 150 }}>
                            {activeEntry.targetDdl || t('dbaTools.diffTargetMissingComment')}
                          </pre>
                        </div>
                      </div>

                      <div>
                        <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: 4 }}>
                          <span style={{ fontSize: 12, fontWeight: 600 }}>{t('dbaTools.diffForwardStepsHeader')}</span>
                          {activeEntry.forwardSteps && activeEntry.forwardSteps.length > 0 && (
                            <button
                              className="btn sm"
                              onClick={() =>
                                onCopy(
                                  activeEntry.forwardSteps!.map((s) => s.statement).join('\n'),
                                  t('dbaTools.diffCopiedForwardWhat', { obj: activeEntry.objectName })
                                )
                              }
                            >
                              {t('dbaTools.diffCopySqlBtn')}
                            </button>
                          )}
                        </div>
                        {(activeEntry.forwardSteps ?? []).map((st, idx) => (
                          <pre key={idx} className="pending-sql mono" style={{ marginBottom: 4 }}>
                            {`-- [Phase ${st.phase}] ${st.title} (${st.lock}${st.outsideTx ? t('dbaTools.diffOutsideTxSuffix') : ''})\n${st.statement}`}
                          </pre>
                        ))}
                      </div>

                      <div>
                        <div style={{ fontSize: 12, fontWeight: 600, marginBottom: 4 }}>{t('dbaTools.diffRollbackStepsHeader')}</div>
                        {(activeEntry.rollbackSteps ?? []).length === 0 ? (
                          <div className="muted" style={{ fontSize: 12 }}>
                            {t('dbaTools.diffNoRollbackNotice')}
                          </div>
                        ) : (
                          activeEntry.rollbackSteps!.map((st, idx) => (
                            <pre key={idx} className="pending-sql mono" style={{ marginBottom: 4 }}>
                              {`-- [Phase ${st.phase}] ${st.title}\n${st.statement}`}
                            </pre>
                          ))
                        )}
                      </div>
                    </>
                  ) : (
                    <div className="muted" style={{ padding: 24, textAlign: 'center' }}>
                      {t('dbaTools.diffEmptyDetailPrompt')}
                    </div>
                  )}
                </div>
              </div>
            </>
          )}
        </section>
      )}

      {activePlan && (
        <ChangePlanBar
          plan={activePlan}
          connName={dstConn.name}
          readOnly={dstConn.readOnly}
          demoMode={demoMode}
          onOpenInEditor={(sql, title) =>
            onOpenSql(
              sql,
              title,
              activePlan.connId || dstConn.id,
              activePlan.schema || report?.targetSchema || dstSchema
            )
          }
          onJobTrack={onJobTrack}
          onApplied={() => {
            setActivePlan(null);
            void runDiff();
          }}
          onClear={() => setActivePlan(null)}
        />
      )}
    </div>
  );
}
