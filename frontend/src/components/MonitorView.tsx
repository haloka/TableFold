import { Fragment, useCallback, useEffect, useState } from 'react';
import { getT, useI18n } from '../i18n';
import { Icon } from './Icon';
import { LockTopologyGraph } from './LockTopologyGraph';
import { isMySQLFamily } from '../lib/cell';
import {
  type DeadlockReport,
  type LockGraph,
  type LockTreeNode,
  type MonitorSnapshot,
  type TopSQLRow,
  type TopSQLSnapshot,
  collectMonitor,
  killBackend,
  killMongoOpBackend,
  latestDeadlockBackend,
  lockGraphBackend,
  topStatementsBackend,
} from '../api/client';
import type { ConnectionInfo } from '../demo/catalog';
import type { CapabilityManifest } from '../types';

interface MonitorViewProps {
  conn: ConnectionInfo;
  db?: string;
  demoMode: boolean;
  capabilities?: CapabilityManifest;
  embeddedMode?: 'sessions';
  initialNsFilter?: string;
  initialNsRequestSeq?: number;
  onSessionsCountChange?: (count: number) => void;
  onCopy: (text: string, what: string) => void;
  onOpenSql?: (sql: string, title: string, autoRun?: boolean) => void;
}

function getDemoMonitorSql(): MonitorSnapshot {
  const t = getT();
  return {
    sessions: [
      { id: 48213, user: 'app_srv', host: '192.0.2.14:51284', db: 'app_db', command: 'Query', state: 'Sending data', durationSec: 42.3, txAgeSec: 45, sql: "SELECT user_id, SUM(amount) FROM biz_detail_log_101_20261207 WHERE status = 'pending' GROUP BY user_id" },
      { id: 48190, user: 'batch_job', host: '192.0.2.22:43012', db: 'app_db', command: 'Query', state: 'Waiting for table metadata lock', durationSec: 18.6, txAgeSec: 19, sql: 'ALTER TABLE metric_rollup_1m_007 FORCE, ALGORITHM=INPLACE, LOCK=NONE' },
      { id: 47901, user: 'ops_ro', host: '192.0.2.9:60120', db: 'app_db', command: 'Sleep', state: 'idle in tx', durationSec: 120, txAgeSec: 120, sql: 'BEGIN; UPDATE orders_0094 SET status = 2 WHERE id = 900101;' },
    ],
    locks: [
      {
        waiterPid: 48190,
        waiterUser: 'batch_job@192.0.2.22',
        waiterSql: 'ALTER TABLE metric_rollup_1m_007 FORCE, ALGORITHM=INPLACE, LOCK=NONE',
        waitSec: 18.6,
        blockerPid: 47901,
        blockerUser: 'ops_ro@192.0.2.9',
        blockerSql: 'BEGIN; UPDATE orders_0094 SET status = 2 WHERE id = 900101;',
        lockObject: 'app_db.metric_rollup_1m_007',
        lockType: 'MDL / EXCLUSIVE',
      },
    ],
    warnings: [t('monitor.demoWarnSql')],
  };
}

function buildDemoLockGraph(conn: ConnectionInfo): LockGraph {
  if (conn.dialect === 'redis' || conn.dialect === 'sqlite' || conn.dialect === 'mongodb') {
    return {
      connId: conn.id,
      engine: conn.dialect,
      totalRoots: 0,
      totalWaiters: 0,
      roots: [],
    };
  }
  const isPG = conn.dialect === 'postgres';
  return {
    connId: conn.id,
    engine: conn.dialect,
    totalRoots: 1,
    totalWaiters: 7,
    roots: [
      {
        isRoot: true,
        depth: 0,
        blockedCount: 7,
        maxWaitSec: 42.6,
        session: {
          id: 47901,
          user: 'ops_ro',
          host: '192.0.2.9:60120',
          db: isPG ? 'public' : 'app_db',
          command: isPG ? 'idle in transaction' : 'Sleep',
          state: isPG ? 'Client:ClientRead' : 'Uncommitted TX',
          durationSec: 120,
          txAgeSec: 120,
          sql: 'BEGIN; UPDATE orders_0094 SET status = 2 WHERE id = 900101;',
        },
        children: [
          {
            depth: 1,
            blockedByPid: 47901,
            lockKind: isPG ? 'RELATION' : 'MDL',
            lockMode: isPG ? 'AccessExclusiveLock' : 'SHARED_UPGRADABLE',
            lockObject: isPG ? 'public.orders_0094' : 'app_db.orders_0094',
            waitSec: 42.6,
            blockedCount: 6,
            maxWaitSec: 42.6,
            foldedCount: 1,
            session: {
              id: 48190,
              user: 'ddl_runner',
              host: '192.0.2.22:43012',
              db: isPG ? 'public' : 'app_db',
              command: 'Query',
              state: isPG ? 'Lock:relation' : 'Waiting for table metadata lock',
              durationSec: 42.6,
              txAgeSec: 42.6,
              sql: 'ALTER TABLE orders_0094 ADD COLUMN trace_id VARCHAR(64);',
            },
            children: Array.from({ length: 6 }, (_, idx) => ({
              depth: 2,
              blockedByPid: 48190,
              lockKind: isPG ? 'RELATION' : idx === 0 ? 'GAP' : 'MDL',
              lockMode: isPG ? 'AccessShareLock' : idx === 0 ? 'X,GAP,INSERT_INTENTION' : 'SHARED_READ',
              lockObject: isPG ? 'public.orders_0094' : 'app_db.orders_0094',
              waitSec: Number((38.4 - idx * 3.1).toFixed(1)),
              blockedCount: 0,
              maxWaitSec: Number((38.4 - idx * 3.1).toFixed(1)),
              session: {
                id: 49001 + idx,
                user: 'app_srv',
                host: `192.0.2.${14 + idx}`,
                db: isPG ? 'public' : 'app_db',
                command: 'Query',
                state: isPG ? 'Lock:relation' : 'Waiting for table metadata lock',
                durationSec: Number((38.4 - idx * 3.1).toFixed(1)),
                sql: `SELECT id, status FROM orders_0094 WHERE user_id = ${10080 + idx};`,
              },
            })),
          },
        ],
      },
    ],
  };
}

function buildDemoMonitor(conn: ConnectionInfo): MonitorSnapshot {
  if (conn.dialect === 'redis') {
    return {
      sessions: [
        {
          id: 4102,
          user: 'app_rw',
          host: '203.0.113.18:54210',
          appName: 'cart-service',
          db: 'db0',
          command: 'hgetall',
          state: 'N',
          durationSec: 0,
          sql: 'id=4102 addr=203.0.113.18:54210 name=cart-service db=0 user=app_rw cmd=hgetall idle=0 flags=N omem=0',
        },
        {
          id: 4188,
          user: 'worker_stream',
          host: '203.0.113.44:41902',
          appName: 'order-consumer',
          db: 'db0',
          command: 'xreadgroup',
          state: 'N blocked=1',
          durationSec: 2,
          sql: 'id=4188 addr=203.0.113.44:41902 name=order-consumer db=0 user=worker_stream cmd=xreadgroup idle=2 flags=b omem=0',
        },
      ],
      locks: [],
      warnings: [getT()('monitor.demoWarnRedis')],
    };
  }
  if (conn.dialect === 'mongodb') {
    return {
      sessions: [
        {
          id: 88412,
          opId: 'shard01:88412',
          user: 'app_order',
          host: '192.0.2.14:51284',
          appName: 'order-worker',
          db: 'shop_mongo',
          command: 'find',
          state: 'active',
          durationSec: 19.4,
          planSummary: 'COLLSCAN',
          sql: 'db.orders.find({ status: "PAID", vipTier: "BLACK_VIP" })',
        },
        {
          id: 91204,
          opId: 'shard02:91204',
          user: 'dba_admin',
          host: '192.0.2.8:44102',
          appName: 'TableFold',
          db: 'shop_mongo',
          command: 'command',
          state: 'IndexBuild',
          durationSec: 42.1,
          planSummary: 'createIndexes',
          sql: 'db.orders.createIndex({ userId: 1, createdAt: -1 })',
          progressDone: 680000,
          progressTotal: 1000000,
        },
        {
          id: 33109,
          opId: 'shard01:33109',
          user: 'bi_etl',
          host: '192.0.2.20:39812',
          appName: 'bi-etl',
          db: 'shop_mongo',
          command: 'update',
          state: 'waitingForLock',
          waitingForLock: true,
          durationSec: 11.2,
          planSummary: 'IXSCAN { userId: 1 }',
          sql: 'db.orders.updateOne({ userId: NumberLong("9007199254740993") }, { $set: { status: "SETTLED" } })',
        },
      ],
      locks: [],
      warnings: [getT()('monitor.demoWarnMongo')],
      mongoMetrics: {
        activeOps: 3,
        dirtyPct: Number((8.4 + Math.random() * 6.5).toFixed(1)),
        cacheUsedPct: 54.2,
        readTicketsAvail: 125,
        readTicketsTotal: 128,
        writeTicketsAvail: 126,
        writeTicketsTotal: 128,
        ticketSource: 'wiredTiger.concurrentTransactions',
      },
    };
  }
  return getDemoMonitorSql();
}

function SparklineSvg({
  values,
  maxVal,
  color,
  threshold,
}: {
  values: number[];
  maxVal: number;
  color: string;
  threshold?: number;
}) {
  const w = 180;
  const h = 42;
  const pad = 3;
  const safeMax = Math.max(maxVal, 1);
  const pts = values.map((v, i) => {
    const x = values.length <= 1 ? w - pad : pad + (i / (values.length - 1)) * (w - pad * 2);
    const y = h - pad - (Math.min(Math.max(v, 0), safeMax) / safeMax) * (h - pad * 2);
    return `${x.toFixed(1)},${y.toFixed(1)}`;
  });
  const threshY =
    threshold !== undefined
      ? h - pad - (Math.min(Math.max(threshold, 0), safeMax) / safeMax) * (h - pad * 2)
      : null;

  return (
    <svg viewBox={`0 0 ${w} ${h}`} style={{ width: '100%', height: 42, display: 'block' }}>
      {threshY !== null && (
        <line
          x1={pad}
          y1={threshY}
          x2={w - pad}
          y2={threshY}
          stroke="var(--warn)"
          strokeWidth={1}
          strokeDasharray="3 3"
        />
      )}
      {pts.length > 0 && (
        <polyline
          fill="none"
          stroke={color}
          strokeWidth={1.75}
          strokeLinejoin="round"
          strokeLinecap="round"
          points={pts.join(' ')}
        />
      )}
    </svg>
  );
}

function buildDemoTopSQL(conn: ConnectionInfo, foldShards: boolean): TopSQLSnapshot {
  if (conn.dialect === 'redis') {
    return {
      connId: conn.id,
      engine: 'redis',
      isDelta: false,
      hasBaseline: false,
      collectedAt: Date.now(),
      rows: [
        {
          key: 'redis:HGETALL',
          digestId: 'HGETALL',
          digestText: 'HGETALL',
          sampleSql: 'HGETALL user:10086:profile',
          calls: 124_800,
          totalMs: 42_190.4,
          meanMs: 0.34,
          maxMs: 18.2,
          rowsSent: 0,
          rowsExamined: 0,
          hitRatioPct: 99.1,
        },
        {
          key: 'redis:ZRANGE',
          digestId: 'ZRANGE',
          digestText: 'ZRANGE',
          sampleSql: 'ZRANGE leaderboard:global 0 99 WITHSCORES',
          calls: 88_420,
          totalMs: 19_810.0,
          meanMs: 0.22,
          maxMs: 9.4,
          rowsSent: 0,
          rowsExamined: 0,
          hitRatioPct: 99.5,
        },
        {
          key: 'redis:GET',
          digestId: 'GET',
          digestText: 'GET',
          sampleSql: 'GET cfg:feature_flags',
          calls: 940_120,
          totalMs: 11_280.2,
          meanMs: 0.012,
          maxMs: 1.8,
          rowsSent: 0,
          rowsExamined: 0,
          hitRatioPct: 98.7,
        },
      ],
    };
  }
  if (conn.dialect === 'mongodb') {
    return {
      connId: conn.id,
      engine: 'mongodb',
      isDelta: false,
      hasBaseline: false,
      collectedAt: Date.now(),
      rows: [
        {
          key: 'mongo-orders-find',
          schema: 'shop_mongo',
          digestId: 'mq-orders-01',
          digestText: 'db.orders.find({ status: ?, vipTier: ? }).sort({ createdAt: -1 })',
          sampleSql: 'db.orders.find({ status: "PAID", vipTier: "BLACK_VIP" }).sort({ createdAt: -1 }).limit(20)',
          calls: 8410,
          totalMs: 31240.2,
          meanMs: 3.71,
          maxMs: 482.5,
          rowsSent: 42050,
          rowsExamined: 19_400_000,
          hitRatioPct: 86.4,
          noIndexUsed: 8410,
        },
      ],
    };
  }
  const isPG = conn.dialect === 'postgres';
  const rawRows: TopSQLRow[] = [
    {
      key: 'orders-agg',
      schema: isPG ? 'public' : 'prod_orders',
      digestId: 'a91f48e0b2',
      digestText: foldShards
        ? 'SELECT user_id, SUM(amount) FROM @orders WHERE tenant_id = ? AND created_at >= ? GROUP BY user_id'
        : 'SELECT user_id, SUM(amount) FROM orders_0094 WHERE tenant_id = ? AND created_at >= ? GROUP BY user_id',
      sampleSql: "SELECT user_id, SUM(amount) FROM orders_0094 WHERE tenant_id = 42 AND created_at >= '2026-12-01' GROUP BY user_id;",
      calls: foldShards ? 18420 : 6140,
      totalMs: foldShards ? 42810.5 : 14270.2,
      meanMs: 2.32,
      maxMs: 412.8,
      rowsSent: foldShards ? 92100 : 30700,
      rowsExamined: foldShards ? 48_900_000 : 16_300_000,
      sharedHitBlks: 142000,
      physReadBlks: 18400,
      hitRatioPct: 88.53,
      tempWritten: 2450,
      tmpDiskTables: foldShards ? 312 : 104,
      noIndexUsed: foldShards ? 18420 : 6140,
      mergedShards: foldShards ? 3 : undefined,
      shardChildren: foldShards
        ? [
            { key: 'o1', digestId: 'd1', digestText: 'SELECT user_id, SUM(amount) FROM orders_0094 WHERE tenant_id = ? ...', calls: 8100, totalMs: 19400, meanMs: 2.4, maxMs: 412.8, rowsSent: 41000, rowsExamined: 21_500_000, hitRatioPct: 87.2, tmpDiskTables: 160, noIndexUsed: 8100 },
            { key: 'o2', digestId: 'd2', digestText: 'SELECT user_id, SUM(amount) FROM orders_0095 WHERE tenant_id = ? ...', calls: 6220, totalMs: 14110.5, meanMs: 2.27, maxMs: 280.1, rowsSent: 31100, rowsExamined: 16_200_000, hitRatioPct: 89.1, tmpDiskTables: 92, noIndexUsed: 6220 },
            { key: 'o3', digestId: 'd3', digestText: 'SELECT user_id, SUM(amount) FROM orders_0096 WHERE tenant_id = ? ...', calls: 4100, totalMs: 9300, meanMs: 2.27, maxMs: 210.0, rowsSent: 20000, rowsExamined: 11_200_000, hitRatioPct: 90.4, tmpDiskTables: 60, noIndexUsed: 4100 },
          ]
        : undefined,
    },
    {
      key: 'wallet-upd',
      schema: isPG ? 'public' : 'prod_orders',
      digestId: '77c12d99a1',
      digestText: 'UPDATE wallets SET balance = balance - ? WHERE id = ?',
      sampleSql: 'UPDATE wallets SET balance = balance - 100 WHERE id = 8801;',
      calls: 429100,
      totalMs: 19204.3,
      meanMs: 0.04,
      maxMs: 45.2,
      rowsSent: 0,
      rowsExamined: 429100,
      sharedHitBlks: 2410000,
      physReadBlks: 120,
      hitRatioPct: 99.99,
      tempWritten: 0,
    },
  ];
  return {
    connId: conn.id,
    engine: conn.dialect,
    isDelta: false,
    hasBaseline: false,
    collectedAt: Date.now(),
    rows: rawRows,
  };
}

const DEMO_DEADLOCK: DeadlockReport = {
  hasDeadlock: true,
  detectedAt: '2026-12-08 09:42:17',
  victimTx: 2,
  printAllDeadlocks: 'OFF',
  transactions: [
    {
      index: 1,
      trxId: '18492014',
      activeSec: 2,
      action: 'starting index read',
      threadId: 41289,
      host: '192.0.2.44',
      user: 'app_order',
      tablesInUse: 1,
      tablesLocked: 1,
      lockStructs: 3,
      rowLocks: 2,
      sql: 'UPDATE orders_0094 SET status = 3 WHERE id = 900102',
      isVictim: false,
      holds: [
        { lockType: 'TABLE', schema: 'prod_orders', table: 'orders_0094', lockMode: 'TABLE IX', raw: 'TABLE LOCK table `prod_orders`.`orders_0094` trx id 18492014 lock mode IX' },
        { lockType: 'RECORD', schema: 'prod_orders', table: 'orders_0094', indexName: 'PRIMARY', pageNo: '192', lockMode: 'X,REC_NOT_GAP', raw: 'RECORD LOCKS space id 48 page no 192 index PRIMARY ... lock_mode X locks rec but not gap' },
      ],
      waits: { lockType: 'RECORD', schema: 'prod_orders', table: 'orders_0094', indexName: 'PRIMARY', pageNo: '192', lockMode: 'X,REC_NOT_GAP', raw: 'RECORD LOCKS space id 48 page no 192 index PRIMARY ... lock_mode X locks rec but not gap waiting' },
    },
    {
      index: 2,
      trxId: '18492019',
      activeSec: 1,
      action: 'updating or deleting',
      threadId: 41302,
      host: '192.0.2.51',
      user: 'app_pay',
      tablesInUse: 1,
      tablesLocked: 1,
      lockStructs: 3,
      rowLocks: 2,
      sql: 'UPDATE orders_0094 SET status = 5 WHERE id = 900101',
      isVictim: true,
      holds: [
        { lockType: 'RECORD', schema: 'prod_orders', table: 'orders_0094', indexName: 'PRIMARY', pageNo: '192', lockMode: 'X,REC_NOT_GAP', raw: 'RECORD LOCKS space id 48 page no 192 index PRIMARY ... lock_mode X locks rec but not gap' },
      ],
      waits: { lockType: 'RECORD', schema: 'prod_orders', table: 'orders_0094', indexName: 'PRIMARY', pageNo: '192', lockMode: 'X,REC_NOT_GAP', raw: 'RECORD LOCKS space id 48 page no 192 index PRIMARY ... lock_mode X locks rec but not gap waiting' },
    },
  ],
};

function LockTreeBranch({
  node,
  selectedPid,
  expandedFolded,
  onToggleFold,
  onKill,
  onOpenSql,
}: {
  node: LockTreeNode;
  selectedPid: number | null;
  expandedFolded: Record<number, boolean>;
  onToggleFold: (pid: number) => void;
  onKill: (pid: number) => void;
  onOpenSql?: (sql: string, title: string, run?: boolean) => void;
}) {
  const { t } = useI18n();
  const isHighlighted = selectedPid === node.session.id;
  const hasSelectedDescendant = (n: LockTreeNode): boolean =>
    n.session.id === selectedPid || (n.children ?? []).some(hasSelectedDescendant);
  const showAll = Boolean(expandedFolded[node.session.id]) || (selectedPid !== null && hasSelectedDescendant(node));
  const children = node.children ?? [];
  const visibleChildren = showAll ? children : children.slice(0, 5);
  const hiddenCount = Math.max(0, children.length - visibleChildren.length);

  return (
    <div style={{ marginLeft: node.depth > 0 ? 22 : 0, borderLeft: node.depth > 0 ? '2px solid var(--border-2)' : undefined, paddingLeft: node.depth > 0 ? 12 : 0, marginTop: 8 }}>
      <div
        className={`panel-soft${isHighlighted ? ' lock-branch-selected' : ''}`}
        style={{
          padding: '8px 12px',
          borderLeft: node.isRoot ? '3px solid var(--danger)' : node.lockKind === 'MDL' ? '3px solid var(--warn-solid)' : undefined,
        }}
      >
        <div style={{ display: 'flex', gap: 8, alignItems: 'center', flexWrap: 'wrap' }}>
          {node.isRoot ? (
            <span className="tag" style={{ background: 'var(--danger)', color: '#fff' }}>{t('monitor.rootBlockerBadge')}</span>
          ) : (
            <span className="tag warn">{node.lockKind || 'WAIT'} · {node.lockMode || 'Lock'}</span>
          )}
          <span className="mono" style={{ fontWeight: 600 }}>PID #{node.session.id}</span>
          <span className="mono muted">{node.session.user}@{node.session.host}</span>
          <span className="tag">{node.session.command}{node.session.state ? ` · ${node.session.state}` : ''}</span>
          {node.lockObject && <span className="mono muted" style={{ fontSize: 11.5 }}>{node.lockObject}</span>}
          <span className="mono" style={{ marginLeft: 'auto', fontSize: 12, color: (node.waitSec ?? node.session.txAgeSec ?? 0) >= 30 ? 'var(--danger)' : undefined }}>
            {node.isRoot
              ? t('monitor.rootBlockedSummary', { count: node.blockedCount, sec: Math.round(node.session.txAgeSec ?? node.session.durationSec) })
              : t('monitor.waitSecSummary', { sec: (node.waitSec ?? node.session.durationSec).toFixed(1) })}
          </span>
          {node.session.sql && onOpenSql && (
            <button className="btn sm ghost" onClick={() => onOpenSql(node.session.sql, t('monitor.openSessionSqlTitle', { id: node.session.id }))}>
              {t('monitor.openSqlBtn')}
            </button>
          )}
          <button className={`btn sm ${node.isRoot ? 'danger' : ''}`} onClick={() => onKill(node.session.id)}>
            {node.isRoot ? t('monitor.terminateRootBtn') : t('monitor.cancelQueryBtn')}
          </button>
        </div>
        {node.session.sql && (
          <pre className="mono" style={{ margin: '6px 0 0', fontSize: 11.5, whiteSpace: 'pre-wrap', wordBreak: 'break-all', color: 'var(--text-2)' }}>
            {node.session.sql}
          </pre>
        )}
      </div>

      {visibleChildren.map((ch) => (
        <LockTreeBranch
          key={ch.session.id}
          node={ch}
          selectedPid={selectedPid}
          expandedFolded={expandedFolded}
          onToggleFold={onToggleFold}
          onKill={onKill}
          onOpenSql={onOpenSql}
        />
      ))}

      {hiddenCount > 0 && (
        <button className="btn sm ghost" style={{ marginLeft: 22, marginTop: 6 }} onClick={() => onToggleFold(node.session.id)}>
          {t('monitor.expandWaitersBtn', { count: hiddenCount })}
        </button>
      )}
      {showAll && children.length > 5 && (
        <button className="btn sm ghost" style={{ marginLeft: 22, marginTop: 6 }} onClick={() => onToggleFold(node.session.id)}>
          {t('monitor.collapseWaitersBtn')}
        </button>
      )}
    </div>
  );
}

export function MonitorView({ conn, db, demoMode, capabilities, embeddedMode, initialNsFilter, initialNsRequestSeq, onSessionsCountChange, onCopy, onOpenSql }: MonitorViewProps) {
  const { t, locale } = useI18n();
  const [subTab, setSubTab] = useState<'sessions' | 'locks' | 'topsql' | 'deadlock'>('sessions');
  const [snap, setSnap] = useState<MonitorSnapshot | null>(() => (demoMode ? buildDemoMonitor(conn) : null));
  const [lockGraph, setLockGraph] = useState<LockGraph | null>(() => (demoMode ? buildDemoLockGraph(conn) : null));
  const [topSQL, setTopSQL] = useState<TopSQLSnapshot | null>(() => (demoMode ? buildDemoTopSQL(conn, true) : null));
  const [deadlock, setDeadlock] = useState<DeadlockReport | null>(demoMode ? DEMO_DEADLOCK : null);

  const [loading, setLoading] = useState(false);
  const [err, setErr] = useState<string | null>(null);

  // Sessions filter
  const [sessMode, setSessMode] = useState<'all' | 'active' | 'longtx' | 'blocked'>('active');
  const [filter, setFilter] = useState('');
  const [nsFilter, setNsFilter] = useState(initialNsFilter ?? '');
  const [autoRefreshSec, setAutoRefreshSec] = useState<0 | 2 | 5 | 10>(0);
  const [metricHistory, setMetricHistory] = useState<
    Array<{
      ts: number;
      activeOps: number;
      dirtyPct: number;
      cacheUsedPct: number;
      readAvail: number;
      readTotal: number;
      writeAvail: number;
      writeTotal: number;
    }>
  >(() => {
    if (demoMode && conn.dialect === 'mongodb') {
      return [6.8, 7.2, 8.9, 10.4, 9.1, 11.3, 12.6, 10.8].map((dirtyPct, i) => ({
        ts: Date.now() - (8 - i) * 2000,
        activeOps: 2 + (i % 3),
        dirtyPct,
        cacheUsedPct: 54,
        readAvail: 125 - (i % 2),
        readTotal: 128,
        writeAvail: 126 - (i % 3),
        writeTotal: 128,
      }));
    }
    return [];
  });
  const [killTarget, setKillTarget] = useState<{ pid: number; opId?: string; terminate: boolean } | null>(null);
  const [selectedLockPid, setSelectedLockPid] = useState<number | null>(null);
  const [expandedFolded, setExpandedFolded] = useState<Record<number, boolean>>({});

  useEffect(() => {
    if (initialNsFilter !== undefined) {
      setNsFilter(initialNsFilter);
      if (initialNsFilter) {
        setSubTab('sessions');
      }
    }
  }, [initialNsFilter, initialNsRequestSeq]);

  // Top SQL controls
  const [orderBy, setOrderBy] = useState<string>('totalMs');
  const [useDelta, setUseDelta] = useState(false);
  const [foldShards, setFoldShards] = useState(true);
  const [expandedShardKey, setExpandedShardKey] = useState<string | null>(null);

  const isMySQL = isMySQLFamily(conn.dialect);
  const isMongo = conn.dialect === 'mongodb';
  const slowCap = capabilities?.features['monitor.slow_queries'];
  const lockCap = capabilities?.features['monitor.locks'];
  const deadlockAvailable = isMySQL && conn.dialect !== 'sqlite';

  const pushMetricSample = useCallback((nextSnap: MonitorSnapshot) => {
    if (conn.dialect !== 'mongodb') return;
    const mm = nextSnap.mongoMetrics;
    const activeOps = mm?.activeOps ?? nextSnap.sessions?.length ?? 0;
    const sample = {
      ts: Date.now(),
      activeOps,
      dirtyPct: mm?.dirtyPct ?? 0,
      cacheUsedPct: mm?.cacheUsedPct ?? 0,
      readAvail: mm?.readTicketsAvail ?? 0,
      readTotal: mm?.readTicketsTotal ?? 0,
      writeAvail: mm?.writeTicketsAvail ?? 0,
      writeTotal: mm?.writeTicketsTotal ?? 0,
    };
    setMetricHistory((prev) => [...prev, sample].slice(-30));
  }, [conn.dialect]);

  const loadSessions = useCallback(async () => {
    if (demoMode) {
      const next = buildDemoMonitor(conn);
      setSnap(next);
      pushMetricSample(next);
      onSessionsCountChange?.(next.sessions?.length ?? 0);
      return;
    }
    const next = await collectMonitor(conn.id);
    setSnap(next);
    pushMetricSample(next);
    onSessionsCountChange?.(next.sessions?.length ?? 0);
  }, [conn, demoMode, onSessionsCountChange, pushMetricSample]);

  useEffect(() => {
    if (subTab !== 'sessions' || autoRefreshSec <= 0) return;
    const timer = setInterval(() => {
      if (typeof document !== 'undefined' && document.visibilityState === 'hidden') return;
      void loadSessions().catch(() => {});
    }, autoRefreshSec * 1000);
    return () => clearInterval(timer);
  }, [subTab, autoRefreshSec, loadSessions]);

  const loadLockGraph = useCallback(async () => {
    if (demoMode) {
      setLockGraph(buildDemoLockGraph(conn));
      return;
    }
    setLockGraph(await lockGraphBackend(conn.id, db ?? ''));
  }, [conn, db, demoMode]);

  const loadTopSQL = useCallback(
    async (opts?: { windowSec?: number; resetBase?: boolean }) => {
      if (demoMode) {
        setTopSQL(buildDemoTopSQL(conn, foldShards));
        return;
      }
      const res = await topStatementsBackend({
        connId: conn.id,
        orderBy,
        windowSec: opts?.windowSec ?? 0,
        useDelta,
        resetBase: opts?.resetBase ?? false,
        foldShards,
        limit: 100,
      });
      setTopSQL(res);
    },
    [conn, demoMode, orderBy, useDelta, foldShards]
  );

  const loadDeadlock = useCallback(async () => {
    if (!isMySQL) return;
    if (demoMode) {
      setDeadlock(DEMO_DEADLOCK);
      return;
    }
    setDeadlock(await latestDeadlockBackend(conn.id));
  }, [conn.id, demoMode, isMySQL]);

  const refreshActiveTab = useCallback(async () => {
    setLoading(true);
    setErr(null);
    try {
      if (subTab === 'sessions') await loadSessions();
      else if (subTab === 'locks') await loadLockGraph();
      else if (subTab === 'topsql') await loadTopSQL();
      else if (subTab === 'deadlock') await loadDeadlock();
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
    } finally {
      setLoading(false);
    }
  }, [subTab, loadSessions, loadLockGraph, loadTopSQL, loadDeadlock]);

  useEffect(() => {
    setSelectedLockPid(null);
    setLockGraph(demoMode ? buildDemoLockGraph(conn) : null);
    if (conn.dialect === 'redis' && (subTab === 'locks' || subTab === 'deadlock')) {
      setSubTab('sessions');
    } else if (conn.dialect === 'sqlite' && (subTab === 'locks' || subTab === 'topsql' || subTab === 'deadlock')) {
      setSubTab('sessions');
    }
  }, [conn, demoMode]);

  useEffect(() => {
    if (subTab === 'deadlock' && !isMySQL) {
      setSubTab('sessions');
      return;
    }
    void refreshActiveTab();
  }, [subTab, isMySQL, refreshActiveTab]);

  const doKill = async () => {
    if (!killTarget) return;
    if (demoMode) {
      setKillTarget(null);
      return;
    }
    try {
      if (isMongo) {
        await killMongoOpBackend(conn.id, killTarget.opId || String(killTarget.pid));
      } else {
        await killBackend(conn.id, killTarget.pid, killTarget.terminate);
      }
      setKillTarget(null);
      void refreshActiveTab();
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
      setKillTarget(null);
    }
  };

  const blockedSet = new Set((snap?.locks ?? []).map((l) => l.waiterPid));
  const isRedis = conn.dialect === 'redis';
  const sessions = (snap?.sessions ?? []).filter((s) => {
    if (isRedis) {
      if (sessMode === 'active' && !(/\bidle=0\b/i.test(s.sql) || s.state === 'active' || s.command !== 'idle')) return false;
      if (sessMode === 'blocked' && !s.waitingForLock && !/flags=[a-z]*b/i.test(`${s.state ?? ''} ${s.sql}`)) return false;
      if (sessMode === 'longtx' && !/\bomem=[1-9]\d*/i.test(s.sql) && (s.txAgeSec ?? 0) < 10) return false;
    } else {
      if (sessMode === 'active' && (s.command === 'Sleep' || s.command === 'idle')) return false;
      if (sessMode === 'longtx' && (s.txAgeSec ?? 0) < 10) return false;
      if (sessMode === 'blocked' && !s.waitingForLock && !blockedSet.has(s.id) && !(s.state ?? '').toLowerCase().includes('lock')) return false;
    }
    if (nsFilter.trim()) {
      const nq = nsFilter.trim().toLowerCase();
      const dotIdx = nq.indexOf('.');
      const collOnly = dotIdx >= 0 ? nq.slice(dotIdx + 1) : nq;
      const haystack = `${s.db} ${s.sql}`.toLowerCase();
      if (!haystack.includes(nq) && (!collOnly || !haystack.includes(collOnly))) return false;
    }
    if (!filter.trim()) return true;
    const q = filter.trim().toLowerCase();
    return (
      s.user.toLowerCase().includes(q) ||
      s.sql.toLowerCase().includes(q) ||
      String(s.opId || s.id).toLowerCase().includes(q) ||
      s.db.toLowerCase().includes(q) ||
      (s.appName ?? '').toLowerCase().includes(q) ||
      (s.planSummary ?? '').toLowerCase().includes(q)
    );
  });

  const longTx = (snap?.sessions ?? []).filter((s) => (s.txAgeSec ?? 0) >= 30).length;
  const lockWaitCount =
    isRedis || conn.dialect === 'sqlite'
      ? 0
      : isMongo
        ? (snap?.sessions ?? []).filter((s) => s.waitingForLock).length
        : lockGraph && lockGraph.connId === conn.id
          ? lockGraph.totalWaiters
          : snap?.locks?.length ?? 0;

  return (
    <div className={embeddedMode === 'sessions' ? '' : 'doc-page'} style={embeddedMode === 'sessions' ? { display: 'flex', flexDirection: 'column', gap: 12 } : undefined}>
      {embeddedMode !== 'sessions' && (
        <section className="card">
          <div className="card-head">
            <div>
              <h2 className="card-title">{t('monitor.title', { name: conn.name })}</h2>
              <div className="card-sub">
                {t('monitor.subReadOnlyPrefix')}
                {conn.dialect === 'postgres'
                  ? t('monitor.subDescPg')
                  : conn.dialect === 'mongodb'
                    ? t('monitor.subDescMongo')
                    : conn.dialect === 'redis'
                      ? t('monitor.subDescRedis')
                      : conn.dialect === 'sqlite'
                        ? t('monitor.subDescSqlite')
                        : t('monitor.subDescMysql')}
                {t('monitor.subTerminationSuffix')}
              </div>
            </div>
            <div style={{ display: 'flex', gap: 8, alignItems: 'center' }}>
              <button className="btn" onClick={() => void refreshActiveTab()} disabled={loading}>
                <Icon name="refresh" size={14} />
                {loading ? t('monitor.samplingBtn') : t('monitor.refreshBtn')}
              </button>
            </div>
          </div>

          <div className="subtabs" role="tablist" style={{ marginTop: 8 }}>
            <button className={`subtab ${subTab === 'sessions' ? 'active' : ''}`} onClick={() => setSubTab('sessions')}>
              {isRedis ? t('monitor.tabRedisClients', { count: snap?.sessions?.length ?? 0 }) : t('monitor.tabSessions', { count: snap?.sessions?.length ?? 0 })}
            </button>
            {!isRedis && (
              <button
                className={`subtab ${subTab === 'locks' ? 'active' : ''} ${conn.dialect === 'sqlite' ? 'disabled' : ''}`}
                onClick={() => setSubTab('locks')}
                title={lockCap?.reason || ''}
              >
                {t('monitor.tabLocks')} {lockWaitCount > 0 ? `(${lockWaitCount})` : ''}
              </button>
            )}
            <button
              className={`subtab ${subTab === 'topsql' ? 'active' : ''} ${conn.dialect === 'sqlite' ? 'disabled' : ''}`}
              disabled={conn.dialect === 'sqlite'}
              title={slowCap?.reason || (conn.dialect === 'sqlite' ? t('monitor.sqliteNoTopSqlTitle') : '')}
              onClick={() => setSubTab('topsql')}
            >
              {isRedis ? t('monitor.tabRedisSlowlog') : t('monitor.tabTopSql')} {slowCap?.level === 'partial' ? '⚠' : ''}
            </button>
            {!isRedis && (
              <button
                className={`subtab ${subTab === 'deadlock' ? 'active' : ''} ${!deadlockAvailable ? 'disabled' : ''}`}
                disabled={!deadlockAvailable}
                title={!isMySQL ? t('monitor.deadlockMysqlOnlyTitle') : ''}
                onClick={() => setSubTab('deadlock')}
              >
                {t('monitor.tabDeadlock')} {!isMySQL ? t('monitor.deadlockMysqlOnlyBadge') : ''}
              </button>
            )}
          </div>
        </section>
      )}

      {err && (
        <div className="notice error" style={embeddedMode === 'sessions' ? undefined : { marginTop: -4 }}>
          <Icon name="error" size={14} />
          {err}
        </div>
      )}

      {/* SubTab 1 */}
      {(embeddedMode === 'sessions' || subTab === 'sessions') && (
        <>
          <section className="card">
            <div style={{ display: 'flex', gap: 8, alignItems: 'center', flexWrap: 'wrap', marginBottom: 10 }}>
              {(
                isRedis
                  ? ([
                      { id: 'active', label: t('monitor.sessFilterRedisActive') },
                      { id: 'blocked', label: t('monitor.sessFilterRedisBlocked') },
                      { id: 'longtx', label: t('monitor.sessFilterRedisBuffer') },
                      { id: 'all', label: t('monitor.sessFilterRedisAll') },
                    ] as const)
                  : ([
                      { id: 'active', label: t('monitor.sessFilterActive') },
                      { id: 'longtx', label: t('monitor.sessFilterLongTx') },
                      { id: 'blocked', label: t('monitor.sessFilterBlocked') },
                      { id: 'all', label: t('monitor.sessFilterAll') },
                    ] as const)
              ).map((m) => (
                <button key={m.id} className={`btn sm ${sessMode === m.id ? 'route' : ''}`} onClick={() => setSessMode(m.id)}>
                  {m.label}
                </button>
              ))}
              <input className="field" style={{ width: 200, marginLeft: 'auto' }} placeholder={t('monitor.sessSearchPlaceholder')} value={filter} onChange={(e) => setFilter(e.target.value)} />
              {nsFilter.trim() && (
                <span className="chip blue" style={{ display: 'inline-flex', alignItems: 'center', gap: 5, fontSize: 11.5 }}>
                  <span>{t('monitor.nsFilterChipPrefix')} {nsFilter}</span>
                  <button
                    type="button"
                    className="icon-btn sm"
                    style={{ width: 16, height: 16 }}
                    title={t('monitor.clearNsFilterTitle')}
                    onClick={() => setNsFilter('')}
                  >
                    <Icon name="x" size={10} />
                  </button>
                </span>
              )}
              <label style={{ display: 'inline-flex', alignItems: 'center', gap: 5, fontSize: 11.5 }}>
                <span className="muted">{t('monitor.autoRefreshLabel')}</span>
                <select
                  className="select"
                  value={autoRefreshSec}
                  onChange={(e) => setAutoRefreshSec(Number(e.target.value) as 0 | 2 | 5 | 10)}
                >
                  <option value={0}>{t('monitor.autoRefreshOff')}</option>
                  <option value={2}>2s</option>
                  <option value={5}>5s</option>
                  <option value={10}>10s</option>
                </select>
              </label>
            </div>

            {isMongo && (
              <div
                style={{
                  display: 'grid',
                  gridTemplateColumns: 'repeat(3, minmax(180px, 1fr))',
                  gap: 10,
                  marginBottom: 10,
                }}
              >
                <div className="panel-soft" style={{ padding: '8px 10px' }}>
                  <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'baseline', marginBottom: 4 }}>
                    <span className="muted" style={{ fontSize: 11, fontWeight: 600 }}>{t('monitor.sparkActiveOpsTitle')}</span>
                    <span className="mono" style={{ fontSize: 13, fontWeight: 600 }}>
                      {metricHistory[metricHistory.length - 1]?.activeOps ?? snap?.sessions?.length ?? 0}
                    </span>
                  </div>
                  <SparklineSvg
                    values={metricHistory.map((m) => m.activeOps)}
                    maxVal={Math.max(10, ...metricHistory.map((m) => m.activeOps))}
                    color="var(--accent-hi)"
                  />
                </div>

                <div className="panel-soft" style={{ padding: '8px 10px' }}>
                  <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'baseline', marginBottom: 4 }}>
                    <span className="muted" style={{ fontSize: 11, fontWeight: 600 }}>{t('monitor.sparkDirtyPctTitle')}</span>
                    <span
                      className="mono"
                      style={{
                        fontSize: 13,
                        fontWeight: 600,
                        color: (metricHistory[metricHistory.length - 1]?.dirtyPct ?? 0) >= 20 ? 'var(--danger)' : undefined,
                      }}
                    >
                      {(metricHistory[metricHistory.length - 1]?.dirtyPct ?? snap?.mongoMetrics?.dirtyPct ?? 0).toFixed(1)}%
                    </span>
                  </div>
                  <SparklineSvg
                    values={metricHistory.map((m) => m.dirtyPct)}
                    maxVal={Math.max(25, ...metricHistory.map((m) => m.dirtyPct))}
                    color="var(--warn)"
                    threshold={20}
                  />
                  <div className="muted" style={{ fontSize: 10, marginTop: 2 }}>{t('monitor.sparkDirtyThreshLabel')}</div>
                </div>

                <div className="panel-soft" style={{ padding: '8px 10px' }}>
                  <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'baseline', marginBottom: 4 }}>
                    <span className="muted" style={{ fontSize: 11, fontWeight: 600 }}>{t('monitor.sparkTicketsTitle')}</span>
                    <span className="mono" style={{ fontSize: 11.5 }}>
                      R {metricHistory[metricHistory.length - 1]?.readAvail ?? snap?.mongoMetrics?.readTicketsAvail ?? 0}/
                      {metricHistory[metricHistory.length - 1]?.readTotal ?? snap?.mongoMetrics?.readTicketsTotal ?? 0}
                      {' · '}
                      W {metricHistory[metricHistory.length - 1]?.writeAvail ?? snap?.mongoMetrics?.writeTicketsAvail ?? 0}/
                      {metricHistory[metricHistory.length - 1]?.writeTotal ?? snap?.mongoMetrics?.writeTicketsTotal ?? 0}
                    </span>
                  </div>
                  <SparklineSvg
                    values={metricHistory.map((m) => m.readAvail + m.writeAvail)}
                    maxVal={Math.max(256, ...metricHistory.map((m) => m.readTotal + m.writeTotal))}
                    color="var(--ok)"
                  />
                </div>
              </div>
            )}

            <div className="kpi-grid">
              <div className="kpi">
                <div className="kpi-label">{t('monitor.kpiTotalSessions')}</div>
                <div className="kpi-value">{snap?.sessions?.length ?? 0}</div>
              </div>
              <div className="kpi">
                <div className="kpi-label">{t('monitor.kpiRunning')}</div>
                <div className="kpi-value">{(snap?.sessions ?? []).filter((s) => s.command !== 'Sleep' && s.command !== 'idle').length}</div>
              </div>
              <div className="kpi">
                <div className="kpi-label">{t('monitor.kpiLongTx')}</div>
                <div className="kpi-value" style={{ color: longTx > 0 ? 'var(--warn)' : undefined }}>{longTx}</div>
              </div>
              <button
                type="button"
                className="kpi kpi-clickable"
                disabled={isRedis || conn.dialect === 'sqlite'}
                onClick={() => !isRedis && conn.dialect !== 'sqlite' && setSubTab('locks')}
                title={!isRedis && conn.dialect !== 'sqlite' ? t('monitor.kpiLockWaitsClickTip') : undefined}
              >
                <div className="kpi-label">{t('monitor.kpiLockWaits')}</div>
                <div
                  className="kpi-value"
                  style={{ color: lockWaitCount > 0 ? 'var(--danger)' : undefined }}
                >
                  {lockWaitCount}
                </div>
              </button>
            </div>

            {snap?.warnings?.map((w, i) => (
              <div key={i} className="notice" style={{ marginTop: 10 }}>
                <Icon name="warning" size={14} />
                {w}
              </div>
            ))}
          </section>

          <section className="card">
            <div className="card-head">
              <h2 className="card-title">{t('monitor.sessListTitle', { count: sessions.length })}</h2>
              {embeddedMode === 'sessions' && (
                <button className="btn sm" onClick={() => void refreshActiveTab()} disabled={loading}>
                  <Icon name="refresh" size={13} />
                  {loading ? t('monitor.samplingBtn') : t('monitor.refreshBtn')}
                </button>
              )}
            </div>
            <table className="table">
              <thead>
                <tr>
                  <th>{isMongo ? 'opid' : 'PID'}</th>
                  <th>{t('monitor.colUserHost')}</th>
                  <th>{t('monitor.colDb')}</th>
                  <th>{t('monitor.colState')}{isMongo ? t('monitor.colStatePlanSuffix') : ''}</th>
                  <th className="num">{t('monitor.colDurationTx')}</th>
                  <th>{isMongo ? t('monitor.colCommandMql') : 'SQL'}</th>
                  <th>{t('monitor.colActions')}</th>
                </tr>
              </thead>
              <tbody>
                {sessions.map((s) => {
                  const pct = s.progressTotal && s.progressTotal > 0 ? Math.min(100, Math.round(((s.progressDone ?? 0) / s.progressTotal) * 100)) : null;
                  return (
                    <tr key={s.opId || s.id}>
                      <td className="mono">{s.opId || s.id}</td>
                      <td className="mono">
                        <div>{s.user}@{s.host}</div>
                        {s.appName && <span className="muted" style={{ fontSize: 11 }}>{s.appName}</span>}
                      </td>
                      <td className="mono">{s.db || '—'}</td>
                      <td>
                        <div style={{ display: 'flex', gap: 4, alignItems: 'center', flexWrap: 'wrap' }}>
                          <span>{s.command}{s.state ? ` · ${s.state}` : ''}</span>
                          {s.planSummary && (
                            <span className={`chip ${s.planSummary.includes('COLLSCAN') ? 'warn' : 'blue'}`} style={{ fontSize: 10.5 }}>
                              {s.planSummary}
                            </span>
                          )}
                          {s.waitingForLock && <span className="tag danger">{t('monitor.waitingLockBadge')}</span>}
                        </div>
                        {pct !== null && (
                          <div style={{ marginTop: 4, display: 'flex', alignItems: 'center', gap: 6 }}>
                            <div style={{ flex: 1, height: 5, background: 'var(--border)', borderRadius: 3, overflow: 'hidden', minWidth: 70 }}>
                              <div style={{ width: `${pct}%`, height: '100%', background: 'var(--accent-hi)' }} />
                            </div>
                            <span className="mono muted" style={{ fontSize: 10.5 }}>{pct}%</span>
                          </div>
                        )}
                      </td>
                      <td className="num" style={{ color: (s.txAgeSec ?? 0) >= 30 ? 'var(--warn)' : undefined }}>
                        {s.durationSec.toFixed(1)}s{s.txAgeSec ? ` / trx ${Math.round(s.txAgeSec)}s` : ''}
                      </td>
                      <td className="mono" style={{ maxWidth: 340, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap', cursor: s.sql ? 'pointer' : undefined }} title={s.sql} onClick={() => s.sql && onCopy(s.sql, t('monitor.copiedSessStmtWhat'))}>
                        {s.sql || t('monitor.idleSqlPlaceholder')}
                      </td>
                      <td style={{ display: 'flex', gap: 4 }}>
                        {s.sql && onOpenSql && (
                          <button className="btn sm ghost" onClick={() => onOpenSql(s.sql, t('monitor.openSessionSqlTitle', { id: s.opId || s.id }))}>
                            {t('monitor.openBtn')}
                          </button>
                        )}
                        <button className="btn sm" onClick={() => setKillTarget({ pid: s.id, opId: s.opId, terminate: false })}>
                          {isMongo ? 'killOp…' : t('monitor.cancelQueryBtn')}
                        </button>
                      </td>
                    </tr>
                  );
                })}
                {sessions.length === 0 && (
                  <tr>
                    <td colSpan={7} className="muted" style={{ textAlign: 'center', padding: 20 }}>{t('monitor.emptySessions')}</td>
                  </tr>
                )}
              </tbody>
            </table>
          </section>
        </>
      )}

      {/* SubTab 2 */}
      {subTab === 'locks' && (
        <section className="card">
          <div className="card-head">
            <div>
              <h2 className="card-title">{t('monitor.lockTreeTitle')}</h2>
              <div className="card-sub">
                {t('monitor.lockTreeSub', { roots: lockGraph?.totalRoots ?? 0, waiters: lockGraph?.totalWaiters ?? 0 })}
              </div>
            </div>
            {lockGraph?.cycleDetected && <span className="tag warn">{t('monitor.cycleDetectedBadge')}</span>}
          </div>

          {lockGraph?.degraded && (
            <div className="notice" style={{ marginBottom: 10 }}>
              <Icon name="warning" size={14} />
              <div style={{ flex: 1 }}>
                {lockGraph.warnings?.join(' ')}
                {lockGraph.fixSql && (
                  <div style={{ marginTop: 6, display: 'flex', gap: 8, alignItems: 'center' }}>
                    <code className="mono">{lockGraph.fixSql}</code>
                    <button className="btn sm" onClick={() => onCopy(lockGraph.fixSql!, t('monitor.copiedGrantSqlWhat'))}>{t('monitor.copyGrantSqlBtn')}</button>
                  </div>
                )}
              </div>
            </div>
          )}

          {!lockGraph || lockGraph.roots.length === 0 ? (
            <div className="empty-state" style={{ minHeight: 160 }}>
              <Icon name="check" size={22} />
              <div className="big">{t('monitor.noLockQueueTitle')}</div>
              <div className="muted">{lockGraph?.warnings?.[0] || t('monitor.noLockQueueSub')}</div>
            </div>
          ) : (
            <>
              <LockTopologyGraph
                graph={lockGraph}
                selectedPid={selectedLockPid}
                onSelectPid={setSelectedLockPid}
                onKillRoot={(pid) => setKillTarget({ pid, terminate: true })}
              />
              <div className="lock-tree-detail-head">
                <span>{t('monitor.topoDetailHeading')}</span>
                <span className="muted" style={{ fontSize: 12 }}>
                  {t('monitor.topoDetailHint')}
                </span>
              </div>
              {lockGraph.roots.map((root) => (
                <LockTreeBranch
                  key={root.session.id}
                  node={root}
                  selectedPid={selectedLockPid}
                  expandedFolded={expandedFolded}
                  onToggleFold={(pid) => setExpandedFolded((prev) => ({ ...prev, [pid]: !prev[pid] }))}
                  onKill={(pid) => setKillTarget({ pid, terminate: true })}
                  onOpenSql={onOpenSql}
                />
              ))}
            </>
          )}
        </section>
      )}

      {/* SubTab 3 */}
      {subTab === 'topsql' && (
        <section className="card">
          <div className="card-head">
            <div>
              <h2 className="card-title">
                {t('monitor.topSqlTitle', {
                  source: isMySQL
                    ? 'performance_schema'
                    : isMongo
                      ? '$queryStats / system.profile'
                      : isRedis
                        ? 'SLOWLOG / commandstats'
                        : 'pg_stat_statements',
                })}
              </h2>
              <div className="card-sub">
                {topSQL?.isDelta
                  ? `${t('monitor.topSqlDeltaSubPrefix')}${topSQL.windowSec ? t('monitor.topSqlDeltaWindowSuffix', { sec: topSQL.windowSec }) : t('monitor.topSqlDeltaBaseSuffix')}`
                  : t('monitor.topSqlCumulativeSub')}
              </div>
            </div>
            <div style={{ display: 'flex', gap: 6, flexWrap: 'wrap', alignItems: 'center' }}>
              <select className="select" style={{ width: 150 }} value={orderBy} onChange={(e) => setOrderBy(e.target.value)}>
                <option value="totalMs">{t('monitor.sortTotalMs')}</option>
                <option value="meanMs">{t('monitor.sortMeanMs')}</option>
                <option value="calls">{t('monitor.sortCalls')}</option>
                <option value="rowsExamined">{t('monitor.sortRowsExamined')}</option>
                <option value="physRead">{t('monitor.sortPhysRead')}</option>
                <option value="tempBlocks">{t('monitor.sortTempBlocks')}</option>
                <option value="hitRatioAsc">{t('monitor.sortHitRatioAsc')}</option>
              </select>
              <label className="check-row" style={{ fontSize: 12 }}>
                <input type="checkbox" checked={foldShards} onChange={(e) => setFoldShards(e.target.checked)} />
                {t('monitor.foldShardsLabel')}
              </label>
              <button className="btn sm" onClick={() => void loadTopSQL({ resetBase: true })} disabled={loading}>
                {t('monitor.captureBaselineBtn')}
              </button>
              <button className={`btn sm ${useDelta ? 'route' : ''}`} disabled={!topSQL?.hasBaseline && !demoMode} onClick={() => setUseDelta((v) => !v)}>
                {useDelta ? t('monitor.deltaActiveBtn') : t('monitor.deltaToggleBtn')}
              </button>
              <button className="btn sm primary" onClick={() => void loadTopSQL({ windowSec: 5 })} disabled={loading}>
                {t('monitor.sample5sBtn')}
              </button>
            </div>
          </div>

          {topSQL?.degraded && (
            <div className="notice" style={{ marginBottom: 10 }}>
              <Icon name="warning" size={14} />
              <div style={{ flex: 1 }}>
                {topSQL.warnings?.join(' ')}
                {topSQL.fixSql && (
                  <div style={{ marginTop: 6, display: 'flex', gap: 8, alignItems: 'center' }}>
                    <code className="mono">{topSQL.fixSql}</code>
                    <button className="btn sm" onClick={() => onCopy(topSQL.fixSql!, t('monitor.copiedFixCmdWhat'))}>{t('monitor.copyBtn')}</button>
                  </div>
                )}
              </div>
            </div>
          )}

          {topSQL?.evictedNotice && (
            <div className="notice" style={{ marginBottom: 10 }}>
              <Icon name="warning" size={14} />
              {topSQL.evictedNotice}
            </div>
          )}

          <table className="table">
            <thead>
              <tr>
                <th>{t('monitor.colDigest')}</th>
                <th className="num">{t('monitor.colCalls')}</th>
                <th className="num">{t('monitor.colTotalTime')}</th>
                <th className="num">{t('monitor.colMeanMax')}</th>
                <th className="num">{isMySQL ? t('monitor.colExaminedTemp') : t('monitor.colHitTemp')}</th>
                <th>{t('monitor.colActions')}</th>
              </tr>
            </thead>
            <tbody>
              {(topSQL?.rows ?? []).map((r) => {
                const isExpanded = expandedShardKey === r.key;
                return (
                  <Fragment key={r.key}>
                    <tr>
                      <td style={{ maxWidth: 420 }}>
                        <div className="mono" style={{ fontSize: 12, whiteSpace: 'nowrap', overflow: 'hidden', textOverflow: 'ellipsis' }} title={r.digestText}>
                          {r.mergedShards && r.mergedShards > 1 && (
                            <button className="btn sm ghost" style={{ marginRight: 6 }} onClick={() => setExpandedShardKey(isExpanded ? null : r.key)}>
                              {isExpanded ? '▾' : '▸'} {t('monitor.mergedShardsCount', { count: r.mergedShards })}
                            </button>
                          )}
                          {r.digestText}
                        </div>
                      </td>
                      <td className="num mono">{r.calls.toLocaleString(locale)}</td>
                      <td className="num mono">{r.totalMs.toLocaleString(locale)} ms</td>
                      <td className="num mono">{r.meanMs.toFixed(2)} / {r.maxMs.toFixed(1)} ms</td>
                      <td className="num mono">
                        {isMySQL ? (
                          <span>
                            {r.rowsExamined.toLocaleString(locale)}{t('monitor.rowsUnit')}
                            {(r.tmpDiskTables ?? 0) > 0 && <span className="tag warn" style={{ marginLeft: 4 }}>tmp {r.tmpDiskTables}</span>}
                          </span>
                        ) : (
                          <span>
                            {r.hitRatioPct.toFixed(1)}%
                            {(r.tempWritten ?? 0) > 0 && <span className="tag warn" style={{ marginLeft: 4 }}>temp {r.tempWritten}</span>}
                          </span>
                        )}
                      </td>
                      <td>
                        <div style={{ display: 'flex', gap: 4 }}>
                          <button
                            className="btn sm primary"
                            onClick={() => {
                              const sqlToOpen = r.sampleSql || r.digestText;
                              if (onOpenSql) onOpenSql(sqlToOpen + '\n', `Top SQL · ${r.digestId.slice(0, 8)}`, false);
                              else onCopy(sqlToOpen, t('monitor.copiedSqlWhat'));
                            }}
                          >
                            {t('monitor.openAndAnalyzeBtn')}
                          </button>
                          <button className="btn sm ghost" onClick={() => onCopy(r.sampleSql || r.digestText, t('monitor.copiedSqlWhat'))}>
                            {t('monitor.copyBtn')}
                          </button>
                        </div>
                      </td>
                    </tr>
                    {isExpanded && r.shardChildren && (
                      <tr>
                        <td colSpan={6} style={{ background: 'var(--panel-2)', padding: '8px 14px' }}>
                          {r.shardChildren.map((ch, idx) => (
                            <div key={idx} style={{ display: 'grid', gridTemplateColumns: '1fr 90px 100px 90px', gap: 8, fontSize: 11.5, marginBottom: 4 }}>
                              <span className="mono" style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>{ch.digestText}</span>
                              <span className="num mono">{ch.calls.toLocaleString(locale)}{t('monitor.callsUnit')}</span>
                              <span className="num mono">{ch.totalMs.toFixed(1)} ms</span>
                              <span className="num mono">{ch.meanMs.toFixed(2)}{t('monitor.meanPerCallUnit')}</span>
                            </div>
                          ))}
                        </td>
                      </tr>
                    )}
                  </Fragment>
                );
              })}
              {(topSQL?.rows?.length ?? 0) === 0 && (
                <tr>
                  <td colSpan={6} className="muted" style={{ textAlign: 'center', padding: 24 }}>
                    {t('monitor.emptyTopSql')}
                  </td>
                </tr>
              )}
            </tbody>
          </table>
        </section>
      )}

      {/* SubTab 4 */}
      {subTab === 'deadlock' && isMySQL && (
        <section className="card">
          <div className="card-head">
            <div>
              <h2 className="card-title">{t('monitor.deadlockTitle')}</h2>
              <div className="card-sub">
                {deadlock?.detectedAt ? t('monitor.deadlockDetectedSub', { at: deadlock.detectedAt, victim: deadlock.victimTx ?? '' }) : t('monitor.deadlockFromStatusSub')}
              </div>
            </div>
            {deadlock?.printAllDeadlocks && (
              <span className={`tag ${deadlock.printAllDeadlocks === 'ON' ? 'ok' : 'warn'}`}>
                innodb_print_all_deadlocks = {deadlock.printAllDeadlocks}
              </span>
            )}
          </div>

          {deadlock?.printAllDeadlocks === 'OFF' && (
            <div className="notice" style={{ marginBottom: 10 }}>
              <Icon name="warning" size={14} />
              <span>
                {t('monitor.deadlockTipPrefix')}<code>SET GLOBAL innodb_print_all_deadlocks = ON;</code>{t('monitor.deadlockTipSuffix')}
              </span>
            </div>
          )}

          {deadlock?.degraded && (
            <div className="notice" style={{ marginBottom: 10 }}>
              <Icon name="warning" size={14} />
              <div style={{ flex: 1 }}>
                {deadlock.warnings?.join(' ')}
                {deadlock.fixSql && (
                  <div style={{ marginTop: 6, display: 'flex', gap: 8 }}>
                    <code className="mono">{deadlock.fixSql}</code>
                    <button className="btn sm" onClick={() => onCopy(deadlock.fixSql!, t('monitor.copiedGrantSqlWhat'))}>{t('monitor.copyGrantOnlyBtn')}</button>
                  </div>
                )}
              </div>
            </div>
          )}

          {!deadlock || !deadlock.hasDeadlock ? (
            <div className="empty-state" style={{ minHeight: 160 }}>
              <Icon name="check" size={22} />
              <div className="big">{t('monitor.noDeadlockTitle')}</div>
              <div className="muted">{t('monitor.noDeadlockSub')}</div>
            </div>
          ) : (
            <>
              <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(320px, 1fr))', gap: 12 }}>
                {deadlock.transactions.map((tx) => (
                  <div
                    key={tx.index}
                    className="panel-soft"
                    style={{
                      padding: 12,
                      borderTop: `3px solid ${tx.isVictim ? 'var(--danger)' : 'var(--accent-hi)'}`,
                    }}
                  >
                    <div style={{ display: 'flex', alignItems: 'center', gap: 8, marginBottom: 8 }}>
                      <b>{t('monitor.txLabel', { index: tx.index })}</b>
                      <code className="mono">trx={tx.trxId}</code>
                      <span className="muted" style={{ fontSize: 12 }}>thread={tx.threadId} · {tx.activeSec}s</span>
                      {tx.isVictim ? (
                        <span className="tag" style={{ marginLeft: 'auto', background: 'var(--danger)', color: '#fff' }}>{t('monitor.victimBadge')}</span>
                      ) : (
                        <span className="tag ok" style={{ marginLeft: 'auto' }}>{t('monitor.survivorBadge')}</span>
                      )}
                    </div>
                    <div className="muted" style={{ fontSize: 11.5, marginBottom: 6 }}>
                      {tx.user}@{tx.host} · tables={tx.tablesInUse ?? 1}, locks={tx.lockStructs ?? 0}, rows={tx.rowLocks ?? 0}
                    </div>
                    <pre className="mono" style={{ background: 'var(--panel)', padding: 8, borderRadius: 6, fontSize: 11.5, whiteSpace: 'pre-wrap', margin: '0 0 10px' }}>
                      {tx.sql || t('monitor.sqlNotRecorded')}
                    </pre>

                    <div style={{ fontSize: 11.5, fontWeight: 600, marginBottom: 4 }}>{t('monitor.holdsHeader', { count: tx.holds.length })}</div>
                    {tx.holds.length === 0 ? (
                      <div className="muted" style={{ fontSize: 11.5, marginBottom: 8 }}>{t('monitor.noExplicitHolds')}</div>
                    ) : (
                      tx.holds.map((h, i) => (
                        <div key={i} style={{ display: 'flex', gap: 6, alignItems: 'center', marginBottom: 4, fontSize: 11.5 }}>
                          <span className="tag ok">{h.lockMode}</span>
                          <span className="mono">{h.table || h.lockType}{h.indexName ? ` · idx ${h.indexName}` : ''}{h.partition ? ` [${h.partition}]` : ''}</span>
                        </div>
                      ))
                    )}

                    {tx.waits && (
                      <div style={{ marginTop: 8 }}>
                        <div style={{ fontSize: 11.5, fontWeight: 600, color: 'var(--warn)', marginBottom: 4 }}>{t('monitor.waitingForHeader')}</div>
                        <div style={{ display: 'flex', gap: 6, alignItems: 'center', fontSize: 11.5 }}>
                          <span className="tag warn">{tx.waits.lockMode}</span>
                          <span className="mono">{tx.waits.table}{tx.waits.indexName ? ` · idx ${tx.waits.indexName}` : ''}{tx.waits.partition ? ` [${tx.waits.partition}]` : ''}</span>
                        </div>
                      </div>
                    )}
                  </div>
                ))}
              </div>
              {deadlock.rawSection && (
                <details style={{ marginTop: 12 }}>
                  <summary style={{ cursor: 'pointer', fontSize: 12, color: 'var(--text-2)' }}>{t('monitor.rawDeadlockSummary')}</summary>
                  <pre className="mono" style={{ marginTop: 8, padding: 10, background: 'var(--panel-2)', borderRadius: 6, fontSize: 11, overflow: 'auto', maxHeight: 240 }}>
                    {deadlock.rawSection}
                  </pre>
                </details>
              )}
            </>
          )}
        </section>
      )}

      {killTarget && (
        <div className="scrim" onMouseDown={(e) => e.target === e.currentTarget && setKillTarget(null)}>
          <div className={`dialog confirm env-${conn.env}`} role="alertdialog" aria-modal="true">
            <div className="confirm-head">
              <Icon name="shield" size={16} />
              <h2>{isMongo ? t('monitor.confirmKillTitleMongo', { id: killTarget.opId || killTarget.pid }) : t('monitor.confirmKillTitleSql', { id: killTarget.opId || killTarget.pid })}</h2>
              <span className="env-tag" style={{ marginLeft: 'auto' }}>{conn.env}</span>
            </div>
            <div className="confirm-body">
              <p style={{ margin: 0 }}>
                {t('monitor.confirmTargetPrefix')}<code className="mono">{conn.name}</code>, {isMongo ? 'opid' : 'PID'}: <code className="mono">{killTarget.opId || killTarget.pid}</code>
              </p>
              {!isMongo && (
                <label className="check-row">
                  <input
                    type="checkbox"
                    checked={killTarget.terminate}
                    onChange={(e) => setKillTarget({ ...killTarget, terminate: e.target.checked })}
                  />
                  <span>{t('monitor.confirmTerminateCheck', { cmd: conn.dialect === 'postgres' ? 'pg_terminate_backend' : 'KILL CONNECTION' })}</span>
                </label>
              )}
              <div className="confirm-actions">
                <button className="btn ghost" onClick={() => setKillTarget(null)}>{t('monitor.cancelQueryBtn')}</button>
                <button className="btn danger" onClick={doKill}>{t('monitor.confirmExecuteBtn')}</button>
              </div>
            </div>
          </div>
        </div>
      )}
    </div>
  );
}
