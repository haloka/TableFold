import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { Icon, type IconName } from './Icon';
import { InternalsView } from './InternalsView';
import { MonitorView } from './MonitorView';
import {
  type ServerDatabasesReport,
  type ServerOverviewReport,
  getServerDatabasesBackend,
  getServerOverviewBackend,
} from '../api/client';
import { type ConnectionInfo, formatBytes } from '../demo/catalog';
import { buildDemoServerDatabases, buildDemoServerOverview } from '../demo/overview';
import { useI18n, type TranslateFn } from '../i18n';
import { isMySQLFamily } from '../lib/cell';
import type { CapabilityManifest, CatalogPath, Job, OverviewSubTab } from '../types';

interface ServerOverviewViewProps {
  conn: ConnectionInfo;
  connections: ConnectionInfo[];
  db: string;
  initialSubTab?: OverviewSubTab;
  initialSubTabSeq?: number;
  demoMode: boolean;
  capabilities?: CapabilityManifest;
  onSubTabChange?: (tab: OverviewSubTab) => void;
  onPickDb: (db: string) => void;
  onScanRedisDb?: (db: string) => void;
  onInspectDb?: (path: CatalogPath) => void;
  onOpenCapacity: (db?: string) => void;
  onOpenInternals: () => void;
  onOpenSql: (sql: string, title: string, autoRun?: boolean) => void;
  onOpenAudit?: () => void;
  onCopy: (text: string, what: string) => void;
  onJobTrack?: (job: Job) => void;
  onDatabasesLoaded?: (connId: string, sizes: Record<string, number>) => void;
}

function formatUptime(sec: number): string {
  if (!sec || sec <= 0) return '0s';
  const d = Math.floor(sec / 86400);
  const h = Math.floor((sec % 86400) / 3600);
  const m = Math.floor((sec % 3600) / 60);
  const s = Math.floor(sec % 60);
  if (d > 0) return `${d}d ${String(h).padStart(2, '0')}h ${String(m).padStart(2, '0')}m`;
  if (h > 0) return `${h}h ${String(m).padStart(2, '0')}m ${String(s).padStart(2, '0')}s`;
  return `${m}m ${String(s).padStart(2, '0')}s`;
}

function formatTTLMs(ms?: number): string {
  if (ms === undefined || ms === null || ms <= 0) return '—';
  const sec = Math.round(ms / 1000);
  if (sec < 60) return `${sec}s`;
  if (sec < 3600) return `${Math.floor(sec / 60)}m ${sec % 60}s`;
  if (sec < 86400) return `${Math.floor(sec / 3600)}h ${Math.floor((sec % 3600) / 60)}m`;
  return `${(sec / 86400).toFixed(1)}d`;
}

function formatDeltaRate(deltaPerSec: number, unit?: string): string {
  if (!Number.isFinite(deltaPerSec)) return '—';
  const abs = Math.abs(deltaPerSec);
  const sign = deltaPerSec > 0.01 ? '+' : deltaPerSec < -0.01 ? '-' : '';
  if (unit === 'bytes') {
    if (abs < 1024) return `${sign}${Math.round(abs)} B/s`;
    return `${sign}${formatBytes(abs)}/s`;
  }
  if (abs === 0) return '0 /s';
  if (abs >= 10000) return `${sign}${Math.round(abs).toLocaleString()} /s`;
  if (abs >= 10) return `${sign}${abs.toFixed(1)} /s`;
  return `${sign}${abs.toFixed(2)} /s`;
}

function toneColor(tone?: string): string | undefined {
  switch (tone) {
    case 'ok':
      return 'var(--ok)';
    case 'warn':
      return 'var(--warn)';
    case 'danger':
      return 'var(--danger)';
    case 'info':
      return 'var(--accent-text)';
    case 'muted':
      return 'var(--muted)';
    default:
      return undefined;
  }
}

function badgeClass(tone?: string): string {
  switch (tone) {
    case 'ok':
      return 'tag ok';
    case 'warn':
      return 'tag warn';
    case 'danger':
      return 'tag danger';
    case 'info':
      return 'tag rule';
    default:
      return 'tag';
  }
}

function resolveKpiLabel(t: TranslateFn, dialect: string, key: string, fallback: string): string {
  if (dialect === 'redis') {
    if (key === 'ops') return t('overview.kpiRedisOps');
    if (key === 'memory') return t('overview.kpiRedisMemory');
    if (key === 'frag') return t('overview.kpiRedisFrag');
    if (key === 'hit_rate') return t('overview.kpiRedisHitRate');
    if (key === 'clients') return t('overview.kpiRedisClients');
  } else if (dialect === 'postgres') {
    if (key === 'tps') return t('overview.kpiPgTps');
    if (key === 'connections') return t('overview.kpiConnections');
    if (key === 'hit_ratio') return t('overview.kpiPgHitRatio');
    if (key === 'xid_age') return t('overview.kpiPgXidAge');
    if (key === 'temp') return t('overview.kpiPgTemp');
  } else if (dialect === 'mongodb') {
    if (key === 'ops') return t('overview.kpiMongoOps');
    if (key === 'connections') return t('overview.kpiConnections');
    if (key === 'wt_cache') return t('overview.kpiMongoWtCache');
    if (key === 'resident') return t('overview.kpiMongoResident');
    if (key === 'network') return t('overview.kpiMongoNetwork');
  } else if (dialect === 'sqlite') {
    if (key === 'file_size') return t('overview.kpiSqliteFileSize');
    if (key === 'wal') return t('overview.kpiSqliteWal');
    if (key === 'freelist') return t('overview.kpiSqliteFreelist');
    if (key === 'pages') return t('overview.kpiSqlitePages');
    if (key === 'objects') return t('overview.kpiSqliteObjects');
  } else {
    if (key === 'qps') return t('overview.kpiMysqlQps');
    if (key === 'connections') return t('overview.kpiConnections');
    if (key === 'buffer_pool') return t('overview.kpiBufferPool');
    if (key === 'hit_ratio') return t('overview.kpiMysqlHitRatio');
    if (key === 'network') return t('overview.kpiMysqlNetwork');
  }
  return fallback;
}

function resolveSectionTitle(t: TranslateFn, dialect: string, id: string, fallback: string): string {
  if (id === 'server') {
    if (dialect === 'mongodb') return t('overview.secMongoServerEnv');
    if (dialect === 'sqlite') return t('overview.secSqliteServerEnv');
    return t('overview.secServerEnv');
  }
  if (id === 'memory') {
    if (dialect === 'redis') return t('overview.secRedisMemory');
    if (dialect === 'postgres') return t('overview.secPgMemory');
    if (dialect === 'mongodb') return t('overview.secMongoMemory');
    if (dialect === 'sqlite') return t('overview.secSqliteMemory');
    return t('overview.secMysqlMemory');
  }
  if (id === 'traffic') {
    if (dialect === 'redis') return t('overview.secRedisTraffic');
    if (dialect === 'postgres') return t('overview.secPgTraffic');
    if (dialect === 'mongodb') return t('overview.secMongoTraffic');
    if (dialect === 'sqlite') return t('overview.secSqliteTraffic');
    return t('overview.secMysqlTraffic');
  }
  return fallback;
}

function resolveSectionLink(t: TranslateFn, dialect: string, secId: string, fallback?: string): string | undefined {
  if (!fallback) return undefined;
  if (secId === 'server') {
    if (dialect === 'redis') return t('overview.linkConfig');
    if (dialect === 'postgres') return t('overview.linkGuc');
    if (dialect === 'mongodb') return t('overview.linkParams');
    if (dialect === 'sqlite') return t('overview.linkPragmas');
    return t('overview.linkVariables');
  }
  if (secId === 'memory') {
    if (dialect === 'redis') return t('overview.linkRedisMem');
    if (dialect === 'postgres') return t('overview.linkPgBloat');
    if (dialect === 'mongodb') return t('overview.linkMongoWt');
    if (dialect === 'sqlite') return t('overview.linkSqliteWal');
    return t('overview.linkCapacity');
  }
  if (secId === 'traffic') {
    if (dialect === 'redis') return t('overview.linkClientsRepl');
    if (dialect === 'mongodb') return t('overview.linkCurrentOp');
    if (dialect === 'sqlite') return t('overview.linkHealthCheck');
    return t('overview.linkSessionsRepl');
  }
  return fallback;
}

function resolveKvLabel(t: TranslateFn, dialect: string, key: string, fallback: string): string {
  switch (key) {
    case 'version':
      return t('overview.kvVersion');
    case 'flavor':
      return t('overview.kvFlavor');
    case 'os':
      return dialect === 'redis' ? t('overview.kvOsKernel') : t('overview.kvOs');
    case 'host':
      return dialect === 'mongodb' ? t('overview.kvHostPid') : t('overview.kvHostPort');
    case 'server_uuid':
      return t('overview.kvServerUuid');
    case 'uptime':
      return t('overview.kvUptime');
    case 'charset':
      return t('overview.kvCharset');
    case 'datadir':
      return t('overview.kvDatadir');
    case 'bp_cfg':
      return t('overview.kvBpCfg');
    case 'bp_hit':
      return t('overview.kvBpHit');
    case 'redo':
      return t('overview.kvRedo');
    case 'tmp_disk':
      return t('overview.kvTmpDisk');
    case 'tbl_cache':
      return t('overview.kvTblCache');
    case 'row_lock':
      return t('overview.kvRowLock');
    case 'isolation':
      return t('overview.kvIsolation');
    case 'open_tables':
      return t('overview.kvOpenTables');
    case 'threads':
      return t('overview.kvThreads');
    case 'conn_hist':
      return t('overview.kvConnHist');
    case 'queries':
      return t('overview.kvQueries');
    case 'topology':
      return dialect === 'mongodb' ? t('overview.kvTopologyRs') : t('overview.kvTopology');
    case 'binlog':
      return t('overview.kvBinlog');
    case 'gtid':
      return t('overview.kvGtid');
    case 'auth_tls':
      return t('overview.kvAuthTls');
    case 'tx_ops':
      return t('overview.kvTxOps');
    case 'arch_gcc':
      return t('overview.kvArchGcc');
    case 'pid_port':
      return t('overview.kvPidPort');
    case 'event_loop':
      return t('overview.kvEventLoop');
    case 'allocator':
      return t('overview.kvAllocator');
    case 'config_file':
      return t('overview.kvConfigFile');
    case 'used_rss':
      return t('overview.kvUsedRss');
    case 'peak':
      return t('overview.kvPeak');
    case 'dataset':
      return t('overview.kvDataset');
    case 'lua':
      return t('overview.kvLua');
    case 'maxmemory':
      return t('overview.kvMaxmemory');
    case 'rdb':
      return t('overview.kvRdb');
    case 'aof':
      return t('overview.kvAof');
    case 'fork':
      return t('overview.kvFork');
    case 'clients':
      return t('overview.kvClients');
    case 'hist_conns':
      return t('overview.kvHistConns');
    case 'total_cmds':
      return t('overview.kvTotalCmds');
    case 'net_io':
      return t('overview.kvNetIo');
    case 'exp_evict':
      return t('overview.kvExpEvict');
    case 'cpu':
      return t('overview.kvCpu');
    case 'repl':
      return t('overview.kvRepl');
    case 'pubsub':
      return t('overview.kvPubsub');
    case 'build':
      return t('overview.kvBuild');
    case 'addr':
      return t('overview.kvAddr');
    case 'pid':
      return t('overview.kvPid');
    case 'encoding':
      return dialect === 'sqlite' ? t('overview.kvTextEncoding') : t('overview.kvEncoding');
    case 'tz':
      return t('overview.kvTz');
    case 'shared_buffers':
      return t('overview.kvSharedBuffers');
    case 'eff_cache':
      return t('overview.kvEffCache');
    case 'work_mem':
      return t('overview.kvWorkMem');
    case 'wal':
      return t('overview.kvWal');
    case 'hit':
      return t('overview.kvHit');
    case 'xid':
      return t('overview.kvXid');
    case 'autovac':
      return t('overview.kvAutovac');
    case 'checksums':
      return t('overview.kvChecksums');
    case 'conns':
      return dialect === 'mongodb' ? t('overview.kvMongoConns') : t('overview.kvConns');
    case 'commits':
      return t('overview.kvCommits');
    case 'deadlocks':
      return t('overview.kvDeadlocks');
    case 'role':
      return t('overview.kvRole');
    case 'standbys':
      return t('overview.kvStandbys');
    case 'slots':
      return t('overview.kvSlots');
    case 'archive':
      return t('overview.kvArchive');
    case 'conf_reload':
      return t('overview.kvConfReload');
    case 'process':
      return t('overview.kvProcess');
    case 'arch':
      return t('overview.kvArch');
    case 'read_pref':
      return t('overview.kvReadPref');
    case 'wt_used':
      return t('overview.kvWtUsed');
    case 'wt_dirty':
      return t('overview.kvWtDirty');
    case 'read_tkt':
      return t('overview.kvReadTkt');
    case 'write_tkt':
      return t('overview.kvWriteTkt');
    case 'res_mem':
      return t('overview.kvResMem');
    case 'virt_mem':
      return t('overview.kvVirtMem');
    case 'conn_tot':
      return t('overview.kvConnTot');
    case 'net':
      return t('overview.kvNet');
    case 'reqs':
      return t('overview.kvReqs');
    case 'ops_rw':
      return t('overview.kvOpsRw');
    case 'ops_cmd':
      return t('overview.kvOpsCmd');
    case 'file':
      return t('overview.kvFile');
    case 'open_mode':
      return t('overview.kvOpenMode');
    case 'schema_ver':
      return t('overview.kvSchemaVer');
    case 'compile':
      return t('overview.kvCompile');
    case 'page_size':
      return t('overview.kvPageSize');
    case 'freelist':
      return t('overview.kvFreelist');
    case 'wal_size':
      return t('overview.kvWalSize');
    case 'cache_size':
      return t('overview.kvCacheSize');
    case 'auto_vac':
      return t('overview.kvAutoVac');
    case 'journal':
      return t('overview.kvJournal');
    case 'sync':
      return t('overview.kvSync');
    case 'fk':
      return t('overview.kvFk');
    case 'busy':
      return t('overview.kvBusy');
    case 'objs':
      return t('overview.kvObjs');
    default:
      return fallback;
  }
}

export function ServerOverviewView({
  conn,
  connections,
  db,
  initialSubTab,
  initialSubTabSeq,
  demoMode,
  capabilities,
  onSubTabChange,
  onPickDb,
  onScanRedisDb,
  onInspectDb,
  onOpenCapacity,
  onOpenInternals,
  onOpenSql,
  onOpenAudit,
  onCopy,
  onJobTrack,
  onDatabasesLoaded,
}: ServerOverviewViewProps) {
  const { locale, t } = useI18n();
  const [subTab, setSubTab] = useState<OverviewSubTab>(initialSubTab ?? 'overview');
  const [report, setReport] = useState<ServerOverviewReport | null>(() => (demoMode ? buildDemoServerOverview(conn, 0) : null));
  const [prevReport, setPrevReport] = useState<ServerOverviewReport | null>(null);
  const [dbReport, setDbReport] = useState<ServerDatabasesReport | null>(() => (demoMode ? buildDemoServerDatabases(conn) : null));
  const [loading, setLoading] = useState(!demoMode);
  const [loadingDbs, setLoadingDbs] = useState(false);
  const [err, setErr] = useState<string | null>(null);
  const [autoRefreshSec, setAutoRefreshSec] = useState<0 | 3 | 5 | 15 | 30>(0);
  const [varCountOverride, setVarCountOverride] = useState<number | null>(null);
  const [procCountOverride, setProcCountOverride] = useState<number | null>(null);
  const [dbSearch, setDbSearch] = useState('');
  const [statusSearch, setStatusSearch] = useState('');
  const [statusCategory, setStatusCategory] = useState<string>('ALL');
  const [cmdSearch, setCmdSearch] = useState('');

  const demoTickRef = useRef(0);
  const currentReportRef = useRef<ServerOverviewReport | null>(report);
  const overviewReqSeqRef = useRef(0);
  const dbReqSeqRef = useRef(0);
  const dbInFlightRef = useRef(false);

  const selectSubTab = useCallback(
    (next: OverviewSubTab) => {
      setSubTab(next);
      onSubTabChange?.(next);
    },
    [onSubTabChange]
  );

  useEffect(() => {
    if (initialSubTab) setSubTab(initialSubTab);
  }, [initialSubTab, initialSubTabSeq]);

  const loadDatabases = useCallback(async () => {
    if (dbInFlightRef.current) return;
    dbInFlightRef.current = true;
    const reqSeq = ++dbReqSeqRef.current;
    const targetConnId = conn.id;
    setLoadingDbs(true);
    try {
      const res = demoMode ? buildDemoServerDatabases(conn) : await getServerDatabasesBackend(targetConnId);
      if (reqSeq !== dbReqSeqRef.current) return;
      setDbReport(res);
      const sizeMap: Record<string, number> = {};
      for (const item of res.databases ?? []) {
        if (item.totalBytes && item.totalBytes > 0) {
          sizeMap[item.name] = item.totalBytes;
        }
      }
      if (Object.keys(sizeMap).length > 0) {
        onDatabasesLoaded?.(targetConnId, sizeMap);
      }
    } catch (e) {
      if (reqSeq === dbReqSeqRef.current) {
        setErr(e instanceof Error ? e.message : String(e));
      }
    } finally {
      dbInFlightRef.current = false;
      if (reqSeq === dbReqSeqRef.current) {
        setLoadingDbs(false);
      }
    }
  }, [conn, demoMode, onDatabasesLoaded]);

  const loadOverview = useCallback(
    async (opts?: { includeDatabases?: boolean }) => {
      const reqSeq = ++overviewReqSeqRef.current;
      const targetConnId = conn.id;
      setErr(null);
      setLoading(true);
      try {
        let next: ServerOverviewReport;
        if (demoMode) {
          demoTickRef.current += 1;
          next = buildDemoServerOverview(conn, demoTickRef.current);
        } else {
          next = await getServerOverviewBackend(targetConnId);
        }
        if (reqSeq !== overviewReqSeqRef.current) return;
        const cur = currentReportRef.current;
        if (cur && cur.connId === next.connId) {
          setPrevReport(cur);
        }
        currentReportRef.current = next;
        setReport(next);
        if (next.databasesLoaded && (next.databases?.length ?? 0) > 0) {
          const sizeMap: Record<string, number> = {};
          for (const item of next.databases) {
            if (item.totalBytes && item.totalBytes > 0) sizeMap[item.name] = item.totalBytes;
          }
          if (Object.keys(sizeMap).length > 0) {
            onDatabasesLoaded?.(targetConnId, sizeMap);
          }
        } else if (opts?.includeDatabases === true) {
          void loadDatabases();
        }
      } catch (e) {
        if (reqSeq === overviewReqSeqRef.current) {
          setErr(e instanceof Error ? e.message : String(e));
        }
      } finally {
        if (reqSeq === overviewReqSeqRef.current) {
          setLoading(false);
        }
      }
    },
    [conn, demoMode, loadDatabases, onDatabasesLoaded]
  );

  // Initial load on connection switch
  useEffect(() => {
    demoTickRef.current = 0;
    overviewReqSeqRef.current += 1;
    dbReqSeqRef.current += 1;
    dbInFlightRef.current = false;
    setPrevReport(null);
    setVarCountOverride(null);
    setProcCountOverride(null);
    setStatusCategory('ALL');
    if (demoMode) {
      const ov = buildDemoServerOverview(conn, 0);
      const dbs = buildDemoServerDatabases(conn);
      currentReportRef.current = ov;
      setReport(ov);
      setDbReport(dbs);
      setLoading(false);
      const sizeMap: Record<string, number> = {};
      for (const item of dbs.databases) {
        if (item.totalBytes && item.totalBytes > 0) sizeMap[item.name] = item.totalBytes;
      }
      if (Object.keys(sizeMap).length > 0) onDatabasesLoaded?.(conn.id, sizeMap);
      return;
    }
    currentReportRef.current = null;
    setReport(null);
    setDbReport(null);
    void loadOverview({ includeDatabases: true });
    return () => {
      overviewReqSeqRef.current += 1;
      dbReqSeqRef.current += 1;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [conn.id, demoMode]);

  // Lightweight auto-refresh timer (NEVER triggers heavyweight database table scans)
  useEffect(() => {
    if (autoRefreshSec <= 0) return;
    const timer = window.setInterval(() => {
      void loadOverview({ includeDatabases: false });
    }, autoRefreshSec * 1000);
    return () => window.clearInterval(timer);
  }, [autoRefreshSec, loadOverview]);

  const dtSec = useMemo(() => {
    if (!report || !prevReport || report.connId !== prevReport.connId) return 0;
    const ms = report.collectedUnixMs - prevReport.collectedUnixMs;
    return ms > 200 ? ms / 1000 : 0;
  }, [report, prevReport]);

  const prevCounterMap = useMemo(() => {
    const m = new Map<string, number>();
    for (const c of prevReport?.statusCounters ?? []) {
      if (c.numValue !== undefined) m.set(c.name, c.numValue);
    }
    return m;
  }, [prevReport]);

  const prevCmdMap = useMemo(() => {
    const m = new Map<string, number>();
    for (const c of prevReport?.commands ?? []) {
      m.set(c.command, c.calls);
    }
    return m;
  }, [prevReport]);

  const liveKpis = useMemo(() => {
    if (!report) return [];
    if (dtSec <= 0 || !prevReport?.rateCounters || !report.rateCounters) return report.kpis;
    return report.kpis.map((k) => {
      if (k.key === 'qps' && report.rateCounters!.qps !== undefined && prevReport.rateCounters!.qps !== undefined) {
        const qps = Math.max(0, (report.rateCounters!.qps - prevReport.rateCounters!.qps) / dtSec);
        const tps =
          report.rateCounters!.tps !== undefined && prevReport.rateCounters!.tps !== undefined
            ? Math.max(0, (report.rateCounters!.tps - prevReport.rateCounters!.tps) / dtSec)
            : 0;
        return { ...k, value: `${Math.round(qps).toLocaleString()} / ${Math.round(tps).toLocaleString()}`, badge: t('overview.liveDeltaBadge', { sec: dtSec.toFixed(1) }) };
      }
      if (k.key === 'ops' && report.rateCounters!.ops !== undefined && prevReport.rateCounters!.ops !== undefined) {
        const ops = Math.max(0, (report.rateCounters!.ops - prevReport.rateCounters!.ops) / dtSec);
        return { ...k, value: `${Math.round(ops).toLocaleString()} ops/s`, badge: t('overview.liveDeltaBadge', { sec: dtSec.toFixed(1) }) };
      }
      if (k.key === 'network' && report.rateCounters!.bytes_in !== undefined && prevReport.rateCounters!.bytes_in !== undefined) {
        const inR = Math.max(0, (report.rateCounters!.bytes_in - prevReport.rateCounters!.bytes_in) / dtSec);
        const outR = Math.max(0, ((report.rateCounters!.bytes_out ?? 0) - (prevReport.rateCounters!.bytes_out ?? 0)) / dtSec);
        return { ...k, value: `${formatBytes(inR)}/s / ${formatBytes(outR)}/s` };
      }
      return k;
    });
  }, [dtSec, prevReport, report, t]);

  const activeDatabases = useMemo(() => {
    if (report?.databasesLoaded && report.databases.length > 0) return report.databases;
    return dbReport?.databases ?? report?.databases ?? [];
  }, [dbReport, report]);

  const filteredDatabases = useMemo(() => {
    const q = dbSearch.trim().toLowerCase();
    if (!q) return activeDatabases;
    return activeDatabases.filter(
      (d) =>
        d.name.toLowerCase().includes(q) ||
        (d.charset ?? '').toLowerCase().includes(q) ||
        (d.owner ?? '').toLowerCase().includes(q) ||
        (d.extra ?? '').toLowerCase().includes(q)
    );
  }, [activeDatabases, dbSearch]);

  const statusCategories = useMemo(() => {
    const counts = new Map<string, number>();
    for (const c of report?.statusCounters ?? []) {
      counts.set(c.category, (counts.get(c.category) ?? 0) + 1);
    }
    return Array.from(counts.entries());
  }, [report]);

  const filteredStatusCounters = useMemo(() => {
    const q = statusSearch.trim().toLowerCase();
    return (report?.statusCounters ?? []).filter((c) => {
      if (statusCategory !== 'ALL' && c.category !== statusCategory) return false;
      if (!q) return true;
      return c.name.toLowerCase().includes(q) || c.category.toLowerCase().includes(q) || c.value.toLowerCase().includes(q);
    });
  }, [report, statusCategory, statusSearch]);

  const filteredCommands = useMemo(() => {
    const q = cmdSearch.trim().toLowerCase();
    return (report?.commands ?? []).filter((c) => !q || c.command.toLowerCase().includes(q));
  }, [cmdSearch, report]);

  const isRedis = conn.dialect === 'redis';
  const isSQLite = conn.dialect === 'sqlite';
  const isPG = conn.dialect === 'postgres';
  const isMongo = conn.dialect === 'mongodb';

  const dbTabLabel = isRedis ? t('overview.tabKeyspaces') : isSQLite ? t('overview.tabAttachedDbs') : t('overview.tabDatabases');
  const varTabLabel = isPG
    ? t('overview.tabGuc')
    : isRedis
      ? t('overview.tabConfig')
      : isSQLite
        ? t('overview.tabPragma')
        : t('overview.tabVariables');
  const statusTabLabel = isRedis ? t('overview.tabInfoStatus') : t('overview.tabStatus');
  const procTabLabel = isRedis ? t('overview.tabClients') : t('overview.tabProcesses');

  const dbCountDisplay = activeDatabases.length > 0 ? activeDatabases.length : (report?.databaseCount ?? 0);
  const varCountDisplay = varCountOverride ?? report?.variableCount ?? 0;
  const statusCountDisplay = report?.statusCount ?? report?.statusCounters?.length ?? 0;
  const procCountDisplay = procCountOverride ?? report?.processCount ?? 0;
  const cmdCountDisplay = report?.commandCount ?? report?.commands?.length ?? 0;

  const copyEnvReport = () => {
    if (!report) return;
    const lines: string[] = [
      `# ${conn.name} (${conn.env}) · ${report.flavor || report.engine.toUpperCase()} ${report.version}`,
      `- Host: ${report.hostDisplay}`,
      `- Topology: ${report.roleBadge || report.topology || 'standalone'}${report.readOnly ? ' · READ-ONLY' : ''}`,
      ...(report.os ? [`- OS: ${report.os}`] : []),
      ...(report.uptimeSec > 0 ? [`- Uptime: ${formatUptime(report.uptimeSec)}`] : []),
      '',
      '## Key Metrics',
      ...liveKpis.map((k) => `- ${resolveKpiLabel(t, conn.dialect, k.key, k.label)}: ${k.value}${k.badge ? ` (${k.badge})` : ''}`),
    ];
    for (const sec of report.sections) {
      lines.push('', `## ${resolveSectionTitle(t, conn.dialect, sec.id, sec.title)}`);
      for (const item of sec.items) {
        lines.push(`- ${resolveKvLabel(t, conn.dialect, item.key, item.label)}: ${item.fullText || item.value}`);
      }
    }
    if (report.flags.length > 0) {
      lines.push('', '## Runtime Flags', report.flags.map((f) => `[${f.label}]`).join(' '));
    }
    onCopy(lines.join('\n'), t('overview.copiedReportToast'));
  };

  const handleSectionLink = (dest?: string) => {
    if (dest === 'settings') selectSubTab('variables');
    else if (dest === 'sessions') selectSubTab('processes');
    else if (dest === 'capacity') onOpenCapacity(db);
    else if (dest === 'replication') onOpenInternals();
  };

  const renderDbTableRows = (rows: typeof activeDatabases, compact: boolean) => {
    const list = compact ? rows.slice(0, 6) : rows;
    if (list.length === 0) {
      return (
        <div className="muted" style={{ padding: '18px 8px', textAlign: 'center', fontSize: 12 }}>
          {report && !report.databasesLoaded && !dbReport ? t('overview.dbSummaryLazyNotice') : t('overview.noDatabasesMatch')}
        </div>
      );
    }

    if (isRedis) {
      return (
        <table className="table ov-table">
          <thead>
            <tr>
              <th>{t('overview.colDb')}</th>
              <th className="num">{t('overview.colKeys')}</th>
              <th className="num">{t('overview.colExpires')}</th>
              <th>{t('overview.colImmortalPct')}</th>
              <th className="num">{t('overview.colAvgTtl')}</th>
              <th>{t('overview.colActions')}</th>
            </tr>
          </thead>
          <tbody>
            {list.map((d) => {
              const imm = d.immortalPct ?? 0;
              const immColor = imm >= 80 ? 'var(--warn)' : imm <= 30 ? 'var(--ok)' : 'var(--accent-text)';
              return (
                <tr key={d.name} className={d.name === db ? 'ov-active-db-row' : undefined}>
                  <td className="mono" style={{ fontWeight: 700, cursor: 'pointer' }} onClick={() => onPickDb(d.name)}>
                    {d.name}
                  </td>
                  <td className="num mono">{d.objectCount.toLocaleString(locale)}</td>
                  <td className="num mono">{(d.expires ?? 0).toLocaleString(locale)}</td>
                  <td>
                    <div className="ov-bar-cell">
                      <span className="mono" style={{ color: immColor, minWidth: 44 }}>{imm.toFixed(1)}%</span>
                      <div className="ov-track">
                        <div className="ov-track-fill" style={{ width: `${Math.max(4, Math.min(100, imm))}%`, background: immColor }} />
                      </div>
                    </div>
                  </td>
                  <td className="num mono muted">{d.avgTtlMs && d.avgTtlMs > 0 ? formatTTLMs(d.avgTtlMs) : t('overview.immortalNone')}</td>
                  <td>
                    <div style={{ display: 'flex', gap: 4 }}>
                      {onScanRedisDb && (
                        <button className="btn sm" onClick={() => onScanRedisDb(d.name)}>
                          {t('overview.actionScan')}
                        </button>
                      )}
                      {onInspectDb && (
                        <button className="btn sm ghost" onClick={() => onInspectDb({ catalog: d.name, kind: 'database', name: d.name })}>
                          {t('overview.actionDetails')}
                        </button>
                      )}
                    </div>
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>
      );
    }

    return (
      <table className="table ov-table">
        <thead>
          <tr>
            <th>{t('overview.colDatabase')}</th>
            <th className="num">{isMongo ? t('overview.colCollections') : isPG ? t('overview.colExtra') : t('overview.colTables')}</th>
            {(isMySQLFamily(conn.dialect) || isMongo) && (
              <>
                <th className="num">{t('overview.colDataSize')}</th>
                <th className="num">{t('overview.colIndexSize')}</th>
              </>
            )}
            <th>{t('overview.colTotalSize')}</th>
            <th>{isPG ? t('overview.colOwner') : isSQLite ? t('overview.colExtra') : t('overview.colCharset')}</th>
            {!compact && <th>{t('overview.colActions')}</th>}
          </tr>
        </thead>
        <tbody>
          {list.map((d) => {
            const totalText = d.totalBytes !== undefined && d.totalBytes !== null ? formatBytes(d.totalBytes) : '—';
            const pct = Math.max(0, Math.min(100, d.sharePct ?? 0));
            return (
              <tr
                key={d.name}
                className={d.name === db || db.startsWith(`${d.name}/`) ? 'ov-active-db-row' : undefined}
              >
                <td
                  className="mono"
                  style={{ fontWeight: 600, cursor: 'pointer' }}
                  onClick={() => onPickDb(isPG ? `${d.name}/public` : d.name)}
                >
                  {d.name}
                </td>
                <td className="num mono muted">
                  {isPG ? (d.extra || '—') : d.objectCount.toLocaleString(locale)}
                </td>
                {(isMySQLFamily(conn.dialect) || isMongo) && (
                  <>
                    <td className="num mono muted">{d.dataBytes !== undefined ? formatBytes(d.dataBytes) : '—'}</td>
                    <td className="num mono muted">{d.indexBytes !== undefined ? formatBytes(d.indexBytes) : '—'}</td>
                  </>
                )}
                <td>
                  <div className="ov-bar-cell">
                    <span className="mono" style={{ fontWeight: 600, minWidth: 68 }}>{totalText}</span>
                    <div className="ov-track">
                      <div className="ov-track-fill" style={{ width: `${Math.max(pct > 0 ? 3 : 0, pct)}%`, background: 'var(--accent-hi)' }} />
                    </div>
                    <span className="mono muted" style={{ fontSize: 10.5, minWidth: 34 }}>{pct.toFixed(1)}%</span>
                  </div>
                </td>
                <td className="mono muted" style={{ maxWidth: 160, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }} title={d.extra || d.collation || d.charset || d.owner}>
                  {isPG ? (d.owner || '—') : isSQLite ? (d.extra || '—') : (d.charset || d.extra || '—')}
                </td>
                {!compact && (
                  <td>
                    <div style={{ display: 'flex', gap: 4 }}>
                      <button className="btn sm" onClick={() => onPickDb(isPG ? `${d.name}/public` : d.name)}>
                        {t('overview.actionSwitchDb')}
                      </button>
                      {onInspectDb && (
                        <button className="btn sm ghost" onClick={() => onInspectDb({ catalog: d.name, kind: 'database', name: d.name })}>
                          {t('overview.actionDetails')}
                        </button>
                      )}
                      <button className="btn sm ghost" onClick={() => onOpenCapacity(isPG ? `${d.name}/public` : d.name)}>
                        {t('overview.actionCapacity')}
                      </button>
                    </div>
                  </td>
                )}
              </tr>
            );
          })}
        </tbody>
      </table>
    );
  };

  const sectionIcon = (id: string): IconName => (id === 'server' ? 'server' : id === 'memory' ? 'cpu' : 'activity');

  return (
    <div className="ov-page">
      {/* Hero Identity & Control Strip */}
      <header className="ov-hero">
        <div className="ov-hero-left">
          <div className="ov-hero-title-row">
            <span className={`env-tag env-${conn.env}`}>{conn.env}</span>
            <h2 className="ov-hero-name">{conn.name}</h2>
            <span className="ov-hero-ver mono">
              {report?.rawVersion || `${report?.flavor || conn.dialect.toUpperCase()} ${report?.version || conn.serverVersion}`}
            </span>
            {report?.roleBadge && <span className="tag ok">{report.roleBadge}</span>}
            {report?.tlsVersion &&
              !['—', 'off', 'no', 'disabled', 'false'].includes(report.tlsVersion.trim().toLowerCase()) && (
                <span className="tag">{report.tlsVersion}</span>
              )}
            {report?.protocolBadge && <span className="tag">{report.protocolBadge}</span>}
            {(report?.readOnly ?? conn.readOnly) && <span className="tag warn">READ-ONLY</span>}
          </div>
          <div className="ov-hero-meta mono">
            <span>{report?.hostDisplay || conn.host}</span>
            {report && report.uptimeSec > 0 && (
              <>
                <span>·</span>
                <span>
                  {t('overview.uptimeLabel')}: {formatUptime(report.uptimeSec)}
                </span>
              </>
            )}
            {report?.pid && (
              <>
                <span>·</span>
                <span>{t('overview.pidLabel', { pid: report.pid })}</span>
              </>
            )}
            {report?.serverId && (
              <>
                <span>·</span>
                <span>{t('overview.serverIdLabel', { id: report.serverId })}</span>
              </>
            )}
            {report && (
              <>
                <span>·</span>
                <span>{t('overview.collectedMs', { ms: report.durationMs })}</span>
              </>
            )}
          </div>
        </div>

        <div className="ov-hero-controls">
          <label className={`ov-auto-pill ${autoRefreshSec > 0 ? 'on' : ''}`}>
            <span className={`ov-auto-dot ${autoRefreshSec > 0 ? 'on' : ''}`} />
            <select
              className="ov-auto-select"
              aria-label={t('overview.autoRefreshOff')}
              value={autoRefreshSec}
              onChange={(e) => setAutoRefreshSec(Number(e.target.value) as 0 | 3 | 5 | 15 | 30)}
            >
              <option value={0}>{t('overview.autoRefreshOff')}</option>
              <option value={3}>{t('overview.autoRefreshOn', { sec: 3 })}</option>
              <option value={5}>{t('overview.autoRefreshOn', { sec: 5 })}</option>
              <option value={15}>{t('overview.autoRefreshOn', { sec: 15 })}</option>
              <option value={30}>{t('overview.autoRefreshOn', { sec: 30 })}</option>
            </select>
          </label>
          <button
            className="btn sm"
            onClick={() => void loadOverview({ includeDatabases: !isRedis && !isSQLite })}
            disabled={loading}
          >
            <Icon name="refresh" size={13} />
            {loading ? t('overview.refreshingBtn') : t('overview.refreshBtn')}
          </button>
          <button className="btn sm primary" onClick={copyEnvReport} disabled={!report}>
            <Icon name="copy" size={13} />
            {t('overview.copyReportBtn')}
          </button>
        </div>
      </header>

      {/* 6 Sub-Tabs Bar (HeidiSQL-inspired multi-view) */}
      <nav className="ov-subtabs" role="tablist">
        <button className={`ov-subtab ${subTab === 'overview' ? 'active' : ''}`} onClick={() => selectSubTab('overview')}>
          <Icon name="activity" size={13} />
          <span>{t('overview.tabOverview')}</span>
        </button>
        <button className={`ov-subtab ${subTab === 'databases' ? 'active' : ''}`} onClick={() => selectSubTab('databases')}>
          <Icon name="database" size={13} />
          <span>{dbTabLabel}</span>
          <span className="ov-subtab-cnt mono">{dbCountDisplay}</span>
        </button>
        <button className={`ov-subtab ${subTab === 'variables' ? 'active' : ''}`} onClick={() => selectSubTab('variables')}>
          <Icon name="sliders" size={13} />
          <span>{varTabLabel}</span>
          <span className="ov-subtab-cnt mono">{varCountDisplay}</span>
        </button>
        <button className={`ov-subtab ${subTab === 'status' ? 'active' : ''}`} onClick={() => selectSubTab('status')}>
          <Icon name="zap" size={13} />
          <span>{statusTabLabel}</span>
          <span className="ov-subtab-cnt mono">{statusCountDisplay}</span>
        </button>
        <button
          className={`ov-subtab ${subTab === 'processes' ? 'active' : ''} ${isSQLite ? 'disabled' : ''}`}
          disabled={isSQLite}
          title={isSQLite ? t('overview.sqliteNoProcesses') : undefined}
          onClick={() => selectSubTab('processes')}
        >
          <Icon name="terminal" size={13} />
          <span>{procTabLabel}</span>
          {!isSQLite && <span className="ov-subtab-cnt mono">{procCountDisplay}</span>}
        </button>
        <button className={`ov-subtab ${subTab === 'commands' ? 'active' : ''}`} onClick={() => selectSubTab('commands')}>
          <Icon name="barChart" size={13} />
          <span>{t('overview.tabCommands')}</span>
          <span className="ov-subtab-cnt mono">{cmdCountDisplay}</span>
        </button>
      </nav>

      {/* Body */}
      <div className="ov-body">
        {err && (
          <div className="notice error">
            <Icon name="error" size={14} />
            <span style={{ flex: 1 }}>{err}</span>
            <button className="btn sm" onClick={() => void loadOverview({ includeDatabases: true })}>
              {t('overview.retryBtn')}
            </button>
          </div>
        )}

        {report?.warnings && report.warnings.length > 0 && (
          <div className="notice warn">
            <Icon name="warning" size={14} />
            <span>{report.warnings.join(' · ')}</span>
          </div>
        )}

        {loading && !report && (
          <div className="card" style={{ padding: 28, textAlign: 'center' }}>
            <span className="muted">{t('overview.loadingOverview')}</span>
          </div>
        )}

        {/* SubTab 1: Overview */}
        {subTab === 'overview' && report && (
          <>
            {/* Row 1: 5 Pulse KPI Cards */}
            <section className="ov-kpi-row">
              {liveKpis.map((k) => (
                <div key={k.key} className="ov-kpi-card">
                  <div className="ov-kpi-top">
                    <span className="ov-kpi-label">{resolveKpiLabel(t, conn.dialect, k.key, k.label)}</span>
                    {k.badge && <span className={badgeClass(k.badgeTone)}>{k.badge}</span>}
                  </div>
                  <div className="ov-kpi-value mono" title={k.value}>{k.value}</div>
                  <div className="ov-track">
                    <div
                      className="ov-track-fill"
                      style={{
                        width: `${Math.max(4, Math.min(100, k.barPct))}%`,
                        background: toneColor(k.barTone) ?? 'var(--accent-hi)',
                      }}
                    />
                  </div>
                </div>
              ))}
            </section>

            {/* Row 2: 3-Column Archive Cards */}
            <section className="ov-archive-grid">
              {report.sections.map((sec) => {
                const localizedLink = resolveSectionLink(t, conn.dialect, sec.id, sec.linkText);
                return (
                  <div key={sec.id} className="ov-archive-card">
                    <div className="ov-archive-head">
                      <div className="ov-archive-title">
                        <Icon name={sectionIcon(sec.id)} size={14} style={{ color: 'var(--accent-text)' }} />
                        <span>{resolveSectionTitle(t, conn.dialect, sec.id, sec.title)}</span>
                      </div>
                      {localizedLink && (
                        <button type="button" className="ov-link-btn" onClick={() => handleSectionLink(sec.linkDest)}>
                          {localizedLink}
                        </button>
                      )}
                    </div>
                    <div className="ov-kv-list">
                      {sec.items.map((item) => {
                        const localizedLabel = resolveKvLabel(t, conn.dialect, item.key, item.label);
                        return (
                          <div key={item.key} className="ov-kv-row">
                            <span className="ov-kv-label">{localizedLabel}</span>
                            <div className="ov-kv-val-wrap" title={item.fullText || item.value}>
                              <span className="ov-kv-value mono" style={{ color: toneColor(item.tone) }}>
                                {item.value || '—'}
                              </span>
                              {item.copyable && item.value && item.value !== '—' && (
                                <button
                                  type="button"
                                  className="ov-copy-icon"
                                  aria-label={localizedLabel}
                                  onClick={() => onCopy(item.fullText || item.value, t('overview.copiedValueToast', { label: localizedLabel }))}
                                >
                                  <Icon name="copy" size={11} />
                                </button>
                              )}
                            </div>
                          </div>
                        );
                      })}
                    </div>
                  </div>
                );
              })}
            </section>

            {/* Row 3: Feature & Config Flags Strip */}
            {report.flags.length > 0 && (
              <section className="ov-flags-strip">
                <span className="ov-flags-label">{t('overview.flagsLabel')}</span>
                <div className="ov-flags-list">
                  {report.flags.map((f, i) => (
                    <span key={`${f.label}-${i}`} className={badgeClass(f.tone)}>
                      {f.label}
                    </span>
                  ))}
                </div>
              </section>
            )}

            {/* Row 4: Bottom Split Deck */}
            <section className="ov-split-deck">
              <div className="card ov-deck-left">
                <div className="card-head">
                  <div style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
                    <Icon name="database" size={14} style={{ color: 'var(--accent-text)' }} />
                    <h3 className="card-title">
                      {isRedis ? t('overview.redisKeyspaceTitle') : isSQLite ? t('overview.sqliteAttachedTitle') : t('overview.dbSummaryTitle')}
                    </h3>
                  </div>
                  <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
                    {dbReport?.collectedAt && (
                      <span className="muted" style={{ fontSize: 11 }}>
                        {t('overview.dbSummaryCachedHint', { time: new Date(dbReport.collectedAt).toLocaleTimeString() })}
                      </span>
                    )}
                    {!isRedis && !isSQLite && (
                      <button className="btn sm" onClick={() => void loadDatabases()} disabled={loadingDbs}>
                        <Icon name="refresh" size={12} />
                        {loadingDbs ? t('overview.dbSummaryLoadingBtn') : t('overview.dbSummaryLoadBtn')}
                      </button>
                    )}
                    <button type="button" className="ov-link-btn" onClick={() => selectSubTab('databases')}>
                      {t('overview.dbSummaryAllLink', { count: dbCountDisplay })}
                    </button>
                  </div>
                </div>
                {renderDbTableRows(activeDatabases, true)}
              </div>

              <div className="card ov-deck-right">
                <div className="card-head">
                  <div style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
                    <Icon name="barChart" size={14} style={{ color: 'var(--accent-text)' }} />
                    <h3 className="card-title">{t('overview.cmdSummaryTitle')}</h3>
                  </div>
                  <button type="button" className="ov-link-btn" onClick={() => selectSubTab('commands')}>
                    {t('overview.cmdSummaryAllLink', { count: cmdCountDisplay })}
                  </button>
                </div>
                {report.commands.length === 0 ? (
                  <div className="muted" style={{ padding: '18px 8px', textAlign: 'center', fontSize: 12 }}>
                    {t('overview.noCommandsMatch')}
                  </div>
                ) : (
                  <div className="ov-cmd-bars">
                    {report.commands.slice(0, 7).map((c) => {
                      const prevCalls = prevCmdMap.get(c.command);
                      const rate = dtSec > 0 && prevCalls !== undefined ? (c.calls - prevCalls) / dtSec : null;
                      return (
                        <div key={c.command} className="ov-cmd-row">
                          <span className="ov-cmd-name mono" title={c.command}>
                            {c.command}
                          </span>
                          <div className="ov-track">
                            <div
                              className="ov-track-fill"
                              style={{
                                width: `${Math.max(3, Math.min(100, c.sharePct))}%`,
                                background: 'var(--accent-hi)',
                              }}
                            />
                          </div>
                          <span className="ov-cmd-rate mono">
                            {rate !== null ? `${Math.max(0, Math.round(rate)).toLocaleString()}/s` : c.calls.toLocaleString(locale)}
                          </span>
                          {c.avgUsec !== undefined && (
                            <span className="ov-cmd-usec mono muted">{c.avgUsec.toFixed(1)}µs</span>
                          )}
                          <span className="ov-cmd-pct mono muted">{c.sharePct.toFixed(1)}%</span>
                        </div>
                      );
                    })}
                  </div>
                )}
              </div>
            </section>
          </>
        )}

        {/* SubTab 2: Databases / Keyspace */}
        {subTab === 'databases' && (
          <section className="card">
            <div className="card-head">
              <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
                <h3 className="card-title">{dbTabLabel} ({dbCountDisplay})</h3>
                {dbReport?.collectedAt && (
                  <span className="muted" style={{ fontSize: 11.5 }}>
                    {t('overview.dbSummaryCachedHint', { time: new Date(dbReport.collectedAt).toLocaleTimeString() })}
                  </span>
                )}
              </div>
              <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
                <input
                  className="field"
                  style={{ width: 220 }}
                  placeholder={t('overview.searchDatabasesPlaceholder')}
                  value={dbSearch}
                  onChange={(e) => setDbSearch(e.target.value)}
                />
                <button className="btn sm" onClick={() => void loadDatabases()} disabled={loadingDbs}>
                  <Icon name="refresh" size={13} />
                  {loadingDbs ? t('overview.dbSummaryLoadingBtn') : t('overview.refreshBtn')}
                </button>
              </div>
            </div>
            {renderDbTableRows(filteredDatabases, false)}
          </section>
        )}

        {/* SubTab 3: Variables / Settings (reuses InternalsView with Session vs Global) */}
        {subTab === 'variables' && (
          <InternalsView
            conn={conn}
            connections={connections}
            db={db}
            demoMode={demoMode}
            capabilities={capabilities}
            embeddedMode="settings"
            onSettingsCountChange={setVarCountOverride}
            onOpenSql={onOpenSql}
            onOpenAudit={onOpenAudit}
            onCopy={onCopy}
            onJobTrack={onJobTrack}
          />
        )}

        {/* SubTab 4: Status Counters with Δ/s */}
        {subTab === 'status' && (
          <section className="card">
            <div className="toolbar-inline" style={{ marginBottom: 10, flexWrap: 'wrap', gap: 8 }}>
              <input
                className="field"
                style={{ width: 260 }}
                placeholder={t('overview.searchStatusPlaceholder')}
                value={statusSearch}
                onChange={(e) => setStatusSearch(e.target.value)}
              />
              <div style={{ display: 'flex', flexWrap: 'wrap', gap: 6 }}>
                <button
                  className={`btn sm ${statusCategory === 'ALL' ? 'route' : ''}`}
                  onClick={() => setStatusCategory('ALL')}
                >
                  {t('overview.categoryAll', { count: report?.statusCounters?.length ?? 0 })}
                </button>
                {statusCategories.map(([cat, cnt]) => (
                  <button
                    key={cat}
                    className={`btn sm ${statusCategory === cat ? 'route' : ''}`}
                    onClick={() => setStatusCategory(cat)}
                  >
                    {cat} ({cnt})
                  </button>
                ))}
              </div>
            </div>

            <table className="table ov-table">
              <thead>
                <tr>
                  <th>{t('overview.colCounterName')}</th>
                  <th>{t('overview.colCounterCategory')}</th>
                  <th>{t('overview.colCounterValue')}</th>
                  <th className="num">{t('overview.colCounterRate')}</th>
                </tr>
              </thead>
              <tbody>
                {filteredStatusCounters.map((c) => {
                  const prevVal = prevCounterMap.get(c.name);
                  const rate =
                    dtSec > 0 && c.numValue !== undefined && prevVal !== undefined
                      ? (c.numValue - prevVal) / dtSec
                      : null;
                  return (
                    <tr key={`${c.category}:${c.name}`}>
                      <td className="mono">{c.name}</td>
                      <td>
                        <span className="tag">{c.category}</span>
                      </td>
                      <td className="mono" style={{ maxWidth: 380, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }} title={c.value}>
                        {c.value}
                      </td>
                      <td
                        className="num mono"
                        style={{
                          color: rate !== null && rate > 0 ? 'var(--ok)' : 'var(--muted)',
                          fontWeight: rate !== null && rate > 0 ? 600 : undefined,
                        }}
                      >
                        {rate !== null ? formatDeltaRate(rate, c.unit) : '—'}
                      </td>
                    </tr>
                  );
                })}
                {filteredStatusCounters.length === 0 && (
                  <tr>
                    <td colSpan={4} className="muted" style={{ textAlign: 'center', padding: 20 }}>
                      {t('overview.noStatusMatch')}
                    </td>
                  </tr>
                )}
              </tbody>
            </table>
          </section>
        )}

        {/* SubTab 5: Processes / Sessions (reuses MonitorView) */}
        {subTab === 'processes' && !isSQLite && (
          <MonitorView
            conn={conn}
            db={db}
            demoMode={demoMode}
            capabilities={capabilities}
            embeddedMode="sessions"
            onSessionsCountChange={setProcCountOverride}
            onCopy={onCopy}
            onOpenSql={onOpenSql}
          />
        )}

        {/* SubTab 6: Command Stats */}
        {subTab === 'commands' && (
          <section className="card">
            <div className="card-head">
              <h3 className="card-title">{t('overview.cmdSummaryTitle')} ({cmdCountDisplay})</h3>
              <input
                className="field"
                style={{ width: 240 }}
                placeholder={t('overview.searchCommandsPlaceholder')}
                value={cmdSearch}
                onChange={(e) => setCmdSearch(e.target.value)}
              />
            </div>
            <table className="table ov-table">
              <thead>
                <tr>
                  <th>{t('overview.colCommand')}</th>
                  <th>{t('overview.colShare')}</th>
                  <th className="num">{t('overview.colCalls')}</th>
                  <th className="num">{t('overview.colCounterRate')}</th>
                  {isRedis && <th className="num">{t('overview.colAvgUsec')}</th>}
                </tr>
              </thead>
              <tbody>
                {filteredCommands.map((c) => {
                  const prevCalls = prevCmdMap.get(c.command);
                  const rate = dtSec > 0 && prevCalls !== undefined ? (c.calls - prevCalls) / dtSec : null;
                  return (
                    <tr key={c.command}>
                      <td className="mono" style={{ fontWeight: 600 }}>{c.command}</td>
                      <td>
                        <div className="ov-bar-cell">
                          <div className="ov-track" style={{ minWidth: 120 }}>
                            <div className="ov-track-fill" style={{ width: `${Math.max(2, Math.min(100, c.sharePct))}%`, background: 'var(--accent-hi)' }} />
                          </div>
                          <span className="mono muted" style={{ minWidth: 44 }}>{c.sharePct.toFixed(1)}%</span>
                        </div>
                      </td>
                      <td className="num mono">{c.calls.toLocaleString(locale)}</td>
                      <td className="num mono" style={{ color: rate !== null && rate > 0 ? 'var(--ok)' : 'var(--muted)' }}>
                        {rate !== null ? formatDeltaRate(rate, 'count') : '—'}
                      </td>
                      {isRedis && (
                        <td className="num mono muted">{c.avgUsec !== undefined ? `${c.avgUsec.toFixed(2)} µs` : '—'}</td>
                      )}
                    </tr>
                  );
                })}
                {filteredCommands.length === 0 && (
                  <tr>
                    <td colSpan={isRedis ? 5 : 4} className="muted" style={{ textAlign: 'center', padding: 20 }}>
                      {t('overview.noCommandsMatch')}
                    </td>
                  </tr>
                )}
              </tbody>
            </table>
          </section>
        )}
      </div>
    </div>
  );
}
