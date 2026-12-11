import { Fragment, useCallback, useEffect, useRef, useState } from 'react';
import { getT, useI18n } from '../i18n';
import { Icon } from './Icon';
import { ChangePlanBar } from './ChangePlanBar';
import { ConfirmDialog, type ConfirmDialogRequest } from './ConfirmDialog';
import { ContextMenu } from './ContextMenu';
import { buildConnScopeOptions, isMySQLFamily } from '../lib/cell';
import {
  type CapacityPoint,
  type CapacitySnapshot,
  type DbstatRow,
  type OnlineDDLPrecheck,
  type PackInspection,
  type PGProgressRow,
  type RedisBigKeyReport,
  type RedisKeyProfileReport,
  type RoutePreviewResult,
  type RuleDraft,
  type SavedRulePackInfo,
  type SQLiteCheckpointResult,
  type SQLiteFileReport,
  type StorageReport,
  capacityHistory,
  cancelJobBackend,
  collectCapacity,
  generateRuleDraftsBackend,
  getRulePackYAML,
  inspectRulePackBackend,
  latestCapacity,
  planDropReplicationSlotBackend,
  planMySQLPartitionBackend,
  precheckOnlineDDLBackend,
  previewRouteBackend,
  saveRulePackYAML,
  sqliteCheckpointBackend,
  sqliteFileStatusBackend,
  sqliteVacuumIntoBackend,
  startDbstatBackend,
  startRedisBigKeyScanBackend,
  startRedisKeyProfileBackend,
  storageReportBackend,
  redisBigKeyScanResultBackend,
  redisKeyProfileResultBackend,
  redisScanStateBackend,
  vacuumProgressBackend,
  validateRulePackYAML,
  waitForJob,
} from '../api/client';
import { type ConnectionInfo, formatBytes, formatCount, groupsFor, physicalNames } from '../demo/catalog';
import type { CapabilityManifest, ChangePlan, Job } from '../types';

function buildDemoSnapshot(conn: ConnectionInfo, db: string): CapacitySnapshot {
  const t = getT();
  const groups = groupsFor(db);
  const data = groups.reduce((s, g) => s + g.dataBytes, 0);
  const index = groups.reduce((s, g) => s + g.indexBytes, 0);
  const free = Math.round(data * 0.1);
  const log = Math.round(data * 0.08);
  return {
    connectionId: conn.id,
    schema: db,
    collectedAt: new Date().toISOString(),
    durationSec: 1.4,
    totalTables: groups.reduce((s, g) => s + g.count, 0),
    totalGroups: groups.length,
    dataBytes: data,
    indexBytes: index,
    diskFileBytes: data + index + free,
    freeBytes: free,
    logBytes: log,
    delta24hBytes: 1.4 * 1024 ** 3,
    delta7dBytes: 8.9 * 1024 ** 3,
    groups: [...groups]
      .sort((a, b) => b.dataBytes + b.indexBytes - (a.dataBytes + a.indexBytes))
      .map((g, i) => {
        const total = g.dataBytes + g.indexBytes;
        const med = Math.max(1, Math.round(total / Math.max(1, g.count)));
        const ratio = i === 0 ? 6.8 : Number((1.2 + i * 0.3).toFixed(1));
        const maxB = i === 0 ? Math.round(1.8 * 1024 ** 3) : Math.round(med * ratio);
        return {
          groupKey: g.key,
          schema: db,
          tableCount: g.count,
          estimatedRows: g.estimatedRows,
          dataBytes: g.dataBytes,
          indexBytes: g.indexBytes,
          freeBytes: Math.round(g.dataBytes * 0.1),
          skew:
            g.count > 1
              ? {
                  maxTable: g.templateName,
                  maxBytes: maxB,
                  minTable: `${g.key.replace(/^@|_\*$/g, '')}_min`,
                  minBytes: Math.round(med * 0.4),
                  medianBytes: med,
                  skewRatio: ratio,
                }
              : undefined,
          topShards:
            g.count > 1
              ? [
                  { table: g.templateName, estimatedRows: Math.round(g.estimatedRows / g.count * ratio), dataBytes: Math.round(maxB * 0.72), indexBytes: Math.round(maxB * 0.28), freeBytes: Math.round(maxB * 0.08) },
                  { table: `${g.key.replace(/^@|_\*$/g, '')}_hot_2`, estimatedRows: Math.round(g.estimatedRows / g.count * (ratio * 0.7)), dataBytes: Math.round(maxB * 0.52), indexBytes: Math.round(maxB * 0.2), freeBytes: Math.round(maxB * 0.05) },
                  { table: `${g.key.replace(/^@|_\*$/g, '')}_median`, estimatedRows: Math.round(g.estimatedRows / g.count), dataBytes: Math.round(med * 0.72), indexBytes: Math.round(med * 0.28), freeBytes: Math.round(med * 0.04) },
                ]
              : undefined,
        };
      }),
    reclaimableTop: [
      {
        schema: db,
        table: 'metric_rollup_1m_007',
        fileBytes: Math.round(1.8 * 1024 ** 3),
        freeBytes: Math.round(420 * 1024 * 1024),
        maintenanceSql:
          conn.dialect === 'postgres'
            ? `VACUUM (VERBOSE) "${db}"."metric_rollup_1m_007";`
            : `ALTER TABLE \`${db}\`.\`metric_rollup_1m_007\` FORCE, ALGORITHM=INPLACE, LOCK=NONE;`,
      },
    ],
    collations: [
      { name: 'utf8mb4_0900_ai_ci', tables: Math.max(1, groups.reduce((s, g) => s + g.count, 0) - 12), bytes: data + index },
      { name: 'utf8mb4_general_ci', tables: 12, bytes: 120 * 1024 * 1024 },
    ],
    diagnostics: [
      { id: 'design.no_pk', severity: 'warn', title: t('docViews.diagNoPkTitle'), summary: t('docViews.diagNoPkSummary'), count: 365, samples: ['audit_log_no_pk_20261207'] },
      { id: 'cap.shard_skew', severity: 'warn', title: t('docViews.diagSkewTitle'), summary: t('docViews.diagSkewSummary'), count: 1 },
      { id: 'design.collation_mix', severity: 'notice', title: t('docViews.diagCollationTitle'), summary: t('docViews.diagCollationSummary'), count: 2 },
    ],
    warnings: [t('docViews.capDemoWarn')],
  };
}

function formatDelta(b?: number): string {
  if (b === undefined || b === null) return '—';
  const sign = b >= 0 ? '+' : '−';
  return `${sign}${formatBytes(Math.abs(b))}`;
}

function TrendSparkline({ points }: { points: CapacityPoint[] }) {
  const { t } = useI18n();
  if (points.length < 2) {
    return <div className="muted" style={{ fontSize: 12, padding: '8px 0' }}>{t('docViews.sparklineEmpty', { count: points.length })}</div>;
  }
  const vals = points.map((p) => p.dataBytes + p.indexBytes);
  const lo = Math.min(...vals);
  const hi = Math.max(...vals);
  const span = Math.max(1, hi - lo);
  const W = 520;
  const H = 86;
  const pts = vals
    .map((v, i) => {
      const x = (i / (vals.length - 1)) * (W - 20) + 10;
      const y = H - 14 - ((v - lo) / span) * (H - 28);
      return `${x.toFixed(1)},${y.toFixed(1)}`;
    })
    .join(' ');
  return (
    <svg viewBox={`0 0 ${W} ${H}`} style={{ width: '100%', height: 90, display: 'block' }} aria-label={t('docViews.sparklineAria')}>
      <polyline fill="none" stroke="var(--accent-hi)" strokeWidth="2" points={pts} />
      <text x="10" y="12" fill="var(--muted)" fontSize="10">{formatBytes(hi)}</text>
      <text x="10" y={H - 2} fill="var(--muted)" fontSize="10">{formatBytes(lo)}</text>
    </svg>
  );
}

function buildDemoStorageReport(conn: ConnectionInfo, db: string): StorageReport {
  const t = getT();
  if (conn.dialect === 'redis') {
    const gb = 1024 ** 3;
    return {
      connId: conn.id,
      schema: db || 'db0',
      engine: 'redis',
      redis: {
        mode: 'cluster',
        usedMemoryBytes: Math.round(4.12 * gb),
        usedMemoryRssBytes: Math.round(4.70 * gb),
        usedMemoryPeakBytes: Math.round(4.85 * gb),
        usedMemoryDatasetBytes: Math.round(3.84 * gb),
        maxMemoryBytes: 8 * gb,
        maxMemoryPolicy: 'allkeys-lru',
        fragmentationRatio: 1.14,
        allocatorFragRatio: 1.03,
        evictedKeys: 124,
        expiredKeys: 482_910,
        keyspaceHits: 98_700_000,
        keyspaceMisses: 1_300_000,
        hitRatePct: 98.7,
        keyspace: [
          { db: 'db0', keys: 201_023, expires: 42_180, avgTtlMs: 3_600_000 },
          { db: 'db2', keys: 18_450, expires: 15_200, avgTtlMs: 900_000 },
        ],
        clusterShards: [
          { nodeId: '07c37dfeb235213a', addr: '198.51.100.21:6379', slots: '0-5460', slotCount: 5461, keys: 67_120, usedBytes: Math.round(1.38 * gb) },
          { nodeId: 'a8d9e0f123456789', addr: '198.51.100.22:6379', slots: '5461-10922', slotCount: 5462, keys: 68_440, usedBytes: Math.round(1.42 * gb) },
          { nodeId: 'b9e0f123456789ab', addr: '198.51.100.23:6379', slots: '10923-16383', slotCount: 5461, keys: 65_463, usedBytes: Math.round(1.32 * gb) },
        ],
      },
    };
  }
  if (conn.dialect === 'mongodb') {
    return {
      connId: conn.id,
      schema: db || 'shop_mongo',
      engine: 'mongodb',
      mongo: {
        topology: 'sharded / replica',
        cacheUsedBytes: Math.round(11.4 * 1024 ** 3),
        cacheMaxBytes: 16 * 1024 ** 3,
        cacheDirtyBytes: Math.round(1.98 * 1024 ** 3),
        dirtyPct: 12.4,
        evictionTriggerPct: 20,
        readTicketsAvail: 118,
        readTicketsTotal: 128,
        writeTicketsAvail: 104,
        writeTicketsTotal: 128,
        ticketSource: 'queues.execution (MongoDB 7.0+)',
        balancerEnabled: true,
        balancerState: 'running',
        activeWindow: '01:00 - 06:00',
        oplogWindowHours: 38.5,
        oplogMaxBytes: 50 * 1024 ** 3,
        oplogUsedBytes: 24 * 1024 ** 3,
        shardedCollections: [
          {
            namespace: `${db || 'shop_mongo'}.orders`,
            shardKey: '{ userId: 1, createdAt: 1 }',
            unique: false,
            skewRatio: 2.41,
            totalBytes: Math.round(182 * 1024 ** 3),
            totalJumbo: 2,
            shards: [
              { shardName: 'shard01', dataBytes: Math.round(98 * 1024 ** 3), chunkCount: 412, jumboCount: 2, skewFactor: 2.41 },
              { shardName: 'shard02', dataBytes: Math.round(46 * 1024 ** 3), chunkCount: 398, jumboCount: 0, skewFactor: 1.13 },
              { shardName: 'shard03', dataBytes: Math.round(38 * 1024 ** 3), chunkCount: 395, jumboCount: 0, skewFactor: 0.93 },
            ],
          },
        ],
        warnings: [t('docViews.mongoDemoWarn')],
      },
    };
  }
  if (conn.dialect === 'postgres') {
    return {
      connId: conn.id,
      schema: db || 'public',
      engine: 'postgres',
      postgres: {
        database: db || 'postgres',
        serverVersion: '16.4',
        xidAge: 1_120_000_000,
        mxidAge: 42_000_000,
        autovacFreezeMaxAge: 200_000_000,
        freezeMaxPct: 560,
        hardLimitPct: 52.15,
        xidLevel: 'warn',
        totalDeadTuples: 18_420_000,
        totalEstBloatBytes: Math.round(6.8 * 1024 ** 3),
        activeAutovacuum: 2,
        autovacuumMaxWorkers: 3,
        estimateNote: t('docViews.pgEstimateNote'),
        xminBlockers: [
          {
            kind: 'slot',
            id: 'debezium_cdc_old',
            appName: 'logical',
            state: 'active=false',
            xminAge: 940_000_000,
            actionHint: t('docViews.pgBlockerSlotHint'),
            fixSql: "SELECT pg_drop_replication_slot('debezium_cdc_old');",
          },
          {
            kind: 'backend',
            id: '48921',
            user: 'report_ro',
            appName: 'metabase',
            state: 'idle in transaction',
            xminAge: 180_000_000,
            durationSec: 4320,
            detail: 'BEGIN; SELECT COUNT(*) FROM public.orders_history WHERE ...',
            actionHint: t('docViews.pgBlockerBackendHint'),
            fixSql: 'SELECT pg_terminate_backend(48921);',
          },
          {
            kind: 'prepared',
            id: 'xa_tx_20261208_019',
            user: 'settlement',
            xminAge: 12_400_000,
            durationSec: 890,
            detail: 'database=postgres',
            actionHint: t('docViews.pgBlockerPreparedHint'),
            fixSql: "ROLLBACK PREPARED 'xa_tx_20261208_019';",
          },
        ],
        tables: [
          {
            relation: 'public.wallet_transactions_000',
            xidAge: 1_050_000_000,
            mxidAge: 12_000_000,
            liveTuples: 42_000_000,
            deadTuples: 9_800_000,
            deadRatioPct: 18.92,
            heapBytes: Math.round(8.4 * 1024 ** 3),
            toastBytes: 0,
            indexBytes: Math.round(3.1 * 1024 ** 3),
            estBloatBytes: Math.round(4.2 * 1024 ** 3),
            lastAutovacuum: '2026-12-06 04:12:00',
            autovacCount: 14,
            vacuumSql: 'VACUUM (VERBOSE, ANALYZE) "public"."wallet_transactions_000";',
            freezeSql: 'VACUUM (FREEZE) "public"."wallet_transactions_000";',
            repackCommand: 'pg_repack -h 192.0.2.15 -p 5432 -U postgres -d prod --table public.wallet_transactions_000 --no-password',
          },
        ],
        progress: [
          { kind: 'vacuum', pid: 50120, relation: 'public.events_archive', phase: 'scanning heap', doneBlocks: 412000, totalBlocks: 640000, progressPct: 64.38, extra: t('docViews.pgVacuumProgressExtra') },
        ],
      },
    };
  }
  return {
    connId: conn.id,
    schema: db,
    engine: conn.dialect,
    mysql: {
      bufferPoolHitRatio: 99.42,
      bufferPoolBytes: 16 * 1024 ** 3,
      dirtyPageRatio: 14.8,
      dirtyBytes: Math.round(2.36 * 1024 ** 3),
      historyListLength: 1_420_000,
      historyLevel: 'warn',
      redoCapacityBytes: 8 * 1024 ** 3,
      checkpointAgeBytes: Math.round(5.1 * 1024 ** 3),
      checkpointPct: 63.75,
      checkpointLevel: 'warn',
      binlogFormat: 'ROW',
      partitionTables: [
        {
          schema: db || 'app_db',
          table: 'biz_events_partitioned',
          method: 'RANGE',
          expression: 'TO_DAYS(created_at)',
          totalRows: 124_000_000,
          totalBytes: 28 * 1024 ** 3,
          hasMaxValue: true,
          hasNonEmptyMaxValue: true,
          partitions: [
            { name: 'p202610', ordinal: 1, description: '740273', tableRows: 38_000_000, dataBytes: 7 * 1024 ** 3, indexBytes: 2 * 1024 ** 3, isMaxValue: false },
            { name: 'p202611', ordinal: 2, description: '740304', tableRows: 42_000_000, dataBytes: 7.5 * 1024 ** 3, indexBytes: 2.2 * 1024 ** 3, isMaxValue: false },
            { name: 'p202612', ordinal: 3, description: '740334', tableRows: 43_200_000, dataBytes: 7.9 * 1024 ** 3, indexBytes: 1.2 * 1024 ** 3, isMaxValue: false },
            { name: 'pmax', ordinal: 4, description: 'MAXVALUE', tableRows: 800_000, dataBytes: 180 * 1024 ** 2, indexBytes: 40 * 1024 ** 2, isMaxValue: true },
          ],
        },
      ],
    },
  };
}

type RedisDbSlot = {
  prof: RedisKeyProfileReport | null;
  big: RedisBigKeyReport | null;
  profJob: Job | null;
  bigJob: Job | null;
  bigJobPattern?: string;
  err: string | null;
};

const EMPTY_REDIS_SLOT: RedisDbSlot = {
  prof: null,
  big: null,
  profJob: null,
  bigJob: null,
  bigJobPattern: undefined,
  err: null,
};

function buildDemoRedisProfile(connId: string, db: string, pat: string): RedisKeyProfileReport {
  return {
    profileId: 'demo-rkprof',
    connId,
    db,
    pattern: pat,
    sampledKeys: 5000,
    totalBytes: Math.round(148 * 1024 * 1024),
    durationMs: 184,
    prefixes: [
      { prefix: 'user:*:profile', sampledKeys: 2150, memoryBytes: 72 * 1024 * 1024, avgBytes: 34292, noTtlCount: 1980, expiringCount: 170, types: { hash: 2150 } as Record<string, number> },
      { prefix: 'cart:{*}:items', sampledKeys: 1420, memoryBytes: 44 * 1024 * 1024, avgBytes: 31720, noTtlCount: 20, expiringCount: 1400, types: { zset: 1420 } as Record<string, number> },
      { prefix: 'stream:*', sampledKeys: 12, memoryBytes: 28 * 1024 * 1024, avgBytes: 2446677, noTtlCount: 12, expiringCount: 0, types: { stream: 12 } as Record<string, number> },
      { prefix: 'order:lock:*', sampledKeys: 1418, memoryBytes: 4 * 1024 * 1024, avgBytes: 2957, noTtlCount: 0, expiringCount: 1418, types: { string: 1418 } as Record<string, number> },
    ],
  };
}

function formatRedisPttl(pttlMs: number, permanentLabel: string): string {
  if (pttlMs < 0) return permanentLabel;
  const sec = Math.max(0, Math.round(pttlMs / 1000));
  if (sec < 60) return `${sec}s`;
  if (sec < 3600) return `${Math.round(sec / 60)}m`;
  if (sec < 86400) return `${(sec / 3600).toFixed(1)}h`;
  return `${(sec / 86400).toFixed(1)}d`;
}

export function CapacityView({
  conn,
  db,
  demoMode,
  capabilities: _capabilities,
  onPickDb,
  onCopy,
  onOpenSql,
  onOpenRedisKey,
  onJobTrack,
}: {
  conn: ConnectionInfo;
  db: string;
  demoMode: boolean;
  capabilities?: CapabilityManifest;
  onPickDb?: (nextDb: string) => void;
  onCopy: (text: string, what: string) => void;
  onOpenSql?: (sql: string, title: string, run?: boolean) => void;
  onOpenRedisKey?: (key: string, db?: string) => void;
  onJobTrack?: (job: Job) => void;
}) {
  const { t, locale } = useI18n();
  const isMySQL = isMySQLFamily(conn.dialect);
  const isPG = conn.dialect === 'postgres';
  const isMongo = conn.dialect === 'mongodb';
  const isRedis = conn.dialect === 'redis';
  const redisDb = isRedis ? (db || 'db0') : db;
  const [subTab, setSubTab] = useState<'overview' | 'sqlite_wal' | 'mysql_innodb' | 'pg_mvcc' | 'mongo_wt' | 'redis_mem'>(
    isRedis ? 'redis_mem' : 'overview'
  );
  const [redisByDb, setRedisByDb] = useState<Record<string, RedisDbSlot>>({});
  const [redisPatternByDb, setRedisPatternByDb] = useState<Record<string, string>>({});
  const [redisBudget, setRedisBudget] = useState<number>(10000);
  const [redisRankBy, setRedisRankBy] = useState<'bytes' | 'length'>('bytes');
  const mountedRef = useRef(true);
  const activePollersRef = useRef<Set<string>>(new Set());
  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);
  const curSlot = redisByDb[redisDb] ?? EMPTY_REDIS_SLOT;
  const curPattern = redisPatternByDb[redisDb] ?? '*';
  const updateRedisSlot = useCallback((targetDb: string, updater: (prev: RedisDbSlot) => RedisDbSlot) => {
    setRedisByDb((prev) => ({
      ...prev,
      [targetDb]: updater(prev[targetDb] ?? EMPTY_REDIS_SLOT),
    }));
  }, []);
  const [snap, setSnap] = useState<CapacitySnapshot | null>(() => (demoMode ? buildDemoSnapshot(conn, db) : null));
  const [history, setHistory] = useState<CapacityPoint[]>([]);
  const [collecting, setCollecting] = useState(false);
  const [err, setErr] = useState<string | null>(null);
  const [expandedGroup, setExpandedGroup] = useState<string | null>(null);

  // Engine-deep storage report (MySQL InnoDB/Partition, PG MVCC/XID)
  const [storageRep, setStorageRep] = useState<StorageReport | null>(() => (demoMode ? buildDemoStorageReport(conn, db) : null));
  const [loadingStorage, setLoadingStorage] = useState(false);
  const [activePlan, setActivePlan] = useState<ChangePlan | null>(null);

  // MySQL Online DDL Precheck state
  const [ddlInput, setDdlInput] = useState('ALTER TABLE orders MODIFY COLUMN title VARCHAR(100) NOT NULL;');
  const [ddlResult, setDdlResult] = useState<OnlineDDLPrecheck | null>(null);
  const [ddlRunning, setDdlRunning] = useState(false);

  // PG Vacuum progress
  const [vacProg, setVacProg] = useState<PGProgressRow[]>([]);

  // SQLite File, WAL & dbstat state
  const [sqliteFile, setSqliteFile] = useState<SQLiteFileReport | null>(null);
  const [checkpointMode, setCheckpointMode] = useState<'PASSIVE' | 'FULL' | 'RESTART' | 'TRUNCATE'>('PASSIVE');
  const [checkpointRes, setCheckpointRes] = useState<SQLiteCheckpointResult | null>(null);
  const [vacuumDest, setVacuumDest] = useState('');
  const [vacuumMsg, setVacuumMsg] = useState<string | null>(null);
  const [dbstatRows, setDbstatRows] = useState<DbstatRow[]>([]);
  const [dbstatRunning, setDbstatRunning] = useState(false);
  const [confirmReq, setConfirmReq] = useState<ConfirmDialogRequest | null>(null);

  const loadSQLiteStatus = useCallback(async () => {
    if (conn.dialect !== 'sqlite') return;
    if (demoMode) {
      setSqliteFile({
        connId: conn.id,
        schema: db || 'main',
        filePath: conn.host,
        openMode: conn.readOnly ? 'ro' : 'rw',
        effectiveMode: conn.readOnly ? 'ro' : 'rw',
        mainBytes: 42.4 * 1024 * 1024,
        walBytes: 3.1 * 1024 * 1024,
        shmBytes: 32 * 1024,
        pageSize: 4096,
        pageCount: 10854,
        freelistCount: 812,
        logicalBytes: 10854 * 4096,
        freeBytes: 812 * 4096,
        freeRatio: 812 / 10854,
        journalMode: 'wal',
        autoVacuum: 0,
        userVersion: 42,
        applicationId: 0,
        hasUnmergedWal: true,
      });
      return;
    }
    try {
      const f = await sqliteFileStatusBackend(conn.id, db || 'main');
      setSqliteFile(f);
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
    }
  }, [conn, db, demoMode]);

  const storageScope = isRedis ? '' : db;
  const loadDeepStorage = useCallback(async () => {
    if (!isMySQL && !isPG && !isMongo && !isRedis) return;
    if (demoMode) {
      const d = buildDemoStorageReport(conn, storageScope);
      setStorageRep(d);
      setVacProg(d.postgres?.progress ?? []);
      return;
    }
    setLoadingStorage(true);
    setErr(null);
    try {
      const rep = await storageReportBackend(conn.id, storageScope);
      setStorageRep(rep);
      if (rep.postgres?.progress) setVacProg(rep.postgres.progress);
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
    } finally {
      setLoadingStorage(false);
    }
  }, [conn, storageScope, demoMode, isMySQL, isPG, isMongo, isRedis, locale]);

  useEffect(() => {
    setActivePlan(null);
    setDdlResult(null);
    if (conn.dialect === 'sqlite') {
      void loadSQLiteStatus();
      if (subTab === 'mysql_innodb' || subTab === 'pg_mvcc' || subTab === 'mongo_wt' || subTab === 'redis_mem') setSubTab('overview');
    } else if (isMySQL) {
      if (subTab === 'sqlite_wal' || subTab === 'pg_mvcc' || subTab === 'mongo_wt' || subTab === 'redis_mem') setSubTab('overview');
      if (subTab === 'mysql_innodb') void loadDeepStorage();
    } else if (isPG) {
      if (subTab === 'sqlite_wal' || subTab === 'mysql_innodb' || subTab === 'mongo_wt' || subTab === 'redis_mem') setSubTab('overview');
      if (subTab === 'pg_mvcc') void loadDeepStorage();
    } else if (isMongo) {
      if (subTab === 'sqlite_wal' || subTab === 'mysql_innodb' || subTab === 'pg_mvcc' || subTab === 'redis_mem') setSubTab('overview');
      if (subTab === 'mongo_wt') void loadDeepStorage();
    } else if (isRedis) {
      if (subTab !== 'overview' && subTab !== 'redis_mem') setSubTab('redis_mem');
      void loadDeepStorage();
    } else {
      setSubTab('overview');
    }
  }, [conn.dialect, isMySQL, isPG, isMongo, isRedis, loadSQLiteStatus, loadDeepStorage, subTab]);

  const attachRedisJob = useCallback(
    (targetDb: string, kind: 'prof' | 'big', initialJob: Job, patternHint?: string) => {
      updateRedisSlot(targetDb, (s) => ({
        ...s,
        profJob: kind === 'prof' ? initialJob : s.profJob,
        bigJob: kind === 'big' ? initialJob : s.bigJob,
        bigJobPattern: kind === 'big' ? (patternHint ?? s.bigJobPattern ?? '*') : s.bigJobPattern,
      }));
      if (activePollersRef.current.has(initialJob.id)) return;
      activePollersRef.current.add(initialJob.id);

      void (async () => {
        try {
          const done = await waitForJob(initialJob, (j) => {
            onJobTrack?.(j);
            if (!mountedRef.current) return;
            updateRedisSlot(targetDb, (s) => ({
              ...s,
              profJob: kind === 'prof' ? j : s.profJob,
              bigJob: kind === 'big' ? j : s.bigJob,
            }));
          });
          if (!mountedRef.current) return;
          if (done.state === 'done') {
            if (kind === 'prof') {
              const rep = (done.result as RedisKeyProfileReport) ?? (await redisKeyProfileResultBackend(initialJob.id));
              if (!mountedRef.current) return;
              updateRedisSlot(targetDb, (s) => ({ ...s, prof: rep, profJob: null, err: null }));
            } else {
              const rep = (done.result as RedisBigKeyReport) ?? (await redisBigKeyScanResultBackend(initialJob.id));
              if (!mountedRef.current) return;
              updateRedisSlot(targetDb, (s) => ({
                ...s,
                big: rep,
                prof: rep.profile ?? s.prof,
                bigJob: null,
                bigJobPattern: undefined,
                err: null,
              }));
            }
          } else if (done.state === 'failed') {
            updateRedisSlot(targetDb, (s) => ({
              ...s,
              profJob: kind === 'prof' ? null : s.profJob,
              bigJob: kind === 'big' ? null : s.bigJob,
              bigJobPattern: kind === 'big' ? undefined : s.bigJobPattern,
              err: done.error || (kind === 'prof' ? 'Key profile failed' : 'BigKey scan failed'),
            }));
          } else {
            updateRedisSlot(targetDb, (s) => ({
              ...s,
              profJob: kind === 'prof' ? null : s.profJob,
              bigJob: kind === 'big' ? null : s.bigJob,
              bigJobPattern: kind === 'big' ? undefined : s.bigJobPattern,
            }));
          }
        } catch (e) {
          if (!mountedRef.current) return;
          updateRedisSlot(targetDb, (s) => ({
            ...s,
            profJob: kind === 'prof' ? null : s.profJob,
            bigJob: kind === 'big' ? null : s.bigJob,
            bigJobPattern: kind === 'big' ? undefined : s.bigJobPattern,
            err: e instanceof Error ? e.message : String(e),
          }));
        } finally {
          activePollersRef.current.delete(initialJob.id);
        }
      })();
    },
    [onJobTrack, updateRedisSlot]
  );

  useEffect(() => {
    if (!isRedis || demoMode) return;
    let cancelled = false;
    void redisScanStateBackend(conn.id, redisDb)
      .then((st) => {
        if (cancelled || !mountedRef.current) return;
        updateRedisSlot(redisDb, (s) => ({
          ...s,
          prof: st.profileReport ?? s.prof,
          big: st.bigKeyReport ?? s.big,
          profJob: st.profileJob ?? (s.profJob && activePollersRef.current.has(s.profJob.id) ? s.profJob : null),
          bigJob: st.bigKeyJob ?? (s.bigJob && activePollersRef.current.has(s.bigJob.id) ? s.bigJob : null),
        }));
        if (st.profileJob) attachRedisJob(redisDb, 'prof', st.profileJob);
        if (st.bigKeyJob) attachRedisJob(redisDb, 'big', st.bigKeyJob);
      })
      .catch(() => {
        // ignore transient state lookup errors
      });
    return () => {
      cancelled = true;
    };
  }, [isRedis, conn.id, redisDb, demoMode, attachRedisJob, updateRedisSlot]);

  const handleRedisProfile = async () => {
    const targetDb = redisDb;
    const pat = (redisPatternByDb[targetDb] ?? '*').trim() || '*';
    setErr(null);
    updateRedisSlot(targetDb, (s) => ({ ...s, err: null }));
    try {
      if (demoMode) {
        updateRedisSlot(targetDb, (s) => ({
          ...s,
          prof: buildDemoRedisProfile(conn.id, targetDb, pat),
        }));
        return;
      }
      const job = await startRedisKeyProfileBackend(conn.id, targetDb, pat, redisBudget);
      onJobTrack?.(job);
      attachRedisJob(targetDb, 'prof', job);
    } catch (e) {
      updateRedisSlot(targetDb, (s) => ({ ...s, err: e instanceof Error ? e.message : String(e) }));
    }
  };

  const handleRedisBigKeys = async (overridePattern?: string) => {
    const targetDb = redisDb;
    const pat = (overridePattern ?? redisPatternByDb[targetDb] ?? '*').trim() || '*';
    setErr(null);
    updateRedisSlot(targetDb, (s) => ({ ...s, err: null }));
    try {
      if (demoMode) {
        const demoProf: RedisKeyProfileReport | undefined =
          pat === '*' ? buildDemoRedisProfile(conn.id, targetDb, '*') : undefined;
        updateRedisSlot(targetDb, (s) => ({
          ...s,
          prof: demoProf ?? s.prof,
          big: {
            scanId: 'demo-rbig',
            connId: conn.id,
            db: targetDb,
            pattern: pat,
            sampledKeys: 5000,
            durationMs: 210,
            topByBytes: [
              { key: 'stream:trade_events', type: 'stream', memoryBytes: 18_400_000, length: 245_000, pttlMs: -1, slot: 8412 },
              { key: 'leaderboard:global', type: 'zset', memoryBytes: 4_404_019, length: 10_000, pttlMs: -1, slot: 12041 },
              { key: 'user:10086:profile', type: 'hash', memoryBytes: 65_536, length: 42, pttlMs: 86_400_000, slot: 3392 },
            ],
            topByLength: [
              { key: 'stream:trade_events', type: 'stream', memoryBytes: 18_400_000, length: 245_000, pttlMs: -1, slot: 8412 },
              { key: 'leaderboard:global', type: 'zset', memoryBytes: 4_404_019, length: 10_000, pttlMs: -1, slot: 12041 },
            ],
            profile: demoProf,
          },
        }));
        return;
      }
      const job = await startRedisBigKeyScanBackend(conn.id, targetDb, pat, redisBudget, 30);
      onJobTrack?.(job);
      attachRedisJob(targetDb, 'big', job, pat);
    } catch (e) {
      updateRedisSlot(targetDb, (s) => ({ ...s, err: e instanceof Error ? e.message : String(e) }));
    }
  };

  const handleStopRedisJob = async (job?: Job | null) => {
    if (!job) return;
    await cancelJobBackend(job.id).catch(() => {});
  };

  const handleDDLPrecheck = async () => {
    if (!ddlInput.trim()) return;
    setDdlRunning(true);
    setErr(null);
    try {
      if (demoMode) {
        const upper = ddlInput.toUpperCase();
        const isCopy = upper.includes('MODIFY') || upper.includes('CHANGE') || upper.includes('CONVERT') || upper.includes('PRIMARY');
        const [demoHost, demoPort] = conn.host.includes(':') ? conn.host.split(':') : [conn.host || '127.0.0.1', '3306'];
        const demoUser = 'dba_user';
        setDdlResult({
          schema: db || 'app_db',
          table: 'orders',
          serverVersion: '8.0.36',
          totalRowVersions: 6,
          tableBytes: 2.4 * 1024 ** 3,
          estimatedRows: 12_400_000,
          overallAlgorithm: isCopy ? 'COPY' : upper.includes('INDEX') ? 'INPLACE' : 'INSTANT',
          overallLock: isCopy ? 'SHARED' : 'NONE',
          clauses: [
            {
              clause: ddlInput.trim(),
              algorithm: isCopy ? 'COPY' : upper.includes('INDEX') ? 'INPLACE' : 'INSTANT',
              lock: isCopy ? 'SHARED' : 'NONE',
              reason: isCopy
                ? t('docViews.ddlDemoCopyReason')
                : t('docViews.ddlDemoInstantReason'),
            },
          ],
          recommendedSql: `${ddlInput.trim().replace(/;+$/, '')},\n  ALGORITHM=${isCopy ? 'COPY' : upper.includes('INDEX') ? 'INPLACE' : 'INSTANT'}, LOCK=${isCopy ? 'SHARED' : 'NONE'};`,
          prodBlocked: isCopy && conn.env === 'PROD',
          warnings: isCopy && conn.env === 'PROD' ? [t('docViews.ddlDemoProdWarn')] : [],
          ghostCommand: isCopy
            ? `gh-ost --host=${demoHost} --port=${demoPort} --user=${demoUser} --ask-pass --database=${db || 'app_db'} --table=orders --alter="${ddlInput.replace(/^ALTER\s+TABLE\s+\S+\s+/i, '').replace(/;$/, '')}" --max-load="Threads_running=25" --allow-on-master --execute`
            : undefined,
          ptOscCommand: isCopy
            ? `pt-online-schema-change --alter "${ddlInput.replace(/^ALTER\s+TABLE\s+\S+\s+/i, '').replace(/;$/, '')}" D=${db || 'app_db'},t=orders,h=${demoHost},P=${demoPort},u=${demoUser} --ask-pass --execute`
            : undefined,
        });
        return;
      }
      setDdlResult(await precheckOnlineDDLBackend(conn.id, db, ddlInput));
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
    } finally {
      setDdlRunning(false);
    }
  };

  const handlePartitionAction = async (table: string, action: 'add_future' | 'drop' | 'truncate', targetName?: string) => {
    setErr(null);
    try {
      if (demoMode) {
        setActivePlan({
          id: `demo-part-${Date.now()}`,
          connId: conn.id,
          kind: `mysql_partition_${action}`,
          schema: db || 'app_db',
          engine: conn.dialect,
          env: conn.env,
          title:
            action === 'add_future'
              ? t('docViews.partAddFutureTitle', { table })
              : action === 'drop'
                ? t('docViews.partDropTitle', { table, target: targetName ?? '' })
                : t('docViews.partTruncateTitle', { table, target: targetName ?? '' }),
          targetObject: targetName || table,
          risk: action === 'add_future' ? 'high' : 'destructive',
          confirmMode: conn.env === 'PROD' ? (action === 'add_future' ? 'conn_name' : 'conn_and_object') : 'click',
          steps: [
            {
              index: 1,
              title: action === 'add_future' ? 'REORGANIZE PARTITION pmax' : `${action.toUpperCase()} PARTITION`,
              statement:
                action === 'add_future'
                  ? `ALTER TABLE \`${table}\` REORGANIZE PARTITION \`pmax\` INTO (\n  PARTITION \`p202701\` VALUES LESS THAN (TO_DAYS('2027-01-01')),\n  PARTITION \`p202702\` VALUES LESS THAN (TO_DAYS('2027-02-01')),\n  PARTITION \`p202703\` VALUES LESS THAN (TO_DAYS('2027-03-01')),\n  PARTITION \`pmax\` VALUES LESS THAN (MAXVALUE)\n);`
                  : `ALTER TABLE \`${table}\` ${action === 'drop' ? 'DROP' : 'TRUNCATE'} PARTITION \`${targetName}\`;`,
              lock: 'exclusive_table',
            },
          ],
          combinedScript: '',
          createdAt: Date.now(),
        });
        return;
      }
      const p = await planMySQLPartitionBackend(conn.id, { schema: db, table, action, partitions: 3, targetName });
      setActivePlan(p);
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
    }
  };

  const handleRefreshVacProgress = async () => {
    if (demoMode) return;
    try {
      setVacProg(await vacuumProgressBackend(conn.id, db));
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
    }
  };

  const handleDropSlotFromBloat = async (slotName: string) => {
    try {
      if (demoMode) {
        setActivePlan({
          id: `demo-slot-${Date.now()}`,
          connId: conn.id,
          kind: 'pg_drop_slot',
          engine: 'postgres',
          env: conn.env,
          title: t('docViews.pgDropSlotTitle', { slot: slotName }),
          targetObject: slotName,
          risk: 'destructive',
          confirmMode: conn.env === 'PROD' ? 'conn_and_object' : 'click',
          steps: [{ index: 1, title: t('docViews.pgDropSlotStep', { slot: slotName }), statement: `SELECT pg_catalog.pg_drop_replication_slot('${slotName}');`, lock: 'none' }],
          combinedScript: `SELECT pg_catalog.pg_drop_replication_slot('${slotName}');`,
          createdAt: Date.now(),
        });
        return;
      }
      setActivePlan(await planDropReplicationSlotBackend(conn.id, slotName));
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
    }
  };

  const handleCheckpoint = async () => {
    setErr(null);
    try {
      if (demoMode) {
        setCheckpointRes({ mode: checkpointMode, busy: 0, log: 794, checkpointed: 794, durationMs: 6 });
        return;
      }
      const r = await sqliteCheckpointBackend(conn.id, db || 'main', checkpointMode);
      setCheckpointRes(r);
      void loadSQLiteStatus();
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
    }
  };

  const handleVacuumInto = async () => {
    if (!vacuumDest.trim()) return;
    setErr(null);
    setVacuumMsg(null);
    try {
      if (demoMode) {
        setVacuumMsg(t('docViews.vacuumDemoMsg', { dest: vacuumDest }));
        return;
      }
      const job = await sqliteVacuumIntoBackend(conn.id, db || 'main', vacuumDest.trim());
      onJobTrack?.(job);
      const done = await waitForJob(job, onJobTrack);
      if (done.state === 'failed') throw new Error(done.error || t('docViews.vacuumFailedErr'));
      const res = done.result as { destPath?: string; bytes?: number; quickCheck?: string } | undefined;
      setVacuumMsg(
        t('docViews.vacuumSuccessMsg', {
          check: res?.quickCheck ?? 'ok',
          dest: res?.destPath ?? vacuumDest,
          size: formatBytes(res?.bytes ?? 0),
        })
      );
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
    }
  };

  const runDbstat = async () => {
    setDbstatRunning(true);
    setErr(null);
    try {
      if (demoMode) {
        await new Promise((r) => setTimeout(r, 250));
        setDbstatRows([
          { name: 'events_strict', objType: 'table', tableName: 'events_strict', totalPages: 6420, leafPages: 5980, interiorPages: 120, overflowPages: 320, totalBytes: 6420 * 4096, payloadBytes: 21 * 1024 * 1024, unusedBytes: 2.1 * 1024 * 1024, fillRatio: 0.91, overflowRatio: 320 / 6420, highOverflow: false },
          { name: 'payload_blobs', objType: 'table', tableName: 'payload_blobs', totalPages: 2410, leafPages: 1120, interiorPages: 30, overflowPages: 1260, totalBytes: 2410 * 4096, payloadBytes: 8.6 * 1024 * 1024, unusedBytes: 0.6 * 1024 * 1024, fillRatio: 0.93, overflowRatio: 1260 / 2410, highOverflow: true },
          { name: 'sqlite_orders', objType: 'table', tableName: 'sqlite_orders', totalPages: 1410, leafPages: 1340, interiorPages: 40, overflowPages: 30, totalBytes: 1410 * 4096, payloadBytes: 4.9 * 1024 * 1024, unusedBytes: 0.5 * 1024 * 1024, fillRatio: 0.90, overflowRatio: 30 / 1410, highOverflow: false },
          { name: 'idx_orders_created', objType: 'index', tableName: 'sqlite_orders', totalPages: 480, leafPages: 458, interiorPages: 22, overflowPages: 0, totalBytes: 480 * 4096, payloadBytes: 1.5 * 1024 * 1024, unusedBytes: 0.3 * 1024 * 1024, fillRatio: 0.84, overflowRatio: 0, highOverflow: false },
        ]);
        return;
      }
      const job = await startDbstatBackend(conn.id, db || 'main');
      onJobTrack?.(job);
      const done = await waitForJob(job, onJobTrack);
      if (done.state === 'failed') throw new Error(done.error || t('docViews.dbstatFailedErr'));
      setDbstatRows((done.result as DbstatRow[]) ?? []);
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
    } finally {
      setDbstatRunning(false);
    }
  };

  const handleDbstat = () => {
    if (sqliteFile && sqliteFile.mainBytes > 1024 * 1024 * 1024) {
      setConfirmReq({
        title: 'SQLite dbstat',
        message: t('docViews.dbstatConfirmBig'),
        tone: 'warn',
        confirmLabel: t('app.btnConfirm'),
        cancelLabel: t('app.btnCancel'),
        onConfirm: () => void runDbstat(),
      });
      return;
    }
    void runDbstat();
  };

  const loadExisting = useCallback(async () => {
    if (demoMode) {
      setSnap(buildDemoSnapshot(conn, db));
      return;
    }
    setErr(null);
    try {
      const [latest, hist] = await Promise.all([latestCapacity(conn.id, db), capacityHistory(conn.id, db, 7)]);
      setSnap(latest);
      setHistory(hist);
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
    }
  }, [conn, db, demoMode, locale]);

  useEffect(() => {
    void loadExisting();
  }, [loadExisting]);

  const handleCollect = async () => {
    if (demoMode) {
      setSnap(buildDemoSnapshot(conn, db));
      return;
    }
    setCollecting(true);
    setErr(null);
    try {
      const fresh = await collectCapacity(conn.id, db);
      setSnap(fresh);
      setHistory(await capacityHistory(conn.id, db, 7));
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
    } finally {
      setCollecting(false);
    }
  };

  const data = snap?.dataBytes ?? 0;
  const index = snap?.indexBytes ?? 0;
  const free = snap?.freeBytes ?? 0;
  const log = snap?.logBytes ?? 0;
  const all = Math.max(1, data + index + free + log);
  const maxShard = (snap?.groups ?? []).reduce((m, g) => Math.max(m, g.skew?.maxBytes ?? g.dataBytes + g.indexBytes), 0);

  const segs = [
    { label: t('docViews.segData'), v: data, color: 'var(--accent-hi)' },
    { label: t('docViews.segIndex'), v: index, color: 'var(--warn-solid)' },
    { label: t('docViews.segFree'), v: free, color: 'var(--ok)' },
    { label: t('docViews.segLog'), v: log, color: 'var(--syn-keyword)' },
  ];

  return (
    <div className="doc-page" style={{ paddingBottom: activePlan ? 110 : 24 }}>
      <div className="subtabs" style={{ marginBottom: 4 }}>
        <button className={`subtab ${subTab === 'overview' ? 'active' : ''}`} onClick={() => setSubTab('overview')}>
          {t('docViews.tabOverview')}
        </button>
        {conn.dialect === 'sqlite' && (
          <button className={`subtab ${subTab === 'sqlite_wal' ? 'active' : ''}`} onClick={() => setSubTab('sqlite_wal')}>
            {t('docViews.tabSqliteWal')}
          </button>
        )}
        {isMySQL && (
          <button className={`subtab ${subTab === 'mysql_innodb' ? 'active' : ''}`} onClick={() => setSubTab('mysql_innodb')}>
            {t('docViews.tabMysqlInnoDb')}
          </button>
        )}
        {isPG && (
          <button className={`subtab ${subTab === 'pg_mvcc' ? 'active' : ''}`} onClick={() => setSubTab('pg_mvcc')}>
            {t('docViews.tabPgMvcc')}
          </button>
        )}
        {isMongo && (
          <button className={`subtab ${subTab === 'mongo_wt' ? 'active' : ''}`} onClick={() => setSubTab('mongo_wt')}>
            {t('docViews.tabMongoWt')}
          </button>
        )}
        {isRedis && (
          <button className={`subtab ${subTab === 'redis_mem' ? 'active' : ''}`} onClick={() => setSubTab('redis_mem')}>
            {t('docViews.tabRedisMem')}
          </button>
        )}
      </div>

      {subTab === 'mysql_innodb' && isMySQL ? (
        <>
          <section className="card">
            <div className="card-head">
              <div>
                <h2 className="card-title">{t('docViews.innodbTitle', { name: conn.name })}</h2>
                <div className="card-sub">{t('docViews.innodbSub')}</div>
              </div>
              <button className="btn sm" onClick={() => void loadDeepStorage()} disabled={loadingStorage}>
                <Icon name="refresh" size={13} />
                {loadingStorage ? t('docViews.collectingBtn') : t('docViews.refreshInnodbBtn')}
              </button>
            </div>
            {storageRep?.mysql?.degradedProcessPriv && (
              <div className="notice" style={{ marginBottom: 10 }}>
                <Icon name="warning" size={14} />
                <div style={{ flex: 1 }}>
                  {storageRep.mysql.warnings?.join(' ')}
                  {storageRep.mysql.fixSql && (
                    <button className="btn sm" style={{ marginLeft: 8 }} onClick={() => onCopy(storageRep.mysql!.fixSql!, t('docViews.copiedGrantWhat'))}>
                      {t('docViews.copyGrantProcessBtn')}
                    </button>
                  )}
                </div>
              </div>
            )}
            {storageRep?.mysql && (
              <div className="kpi-grid">
                <div className="kpi">
                  <div className="kpi-label">{t('docViews.kpiBpHit')}</div>
                  <div className="kpi-value">{storageRep.mysql.bufferPoolHitRatio.toFixed(2)}%</div>
                  <div className="card-sub">{t('docViews.kpiBpSizeSub', { size: formatBytes(storageRep.mysql.bufferPoolBytes) })}</div>
                </div>
                <div className="kpi">
                  <div className="kpi-label">{t('docViews.kpiDirtyRatio')}</div>
                  <div className="kpi-value" style={{ color: storageRep.mysql.dirtyPageRatio >= 50 ? 'var(--warn)' : undefined }}>
                    {storageRep.mysql.dirtyPageRatio.toFixed(1)}%
                  </div>
                  <div className="card-sub">{t('docViews.kpiDirtySub', { size: formatBytes(storageRep.mysql.dirtyBytes) })}</div>
                </div>
                <div className="kpi">
                  <div className="kpi-label">{t('docViews.kpiHistoryLen')}</div>
                  <div
                    className="kpi-value"
                    style={{
                      color:
                        storageRep.mysql.historyLevel === 'danger'
                          ? 'var(--danger)'
                          : storageRep.mysql.historyLevel === 'warn'
                            ? 'var(--warn)'
                            : undefined,
                    }}
                  >
                    {storageRep.mysql.historyListLength !== undefined ? storageRep.mysql.historyListLength.toLocaleString(locale) : '—'}
                  </div>
                  <div className="card-sub">{t('docViews.kpiHistorySub')}</div>
                </div>
                <div className="kpi">
                  <div className="kpi-label">{t('docViews.kpiRedoWatermark')}</div>
                  <div
                    className="kpi-value"
                    style={{
                      color:
                        storageRep.mysql.checkpointLevel === 'danger'
                          ? 'var(--danger)'
                          : storageRep.mysql.checkpointLevel === 'warn'
                            ? 'var(--warn)'
                            : undefined,
                    }}
                  >
                    {storageRep.mysql.checkpointPct !== undefined ? `${storageRep.mysql.checkpointPct.toFixed(1)}%` : '—'}
                  </div>
                  <div className="card-sub">
                    {storageRep.mysql.checkpointAgeBytes !== undefined ? formatBytes(storageRep.mysql.checkpointAgeBytes) : '—'} / Redo {formatBytes(storageRep.mysql.redoCapacityBytes)}
                  </div>
                </div>
              </div>
            )}
          </section>

          <section className="card">
            <div className="card-head">
              <div>
                <h2 className="card-title">{t('docViews.onlineDdlTitle')}</h2>
                <div className="card-sub">{t('docViews.onlineDdlSub')}</div>
              </div>
              <button className="btn sm primary" onClick={() => void handleDDLPrecheck()} disabled={ddlRunning || !ddlInput.trim()}>
                {ddlRunning ? t('docViews.analyzingBtn') : t('docViews.precheckDdlBtn')}
              </button>
            </div>
            <textarea
              className="field mono"
              rows={3}
              style={{ width: '100%', padding: 8, fontSize: 12 }}
              value={ddlInput}
              onChange={(e) => setDdlInput(e.target.value)}
              placeholder={t('docViews.ddlInputPlaceholder')}
            />
            {ddlResult && (
              <div style={{ marginTop: 12, display: 'flex', flexDirection: 'column', gap: 10 }}>
                <div style={{ display: 'flex', gap: 8, alignItems: 'center', flexWrap: 'wrap' }}>
                  <span className={`tag ${ddlResult.overallAlgorithm === 'COPY' ? 'warn' : 'ok'}`}>
                    {t('docViews.overallAlgoPrefix', { algo: ddlResult.overallAlgorithm })}
                  </span>
                  <span className={`tag ${ddlResult.overallLock !== 'NONE' ? 'warn' : 'ok'}`}>LOCK={ddlResult.overallLock}</span>
                  <span className="muted" style={{ fontSize: 12 }}>
                    {t('docViews.rowVersionsSummary', { schema: ddlResult.schema, table: ddlResult.table, size: formatBytes(ddlResult.tableBytes), versions: ddlResult.totalRowVersions })}
                  </span>
                  {onOpenSql && (
                    <button className="btn sm ghost" style={{ marginLeft: 'auto' }} onClick={() => onOpenSql(ddlResult.recommendedSql + '\n', `DDL · ${ddlResult.table}`)}>
                      {t('docViews.writeToEditorBtn')}
                    </button>
                  )}
                  <button className="btn sm" onClick={() => onCopy(ddlResult.recommendedSql, t('docViews.copiedAlgoSqlWhat'))}>
                    {t('docViews.copyAlgoSqlBtn')}
                  </button>
                </div>

                {ddlResult.prodBlocked && (
                  <div className="notice error">
                    <Icon name="warning" size={14} />
                    <span>{ddlResult.warnings?.[0] || t('docViews.prodBlockedFallback')}</span>
                  </div>
                )}

                <table className="table">
                  <thead>
                    <tr>
                      <th>{t('docViews.thAlterClause')}</th>
                      <th>{t('docViews.thAlgorithm')}</th>
                      <th>{t('docViews.thLockLevel')}</th>
                      <th>{t('docViews.thReason')}</th>
                    </tr>
                  </thead>
                  <tbody>
                    {ddlResult.clauses.map((c, idx) => (
                      <tr key={idx}>
                        <td className="mono">{c.clause}</td>
                        <td><span className={`tag ${c.algorithm === 'COPY' ? 'warn' : 'ok'}`}>{c.algorithm}</span></td>
                        <td><span className={`tag ${c.lock !== 'NONE' ? 'warn' : 'ok'}`}>{c.lock}</span></td>
                        <td className="muted" style={{ fontSize: 12 }}>{c.reason}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>

                {(ddlResult.ghostCommand || ddlResult.ptOscCommand || ddlResult.ghostUnavailableReason) && (
                  <div className="panel-soft" style={{ padding: 10, display: 'flex', flexDirection: 'column', gap: 8 }}>
                    <div style={{ fontSize: 12, fontWeight: 600 }}>{t('docViews.redactedCmdTitle')}</div>
                    {ddlResult.ghostCommand ? (
                      <div style={{ display: 'flex', gap: 8, alignItems: 'center' }}>
                        <code className="mono" style={{ flex: 1, fontSize: 11.5, wordBreak: 'break-all' }}>{ddlResult.ghostCommand}</code>
                        <button className="btn sm primary" onClick={() => onCopy(ddlResult.ghostCommand!, t('docViews.copiedGhostWhat'))}>{t('docViews.copyGhostBtn')}</button>
                      </div>
                    ) : ddlResult.ghostUnavailableReason ? (
                      <div className="muted" style={{ fontSize: 11.5 }}>{t('docViews.ghostUnavailablePrefix')} {ddlResult.ghostUnavailableReason}</div>
                    ) : null}
                    {ddlResult.ptOscCommand && (
                      <div style={{ display: 'flex', gap: 8, alignItems: 'center' }}>
                        <code className="mono" style={{ flex: 1, fontSize: 11.5, wordBreak: 'break-all' }}>{ddlResult.ptOscCommand}</code>
                        <button className="btn sm" onClick={() => onCopy(ddlResult.ptOscCommand!, t('docViews.copiedPtOscWhat'))}>{t('docViews.copyPtOscBtn')}</button>
                      </div>
                    )}
                  </div>
                )}
              </div>
            )}
          </section>

          <section className="card">
            <div className="card-head">
              <div>
                <h2 className="card-title">{t('docViews.partLifecycleTitle', { count: storageRep?.mysql?.partitionTables?.length ?? 0 })}</h2>
                <div className="card-sub">{t('docViews.partLifecycleSub')}</div>
              </div>
            </div>
            {(storageRep?.mysql?.partitionTables?.length ?? 0) === 0 ? (
              <div className="muted" style={{ fontSize: 12, padding: '12px 0' }}>{t('docViews.noPartitionsEmpty', { db })}</div>
            ) : (
              (storageRep?.mysql?.partitionTables ?? []).map((pt) => {
                const maxP = Math.max(1, ...(pt.partitions ?? []).map((p) => p.dataBytes + p.indexBytes));
                return (
                  <div key={pt.table} className="panel-soft" style={{ padding: 12, marginBottom: 10 }}>
                    <div style={{ display: 'flex', gap: 8, alignItems: 'center', marginBottom: 8, flexWrap: 'wrap' }}>
                      <b className="mono">{pt.schema}.{pt.table}</b>
                      <span className="tag">{pt.method} ({pt.expression})</span>
                      {pt.hasNonEmptyMaxValue && <span className="tag warn">{t('docViews.maxValNonEmptyBadge')}</span>}
                      <span className="muted" style={{ fontSize: 12 }}>{t('docViews.partTotalSummary', { size: formatBytes(pt.totalBytes), rows: formatCount(pt.totalRows) })}</span>
                      <button className="btn sm primary" style={{ marginLeft: 'auto' }} onClick={() => void handlePartitionAction(pt.table, 'add_future')}>
                        {t('docViews.expandFutureBtn')}
                      </button>
                    </div>
                    {pt.partitions.map((p) => {
                      const sz = p.dataBytes + p.indexBytes;
                      const pct = Math.max(2, Math.round((sz / maxP) * 100));
                      return (
                        <div key={p.name} style={{ display: 'grid', gridTemplateColumns: 'minmax(90px, 140px) minmax(80px, 140px) minmax(60px, 1fr) 76px auto', gap: 8, alignItems: 'center', marginBottom: 4, fontSize: 12 }}>
                          <span className="mono" style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>{p.name}</span>
                          <span className="mono muted" title={p.description} style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>{p.description}</span>
                          <div style={{ height: 7, background: 'var(--border)', borderRadius: 4, overflow: 'hidden' }}>
                            <div style={{ width: `${pct}%`, height: '100%', background: p.isMaxValue && sz > 0 ? 'var(--danger)' : 'var(--accent-hi)' }} />
                          </div>
                          <span className="num mono">{formatBytes(sz)}</span>
                          <div style={{ display: 'flex', gap: 4, justifyContent: 'flex-end' }}>
                            <button className="btn sm ghost" onClick={() => void handlePartitionAction(pt.table, 'truncate', p.name)}>{t('docViews.truncateBtn')}</button>
                            <button className="btn sm danger" onClick={() => void handlePartitionAction(pt.table, 'drop', p.name)}>{t('docViews.dropBtn')}</button>
                          </div>
                        </div>
                      );
                    })}
                  </div>
                );
              })
            )}
          </section>
        </>
      ) : subTab === 'pg_mvcc' && isPG ? (
        <>
          <section className="card">
            <div className="card-head">
              <div>
                <h2 className="card-title">{t('docViews.pgMvccTitle', { name: conn.name })}</h2>
                <div className="card-sub">{storageRep?.postgres?.estimateNote || t('docViews.pgMvccSubFallback')}</div>
              </div>
              <button className="btn sm" onClick={() => void loadDeepStorage()} disabled={loadingStorage}>
                <Icon name="refresh" size={13} />
                {loadingStorage ? t('docViews.collectingBtn') : t('docViews.refreshXidBloatBtn')}
              </button>
            </div>

            {storageRep?.postgres?.degraded && (
              <div className="notice" style={{ marginBottom: 10 }}>
                <Icon name="warning" size={14} />
                <span>{storageRep.postgres.warnings?.join(' ')}</span>
              </div>
            )}

            {storageRep?.postgres && (
              <div className="kpi-grid">
                <div className="kpi">
                  <div className="kpi-label">{t('docViews.kpiXidAge')}</div>
                  <div
                    className="kpi-value"
                    style={{
                      color:
                        storageRep.postgres.xidLevel === 'danger'
                          ? 'var(--danger)'
                          : storageRep.postgres.xidLevel === 'warn'
                            ? 'var(--warn)'
                            : undefined,
                    }}
                  >
                    {storageRep.postgres.hardLimitPct.toFixed(1)}%
                  </div>
                  <div className="card-sub">
                    {t('docViews.kpiXidSub', { age: formatCount(storageRep.postgres.xidAge), pct: storageRep.postgres.freezeMaxPct.toFixed(0) })}
                  </div>
                </div>
                <div className="kpi">
                  <div className="kpi-label">{t('docViews.kpiDeadTuples')}</div>
                  <div className="kpi-value">{formatCount(storageRep.postgres.totalDeadTuples)}</div>
                </div>
                <div className="kpi">
                  <div className="kpi-label">{t('docViews.kpiEstBloat')}</div>
                  <div className="kpi-value">{formatBytes(storageRep.postgres.totalEstBloatBytes)}</div>
                </div>
                <div className="kpi">
                  <div className="kpi-label">Autovacuum Workers</div>
                  <div className="kpi-value">
                    {storageRep.postgres.activeAutovacuum} / {storageRep.postgres.autovacuumMaxWorkers}
                  </div>
                </div>
              </div>
            )}
          </section>

          <section className="card">
            <div className="card-head">
              <div>
                <h2 className="card-title">{t('docViews.xminBlockersTitle')}</h2>
                <div className="card-sub">{t('docViews.xminBlockersSub')}</div>
              </div>
            </div>
            {(storageRep?.postgres?.xminBlockers?.length ?? 0) === 0 ? (
              <div className="empty-state" style={{ minHeight: 110 }}>
                <Icon name="check" size={20} />
                <div className="big">{t('docViews.noBlockersEmpty')}</div>
              </div>
            ) : (
              <table className="table">
                <thead>
                  <tr>
                    <th>{t('docViews.colBlockerKind')}</th>
                    <th>{t('docViews.colBlockerId')}</th>
                    <th className="num">{t('docViews.colXminAge')}</th>
                    <th>{t('docViews.colHintDetail')}</th>
                    <th>{t('docViews.colActions')}</th>
                  </tr>
                </thead>
                <tbody>
                  {storageRep!.postgres!.xminBlockers.map((b, i) => (
                    <tr key={`${b.kind}-${b.id}-${i}`}>
                      <td><span className={`tag ${i === 0 ? 'warn' : ''}`}>{b.kind}{i === 0 ? t('docViews.culpritSuffix') : ''}</span></td>
                      <td className="mono">{b.id}{b.user ? ` (${b.user})` : ''}</td>
                      <td className="num mono">{formatCount(b.xminAge)}</td>
                      <td style={{ fontSize: 12 }}>
                        <div>{b.actionHint}</div>
                        {b.detail && <div className="mono muted">{b.detail}</div>}
                      </td>
                      <td>
                        <div style={{ display: 'flex', gap: 4 }}>
                          {b.kind === 'slot' && (
                            <button className="btn sm danger" onClick={() => void handleDropSlotFromBloat(b.id)}>{t('docViews.dropSlotPlanBtn')}</button>
                          )}
                          {b.fixSql && (
                            <button className="btn sm" onClick={() => onCopy(b.fixSql!, t('docViews.copiedFixSqlWhat'))}>{t('docViews.copySqlBtn')}</button>
                          )}
                        </div>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            )}
          </section>

          <section className="card">
            <div className="card-head">
              <div>
                <h2 className="card-title">{t('docViews.tableBloatTitle')}</h2>
                <div className="card-sub">{t('docViews.tableBloatSub')}</div>
              </div>
              <button className="btn sm" onClick={() => void handleRefreshVacProgress()}>
                {t('docViews.refreshVacProgBtn', { count: vacProg.length })}
              </button>
            </div>
            {vacProg.length > 0 && (
              <div style={{ marginBottom: 12, display: 'flex', flexDirection: 'column', gap: 6 }}>
                {vacProg.map((p) => (
                  <div key={p.pid} className="panel-soft" style={{ padding: '8px 10px', fontSize: 12 }}>
                    <div style={{ display: 'flex', gap: 8 }}>
                      <span className="tag ok">{p.kind}</span>
                      <b className="mono">{p.relation}</b>
                      <span className="muted">{p.phase}</span>
                      <span className="mono" style={{ marginLeft: 'auto' }}>{p.progressPct.toFixed(1)}% ({p.doneBlocks}/{p.totalBlocks}{t('docViews.blocksUnit')})</span>
                    </div>
                  </div>
                ))}
              </div>
            )}
            <table className="table">
              <thead>
                <tr>
                  <th>{t('docViews.thTableName')}</th>
                  <th className="num">{t('docViews.thXidAge')}</th>
                  <th className="num">{t('docViews.thDeadRatio')}</th>
                  <th className="num">{t('docViews.thEstBloat')}</th>
                  <th>{t('docViews.thLastAutovac')}</th>
                  <th>{t('docViews.thMaintCmds')}</th>
                </tr>
              </thead>
              <tbody>
                {(storageRep?.postgres?.tables ?? []).map((tbl) => (
                  <tr key={tbl.relation}>
                    <td className="mono">{tbl.relation}</td>
                    <td className="num mono">{formatCount(tbl.xidAge)}</td>
                    <td className="num mono">{formatCount(tbl.deadTuples)} ({tbl.deadRatioPct.toFixed(1)}%)</td>
                    <td className="num mono" style={{ color: tbl.estBloatBytes > 512 * 1024 ** 2 ? 'var(--warn)' : undefined }}>{formatBytes(tbl.estBloatBytes)}</td>
                    <td className="mono muted" style={{ fontSize: 11.5 }}>{tbl.lastAutovacuum || tbl.lastVacuum || t('docViews.neverLabel')}</td>
                    <td>
                      <div style={{ display: 'flex', gap: 4 }}>
                        <button className="btn sm" onClick={() => onCopy(tbl.vacuumSql, t('docViews.copiedVacuumWhat'))}>VACUUM</button>
                        <button className="btn sm" onClick={() => onCopy(tbl.freezeSql, t('docViews.copiedFreezeWhat'))}>FREEZE</button>
                        <button className="btn sm ghost" onClick={() => onCopy(tbl.repackCommand, t('docViews.copiedRepackWhat'))}>pg_repack</button>
                      </div>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </section>
        </>
      ) : subTab === 'sqlite_wal' && conn.dialect === 'sqlite' ? (
        <>
          <section className="card">
            <div className="card-head">
              <div>
                <h2 className="card-title">{t('docViews.sqliteTitle', { name: conn.name, db: db || 'main' })}</h2>
                <div className="card-sub">
                  {sqliteFile ? t('docViews.sqliteModeSub', { path: sqliteFile.filePath, mode: sqliteFile.effectiveMode, journal: sqliteFile.journalMode }) : t('docViews.loadingStatus')}
                </div>
              </div>
              <button className="btn sm" onClick={() => void loadSQLiteStatus()}>
                <Icon name="refresh" size={13} />
                {t('docViews.refreshFileBtn')}
              </button>
            </div>

            {err && (
              <div className="notice error" style={{ marginBottom: 10 }}>
                <Icon name="error" size={14} />
                {err}
              </div>
            )}
            {sqliteFile?.walWarning && (
              <div className="notice" style={{ marginBottom: 10 }}>
                <Icon name="warning" size={14} />
                {sqliteFile.walWarning}
              </div>
            )}
            {vacuumMsg && (
              <div className="notice ok" style={{ marginBottom: 10 }}>
                <Icon name="check" size={14} />
                {vacuumMsg}
              </div>
            )}

            {sqliteFile && (
              <>
                <div className="kpi-grid">
                  <div className="kpi">
                    <div className="kpi-label">{t('docViews.kpiMainDb')}</div>
                    <div className="kpi-value">{formatBytes(sqliteFile.mainBytes)}</div>
                    <div className="card-sub">user_version={sqliteFile.userVersion} · mode={sqliteFile.effectiveMode}</div>
                  </div>
                  <div className="kpi">
                    <div className="kpi-label">{t('docViews.kpiWalShm')}</div>
                    <div className="kpi-value">{formatBytes(sqliteFile.walBytes)}</div>
                    <div className="card-sub">-shm {formatBytes(sqliteFile.shmBytes)}</div>
                  </div>
                  <div className="kpi">
                    <div className="kpi-label">{t('docViews.kpiLogicalSize')}</div>
                    <div className="kpi-value">{formatBytes(sqliteFile.logicalBytes)}</div>
                    <div className="card-sub">{sqliteFile.pageSize} B × {sqliteFile.pageCount.toLocaleString(locale)}{t('docViews.pagesUnit')}</div>
                  </div>
                  <div className="kpi">
                    <div className="kpi-label">{t('docViews.kpiFreelist')}</div>
                    <div className="kpi-value">{(sqliteFile.freeRatio * 100).toFixed(1)}%</div>
                    <div className="card-sub">{formatBytes(sqliteFile.freeBytes)} ({sqliteFile.freelistCount.toLocaleString(locale)}{t('docViews.pagesUnit')})</div>
                  </div>
                </div>

                <div style={{ display: 'flex', gap: 12, marginTop: 12, flexWrap: 'wrap', alignItems: 'center' }}>
                  <div style={{ display: 'flex', gap: 6, alignItems: 'center' }}>
                    <select className="select" style={{ width: 130 }} value={checkpointMode} onChange={(e) => setCheckpointMode(e.target.value as typeof checkpointMode)}>
                      <option value="PASSIVE">PASSIVE</option>
                      <option value="FULL">FULL</option>
                      <option value="RESTART">RESTART</option>
                      <option value="TRUNCATE">TRUNCATE</option>
                    </select>
                    <button className="btn sm" disabled={conn.readOnly} onClick={() => void handleCheckpoint()}>
                      {t('docViews.runCheckpointBtn')}
                    </button>
                    {checkpointRes && (
                      <span className="mono muted" style={{ fontSize: 11.5 }}>
                        {t('docViews.checkpointResult', { busy: checkpointRes.busy, log: checkpointRes.log, checkpointed: checkpointRes.checkpointed })}
                      </span>
                    )}
                  </div>

                  <div style={{ display: 'flex', gap: 6, alignItems: 'center', marginLeft: 'auto' }}>
                    <input
                      className="field mono"
                      style={{ width: 220 }}
                      placeholder={t('docViews.vacuumDestPlaceholder')}
                      value={vacuumDest}
                      onChange={(e) => setVacuumDest(e.target.value)}
                    />
                    <button className="btn sm primary" disabled={!vacuumDest.trim()} onClick={() => void handleVacuumInto()}>
                      {t('docViews.vacuumIntoBtn')}
                    </button>
                  </div>
                </div>
              </>
            )}
          </section>

          <section className="card">
            <div className="card-head">
              <div>
                <h2 className="card-title">{t('docViews.dbstatTitle')}</h2>
                <div className="card-sub">{t('docViews.dbstatSub')}</div>
              </div>
              <button className="btn sm primary" disabled={dbstatRunning} onClick={() => void handleDbstat()}>
                <Icon name="refresh" size={13} />
                {dbstatRunning ? t('docViews.scanningBtn') : t('docViews.runDbstatBtn')}
              </button>
            </div>
            {dbstatRows.length === 0 ? (
              <div className="muted" style={{ fontSize: 12, padding: '12px 0' }}>
                {t('docViews.dbstatIdlePrompt')}
              </div>
            ) : (
              <table className="table">
                <thead>
                  <tr>
                    <th>{t('docViews.colObjBtree')}</th>
                    <th>{t('docViews.colType')}</th>
                    <th className="num">{t('docViews.colTotalPages')}</th>
                    <th className="num">{t('docViews.colPageBreakdown')}</th>
                    <th className="num">{t('docViews.colTotalSize')}</th>
                    <th className="num">{t('docViews.colFillRatio')}</th>
                    <th className="num">{t('docViews.colOverflowRatio')}</th>
                  </tr>
                </thead>
                <tbody>
                  {dbstatRows.map((r) => (
                    <tr key={r.name}>
                      <td className="mono">{r.name}</td>
                      <td><span className="tag">{r.objType}</span></td>
                      <td className="num mono">{r.totalPages.toLocaleString(locale)}</td>
                      <td className="num mono muted">
                        {r.leafPages} / {r.interiorPages} / <span style={{ color: r.highOverflow ? 'var(--warn)' : undefined }}>{r.overflowPages}</span>
                      </td>
                      <td className="num mono">{formatBytes(r.totalBytes)}</td>
                      <td className="num mono">{(r.fillRatio * 100).toFixed(1)}%</td>
                      <td className="num mono">
                        <span style={{ color: r.highOverflow ? 'var(--warn)' : undefined, fontWeight: r.highOverflow ? 600 : undefined }}>
                          {(r.overflowRatio * 100).toFixed(1)}%{r.highOverflow ? ' ⚠' : ''}
                        </span>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            )}
          </section>
        </>
      ) : subTab === 'mongo_wt' && isMongo ? (
        <>
          <section className="card">
            <div className="card-head">
              <div>
                <h2 className="card-title">{t('docViews.mongoWtTitle', { name: conn.name })}</h2>
                <div className="card-sub">
                  {t('docViews.mongoWtSub', { topo: storageRep?.mongo?.topology || 'unknown', source: storageRep?.mongo?.ticketSource || 'wiredTiger' })}
                </div>
              </div>
              <button className="btn sm" onClick={() => void loadDeepStorage()} disabled={loadingStorage}>
                <Icon name="refresh" size={13} />
                {loadingStorage ? t('docViews.collectingBtn') : t('docViews.refreshWtBtn')}
              </button>
            </div>

            {storageRep?.mongo?.warnings?.map((w, i) => (
              <div key={i} className="notice" style={{ marginBottom: 10 }}>
                <Icon name="warning" size={14} />
                <span>{w}</span>
              </div>
            ))}

            {storageRep?.mongo && (
              <div className="kpi-grid">
                <div className="kpi">
                  <div className="kpi-label">{t('docViews.kpiWtDirty')}</div>
                  <div
                    className="kpi-value"
                    style={{
                      color:
                        storageRep.mongo.dirtyPct >= storageRep.mongo.evictionTriggerPct
                          ? 'var(--danger)'
                          : storageRep.mongo.dirtyPct >= storageRep.mongo.evictionTriggerPct * 0.75
                            ? 'var(--warn)'
                            : undefined,
                    }}
                  >
                    {storageRep.mongo.dirtyPct.toFixed(1)}%
                  </div>
                  <div className="card-sub">
                    {t('docViews.kpiWtDirtySub', { dirty: formatBytes(storageRep.mongo.cacheDirtyBytes), max: formatBytes(storageRep.mongo.cacheMaxBytes), trigger: storageRep.mongo.evictionTriggerPct })}
                  </div>
                </div>
                <div className="kpi">
                  <div className="kpi-label">Execution Tickets (Read / Write)</div>
                  <div className="kpi-value">
                    {storageRep.mongo.readTicketsAvail} / {storageRep.mongo.writeTicketsAvail}
                  </div>
                  <div className="card-sub">
                    {t('docViews.kpiTicketsCapSub', { read: storageRep.mongo.readTicketsTotal, write: storageRep.mongo.writeTicketsTotal })}
                  </div>
                </div>
                <div className="kpi">
                  <div className="kpi-label">{t('docViews.kpiOplogWindow')}</div>
                  <div
                    className="kpi-value"
                    style={{
                      color:
                        storageRep.mongo.oplogWindowHours > 0 && storageRep.mongo.oplogWindowHours < 4
                          ? 'var(--danger)'
                          : storageRep.mongo.oplogWindowHours > 0 && storageRep.mongo.oplogWindowHours < 24
                            ? 'var(--warn)'
                            : undefined,
                    }}
                  >
                    {storageRep.mongo.oplogWindowHours > 0 ? `${storageRep.mongo.oplogWindowHours.toFixed(1)} h` : '—'}
                  </div>
                  <div className="card-sub">
                    {t('docViews.kpiOplogUsedSub', { used: formatBytes(storageRep.mongo.oplogUsedBytes), max: formatBytes(storageRep.mongo.oplogMaxBytes) })}
                  </div>
                </div>
                <div className="kpi">
                  <div className="kpi-label">{t('docViews.kpiBalancer')}</div>
                  <div className="kpi-value" style={{ fontSize: 16 }}>
                    {storageRep.mongo.balancerEnabled ? t('docViews.enabledLabel') : t('docViews.disabledLabel')} {storageRep.mongo.balancerState ? `(${storageRep.mongo.balancerState})` : ''}
                  </div>
                  <div className="card-sub">
                    {t('docViews.balancerSub', { win: storageRep.mongo.activeWindow || t('docViews.allDayLabel'), ratio: Math.max(0, ...(storageRep.mongo.shardedCollections ?? []).map((c) => c.skewRatio)).toFixed(2) })}
                  </div>
                </div>
              </div>
            )}
          </section>

          <section className="card">
            <div className="card-head">
              <div>
                <h2 className="card-title">{t('docViews.shardedDistTitle')}</h2>
                <div className="card-sub">{t('docViews.shardedDistSub')}</div>
              </div>
            </div>
            {(storageRep?.mongo?.shardedCollections ?? []).length === 0 ? (
              <div className="muted" style={{ fontSize: 12, padding: '12px 0' }}>
                {t('docViews.noShardedCollsEmpty')}
              </div>
            ) : (
              (storageRep?.mongo?.shardedCollections ?? []).map((sc) => (
                <div key={sc.namespace} style={{ marginBottom: 14 }}>
                  <div style={{ display: 'flex', alignItems: 'center', gap: 8, marginBottom: 6, flexWrap: 'wrap' }}>
                    <b className="mono">{sc.namespace}</b>
                    <span className="tag">Shard Key: {sc.shardKey}</span>
                    <span className={`tag ${sc.skewRatio >= 2 ? 'warn' : 'ok'}`}>Max/Median: {sc.skewRatio.toFixed(2)}x</span>
                    {sc.totalJumbo > 0 && <span className="tag danger">{t('docViews.jumboChunkBadge', { count: sc.totalJumbo })}</span>}
                  </div>
                  <table className="table">
                    <thead>
                      <tr>
                        <th>Shard</th>
                        <th className="num">{t('docViews.colActualDataBytes')}</th>
                        <th className="num">{t('docViews.colRelMedian')}</th>
                        <th className="num">{t('docViews.colChunkCountRef')}</th>
                        <th className="num">Jumbo Chunks</th>
                      </tr>
                    </thead>
                    <tbody>
                      {sc.shards.map((st) => (
                        <tr key={st.shardName}>
                          <td className="mono">{st.shardName}</td>
                          <td className="num mono">{formatBytes(st.dataBytes)}</td>
                          <td className="num mono" style={{ color: st.skewFactor >= 2 ? 'var(--warn)' : undefined }}>
                            {st.skewFactor.toFixed(2)}x
                          </td>
                          <td className="num mono muted">{st.chunkCount.toLocaleString(locale)}</td>
                          <td className="num">
                            {st.jumboCount > 0 ? <span className="tag danger">{st.jumboCount}</span> : <span className="muted">0</span>}
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              ))
            )}
          </section>
        </>
      ) : subTab === 'redis_mem' && isRedis ? (() => {
        const keyspaceList = storageRep?.redis?.keyspace ?? [];
        const hasActiveDbInKeyspace = keyspaceList.some((k) => k.db === redisDb);
        const dbPills = hasActiveDbInKeyspace
          ? keyspaceList
          : [{ db: redisDb, keys: 0, expires: 0, avgTtlMs: 0 }, ...keyspaceList];
        const activeDbStat = dbPills.find((k) => k.db === redisDb);
        const totalDbKeys = activeDbStat?.keys ?? 0;
        const profBusy = Boolean(curSlot.profJob && (curSlot.profJob.state === 'running' || curSlot.profJob.state === 'queued'));
        const bigBusy = Boolean(curSlot.bigJob && (curSlot.bigJob.state === 'running' || curSlot.bigJob.state === 'queued'));
        const anyBusy = profBusy || bigBusy;
        const unifiedBusy = bigBusy && (curSlot.bigJobPattern ?? '*') === '*';
        const renderRedisJobLabel = (job: Job | null): string => {
          if (job && typeof job.progress === 'number' && job.progress >= 0) {
            const pct = Math.min(99, Math.max(0, Math.round(job.progress * 100)));
            return t('docViews.redisScanningProgress', { pct });
          }
          return t('docViews.redisScanningBtn');
        };
        const profSub = curSlot.prof
          ? totalDbKeys > 0
            ? t('docViews.redisCoverageSub', {
                sampled: curSlot.prof.sampledKeys.toLocaleString(locale),
                total: totalDbKeys.toLocaleString(locale),
                pct: Math.min(100, (curSlot.prof.sampledKeys * 100) / totalDbKeys).toFixed(1),
                size: formatBytes(curSlot.prof.totalBytes),
                ms: curSlot.prof.durationMs,
              })
            : t('docViews.redisSampledSub', {
                sampled: curSlot.prof.sampledKeys.toLocaleString(locale),
                size: formatBytes(curSlot.prof.totalBytes),
                ms: curSlot.prof.durationMs,
              })
          : 'SCAN + pipeline MEMORY USAGE / PTTL';
        const bigRows = redisRankBy === 'length' ? (curSlot.big?.topByLength ?? []) : (curSlot.big?.topByBytes ?? []);
        const redisErr = err || curSlot.err;

        return (
        <>
          {redisErr && (
            <div className="notice error" style={{ marginBottom: 10 }}>
              <Icon name="error" size={14} />
              {redisErr}
            </div>
          )}
          <section className="card">
            <div className="card-head">
              <div>
                <h2 className="card-title">{t('docViews.redisMemTitle', { name: conn.name })}</h2>
                <div className="card-sub">{t('docViews.redisMemSub')}</div>
              </div>
              <button className="btn sm" onClick={() => void loadDeepStorage()} disabled={loadingStorage}>
                <Icon name="refresh" size={13} />
                {loadingStorage ? t('docViews.collectingBtn') : t('docViews.redisRefreshMemBtn')}
              </button>
            </div>
            {storageRep?.redis && (
              <div className="kpi-grid">
                <div className="kpi">
                  <div className="kpi-label">{t('docViews.kpiUsedMem')}</div>
                  <div className="kpi-value">{formatBytes(storageRep.redis.usedMemoryBytes)}</div>
                  <div className="card-sub">maxmemory {storageRep.redis.maxMemoryBytes > 0 ? formatBytes(storageRep.redis.maxMemoryBytes) : '∞'} · {storageRep.redis.maxMemoryPolicy || 'noeviction'}</div>
                </div>
                <div className="kpi">
                  <div className="kpi-label">{t('docViews.kpiFragRatio')}</div>
                  <div className="kpi-value" style={{ color: storageRep.redis.fragmentationRatio > 1.5 ? 'var(--warn)' : undefined }}>
                    {storageRep.redis.fragmentationRatio.toFixed(2)}
                  </div>
                  <div className="card-sub">RSS {formatBytes(storageRep.redis.usedMemoryRssBytes)}</div>
                </div>
                <div className="kpi">
                  <div className="kpi-label">{t('docViews.kpiHitRate')}</div>
                  <div className="kpi-value">{storageRep.redis.hitRatePct.toFixed(1)}%</div>
                  <div className="card-sub">{formatCount(storageRep.redis.keyspaceHits)} hits / {formatCount(storageRep.redis.keyspaceMisses)} miss</div>
                </div>
                <div className="kpi">
                  <div className="kpi-label">{t('docViews.kpiEvictedExpired')}</div>
                  <div className="kpi-value">{formatCount(storageRep.redis.evictedKeys)} / {formatCount(storageRep.redis.expiredKeys)}</div>
                  <div className="card-sub">mode={storageRep.redis.mode}</div>
                </div>
              </div>
            )}
            {dbPills.length > 0 && (
              <div style={{ marginTop: 14 }}>
                <div className="card-sub" style={{ marginBottom: 6, fontWeight: 600 }}>{t('docViews.redisKeyspaceTitle')}</div>
                <div style={{ display: 'flex', flexWrap: 'wrap', gap: 8 }}>
                  {dbPills.map((ks) => {
                    const isActive = ks.db === redisDb;
                    const slotState = redisByDb[ks.db];
                    const slotRunning = Boolean(
                      (slotState?.bigJob && (slotState.bigJob.state === 'running' || slotState.bigJob.state === 'queued')) ||
                        (slotState?.profJob && (slotState.profJob.state === 'running' || slotState.profJob.state === 'queued'))
                    );
                    return (
                      <button
                        key={ks.db}
                        type="button"
                        className={`btn sm ${isActive ? 'primary' : ''}`}
                        onClick={() => onPickDb?.(ks.db)}
                        title={t('docViews.redisKeyspaceMeta', {
                          keys: ks.keys.toLocaleString(locale),
                          expires: ks.expires.toLocaleString(locale),
                        })}
                        style={{ display: 'inline-flex', alignItems: 'center', gap: 6 }}
                      >
                        <span className="mono">{ks.db}</span>
                        <span style={{ opacity: isActive ? 0.92 : 0.72, fontSize: 11.5 }}>
                          {formatCount(ks.keys)} keys
                        </span>
                        {slotRunning && <span className="tag" style={{ padding: '0 4px', fontSize: 10 }}>●</span>}
                      </button>
                    );
                  })}
                </div>
              </div>
            )}
            {(storageRep?.redis?.clusterShards?.length ?? 0) > 0 && (
              <div style={{ marginTop: 14 }}>
                <h3 style={{ fontSize: 12.5, marginBottom: 6 }}>{t('docViews.redisShardsTitle', { count: storageRep!.redis!.clusterShards!.length })}</h3>
                <table className="table">
                  <thead>
                    <tr>
                      <th>Node ID</th>
                      <th>Addr</th>
                      <th>Slots</th>
                      <th className="num">Slot Count</th>
                      <th className="num">Keys</th>
                      <th className="num">Memory</th>
                    </tr>
                  </thead>
                  <tbody>
                    {storageRep!.redis!.clusterShards!.map((sh) => (
                      <tr key={sh.nodeId}>
                        <td className="mono">{sh.nodeId.slice(0, 12)}</td>
                        <td className="mono">{sh.addr}</td>
                        <td className="mono">{sh.slots}</td>
                        <td className="num mono">{sh.slotCount.toLocaleString(locale)}</td>
                        <td className="num mono">{sh.keys.toLocaleString(locale)}</td>
                        <td className="num mono">{sh.usedBytes > 0 ? formatBytes(sh.usedBytes) : '—'}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </section>

          <div className="panel-soft" style={{ padding: '10px 12px', display: 'flex', flexWrap: 'wrap', alignItems: 'center', gap: 8 }}>
            <span className="tag rule mono">
              {t('docViews.redisActiveDbLabel')}: {redisDb}
              {totalDbKeys > 0 ? ` (${formatCount(totalDbKeys)})` : ''}
            </span>
            <input
              className="field mono"
              style={{ flex: '1 1 200px', minWidth: 160, height: 28, fontSize: 12 }}
              value={curPattern}
              placeholder={t('docViews.redisPatternPlaceholder')}
              onChange={(e) => setRedisPatternByDb((prev) => ({ ...prev, [redisDb]: e.target.value }))}
            />
            {curPattern.trim() !== '*' && (
              <button
                type="button"
                className="btn sm ghost"
                onClick={() => setRedisPatternByDb((prev) => ({ ...prev, [redisDb]: '*' }))}
              >
                {t('docViews.redisResetPatternBtn')}
              </button>
            )}
            <select
              className="field"
              style={{ width: 'auto', height: 28, fontSize: 12 }}
              value={redisBudget}
              onChange={(e) => setRedisBudget(Number(e.target.value))}
            >
              {[5000, 10000, 25000, 50000].map((n) => (
                <option key={n} value={n}>
                  {t('docViews.redisBudgetOption', { count: n.toLocaleString(locale) })}
                </option>
              ))}
            </select>
            <button
              type="button"
              className="btn sm primary"
              disabled={anyBusy}
              onClick={() => void handleRedisBigKeys()}
            >
              <Icon name="search" size={13} />
              {anyBusy
                ? renderRedisJobLabel(curSlot.bigJob ?? curSlot.profJob)
                : t('docViews.redisScanUnifiedBtn')}
            </button>
            {anyBusy && (
              <button
                type="button"
                className="btn sm danger"
                onClick={() => void handleStopRedisJob(curSlot.bigJob ?? curSlot.profJob)}
              >
                <Icon name="stop" size={12} />
                {t('docViews.redisStopScanBtn')}
              </button>
            )}
          </div>

          <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(360px, 1fr))', gap: 14 }}>
            <section className="card">
              <div className="card-head">
                <div>
                  <h2 className="card-title">{t('docViews.redisPrefixProfTitle')}</h2>
                  <div className="card-sub">{profSub}</div>
                </div>
                <div style={{ display: 'flex', gap: 6, alignItems: 'center' }}>
                  {(profBusy || unifiedBusy) && (
                    <button
                      type="button"
                      className="btn sm danger"
                      onClick={() => void handleStopRedisJob(profBusy ? curSlot.profJob : curSlot.bigJob)}
                    >
                      <Icon name="stop" size={12} />
                      {t('docViews.redisStopScanBtn')}
                    </button>
                  )}
                  <button className="btn sm primary" disabled={profBusy || unifiedBusy} onClick={() => void handleRedisProfile()}>
                    <Icon name="layers" size={13} />
                    {profBusy
                      ? renderRedisJobLabel(curSlot.profJob)
                      : unifiedBusy
                        ? renderRedisJobLabel(curSlot.bigJob)
                        : t('docViews.redisRunProfBtn')}
                  </button>
                </div>
              </div>
              {curSlot.prof && (
                <table className="table">
                  <thead>
                    <tr>
                      <th>Prefix</th>
                      <th className="num">Keys</th>
                      <th className="num">Memory</th>
                      <th className="num">No TTL</th>
                    </tr>
                  </thead>
                  <tbody>
                    {curSlot.prof.prefixes.length === 0 ? (
                      <tr>
                        <td colSpan={4} className="muted" style={{ textAlign: 'center', padding: 12 }}>—</td>
                      </tr>
                    ) : (
                      curSlot.prof.prefixes.slice(0, 15).map((p) => (
                        <tr
                          key={p.prefix}
                          title={p.prefix === '(root)' ? undefined : t('docViews.redisDrillPrefixTip', { prefix: p.prefix })}
                          style={{ cursor: p.prefix === '(root)' ? 'default' : 'pointer' }}
                          onClick={() => {
                            if (p.prefix === '(root)' || bigBusy) return;
                            setRedisPatternByDb((prev) => ({ ...prev, [redisDb]: p.prefix }));
                            void handleRedisBigKeys(p.prefix);
                          }}
                        >
                          <td className="mono">{p.prefix}</td>
                          <td className="num mono">{p.sampledKeys.toLocaleString(locale)}</td>
                          <td className="num mono">{formatBytes(p.memoryBytes)}</td>
                          <td className="num mono">{p.noTtlCount.toLocaleString(locale)}</td>
                        </tr>
                      ))
                    )}
                  </tbody>
                </table>
              )}
            </section>

            <section className="card">
              <div className="card-head">
                <div>
                  <h2 className="card-title">{t('docViews.redisBigKeyTitle')}</h2>
                  <div className="card-sub">
                    {curSlot.big
                      ? t('docViews.redisBigSampledSub', {
                          sampled: curSlot.big.sampledKeys.toLocaleString(locale),
                          pattern: curSlot.big.pattern || '*',
                          ms: curSlot.big.durationMs,
                        })
                      : 'Top-N keys by bytes & cardinality'}
                  </div>
                </div>
                <div style={{ display: 'flex', gap: 6, alignItems: 'center' }}>
                  <div style={{ display: 'inline-flex', border: '1px solid var(--border)', borderRadius: 6, overflow: 'hidden' }}>
                    <button
                      type="button"
                      className={`btn sm ${redisRankBy === 'bytes' ? 'primary' : 'ghost'}`}
                      style={{ border: 0, borderRadius: 0 }}
                      onClick={() => setRedisRankBy('bytes')}
                    >
                      {t('docViews.redisRankBytes')}
                    </button>
                    <button
                      type="button"
                      className={`btn sm ${redisRankBy === 'length' ? 'primary' : 'ghost'}`}
                      style={{ border: 0, borderRadius: 0 }}
                      onClick={() => setRedisRankBy('length')}
                    >
                      {t('docViews.redisRankLength')}
                    </button>
                  </div>
                  {bigBusy && (
                    <button
                      type="button"
                      className="btn sm danger"
                      onClick={() => void handleStopRedisJob(curSlot.bigJob)}
                    >
                      <Icon name="stop" size={12} />
                      {t('docViews.redisStopScanBtn')}
                    </button>
                  )}
                  <button className="btn sm primary" disabled={bigBusy} onClick={() => void handleRedisBigKeys()}>
                    <Icon name="search" size={13} />
                    {bigBusy ? renderRedisJobLabel(curSlot.bigJob) : t('docViews.redisScanBigBtn')}
                  </button>
                </div>
              </div>
              {curSlot.big && (
                <table className="table">
                  <thead>
                    <tr>
                      <th>Key</th>
                      <th>Type</th>
                      <th className="num">Bytes</th>
                      <th className="num">Len</th>
                      <th>TTL</th>
                      <th className="num">Slot</th>
                    </tr>
                  </thead>
                  <tbody>
                    {bigRows.length === 0 ? (
                      <tr>
                        <td colSpan={6} className="muted" style={{ textAlign: 'center', padding: 12 }}>—</td>
                      </tr>
                    ) : (
                      bigRows.slice(0, 15).map((it) => (
                        <tr
                          key={it.key}
                          onClick={() => onOpenRedisKey?.(it.key, redisDb)}
                          title={onOpenRedisKey ? t('docViews.redisOpenBigKeyTip', { key: it.key }) : undefined}
                          style={{ cursor: onOpenRedisKey ? 'pointer' : undefined }}
                        >
                          <td className="mono">
                            {it.key}
                            {onOpenRedisKey && <span style={{ color: 'var(--accent-text)', marginLeft: 4 }}>↗</span>}
                          </td>
                          <td><span className="tag">{it.type}</span></td>
                          <td className="num mono">{formatBytes(it.memoryBytes)}</td>
                          <td className="num mono">{it.length.toLocaleString(locale)}</td>
                          <td>
                            {it.pttlMs < 0 ? (
                              <span className="tag warn">{t('docViews.redisTtlPermanent')}</span>
                            ) : (
                              <span className="mono muted">{formatRedisPttl(it.pttlMs, t('docViews.redisTtlPermanent'))}</span>
                            )}
                          </td>
                          <td className="num mono">#{it.slot}</td>
                        </tr>
                      ))
                    )}
                  </tbody>
                </table>
              )}
            </section>
          </div>
        </>
        );
      })() : (
        <>
      <section className="card">
        <div className="card-head">
          <div>
            <h2 className="card-title">{t('docViews.capSnapshotTitle', { conn: conn.name, db })}</h2>
            <div className="card-sub">
              {snap
                ? t('docViews.capCollectedSub', { at: new Date(snap.collectedAt).toLocaleString(locale), sec: snap.durationSec })
                : t('docViews.capNotCollectedSub')}
            </div>
          </div>
          <button className="btn primary" onClick={handleCollect} disabled={collecting}>
            <Icon name="refresh" size={14} />
            {collecting ? t('docViews.collectingBtn') : t('docViews.captureSnapshotBtn')}
          </button>
        </div>

        {err && (
          <div className="notice error" style={{ marginBottom: 10 }}>
            <Icon name="error" size={14} />
            {err}
          </div>
        )}
        {snap?.warnings?.map((w, i) => (
          <div key={i} className="notice" style={{ marginBottom: 10 }}>
            <Icon name="warning" size={14} />
            {w}
          </div>
        ))}

        {snap && (
          <>
            <div className="kpi-grid">
              <div className="kpi">
                <div className="kpi-label">{t('docViews.kpiPhysicalLogical')}</div>
                <div className="kpi-value">
                  {snap.totalTables.toLocaleString(locale)} / {snap.totalGroups}
                </div>
              </div>
              <div className="kpi">
                <div className="kpi-label">{t('docViews.kpiTotalSize')}</div>
                <div className="kpi-value">{formatBytes(data + index)}</div>
                <div className="card-sub">24h {formatDelta(snap.delta24hBytes)} · 7d {formatDelta(snap.delta7dBytes)}</div>
              </div>
              <div className="kpi">
                <div className="kpi-label">{t('docViews.kpiMaxShard')}</div>
                <div className="kpi-value">{formatBytes(maxShard)}</div>
              </div>
              <div className="kpi">
                <div className="kpi-label">{t('docViews.kpiFreeSpace')}</div>
                <div className="kpi-value">{formatBytes(free)}</div>
              </div>
            </div>
            <div className="seg-bar" role="img" aria-label={t('docViews.diskCompAria')}>
              {segs.map((s) => (
                <div key={s.label} style={{ width: `${(s.v / all) * 100}%`, background: s.color }} title={`${s.label} ${formatBytes(s.v)}`} />
              ))}
            </div>
            <div className="seg-legend">
              {segs.map((s) => (
                <span key={s.label}>
                  <i style={{ background: s.color }} />
                  {s.label} {formatBytes(s.v)}
                </span>
              ))}
            </div>
          </>
        )}
      </section>

      {!demoMode && (
        <section className="card">
          <div className="card-head">
            <h2 className="card-title">{t('docViews.trend7dTitle')}</h2>
            <span className="card-sub">{t('docViews.trend7dSub')}</span>
          </div>
          <TrendSparkline points={history} />
        </section>
      )}

      {snap && (
        <>
          <section className="card">
            <div className="card-head">
              <h2 className="card-title">{t('docViews.groupRankTitle')}</h2>
              <span className="card-sub">{t('docViews.groupRankSub')}</span>
            </div>
            <table className="table">
              <thead>
                <tr>
                  <th>{t('docViews.colTableGroup')}</th>
                  <th className="num">{t('docViews.colShards')}</th>
                  <th className="num">{t('docViews.colEstRows')}</th>
                  <th className="num">{t('docViews.colDataSize')}</th>
                  <th className="num">{t('docViews.colIndexSize')}</th>
                  <th className="num">{t('docViews.colSkewRatio')}</th>
                </tr>
              </thead>
              <tbody>
                {(snap.groups ?? []).slice(0, 60).map((g) => {
                  const isOpen = expandedGroup === g.groupKey;
                  const ratio = g.skew?.skewRatio;
                  return (
                    <Fragment key={g.groupKey}>
                      <tr
                        style={{ cursor: g.tableCount > 1 ? 'pointer' : undefined }}
                        onClick={() => g.tableCount > 1 && setExpandedGroup(isOpen ? null : g.groupKey)}
                      >
                        <td className="mono">
                          {g.tableCount > 1 ? (isOpen ? '▾ ' : '▸ ') : ''}
                          {g.groupKey}
                        </td>
                        <td className="num">{g.tableCount.toLocaleString(locale)}</td>
                        <td className="num">{formatCount(g.estimatedRows)}</td>
                        <td className="num">{formatBytes(g.dataBytes)}</td>
                        <td className="num">{formatBytes(g.indexBytes)}</td>
                        <td className="num">
                          {ratio !== undefined ? (
                            <span style={{ color: ratio >= 4 ? 'var(--warn)' : undefined }}>{ratio.toFixed(1)}×</span>
                          ) : (
                            '—'
                          )}
                        </td>
                      </tr>
                      {isOpen && g.topShards && (
                        <tr key={`${g.groupKey}-skew`}>
                          <td colSpan={6} style={{ background: 'var(--panel-2)', padding: '10px 14px' }}>
                            <div className="card-sub" style={{ marginBottom: 8 }}>
                              {t('docViews.skewDetailSummary', {
                                maxTable: g.skew?.maxTable ?? '',
                                maxBytes: formatBytes(g.skew?.maxBytes ?? 0),
                                median: formatBytes(g.skew?.medianBytes ?? 0),
                                min: formatBytes(g.skew?.minBytes ?? 0),
                              })}
                            </div>
                            {g.topShards.map((sh) => {
                              const sz = sh.dataBytes + sh.indexBytes;
                              const pct = Math.max(2, Math.round((sz / Math.max(1, g.skew?.maxBytes ?? sz)) * 100));
                              return (
                                <div key={sh.table} style={{ display: 'grid', gridTemplateColumns: 'minmax(120px, 240px) minmax(60px, 1fr) 80px 80px', gap: 10, alignItems: 'center', marginBottom: 5, fontSize: 12 }}>
                                  <span className="mono" style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>{sh.table}</span>
                                  <div style={{ height: 7, background: 'var(--border)', borderRadius: 4, overflow: 'hidden' }}>
                                    <div style={{ width: `${pct}%`, height: '100%', background: pct > 80 ? 'var(--warn-solid)' : 'var(--accent-hi)' }} />
                                  </div>
                                  <span className="mono" style={{ textAlign: 'right', whiteSpace: 'nowrap' }}>{formatBytes(sz)}</span>
                                  <span className="muted" style={{ textAlign: 'right', whiteSpace: 'nowrap' }}>{formatCount(sh.estimatedRows)}{t('docViews.rowsUnit')}</span>
                                </div>
                              );
                            })}
                          </td>
                        </tr>
                      )}
                    </Fragment>
                  );
                })}
              </tbody>
            </table>
          </section>

          {snap.reclaimableTop && snap.reclaimableTop.length > 0 && (
            <section className="card">
              <div className="card-head">
                <h2 className="card-title">{t('docViews.reclaimableTopTitle')}</h2>
                <span className="card-sub">{t('docViews.reclaimableTopSub')}</span>
              </div>
              <table className="table">
                <thead>
                  <tr>
                    <th>{t('docViews.thTableName')}</th>
                    <th className="num">{t('docViews.colTableSpaceFile')}</th>
                    <th className="num">{t('docViews.colReclaimableFree')}</th>
                    <th>{t('docViews.colMaintSql')}</th>
                  </tr>
                </thead>
                <tbody>
                  {snap.reclaimableTop.map((r) => (
                    <tr key={`${r.schema}.${r.table}`}>
                      <td className="mono">{r.table}</td>
                      <td className="num">{formatBytes(r.fileBytes)}</td>
                      <td className="num" style={{ color: 'var(--warn)' }}>{formatBytes(r.freeBytes)}</td>
                      <td>
                        <button className="btn sm" onClick={() => onCopy(r.maintenanceSql, t('docViews.copiedMaintSqlWhat', { table: r.table }))}>
                          <Icon name="copy" size={12} />
                          {t('docViews.copyMaintSqlBtn')}
                        </button>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </section>
          )}

          <section className="card">
            <div className="card-head">
              <h2 className="card-title">{t('docViews.roHealthTitle')}</h2>
              <span className="card-sub">{t('docViews.roHealthSub')}</span>
            </div>
            <div style={{ display: 'flex', flexDirection: 'column', gap: 8 }}>
              {(snap.diagnostics ?? []).map((d) => (
                <div key={d.id} className={`notice ${d.severity === 'ok' ? 'ok' : d.severity === 'crit' ? 'error' : ''}`}>
                  <Icon name={d.severity === 'ok' ? 'check' : 'warning'} size={14} />
                  <div>
                    <b>{d.title}</b>: {d.summary}
                    {d.samples && d.samples.length > 0 && (
                      <div className="mono muted" style={{ fontSize: 11.5, marginTop: 2 }}>
                        {t('docViews.samplesPrefix')} {d.samples.slice(0, 5).join(', ')}
                      </div>
                    )}
                  </div>
                </div>
              ))}
            </div>
          </section>
        </>
      )}
        </>
      )}

      {activePlan && (
        <ChangePlanBar
          plan={activePlan}
          connName={conn.name}
          readOnly={conn.readOnly}
          demoMode={demoMode}
          onOpenInEditor={(sql, title) => (onOpenSql ? onOpenSql(sql, title, false) : onCopy(sql, t('docViews.copiedScriptWhat')))}
          onJobTrack={onJobTrack}
          onApplied={() => {
            setActivePlan(null);
            void loadDeepStorage();
          }}
          onClear={() => setActivePlan(null)}
        />
      )}
      {confirmReq && <ConfirmDialog req={confirmReq} onClose={() => setConfirmReq(null)} />}
    </div>
  );
}

function getDefaultRuleYaml(): string {
  return getT()('docViews.defaultRuleYaml');
}

function enrichDemoInspection(base: PackInspection, db: string): PackInspection {
  const demoGroups = groupsFor(db);
  if (!demoGroups.length || base.totalTables > 0) return base;
  const compiled = base.rules.map((r) => {
    try {
      return r.groupPattern ? new RegExp(r.groupPattern) : null;
    } catch {
      return null;
    }
  });
  const counts = base.rules.map(() => 0);
  const samples = base.rules.map<string[]>(() => []);
  let totalTables = 0;
  let matchedTables = 0;
  let unmatchedShardedGroups = 0;
  let unmatchedShardedTables = 0;

  for (const g of demoGroups) {
    totalTables += g.count;
    const shList = physicalNames(g);
    let hitIdx = -1;
    for (let i = 0; i < compiled.length; i++) {
      const re = compiled[i];
      if (re && re.test(g.templateName)) {
        hitIdx = i;
        break;
      }
    }
    if (hitIdx >= 0) {
      counts[hitIdx] += g.count;
      matchedTables += g.count;
      for (const s of shList.slice(0, 4)) {
        if (samples[hitIdx].length < 4) samples[hitIdx].push(s);
      }
    } else if (g.count > 1) {
      unmatchedShardedGroups++;
      unmatchedShardedTables += g.count;
    }
  }

  return {
    ...base,
    totalTables,
    matchedTables,
    unmatchedShardedGroups,
    unmatchedShardedTables,
    rules: base.rules.map((r, i) => ({
      ...r,
      matchedCount: counts[i],
      sampleTables: samples[i],
    })),
  };
}

function buildDemoDrafts(db: string, configuredLogical: Set<string>): RuleDraft[] {
  const out: RuleDraft[] = [];
  for (const g of groupsFor(db)) {
    if (g.count <= 1) continue;
    const prefix = g.key.replace(/^@|_\*$/g, '');
    const cols = g.columns.map((c) => c.name);
    const isDate = /_\d{8}$/.test(g.templateName) && !/_\d+_\d{8}$/.test(g.templateName);
    const isDimDate = /_\d+_\d{8}$/.test(g.templateName);
    let inferredCol = cols.find((c) => c === 'user_id' || c === 'tenant_id' || c.endsWith('_id') || c.endsWith('_no')) ?? cols[0] ?? 'user_id';
    let secondaryCol: string | undefined;
    let template = `~_{${inferredCol} % ${g.count}:000}`;
    let kind = 'mod';
    if (isDate) {
      inferredCol = cols.find((c) => c.endsWith('_at') || c.includes('date') || c.includes('time')) ?? 'created_at';
      template = `~_{${inferredCol}:yyyyMMdd}`;
      kind = 'date_day';
    } else if (isDimDate) {
      inferredCol = cols.find((c) => c === 'channel_id' || c.endsWith('_id')) ?? 'channel_id';
      secondaryCol = cols.find((c) => c.endsWith('_at') || c.includes('date')) ?? 'created_at';
      template = `~_{${inferredCol}:0}_{${secondaryCol}:yyyyMMdd}`;
      kind = 'dim_date';
    }
    out.push({
      logicalTable: prefix,
      template,
      kind,
      tableCount: g.count,
      sampleTables: physicalNames(g).slice(0, 3),
      inferredColumn: inferredCol,
      secondaryColumn: secondaryCol,
      candidateColumns: cols,
      alreadyConfigured: configuredLogical.has(prefix),
    });
  }
  return out.sort((a, b) => Number(a.alreadyConfigured) - Number(b.alreadyConfigured) || b.tableCount - a.tableCount);
}

function replaceDraftPrimaryColumn(draft: RuleDraft, nextCol: string): RuleDraft {
  const clean = nextCol.trim();
  if (!clean || clean === draft.inferredColumn) return { ...draft, inferredColumn: nextCol };
  const escapedOld = draft.inferredColumn.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
  const updatedTpl = draft.template.replace(new RegExp(`\\{${escapedOld}\\b`), `{${clean}`);
  return { ...draft, inferredColumn: clean, template: updatedTpl };
}

function starterRuleYaml(db: string): string {
  const t = getT();
  const safeName = (db || 'sharding').replace(/[^a-zA-Z0-9_-]+/g, '-').replace(/^-+|-+$/g, '') || 'sharding';
  return t('docViews.starterRuleYaml', {
    db: db || t('docViews.currentDbFallback'),
    safeName,
  });
}

function appendRulesToV2Yaml(currentYaml: string, entries: Array<{ logicalTable: string; template: string }>): string {
  if (!entries.length) return currentYaml;
  const lines = entries.map((e) => `  ${e.logicalTable}: ${e.template}`).join('\n');
  const trimmed = currentYaml.trimEnd();
  if (!trimmed) {
    return `name: team-sharding-pack\n\ntables:\n${lines}\n`;
  }
  if (/^\s*tables\s*:\s*\{\s*\}\s*$/m.test(trimmed)) {
    return trimmed.replace(/^\s*tables\s*:\s*\{\s*\}\s*$/m, `tables:\n${lines}`) + '\n';
  }
  if (/^tables\s*:/m.test(trimmed)) {
    return `${trimmed}\n${lines}\n`;
  }
  return `${trimmed}\n\n${getT()('docViews.autoDraftComment')}\ntables:\n${lines}\n`;
}

function sampleParamsForRule(params: string[]): string {
  if (!params.length) return '';
  return params
    .slice(0, 2)
    .map((p) => {
      if (p.includes('date') || p.endsWith('_at') || p.includes('time')) return `${p}=20261207`;
      if (p === 'issue' || p.endsWith('_no')) return `${p}=20261207088`;
      if (p === 'channel_id') return `${p}=101`;
      if (p === 'tier') return `${p}=5m`;
      return `${p}=1000037`;
    })
    .join(', ');
}

export function RulesView({
  conn,
  db,
  demoMode,
  savedPacks,
  pgSchemasByDb,
  syncingDb,
  onPickDb,
  onSyncDb,
  onDirtyChange,
  onRulesSaved,
}: {
  conn: ConnectionInfo;
  db: string;
  demoMode: boolean;
  savedPacks?: SavedRulePackInfo[];
  pgSchemasByDb?: Record<string, string[]>;
  syncingDb?: boolean;
  onPickDb?: (db: string) => void;
  onSyncDb?: () => void;
  onDirtyChange?: (dirty: boolean) => void;
  onRulesSaved?: () => void;
}) {
  const { t, locale } = useI18n();
  const initialDefaultYaml = demoMode ? getDefaultRuleYaml() : starterRuleYaml(db);
  const [yaml, setYaml] = useState(() => initialDefaultYaml);
  const [baselineYaml, setBaselineYaml] = useState(() => initialDefaultYaml);
  const [hasSavedPack, setHasSavedPack] = useState(demoMode);
  const [status, setStatus] = useState<{ ok: boolean; message: string } | null>(null);
  const [inspection, setInspection] = useState<PackInspection | null>(null);
  const [inspectErr, setInspectErr] = useState<string | null>(null);
  const [drafts, setDrafts] = useState<RuleDraft[] | null>(null);
  const [loadingDrafts, setLoadingDrafts] = useState(false);
  const [testLogical, setTestLogical] = useState('wallet_transactions');
  const [testParams, setTestParams] = useState('user_id=1000037');
  const [testResult, setTestResult] = useState<RoutePreviewResult | null>(null);
  const [testErr, setTestErr] = useState<string | null>(null);
  const [copyMenu, setCopyMenu] = useState<{ anchor: HTMLElement; x: number; y: number } | null>(null);
  const [confirmReq, setConfirmReq] = useState<ConfirmDialogRequest | null>(null);
  const fileRef = useRef<HTMLInputElement | null>(null);
  const onDirtyRef = useRef(onDirtyChange);
  onDirtyRef.current = onDirtyChange;
  const prevAutoYamlRef = useRef(initialDefaultYaml);

  const dirty = !demoMode && yaml !== baselineYaml;

  useEffect(() => {
    onDirtyRef.current?.(dirty);
  }, [dirty]);

  useEffect(() => {
    if (demoMode) {
      const def = getDefaultRuleYaml();
      prevAutoYamlRef.current = def;
      setYaml(def);
      setBaselineYaml(def);
      setHasSavedPack(true);
      return;
    }
    let alive = true;
    const fallback = starterRuleYaml(db);
    setStatus(null);
    setDrafts(null);
    setTestResult(null);
    setTestErr(null);
    getRulePackYAML(conn.id, db)
      .then((body) => {
        if (!alive) return;
        if (body.trim()) {
          prevAutoYamlRef.current = '';
          setYaml(body);
          setBaselineYaml(body);
          setHasSavedPack(true);
        } else {
          prevAutoYamlRef.current = fallback;
          setYaml(fallback);
          setBaselineYaml(fallback);
          setHasSavedPack(false);
        }
      })
      .catch(() => {
        if (!alive) return;
        prevAutoYamlRef.current = fallback;
        setYaml(fallback);
        setBaselineYaml(fallback);
        setHasSavedPack(false);
      });
    return () => {
      alive = false;
    };
  }, [conn.id, db, demoMode]);

  useEffect(() => {
    const nextAuto = demoMode ? getDefaultRuleYaml() : starterRuleYaml(db);
    if (prevAutoYamlRef.current && yaml === prevAutoYamlRef.current) {
      prevAutoYamlRef.current = nextAuto;
      setYaml(nextAuto);
      setBaselineYaml(nextAuto);
    }
    // Only run when locale changes while editor holds untouched default YAML
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [locale]);

  useEffect(() => {
    let alive = true;
    const timer = setTimeout(() => {
      inspectRulePackBackend({ connId: conn.id, schema: db, yaml })
        .then((res) => {
          if (!alive) return;
          setInspection(demoMode ? enrichDemoInspection(res, db) : res);
          setInspectErr(null);
        })
        .catch((e) => {
          if (!alive) return;
          setInspection(null);
          setInspectErr(e instanceof Error ? e.message : String(e));
        });
    }, 220);
    return () => {
      alive = false;
      clearTimeout(timer);
    };
  }, [conn.id, db, yaml, demoMode]);

  useEffect(() => {
    const rules = inspection?.rules ?? [];
    if (rules.length === 0) return;
    const cleanCurrent = testLogical.replace(/^@/, '');
    if (!rules.some((r) => r.logicalTable === cleanCurrent)) {
      setTestLogical(rules[0].logicalTable);
      setTestParams(sampleParamsForRule(rules[0].params));
    }
  }, [inspection, testLogical]);

  const handleSave = async () => {
    if (demoMode) {
      setStatus(await validateRulePackYAML(yaml));
      return;
    }
    const res = await saveRulePackYAML(conn.id, db, yaml);
    setStatus(res);
    if (res.ok) {
      setBaselineYaml(yaml);
      setHasSavedPack(Boolean(yaml.trim()));
      onRulesSaved?.();
    }
  };

  const handleClearRules = () => {
    if (demoMode) return;
    setConfirmReq({
      title: t('app.toolTitleRules', { conn: conn.name }),
      message: t('docViews.clearRulesConfirm', { conn: conn.name, db: db || t('docViews.currentDbFallback') }),
      tone: 'danger',
      confirmLabel: t('query.actionDelete'),
      confirmVariant: 'danger',
      cancelLabel: t('app.btnCancel'),
      onConfirm: async () => {
        const res = await saveRulePackYAML(conn.id, db, '');
        setStatus(res);
        if (res.ok) {
          const starter = starterRuleYaml(db);
          prevAutoYamlRef.current = starter;
          setYaml(starter);
          setBaselineYaml(starter);
          setHasSavedPack(false);
          onRulesSaved?.();
        }
      },
    });
  };

  const handleGenerateDrafts = async () => {
    setLoadingDrafts(true);
    try {
      let list = await generateRuleDraftsBackend({ connId: conn.id, schema: db, yaml });
      if (demoMode && list.length === 0) {
        const configured = new Set((inspection?.rules ?? []).map((r) => r.logicalTable));
        list = buildDemoDrafts(db, configured);
      }
      setDrafts(list);
    } catch (e) {
      if (demoMode) {
        const configured = new Set((inspection?.rules ?? []).map((r) => r.logicalTable));
        setDrafts(buildDemoDrafts(db, configured));
      } else {
        setStatus({ ok: false, message: e instanceof Error ? e.message : String(e) });
      }
    } finally {
      setLoadingDrafts(false);
    }
  };

  const handleInsertDrafts = (items: RuleDraft[]) => {
    if (!items.length) return;
    const isV1 = /^\s*version\s*:\s*1\b/m.test(yaml) && /^\s*rules\s*:/m.test(yaml) && !/^\s*tables\s*:/m.test(yaml);
    if (isV1) {
      setStatus({ ok: false, message: t('docViews.v1DraftNotSupportedMsg') });
      return;
    }
    setYaml((prev) => appendRulesToV2Yaml(prev, items));
    const addedSet = new Set(items.map((d) => d.logicalTable));
    setDrafts((prev) => (prev ? prev.map((d) => (addedSet.has(d.logicalTable) ? { ...d, alreadyConfigured: true } : d)) : prev));
    setStatus({ ok: true, message: t('docViews.draftsAppendedMsg', { db: db || t('docViews.currentDbFallback'), count: items.length }) });
  };

  const handleExportFile = () => {
    const blob = new Blob([yaml], { type: 'text/yaml;charset=utf-8' });
    const url = URL.createObjectURL(blob);
    const a = document.createElement('a');
    a.href = url;
    a.download = `tablefold-rules-${conn.name}-${db || 'default'}.yaml`;
    a.click();
    setTimeout(() => URL.revokeObjectURL(url), 1000);
  };

  const handleImportFile = (file: File | undefined) => {
    if (!file) return;
    const reader = new FileReader();
    reader.onload = () => {
      if (typeof reader.result === 'string') {
        setYaml(reader.result);
        setStatus({ ok: true, message: t('docViews.yamlLoadedMsg', { file: file.name, db: db || t('docViews.currentDbFallback') }) });
      }
    };
    reader.readAsText(file);
  };

  const handleTestRoute = async () => {
    setTestErr(null);
    setTestResult(null);
    const params: Record<string, string> = {};
    for (const part of testParams.split(',')) {
      const [k, ...rest] = part.split('=');
      if (k?.trim()) params[k.trim()] = rest.join('=').trim();
    }
    try {
      const res = await previewRouteBackend({
        connId: conn.id,
        schema: db,
        logicalTable: testLogical.replace(/^@/, ''),
        params,
        overrideYaml: yaml,
      });
      setTestResult(res);
    } catch (e) {
      setTestErr(e instanceof Error ? e.message : String(e));
    }
  };

  const unconfiguredDrafts = (drafts ?? []).filter((d) => !d.alreadyConfigured);
  const otherPacks = (savedPacks ?? []).filter((p) => !(p.connId === conn.id && p.schema === db) && p.ruleCount > 0);
  const dbOptions = buildConnScopeOptions(conn, pgSchemasByDb, demoMode, db);

  return (
    <div className="doc-page">
      <section className="card" style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
        <div className="card-head" style={{ marginBottom: 0 }}>
          <div>
            <h2 className="card-title">
              {t('docViews.rulesHeaderTitle', { conn: conn.name, db: db || t('docViews.unselectedDb') })}
            </h2>
            <div className="card-sub">
              {t('docViews.rulesHeaderSubPrefix')}<code>~_{'{user_id % 128:000}'}</code>{t('docViews.rulesHeaderSubMid')}<code>~_{'{batch_no[:8]:yyyyMMdd}'}</code>{t('docViews.rulesHeaderSubSuffix')}
            </div>
          </div>
          <div style={{ display: 'flex', gap: 6, flexWrap: 'wrap' }}>
            <input ref={fileRef} type="file" accept=".yaml,.yml" style={{ display: 'none' }} onChange={(e) => handleImportFile(e.target.files?.[0])} />
            <button className="btn" onClick={() => void handleGenerateDrafts()} disabled={loadingDrafts}>
              <Icon name="layers" size={13} />
              {loadingDrafts ? t('docViews.detectingBtn') : t('docViews.inferDraftsBtn')}
            </button>
            {!demoMode && otherPacks.length > 0 && (
              <button
                className="btn"
                aria-expanded={Boolean(copyMenu)}
                onClick={(e) => {
                  if (copyMenu) return setCopyMenu(null);
                  const anchor = e.currentTarget as HTMLElement;
                  const r = anchor.getBoundingClientRect();
                  setCopyMenu({ anchor, x: r.left, y: r.bottom + 4 });
                }}
              >
                {t('docViews.copyFromOtherDbBtn')}
              </button>
            )}
            <button className="btn" onClick={() => fileRef.current?.click()}>
              {t('docViews.importYamlBtn')}
            </button>
            <button className="btn" onClick={handleExportFile}>
              {t('docViews.exportYamlBtn')}
            </button>
            <button className="btn" onClick={async () => setStatus(await validateRulePackYAML(yaml))}>
              {t('docViews.validateOnlyBtn')}
            </button>
            {!demoMode && hasSavedPack && (
              <button className="btn" onClick={() => void handleClearRules()} title={t('docViews.clearRulesTitle', { db: db || t('docViews.currentDbFallback') })}>
                {t('docViews.clearRulesBtn')}
              </button>
            )}
            <button className="btn primary" onClick={handleSave}>
              {demoMode ? t('docViews.validatePackBtn') : t('docViews.saveApplyBtn')}
            </button>
          </div>
        </div>

        <div
          style={{
            display: 'flex',
            alignItems: 'center',
            gap: 10,
            flexWrap: 'wrap',
            background: 'var(--panel-2)',
            border: '1px solid var(--border)',
            borderRadius: 6,
            padding: '7px 10px',
            fontSize: 12,
          }}
        >
          <span className={`env-${conn.env}`} style={{ display: 'inline-flex', alignItems: 'center', gap: 5, fontWeight: 600 }}>
            <span className="env-dot" />
            {conn.env} · {conn.name}
          </span>
          <label style={{ display: 'inline-flex', alignItems: 'center', gap: 6 }}>
            <span className="muted">{t('docViews.activeTargetDbLabel')}</span>
            <select
              className="select mono"
              aria-label={t('docViews.activeTargetDbAria')}
              value={db}
              disabled={!onPickDb || dbOptions.length === 0}
              onChange={(e) => onPickDb?.(e.target.value)}
            >
              {dbOptions.length === 0 ? (
                <option value="">{t('docViews.unselectedDb')}</option>
              ) : (
                dbOptions.map((d) => (
                  <option key={d} value={d}>
                    {d}
                  </option>
                ))
              )}
            </select>
          </label>
          <span className={hasSavedPack ? 'tag rule' : 'tag'}>
            {hasSavedPack ? t('docViews.savedPackBadge') : t('docViews.noRulesBadge')}
          </span>
          {dirty && <span className="tag warn">{t('docViews.unsavedBadge')}</span>}
          <span className="muted" style={{ marginLeft: 'auto' }}>
            {t('docViews.rulesIsolationPrefix')}<b className="mono">{db || t('docViews.currentDbFallback')}</b>{t('docViews.rulesIsolationSuffix')}
          </span>
        </div>

        {conn.dialect === 'mongodb' && (
          <div className="notice" style={{ fontSize: 12 }}>
            <Icon name="layers" size={14} />
            <span>
              {t('docViews.mongoCollectionsHint1')}<code>collections:</code>{t('docViews.mongoCollectionsHint2')}<code>tables:</code>{t('docViews.mongoCollectionsHint3')}
              <code>collections: {'{ app_logs: { pattern: "app_logs_~_{ts:yyyyMMdd}" } }'}</code>{t('docViews.mongoCollectionsHint4')}<code>@app_logs</code>.
            </span>
          </div>
        )}
        {conn.dialect === 'redis' && (
          <div className="notice" style={{ fontSize: 12 }}>
            <Icon name="layers" size={14} />
            <span>
              {t('docViews.redisKeysYamlHint1')}<code>keys:</code>{t('docViews.redisKeysYamlHint2')}<code>{'{{hash_tag}}'}</code>{t('docViews.redisKeysYamlHint3')}
              <code>keys: {'{ cart_items: { key_separators: ":", template: "cart:{{uid}}:items" } }'}</code>
            </span>
          </div>
        )}

        {drafts && (
          <div style={{ background: 'var(--panel-2)', border: '1px solid var(--border)', borderRadius: 6, padding: '10px 12px' }}>
            <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', marginBottom: 8, gap: 8 }}>
              <div style={{ fontSize: 12.5 }}>
                <b>{t('docViews.detectedGroupsTitle', { db, total: drafts.length })}</b>
                <span className="muted" style={{ marginLeft: 8 }}>
                  {t('docViews.detectedGroupsUnconfSub', { count: unconfiguredDrafts.length })}
                </span>
              </div>
              <div style={{ display: 'flex', gap: 6 }}>
                {unconfiguredDrafts.length > 0 && (
                  <button className="btn sm primary" onClick={() => handleInsertDrafts(unconfiguredDrafts)}>
                    {t('docViews.appendAllDraftsBtn', { count: unconfiguredDrafts.length })}
                  </button>
                )}
                <button className="btn sm ghost" onClick={() => setDrafts(null)}>
                  {t('docViews.collapseBtn')}
                </button>
              </div>
            </div>
            {drafts.length === 0 ? (
              <div className="muted" style={{ fontSize: 12 }}>{t('docViews.noDraftsFound')}</div>
            ) : (
              <table className="table">
                <thead>
                  <tr>
                    <th>{t('docViews.colLogicalGroup')}</th>
                    <th className="num">{t('docViews.colTableCount')}</th>
                    <th>{t('docViews.colShardKeyCol')}</th>
                    <th>{t('docViews.colGenV2Tpl')}</th>
                    <th>{t('docViews.colActions')}</th>
                  </tr>
                </thead>
                <tbody>
                  {drafts.map((d, idx) => (
                    <tr key={d.logicalTable}>
                      <td className="mono">
                        @{d.logicalTable}{' '}
                        {d.alreadyConfigured && <span className="tag">{t('docViews.configuredBadge')}</span>}
                      </td>
                      <td className="num mono">{d.tableCount.toLocaleString(locale)}</td>
                      <td>
                        {d.candidateColumns && d.candidateColumns.length > 0 ? (
                          <select
                            className="select mono"
                            value={d.inferredColumn}
                            onChange={(e) => {
                              const next = replaceDraftPrimaryColumn(d, e.target.value);
                              setDrafts((prev) => (prev ? prev.map((x, i) => (i === idx ? next : x)) : prev));
                            }}
                          >
                            {!d.candidateColumns.includes(d.inferredColumn) && (
                              <option value={d.inferredColumn}>{d.inferredColumn}</option>
                            )}
                            {d.candidateColumns.map((col) => (
                              <option key={col} value={col}>
                                {col}
                              </option>
                            ))}
                          </select>
                        ) : (
                          <input
                            className="field mono"
                            style={{ width: 120 }}
                            value={d.inferredColumn}
                            onChange={(e) => {
                              const next = replaceDraftPrimaryColumn(d, e.target.value);
                              setDrafts((prev) => (prev ? prev.map((x, i) => (i === idx ? next : x)) : prev));
                            }}
                          />
                        )}
                      </td>
                      <td className="mono" style={{ fontSize: 12 }}>
                        {d.template}
                        {d.sampleTables && d.sampleTables.length > 0 && (
                          <div className="muted" style={{ fontSize: 11 }}>
                            {t('docViews.samplePrefix')} {d.sampleTables.slice(0, 2).join(', ')}
                          </div>
                        )}
                      </td>
                      <td>
                        <button
                          className="btn sm"
                          disabled={d.alreadyConfigured}
                          onClick={() => handleInsertDrafts([d])}
                        >
                          {d.alreadyConfigured ? t('docViews.alreadyExistsBtn') : t('docViews.insertBtn')}
                        </button>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            )}
          </div>
        )}

        <textarea className="yaml-box" spellCheck={false} aria-label={t('docViews.yamlEditorAria')} value={yaml} onChange={(e) => setYaml(e.target.value)} />

        {inspectErr && (
          <div className="notice error" role="status">
            <Icon name="error" size={14} />
            {t('docViews.yamlSyntaxErrPrefix')} {inspectErr}
          </div>
        )}

        {inspection && !inspectErr && (
          <div style={{ background: 'var(--panel-2)', border: '1px solid var(--border)', borderRadius: 6, padding: '8px 12px' }}>
            <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', fontSize: 12, marginBottom: inspection.rules.length || (!demoMode && db && inspection.totalTables === 0) ? 6 : 0, gap: 8, flexWrap: 'wrap' }}>
              <span>
                <span className="tag rule" style={{ marginRight: 6 }}>v{inspection.version}</span>
                <b>{inspection.rules.length}</b>{t('docViews.rulesCountPrefix')}
                {inspection.totalTables > 0 && (
                  <>
                    {t('docViews.matchedHitSummary1')}<b className="mono">{db || t('docViews.currentDbFallback')}</b> <b className="mono">{inspection.matchedTables.toLocaleString(locale)}</b>{t('docViews.matchedHitSummary2', { total: inspection.totalTables.toLocaleString(locale) })}
                  </>
                )}
              </span>
              {inspection.unmatchedShardedGroups > 0 && (
                <span className="muted">
                  {t('docViews.unmatchedGroupsNote', { groups: inspection.unmatchedShardedGroups, tables: inspection.unmatchedShardedTables.toLocaleString(locale) })}
                </span>
              )}
            </div>
            {!demoMode && db && inspection.totalTables === 0 && (
              <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 8, fontSize: 12, padding: '4px 0', borderTop: '1px solid var(--border)' }}>
                <span className="muted">{t('docViews.emptyCatalogNotePrefix')}<b className="mono">{db}</b>{t('docViews.emptyCatalogNoteSuffix')}</span>
                {onSyncDb && (
                  <button className="btn sm" disabled={syncingDb} onClick={onSyncDb}>
                    <Icon name="refresh" size={12} />
                    {syncingDb ? t('docViews.syncingBtn') : t('docViews.syncCatalogBtn', { db })}
                  </button>
                )}
              </div>
            )}
            {inspection.rules.length > 0 && (
              <div style={{ display: 'flex', flexDirection: 'column', gap: 4 }}>
                {inspection.rules.map((r) => {
                  const zeroMatch = inspection.totalTables > 0 && r.matchedCount === 0;
                  return (
                    <div
                      key={r.id}
                      style={{ display: 'flex', alignItems: 'center', gap: 8, fontSize: 12, padding: '3px 0', borderTop: '1px solid var(--border)' }}
                    >
                      <span className="mono" style={{ fontWeight: 600 }}>@{r.logicalTable}</span>
                      {r.displayName && <span className="muted">{r.displayName}</span>}
                      <span className="mono muted" style={{ fontSize: 11.5 }}>
                        [{r.params.join(', ') || t('docViews.noParamsLabel')}]
                      </span>
                      <span style={{ marginLeft: 'auto', display: 'flex', alignItems: 'center', gap: 8 }}>
                        {inspection.totalTables > 0 ? (
                          <span className={zeroMatch ? 'tag warn' : 'tag rule'} title={r.sampleTables?.join(', ') || r.groupPattern}>
                            {zeroMatch ? t('docViews.zeroMatchBadge') : t('docViews.matchedCountBadge', { count: r.matchedCount.toLocaleString(locale) })}
                          </span>
                        ) : (
                          <span className="mono muted" style={{ fontSize: 11 }}>{r.groupPattern}</span>
                        )}
                        <button
                          className="btn sm ghost"
                          title={t('docViews.testRouteTooltip')}
                          onClick={() => {
                            setTestLogical(r.logicalTable);
                            setTestParams(sampleParamsForRule(r.params));
                          }}
                        >
                          {t('docViews.testRouteBtn')}
                        </button>
                      </span>
                    </div>
                  );
                })}
              </div>
            )}
          </div>
        )}

        {status && (
          <div className={`notice ${status.ok ? 'ok' : 'error'}`} role="status">
            <Icon name={status.ok ? 'check' : 'error'} size={14} />
            {status.message}
          </div>
        )}
      </section>

      <section className="card" style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
        <div className="card-head" style={{ marginBottom: 0 }}>
          <div>
            <h2 className="card-title">{t('docViews.sandboxTitle')}</h2>
            <div className="card-sub">{t('docViews.sandboxSub')}</div>
          </div>
          <button className="btn primary" onClick={handleTestRoute}>
            {t('docViews.runRouteTestBtn')}
          </button>
        </div>
        <div className="form-grid">
          <label>
            {t('docViews.logicalTableLabel')}
            <input className="field mono" value={testLogical} onChange={(e) => setTestLogical(e.target.value)} placeholder="wallet_transactions" />
          </label>
          <label>
            {t('docViews.routeParamsLabel')}
            <input className="field mono" value={testParams} onChange={(e) => setTestParams(e.target.value)} placeholder={t('docViews.routeParamsPlaceholder')} />
          </label>
        </div>
        {testErr && (
          <div className="notice error">
            <Icon name="error" size={14} />
            {testErr}
          </div>
        )}
        {testResult && (
          <div className="notice ok" style={{ flexDirection: 'column', alignItems: 'flex-start', gap: 6 }}>
            <div>
              {t('docViews.routeHitSummary', {
                hits: testResult.hits.toLocaleString(locale),
                missing: testResult.missing.toLocaleString(locale),
                note: testResult.note ? ` · ${testResult.note}` : '',
              })}
            </div>
            <div className="mono" style={{ fontSize: 12 }}>
              {testResult.tables.slice(0, 30).join(', ') || t('docViews.noMatchedTables')}
              {testResult.tables.length > 30 ? t('docViews.moreTablesSuffix', { total: testResult.tables.length.toLocaleString(locale) }) : ''}
            </div>
          </div>
        )}
      </section>

      {copyMenu && (
        <ContextMenu
          x={copyMenu.x}
          y={copyMenu.y}
          anchor={copyMenu.anchor}
          label={t('docViews.copyMenuLabel')}
          items={otherPacks.map((p) => ({
            label: `${p.connName} / ${p.schema || t('docViews.defaultDbLabel')}`,
            hint: t('docViews.ruleCountHint', { name: p.packName || 'rule-pack', count: p.ruleCount }),
            onSelect: () => {
              void getRulePackYAML(p.connId, p.schema).then((body) => {
                if (body.trim()) {
                  prevAutoYamlRef.current = '';
                  setYaml(body);
                  setStatus({
                    ok: true,
                    message: t('docViews.copiedFromDbMsg', {
                      conn: p.connName,
                      schema: p.schema || t('docViews.defaultDbLabel'),
                      db: db || t('docViews.currentDbFallback'),
                    }),
                  });
                }
              });
            },
          }))}
          onClose={() => setCopyMenu(null)}
        />
      )}
      {confirmReq && <ConfirmDialog req={confirmReq} onClose={() => setConfirmReq(null)} />}
    </div>
  );
}
