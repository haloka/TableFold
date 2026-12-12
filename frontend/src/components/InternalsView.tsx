import { useCallback, useEffect, useState } from 'react';
import { getT, useI18n } from '../i18n';
import { Icon } from './Icon';
import { ChangePlanBar } from './ChangePlanBar';
import { isMySQLFamily } from '../lib/cell';
import {
  type HealthReport,
  type PrivilegeEditRequest,
  type PrivilegeMatrix,
  type PrivilegeOperation,
  type ReplicationReport,
  type SettingItem,
  type SettingsDiffReport,
  compareSettingsBackend,
  listSettingsBackend,
  planDropReplicationSlotBackend,
  planPrivilegeChangeBackend,
  planRedisSettingBackend,
  privilegeMatrixBackend,
  replicationReportBackend,
  sqliteSetPragmaBackend,
  startHealthCheckBackend,
  waitForJob,
} from '../api/client';
import { type ConnectionInfo, formatBytes } from '../demo/catalog';
import type { CapabilityManifest, ChangePlan, Job } from '../types';

interface InternalsViewProps {
  conn: ConnectionInfo;
  connections?: ConnectionInfo[];
  db: string;
  demoMode: boolean;
  capabilities?: CapabilityManifest;
  embeddedMode?: 'settings';
  onSettingsCountChange?: (count: number) => void;
  onOpenSql: (sql: string, title: string, autoRun?: boolean) => void;
  onOpenAudit?: () => void;
  onCopy?: (text: string, what: string) => void;
  onJobTrack?: (job: Job) => void;
}

function getDemoSqliteSettings(): SettingItem[] {
  const t = getT();
  return [
    { name: 'journal_mode', value: 'wal', scope: 'persistent', mutable: true, description: t('internals.sqliteJournalDesc') },
    { name: 'synchronous', value: '1', scope: 'connection', mutable: true, description: t('internals.sqliteSyncDesc') },
    { name: 'foreign_keys', value: '1', scope: 'connection', mutable: true, description: t('internals.sqliteFkDesc') },
    { name: 'busy_timeout', value: '5000', scope: 'connection', mutable: true, description: t('internals.sqliteBusyDesc') },
    { name: 'page_size', value: '4096', scope: 'persistent', mutable: true, needsVacuum: true, description: t('internals.sqlitePageSizeDesc') },
    { name: 'auto_vacuum', value: '0', scope: 'persistent', mutable: true, needsVacuum: true, description: t('internals.sqliteAutoVacuumDesc') },
    { name: 'user_version', value: '42', scope: 'persistent', mutable: true, description: t('internals.sqliteUserVersionDesc') },
    { name: 'page_count', value: '1280', scope: 'readonly', mutable: false, description: t('internals.sqlitePageCountDesc') },
  ];
}

const DEFAULT_IGNORE_TEXT = 'server_id, server_uuid, hostname, port, datadir, gtid_executed, data_directory, hba_file, config_file';

function buildDemoDiff(connA: ConnectionInfo, targetName: string): SettingsDiffReport {
  const t = getT();
  if (connA.dialect === 'mongodb') {
    return {
      connA: connA.name,
      connB: targetName,
      engine: 'mongodb',
      totalCount: 186,
      diffCount: 2,
      ignoreList: ['wiredTigerEngineRuntimeConfig', 'storageEngine'],
      items: [
        { name: 'wiredTigerCacheSizeGB', valueA: '16', valueB: '8', different: true, description: t('internals.diffWtCacheDesc') },
        { name: 'slowOpThresholdMs', valueA: '100', valueB: '200', different: true, description: t('internals.diffSlowOpDesc') },
      ],
    };
  }
  return {
    connA: connA.name,
    connB: targetName,
    engine: connA.dialect,
    totalCount: 412,
    diffCount: connA.dialect === 'postgres' ? 2 : 3,
    ignoreList: ['server_id', 'server_uuid', 'hostname', 'port'],
    items:
      connA.dialect === 'postgres'
        ? [
            { name: 'shared_buffers', valueA: '2097152', unitA: '8kB', valueB: '16GB', unitB: '', different: false, unitEquivalent: true, description: t('internals.diffPgSharedBuffersDesc') },
            { name: 'work_mem', valueA: '64', unitA: 'MB', valueB: '16', unitB: 'MB', different: true, description: t('internals.diffPgWorkMemDesc') },
            { name: 'max_wal_size', valueA: '4096', unitA: 'MB', valueB: '1024', unitB: 'MB', different: true, description: t('internals.diffPgMaxWalDesc') },
          ]
        : [
            { name: 'innodb_print_all_deadlocks', valueA: 'ON', valueB: '1', different: false, unitEquivalent: true, description: t('internals.diffMysqlDeadlockDesc') },
            { name: 'max_connections', valueA: '2000', valueB: '1000', different: true, description: t('internals.diffMysqlMaxConnDesc') },
            { name: 'innodb_flush_log_at_trx_commit', valueA: '1', valueB: '2', different: true, description: t('internals.diffMysqlFlushLogDesc') },
            { name: 'binlog_format', valueA: 'ROW', valueB: 'MIXED', different: true, description: t('internals.diffMysqlBinlogDesc') },
          ],
  };
}

function buildDemoRepl(conn: ConnectionInfo): ReplicationReport {
  const t = getT();
  if (conn.dialect === 'redis') {
    return {
      connId: conn.id,
      engine: 'redis',
      role: 'primary',
      redis: {
        mode: 'cluster',
        role: 'master',
        masterReplOffset: 98_412_090,
        connectedSlaves: 3,
        replBacklogActive: true,
        replBacklogSize: 67_108_864,
        replicas: [
          { id: 'slave0', ip: '198.51.100.31', port: 6379, state: 'online', offset: 98_412_090, lagSec: 0 },
          { id: 'slave1', ip: '198.51.100.32', port: 6379, state: 'online', offset: 98_411_980, lagSec: 0 },
        ],
        clusterNodes: [
          { nodeId: '07c37dfeb235213a', addr: '198.51.100.21:6379', flags: 'myself,master', role: 'master', linkState: 'connected', slots: '0-5460', slotCount: 5461 },
          { nodeId: 'a8d9e0f123456789', addr: '198.51.100.22:6379', flags: 'master', role: 'master', linkState: 'connected', slots: '5461-10922', slotCount: 5462 },
          { nodeId: 'b9e0f123456789ab', addr: '198.51.100.23:6379', flags: 'master', role: 'master', linkState: 'connected', slots: '10923-16383', slotCount: 5461 },
          { nodeId: 'c1e2f30415263748', addr: '198.51.100.31:6379', flags: 'slave', role: 'slave', masterId: '07c37dfeb235213a', linkState: 'connected' },
        ],
      },
      controlTemplates: [
        { title: 'INFO replication', description: 'Inspect master link state and replica offsets', sql: 'INFO replication' },
        { title: 'CLUSTER INFO / NODES', description: 'Inspect cluster slot distribution and peer states', sql: 'CLUSTER INFO\nCLUSTER NODES' },
      ],
    };
  }
  if (conn.dialect === 'mongodb') {
    return {
      connId: conn.id,
      engine: 'mongodb',
      role: 'primary',
      mongo: {
        setName: 'rs0',
        oplogWindowHours: 38.5,
        oplogMaxBytes: 50 * 1024 ** 3,
        oplogUsedBytes: 24 * 1024 ** 3,
        members: [
          { id: 0, name: '198.51.100.11:27017', stateStr: 'PRIMARY', health: 1, lagSec: 0, optimeDate: '2026-12-09 12:18:04', lastHeartbeat: t('internals.mongoHbAgo', { sec: '0.2' }) },
          { id: 1, name: '198.51.100.12:27017', stateStr: 'SECONDARY', health: 1, lagSec: 0.4, syncSourceHost: '198.51.100.11:27017', optimeDate: '2026-12-09 12:18:03', lastHeartbeat: t('internals.mongoHbAgo', { sec: '0.5' }) },
          { id: 2, name: '198.51.100.13:27017', stateStr: 'SECONDARY', health: 1, lagSec: 1.2, syncSourceHost: '198.51.100.12:27017', optimeDate: '2026-12-09 12:18:02', lastHeartbeat: t('internals.mongoHbAgo', { sec: '0.9' }) },
        ],
      },
    };
  }
  if (conn.dialect === 'postgres') {
    return {
      connId: conn.id,
      engine: 'postgres',
      role: 'primary',
      postgres: {
        inRecovery: false,
        currentLsn: '4A/9012E400',
        slots: [
          { slotName: 'debezium_legacy_cdc', plugin: 'pgoutput', slotType: 'logical', database: 'prod', active: false, walStatus: 'extended', retainedWalBytes: 4.6 * 1024 ** 3, xminAge: 820_000_000, zombie: true },
          { slotName: 'replica_az2_slot', slotType: 'physical', active: true, walStatus: 'reserved', retainedWalBytes: 64 * 1024 ** 2, xminAge: 1200, zombie: false },
        ],
        standbys: [
          { pid: 18421, user: 'repl', applicationName: 'pg-read-az2', clientAddr: '192.0.2.18', state: 'streaming', syncState: 'async', replayLagBytes: 131072, writeLag: '00:00:00.004', flushLag: '00:00:00.009', replayLag: '00:00:00.015' },
        ],
      },
    };
  }
  return {
    connId: conn.id,
    engine: conn.dialect,
    role: 'replica',
    mysql: {
      isReplica: true,
      channelName: 'default',
      sourceHost: '192.0.2.10',
      sourcePort: 3306,
      sourceUser: 'repl_user',
      ioRunning: 'Yes',
      sqlRunning: 'Yes',
      secondsBehind: 2,
      lagStatus: t('internals.mysqlLagSec', { sec: 2 }),
      sourceLogFile: 'mysql-bin.000412',
      readSourceLogPos: 98412031,
      execSourceLogPos: 98410020,
      retrievedGtidSet: '882a10f0-1122-11ee-aa00-00163e010001:1-904120',
      executedGtidSet: '882a10f0-1122-11ee-aa00-00163e010001:1-904115',
      gtidGap: '882a10f0-1122-11ee-aa00-00163e010001:904116-904120',
      workers: [
        { channelName: 'default', workerId: 1, threadId: 42, serviceState: 'ON', lastAppliedGtid: '882a10f0-...:904115' },
        { channelName: 'default', workerId: 2, threadId: 43, serviceState: 'ON', lastAppliedGtid: '882a10f0-...:904114' },
      ],
    },
    controlTemplates: [
      { title: t('internals.replTemplateStartStopTitle'), description: t('internals.replTemplateStartStopDesc'), sql: 'STOP REPLICA;\nSTART REPLICA;' },
      {
        title: t('internals.replTemplateGtidSkipTitle'),
        description: t('internals.replTemplateGtidSkipDesc'),
        dangerNote: t('internals.replTemplateGtidSkipWarn'),
        sql: "STOP REPLICA;\nSET GTID_NEXT = '882a10f0-1122-11ee-aa00-00163e010001:904116';\nBEGIN; COMMIT;\nSET GTID_NEXT = 'AUTOMATIC';\nSTART REPLICA;",
      },
    ],
  };
}

function buildDemoPrivileges(conn: ConnectionInfo): PrivilegeMatrix {
  const t = getT();
  if (conn.dialect === 'redis') {
    return {
      connId: conn.id,
      engine: 'redis',
      accounts: [
        { name: 'default', emptyPassword: true, superOrAdmin: true, canWrite: true, canLogin: true, summary: 'user default on nopass ~* &* +@all', risks: ['nopass', '+@all'] },
        { name: 'app_rw', emptyPassword: false, superOrAdmin: false, canWrite: true, canLogin: true, summary: 'user app_rw on ~user:* ~cart:* +@read +@write -@dangerous' },
        { name: 'metrics_ro', emptyPassword: false, superOrAdmin: false, canWrite: false, canLogin: true, summary: 'user metrics_ro on +info +slowlog +client|list' },
      ],
      risks: [
        {
          severity: 'high',
          subject: 'default',
          title: 'ACL user default has nopass + @all',
          detail: 'Set a strong password or restrict default user privileges with -@dangerous.',
          fixSql: 'ACL SETUSER default resetpass ><new_strong_password>',
        },
      ],
    };
  }
  if (conn.dialect === 'mongodb') {
    return {
      connId: conn.id,
      engine: 'mongodb',
      accounts: [
        { name: 'dba_admin', host: 'admin', authPlugin: 'SCRAM-SHA-256', superOrAdmin: true, canWrite: true, canLogin: true, memberOf: ['root@admin'], summary: 'root@admin' },
        { name: 'app_order', host: 'shop_mongo', authPlugin: 'SCRAM-SHA-256', superOrAdmin: true, canWrite: true, canLogin: true, memberOf: ['dbOwner@shop_mongo', 'root@admin'], summary: 'dbOwner@shop_mongo · root@admin', risks: [t('internals.privDemoMongoRoleRisk')] },
        { name: 'bi_reader', host: 'shop_mongo', authPlugin: 'SCRAM-SHA-256', superOrAdmin: false, canWrite: false, canLogin: true, memberOf: ['read@shop_mongo'], summary: 'read@shop_mongo' },
      ],
      risks: [
        {
          severity: 'high',
          subject: 'app_order@shop_mongo',
          title: t('internals.privDemoMongoRiskTitle'),
          detail: t('internals.privDemoMongoRiskDetail'),
          fixSql: 'db.getSiblingDB("admin").revokeRolesFromUser("app_order", [{ role: "root", db: "admin" }])',
        },
      ],
    };
  }
  if (conn.dialect === 'postgres') {
    return {
      connId: conn.id,
      engine: 'postgres',
      accounts: [
        { name: 'postgres', superOrAdmin: true, canLogin: true, replication: true, bypassRls: true, summary: 'SUPERUSER · LOGIN · REPLICATION · BYPASSRLS' },
        { name: 'app_rw', superOrAdmin: false, canLogin: true, bypassRls: true, memberOf: ['pg_read_all_data'], summary: 'LOGIN · BYPASSRLS', risks: [t('internals.privDemoPgBypassRisk')] },
        { name: 'bi_readonly', superOrAdmin: false, canLogin: true, memberOf: ['pg_read_all_stats'], summary: 'LOGIN' },
      ],
      risks: [
        { severity: 'high', subject: 'app_rw', title: t('internals.privDemoPgBypassTitle'), detail: t('internals.privDemoPgBypassDetail'), fixSql: 'ALTER ROLE "app_rw" NOBYPASSRLS;' },
        { severity: 'warn', subject: 'SCHEMA public', title: t('internals.privDemoPgPublicTitle'), detail: t('internals.privDemoPgPublicDetail'), fixSql: 'REVOKE CREATE ON SCHEMA public FROM PUBLIC;' },
      ],
      hbaRules: [
        { lineNumber: 88, type: 'hostssl', database: ['all'], userName: ['app_rw'], address: '192.0.2.0/24', authMethod: 'scram-sha-256' },
        { lineNumber: 92, type: 'host', database: ['all'], userName: ['all'], address: '127.0.0.1/32', authMethod: 'trust' },
      ],
    };
  }
  return {
    connId: conn.id,
    engine: conn.dialect,
    accounts: [
      { name: 'root', host: 'localhost', authPlugin: 'caching_sha2_password', superOrAdmin: true, canWrite: true, canLogin: true, grantOption: true, summary: 'SUPER · GLOBAL_WRITE · GRANT_OPTION' },
      { name: 'app_srv', host: '%', authPlugin: 'mysql_native_password', superOrAdmin: false, canWrite: true, canLogin: true, summary: 'GLOBAL_WRITE', risks: [t('internals.privDemoMysqlHostRisk1'), t('internals.privDemoMysqlHostRisk2')] },
      { name: 'ops_ro', host: '192.0.2.%', authPlugin: 'caching_sha2_password', superOrAdmin: false, canWrite: false, canLogin: true, summary: 'READ/SCOPED' },
    ],
    risks: [
      { severity: 'high', subject: "'app_srv'@'%'", title: t('internals.privDemoMysqlWildcardTitle'), detail: t('internals.privDemoMysqlWildcardDetail'), fixSql: "DROP USER 'app_srv'@'%';" },
      { severity: 'warn', subject: "'app_srv'@'%'", title: t('internals.privDemoMysqlLegacyAuthTitle'), detail: t('internals.privDemoMysqlLegacyAuthDetail'), fixSql: "ALTER USER 'app_srv'@'%' IDENTIFIED WITH caching_sha2_password BY '<new_strong_password>';" },
    ],
  };
}

export function InternalsView({ conn, connections = [], db, demoMode, capabilities, embeddedMode, onSettingsCountChange, onOpenSql, onOpenAudit, onCopy, onJobTrack }: InternalsViewProps) {
  const { t, locale } = useI18n();
  const [subTab, setSubTab] = useState<'settings' | 'health' | 'replication' | 'security'>('settings');
  const [filter, setFilter] = useState('');
  const [onlySessionDiff, setOnlySessionDiff] = useState(false);
  const [settings, setSettings] = useState<SettingItem[]>([]);
  const [editingSetting, setEditingSetting] = useState<{ name: string; value: string } | null>(null);
  const [plan, setPlan] = useState<ChangePlan | null>(null);
  const [privEditorOpen, setPrivEditorOpen] = useState(false);
  const [privOp, setPrivOp] = useState<PrivilegeOperation>('create_user');
  const [privUser, setPrivUser] = useState('');
  const [privHost, setPrivHost] = useState(() => (conn.dialect === 'mongodb' ? 'admin' : '%'));
  const [privPassword, setPrivPassword] = useState('');
  const [privDatabase, setPrivDatabase] = useState(db || '');
  const [privPrivileges, setPrivPrivileges] = useState(() => (conn.dialect === 'mongodb' ? 'readWrite' : 'SELECT, INSERT, UPDATE'));
  const [privBusy, setPrivBusy] = useState(false);

  // Dual-instance diff state (D17)
  const [compareTargetId, setCompareTargetId] = useState<string>('');
  const [onlyDiff, setOnlyDiff] = useState(true);
  const [ignoreInput, setIgnoreInput] = useState(DEFAULT_IGNORE_TEXT);
  const [diffRep, setDiffRep] = useState<SettingsDiffReport | null>(null);
  const [diffLoading, setDiffLoading] = useState(false);

  // Health check
  const [checks, setChecks] = useState<string[]>(['quick_check', 'foreign_key_check']);
  const [health, setHealth] = useState<HealthReport | null>(null);
  const [runningHealth, setRunningHealth] = useState(false);

  // Replication & Privileges (D18 / D24 / D19)
  const [replRep, setReplRep] = useState<ReplicationReport | null>(null);
  const [privMat, setPrivMat] = useState<PrivilegeMatrix | null>(null);
  const [subLoading, setSubLoading] = useState(false);
  const [err, setErr] = useState<string | null>(null);

  const isSQLite = conn.dialect === 'sqlite';
  const replCap = capabilities?.features['internals.replication'];
  const secCap = capabilities?.features['internals.security'];

  const copyText = useCallback(
    (txt: string, msg: string) => {
      if (onCopy) onCopy(txt, msg);
      else void navigator.clipboard?.writeText(txt);
    },
    [onCopy]
  );

  const sameEnginePeers = connections.filter((c) => {
    if (c.id === conn.id) return false;
    if (isMySQLFamily(conn.dialect)) {
      return isMySQLFamily(c.dialect);
    }
    return c.dialect === conn.dialect;
  });

  const loadSettings = useCallback(async () => {
    setErr(null);
    try {
      if (demoMode) {
        let demoList: SettingItem[];
        if (conn.dialect === 'sqlite') {
          demoList = getDemoSqliteSettings().filter(
            (s) => !filter || s.name.includes(filter.toLowerCase()) || (s.description ?? '').toLowerCase().includes(filter.toLowerCase())
          );
        } else if (conn.dialect === 'postgres') {
          demoList = [
            { name: 'shared_buffers', value: '2097152', unit: '8kB', scope: 'postmaster', source: 'configuration file', pendingRestart: false, mutable: false, description: 'Sets the number of shared memory buffers used by the server.' },
            { name: 'work_mem', value: '65536', unit: 'kB', scope: 'user', source: 'configuration file', pendingRestart: false, mutable: false, description: 'Sets the maximum memory to be used for query workspaces.' },
            { name: 'autovacuum_freeze_max_age', value: '200000000', scope: 'postmaster', source: 'default', pendingRestart: false, mutable: false, description: 'Age at which to autovacuum a table to prevent transaction ID wraparound.' },
            { name: 'max_connections', value: '500', scope: 'postmaster', source: 'configuration file', pendingRestart: true, mutable: false, description: 'Sets the maximum number of concurrent connections.' },
          ].filter((s) => !filter || s.name.includes(filter.toLowerCase()));
        } else if (conn.dialect === 'mongodb') {
          demoList = [
            { name: 'wiredTigerConcurrentReadTransactions', value: '128', scope: 'runtime', mutable: false, description: t('internals.mongoWtReadDesc') },
            { name: 'wiredTigerConcurrentWriteTransactions', value: '128', scope: 'runtime', mutable: false, description: t('internals.mongoWtWriteDesc') },
            { name: 'maxTimeMS', value: '30000', scope: 'session', mutable: false, description: t('internals.mongoMaxTimeDesc') },
            { name: 'slowOpThresholdMs', value: '100', scope: 'runtime', mutable: false, description: t('internals.mongoSlowOpDesc') },
          ].filter((s) => !filter || s.name.includes(filter.toLowerCase()));
        } else if (conn.dialect === 'redis') {
          demoList = [
            { name: 'maxmemory', value: '8589934592', scope: 'runtime', mutable: !conn.readOnly, description: 'Maximum memory cap before eviction policy triggers' },
            { name: 'maxmemory-policy', value: 'allkeys-lru', scope: 'runtime', mutable: !conn.readOnly, description: 'Key eviction policy (noeviction / allkeys-lru / volatile-lru)' },
            { name: 'slowlog-log-slower-than', value: '10000', scope: 'runtime', mutable: !conn.readOnly, description: 'Microseconds threshold to log slow commands' },
            { name: 'activedefrag', value: 'yes', scope: 'runtime', mutable: !conn.readOnly, description: 'Active memory defragmentation' },
          ].filter((s) => !filter || s.name.includes(filter.toLowerCase()));
        } else {
          demoList = [
            { name: 'autocommit', value: 'ON', sessionValue: 'OFF', sessionDiff: true, scope: 'global', mutable: false, description: 'Auto-commit mode per SQL statement' },
            { name: 'binlog_format', value: 'ROW', sessionValue: 'ROW', sessionDiff: false, scope: 'global', mutable: false, description: t('internals.mysqlBinlogDesc') },
            { name: 'innodb_buffer_pool_size', value: '17179869184', sessionValue: '17179869184', sessionDiff: false, scope: 'global', mutable: false, description: t('internals.mysqlBpDesc') },
            { name: 'innodb_print_all_deadlocks', value: 'ON', sessionValue: 'ON', sessionDiff: false, scope: 'global', mutable: false, description: t('internals.mysqlPrintDeadlocksDesc') },
            { name: 'max_connections', value: '2000', sessionValue: '2000', sessionDiff: false, scope: 'global', mutable: false, description: t('internals.mysqlMaxConnDesc') },
            { name: 'sql_mode', value: 'NO_ENGINE_SUBSTITUTION', sessionValue: 'STRICT_ALL_TABLES', sessionDiff: true, scope: 'global', mutable: false, description: 'Server SQL compatibility mode' },
            { name: 'time_zone', value: 'SYSTEM', sessionValue: '+08:00', sessionDiff: true, scope: 'global', mutable: false, description: 'Active session vs server global time zone' },
          ].filter((s) => !filter || s.name.includes(filter.toLowerCase()));
        }
        setSettings(demoList);
        if (!filter) onSettingsCountChange?.(demoList.length);
        return;
      }
      const list = await listSettingsBackend(conn.id, filter);
      const resolved = list ?? [];
      setSettings(resolved);
      if (!filter) onSettingsCountChange?.(resolved.length);
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
    }
  }, [conn.id, conn.dialect, conn.readOnly, demoMode, filter, locale, onSettingsCountChange, t]);

  const runCompare = useCallback(async () => {
    if (!compareTargetId) {
      setDiffRep(null);
      return;
    }
    setDiffLoading(true);
    setErr(null);
    try {
      if (demoMode) {
        const peer = connections.find((c) => c.id === compareTargetId);
        const res = buildDemoDiff(conn, peer?.name ?? compareTargetId);
        const items = res.items ?? [];
        res.items = onlyDiff ? items.filter((x) => x.different) : items;
        setDiffRep(res);
        return;
      }
      const ignore = ignoreInput
        .split(/[,\s]+/)
        .map((s) => s.trim())
        .filter(Boolean);
      const res = await compareSettingsBackend(conn.id, compareTargetId, onlyDiff, ignore);
      setDiffRep({ ...res, items: res.items ?? [] });
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
    } finally {
      setDiffLoading(false);
    }
  }, [compareTargetId, conn, connections, demoMode, ignoreInput, onlyDiff, locale]);

  const loadReplication = useCallback(async () => {
    if (isSQLite) return;
    setSubLoading(true);
    setErr(null);
    try {
      if (demoMode) {
        setReplRep(buildDemoRepl(conn));
        return;
      }
      setReplRep(await replicationReportBackend(conn.id));
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
    } finally {
      setSubLoading(false);
    }
  }, [conn, demoMode, isSQLite, locale]);

  const loadPrivileges = useCallback(async () => {
    if (isSQLite) return;
    setSubLoading(true);
    setErr(null);
    try {
      if (demoMode) {
        setPrivMat(buildDemoPrivileges(conn));
        return;
      }
      setPrivMat(await privilegeMatrixBackend(conn.id));
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
    } finally {
      setSubLoading(false);
    }
  }, [conn, demoMode, isSQLite, locale]);

  useEffect(() => {
    setCompareTargetId('');
    setDiffRep(null);
    if (isSQLite && (subTab === 'replication' || subTab === 'security')) {
      setSubTab('settings');
      return;
    }
    if (subTab === 'settings') void loadSettings();
    else if (subTab === 'replication') void loadReplication();
    else if (subTab === 'security') void loadPrivileges();
  }, [conn.id, isSQLite, subTab, loadSettings, loadReplication, loadPrivileges]);

  useEffect(() => {
    if (compareTargetId) void runCompare();
  }, [compareTargetId, onlyDiff, runCompare]);

  const planPragmaChange = async () => {
    if (!editingSetting) return;
    setErr(null);
    try {
      if (conn.dialect === 'redis') {
        if (demoMode) {
          setPlan({
            id: `demo-redis-cfg-${Date.now()}`,
            connId: conn.id,
            kind: 'redis_config',
            schema: db || 'db0',
            engine: 'redis',
            env: conn.env,
            title: `CONFIG SET ${editingSetting.name}`,
            targetObject: editingSetting.name,
            risk: 'low',
            confirmMode: 'click',
            steps: [{ index: 1, title: `CONFIG SET ${editingSetting.name}`, statement: `CONFIG SET ${editingSetting.name} ${editingSetting.value}`, lock: 'none' }],
            combinedScript: `CONFIG SET ${editingSetting.name} ${editingSetting.value}`,
            createdAt: Date.now(),
          });
          setEditingSetting(null);
          return;
        }
        const p = await planRedisSettingBackend(conn.id, editingSetting.name, editingSetting.value, false);
        setPlan(p);
        setEditingSetting(null);
        return;
      }
      if (demoMode) {
        const needsVac = editingSetting.name === 'page_size' || editingSetting.name === 'auto_vacuum';
        setPlan({
          id: `demo-pragma-${Date.now()}`,
          connId: conn.id,
          kind: 'sqlite_pragma',
          schema: db || 'main',
          engine: 'sqlite',
          env: conn.env,
          title: t('internals.pragmaPlanTitle', { name: editingSetting.name, val: editingSetting.value }),
          targetObject: editingSetting.name,
          risk: needsVac ? 'high' : 'low',
          confirmMode: 'click',
          steps: [
            { index: 1, title: t('internals.pragmaPlanStep1', { name: editingSetting.name }), statement: `PRAGMA ${editingSetting.name} = ${editingSetting.value};`, lock: 'none' },
            ...(needsVac ? [{ index: 2, title: t('internals.pragmaPlanStep2'), statement: `VACUUM "${db || 'main'}";`, lock: 'exclusive_db' as const, outsideTx: true }] : []),
          ],
          combinedScript: `PRAGMA ${editingSetting.name} = ${editingSetting.value};${needsVac ? `\nVACUUM "${db || 'main'}";` : ''}`,
          createdAt: Date.now(),
        });
        setEditingSetting(null);
        return;
      }
      const p = await sqliteSetPragmaBackend(conn.id, db || 'main', editingSetting.name, editingSetting.value);
      setPlan(p);
      setEditingSetting(null);
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
    }
  };

  const handlePlanDropSlot = async (slotName: string) => {
    setErr(null);
    try {
      if (demoMode) {
        setPlan({
          id: `demo-dropslot-${Date.now()}`,
          connId: conn.id,
          kind: 'pg_drop_slot',
          engine: 'postgres',
          env: conn.env,
          title: t('internals.dropSlotPlanTitle', { slot: slotName }),
          targetObject: slotName,
          risk: 'destructive',
          confirmMode: conn.env === 'PROD' ? 'conn_and_object' : 'click',
          warnings: [t('internals.dropSlotWarn')],
          steps: [{ index: 1, title: t('internals.dropSlotStep', { slot: slotName }), statement: `SELECT pg_catalog.pg_drop_replication_slot('${slotName}');`, lock: 'none' }],
          combinedScript: `SELECT pg_catalog.pg_drop_replication_slot('${slotName}');`,
          createdAt: Date.now(),
        });
        return;
      }
      setPlan(await planDropReplicationSlotBackend(conn.id, slotName));
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
    }
  };

  const runHealth = async () => {
    setRunningHealth(true);
    setErr(null);
    try {
      if (demoMode) {
        await new Promise((r) => setTimeout(r, 250));
        if (conn.dialect === 'sqlite') {
          setHealth({
            connId: conn.id,
            schema: db || 'main',
            engine: 'sqlite',
            checkedAt: new Date().toISOString(),
            durationMs: 28,
            items: [
              { id: 'sqlite.quick_check', title: t('internals.healthQuickTitle'), status: 'ok', summary: t('internals.healthQuickSummary') },
              { id: 'sqlite.foreign_key_check', title: t('internals.healthFkTitle'), status: 'warn', summary: t('internals.healthFkSummary') },
            ],
            fkViolations: [
              {
                table: 'kv_cache',
                withoutRowId: true,
                parent: 'tenants',
                fkId: 0,
                jumpSql: 'SELECT c.*\nFROM "main"."kv_cache" AS c\nLEFT JOIN "main"."tenants" AS p ON p."id" = c."tenant_id"\nWHERE c."tenant_id" IS NOT NULL AND p."id" IS NULL\nLIMIT 200;',
              },
            ],
          });
        } else if (conn.dialect === 'mongodb') {
          setHealth({
            connId: conn.id,
            schema: db || 'shop_mongo',
            engine: 'mongodb',
            checkedAt: new Date().toISOString(),
            durationMs: 36,
            items: [
              { id: 'mongo.oplog', title: t('internals.healthMongoOplogTitle'), status: 'ok', summary: t('internals.healthMongoOplogSummary') },
              { id: 'mongo.wt_dirty', title: t('internals.healthMongoWtDirtyTitle'), status: 'ok', summary: t('internals.healthMongoWtDirtySummary') },
              { id: 'mongo.jumbo', title: t('internals.healthMongoJumboTitle'), status: 'warn', summary: t('internals.healthMongoJumboSummary') },
            ],
          });
        } else if (conn.dialect === 'redis') {
          setHealth({
            connId: conn.id,
            schema: db || 'db0',
            engine: 'redis',
            checkedAt: new Date().toISOString(),
            durationMs: 24,
            items: [
              { id: 'redis.memory', title: t('internals.healthRedisMemTitle'), status: 'ok', summary: t('internals.healthRedisMemSummary') },
              { id: 'redis.frag', title: t('internals.healthRedisFragTitle'), status: 'ok', summary: t('internals.healthRedisFragSummary') },
              { id: 'redis.pers', title: t('internals.healthRedisPersTitle'), status: 'ok', summary: t('internals.healthRedisPersSummary') },
            ],
          });
        } else {
          setHealth({
            connId: conn.id,
            schema: db,
            engine: conn.dialect,
            checkedAt: new Date().toISOString(),
            durationMs: 42,
            items: [
              { id: 'no_pk', title: t('internals.healthNoPkTitle'), status: 'warn', summary: t('internals.healthNoPkSummary') },
              { id: 'collation', title: t('internals.healthCollationTitle'), status: 'ok', summary: t('internals.healthCollationSummary') },
            ],
          });
        }
        return;
      }
      const job = await startHealthCheckBackend(conn.id, db || (conn.dialect === 'sqlite' ? 'main' : ''), checks);
      onJobTrack?.(job);
      const done = await waitForJob(job, onJobTrack);
      if (done.state === 'failed') {
        throw new Error(done.error || t('internals.healthFailedErr'));
      }
      setHealth(done.result as HealthReport);
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
    } finally {
      setRunningHealth(false);
    }
  };

  const exportPrivilegesCSV = () => {
    if (!privMat) return;
    const esc = (v: string) => `"${v.replace(/"/g, '""')}"`;
    const rows = [
      ['Name', 'Host', 'AuthPlugin', 'SuperOrAdmin', 'CanLogin', 'BypassRLS', 'Summary', 'Risks'].join(','),
      ...privMat.accounts.map((a) =>
        [
          esc(a.name),
          esc(a.host ?? ''),
          esc(a.authPlugin ?? ''),
          String(a.superOrAdmin),
          String(a.canLogin),
          String(Boolean(a.bypassRls)),
          esc(a.summary),
          esc((a.risks ?? []).join('; ')),
        ].join(',')
      ),
    ].join('\n');
    const blob = new Blob(['\uFEFF' + rows], { type: 'text/csv;charset=utf-8' });
    const url = URL.createObjectURL(blob);
    const a = document.createElement('a');
    a.href = url;
    a.download = `privileges_${conn.name}.csv`;
    a.click();
    setTimeout(() => URL.revokeObjectURL(url), 1000);
  };

  const hasSessionCol = settings.some((s) => s.sessionValue !== undefined);
  const sessionDiffCount = settings.filter((s) => s.sessionDiff).length;
  const visibleSettings = hasSessionCol && onlySessionDiff ? settings.filter((s) => s.sessionDiff) : settings;

  const settingsBody = (
    <div style={{ marginTop: embeddedMode === 'settings' ? 0 : 12 }}>
      <div className="toolbar-inline" style={{ marginBottom: 10, flexWrap: 'wrap', gap: 8 }}>
        <input
          className="field"
          style={{ width: 240 }}
          placeholder={t('internals.searchSettingsPlaceholder')}
          value={filter}
          onChange={(e) => setFilter(e.target.value)}
        />
        {hasSessionCol && !diffRep && (
          <label className="check-row" style={{ fontSize: 12 }}>
            <input type="checkbox" checked={onlySessionDiff} onChange={(e) => setOnlySessionDiff(e.target.checked)} />
            <span>{t('internals.onlySessionDiffLabel', { count: sessionDiffCount })}</span>
          </label>
        )}
        {!isSQLite && (
          <>
            <select className="select" style={{ width: 220 }} value={compareTargetId} onChange={(e) => setCompareTargetId(e.target.value)}>
              <option value="">{t('internals.singleInstanceOpt')}</option>
              {sameEnginePeers.map((c) => (
                <option key={c.id} value={c.id}>
                  {t('internals.compareOption', { name: c.name, env: c.env.toUpperCase() })}
                </option>
              ))}
            </select>
            {compareTargetId && (
              <>
                <label className="check-row" style={{ fontSize: 12 }}>
                  <input type="checkbox" checked={onlyDiff} onChange={(e) => setOnlyDiff(e.target.checked)} />
                  {t('internals.onlyDiffLabel')}
                </label>
                <input
                  className="field mono"
                  style={{ width: 240 }}
                  title={t('internals.ignoreTitle')}
                  value={ignoreInput}
                  onChange={(e) => setIgnoreInput(e.target.value)}
                />
                <button className="btn sm" onClick={() => void runCompare()} disabled={diffLoading}>
                  {t('internals.recompareBtn')}
                </button>
              </>
            )}
          </>
        )}
        {embeddedMode === 'settings' && (
          <button className="btn sm" onClick={() => void loadSettings()}>
            <Icon name="refresh" size={13} />
            {t('internals.refreshTabBtn')}
          </button>
        )}
        <span className="muted" style={{ fontSize: 12, marginLeft: 'auto' }}>
          {diffRep
            ? t('internals.diffSummaryCount', { total: diffRep.totalCount.toLocaleString(locale), diff: diffRep.diffCount.toLocaleString(locale) })
            : t('internals.totalSettingsCount', { count: visibleSettings.length.toLocaleString(locale) })}
        </span>
      </div>

      {diffRep ? (
        <table className="table">
          <thead>
            <tr>
              <th>{t('internals.colParamName')}</th>
              <th>{t('internals.colConnCurrent', { name: diffRep.connA })}</th>
              <th>{t('internals.colConnCompare', { name: diffRep.connB })}</th>
              <th>{t('internals.colNormStatus')}</th>
              <th>{t('internals.colDesc')}</th>
            </tr>
          </thead>
          <tbody>
            {(diffRep.items ?? []).map((item) => (
              <tr key={item.name}>
                <td className="mono">{item.name}</td>
                <td className="mono">
                  {item.missingInA ? <span className="muted">{t('internals.missingVal')}</span> : `${item.valueA}${item.unitA ? ` ${item.unitA}` : ''}`}
                </td>
                <td className="mono">
                  {item.missingInB ? <span className="muted">{t('internals.missingVal')}</span> : `${item.valueB}${item.unitB ? ` ${item.unitB}` : ''}`}
                </td>
                <td>
                  {item.ignored ? (
                    <span className="tag">{t('internals.statusIgnored')}</span>
                  ) : item.unitEquivalent ? (
                    <span className="tag ok">{t('internals.statusUnitEq')}</span>
                  ) : item.different ? (
                    <span className="tag warn">{t('internals.statusDiff')}</span>
                  ) : (
                    <span className="tag ok">{t('internals.statusSame')}</span>
                  )}
                </td>
                <td className="muted" style={{ fontSize: 12 }}>{item.description || '—'}</td>
              </tr>
            ))}
            {(diffRep.items ?? []).length === 0 && (
              <tr>
                <td colSpan={5} className="muted" style={{ textAlign: 'center', padding: 20 }}>{t('internals.noDiffEmpty')}</td>
              </tr>
            )}
          </tbody>
        </table>
      ) : (
        <table className="table">
          <thead>
            <tr>
              <th>{t('internals.colParamName')}</th>
              {hasSessionCol ? (
                <>
                  <th>{t('internals.colSessionVal')}</th>
                  <th>{t('internals.colGlobalVal')}</th>
                </>
              ) : (
                <th>{t('internals.colCurrentVal')}</th>
              )}
              <th>{t('internals.colScopeSource')}</th>
              <th>{t('internals.colDesc')}</th>
              <th>{t('internals.colActions')}</th>
            </tr>
          </thead>
          <tbody>
            {visibleSettings.map((s) => (
              <tr key={s.name} className={s.sessionDiff ? 'ov-diff-row' : undefined}>
                <td className="mono">
                  {s.name}
                  {s.sessionDiff && (
                    <span className="tag warn" style={{ marginLeft: 6, fontSize: 10 }}>
                      {t('internals.sessionOverrideBadge')}
                    </span>
                  )}
                </td>
                {hasSessionCol ? (
                  <>
                    <td className="mono" style={{ color: s.sessionDiff ? 'var(--warn)' : undefined, fontWeight: s.sessionDiff ? 600 : undefined }}>
                      {s.sessionValue === undefined ? '—' : s.sessionValue === '' ? '""' : s.sessionValue}
                    </td>
                    <td className="mono muted">
                      {s.value || '—'}
                      {s.unit ? <span className="muted"> {s.unit}</span> : ''}
                    </td>
                  </>
                ) : (
                  <td className="mono">
                    {editingSetting?.name === s.name ? (
                      <span style={{ display: 'flex', gap: 4 }}>
                        <input
                          className="field mono"
                          style={{ width: 120, height: 24 }}
                          value={editingSetting.value}
                          onChange={(e) => setEditingSetting({ ...editingSetting, value: e.target.value })}
                        />
                        <button className="btn sm primary" onClick={() => void planPragmaChange()}>
                          {t('internals.genPlanBtn')}
                        </button>
                        <button className="btn sm ghost" onClick={() => setEditingSetting(null)}>
                          {t('internals.cancelBtn')}
                        </button>
                      </span>
                    ) : (
                      <span>
                        {s.value || '—'}
                        {s.unit ? <span className="muted"> {s.unit}</span> : ''}
                      </span>
                    )}
                  </td>
                )}
                <td>
                  <span className={`tag ${s.scope === 'persistent' || s.scope === 'postmaster' ? 'warn' : ''}`}>
                    {s.scope}
                    {s.needsVacuum ? t('internals.needsVacuumBadge') : ''}
                    {s.pendingRestart ? t('internals.pendingRestartBadge') : ''}
                  </span>
                </td>
                <td className="muted" style={{ fontSize: 12 }}>{s.description || '—'}</td>
                <td>
                  {isSQLite || conn.dialect === 'redis' ? (
                    s.mutable ? (
                      <button
                        className="btn sm"
                        disabled={conn.readOnly && s.scope === 'persistent'}
                        onClick={() => setEditingSetting({ name: s.name, value: s.value })}
                      >
                        {t('internals.editBtn')}
                      </button>
                    ) : (
                      <span className="muted" style={{ fontSize: 11.5 }}>{t('internals.readOnlyLabel')}</span>
                    )
                  ) : conn.dialect === 'postgres' ? (
                    <button
                      className="btn sm ghost"
                      onClick={() => copyText(`ALTER SYSTEM SET ${s.name} = '${s.value}';\nSELECT pg_reload_conf();`, t('internals.copiedPgSysWhat', { name: s.name }))}
                    >
                      {t('internals.copyPgSysBtn')}
                    </button>
                  ) : (
                    <button
                      className="btn sm ghost"
                      onClick={() => copyText(`SET GLOBAL ${s.name} = ${s.value};`, t('internals.copiedMysqlSetWhat', { name: s.name }))}
                    >
                      {t('internals.copyMysqlSetBtn')}
                    </button>
                  )}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </div>
  );

  if (embeddedMode === 'settings') {
    return (
      <div style={{ display: 'flex', flexDirection: 'column', gap: 12, paddingBottom: plan ? 96 : 0 }}>
        <section className="card">
          {err && (
            <div className="notice error" style={{ marginBottom: 10 }}>
              <Icon name="error" size={14} />
              {err}
            </div>
          )}
          {settingsBody}
        </section>
        {plan && (
          <ChangePlanBar
            plan={plan}
            connName={conn.name}
            readOnly={conn.readOnly}
            demoMode={demoMode}
            onOpenInEditor={(sql, title) => onOpenSql(sql, title, false)}
            onJobTrack={onJobTrack}
            onApplied={() => {
              setPlan(null);
              void loadSettings();
            }}
            onClear={() => setPlan(null)}
          />
        )}
      </div>
    );
  }

  return (
    <div className="doc-page" style={{ paddingBottom: plan ? 110 : 24 }}>
      <section className="card">
        <div className="card-head">
          <div>
            <h2 className="card-title">{t('internals.title', { name: conn.name, dialect: conn.dialect.toUpperCase() })}</h2>
            <div className="card-sub">
              {isSQLite ? t('internals.subSqlite') : t('internals.subServer')}
            </div>
          </div>
          <div style={{ display: 'flex', gap: 6, alignItems: 'center' }}>
            {onOpenAudit && (
              <button className="btn sm" onClick={onOpenAudit}>
                <Icon name="shield" size={13} />
                {t('internals.openAuditBtn')}
              </button>
            )}
            <button
              className="btn sm"
              onClick={() => {
                if (subTab === 'settings') void loadSettings();
                else if (subTab === 'replication') void loadReplication();
                else if (subTab === 'security') void loadPrivileges();
              }}
            >
              <Icon name="refresh" size={13} />
              {t('internals.refreshTabBtn')}
            </button>
          </div>
        </div>

        <div className="subtabs" role="tablist">
          <button className={`subtab ${subTab === 'settings' ? 'active' : ''}`} onClick={() => setSubTab('settings')}>
            {isSQLite ? t('internals.tabPragma') : t('internals.tabSettingsDiff')}
          </button>
          <button className={`subtab ${subTab === 'health' ? 'active' : ''}`} onClick={() => setSubTab('health')}>
            {t('internals.tabHealth')}
          </button>
          <button
            className={`subtab ${subTab === 'replication' ? 'active' : ''} ${replCap?.level === 'none' || isSQLite ? 'disabled' : ''}`}
            disabled={replCap?.level === 'none' || isSQLite}
            title={replCap?.reason || (isSQLite ? t('internals.sqliteNoReplTitle') : '')}
            onClick={() => setSubTab('replication')}
          >
            {t('internals.tabReplication')} {replCap?.level === 'none' || isSQLite ? t('internals.unavailableSuffix') : replCap?.level === 'partial' ? '⚠' : ''}
          </button>
          <button
            className={`subtab ${subTab === 'security' ? 'active' : ''} ${secCap?.level === 'none' || isSQLite ? 'disabled' : ''}`}
            disabled={secCap?.level === 'none' || isSQLite}
            title={secCap?.reason || (isSQLite ? t('internals.sqliteNoSecTitle') : '')}
            onClick={() => setSubTab('security')}
          >
            {t('internals.tabSecurity')} {secCap?.level === 'none' || isSQLite ? t('internals.unavailableSuffix') : secCap?.level === 'partial' ? '⚠' : ''}
          </button>
        </div>

        {err && (
          <div className="notice error" style={{ marginTop: 10 }}>
            <Icon name="error" size={14} />
            {err}
          </div>
        )}

        {/* Tab 1 */}
        {subTab === 'settings' && settingsBody}

        {/* Tab 2 */}
        {subTab === 'health' && (
          <div style={{ marginTop: 12, display: 'flex', flexDirection: 'column', gap: 12 }}>
            <div className="toolbar-inline">
              {isSQLite && (
                <div style={{ display: 'flex', gap: 12, flexWrap: 'wrap', fontSize: 12.5 }}>
                  {(
                    [
                      { id: 'quick_check', label: 'PRAGMA quick_check(100)' },
                      { id: 'integrity_check', label: 'PRAGMA integrity_check(100)' },
                      { id: 'foreign_key_check', label: 'PRAGMA foreign_key_check' },
                    ] as const
                  ).map((c) => (
                    <label key={c.id} style={{ display: 'flex', alignItems: 'center', gap: 4 }}>
                      <input
                        type="checkbox"
                        checked={checks.includes(c.id)}
                        onChange={(e) =>
                          setChecks((prev) => (e.target.checked ? [...prev, c.id] : prev.filter((x) => x !== c.id)))
                        }
                      />
                      <span className="mono">{c.label}</span>
                    </label>
                  ))}
                </div>
              )}
              <button className="btn primary" style={{ marginLeft: 'auto' }} disabled={runningHealth} onClick={() => void runHealth()}>
                <Icon name="shield" size={14} />
                {runningHealth ? t('internals.healthRunningBtn') : t('internals.healthRunBtn')}
              </button>
            </div>

            {!health && !runningHealth && (
              <div className="empty-state" style={{ minHeight: 160 }}>
                <Icon name="shield" size={22} />
                <div className="big">{t('internals.healthNotRunTitle')}</div>
                <div className="muted">{t('internals.healthNotRunSub')}</div>
              </div>
            )}

            {health && (
              <>
                <div style={{ display: 'flex', flexDirection: 'column', gap: 8 }}>
                  {(health.items ?? []).map((item) => (
                    <div key={item.id} className={`notice ${item.status === 'ok' ? 'ok' : item.status === 'error' ? 'error' : ''}`}>
                      <Icon name={item.status === 'ok' ? 'check' : item.status === 'error' ? 'error' : 'warning'} size={14} />
                      <div style={{ flex: 1 }}>
                        <b>{item.title}</b>: {item.summary}
                        {item.messages && item.messages.length > 0 && (
                          <div className="mono muted" style={{ fontSize: 11.5, marginTop: 4 }}>
                            {item.messages.slice(0, 10).join(', ')}
                          </div>
                        )}
                      </div>
                    </div>
                  ))}
                </div>

                {health.fkViolations && health.fkViolations.length > 0 && (
                  <section className="card" style={{ marginTop: 4 }}>
                    <div className="card-head">
                      <h3 className="card-title" style={{ margin: 0 }}>{t('internals.fkViolationsTitle', { count: health.fkViolations.length })}</h3>
                      <span className="card-sub">{t('internals.fkViolationsSub')}</span>
                    </div>
                    <table className="table">
                      <thead>
                        <tr>
                          <th>{t('internals.colChildTable')}</th>
                          <th>{t('internals.colRowidOrType')}</th>
                          <th>{t('internals.colParentTable')}</th>
                          <th>FK ID</th>
                          <th>{t('internals.colActions')}</th>
                        </tr>
                      </thead>
                      <tbody>
                        {health.fkViolations.map((v, idx) => (
                          <tr key={idx}>
                            <td className="mono">{v.table}</td>
                            <td className="mono">
                              {v.withoutRowId ? <span className="tag warn">WITHOUT ROWID</span> : `rowid = ${v.rowId}`}
                            </td>
                            <td className="mono">{v.parent}</td>
                            <td className="mono">{v.fkId}</td>
                            <td>
                              <button className="btn sm primary" onClick={() => onOpenSql(v.jumpSql, t('internals.orphanTabTitle', { table: v.table }), true)}>
                                {t('internals.locateOrphanBtn')}
                              </button>
                            </td>
                          </tr>
                        ))}
                      </tbody>
                    </table>
                  </section>
                )}
              </>
            )}
          </div>
        )}

        {/* Tab 3 */}
        {subTab === 'replication' && !isSQLite && (
          <div style={{ marginTop: 12, display: 'flex', flexDirection: 'column', gap: 12 }}>
            {replRep?.degraded && (
              <div className="notice">
                <Icon name="warning" size={14} />
                <div style={{ flex: 1 }}>
                  {replRep.warnings?.join(' ')}
                  {replRep.fixSql && (
                    <button className="btn sm" style={{ marginLeft: 8 }} onClick={() => copyText(replRep.fixSql!, t('internals.copiedGrantWhat'))}>
                      {t('internals.copyGrantSqlBtn')}
                    </button>
                  )}
                </div>
              </div>
            )}

            {subLoading && !replRep && <div className="muted" style={{ padding: 16 }}>{t('internals.loadingRepl')}</div>}

            {replRep?.mysql && (
              <>
                <div className="kpi-grid">
                  <div className="kpi">
                    <div className="kpi-label">{t('internals.kpiRole')}</div>
                    <div className="kpi-value">{replRep.role === 'replica' ? t('internals.roleReplica') : replRep.role === 'primary' ? t('internals.rolePrimary') : t('internals.roleStandalone')}</div>
                    <div className="card-sub">{replRep.mysql.sourceHost ? t('internals.upstreamHost', { host: replRep.mysql.sourceHost, port: replRep.mysql.sourcePort ?? 3306 }) : t('internals.noUpstreamHost')}</div>
                  </div>
                  <div className="kpi">
                    <div className="kpi-label">{t('internals.kpiIoSqlThreads')}</div>
                    <div className="kpi-value" style={{ color: replRep.mysql.ioRunning === 'No' || replRep.mysql.sqlRunning === 'No' ? 'var(--danger)' : undefined }}>
                      {replRep.mysql.isReplica ? `${replRep.mysql.ioRunning} / ${replRep.mysql.sqlRunning}` : '—'}
                    </div>
                  </div>
                  <div className="kpi">
                    <div className="kpi-label">{t('internals.kpiReplLag')}</div>
                    <div className="kpi-value" style={{ fontSize: 16, color: replRep.mysql.secondsBehind === undefined && replRep.mysql.isReplica ? 'var(--danger)' : undefined }}>
                      {replRep.mysql.lagStatus}
                    </div>
                  </div>
                  <div className="kpi">
                    <div className="kpi-label">{t('internals.kpiGtidGap')}</div>
                    <div className="kpi-value mono" style={{ fontSize: 12, wordBreak: 'break-all' }}>
                      {replRep.mysql.gtidGap || t('internals.gtidSynced')}
                    </div>
                  </div>
                </div>

                {replRep.mysql.lastError && (
                  <div className="notice error">
                    <Icon name="error" size={14} />
                    Last Error #{replRep.mysql.lastErrno}: {replRep.mysql.lastError}
                  </div>
                )}

                {replRep.mysql.workers && replRep.mysql.workers.length > 0 && (
                  <table className="table">
                    <thead>
                      <tr>
                        <th>{t('internals.colChannel')}</th>
                        <th>Worker ID</th>
                        <th>{t('internals.colState')}</th>
                        <th>{t('internals.colLastGtid')}</th>
                        <th>{t('internals.colError')}</th>
                      </tr>
                    </thead>
                    <tbody>
                      {replRep.mysql.workers.map((w) => (
                        <tr key={`${w.channelName}-${w.workerId}`}>
                          <td className="mono">{w.channelName || 'default'}</td>
                          <td className="mono">{w.workerId}</td>
                          <td><span className={`tag ${w.serviceState === 'ON' ? 'ok' : 'warn'}`}>{w.serviceState}</span></td>
                          <td className="mono" style={{ fontSize: 11.5 }}>{w.lastAppliedGtid || '—'}</td>
                          <td className="mono" style={{ color: w.lastErrorNumber ? 'var(--danger)' : undefined }}>
                            {w.lastErrorNumber ? `#${w.lastErrorNumber} ${w.lastErrorMsg}` : t('internals.noneError')}
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                )}

                {replRep.mysql.connectedReplicas && replRep.mysql.connectedReplicas.length > 0 && (
                  <table className="table">
                    <thead>
                      <tr>
                        <th>Server ID</th>
                        <th>{t('internals.colDownstreamAddr')}</th>
                        <th>UUID</th>
                      </tr>
                    </thead>
                    <tbody>
                      {replRep.mysql.connectedReplicas.map((r) => (
                        <tr key={r.serverId}>
                          <td className="mono">{r.serverId}</td>
                          <td className="mono">{r.host}:{r.port}</td>
                          <td className="mono muted">{r.uuid || '—'}</td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                )}

                {replRep.controlTemplates && replRep.controlTemplates.length > 0 && (
                  <div style={{ display: 'flex', flexDirection: 'column', gap: 8 }}>
                    {replRep.controlTemplates.map((tpl) => (
                      <div key={tpl.title} className="panel-soft" style={{ padding: 10 }}>
                        <div style={{ display: 'flex', gap: 8, alignItems: 'center' }}>
                          <b>{tpl.title}</b>
                          <span className="muted" style={{ fontSize: 12 }}>{tpl.description}</span>
                          <button className="btn sm" style={{ marginLeft: 'auto' }} onClick={() => onOpenSql(tpl.sql + '\n', tpl.title)}>
                            {t('internals.openInEditorBtn')}
                          </button>
                        </div>
                        {tpl.dangerNote && <div style={{ fontSize: 11.5, color: 'var(--danger)', marginTop: 4 }}>{tpl.dangerNote}</div>}
                      </div>
                    ))}
                  </div>
                )}
              </>
            )}

            {replRep?.postgres && (
              <>
                <div style={{ fontSize: 12.5, color: 'var(--text-2)' }}>
                  {t('internals.pgRoleSummaryPrefix')}<b>{replRep.postgres.inRecovery ? t('internals.pgRoleReplica') : t('internals.pgRolePrimary')}</b>{t('internals.pgCurrentLsnLabel')}<code>{replRep.postgres.currentLsn || '—'}</code>
                </div>
                <table className="table">
                  <thead>
                    <tr>
                      <th>{t('internals.colSlotName')}</th>
                      <th>{t('internals.colSlotTypePlugin')}</th>
                      <th>{t('internals.colActiveState')}</th>
                      <th>{t('internals.colWalStatus')}</th>
                      <th className="num">{t('internals.colRetainedWal')}</th>
                      <th>{t('internals.colActions')}</th>
                    </tr>
                  </thead>
                  <tbody>
                    {(replRep.postgres.slots ?? []).map((sl) => (
                      <tr key={sl.slotName} style={{ background: sl.zombie ? 'rgba(220, 38, 38, 0.08)' : undefined }}>
                        <td className="mono">
                          {sl.zombie && <span className="tag" style={{ background: 'var(--danger)', color: '#fff', marginRight: 6 }}>{t('internals.zombieSlotBadge')}</span>}
                          {sl.slotName}
                        </td>
                        <td className="mono">{sl.slotType}{sl.plugin ? ` · ${sl.plugin}` : ''}</td>
                        <td>
                          <span className={`tag ${sl.active ? 'ok' : 'warn'}`}>{sl.active ? t('internals.activeBadge') : t('internals.inactiveBadge')}</span>
                        </td>
                        <td>
                          <span className={`tag ${sl.walStatus === 'lost' || sl.walStatus === 'unreserved' ? 'warn' : ''}`}>{sl.walStatus || '—'}</span>
                        </td>
                        <td className="num mono" style={{ color: sl.zombie ? 'var(--danger)' : undefined, fontWeight: sl.zombie ? 600 : undefined }}>
                          {formatBytes(sl.retainedWalBytes)}
                        </td>
                        <td>
                          <button className="btn sm danger" onClick={() => void handlePlanDropSlot(sl.slotName)}>
                            {t('internals.dropSlotPlanBtn')}
                          </button>
                        </td>
                      </tr>
                    ))}
                    {(replRep.postgres.slots ?? []).length === 0 && (
                      <tr>
                        <td colSpan={6} className="muted" style={{ textAlign: 'center', padding: 16 }}>{t('internals.noSlotsEmpty')}</td>
                      </tr>
                    )}
                  </tbody>
                </table>

                {(replRep.postgres.standbys ?? []).length > 0 && (
                  <table className="table">
                    <thead>
                      <tr>
                        <th>PID</th>
                        <th>{t('internals.colAppName')}</th>
                        <th>{t('internals.colStandbyAddr')}</th>
                        <th>{t('internals.colSyncMode')}</th>
                        <th className="num">{t('internals.colReplayLagBytes')}</th>
                        <th>Replay Lag</th>
                      </tr>
                    </thead>
                    <tbody>
                      {(replRep.postgres.standbys ?? []).map((sb) => (
                        <tr key={sb.pid}>
                          <td className="mono">{sb.pid}</td>
                          <td className="mono">{sb.applicationName}</td>
                          <td className="mono">{sb.clientAddr}</td>
                          <td><span className="tag">{sb.state} · {sb.syncState}</span></td>
                          <td className="num mono">{formatBytes(sb.replayLagBytes)}</td>
                          <td className="mono muted">{sb.replayLag || '0s'}</td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                )}
              </>
            )}

            {replRep?.mongo && (
              <>
                <div className="kpi-grid">
                  <div className="kpi">
                    <div className="kpi-label">Replica Set</div>
                    <div className="kpi-value mono">{replRep.mongo.setName || 'standalone'}</div>
                    <div className="card-sub">{t('internals.mongoNodeRolePrefix')}{replRep.role}</div>
                  </div>
                  <div className="kpi">
                    <div className="kpi-label">{t('internals.kpiOplogWindow')}</div>
                    <div
                      className="kpi-value"
                      style={{
                        color:
                          replRep.mongo.oplogWindowHours > 0 && replRep.mongo.oplogWindowHours < 4
                            ? 'var(--danger)'
                            : replRep.mongo.oplogWindowHours > 0 && replRep.mongo.oplogWindowHours < 24
                              ? 'var(--warn)'
                              : undefined,
                      }}
                    >
                      {replRep.mongo.oplogWindowHours > 0 ? `${replRep.mongo.oplogWindowHours.toFixed(1)} h` : '—'}
                    </div>
                    <div className="card-sub">{t('internals.oplogWarnSub')}</div>
                  </div>
                  <div className="kpi">
                    <div className="kpi-label">{t('internals.kpiOplogUsed')}</div>
                    <div className="kpi-value">{formatBytes(replRep.mongo.oplogUsedBytes)}</div>
                    <div className="card-sub">{t('internals.oplogMaxSub', { size: formatBytes(replRep.mongo.oplogMaxBytes) })}</div>
                  </div>
                  <div className="kpi">
                    <div className="kpi-label">{t('internals.kpiMembers')}</div>
                    <div className="kpi-value">{replRep.mongo.members.length}</div>
                    <div className="card-sub">
                      {t('internals.mongoHealthyCount', {
                        healthy: replRep.mongo.members.filter((m) => m.health === 1).length,
                        total: replRep.mongo.members.length,
                      })}
                    </div>
                  </div>
                </div>

                <table className="table">
                  <thead>
                    <tr>
                      <th>#</th>
                      <th>{t('internals.colMemberAddr')}</th>
                      <th>{t('internals.colMemberState')}</th>
                      <th>{t('internals.colHealth')}</th>
                      <th className="num">{t('internals.colLagSec')}</th>
                      <th>{t('internals.colSyncSource')}</th>
                      <th>{t('internals.colHeartbeat')}</th>
                    </tr>
                  </thead>
                  <tbody>
                    {replRep.mongo.members.map((m) => (
                      <tr key={m.id}>
                        <td className="mono">{m.id}</td>
                        <td className="mono">{m.name}</td>
                        <td>
                          <span className={`tag ${m.stateStr === 'PRIMARY' ? 'ok' : m.stateStr === 'SECONDARY' ? '' : 'warn'}`}>
                            {m.stateStr}
                          </span>
                        </td>
                        <td>
                          <span className={`tag ${m.health === 1 ? 'ok' : 'danger'}`}>{m.health === 1 ? t('internals.stateHealthy') : t('internals.stateDown')}</span>
                        </td>
                        <td className="num mono" style={{ color: m.lagSec >= 10 ? 'var(--warn)' : undefined }}>
                          {m.lagSec.toFixed(1)}s
                        </td>
                        <td className="mono muted">{m.syncSourceHost || '—'}</td>
                        <td className="mono muted" style={{ fontSize: 11.5 }}>{m.lastHeartbeat || m.optimeDate || '—'}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </>
            )}

            {replRep?.redis && (
              <>
                <div style={{ fontSize: 12.5, fontWeight: 600, marginBottom: 6 }}>
                  {t('internals.redisReplClusterTitle')} · <span className="mono">{replRep.redis.mode} / {replRep.redis.role}</span>
                </div>
                <div className="kpi-grid" style={{ marginBottom: 12 }}>
                  <div className="kpi">
                    <div className="kpi-label">{t('internals.kpiRole')}</div>
                    <div className="kpi-value mono">{replRep.redis.role}</div>
                    <div className="card-sub mono">offset {replRep.redis.masterReplOffset.toLocaleString(locale)}</div>
                  </div>
                  <div className="kpi">
                    <div className="kpi-label">Replicas</div>
                    <div className="kpi-value">{replRep.redis.connectedSlaves}</div>
                    <div className="card-sub">backlog {formatBytes(replRep.redis.replBacklogSize)}</div>
                  </div>
                </div>
                {(replRep.redis.clusterNodes?.length ?? 0) > 0 && (
                  <table className="table">
                    <thead>
                      <tr>
                        <th>Node ID</th>
                        <th>Addr</th>
                        <th>Flags</th>
                        <th>Link</th>
                        <th>Slots</th>
                      </tr>
                    </thead>
                    <tbody>
                      {replRep.redis.clusterNodes!.map((n) => (
                        <tr key={n.nodeId}>
                          <td className="mono">{n.nodeId.slice(0, 12)}</td>
                          <td className="mono">{n.addr}</td>
                          <td><span className={`tag ${n.role === 'master' ? 'ok' : ''}`}>{n.flags}</span></td>
                          <td><span className={`tag ${n.linkState === 'connected' ? 'ok' : 'danger'}`}>{n.linkState}</span></td>
                          <td className="mono">{n.slots || '—'}</td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                )}
              </>
            )}
          </div>
        )}

        {/* Tab 4 */}
        {subTab === 'security' && !isSQLite && (
          <div style={{ marginTop: 12, display: 'flex', flexDirection: 'column', gap: 12 }}>
            <div style={{ display: 'flex', gap: 8, alignItems: 'center', flexWrap: 'wrap' }}>
              <span className="muted" style={{ fontSize: 12 }}>
                {t('internals.privScanSummary', {
                  accounts: (privMat?.accounts?.length ?? 0).toLocaleString(locale),
                  risks: (privMat?.risks?.length ?? 0).toLocaleString(locale),
                })}
              </span>
              <div style={{ marginLeft: 'auto', display: 'flex', gap: 6 }}>
                <button
                  className="btn primary sm"
                  onClick={() => {
                    setPrivOp('create_user');
                    setPrivUser('');
                    setPrivPassword('');
                    setPrivHost(conn.dialect === 'mongodb' ? 'admin' : '%');
                    setPrivEditorOpen((v) => !v);
                  }}
                >
                  <Icon name="plus" size={13} /> {t('internals.privNewOrEditBtn')}
                </button>
                <button className="btn sm" disabled={!privMat} onClick={exportPrivilegesCSV}>
                  {t('internals.privExportCsvBtn')}
                </button>
              </div>
            </div>

            {privEditorOpen && (
              <section className="panel-soft" style={{ padding: 12, display: 'flex', flexDirection: 'column', gap: 10 }}>
                <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
                  <span style={{ fontWeight: 600, fontSize: 12.5 }}>
                    {t('internals.privEditorHeader')}
                  </span>
                  <button className="btn ghost sm" onClick={() => setPrivEditorOpen(false)}>
                    <Icon name="x" size={13} />
                  </button>
                </div>
                <div style={{ display: 'flex', flexWrap: 'wrap', gap: 8, alignItems: 'center' }}>
                  <select
                    value={privOp}
                    onChange={(e) => setPrivOp(e.target.value as PrivilegeOperation)}
                    style={{ height: 28, padding: '0 8px' }}
                  >
                    <option value="create_user">{t('internals.privOpCreate')}</option>
                    <option value="alter_password">{t('internals.privOpAlterPwd')}</option>
                    <option value="grant">{t('internals.privOpGrant')}</option>
                    <option value="revoke">{t('internals.privOpRevoke')}</option>
                    {conn.dialect !== 'mongodb' && <option value="lock_user">{t('internals.privOpLock')}</option>}
                    {conn.dialect !== 'mongodb' && <option value="unlock_user">{t('internals.privOpUnlock')}</option>}
                    <option value="drop_user">{t('internals.privOpDrop')}</option>
                  </select>
                  <input
                    value={privUser}
                    onChange={(e) => setPrivUser(e.target.value)}
                    placeholder={t('internals.privUserPlaceholder')}
                    style={{ height: 28, width: 140, padding: '0 8px' }}
                  />
                  {(isMySQLFamily(conn.dialect) || conn.dialect === 'mongodb') && (
                    <input
                      value={privHost}
                      onChange={(e) => setPrivHost(e.target.value)}
                      placeholder={conn.dialect === 'mongodb' ? t('internals.privMongoAuthDbPlaceholder') : t('internals.privHostPlaceholder')}
                      style={{ height: 28, width: 110, padding: '0 8px' }}
                    />
                  )}
                  {(privOp === 'create_user' || privOp === 'alter_password') && (
                    <input
                      type="password"
                      value={privPassword}
                      onChange={(e) => setPrivPassword(e.target.value)}
                      placeholder={t('internals.privPasswordPlaceholder')}
                      style={{ height: 28, width: 175, padding: '0 8px' }}
                    />
                  )}
                  {(privOp === 'create_user' || privOp === 'grant' || privOp === 'revoke') && (
                    <>
                      <input
                        value={privDatabase}
                        onChange={(e) => setPrivDatabase(e.target.value)}
                        placeholder={t('internals.privScopeDbPlaceholder')}
                        style={{ height: 28, width: 130, padding: '0 8px' }}
                      />
                      <input
                        value={privPrivileges}
                        onChange={(e) => setPrivPrivileges(e.target.value)}
                        placeholder={conn.dialect === 'mongodb' ? t('internals.privMongoRolesPlaceholder') : conn.dialect === 'redis' ? t('internals.privRedisRulesPlaceholder') : t('internals.privSqlPrivsPlaceholder')}
                        style={{ height: 28, width: 200, padding: '0 8px' }}
                      />
                    </>
                  )}
                  <button
                    className="btn primary sm"
                    disabled={privBusy || !privUser.trim()}
                    onClick={async () => {
                      setErr(null);
                      setPrivBusy(true);
                      try {
                        const req: PrivilegeEditRequest = {
                          connId: conn.id,
                          operation: privOp,
                          username: privUser.trim(),
                          host: privHost.trim() || undefined,
                          password: privPassword || undefined,
                          database: privDatabase.trim() || undefined,
                          privileges: privPrivileges.split(',').map((s) => s.trim()).filter(Boolean),
                        };
                        if (demoMode) {
                          const maskedStmt =
                            privOp === 'create_user'
                              ? conn.dialect === 'postgres'
                                ? `CREATE ROLE "${req.username}" WITH LOGIN PASSWORD '***';`
                                : conn.dialect === 'mongodb'
                                  ? `db.getSiblingDB("${req.host || 'admin'}").createUser({ user: "${req.username}", pwd: "***", roles: [{ role: "${req.privileges?.[0] || 'read'}", db: "${req.database || 'shop'}" }] })`
                                  : conn.dialect === 'redis'
                                    ? `ACL SETUSER ${req.username} on >*** ${req.privileges?.join(' ') || '~* +@read'}`
                                    : `CREATE USER '${req.username}'@'${req.host || '%'}' IDENTIFIED BY '***';`
                              : privOp === 'alter_password'
                                ? conn.dialect === 'mongodb'
                                  ? `db.getSiblingDB("${req.host || 'admin'}").changeUserPassword("${req.username}", "***")`
                                  : conn.dialect === 'redis'
                                    ? `ACL SETUSER ${req.username} resetpass >***`
                                    : `ALTER USER '${req.username}'@'${req.host || '%'}' IDENTIFIED BY '***';`
                                : `${privOp.toUpperCase()} ${req.username}`;
                          setPlan({
                            id: `demo-priv-${Date.now()}`,
                            connId: conn.id,
                            kind: `privilege_${privOp}`,
                            engine: conn.dialect,
                            env: conn.env,
                            title: t('internals.privPlanTitle', { op: privOp, user: req.username }),
                            targetObject: req.username,
                            risk: privOp === 'drop_user' ? 'destructive' : 'high',
                            confirmMode: conn.env === 'PROD' ? (privOp === 'drop_user' ? 'conn_and_object' : 'conn_name') : 'click',
                            steps: [{ index: 1, title: `${privOp} ${req.username}`, statement: maskedStmt, lock: 'none' }],
                            combinedScript: maskedStmt,
                            createdAt: Date.now(),
                          });
                        } else {
                          setPlan(await planPrivilegeChangeBackend(req));
                        }
                        setPrivPassword('');
                      } catch (e) {
                        setErr(e instanceof Error ? e.message : String(e));
                      } finally {
                        setPrivBusy(false);
                      }
                    }}
                  >
                    <Icon name="plan" size={13} /> {t('internals.privGenPlanBtn')}
                  </button>
                </div>
              </section>
            )}

            {privMat?.degraded && (
              <div className="notice">
                <Icon name="warning" size={14} />
                <div style={{ flex: 1 }}>
                  {privMat.warnings?.join(' ')}
                  {privMat.fixSql && (
                    <button className="btn sm" style={{ marginLeft: 8 }} onClick={() => copyText(privMat.fixSql!, t('internals.copiedGrantWhat'))}>
                      {t('internals.copyGrantSqlBtn')}
                    </button>
                  )}
                </div>
              </div>
            )}

            {(privMat?.risks?.length ?? 0) > 0 && (
              <div style={{ display: 'flex', flexDirection: 'column', gap: 8 }}>
                {(privMat?.risks ?? []).map((r, i) => (
                  <div key={i} className={`notice ${r.severity === 'high' ? 'error' : ''}`}>
                    <Icon name="warning" size={14} />
                    <div style={{ flex: 1 }}>
                      <b>{r.title}</b> · {r.detail}
                    </div>
                    {r.fixSql && (
                      <div style={{ display: 'flex', gap: 6 }}>
                        <button className="btn sm" onClick={() => copyText(r.fixSql!, t('internals.copiedFixSqlWhat'))}>{t('internals.privCopyFixBtn')}</button>
                        <button
                          className="btn primary sm"
                          onClick={async () => {
                            setErr(null);
                            try {
                              if (demoMode) {
                                setPlan({
                                  id: `demo-fix-${Date.now()}`,
                                  connId: conn.id,
                                  kind: 'privilege_fix_risk',
                                  engine: conn.dialect,
                                  env: conn.env,
                                  title: t('internals.privFixPlanTitle', { subject: r.subject }),
                                  targetObject: r.subject,
                                  risk: 'high',
                                  confirmMode: conn.env === 'PROD' ? 'conn_name' : 'click',
                                  steps: [{ index: 1, title: r.title, statement: r.fixSql!, lock: 'none' }],
                                  combinedScript: r.fixSql!,
                                  createdAt: Date.now(),
                                });
                              } else {
                                setPlan(
                                  await planPrivilegeChangeBackend({
                                    connId: conn.id,
                                    operation: 'fix_risk',
                                    username: r.subject,
                                    rawFixSql: r.fixSql,
                                  })
                                );
                              }
                            } catch (e) {
                              setErr(e instanceof Error ? e.message : String(e));
                            }
                          }}
                        >
                          {t('internals.privGenFixPlanBtn')}
                        </button>
                      </div>
                    )}
                  </div>
                ))}
              </div>
            )}

            <table className="table">
              <thead>
                <tr>
                  <th>{t('internals.colAccountRole')}</th>
                  <th>{conn.dialect === 'postgres' ? t('internals.colRoleAttrs') : t('internals.colHostPlugin')}</th>
                  <th>{t('internals.colCapabilities')}</th>
                  <th>{t('internals.colRisks')}</th>
                  <th>{t('internals.colQuickEdit')}</th>
                </tr>
              </thead>
              <tbody>
                {(privMat?.accounts ?? []).map((a, idx) => (
                  <tr key={`${a.name}-${a.host ?? idx}`}>
                    <td className="mono">{a.name}{a.host ? `@${a.host}` : ''}</td>
                    <td className="mono muted" style={{ fontSize: 12 }}>
                      {conn.dialect === 'postgres' ? (a.memberOf?.join(', ') || t('internals.standaloneRole')) : `${a.authPlugin || '—'}${a.locked ? ' (LOCKED)' : ''}`}
                    </td>
                    <td className="mono" style={{ fontSize: 12 }}>{a.summary}</td>
                    <td>
                      {a.risks && a.risks.length > 0 ? (
                        <span className="tag warn">{a.risks.join(' · ')}</span>
                      ) : (
                        <span className="tag ok">{t('internals.statusNormal')}</span>
                      )}
                    </td>
                    <td>
                      <div style={{ display: 'flex', gap: 4 }}>
                        <button
                          className="btn ghost sm"
                          onClick={() => {
                            setPrivOp('alter_password');
                            setPrivUser(a.name);
                            setPrivHost(a.host || (conn.dialect === 'mongodb' ? 'admin' : '%'));
                            setPrivPassword('');
                            setPrivEditorOpen(true);
                          }}
                        >
                          {t('internals.quickPwdBtn')}
                        </button>
                        <button
                          className="btn ghost sm"
                          onClick={() => {
                            setPrivOp('grant');
                            setPrivUser(a.name);
                            setPrivHost(a.host || (conn.dialect === 'mongodb' ? 'admin' : '%'));
                            setPrivEditorOpen(true);
                          }}
                        >
                          {t('internals.quickPrivBtn')}
                        </button>
                        <button
                          className="btn ghost sm"
                          style={{ color: 'var(--danger)' }}
                          onClick={() => {
                            setPrivOp('drop_user');
                            setPrivUser(a.name);
                            setPrivHost(a.host || (conn.dialect === 'mongodb' ? 'admin' : '%'));
                            setPrivEditorOpen(true);
                          }}
                        >
                          {t('internals.quickDropBtn')}
                        </button>
                      </div>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>

            {privMat?.hbaRules && privMat.hbaRules.length > 0 && (
              <section className="panel-soft" style={{ padding: 10 }}>
                <div style={{ fontSize: 12, fontWeight: 600, marginBottom: 6 }}>{t('internals.hbaTitle', { count: privMat.hbaRules.length })}</div>
                <table className="table">
                  <thead>
                    <tr>
                      <th>{t('internals.colLineNo')}</th>
                      <th>{t('internals.colType')}</th>
                      <th>{t('internals.colAddress')}</th>
                      <th>{t('internals.colUserDb')}</th>
                      <th>{t('internals.colAuthMethod')}</th>
                    </tr>
                  </thead>
                  <tbody>
                    {privMat.hbaRules.map((h) => (
                      <tr key={h.lineNumber}>
                        <td className="mono">{h.lineNumber}</td>
                        <td className="mono">{h.type}</td>
                        <td className="mono">{h.address || 'local'}</td>
                        <td className="mono">{(h.userName ?? []).join(',')} / {(h.database ?? []).join(',')}</td>
                        <td>
                          <span className={`tag ${h.authMethod === 'trust' ? 'warn' : 'ok'}`}>{h.authMethod}</span>
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </section>
            )}
          </div>
        )}
      </section>

      {plan && (
        <ChangePlanBar
          plan={plan}
          connName={conn.name}
          readOnly={conn.readOnly}
          demoMode={demoMode}
          onOpenInEditor={(sql, title) => onOpenSql(sql, title, false)}
          onJobTrack={onJobTrack}
          onApplied={() => {
            setPlan(null);
            if (subTab === 'replication') void loadReplication();
            else if (subTab === 'security') void loadPrivileges();
            else void loadSettings();
          }}
          onClear={() => setPlan(null)}
        />
      )}
    </div>
  );
}
