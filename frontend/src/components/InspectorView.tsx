import { useCallback, useEffect, useRef, useState } from 'react';
import { getT, useI18n } from '../i18n';
import { Icon } from './Icon';
import { ChangePlanBar } from './ChangePlanBar';
import { MongoCreateIndexModal } from './MongoModals';
import {
  type AffinityColumnReport,
  type AffinityScanResult,
  type ObjectDetail,
  type ObjectStalenessResult,
  type RebuildColumnSpec,
  type SchemaProfileReport,
  type ShardAuditReport,
  type ValidatorPrecheckResult,
  checkObjectStalenessBackend,
  getCachedObjectDetailBackend,
  inspectObjectBackend,
  mongoIndexActionPlanBackend,
  mongoValidatorPlanBackend,
  mongoValidatorPrecheckBackend,
  planSQLiteRebuildBackend,
  schemaProfileResultBackend,
  scriptObjectBackend,
  shardAuditFixPlanBackend,
  shardAuditResultBackend,
  startAffinityScanBackend,
  startSchemaProfileBackend,
  startShardAuditBackend,
  switchShardAuditBaselineBackend,
  waitForJob,
} from '../api/client';
import { type ConnectionInfo, type GroupInfo, formatBytes, groupsFor } from '../demo/catalog';
import { pgSqlNamespace, splitPgScope } from '../lib/cell';
import { formatMongoCollRef } from '../lib/mongoHelpers';
import { crc16Slot, extractHashTag, quoteRedisArg } from '../lib/sql';
import type { CapabilityManifest, ChangePlan, InspectTarget, Job } from '../types';

interface InspectorViewProps {
  conn: ConnectionInfo;
  db: string;
  target?: InspectTarget;
  groups?: GroupInfo[];
  demoMode: boolean;
  capabilities?: CapabilityManifest;
  onChangeTarget: (t: InspectTarget) => void;
  onOpenSql: (sql: string, title: string) => void;
  onOpenRedisKey?: (key: string) => void;
  onCopy: (text: string, what: string) => void;
  onJobTrack?: (job: Job) => void;
  onRefreshCatalog?: () => void;
  onOpenSchemaDiff?: (scopeGroup?: string) => void;
  onOpenDesigner?: (table: string, groupKey?: string) => void;
  onOpenTransfer?: (table: string) => void;
}

function fmtBytes(n?: number): string {
  if (n === undefined || n === null || n < 0) return '—';
  if (n < 1024) return `${n} B`;
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`;
  if (n < 1024 * 1024 * 1024) return `${(n / (1024 * 1024)).toFixed(1)} MB`;
  return `${(n / (1024 * 1024 * 1024)).toFixed(2)} GB`;
}

function buildDemoShardAudit(conn: ConnectionInfo, db: string, groupKey: string, baseline: 'majority' | 'representative', repTable?: string): ShardAuditReport {
  const cleanPrefix = (groupKey || '@orders').replace(/^@/, '');
  const baseTbl = repTable?.trim() || `${cleanPrefix}_0000`;
  const anomTables = [`${cleanPrefix}_0128`, `${cleanPrefix}_0512`, `${cleanPrefix}_1024`];
  const isRepBaseline = baseline === 'representative' && anomTables.includes(baseTbl);
  const anomCluster = {
    clusterId: 'anom-missing-idx',
    colFp: 'a891d0e4f2b1',
    idxFp: '71c309e2a41b',
    tableCount: isRepBaseline ? 4093 : 3,
    representative: anomTables[0],
    sampleTables: anomTables,
    anomalousTables: isRepBaseline ? undefined : anomTables,
    isBaseline: isRepBaseline,
    fixable: !isRepBaseline,
    diffs: isRepBaseline
      ? []
      : [
          {
            kind: 'missing_index',
            name: 'idx_orders_status_ctime',
            baselineDef: 'INDEX (status, created_at)',
            actualDef: '',
            additiveFixable: true,
          },
          {
            kind: 'extra_column',
            name: 'tmp_migration_tag',
            baselineDef: '',
            actualDef: 'VARCHAR(32)',
            additiveFixable: false,
          },
        ],
  };
  const majCluster = {
    clusterId: 'maj-standard',
    colFp: 'a891d0e4f2b1',
    idxFp: '99f420c108dd',
    tableCount: isRepBaseline ? 3 : 4093,
    representative: `${cleanPrefix}_0000`,
    sampleTables: [`${cleanPrefix}_0000`, `${cleanPrefix}_0001`, `${cleanPrefix}_0002`],
    anomalousTables: isRepBaseline ? [`${cleanPrefix}_0000`, `${cleanPrefix}_0001`, `${cleanPrefix}_0002`] : undefined,
    isBaseline: !isRepBaseline,
    fixable: false,
    diffs: isRepBaseline
      ? [
          {
            kind: 'extra_index',
            name: 'idx_orders_status_ctime',
            baselineDef: '',
            actualDef: 'INDEX (status, created_at)',
            additiveFixable: false,
          },
        ]
      : [],
  };
  return {
    auditId: `demo-audit-${Date.now()}`,
    connId: conn.id,
    schema: db || 'main',
    groupKey: groupKey || '@orders',
    engine: conn.dialect,
    baselineMode: baseline,
    baselineTable: baseTbl,
    baselineColFp: 'a891d0e4f2b1',
    baselineIdxFp: isRepBaseline ? '71c309e2a41b' : '99f420c108dd',
    totalShards: 4096,
    consistentShards: isRepBaseline ? 3 : 4093,
    anomalousShards: isRepBaseline ? 4093 : 3,
    fixableShards: isRepBaseline ? 0 : 3,
    durationMs: 38,
    previousAnomalous: 5,
    clusters: isRepBaseline ? [anomCluster, majCluster] : [majCluster, anomCluster],
  };
}

function buildDemoObjectDetail(conn: ConnectionInfo, db: string, name: string): ObjectDetail {
  const t = getT();
  const g = groupsFor(db).find((x) => x.templateName === name || x.key === name) ?? groupsFor(db)[0];
  const tbl = g?.templateName || name || 'orders';
  if (conn.dialect === 'redis') {
    const k = name && !name.startsWith('@') ? name : tbl;
    const isHash = k.includes('profile') || g?.columns?.some((c) => c.name === 'field');
    const isZset = k.includes('cart:') || k.includes('leaderboard');
    const isStream = k.startsWith('stream:');
    const rType = isHash ? 'hash' : isZset ? 'zset' : isStream ? 'stream' : 'string';
    const slot = crc16Slot(k);
    const tag = extractHashTag(k);
    return {
      engine: 'redis',
      schema: db || 'db0',
      table: k,
      kind: g?.kind === 'single' ? 'key' : 'key_group',
      estimatedRows: g?.estimatedRows ?? 1,
      primaryKeys: g?.columns?.filter((c) => c.pk).map((c) => c.name) ?? [],
      uniqueKeys: [],
      noPK: false,
      columns: (g?.columns ?? [{ name: 'value', type: rType }]).map((c) => ({
        name: c.name,
        type: c.type,
        nullable: Boolean(c.nullable),
        primaryKey: Boolean(c.pk),
        uniqueKey: false,
      })),
      indexes: [],
      foreignKeys: [],
      triggers: [],
      engineMeta: {
        redisType: rType,
        encoding: isHash ? 'listpack' : isZset ? 'skiplist' : isStream ? 'stream' : 'embstr',
        memoryBytes: String(g?.dataBytes && g.count > 0 ? Math.min(65536, Math.round(g.dataBytes / Math.max(1, g.count))) : 1024),
        pttlMs: k.startsWith('order:lock:') ? '28400' : '-1',
        length: isHash ? '4' : isZset ? '3' : isStream ? '245000' : '128',
        slot: String(slot),
        hashTag: tag,
      },
      createSql: `# Key: ${k} | Type: ${rType} | Slot: #${slot}\nTYPE ${k}\nPTTL ${k}\n${isHash ? `HGETALL ${k}` : isZset ? `ZRANGE ${k} 0 99 WITHSCORES` : isStream ? `XRANGE ${k} - + COUNT 50` : `GET ${k}`}`,
      schemaFingerprint: `demo-redis-${k}`,
      inspectedAt: new Date().toISOString(),
    };
  }
  if (conn.dialect === 'mongodb') {
    const cols = (g?.columns ?? [
      { name: '_id', type: 'ObjectId', pk: true },
      { name: 'userId', type: 'Int64' },
      { name: 'status', type: 'String' },
      { name: 'amount', type: t('inspector.demoPolymorphicType') },
      { name: 'vipTier', type: 'String', nullable: true },
      { name: 'items', type: 'Array' },
      { name: 'createdAt', type: 'Date' },
    ]).map((c) => ({
      name: c.name,
      type: c.type,
      nullable: Boolean(c.nullable),
      primaryKey: Boolean(c.pk) || c.name === '_id',
      uniqueKey: false,
    }));
    const idxStats = [
      {
        name: '_id_',
        columns: ['_id (1)'],
        unique: true,
        primary: true,
        indexType: 'B-Tree',
        visible: true,
        valid: true,
        sizeBytes: 38 * 1024 * 1024,
        scanCount: 1_942_100,
      },
      {
        name: 'idx_userId_createdAt',
        columns: ['userId (1)', 'createdAt (-1)'],
        unique: false,
        primary: false,
        indexType: 'Compound',
        visible: true,
        valid: true,
        sizeBytes: 64 * 1024 * 1024,
        scanCount: 412_880,
      },
      {
        name: 'idx_legacy_coupon',
        columns: ['couponCode (1)'],
        unique: false,
        primary: false,
        indexType: 'Sparse',
        visible: true,
        valid: true,
        sizeBytes: 22 * 1024 * 1024,
        scanCount: 0,
        unused: true,
      },
    ];
    return {
      engine: 'mongodb',
      schema: db || 'shop_mongo',
      table: tbl,
      kind: 'collection',
      estimatedRows: g?.estimatedRows ?? 284_200,
      primaryKeys: ['_id'],
      uniqueKeys: [],
      noPK: false,
      columns: cols,
      indexes: idxStats.map((ix) => ({ name: ix.name, columns: ix.columns, unique: ix.unique })),
      indexStats: idxStats,
      indexCaveats: [
        t('inspector.mongoIndexCaveat'),
      ],
      createSql: JSON.stringify(
        {
          name: tbl,
          type: 'collection',
          options: {
            validationLevel: 'moderate',
            validationAction: 'warn',
          },
        },
        null,
        2
      ),
      storageSummary: { engine: 'wiredTiger', dataBytes: String(480 * 1024 * 1024) },
    };
  }
  const strict = conn.dialect === 'sqlite' && tbl === 'events_strict';
  const withoutRowId = conn.dialect === 'sqlite' && tbl === 'kv_cache';
  const cols = (g?.columns ?? [
    { name: 'id', type: 'INTEGER', pk: true },
    { name: 'user_id', type: 'INTEGER' },
    { name: 'amount', type: 'INT' },
    { name: 'note', type: 'TEXT', nullable: true },
  ]).map((c) => ({
    name: c.name,
    type: c.type,
    affinity: conn.dialect === 'sqlite' ? sqliteAff(c.type) : undefined,
    nullable: Boolean(c.nullable),
    primaryKey: Boolean(c.pk),
    uniqueKey: false,
  }));
  return {
    engine: conn.dialect,
    schema: db || 'main',
    table: tbl,
    kind: tbl === 'docs_fts' ? 'virtual_table' : 'table',
    estimatedRows: g?.estimatedRows ?? 12400,
    primaryKeys: cols.filter((c) => c.primaryKey).map((c) => c.name),
    uniqueKeys: [],
    columns: cols,
    indexes: (g?.indexes ?? [{ name: 'PRIMARY', columns: ['id'], unique: true }]).map((ix) => ({
      name: ix.name,
      columns: ix.columns,
      unique: Boolean(ix.unique),
    })),
    foreignKeys:
      conn.dialect === 'sqlite' && tbl === 'sqlite_orders'
        ? [{ id: 0, columns: ['user_id'], refTable: 'sqlite_users', refColumns: ['id'], onUpdate: 'NO ACTION', onDelete: 'RESTRICT' }]
        : [],
    triggers:
      conn.dialect === 'sqlite' && tbl === 'sqlite_orders'
        ? [{ name: 'tr_orders_audit', table: 'sqlite_orders', sql: 'CREATE TRIGGER tr_orders_audit AFTER INSERT ON sqlite_orders BEGIN INSERT INTO audit_log VALUES (NEW.id); END;' }]
        : [],
    noPK: cols.every((c) => !c.primaryKey),
    strict,
    withoutRowId,
    virtualModule: tbl === 'docs_fts' ? 'FTS5' : undefined,
    shadowTables: tbl === 'docs_fts' ? ['docs_fts_data', 'docs_fts_idx', 'docs_fts_content', 'docs_fts_docsize', 'docs_fts_config'] : undefined,
    createSql:
      conn.dialect === 'sqlite'
        ? `CREATE TABLE "${tbl}" (\n${cols.map((c) => `  "${c.name}" ${c.type}${c.primaryKey ? ' PRIMARY KEY' : ''}${c.nullable ? '' : ' NOT NULL'}`).join(',\n')}\n)${withoutRowId ? ' WITHOUT ROWID' : ''}${strict ? ' STRICT' : ''};`
        : `CREATE TABLE ${tbl} (...);`,
    indexStats: (g?.indexes ?? [{ name: 'PRIMARY', columns: ['id'], unique: true }]).map((ix, i) => ({
      name: ix.name,
      columns: ix.columns,
      unique: Boolean(ix.unique),
      primary: ix.name === 'PRIMARY' || i === 0,
      indexType: conn.dialect === 'postgres' ? 'btree' : 'BTREE',
      visible: true,
      valid: true,
      sizeBytes: 1024 * 1024 * (i === 0 ? 128 : 44),
      scanCount: i === 2 ? 0 : 48200 / (i + 1),
      unused: i === 2,
      redundantOf: i === 2 ? 'PRIMARY' : undefined,
      dropHintSql:
        i === 0
          ? undefined
          : conn.dialect === 'postgres'
            ? `DROP INDEX CONCURRENTLY IF EXISTS "${db || 'public'}"."${ix.name}";`
            : conn.dialect === 'sqlite'
              ? `DROP INDEX IF EXISTS "${ix.name}";`
              : `ALTER TABLE \`${tbl}\` DROP INDEX \`${ix.name}\`;`,
      rebuildHintSql:
        conn.dialect === 'postgres'
          ? `REINDEX INDEX CONCURRENTLY "${db || 'public'}"."${ix.name}";`
          : undefined,
    })),
    indexCaveats:
      conn.dialect === 'postgres'
        ? [
            t('inspector.pgIndexCaveat1'),
            t('inspector.pgIndexCaveat2'),
          ]
        : undefined,
    partitions:
      conn.dialect === 'sqlite'
        ? undefined
        : [
            { name: 'p202510', strategy: 'RANGE', expression: 'created_at', bound: '2025-11-01', rows: 1_240_000, dataBytes: 320 * 1024 * 1024, indexBytes: 96 * 1024 * 1024 },
            { name: 'p202511', strategy: 'RANGE', expression: 'created_at', bound: '2025-12-01', rows: 1_510_000, dataBytes: 392 * 1024 * 1024, indexBytes: 118 * 1024 * 1024 },
            { name: 'pmax', strategy: 'RANGE', expression: 'created_at', bound: 'MAXVALUE', rows: 42_000, dataBytes: 12 * 1024 * 1024, indexBytes: 4 * 1024 * 1024, isMaxValue: true },
          ],
    partitionIndexHelperSql:
      conn.dialect === 'postgres'
        ? `${t('inspector.pgPartIndexHelperComment')}\nCREATE INDEX idx_${tbl}_ctime_part_p202511 ON "${db || 'public'}"."${tbl}_p202511" (created_at) /* CONCURRENTLY */;\nCREATE INDEX idx_${tbl}_ctime ON ONLY "${db || 'public'}"."${tbl}" (created_at);\nALTER INDEX "${db || 'public'}"."idx_${tbl}_ctime" ATTACH PARTITION "${db || 'public'}"."idx_${tbl}_ctime_part_p202511";`
        : undefined,
    checkConstraints: [
      { name: `chk_${tbl}_positive_id`, expression: 'id > 0' },
    ],
    rlsEnabled: conn.dialect === 'postgres',
    rlsPolicies:
      conn.dialect === 'postgres'
        ? [{ name: 'tenant_isolation', command: 'ALL', permissive: true, roles: ['app_user'], usingExpr: "tenant_id = current_setting('app.tenant_id')::bigint", checkExpr: "tenant_id = current_setting('app.tenant_id')::bigint" }]
        : undefined,
    storageSummary:
      conn.dialect === 'sqlite'
        ? { strict: String(strict), withoutRowId: String(withoutRowId) }
        : { engine: conn.dialect === 'postgres' ? 'heap' : 'InnoDB', rowFormat: conn.dialect === 'postgres' ? 'TOAST' : 'Dynamic', dataBytes: String(724 * 1024 * 1024) },
  };
}

function sqliteAff(t: string): string {
  const u = (t || '').toUpperCase();
  if (u.includes('INT')) return 'INTEGER';
  if (u.includes('CHAR') || u.includes('CLOB') || u.includes('TEXT')) return 'TEXT';
  if (!u || u.includes('BLOB')) return 'BLOB';
  if (u.includes('REAL') || u.includes('FLOA') || u.includes('DOUB')) return 'REAL';
  return 'NUMERIC';
}

function buildDemoSchemaProfile(conn: ConnectionInfo, db: string, coll: string, size: number): SchemaProfileReport {
  const draft = {
    bsonType: 'object',
    required: ['_id', 'userId', 'status', 'createdAt'],
    properties: {
      _id: { bsonType: 'objectId' },
      userId: { bsonType: 'long' },
      status: { bsonType: 'string' },
      amount: { bsonType: ['decimal', 'string'] },
      vipTier: { bsonType: ['string', 'null'] },
      items: {
        bsonType: 'array',
        items: {
          bsonType: 'object',
          properties: {
            sku: { bsonType: 'string' },
            qty: { bsonType: 'int' },
          },
        },
      },
      createdAt: { bsonType: 'date' },
    },
  };
  return {
    profileId: `demo-prof-${Date.now()}`,
    connId: conn.id,
    db: db || 'shop_mongo',
    collection: coll || 'orders',
    sampleSize: size,
    estimatedTotal: 284_200,
    randomCursorUsed: true,
    durationMs: 42,
    validationLevel: 'moderate',
    validationAction: 'warn',
    candidateRequired: ['_id', 'userId', 'status', 'createdAt'],
    draftValidatorJson: JSON.stringify(draft, null, 2),
    fields: [
      {
        path: '_id',
        depth: 1,
        count: size,
        presencePct: 100,
        types: [{ bsonType: 'objectId', count: size, pct: 100 }],
        polymorphic: false,
        minValue: 'ObjectId("675401a...")',
        maxValue: 'ObjectId("675498f...")',
      },
      {
        path: 'userId',
        depth: 1,
        count: size,
        presencePct: 100,
        types: [{ bsonType: 'long', count: size, pct: 100 }],
        polymorphic: false,
        minValue: '9007199254740993',
        maxValue: '9007199254749812',
      },
      {
        path: 'status',
        depth: 1,
        count: size,
        presencePct: 100,
        types: [{ bsonType: 'string', count: size, pct: 100 }],
        polymorphic: false,
        topValues: [
          { value: '"PAID"', count: Math.round(size * 0.68) },
          { value: '"PENDING"', count: Math.round(size * 0.21) },
          { value: '"REFUNDED"', count: Math.round(size * 0.11) },
        ],
      },
      {
        path: 'amount',
        depth: 1,
        count: size,
        presencePct: 100,
        types: [
          { bsonType: 'decimal', count: Math.round(size * 0.942), pct: 94.2 },
          { bsonType: 'string', count: size - Math.round(size * 0.942), pct: 5.8 },
        ],
        polymorphic: true,
        minValue: 'NumberDecimal("1.00")',
        maxValue: 'NumberDecimal("19840.50")',
      },
      {
        path: 'vipTier',
        depth: 1,
        count: Math.round(size * 0.72),
        presencePct: 72.0,
        types: [
          { bsonType: 'string', count: Math.round(size * 0.61), pct: 84.7 },
          { bsonType: 'null', count: Math.round(size * 0.11), pct: 15.3 },
        ],
        polymorphic: false,
        topValues: [
          { value: '"GOLD"', count: Math.round(size * 0.38) },
          { value: '"BLACK_VIP"', count: Math.round(size * 0.23) },
        ],
      },
      {
        path: 'items[].sku',
        depth: 2,
        count: Math.round(size * 0.96),
        presencePct: 96.0,
        types: [{ bsonType: 'string', count: Math.round(size * 0.96), pct: 100 }],
        polymorphic: false,
        topValues: [
          { value: '"SKU-PRO-101"', count: Math.round(size * 0.24) },
          { value: '"SKU-STD-204"', count: Math.round(size * 0.19) },
        ],
      },
      {
        path: 'createdAt',
        depth: 1,
        count: size,
        presencePct: 100,
        types: [{ bsonType: 'date', count: size, pct: 100 }],
        polymorphic: false,
        minValue: '2026-11-01T00:00:00Z',
        maxValue: '2026-12-09T11:45:00Z',
      },
    ],
  };
}

export function InspectorView({
  conn,
  db,
  target,
  groups,
  demoMode,
  capabilities,
  onChangeTarget,
  onOpenSql,
  onOpenRedisKey,
  onCopy,
  onJobTrack,
  onRefreshCatalog,
  onOpenSchemaDiff,
  onOpenDesigner,
  onOpenTransfer,
}: InspectorViewProps) {
  const { t, locale } = useI18n();
  type InspectorTab = 'schema_profile' | 'columns' | 'indexes' | 'storage' | 'constraints' | 'ddl' | 'drift' | 'rebuild';
  const [subTab, setSubTab] = useState<InspectorTab>(() => (target?.tab as InspectorTab) ?? (conn.dialect === 'mongodb' ? 'schema_profile' : 'columns'));
  const [objName, setObjName] = useState(target?.name || '');
  const [activeObjName, setActiveObjName] = useState(target?.name || '');
  const [detail, setDetail] = useState<ObjectDetail | null>(null);
  const [ddlText, setDdlText] = useState('');
  const [loading, setLoading] = useState(false);
  const [err, setErr] = useState<string | null>(null);
  const [staleInfo, setStaleInfo] = useState<ObjectStalenessResult | null>(null);
  const [checkingStale, setCheckingStale] = useState(false);
  const [staleCheckErr, setStaleCheckErr] = useState<string | null>(null);
  const [verifiedAt, setVerifiedAt] = useState<string | null>(null);
  const loadSeqRef = useRef(0);
  const lastTargetReqRef = useRef<number | undefined>(target?.requestSeq);
  const connRef = useRef(conn);
  connRef.current = conn;
  const detailTableRef = useRef<string | undefined>(undefined);
  detailTableRef.current = detail?.table;
  const activeObjNameRef = useRef(activeObjName);
  activeObjNameRef.current = activeObjName;

  // SQLite Affinity Audit state
  const [affScan, setAffScan] = useState<AffinityScanResult | null>(null);
  const [scanningAff, setScanningAff] = useState(false);

  // Phase 7: Shard Drift Audit state
  const resolvedGroups = groups && groups.length > 0 ? groups : groupsFor(demoMode ? db : '');
  const resolvedGroupsRef = useRef(resolvedGroups);
  resolvedGroupsRef.current = resolvedGroups;
  const [driftGroup, setDriftGroup] = useState(() => {
    const matched = resolvedGroups.find((g) => g.key === target?.name || g.templateName === target?.name);
    return matched?.key || resolvedGroups.find((g) => g.count > 1)?.key || resolvedGroups[0]?.key || '@orders';
  });
  const [driftConcurrency, setDriftConcurrency] = useState(4);
  const [driftBaseline, setDriftBaseline] = useState<'majority' | 'representative'>('majority');
  const [driftRepTable, setDriftRepTable] = useState('');
  const [drifting, setDrifting] = useState(false);
  const [auditReport, setAuditReport] = useState<ShardAuditReport | null>(null);
  const [selectedFixTables, setSelectedFixTables] = useState<Record<string, boolean>>({});
  const [planningFix, setPlanningFix] = useState(false);
  const [showPartHelper, setShowPartHelper] = useState(false);

  // SQLite 12-Step Safe Rebuild Wizard state
  const [rebuildCols, setRebuildCols] = useState<RebuildColumnSpec[]>([]);
  const [rebuildStrict, setRebuildStrict] = useState(false);
  const [rebuildWithoutRowID, setRebuildWithoutRowID] = useState(false);
  const [planningRebuild, setPlanningRebuild] = useState(false);
  const [activePlan, setActivePlan] = useState<ChangePlan | null>(null);
  const [createIdxOpen, setCreateIdxOpen] = useState(false);

  // MongoDB Schema Profiler & Validator state (D04)
  const [sampleSize, setSampleSize] = useState<number>(1000);
  const [profileRep, setProfileRep] = useState<SchemaProfileReport | null>(null);
  const [profiling, setProfiling] = useState(false);
  const [validatorDraft, setValidatorDraft] = useState('');
  const [valLevel, setValLevel] = useState<'moderate' | 'strict' | 'off'>('moderate');
  const [valAction, setValAction] = useState<'warn' | 'error'>('warn');
  const [precheckRes, setPrecheckRes] = useState<ValidatorPrecheckResult | null>(null);
  const [prechecking, setPrechecking] = useState(false);

  const availObjects = resolvedGroups.map((g) => g.templateName);

  const initRebuildFromDetail = useCallback((det: ObjectDetail) => {
    let pkIdx = 0;
    setRebuildCols(
      det.columns.map((c) => ({
        name: c.name,
        sourceColumn: c.name,
        type: c.type || (det.engine === 'sqlite' ? 'TEXT' : 'varchar(64)'),
        notNull: !c.nullable,
        defaultExpr: c.defaultVal || '',
        primaryKey: c.primaryKey ? ++pkIdx : 0,
        unique: c.uniqueKey,
        castMode: '',
      }))
    );
    setRebuildStrict(Boolean(det.strict));
    setRebuildWithoutRowID(Boolean(det.withoutRowId));
    setActivePlan(null);
  }, []);

  const loadObject = useCallback(
    async (name: string, opts?: { forceRefresh?: boolean }) => {
      const cleanName = name.trim();
      if (!cleanName) return;
      const seq = ++loadSeqRef.current;
      setErr(null);
      setStaleCheckErr(null);
      setAffScan(null);

      try {
        if (demoMode) {
          const det = buildDemoObjectDetail(connRef.current, db, cleanName);
          if (seq !== loadSeqRef.current) return;
          setDetail(det);
          setDdlText(det.createSql ?? '');
          initRebuildFromDetail(det);
          setStaleInfo(null);
          setCheckingStale(false);
          setVerifiedAt(new Date().toISOString());
          setLoading(false);
          return;
        }

        const defaultNs = conn.dialect === 'sqlite' ? 'main' : conn.dialect === 'postgres' ? 'public' : '';
        const pg = !demoMode && conn.dialect === 'postgres' ? splitPgScope(db, conn.defaultDatabase, conn.databases) : null;
        const path = {
          catalog: target?.catalog || pg?.database || db || defaultNs,
          namespace: target?.namespace || pg?.schema || db || defaultNs,
          kind: target?.kind || 'table',
          name: cleanName,
        };

        if (!opts?.forceRefresh) {
          const cached = await getCachedObjectDetailBackend(conn.id, path).catch(() => null);
          if (seq !== loadSeqRef.current) return;

          if (cached && !cached.partialCache) {
            setDetail(cached);
            setDdlText(cached.createSql || cached.ddl || '');
            initRebuildFromDetail(cached);
            setStaleInfo(null);
            setVerifiedAt(null);
            setLoading(false);
            setCheckingStale(true);

            try {
              const res = await checkObjectStalenessBackend(conn.id, path, cached.schemaFingerprint || '');
              if (seq !== loadSeqRef.current) return;
              if (res.notFound || res.changed) {
                setStaleInfo(res);
                setVerifiedAt(null);
              } else {
                setStaleInfo(null);
                setVerifiedAt(res.checkedAt || new Date().toISOString());
              }
            } catch (ce) {
              if (seq !== loadSeqRef.current) return;
              setStaleCheckErr(ce instanceof Error ? ce.message : String(ce));
            } finally {
              if (seq === loadSeqRef.current) {
                setCheckingStale(false);
              }
            }
            return;
          }

          if (cached && cached.partialCache) {
            setDetail(cached);
            setDdlText(cached.createSql || cached.ddl || '');
            initRebuildFromDetail(cached);
            setStaleInfo(null);
            setVerifiedAt(null);
            setLoading(true);
          } else {
            if (detailTableRef.current && detailTableRef.current !== cleanName) {
              setDetail(null);
            }
            setStaleInfo(null);
            setVerifiedAt(null);
            setLoading(true);
          }
        } else {
          setLoading(true);
          setCheckingStale(false);
        }

        const det = await inspectObjectBackend(conn.id, path);
        if (seq !== loadSeqRef.current) return;
        setDetail(det);
        setDdlText(det.createSql || det.ddl || '');
        initRebuildFromDetail(det);
        setStaleInfo(null);
        setStaleCheckErr(null);
        setVerifiedAt(det.inspectedAt || new Date().toISOString());
      } catch (e) {
        if (seq !== loadSeqRef.current) return;
        setErr(e instanceof Error ? e.message : String(e));
      } finally {
        if (seq === loadSeqRef.current) {
          setLoading(false);
        }
      }
    },
    [conn.id, conn.dialect, db, demoMode, initRebuildFromDetail, target?.catalog, target?.kind, target?.namespace, locale]
  );

  const loadObjectRef = useRef(loadObject);
  loadObjectRef.current = loadObject;

  useEffect(() => {
    if (target?.tab) {
      setSubTab(target.tab as InspectorTab);
    }
    if (target?.name) {
      setObjName(target.name);
      const matched = resolvedGroupsRef.current.find((g) => g.key === target.name || g.templateName === target.name);
      if (matched) setDriftGroup(matched.key);
      if (target.name !== activeObjNameRef.current) {
        lastTargetReqRef.current = target.requestSeq;
        setActiveObjName(target.name);
      } else if (target.requestSeq && target.requestSeq !== lastTargetReqRef.current) {
        lastTargetReqRef.current = target.requestSeq;
        void loadObjectRef.current(target.name);
      }
    }
  }, [target]);

  useEffect(() => {
    if (activeObjName) {
      void loadObject(activeObjName);
    }
  }, [activeObjName, loadObject]);

  useEffect(() => {
    if (conn.dialect === 'redis' && !['columns', 'storage', 'ddl'].includes(subTab)) {
      setSubTab('columns');
    }
  }, [conn.dialect, subTab]);

  const runSchemaProfile = useCallback(
    async (collName: string, size = sampleSize) => {
      if (conn.dialect !== 'mongodb' || !collName.trim()) return;
      setProfiling(true);
      setErr(null);
      setPrecheckRes(null);
      try {
        if (demoMode) {
          await new Promise((r) => setTimeout(r, 140));
          const rep = buildDemoSchemaProfile(conn, db, collName, size);
          setProfileRep(rep);
          setValidatorDraft(rep.draftValidatorJson);
          setValLevel((rep.validationLevel as 'moderate' | 'strict' | 'off') || 'moderate');
          setValAction((rep.validationAction as 'warn' | 'error') || 'warn');
          return;
        }
        const initial = await startSchemaProfileBackend(conn.id, db || 'test', collName, size);
        onJobTrack?.(initial);
        const done = await waitForJob(initial, onJobTrack);
        if (done.state === 'failed') {
          throw new Error(done.error || t('inspector.schemaProfileFailedErr'));
        }
        const rep = await schemaProfileResultBackend(done.id).catch(() => done.result as SchemaProfileReport);
        if (rep) {
          setProfileRep(rep);
          setValidatorDraft(rep.draftValidatorJson || rep.currentValidator || '');
          if (rep.validationLevel === 'strict' || rep.validationLevel === 'off' || rep.validationLevel === 'moderate') {
            setValLevel(rep.validationLevel);
          }
          if (rep.validationAction === 'warn' || rep.validationAction === 'error') {
            setValAction(rep.validationAction);
          }
        }
      } catch (e) {
        setErr(e instanceof Error ? e.message : String(e));
      } finally {
        setProfiling(false);
      }
    },
    [conn, db, demoMode, onJobTrack, sampleSize, t]
  );

  useEffect(() => {
    if (conn.dialect === 'mongodb' && subTab === 'schema_profile' && activeObjName) {
      void runSchemaProfile(activeObjName, sampleSize);
    }
  }, [conn.dialect, subTab, activeObjName]);

  const handleValidatorPrecheck = async () => {
    const coll = detail?.table || activeObjName || objName;
    if (!coll || !validatorDraft.trim()) return;
    setPrechecking(true);
    setErr(null);
    try {
      if (demoMode) {
        await new Promise((r) => setTimeout(r, 120));
        setPrecheckRes({
          nonCompliantCount: 74,
          sampleFindMql: `${formatMongoCollRef(coll)}.find({ $nor: [{ $jsonSchema: ${validatorDraft.replace(/\s+/g, ' ')} }] }).limit(50)`,
          durationMs: 19,
        });
        return;
      }
      setPrecheckRes(await mongoValidatorPrecheckBackend(conn.id, db || 'test', coll, validatorDraft));
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
    } finally {
      setPrechecking(false);
    }
  };

  const handleValidatorPlan = async () => {
    const coll = detail?.table || activeObjName || objName;
    if (!coll || !validatorDraft.trim()) return;
    setErr(null);
    try {
      if (demoMode) {
        const stmt = `db.runCommand({ collMod: ${JSON.stringify(coll)}, validator: { $jsonSchema: ${validatorDraft} }, validationLevel: ${JSON.stringify(valLevel)}, validationAction: ${JSON.stringify(valAction)} })`;
        setActivePlan({
          id: `demo-val-${Date.now()}`,
          connId: conn.id,
          kind: 'mongo_validator',
          schema: db || 'shop_mongo',
          engine: 'mongodb',
          env: conn.env,
          title: t('inspector.validatorPlanTitle', { coll, level: valLevel, action: valAction }),
          targetObject: coll,
          risk: valLevel === 'strict' ? 'high' : 'low',
          confirmMode: conn.env === 'PROD' ? 'conn_and_object' : 'click',
          warnings: [t('inspector.validatorPlanWarn')],
          steps: [{ index: 1, title: `collMod ${coll} validator`, statement: stmt, lock: 'metadata' }],
          combinedScript: stmt,
          createdAt: Date.now(),
        });
        return;
      }
      setActivePlan(await mongoValidatorPlanBackend(conn.id, db || 'test', coll, validatorDraft, valLevel, valAction));
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
    }
  };

  const handleMongoIndexPlan = async (indexName: string, action: 'hide' | 'unhide' | 'drop') => {
    const coll = detail?.table || activeObjName || objName;
    if (!coll || !indexName) return;
    setErr(null);
    try {
      if (demoMode) {
        const stmt =
          action === 'drop'
            ? `${formatMongoCollRef(coll)}.dropIndex(${JSON.stringify(indexName)})`
            : `db.runCommand({ collMod: ${JSON.stringify(coll)}, index: { name: ${JSON.stringify(indexName)}, hidden: ${action === 'hide'} } })`;
        setActivePlan({
          id: `demo-idx-${Date.now()}`,
          connId: conn.id,
          kind: `mongo_index_${action}`,
          schema: db || 'shop_mongo',
          engine: 'mongodb',
          env: conn.env,
          title: `${action === 'drop' ? t('inspector.idxActionDrop') : action === 'hide' ? t('inspector.idxActionHide') : t('inspector.idxActionUnhide')} · ${coll}.${indexName}`,
          targetObject: `${coll}.${indexName}`,
          risk: action === 'drop' ? 'destructive' : 'low',
          confirmMode: conn.env === 'PROD' ? (action === 'drop' ? 'conn_and_object' : 'conn_name') : 'click',
          warnings: action === 'drop' ? [t('inspector.idxDropWarn')] : [],
          steps: [{ index: 1, title: `${action} ${indexName}`, statement: stmt, lock: 'metadata' }],
          combinedScript: stmt,
          createdAt: Date.now(),
        });
        return;
      }
      setActivePlan(await mongoIndexActionPlanBackend(conn.id, db || 'test', coll, indexName, action));
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
    }
  };

  useEffect(() => {
    if (subTab !== 'ddl' || demoMode || !detail || ddlText) return;
    const defaultNs = conn.dialect === 'sqlite' ? 'main' : conn.dialect === 'postgres' ? 'public' : '';
    const pg = conn.dialect === 'postgres' ? splitPgScope(db, conn.defaultDatabase, conn.databases) : null;
    const path = {
      catalog: target?.catalog || pg?.database || db || defaultNs,
      namespace: target?.namespace || pg?.schema || db || defaultNs,
      kind: target?.kind || 'table',
      name: detail.table,
    };
    void scriptObjectBackend(conn.id, path)
      .then((ddl) => {
        if (ddl) setDdlText(ddl);
      })
      .catch(() => {});
  }, [subTab, demoMode, detail, ddlText, conn.id, conn.dialect, db, target?.catalog, target?.kind, target?.namespace]);

  const runAffinityScan = async (mode: 'sample' | 'full') => {
    if (!detail) return;
    setScanningAff(true);
    setErr(null);
    try {
      if (demoMode) {
        await new Promise((r) => setTimeout(r, 250));
        const cols: AffinityColumnReport[] = detail.columns.map((c) => {
          const drift = c.name === 'amount' ? 14 : 0;
          return {
            column: c.name,
            declaredType: c.type,
            affinity: c.affinity ?? sqliteAff(c.type),
            counts: drift > 0 ? { integer: 9840, text: drift, null: 20 } : { [String((c.affinity ?? 'text')).toLowerCase()]: 9874 },
            totalScanned: 9874,
            driftCount: drift,
            locateDriftSql: drift > 0 ? `SELECT * FROM "${detail.table}" WHERE typeof("${c.name}") IN ('text', 'blob') LIMIT 200;` : undefined,
          };
        });
        setAffScan({ schema: detail.schema, table: detail.table, mode, columns: cols, durationMs: 38 });
        return;
      }
      const initial = await startAffinityScanBackend(conn.id, detail.schema, detail.table, mode);
      onJobTrack?.(initial);
      const done = await waitForJob(initial, onJobTrack);
      if (done.state === 'failed') {
        throw new Error(done.error || t('inspector.affinityScanFailedErr'));
      }
      setAffScan(done.result as AffinityScanResult);
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
    } finally {
      setScanningAff(false);
    }
  };

  const generateRebuildPlan = async () => {
    if (!detail) return;
    setPlanningRebuild(true);
    setErr(null);
    try {
      if (demoMode) {
        const script = `-- SQLite 12-Step Safe Rebuild (${detail.schema}.${detail.table})\nPRAGMA foreign_keys = OFF;\nBEGIN IMMEDIATE;\n-- 3. Capture indexes & triggers\n-- 4. Heuristic scan dependent views\nCREATE TABLE "${detail.schema}"."_tf_new_${detail.table}" (...)${rebuildStrict ? ' STRICT' : ''}${rebuildWithoutRowID ? ' WITHOUT ROWID' : ''};\nINSERT INTO ... SELECT ...;\nDROP TABLE "${detail.schema}"."${detail.table}";\nALTER TABLE "_tf_new_${detail.table}" RENAME TO "${detail.table}";\nPRAGMA foreign_key_check;\nCOMMIT;\nPRAGMA foreign_keys = ON;`;
        setActivePlan({
          id: `demo-rebuild-${Date.now()}`,
          connId: conn.id,
          kind: 'sqlite_rebuild',
          schema: detail.schema,
          engine: 'sqlite',
          env: conn.env,
          title: t('inspector.rebuildPlanTitle', { schema: detail.schema, table: detail.table }),
          targetObject: detail.table,
          risk: 'high',
          confirmMode: conn.env === 'PROD' ? 'conn_name' : 'click',
          warnings: [t('inspector.rebuildDemoWarn')],
          prechecks: [t('inspector.rebuildPrecheckDisk')],
          steps: [
            { index: 1, title: t('inspector.rebuildStep1'), statement: 'PRAGMA foreign_keys = OFF;', lock: 'none', outsideTx: true },
            { index: 2, title: t('inspector.rebuildStep2'), statement: 'BEGIN IMMEDIATE;', lock: 'exclusive_db' },
            { index: 3, title: t('inspector.rebuildStep3'), statement: t('inspector.rebuildStep3Stmt'), lock: 'none' },
            { index: 4, title: t('inspector.rebuildStep4'), statement: t('inspector.rebuildStep4Stmt'), lock: 'none' },
            { index: 5, title: t('inspector.rebuildStep5'), statement: t('inspector.rebuildStep5Stmt'), lock: 'exclusive_db' },
            { index: 6, title: t('inspector.rebuildStep6', { name: `_tf_new_${detail.table}` }), statement: 'CREATE TABLE ...;', lock: 'exclusive_db' },
            { index: 7, title: t('inspector.rebuildStep7'), statement: 'INSERT INTO ... SELECT ...;', lock: 'exclusive_db' },
            { index: 8, title: t('inspector.rebuildStep8', { name: detail.table }), statement: `DROP TABLE "${detail.table}";`, lock: 'exclusive_db' },
            { index: 9, title: t('inspector.rebuildStep9', { name: detail.table }), statement: `ALTER TABLE "_tf_new_${detail.table}" RENAME TO "${detail.table}";`, lock: 'exclusive_db' },
            { index: 10, title: t('inspector.rebuildStep10'), statement: t('inspector.rebuildStep10Stmt'), lock: 'exclusive_db' },
            { index: 11, title: t('inspector.rebuildStep11'), statement: 'PRAGMA main.foreign_key_check;', lock: 'exclusive_db' },
            { index: 12, title: t('inspector.rebuildStep12'), statement: 'COMMIT;\nPRAGMA foreign_keys = ON;', lock: 'none', outsideTx: true },
          ],
          combinedScript: script,
          createdAt: Date.now(),
        });
        return;
      }
      const plan = await planSQLiteRebuildBackend(conn.id, {
        schema: detail.schema,
        table: detail.table,
        columns: rebuildCols,
        foreignKeys: detail.foreignKeys,
        strict: rebuildStrict,
        withoutRowId: rebuildWithoutRowID,
      });
      setActivePlan(plan);
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
    } finally {
      setPlanningRebuild(false);
    }
  };

  const runShardAudit = async (baselineOverride?: 'majority' | 'representative') => {
    const grp = driftGroup.trim();
    if (!grp) return;
    const baseMode = baselineOverride ?? driftBaseline;
    setDrifting(true);
    setErr(null);
    setActivePlan(null);
    try {
      if (demoMode) {
        await new Promise((r) => setTimeout(r, 120));
        const demo = buildDemoShardAudit(conn, db, grp, baseMode, driftRepTable);
        setAuditReport(demo);
        const sel: Record<string, boolean> = {};
        for (const cl of demo.clusters) {
          if (!cl.isBaseline && cl.fixable) {
            for (const t of cl.anomalousTables ?? []) sel[t] = true;
          }
        }
        setSelectedFixTables(sel);
        return;
      }
      const initial = await startShardAuditBackend({
        connId: conn.id,
        schema: db || (conn.dialect === 'sqlite' ? 'main' : conn.dialect === 'postgres' ? 'public' : conn.databases[0] || ''),
        groupKey: grp,
        baseline: baseMode,
        representativeTable: driftRepTable.trim() || undefined,
        concurrency: driftConcurrency,
      });
      onJobTrack?.(initial);
      const done = await waitForJob(initial, onJobTrack);
      if (done.state === 'failed') {
        throw new Error(done.error || t('inspector.shardAuditFailedErr'));
      }
      const rep = await shardAuditResultBackend(done.id);
      setAuditReport(rep);
      const sel: Record<string, boolean> = {};
      for (const cl of rep.clusters ?? []) {
        if (!cl.isBaseline && cl.fixable) {
          for (const t of cl.anomalousTables ?? []) sel[t] = true;
        }
      }
      setSelectedFixTables(sel);
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
    } finally {
      setDrifting(false);
    }
  };

  const switchDriftBaseline = async (nextBaseline: 'majority' | 'representative') => {
    setDriftBaseline(nextBaseline);
    if (!auditReport) return;
    if (demoMode) {
      void runShardAudit(nextBaseline);
      return;
    }
    try {
      const updated = await switchShardAuditBaselineBackend(auditReport.auditId, nextBaseline);
      setAuditReport(updated);
      const sel: Record<string, boolean> = {};
      for (const cl of updated.clusters ?? []) {
        if (!cl.isBaseline && cl.fixable) {
          for (const t of cl.anomalousTables ?? []) sel[t] = true;
        }
      }
      setSelectedFixTables(sel);
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
    }
  };

  const buildShardFixPlan = async () => {
    if (!auditReport) return;
    const picked = Object.entries(selectedFixTables)
      .filter(([, v]) => v)
      .map(([k]) => k);
    if (picked.length === 0) return;
    setPlanningFix(true);
    setErr(null);
    try {
      if (demoMode) {
        const steps = picked.map((tbl, i) => ({
          index: i + 1,
          title: t('inspector.driftStepFixTitle', { table: tbl }),
          statement:
            conn.dialect === 'mysql'
              ? `ALTER TABLE \`${tbl}\` ADD INDEX \`idx_orders_status_ctime\` (\`status\`, \`created_at\`);`
              : conn.dialect === 'postgres'
                ? `CREATE INDEX CONCURRENTLY idx_${tbl}_status_ctime ON "${pgSqlNamespace(db)}"."${tbl}" ("status", "created_at");`
                : `CREATE INDEX IF NOT EXISTS "idx_${tbl}_status_ctime" ON "${tbl}" ("status", "created_at");`,
          lock: (conn.dialect === 'postgres' ? 'none' : 'metadata') as ChangePlan['steps'][number]['lock'],
          outsideTx: conn.dialect === 'postgres',
        }));
        setActivePlan({
          id: `demo-drift-fix-${Date.now()}`,
          connId: conn.id,
          kind: 'shard_drift_fix',
          schema: auditReport.schema,
          engine: conn.dialect,
          env: conn.env,
          title: t('inspector.driftPlanTitle', { group: auditReport.groupKey, count: picked.length.toLocaleString(locale) }),
          targetObject: auditReport.groupKey,
          risk: 'high',
          confirmMode: conn.env === 'PROD' ? 'conn_name' : 'click',
          warnings: [t('inspector.driftPlanWarn')],
          steps,
          combinedScript: steps.map((s) => s.statement).join('\n'),
          createdAt: Date.now(),
        });
        return;
      }
      const plan = await shardAuditFixPlanBackend(auditReport.auditId, picked);
      setActivePlan(plan);
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
    } finally {
      setPlanningFix(false);
    }
  };

  const rebuildStatus = capabilities?.features['inspector.rebuild'];
  const affinityStatus = capabilities?.features['inspector.affinity'];

  return (
    <div className="doc-page" style={{ paddingBottom: activePlan ? 110 : 24 }}>
      <section className="card">
        <div className="card-head">
          <div style={{ display: 'flex', alignItems: 'center', gap: 10, flexWrap: 'wrap' }}>
            <Icon name="layers" size={18} style={{ color: 'var(--accent-text)' }} />
            <h2 className="card-title" style={{ margin: 0 }}>
              {t('inspector.headerTitle', { conn: conn.name, schema: detail?.schema || db || 'main' })}
            </h2>
            <form
              style={{ display: 'flex', gap: 6, alignItems: 'center' }}
              onSubmit={(e) => {
                e.preventDefault();
                const clean = objName.trim();
                if (!clean) return;
                onChangeTarget({ catalog: db, namespace: db, kind: 'table', name: clean, tab: subTab });
                if (clean === activeObjName) {
                  void loadObject(clean);
                } else {
                  setActiveObjName(clean);
                }
              }}
            >
              <input
                className="field mono"
                style={{ width: 210, height: 28, fontSize: 12.5 }}
                placeholder={t('inspector.objInputPlaceholder')}
                value={objName}
                list="inspector-obj-list"
                onChange={(e) => setObjName(e.target.value)}
              />
              {demoMode && (
                <datalist id="inspector-obj-list">
                  {availObjects.map((n) => (
                    <option key={n} value={n} />
                  ))}
                </datalist>
              )}
              <button type="submit" className="btn sm" disabled={loading || !objName.trim()}>
                {loading ? t('inspector.loadingBtn') : t('inspector.openBtn')}
              </button>
              <button
                type="button"
                className="btn sm"
                disabled={loading || !(activeObjName || objName).trim()}
                title={t('inspector.refreshTitle')}
                onClick={() => void loadObject(activeObjName || objName, { forceRefresh: true })}
              >
                <Icon name="refresh" size={13} />
                {t('inspector.refreshBtn')}
              </button>
            </form>
            {detail && (
              <div style={{ display: 'flex', gap: 4, flexWrap: 'wrap', alignItems: 'center' }}>
                {detail.strict && <span className="node-badge badge-strict">STRICT</span>}
                {detail.withoutRowId && <span className="node-badge badge-wr">WITHOUT ROWID</span>}
                {detail.virtualModule && <span className="node-badge badge-vtab">{detail.virtualModule}</span>}
                {detail.noPK && <span className="tag warn">{t('inspector.noPkBadge')}</span>}
                {checkingStale && <span className="tag">{t('inspector.checkingStaleBadge')}</span>}
                {!checkingStale && (staleInfo?.changed || staleInfo?.notFound) && <span className="tag warn">{t('inspector.remoteChangedBadge')}</span>}
                {!checkingStale && !staleInfo?.changed && !staleInfo?.notFound && verifiedAt && !loading && (
                  <span className="tag ok">{t('inspector.verifiedLatestBadge')}</span>
                )}
                {detail.partialCache && loading && <span className="tag">{t('inspector.completingDetailsBadge')}</span>}
              </div>
            )}
          </div>
          <div style={{ display: 'flex', gap: 6, alignItems: 'center' }}>
            {onOpenDesigner && (conn.dialect === 'mysql' || conn.dialect === 'postgres') && objName && (
              <button className="btn sm" onClick={() => onOpenDesigner(objName, driftGroup || undefined)}>
                <Icon name="pencil" size={13} />
                {t('inspector.openDesignerBtn')}
              </button>
            )}
            {onOpenTransfer && (
              <button className="btn sm" onClick={() => onOpenTransfer(objName || '')}>
                <Icon name="download" size={13} />
                {t('inspector.openTransferBtn')}
              </button>
            )}
            {onOpenSchemaDiff && conn.dialect !== 'redis' && (
              <button className="btn sm" onClick={() => onOpenSchemaDiff(driftGroup || objName || undefined)} title="Ctrl+Shift+I">
                <Icon name="route" size={13} />
                {t('inspector.openSchemaDiffBtn')}
              </button>
            )}
            {conn.dialect === 'sqlite' && detail && (
              <button
                className="btn sm primary"
                onClick={() => setSubTab('rebuild')}
                title={rebuildStatus?.reason}
              >
                <Icon name="sliders" size={13} />
                {t('inspector.openRebuildWizardBtn')}
              </button>
            )}
          </div>
        </div>

        <div className="subtabs" role="tablist">
          {(
            [
              ...(conn.dialect === 'mongodb' ? [{ id: 'schema_profile' as const, label: t('inspector.tabSchemaProfile') }] : []),
              {
                id: 'columns' as const,
                label:
                  conn.dialect === 'redis'
                    ? t('inspector.tabRedisProfile')
                    : conn.dialect === 'sqlite'
                      ? t('inspector.tabColumnsSqlite')
                      : conn.dialect === 'mongodb'
                        ? t('inspector.tabColumnsMongo')
                        : t('inspector.tabColumnsSql'),
              },
              ...(conn.dialect !== 'redis'
                ? [{ id: 'indexes' as const, label: t('inspector.tabIndexes', { count: detail?.indexStats?.length ?? detail?.indexes?.length ?? 0 }) }]
                : []),
              {
                id: 'storage' as const,
                label:
                  conn.dialect === 'redis'
                    ? t('inspector.tabRedisMemory')
                    : conn.dialect === 'sqlite'
                      ? t('inspector.tabStorageSqlite')
                      : t('inspector.tabStorageSql', { count: detail?.partitions?.length ?? 0 }),
              },
              ...(conn.dialect !== 'redis'
                ? [
                    {
                      id: 'constraints' as const,
                      label: t('inspector.tabConstraints', {
                        count: (detail?.foreignKeys?.length ?? 0) + (detail?.checkConstraints?.length ?? 0) + (detail?.triggers?.length ?? 0),
                      }),
                    },
                  ]
                : []),
              {
                id: 'ddl' as const,
                label:
                  conn.dialect === 'redis'
                    ? t('inspector.tabRedisCommands')
                    : conn.dialect === 'mongodb'
                      ? t('inspector.tabDdlMongo')
                      : t('inspector.tabDdlSql'),
              },
              ...(conn.dialect !== 'redis' ? [{ id: 'drift' as const, label: t('inspector.tabDrift') }] : []),
              ...(conn.dialect === 'sqlite' ? [{ id: 'rebuild' as const, label: t('inspector.tabRebuild') }] : []),
            ]
          ).map((tabItem) => (
            <button
              key={tabItem.id}
              role="tab"
              aria-selected={subTab === tabItem.id}
              className={`subtab ${subTab === tabItem.id ? 'active' : ''}`}
              onClick={() => setSubTab(tabItem.id)}
            >
              {tabItem.label}
            </button>
          ))}
        </div>

        {staleInfo && (staleInfo.changed || staleInfo.notFound) && (
          <div className="notice warn" style={{ marginTop: 10, justifyContent: 'space-between', alignItems: 'center' }}>
            <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
              <Icon name="warning" size={14} />
              <span>
                {staleInfo.notFound
                  ? t('inspector.staleNotFoundMsg', { table: staleInfo.table })
                  : t('inspector.staleChangedMsg', { table: staleInfo.table })}
              </span>
            </div>
            <button
              className="btn sm primary"
              disabled={loading || !(activeObjName || objName).trim()}
              onClick={() => void loadObject(activeObjName || objName, { forceRefresh: true })}
            >
              <Icon name="refresh" size={12} />
              {loading ? t('inspector.refreshingBtn') : t('inspector.refreshNowBtn')}
            </button>
          </div>
        )}

        {staleCheckErr && !staleInfo && (
          <div className="notice" style={{ marginTop: 10, justifyContent: 'space-between', alignItems: 'center' }}>
            <span className="muted" style={{ fontSize: 12 }}>
              {t('inspector.staleCheckErrMsg', { err: staleCheckErr })}
            </span>
            <button
              className="btn sm"
              disabled={loading || !(activeObjName || objName).trim()}
              onClick={() => void loadObject(activeObjName || objName, { forceRefresh: true })}
            >
              {t('inspector.manualRefreshBtn')}
            </button>
          </div>
        )}

        {err && (
          <div className="notice error" style={{ marginTop: 10 }}>
            <Icon name="error" size={14} />
            {err}
          </div>
        )}

        {!detail && loading && subTab !== 'drift' && (
          <div className="empty-state" style={{ minHeight: 180 }}>
            <Icon name="refresh" size={22} />
            <div className="big">{t('inspector.loadingObjTitle', { name: objName || target?.name || '' })}</div>
            <div className="muted">{t('inspector.loadingObjSub')}</div>
          </div>
        )}

        {!detail && !loading && subTab !== 'drift' && (
          <div className="empty-state" style={{ minHeight: 180 }}>
            <Icon name="layers" size={22} />
            <div className="big">{t('inspector.emptyObjTitle')}</div>
            <div className="muted">{t('inspector.emptyObjSub')}</div>
          </div>
        )}

        {conn.dialect === 'redis' && detail && (
          <div style={{ marginTop: 12, marginBottom: 4, display: 'flex', flexDirection: 'column', gap: 10 }}>
            <div className="kpi-grid">
              <div className="kpi">
                <div className="kpi-label">{t('inspector.redisTypeLabel')}</div>
                <div className="kpi-value mono">{detail.engineMeta?.redisType || detail.storageSummary?.redisType || '—'}</div>
                <div className="card-sub mono">{t('inspector.redisEncodingLabel')}: {detail.engineMeta?.encoding || '—'}</div>
              </div>
              <div className="kpi">
                <div className="kpi-label">{t('inspector.redisMemoryLabel')}</div>
                <div className="kpi-value mono">{detail.engineMeta?.memoryBytes ? formatBytes(Number(detail.engineMeta.memoryBytes)) : '—'}</div>
                <div className="card-sub mono">{t('inspector.redisLengthLabel')}: {detail.engineMeta?.length || '—'}</div>
              </div>
              <div className="kpi">
                <div className="kpi-label">{t('inspector.redisTtlLabel')}</div>
                <div className="kpi-value mono">
                  {detail.engineMeta?.pttlMs && Number(detail.engineMeta.pttlMs) > 0
                    ? `${Math.round(Number(detail.engineMeta.pttlMs) / 1000)}s`
                    : t('inspector.redisNoExpiry')}
                </div>
                <div className="card-sub mono">PTTL {detail.engineMeta?.pttlMs ?? '-1'} ms</div>
              </div>
              <div className="kpi">
                <div className="kpi-label">{t('inspector.redisSlotLabel')}</div>
                <div className="kpi-value mono">#{detail.engineMeta?.slot ?? crc16Slot(detail.table)}</div>
                <div className="card-sub mono">HashTag: {detail.engineMeta?.hashTag || extractHashTag(detail.table)}</div>
              </div>
            </div>
            <div style={{ display: 'flex', gap: 6, flexWrap: 'wrap' }}>
              {onOpenRedisKey && (
                <button
                  type="button"
                  className="btn sm primary"
                  onClick={() => onOpenRedisKey(detail.table)}
                >
                  <Icon name="key" size={12} />
                  {t('inspector.redisOpenValueBtn')}
                </button>
              )}
              <button
                type="button"
                className="btn sm"
                onClick={() => onOpenSql(`EXPIRE ${quoteRedisArg(detail.table)} 3600\n`, `${detail.table} EXPIRE`)}
              >
                {t('inspector.redisExpireBtn')}
              </button>
              <button
                type="button"
                className="btn sm"
                onClick={() => onOpenSql(`PERSIST ${quoteRedisArg(detail.table)}\n`, `${detail.table} PERSIST`)}
              >
                {t('inspector.redisPersistBtn')}
              </button>
              <button
                type="button"
                className="btn sm"
                onClick={() => onOpenSql(`UNLINK ${quoteRedisArg(detail.table)}\n`, `${detail.table} UNLINK`)}
              >
                {t('inspector.redisUnlinkBtn')}
              </button>
            </div>
          </div>
        )}

        {conn.dialect === 'mongodb' && subTab === 'schema_profile' && (activeObjName || detail) && (
          <div style={{ marginTop: 12, display: 'flex', flexDirection: 'column', gap: 10 }}>
            <div className="toolbar-inline" style={{ flexWrap: 'wrap', gap: 8 }}>
              <label style={{ display: 'inline-flex', alignItems: 'center', gap: 6, fontSize: 12 }}>
                <span>{t('inspector.sampleCountLabel')}</span>
                <select
                  className="select"
                  value={sampleSize}
                  onChange={(e) => {
                    const nextSize = Number(e.target.value);
                    setSampleSize(nextSize);
                    void runSchemaProfile(detail?.table || activeObjName || objName, nextSize);
                  }}
                >
                  <option value={500}>{t('inspector.sampleOpt500')}</option>
                  <option value={1000}>{t('inspector.sampleOpt1000')}</option>
                  <option value={5000}>{t('inspector.sampleOpt5000')}</option>
                </select>
              </label>
              <button
                type="button"
                className="btn sm primary"
                disabled={profiling}
                onClick={() => void runSchemaProfile(detail?.table || activeObjName || objName, sampleSize)}
              >
                <Icon name="refresh" size={12} />
                {profiling ? t('inspector.profilingBtn') : t('inspector.resampleBtn')}
              </button>
              {profileRep && (
                <>
                  <span className={`tag ${profileRep.randomCursorUsed ? 'ok' : 'warn'}`}>
                    {profileRep.randomCursorUsed ? t('inspector.randomCursorBadge') : t('inspector.streamCursorBadge')}
                  </span>
                  <span className="muted mono" style={{ fontSize: 11.5 }}>
                    {t('inspector.estimatedDocsSummary', { total: profileRep.estimatedTotal.toLocaleString(locale), ms: profileRep.durationMs })}
                  </span>
                </>
              )}
            </div>

            {profileRep?.largeSampleWarning && (
              <div className="notice warn">
                <Icon name="warning" size={14} />
                <span>{profileRep.largeSampleWarning}</span>
              </div>
            )}

            <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(min(300px, 100%), 1fr))', gap: 12, alignItems: 'start' }}>
              <div style={{ overflowX: 'auto', minWidth: 0 }}>
                <table className="table">
                  <thead>
                    <tr>
                      <th>{t('inspector.colFieldPath')}</th>
                      <th className="num">{t('inspector.colPresencePct')}</th>
                      <th>{t('inspector.colBsonTypes')}</th>
                      <th>{t('inspector.colSampleValues')}</th>
                    </tr>
                  </thead>
                  <tbody>
                    {(profileRep?.fields ?? []).map((f) => (
                      <tr key={f.path} style={f.polymorphic ? { background: 'color-mix(in srgb, var(--warn-solid) 10%, transparent)' } : undefined}>
                        <td className="mono" style={{ paddingLeft: Math.min(4, Math.max(0, f.depth - 1)) * 12 + 8 }}>
                          {f.path}
                          {f.polymorphic && (
                            <span className="tag warn" style={{ marginLeft: 6 }}>
                              {t('inspector.polymorphicBadge')}
                            </span>
                          )}
                        </td>
                        <td className="num mono">{f.presencePct.toFixed(1)}%</td>
                        <td>
                          <div style={{ display: 'flex', gap: 4, flexWrap: 'wrap' }}>
                            {(f.types ?? []).map((typeItem) => (
                              <span key={typeItem.bsonType} className={`chip ${f.polymorphic ? 'warn' : 'blue'}`} style={{ fontSize: 10.5 }}>
                                {typeItem.bsonType} {typeItem.pct.toFixed(1)}%
                              </span>
                            ))}
                          </div>
                        </td>
                        <td className="mono muted" style={{ fontSize: 11.5 }}>
                          {f.topValues && f.topValues.length > 0
                            ? f.topValues.slice(0, 3).map((tv) => `${tv.value}(${tv.count})`).join(' · ')
                            : f.minValue || f.maxValue
                              ? `${f.minValue ?? '—'} .. ${f.maxValue ?? '—'}`
                              : '—'}
                        </td>
                      </tr>
                    ))}
                    {!profiling && (!profileRep || profileRep.fields.length === 0) && (
                      <tr>
                        <td colSpan={4} className="muted" style={{ textAlign: 'center', padding: 20 }}>
                          {t('inspector.emptyProfilePrompt')}
                        </td>
                      </tr>
                    )}
                  </tbody>
                </table>
              </div>

              <div className="panel-soft" style={{ padding: 10, display: 'flex', flexDirection: 'column', gap: 8, minWidth: 0 }}>
                <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 6 }}>
                  <b style={{ fontSize: 12.5 }}>{t('inspector.validatorDraftTitle')}</b>
                  <span className="muted" style={{ fontSize: 11 }}>{t('inspector.validatorDraftSub')}</span>
                </div>
                <textarea
                  className="field mono"
                  rows={12}
                  style={{ fontSize: 11.5, resize: 'vertical' }}
                  value={validatorDraft}
                  onChange={(e) => setValidatorDraft(e.target.value)}
                />
                <div style={{ display: 'flex', gap: 8, flexWrap: 'wrap' }}>
                  <label style={{ fontSize: 12, display: 'inline-flex', alignItems: 'center', gap: 4 }}>
                    <span>Level</span>
                    <select className="select" value={valLevel} onChange={(e) => setValLevel(e.target.value as typeof valLevel)}>
                      <option value="moderate">moderate</option>
                      <option value="strict">strict</option>
                      <option value="off">off</option>
                    </select>
                  </label>
                  <label style={{ fontSize: 12, display: 'inline-flex', alignItems: 'center', gap: 4 }}>
                    <span>Action</span>
                    <select className="select" value={valAction} onChange={(e) => setValAction(e.target.value as typeof valAction)}>
                      <option value="warn">warn</option>
                      <option value="error">error</option>
                    </select>
                  </label>
                </div>
                <div style={{ display: 'flex', gap: 6, flexWrap: 'wrap' }}>
                  <button type="button" className="btn sm" disabled={prechecking || !validatorDraft.trim()} onClick={() => void handleValidatorPrecheck()}>
                    {prechecking ? t('inspector.precheckingBtn') : t('inspector.precheckBtn')}
                  </button>
                  <button type="button" className="btn sm primary" disabled={!validatorDraft.trim()} onClick={() => void handleValidatorPlan()}>
                    {t('inspector.genValidatorPlanBtn')}
                  </button>
                </div>
                {precheckRes && (
                  <div className={`notice ${precheckRes.nonCompliantCount > 0 ? 'warn' : 'ok'}`} style={{ fontSize: 12, flexDirection: 'column', alignItems: 'flex-start', gap: 6 }}>
                    <div>
                      {t('inspector.precheckResultMsg', { count: precheckRes.nonCompliantCount.toLocaleString(locale), ms: precheckRes.durationMs })}
                    </div>
                    {precheckRes.sampleFindMql && (
                      <button
                        type="button"
                        className="btn sm"
                        onClick={() => onOpenSql(precheckRes.sampleFindMql + '\n', t('inspector.nonCompliantDocsTitle', { table: detail?.table || activeObjName }))}
                      >
                        {t('inspector.openNonCompliantBtn')}
                      </button>
                    )}
                  </div>
                )}
              </div>
            </div>
          </div>
        )}

        {detail && subTab === 'columns' && (
          <div style={{ marginTop: 12 }}>
            {conn.dialect === 'sqlite' && (
              <div className="toolbar-inline">
                <span className="muted" style={{ fontSize: 12 }}>
                  {t('inspector.sqliteAffinityIntro')}
                </span>
                <div style={{ marginLeft: 'auto', display: 'flex', gap: 6 }}>
                  <button
                    className="btn sm"
                    disabled={scanningAff || affinityStatus?.level === 'none'}
                    onClick={() => void runAffinityScan('sample')}
                  >
                    {scanningAff ? t('inspector.scanningBtn') : t('inspector.affSampleScanBtn')}
                  </button>
                  <button
                    className="btn sm"
                    disabled={scanningAff || affinityStatus?.level === 'none'}
                    onClick={() => void runAffinityScan('full')}
                  >
                    {t('inspector.affFullScanBtn')}
                  </button>
                </div>
              </div>
            )}

            <table className="table" style={{ marginTop: 8 }}>
              <thead>
                <tr>
                  <th>#</th>
                  <th>{t('inspector.colNameTh')}</th>
                  <th>{t('inspector.colTypeTh')}</th>
                  {conn.dialect === 'sqlite' && <th>{t('inspector.colAffinityTh')}</th>}
                  <th>{t('inspector.colConstraintsTh')}</th>
                  <th>{t('inspector.colDefaultTh')}</th>
                  {affScan && <th>{t('inspector.colStorageDistTh')}</th>}
                </tr>
              </thead>
              <tbody>
                {detail.columns.map((c, idx) => {
                  const ar = affScan?.columns?.find((x) => x.column === c.name);
                  return (
                    <tr key={c.name}>
                      <td className="muted num">{idx + 1}</td>
                      <td className="mono">
                        {c.primaryKey && <Icon name="key" size={12} style={{ color: 'var(--syn-number)', marginRight: 4 }} />}
                        {c.name}
                      </td>
                      <td className="mono">{c.type || <span className="muted">(untyped)</span>}</td>
                      {conn.dialect === 'sqlite' && <td className="mono">{c.affinity ?? sqliteAff(c.type)}</td>}
                      <td style={{ fontSize: 11.5 }}>
                        {c.primaryKey && <span className="tag">PK</span>}{' '}
                        {!c.nullable && <span className="tag">NOT NULL</span>}{' '}
                        {c.generated && <span className="tag">GENERATED</span>}
                      </td>
                      <td className="mono muted">{c.defaultVal || '—'}</td>
                      {affScan && (
                        <td>
                          {ar ? (
                            <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
                              <span className="mono" style={{ fontSize: 11.5 }}>
                                {Object.entries(ar.counts)
                                  .map(([k, n]) => `${k}:${n}`)
                                  .join(' · ') || t('inspector.emptyTableStorage')}
                              </span>
                              {ar.driftCount > 0 && ar.locateDriftSql && (
                                <button
                                  className="btn sm"
                                  style={{ borderColor: 'var(--warn-solid)', color: 'var(--warn)' }}
                                  onClick={() => onOpenSql(ar.locateDriftSql!, t('inspector.driftRowsTitle', { table: detail.table, col: c.name }))}
                                >
                                  {t('inspector.openDriftRowsBtn', { count: ar.driftCount.toLocaleString(locale) })}
                                </button>
                              )}
                            </div>
                          ) : (
                            '—'
                          )}
                        </td>
                      )}
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        )}

        {detail && subTab === 'indexes' && (
          <div style={{ marginTop: 12, display: 'flex', flexDirection: 'column', gap: 10 }}>
            {conn.dialect === 'mongodb' && !conn.readOnly && activeObjName && (
              <div style={{ display: 'flex', justifyContent: 'flex-end' }}>
                <button
                  type="button"
                  className="btn sm primary"
                  onClick={() => setCreateIdxOpen(true)}
                >
                  <Icon name="plus" size={12} />
                  {t('inspector.mongoCreateIndexBtn')}
                </button>
              </div>
            )}
            {detail.indexCaveats && detail.indexCaveats.length > 0 && (
              <div className="notice warn" style={{ flexDirection: 'column', alignItems: 'flex-start', gap: 4 }}>
                {detail.indexCaveats.map((cav, idx) => (
                  <div key={idx} style={{ display: 'flex', alignItems: 'center', gap: 6, fontSize: 12 }}>
                    <Icon name="warning" size={13} />
                    <span>{cav}</span>
                  </div>
                ))}
              </div>
            )}

            <table className="table">
              <thead>
                <tr>
                  <th>{t('inspector.idxColName')}</th>
                  <th>{t('inspector.idxColColsType')}</th>
                  <th>{t('inspector.idxColScanSize')}</th>
                  <th>{t('inspector.idxColFlags')}</th>
                  <th>{t('inspector.idxColDefMaint')}</th>
                </tr>
              </thead>
              <tbody>
                {(detail.indexStats && detail.indexStats.length > 0
                  ? detail.indexStats
                  : detail.indexes.map((ix) => ({
                      name: ix.name,
                      columns: ix.columns,
                      unique: ix.unique,
                      primary: ix.name === 'PRIMARY' || ix.origin === 'pk',
                      indexType: ix.origin || '',
                      visible: true,
                      valid: true,
                      partialWhere: ix.partialWhere,
                      definition: ix.sql,
                    }))
                ).map((ix) => (
                  <tr key={ix.name}>
                    <td className="mono">{ix.name}</td>
                    <td className="mono">
                      <div>{ix.columns.join(', ')}</div>
                      {ix.indexType && (
                        <div className="muted" style={{ fontSize: 11 }}>
                          {ix.indexType}
                        </div>
                      )}
                    </td>
                    <td className="mono num" style={{ fontSize: 12 }}>
                      <div>{t('inspector.scanLabel')} {ix.scanCount !== undefined && ix.scanCount !== null ? ix.scanCount.toLocaleString(locale) : '—'}</div>
                      <div className="muted" style={{ fontSize: 11 }}>
                        {t('inspector.sizeLabel')} {fmtBytes(ix.sizeBytes)}
                      </div>
                    </td>
                    <td style={{ whiteSpace: 'nowrap' }}>
                      <div style={{ display: 'flex', gap: 4, flexWrap: 'wrap' }}>
                        {ix.primary && <span className="tag ok">{t('inspector.pkFlag')}</span>}
                        {ix.unique && !ix.primary && <span className="tag">UNIQUE</span>}
                        {!ix.valid && <span className="tag danger">INVALID</span>}
                        {!ix.visible && <span className="tag warn">INVISIBLE</span>}
                        {ix.unused && !ix.primary && <span className="tag warn">UNUSED</span>}
                        {ix.redundantOf && <span className="tag warn">{t('inspector.redundantFlag', { idx: ix.redundantOf })}</span>}
                      </div>
                    </td>
                    <td className="mono muted" style={{ fontSize: 11.5 }}>
                      <div style={{ maxWidth: 340, overflow: 'hidden', textOverflow: 'ellipsis' }}>
                        {ix.partialWhere ? `WHERE ${ix.partialWhere}` : ix.definition || '—'}
                      </div>
                      {(ix.dropHintSql || ix.rebuildHintSql || conn.dialect === 'mongodb') && (
                        <div style={{ display: 'flex', gap: 4, marginTop: 4, flexWrap: 'wrap' }}>
                          {ix.dropHintSql && (
                            <button className="btn sm" onClick={() => onCopy(ix.dropHintSql!, t('inspector.copiedDropIdxWhat'))}>
                              {t('inspector.copyDropBtn')}
                            </button>
                          )}
                          {ix.rebuildHintSql && (
                            <button className="btn sm" onClick={() => onCopy(ix.rebuildHintSql!, t('inspector.copiedReindexWhat'))}>
                              {t('inspector.copyReindexBtn')}
                            </button>
                          )}
                          {conn.dialect === 'mongodb' && !ix.primary && ix.name !== '_id_' && (
                            <>
                              <button
                                className="btn sm"
                                onClick={() => void handleMongoIndexPlan(ix.name, ix.visible ? 'hide' : 'unhide')}
                              >
                                {ix.visible ? t('inspector.hideIdxBtn') : t('inspector.unhideIdxBtn')}
                              </button>
                              <button
                                className="btn sm danger"
                                onClick={() => void handleMongoIndexPlan(ix.name, 'drop')}
                              >
                                {t('inspector.dropIdxPlanBtn')}
                              </button>
                            </>
                          )}
                        </div>
                      )}
                    </td>
                  </tr>
                ))}
                {(detail.indexStats?.length ?? 0) === 0 && detail.indexes.length === 0 && (
                  <tr>
                    <td colSpan={5} className="muted" style={{ textAlign: 'center', padding: 16 }}>
                      {t('inspector.noSecondaryIndexes')}
                    </td>
                  </tr>
                )}
              </tbody>
            </table>

            {detail.partitionIndexHelperSql && (
              <div className="panel-soft" style={{ padding: 10 }}>
                <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between' }}>
                  <span style={{ fontSize: 12.5, fontWeight: 600 }}>{t('inspector.pgPartIdxHelperTitle')}</span>
                  <div style={{ display: 'flex', gap: 6 }}>
                    <button className="btn sm" onClick={() => setShowPartHelper((s) => !s)}>
                      {showPartHelper ? t('inspector.collapseBtn') : t('inspector.expandExampleBtn')}
                    </button>
                    <button
                      className="btn sm"
                      onClick={() => onCopy(detail.partitionIndexHelperSql!, t('inspector.copiedPartIdxWhat'))}
                    >
                      {t('inspector.copyTemplateBtn')}
                    </button>
                  </div>
                </div>
                {showPartHelper && (
                  <pre className="pending-sql mono" style={{ marginTop: 8 }}>
                    {detail.partitionIndexHelperSql}
                  </pre>
                )}
              </div>
            )}
          </div>
        )}

        {detail && subTab === 'storage' && (
          <div style={{ marginTop: 12, display: 'flex', flexDirection: 'column', gap: 12 }}>
            <div className="kpi-grid">
              <div className="kpi">
                <div className="kpi-label">{t('inspector.kpiObjectKind')}</div>
                <div className="kpi-value">{detail.kind || 'table'}</div>
              </div>
              {conn.dialect === 'sqlite' ? (
                <>
                  <div className="kpi">
                    <div className="kpi-label">{t('inspector.kpiStrictMode')}</div>
                    <div className="kpi-value">{detail.strict ? t('inspector.enabledLabel') : t('inspector.disabledLabel')}</div>
                  </div>
                  <div className="kpi">
                    <div className="kpi-label">WITHOUT ROWID</div>
                    <div className="kpi-value">{detail.withoutRowId ? t('inspector.withoutRowidYes') : t('inspector.withoutRowidNo')}</div>
                  </div>
                  <div className="kpi">
                    <div className="kpi-label">{t('inspector.kpiVtabModule')}</div>
                    <div className="kpi-value">{detail.virtualModule || t('inspector.noneLabel')}</div>
                  </div>
                </>
              ) : (
                Object.entries(detail.storageSummary ?? {}).map(([k, v]) => (
                  <div key={k} className="kpi">
                    <div className="kpi-label">{k}</div>
                    <div className="kpi-value mono" style={{ fontSize: 13 }}>
                      {k.toLowerCase().includes('bytes') && !Number.isNaN(Number(v)) ? fmtBytes(Number(v)) : v}
                    </div>
                  </div>
                ))
              )}
            </div>

            {detail.partitions && detail.partitions.length > 0 && (
              <div>
                <div style={{ fontWeight: 600, fontSize: 12.5, marginBottom: 6 }}>
                  {t('inspector.partitionsDetailTitle', { count: detail.partitions.length })}
                </div>
                <table className="table">
                  <thead>
                    <tr>
                      <th>{t('inspector.colPartName')}</th>
                      <th>{t('inspector.colPartStrategy')}</th>
                      <th>{t('inspector.colPartBound')}</th>
                      <th>{t('inspector.colEstRows')}</th>
                      <th>{t('inspector.colDataIdxSize')}</th>
                    </tr>
                  </thead>
                  <tbody>
                    {(() => {
                      const maxBytes = Math.max(1, ...detail.partitions!.map((p) => p.dataBytes + p.indexBytes));
                      return detail.partitions!.map((p) => {
                        const pct = Math.round(((p.dataBytes + p.indexBytes) / maxBytes) * 100);
                        return (
                          <tr key={p.name}>
                            <td className="mono">
                              {p.name}{' '}
                              {p.isMaxValue && <span className="tag warn">MAXVALUE</span>}
                            </td>
                            <td className="mono" style={{ fontSize: 12 }}>
                              {p.strategy || '—'} {p.expression ? `(${p.expression})` : ''}
                            </td>
                            <td className="mono muted" style={{ fontSize: 12 }}>
                              {p.bound || '—'}
                            </td>
                            <td className="mono num">{p.rows.toLocaleString(locale)}</td>
                            <td className="mono" style={{ fontSize: 12, minWidth: 160 }}>
                              <div>
                                {fmtBytes(p.dataBytes)} + {t('inspector.indexWord')} {fmtBytes(p.indexBytes)}
                              </div>
                              <div style={{ height: 4, background: 'var(--border)', borderRadius: 2, marginTop: 3 }}>
                                <div style={{ width: `${pct}%`, height: '100%', background: 'var(--accent)', borderRadius: 2 }} />
                              </div>
                            </td>
                          </tr>
                        );
                      });
                    })()}
                  </tbody>
                </table>
              </div>
            )}

            {detail.shadowTables && detail.shadowTables.length > 0 && (
              <div>
                <div style={{ fontWeight: 600, fontSize: 12.5, marginBottom: 6 }}>
                  {t('inspector.shadowTablesTitle', { count: detail.shadowTables.length })}
                </div>
                <div style={{ display: 'flex', gap: 6, flexWrap: 'wrap' }}>
                  {detail.shadowTables.map((st) => (
                    <span key={st} className="tag mono">
                      {st}
                    </span>
                  ))}
                </div>
              </div>
            )}
          </div>
        )}

        {detail && subTab === 'constraints' && (
          <div style={{ marginTop: 12, display: 'flex', flexDirection: 'column', gap: 14 }}>
            <div>
              <div style={{ fontWeight: 600, fontSize: 12.5, marginBottom: 6 }}>{t('inspector.fkConstraintsTitle', { count: detail.foreignKeys?.length ?? 0 })}</div>
              <table className="table">
                <thead>
                  <tr>
                    <th>ID</th>
                    <th>{t('inspector.colLocalCols')}</th>
                    <th>{t('inspector.colRefTable')}</th>
                    <th>{t('inspector.colRefCols')}</th>
                    <th>ON UPDATE / DELETE</th>
                  </tr>
                </thead>
                <tbody>
                  {(detail.foreignKeys ?? []).length === 0 && (
                    <tr>
                      <td colSpan={5} className="muted" style={{ textAlign: 'center', padding: 12 }}>
                        {t('inspector.noFksEmpty')}
                      </td>
                    </tr>
                  )}
                  {(detail.foreignKeys ?? []).map((fk) => (
                    <tr key={fk.id}>
                      <td className="mono">{fk.id}</td>
                      <td className="mono">{fk.columns.join(', ')}</td>
                      <td className="mono">{fk.refTable}</td>
                      <td className="mono">{fk.refColumns.join(', ')}</td>
                      <td className="mono muted">
                        {fk.onUpdate || 'NO ACTION'} / {fk.onDelete || 'NO ACTION'}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>

            <div>
              <div style={{ fontWeight: 600, fontSize: 12.5, marginBottom: 6 }}>
                {t('inspector.checkConstraintsTitle', { count: detail.checkConstraints?.length ?? 0 })}
              </div>
              {(detail.checkConstraints ?? []).length === 0 ? (
                <div className="muted" style={{ fontSize: 12 }}>{t('inspector.noCheckEmpty')}</div>
              ) : (
                <table className="table">
                  <thead>
                    <tr>
                      <th>{t('inspector.colConstraintName')}</th>
                      <th>{t('inspector.colCheckExpr')}</th>
                    </tr>
                  </thead>
                  <tbody>
                    {detail.checkConstraints!.map((ck) => (
                      <tr key={ck.name}>
                        <td className="mono">{ck.name}</td>
                        <td className="mono">{ck.expression}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              )}
            </div>

            {(conn.dialect === 'postgres' || (detail.rlsPolicies && detail.rlsPolicies.length > 0)) && (
              <div>
                <div style={{ display: 'flex', alignItems: 'center', gap: 8, marginBottom: 6 }}>
                  <span style={{ fontWeight: 600, fontSize: 12.5 }}>{t('inspector.pgRlsTitle')}</span>
                  <span className={`tag ${detail.rlsEnabled ? 'ok' : ''}`}>{detail.rlsEnabled ? t('inspector.rlsEnabledBadge') : t('inspector.rlsDisabledBadge')}</span>
                  {detail.rlsForced && <span className="tag warn">FORCE RLS</span>}
                </div>
                {(detail.rlsPolicies ?? []).length === 0 ? (
                  <div className="muted" style={{ fontSize: 12 }}>{t('inspector.noRlsEmpty')}</div>
                ) : (
                  <table className="table">
                    <thead>
                      <tr>
                        <th>{t('inspector.colPolicyName')}</th>
                        <th>{t('inspector.colCommand')}</th>
                        <th>{t('inspector.colMode')}</th>
                        <th>{t('inspector.colRoles')}</th>
                        <th>USING / WITH CHECK</th>
                      </tr>
                    </thead>
                    <tbody>
                      {detail.rlsPolicies!.map((p) => (
                        <tr key={p.name}>
                          <td className="mono">{p.name}</td>
                          <td className="mono">{p.command}</td>
                          <td>{p.permissive ? <span className="tag ok">PERMISSIVE</span> : <span className="tag warn">RESTRICTIVE</span>}</td>
                          <td className="mono">{p.roles?.join(', ') || 'PUBLIC'}</td>
                          <td className="mono" style={{ fontSize: 11.5 }}>
                            {p.usingExpr && <div>USING ({p.usingExpr})</div>}
                            {p.checkExpr && <div>WITH CHECK ({p.checkExpr})</div>}
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                )}
              </div>
            )}

            <div>
              <div style={{ fontWeight: 600, fontSize: 12.5, marginBottom: 6 }}>{t('inspector.triggersTitle', { count: detail.triggers?.length ?? 0 })}</div>
              {(detail.triggers ?? []).length === 0 && <div className="muted" style={{ fontSize: 12 }}>{t('inspector.noTriggersEmpty')}</div>}
              {(detail.triggers ?? []).map((tr) => (
                <div key={tr.name} style={{ marginBottom: 8 }}>
                  <div className="mono" style={{ fontSize: 12, fontWeight: 600, marginBottom: 4 }}>{tr.name}</div>
                  <pre className="pending-sql mono">{tr.sql}</pre>
                </div>
              ))}
            </div>
          </div>
        )}

        {subTab === 'drift' && (
          <div style={{ marginTop: 12, display: 'flex', flexDirection: 'column', gap: 12 }}>
            <div className="toolbar-inline" style={{ flexWrap: 'wrap', gap: 8 }}>
              <label style={{ display: 'flex', alignItems: 'center', gap: 6, fontSize: 12 }}>
                <span>{t('inspector.driftGroupLabel')}</span>
                <input
                  className="field mono"
                  style={{ width: 170 }}
                  list="drift-group-list"
                  placeholder="@orders"
                  value={driftGroup}
                  onChange={(e) => setDriftGroup(e.target.value)}
                />
                <datalist id="drift-group-list">
                  {resolvedGroups.map((g) => (
                    <option key={g.key} value={g.key}>
                      {t('inspector.driftGroupCount', { key: g.key, count: g.count.toLocaleString(locale) })}
                    </option>
                  ))}
                </datalist>
              </label>

              <label style={{ display: 'flex', alignItems: 'center', gap: 6, fontSize: 12 }}>
                <span>{t('inspector.driftBaselineLabel')}</span>
                <select
                  className="select"
                  value={driftBaseline}
                  onChange={(e) => void switchDriftBaseline(e.target.value as 'majority' | 'representative')}
                >
                  <option value="majority">{t('inspector.driftBaseMajority')}</option>
                  <option value="representative">{t('inspector.driftBaseRepresentative')}</option>
                </select>
              </label>

              {driftBaseline === 'representative' && (
                <input
                  className="field mono"
                  style={{ width: 160 }}
                  placeholder={t('inspector.driftRepPlaceholder')}
                  value={driftRepTable}
                  onChange={(e) => setDriftRepTable(e.target.value)}
                />
              )}

              <label style={{ display: 'flex', alignItems: 'center', gap: 6, fontSize: 12 }}>
                <span>{t('inspector.driftConcLabel')}</span>
                <input
                  type="number"
                  className="field mono num"
                  style={{ width: 64 }}
                  min={1}
                  max={16}
                  value={driftConcurrency}
                  onChange={(e) => setDriftConcurrency(Math.max(1, Math.min(16, Number(e.target.value) || 4)))}
                />
              </label>

              <button className="btn sm primary" disabled={drifting || !driftGroup.trim()} onClick={() => void runShardAudit()}>
                {drifting ? t('inspector.driftingBtn') : t('inspector.startDriftBtn')}
              </button>
            </div>

            {auditReport ? (
              <>
                <div className="kpi-grid">
                  <div className="kpi">
                    <div className="kpi-label">{t('inspector.kpiAuditedShards')}</div>
                    <div className="kpi-value">{auditReport.totalShards.toLocaleString(locale)}</div>
                  </div>
                  <div className="kpi">
                    <div className="kpi-label">{t('inspector.kpiConsistent')}</div>
                    <div className="kpi-value" style={{ color: 'var(--ok)' }}>
                      {auditReport.consistentShards.toLocaleString(locale)}
                    </div>
                  </div>
                  <div className="kpi">
                    <div className="kpi-label">{t('inspector.kpiAnomalous')}</div>
                    <div className="kpi-value" style={{ color: auditReport.anomalousShards > 0 ? 'var(--danger)' : undefined }}>
                      {auditReport.anomalousShards.toLocaleString(locale)}
                      {auditReport.previousAnomalous !== undefined && (
                        <span className="muted" style={{ fontSize: 11, marginLeft: 6 }}>
                          {t('inspector.kpiPrevAnomalous', { count: auditReport.previousAnomalous })}
                        </span>
                      )}
                    </div>
                  </div>
                  <div className="kpi">
                    <div className="kpi-label">{t('inspector.kpiFixableAdd')}</div>
                    <div className="kpi-value">{auditReport.fixableShards.toLocaleString(locale)}</div>
                  </div>
                  <div className="kpi">
                    <div className="kpi-label">{t('inspector.kpiAuditDuration')}</div>
                    <div className="kpi-value">{auditReport.durationMs} ms</div>
                  </div>
                </div>

                {auditReport.anomalousShards === 0 ? (
                  <div className="notice" style={{ borderColor: 'var(--ok)' }}>
                    <Icon name="check" size={14} style={{ color: 'var(--ok)' }} />
                    {t('inspector.allConsistentMsg', { count: auditReport.totalShards.toLocaleString(locale), baseline: auditReport.baselineTable })}
                  </div>
                ) : (
                  <>
                    <div className="toolbar-inline">
                      <span className="muted" style={{ fontSize: 12 }}>
                        {t('inspector.selectedFixCount', { count: Object.values(selectedFixTables).filter(Boolean).length.toLocaleString(locale) })}
                      </span>
                      <button
                        className="btn sm primary"
                        style={{ marginLeft: 'auto' }}
                        disabled={planningFix || Object.values(selectedFixTables).every((v) => !v)}
                        onClick={() => void buildShardFixPlan()}
                      >
                        {planningFix ? t('inspector.generatingPlanBtn') : t('inspector.genDriftFixPlanBtn')}
                      </button>
                    </div>

                    <div style={{ display: 'flex', flexDirection: 'column', gap: 8 }}>
                      {auditReport.clusters.map((cl) => (
                        <div key={cl.clusterId} className="panel-soft" style={{ padding: 10 }}>
                          <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
                            <span className={`tag ${cl.isBaseline ? 'ok' : cl.fixable ? 'warn' : 'danger'}`}>
                              {cl.isBaseline ? t('inspector.clusterBaselineBadge') : cl.fixable ? t('inspector.clusterFixableBadge') : t('inspector.clusterReportOnlyBadge')}
                            </span>
                            <span className="mono" style={{ fontWeight: 600 }}>
                              {t('inspector.clusterTableCount', { count: cl.tableCount.toLocaleString(locale) })}
                            </span>
                            <span className="muted mono" style={{ fontSize: 11.5 }}>
                              {t('inspector.clusterRepPrefix', { rep: cl.representative, colFp: cl.colFp.slice(0, 8), idxFp: cl.idxFp.slice(0, 8) })}
                            </span>
                          </div>

                          {cl.sampleTables && cl.sampleTables.length > 0 && cl.isBaseline && (
                            <div className="muted mono" style={{ fontSize: 11.5, marginTop: 4 }}>
                              {t('inspector.clusterSamplesPrefix')}{cl.sampleTables.slice(0, 6).join(', ')}
                              {cl.tableCount > cl.sampleTables.length ? t('inspector.clusterMoreTablesSuffix', { count: cl.tableCount.toLocaleString(locale) }) : ''}
                            </div>
                          )}

                          {!cl.isBaseline && cl.diffs && cl.diffs.length > 0 && (
                            <div style={{ marginTop: 6, display: 'flex', flexDirection: 'column', gap: 4 }}>
                              {cl.diffs.map((d, i) => (
                                <div key={i} style={{ display: 'flex', alignItems: 'center', gap: 6, fontSize: 12 }}>
                                  <span className={`tag ${d.additiveFixable ? 'warn' : ''}`}>
                                    {d.additiveFixable ? t('inspector.diffFixableBadge') : t('inspector.diffReportOnlyBadge')}
                                  </span>
                                  <span className="mono">{d.kind}</span>
                                  <span className="mono" style={{ fontWeight: 600 }}>{d.name}</span>
                                  {d.baselineDef && <span className="muted mono">{t('inspector.diffExpectedPrefix')} {d.baselineDef}</span>}
                                  {d.actualDef && <span className="muted mono">{t('inspector.diffActualPrefix')} {d.actualDef}</span>}
                                </div>
                              ))}
                            </div>
                          )}

                          {!cl.isBaseline && cl.anomalousTables && cl.anomalousTables.length > 0 && (
                            <div style={{ display: 'flex', gap: 6, flexWrap: 'wrap', marginTop: 8 }}>
                              {cl.anomalousTables.map((tbl) => (
                                <label
                                  key={tbl}
                                  style={{
                                    display: 'inline-flex',
                                    alignItems: 'center',
                                    gap: 4,
                                    padding: '2px 6px',
                                    borderRadius: 4,
                                    border: '1px solid var(--border)',
                                    fontSize: 11.5,
                                    cursor: cl.fixable ? 'pointer' : 'default',
                                  }}
                                >
                                  {cl.fixable && (
                                    <input
                                      type="checkbox"
                                      checked={Boolean(selectedFixTables[tbl])}
                                      onChange={(e) => setSelectedFixTables((s) => ({ ...s, [tbl]: e.target.checked }))}
                                    />
                                  )}
                                  <span className="mono">{tbl}</span>
                                </label>
                              ))}
                            </div>
                          )}
                        </div>
                      ))}
                    </div>
                  </>
                )}
              </>
            ) : (
              <div className="empty-state" style={{ minHeight: 150 }}>
                <Icon name="layers" size={22} />
                <div className="big">{t('inspector.driftIdleTitle')}</div>
                <div className="muted">{t('inspector.driftIdleSub')}</div>
              </div>
            )}
          </div>
        )}

        {detail && subTab === 'ddl' && (
          <div style={{ marginTop: 12 }}>
            <div style={{ display: 'flex', justifyContent: 'flex-end', gap: 6, marginBottom: 8 }}>
              <button className="btn sm" onClick={() => onCopy(ddlText, t('inspector.copiedDdlWhat', { table: detail.table }))}>
                <Icon name="copy" size={12} />
                {t('inspector.copyDdlBtn')}
              </button>
              <button className="btn sm" onClick={() => onOpenSql(ddlText + '\n', `DDL · ${detail.table}`)}>
                {t('inspector.openQueryTabBtn')}
              </button>
            </div>
            <pre className="pending-sql mono" style={{ maxHeight: 420 }}>{ddlText || t('inspector.emptyDdlComment')}</pre>
          </div>
        )}

        {detail && subTab === 'rebuild' && conn.dialect === 'sqlite' && (
          <div style={{ marginTop: 12 }}>
            <div className="toolbar-inline" style={{ marginBottom: 10 }}>
              <label style={{ display: 'flex', alignItems: 'center', gap: 6, fontSize: 12.5 }}>
                <input type="checkbox" checked={rebuildStrict} onChange={(e) => setRebuildStrict(e.target.checked)} />
                <span>{t('inspector.enableStrictLabel')}</span>
              </label>
              <label style={{ display: 'flex', alignItems: 'center', gap: 6, fontSize: 12.5 }}>
                <input type="checkbox" checked={rebuildWithoutRowID} onChange={(e) => setRebuildWithoutRowID(e.target.checked)} />
                <span>{t('inspector.enableWithoutRowidLabel')}</span>
              </label>
              <div style={{ marginLeft: 'auto', display: 'flex', gap: 6 }}>
                <button
                  className="btn sm"
                  onClick={() =>
                    setRebuildCols((cols) => [
                      ...cols,
                      { name: `new_col_${cols.length + 1}`, sourceColumn: '', type: 'TEXT', notNull: false, defaultExpr: "''", primaryKey: 0 },
                    ])
                  }
                >
                  <Icon name="plus" size={12} />
                  {t('inspector.addColumnBtn')}
                </button>
                <button className="btn sm primary" disabled={planningRebuild} onClick={() => void generateRebuildPlan()}>
                  {planningRebuild ? t('inspector.planningRebuildBtn') : t('inspector.genRebuildPlanBtn')}
                </button>
              </div>
            </div>

            <div style={{ overflowX: 'auto' }}>
              <table className="table rebuild-grid">
                <thead>
                  <tr>
                    <th>{t('inspector.colOrderTh')}</th>
                    <th>{t('inspector.colNameTh')}</th>
                    <th>{t('inspector.colSourceMapTh')}</th>
                    <th>{t('inspector.colTypeTh')}</th>
                    <th>{t('inspector.colPkOrderTh')}</th>
                    <th>NOT NULL</th>
                    <th>UNIQUE</th>
                    <th>DEFAULT</th>
                    <th>{t('inspector.colCastModeTh')}</th>
                    <th>{t('internals.colActions')}</th>
                  </tr>
                </thead>
                <tbody>
                  {rebuildCols.map((c, idx) => (
                    <tr key={idx}>
                      <td style={{ whiteSpace: 'nowrap' }}>
                        <button
                          className="btn sm ghost"
                          disabled={idx === 0}
                          onClick={() =>
                            setRebuildCols((cols) => {
                              const n = [...cols];
                              [n[idx - 1], n[idx]] = [n[idx], n[idx - 1]];
                              return n;
                            })
                          }
                        >
                          ↑
                        </button>
                        <button
                          className="btn sm ghost"
                          disabled={idx === rebuildCols.length - 1}
                          onClick={() =>
                            setRebuildCols((cols) => {
                              const n = [...cols];
                              [n[idx + 1], n[idx]] = [n[idx], n[idx + 1]];
                              return n;
                            })
                          }
                        >
                          ↓
                        </button>
                      </td>
                      <td>
                        <input
                          className="field mono"
                          style={{ width: 120 }}
                          value={c.name}
                          onChange={(e) =>
                            setRebuildCols((cols) => cols.map((x, i) => (i === idx ? { ...x, name: e.target.value } : x)))
                          }
                        />
                      </td>
                      <td className="mono muted" style={{ fontSize: 11.5 }}>{c.sourceColumn || t('inspector.newColumnPlaceholder')}</td>
                      <td>
                        <input
                          className="field mono"
                          style={{ width: 110 }}
                          value={c.type}
                          onChange={(e) =>
                            setRebuildCols((cols) => cols.map((x, i) => (i === idx ? { ...x, type: e.target.value } : x)))
                          }
                        />
                      </td>
                      <td>
                        <input
                          className="field mono"
                          style={{ width: 52 }}
                          type="number"
                          min={0}
                          value={c.primaryKey ?? 0}
                          onChange={(e) =>
                            setRebuildCols((cols) => cols.map((x, i) => (i === idx ? { ...x, primaryKey: Number(e.target.value) } : x)))
                          }
                        />
                      </td>
                      <td style={{ textAlign: 'center' }}>
                        <input
                          type="checkbox"
                          checked={c.notNull}
                          onChange={(e) =>
                            setRebuildCols((cols) => cols.map((x, i) => (i === idx ? { ...x, notNull: e.target.checked } : x)))
                          }
                        />
                      </td>
                      <td style={{ textAlign: 'center' }}>
                        <input
                          type="checkbox"
                          checked={Boolean(c.unique)}
                          onChange={(e) =>
                            setRebuildCols((cols) => cols.map((x, i) => (i === idx ? { ...x, unique: e.target.checked } : x)))
                          }
                        />
                      </td>
                      <td>
                        <input
                          className="field mono"
                          style={{ width: 95 }}
                          value={c.defaultExpr ?? ''}
                          onChange={(e) =>
                            setRebuildCols((cols) => cols.map((x, i) => (i === idx ? { ...x, defaultExpr: e.target.value } : x)))
                          }
                        />
                      </td>
                      <td>
                        <select
                          className="select"
                          style={{ width: 120 }}
                          value={c.castMode ?? ''}
                          onChange={(e) =>
                            setRebuildCols((cols) =>
                              cols.map((x, i) => (i === idx ? { ...x, castMode: e.target.value as RebuildColumnSpec['castMode'] } : x))
                            )
                          }
                        >
                          <option value="">{t('inspector.castCopyOpt')}</option>
                          <option value="cast">{t('inspector.castForceOpt')}</option>
                          <option value="null_on_fail">{t('inspector.castNullOpt')}</option>
                        </select>
                      </td>
                      <td>
                        <button
                          className="icon-btn sm"
                          title={t('inspector.deleteColTitle')}
                          disabled={rebuildCols.length <= 1}
                          onClick={() => setRebuildCols((cols) => cols.filter((_, i) => i !== idx))}
                        >
                          <Icon name="trash" size={13} />
                        </button>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          </div>
        )}
      </section>

      {activePlan && (
        <ChangePlanBar
          plan={activePlan}
          connName={conn.name}
          readOnly={conn.readOnly}
          demoMode={demoMode}
          onOpenInEditor={onOpenSql}
          onJobTrack={onJobTrack}
          onApplied={() => {
            setActivePlan(null);
            onRefreshCatalog?.();
            if (subTab === 'drift') {
              void runShardAudit();
            } else if (objName) {
              void loadObject(objName);
            }
          }}
          onClear={() => setActivePlan(null)}
        />
      )}
      {createIdxOpen && conn.dialect === 'mongodb' && activeObjName && (
        <MongoCreateIndexModal
          conn={conn}
          db={db}
          collection={activeObjName}
          fieldSuggestions={(detail?.columns ?? []).map((c) => c.name)}
          demoMode={demoMode}
          onOpenInEditor={(mql, title) => onOpenSql(mql, title)}
          onJobTrack={onJobTrack}
          onApplied={() => {
            setCreateIdxOpen(false);
            void loadObject(activeObjName, { forceRefresh: true });
            onRefreshCatalog?.();
          }}
          onClose={() => setCreateIdxOpen(false)}
        />
      )}
    </div>
  );
}
