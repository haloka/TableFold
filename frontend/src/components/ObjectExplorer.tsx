import { useEffect, useMemo, useRef, useState, type KeyboardEvent as ReactKeyboardEvent, type MouseEvent as ReactMouseEvent } from 'react';
import { useVirtualizer } from '@tanstack/react-virtual';
import { Icon, type IconName } from './Icon';
import { ContextMenu, type MenuItem } from './ContextMenu';
import {
  type ColumnInfo,
  type ConnectionInfo,
  type GroupInfo,
  ROUTINE_COUNT,
  VIEW_COUNT,
  formatBytes,
  physicalNames,
} from '../demo/catalog';
import { type CatalogDriftResult, cancelQueryBackend, listGroupShards, listPinnedCollectionsBackend, redisSearchKeysBackend, togglePinCollectionBackend } from '../api/client';
import { isMySQLFamily, splitPgScope } from '../lib/cell';
import { quoteRedisArg, sortRedisDbs } from '../lib/sql';
import {
  buildRedisPrefixTree,
  buildRedisSearchPrefixTree,
  hasRedisGlobMeta,
  matchRedisFilter,
  type RedisSearchTreeFolder,
  type RedisSearchTreeNode,
  type RedisTreeFolder,
  type RedisTreeNode,
} from '../lib/redisTree';
import { inferDemoRedisType } from '../demo/engine';
import { useI18n, type TranslateFn } from '../i18n';
import type { CapabilityManifest, CatalogPath, OverviewSubTab, RedisSearchKeyItem } from '../types';

export interface TableRef {
  connId: string;
  db: string;
  group: GroupInfo;
  physical: string | null;
}

export interface RevealRequest {
  connId: string;
  db: string;
  groupKey: string;
  physical: string | null;
  nonce: number;
}

interface ObjectExplorerProps {
  connections: ConnectionInfo[];
  activeConnId: string;
  activeDb: string;
  demoMode: boolean;
  groupsForDb: (connId: string, db: string) => GroupInfo[];
  loadedDbs: ReadonlySet<string>;
  syncingDbs: ReadonlySet<string>;
  refreshingConns: ReadonlySet<string>;
  pgSchemasByDb?: Record<string, string[]>;
  loadingPgDbs?: ReadonlySet<string>;
  driftByDb: Record<string, CatalogDriftResult>;
  redisKeyspace?: Record<string, Record<string, number>>;
  dbSizesByConn?: Record<string, Record<string, number>>;
  capabilitiesByConn?: Record<string, CapabilityManifest>;
  rowHeight: number;
  reveal: RevealRequest | null;
  onUseConnection: (connId: string, db: string) => void;
  onEnsureDb: (connId: string, db: string) => void;
  onEnsurePgSchemas?: (connId: string, pgDb: string, force?: boolean) => void;
  onSyncDb: (connId: string, db: string) => void;
  onInspectDiff: (connId: string, db: string) => void;
  onRefreshDbs: (connId: string) => void;
  onDismissDrift: (connId: string, db: string, fingerprint?: string) => void;
  onNewConnection: () => void;
  onEditConnection?: (connId: string) => void;
  onInspectContainer?: (connId: string, path: CatalogPath) => void;
  onCreateContainer?: (connId: string, kind: 'database' | 'schema' | 'collection', catalog?: string) => void;
  onLoadSchema: (connId: string, db: string, groupKey: string) => void;
  onOpenSelect: (t: TableRef, opts?: { skipAutoExec?: boolean }) => void;
  onOpenPipeline?: (t: TableRef) => void;
  onOpenMongoWatch?: (connId: string, db: string, collection: string) => void;
  onOpenMonitorNs?: (connId: string, db: string, collection: string) => void;
  onMongoInsertDoc?: (connId: string, db: string, collection: string) => void;
  onMongoCreateIndex?: (connId: string, db: string, collection: string, fields?: string[]) => void;
  onMongoCollectionAction?: (connId: string, db: string, collection: string, action: 'rename' | 'duplicate' | 'createView' | 'validate' | 'compact' | 'clear' | 'drop') => void;
  onDescribe: (t: TableRef) => void;
  onInspectObject?: (t: TableRef, tab?: string) => void;
  onOpenSchemaDiff?: (connId: string, db: string, scopeGroup?: string) => void;
  onDesignTable?: (connId: string, db: string, table: string, mode?: 'create' | 'alter', groupKey?: string) => void;
  onOpenTransfer?: (connId: string, db: string, tab?: 'export' | 'import' | 'backup', table?: string) => void;
  onNewRedisKey?: (connId: string, db: string, initialPrefix?: string) => void;
  onOpenRedisKey?: (connId: string, db: string, key: string) => void;
  onScanRedisPrefix?: (connId: string, db: string, pattern: string) => void;
  onDeleteRedisKey?: (connId: string, db: string, key: string) => void;
  onInsert: (text: string) => void;
  onCopy: (text: string) => void;
  onCapacity: (connId: string, db?: string) => void;
  onOverview?: (connId: string, subTab?: OverviewSubTab) => void;
  onRules?: (connId: string, db: string) => void;
  onRefresh: () => void;
}

type Kind =
  | 'envGroup'
  | 'conn'
  | 'refreshDbs'
  | 'pgdb'
  | 'db'
  | 'tables'
  | 'views'
  | 'routines'
  | 'redisFolder'
  | 'redisToggleEmpty'
  | 'redisSearchFolder'
  | 'redisSearchKey'
  | 'redisSearchMore'
  | 'group'
  | 'cols'
  | 'col'
  | 'idxs'
  | 'idx'
  | 'mongoPinned'
  | 'mongoValidator'
  | 'shards'
  | 'shard'
  | 'hint';

interface FlatNode {
  id: string;
  kind: Kind;
  depth: number;
  label: string;
  expandable: boolean;
  expanded: boolean;
  conn: ConnectionInfo;
  pgDb?: string;
  db?: string;
  group?: GroupInfo;
  physical?: string;
  column?: ColumnInfo;
  redisFolder?: RedisTreeFolder;
  redisSearchFolder?: RedisSearchTreeFolder;
  redisSearchItem?: RedisSearchKeyItem;
  redisHiddenCount?: number;
  isSingleRedisKey?: boolean;
  isPinnedMongo?: boolean;
  envTag?: ConnectionInfo['env'];
  inEnvGroup?: boolean;
  meta?: string;
}

interface LiveRedisSearchState {
  connId: string;
  db: string;
  query: string;
  pattern: string;
  serverGlob: string;
  caseInsensitive: boolean;
  keyType: string;
  running: boolean;
  runId: string;
  items: RedisSearchKeyItem[];
  nextCursor: string;
  hasMore: boolean;
  scannedEstimate: number;
  totalDbKeys: number;
  durationMs: number;
  truncatedBy: string;
  error?: string;
}

const SHARD_PREVIEW = 50;
const REDIS_SEARCH_TYPES = ['string', 'hash', 'list', 'set', 'zset', 'stream'] as const;

function formatCompactRedisTTL(pttlMs: number): string {
  if (pttlMs < 0) return '∞';
  if (pttlMs < 1000) return `${pttlMs}ms`;
  const sec = Math.floor(pttlMs / 1000);
  if (sec < 60) return `${sec}s`;
  if (sec < 3600) return `${Math.floor(sec / 60)}m`;
  if (sec < 86400) return `${Math.floor(sec / 3600)}h`;
  return `${Math.floor(sec / 86400)}d`;
}

function formatCompactCount(n: number): string {
  if (n >= 1_000_000) return `${(n / 1_000_000).toFixed(1).replace(/\.0$/, '')}M`;
  if (n >= 10_000) return `${Math.round(n / 1000)}k`;
  if (n >= 1_000) return `${(n / 1000).toFixed(1).replace(/\.0$/, '')}k`;
  return String(n);
}

function redisTypePillClass(t: string): string {
  const low = t.toLowerCase();
  if (low === 'hash' || low === 'zset' || low === 'list' || low === 'set' || low === 'stream') {
    return `t-${low}`;
  }
  return '';
}

function connDialectShort(dialect: ConnectionInfo['dialect']): string {
  switch (dialect) {
    case 'postgres':
      return 'PG';
    case 'mongodb':
      return 'MONGO';
    case 'sqlite':
      return 'SQLITE';
    case 'redis':
      return 'REDIS';
    case 'mariadb':
      return 'MARIADB';
    default:
      return 'MYSQL';
  }
}

function connDialectFull(dialect: ConnectionInfo['dialect']): string {
  switch (dialect) {
    case 'postgres':
      return 'PostgreSQL';
    case 'mongodb':
      return 'MongoDB';
    case 'sqlite':
      return 'SQLite';
    case 'redis':
      return 'Redis';
    case 'mariadb':
      return 'MariaDB';
    default:
      return 'MySQL';
  }
}

function formatConnVersionLabel(conn: ConnectionInfo): string {
  const full = connDialectFull(conn.dialect);
  const raw = (conn.serverVersion || '').trim();
  if (!raw || raw.toLowerCase() === conn.dialect.toLowerCase()) return full;
  if (raw.toLowerCase().includes(full.toLowerCase()) || raw.toLowerCase().includes(conn.dialect.toLowerCase())) {
    return raw;
  }
  return `${full} ${raw}`;
}

function connEnvShort(env: ConnectionInfo['env']): string {
  if (env === 'STAGING') return 'STG';
  if (env === 'LOCAL') return 'LOC';
  return env;
}

const ENV_GROUP_ORDER: readonly ConnectionInfo['env'][] = ['PROD', 'STAGING', 'DEV', 'LOCAL'];

function matches(
  g: GroupInfo,
  rawQ: string,
  demoMode: boolean,
  loadedShards?: string[],
  isRedis = false,
  caseInsensitive = true
): { group: boolean; shards: string[] } {
  const qLow = rawQ.toLowerCase();
  const group = isRedis
    ? matchRedisFilter(g.key, rawQ, caseInsensitive) ||
      matchRedisFilter(g.displayName, rawQ, caseInsensitive) ||
      matchRedisFilter(g.templateName, rawQ, caseInsensitive)
    : g.key.toLowerCase().includes(qLow) ||
      g.displayName.toLowerCase().includes(qLow) ||
      g.templateName.toLowerCase().includes(qLow);
  const src = demoMode ? physicalNames(g) : loadedShards ?? [];
  const shards =
    g.count > 1
      ? src.filter((n) => (isRedis ? matchRedisFilter(n, rawQ, caseInsensitive) : n.toLowerCase().includes(qLow)))
      : [];
  return { group, shards };
}

function formatShardDisplayLabel(physicalName: string, group: GroupInfo): string {
  if (group.kind === 'single') return physicalName;
  const baseKey = group.key.replace(/^@/, '').replace(/\*+$/, '').replace(/_+$/, '');
  if (baseKey.length >= 6 && physicalName.length > baseKey.length + 1 && physicalName.startsWith(baseKey)) {
    const tail = physicalName.slice(baseKey.length);
    return tail.startsWith('_') || tail.startsWith('-') || tail.startsWith('.') ? `…${tail}` : `…_${tail}`;
  }
  const patPrefix = (group.namePattern || '').split('*')[0]?.replace(/_+$/, '') ?? '';
  if (patPrefix.length >= 6 && physicalName.length > patPrefix.length + 1 && physicalName.startsWith(patPrefix)) {
    const tail = physicalName.slice(patPrefix.length);
    return tail.startsWith('_') || tail.startsWith('-') || tail.startsWith('.') ? `…${tail}` : `…_${tail}`;
  }
  return physicalName;
}

export function ObjectExplorer(props: ObjectExplorerProps) {
  const { locale, t } = useI18n();
  const {
    connections,
    activeConnId,
    activeDb,
    demoMode,
    groupsForDb,
    loadedDbs,
    syncingDbs,
    refreshingConns,
    pgSchemasByDb,
    loadingPgDbs,
    driftByDb,
    redisKeyspace,
    dbSizesByConn,
    rowHeight,
    reveal,
  } = props;
  const [expanded, setExpanded] = useState<Set<string>>(() => {
    const init = new Set([`c:${activeConnId}`, `d:${activeConnId}:${activeDb}`, `t:${activeConnId}:${activeDb}`]);
    if (activeDb.includes('/')) {
      init.add(`pgdb:${activeConnId}:${activeDb.split('/')[0]}`);
    }
    return init;
  });
  const [filter, setFilter] = useState('');
  const [selected, setSelected] = useState<string | null>(null);
  const [menu, setMenu] = useState<{ x: number; y: number; items: MenuItem[] } | null>(null);
  const [remoteShards, setRemoteShards] = useState<Record<string, { shards: string[]; total: number }>>({});
  const [redisViewMode, setRedisViewMode] = useState<'tree' | 'patterns'>(() => {
    try {
      return localStorage.getItem('tf.redisViewMode') === 'patterns' ? 'patterns' : 'tree';
    } catch {
      return 'tree';
    }
  });
  const [redisNonEmptyOnly, setRedisNonEmptyOnly] = useState<boolean>(() => {
    try {
      return localStorage.getItem('tf.redisNonEmptyOnly') !== '0';
    } catch {
      return true;
    }
  });
  const [redisCaseInsensitive, setRedisCaseInsensitive] = useState<boolean>(() => {
    try {
      return localStorage.getItem('tf.redisSearchCI') !== '0';
    } catch {
      return true;
    }
  });
  const [redisTypeFilter, setRedisTypeFilter] = useState<string>('');
  const [liveSearch, setLiveSearch] = useState<LiveRedisSearchState | null>(null);
  const [searchCollapsed, setSearchCollapsed] = useState<Set<string>>(() => new Set());
  const [groupByEnv, setGroupByEnv] = useState<boolean>(() => {
    try {
      return localStorage.getItem('tf.explorerGroupByEnv') === '1';
    } catch {
      return false;
    }
  });
  const [focusActiveConn, setFocusActiveConn] = useState<boolean>(() => {
    try {
      return localStorage.getItem('tf.explorerFocusActive') !== '0';
    } catch {
      return true;
    }
  });
  const [collapsedEnvs, setCollapsedEnvs] = useState<Set<string>>(() => new Set());
  const [pinnedByDb, setPinnedByDb] = useState<Record<string, string[]>>(() => {
    try {
      const raw = localStorage.getItem('tf.mongoPinned');
      return raw ? (JSON.parse(raw) as Record<string, string[]>) : {};
    } catch {
      return {};
    }
  });
  const scrollRef = useRef<HTMLDivElement | null>(null);
  const filterInputRef = useRef<HTMLInputElement | null>(null);
  const searchSeqRef = useRef(0);
  const connectionsRef = useRef(connections);
  connectionsRef.current = connections;

  const ensureMongoPinsLoaded = (connId: string, dbScope: string) => {
    if (demoMode || !connId || !dbScope) return;
    const dbKey = `${connId}:${dbScope}`;
    void listPinnedCollectionsBackend(connId, dbScope)
      .then((list) => {
        setPinnedByDb((prev) => ({ ...prev, [dbKey]: list ?? [] }));
      })
      .catch(() => {});
  };

  const toggleMongoPin = (connId: string, dbScope: string, collName: string) => {
    const dbKey = `${connId}:${dbScope}`;
    if (demoMode) {
      setPinnedByDb((prev) => {
        const cur = prev[dbKey] ?? [];
        const has = cur.includes(collName);
        const nextList = has ? cur.filter((x) => x !== collName) : [...cur, collName];
        const next = { ...prev, [dbKey]: nextList };
        try {
          localStorage.setItem('tf.mongoPinned', JSON.stringify(next));
        } catch {
          // ignore storage errors
        }
        return next;
      });
      return;
    }
    void togglePinCollectionBackend(connId, dbScope, collName)
      .then((isPinned) => {
        setPinnedByDb((prev) => {
          const cur = prev[dbKey] ?? [];
          const nextList = isPinned ? Array.from(new Set([...cur, collName])) : cur.filter((x) => x !== collName);
          return { ...prev, [dbKey]: nextList };
        });
      })
      .catch(() => {});
  };

  useEffect(() => {
    const c = connections.find((x) => x.id === activeConnId);
    if (c?.dialect === 'mongodb' && activeDb) {
      ensureMongoPinsLoaded(c.id, activeDb);
    }
  }, [activeConnId, activeDb, demoMode, connections]);

  const toggleGroupByEnv = () => {
    setGroupByEnv((v) => {
      const next = !v;
      try {
        localStorage.setItem('tf.explorerGroupByEnv', next ? '1' : '0');
      } catch {
        // ignore storage errors
      }
      return next;
    });
  };

  const toggleFocusActiveConn = () => {
    setFocusActiveConn((v) => {
      const next = !v;
      try {
        localStorage.setItem('tf.explorerFocusActive', next ? '1' : '0');
      } catch {
        // ignore storage errors
      }
      return next;
    });
  };

  useEffect(() => {
    if (!focusActiveConn || !activeConnId) return;
    setExpanded((prev) => {
      const ck = `c:${activeConnId}`;
      if (prev.has(ck)) return prev;
      const next = new Set(prev);
      next.add(ck);
      return next;
    });
  }, [focusActiveConn, activeConnId]);

  const changeRedisViewMode = (mode: 'tree' | 'patterns') => {
    setRedisViewMode(mode);
    try {
      localStorage.setItem('tf.redisViewMode', mode);
    } catch {
      // ignore storage errors
    }
  };
  const toggleRedisNonEmpty = () => {
    setRedisNonEmptyOnly((v) => {
      const next = !v;
      try {
        localStorage.setItem('tf.redisNonEmptyOnly', next ? '1' : '0');
      } catch {
        // ignore storage errors
      }
      return next;
    });
  };
  const toggleRedisCaseInsensitive = () => {
    const next = !redisCaseInsensitive;
    setRedisCaseInsensitive(next);
    try {
      localStorage.setItem('tf.redisSearchCI', next ? '1' : '0');
    } catch {
      // ignore storage errors
    }
    if (liveSearch && !liveSearch.running && filter.trim()) {
      void runLiveSearch(false, liveSearch.db, next, redisTypeFilter);
    }
  };

  useEffect(() => {
    if (!activeConnId) return;
    setExpanded((prev) => {
      const next = new Set(prev);
      next.add(`c:${activeConnId}`);
      if (activeDb) {
        if (activeDb.includes('/')) {
          next.add(`pgdb:${activeConnId}:${activeDb.split('/')[0]}`);
        }
        next.add(`d:${activeConnId}:${activeDb}`);
        next.add(`t:${activeConnId}:${activeDb}`);
      }
      return next;
    });
  }, [activeConnId, activeDb]);

  useEffect(() => {
    setLiveSearch((prev) => (prev && prev.connId !== activeConnId ? null : prev));
  }, [activeConnId]);

  const rawFilter = filter.trim();
  const q = rawFilter.toLowerCase();
  const activeConn = connections.find((c) => c.id === activeConnId);
  const activeConnEnv = activeConn?.env;
  const isActiveRedis = activeConn?.dialect === 'redis';

  useEffect(() => {
    if (!activeConnEnv) return;
    setCollapsedEnvs((prev) => {
      const key = `env:${activeConnEnv}`;
      if (!prev.has(key)) return prev;
      const next = new Set(prev);
      next.delete(key);
      return next;
    });
  }, [activeConnId, activeConnEnv]);

  const runLiveSearch = async (
    append = false,
    overrideDb?: string,
    overrideCI?: boolean,
    overrideType?: string
  ) => {
    if (!activeConn || activeConn.dialect !== 'redis') return;
    const queryStr = filter.trim();
    if (!queryStr) return;

    const targetDb = overrideDb ?? (append && liveSearch ? liveSearch.db : activeDb || 'db0');
    const ci = overrideCI ?? redisCaseInsensitive;
    const kt = overrideType ?? redisTypeFilter;
    const pattern = hasRedisGlobMeta(queryStr) ? queryStr : `*${queryStr}*`;

    if (demoMode) {
      const seenKeys = new Set<string>();
      const candidateKeys: string[] = [];
      for (const g of groupsForDb(activeConn.id, targetDb)) {
        for (const k of physicalNames(g)) {
          if (!seenKeys.has(k)) {
            seenKeys.add(k);
            candidateKeys.push(k);
          }
        }
        if (g.templateName && !seenKeys.has(g.templateName)) {
          seenKeys.add(g.templateName);
          candidateKeys.push(g.templateName);
        }
      }
      const matched: RedisSearchKeyItem[] = [];
      const exactKey = !hasRedisGlobMeta(queryStr)
        ? candidateKeys.find((k) => (ci ? k.toLowerCase() === queryStr.toLowerCase() : k === queryStr))
        : undefined;
      if (exactKey) {
        const tpe = inferDemoRedisType(exactKey);
        if (!kt || tpe === kt) {
          matched.push({ key: exactKey, type: tpe, pttlMs: 7200000, slot: 0, exactMatch: true });
        }
      }
      for (const k of candidateKeys) {
        if (k === exactKey) continue;
        if (!matchRedisFilter(k, pattern, ci)) continue;
        const tpe = inferDemoRedisType(k);
        if (kt && tpe !== kt) continue;
        matched.push({ key: k, type: tpe, pttlMs: -1, slot: 0 });
      }
      const dbTotal = redisKeyspace?.[activeConn.id]?.[targetDb] ?? candidateKeys.length;
      setSearchCollapsed(new Set());
      setLiveSearch({
        connId: activeConn.id,
        db: targetDb,
        query: queryStr,
        pattern,
        serverGlob: pattern,
        caseInsensitive: ci,
        keyType: kt,
        running: false,
        runId: '',
        items: matched,
        nextCursor: '',
        hasMore: false,
        scannedEstimate: dbTotal,
        totalDbKeys: dbTotal,
        durationMs: 2,
        truncatedBy: 'done',
      });
      return;
    }

    const seq = ++searchSeqRef.current;
    const runId = `rsearch-${Date.now().toString(36)}-${seq}`;
    const prevItems = append && liveSearch ? liveSearch.items : [];
    const prevScanned = append && liveSearch ? liveSearch.scannedEstimate : 0;
    const prevDuration = append && liveSearch ? liveSearch.durationMs : 0;
    const cursor = append && liveSearch ? liveSearch.nextCursor : '';

    if (!append) setSearchCollapsed(new Set());
    setLiveSearch({
      connId: activeConn.id,
      db: targetDb,
      query: queryStr,
      pattern,
      serverGlob: append && liveSearch ? liveSearch.serverGlob : pattern,
      caseInsensitive: ci,
      keyType: kt,
      running: true,
      runId,
      items: prevItems,
      nextCursor: cursor,
      hasMore: append && liveSearch ? liveSearch.hasMore : false,
      scannedEstimate: prevScanned,
      totalDbKeys: append && liveSearch ? liveSearch.totalDbKeys : (redisKeyspace?.[activeConn.id]?.[targetDb] ?? 0),
      durationMs: prevDuration,
      truncatedBy: '',
    });

    try {
      const res = await redisSearchKeysBackend({
        runId,
        connId: activeConn.id,
        db: targetDb,
        query: queryStr,
        caseInsensitive: ci,
        keyType: kt || undefined,
        limit: 100,
        cursor: cursor || undefined,
      });
      if (searchSeqRef.current !== seq) return;
      const mergedMap = new Map<string, RedisSearchKeyItem>();
      for (const it of prevItems) mergedMap.set(it.key, it);
      for (const it of res.items) {
        const existing = mergedMap.get(it.key);
        mergedMap.set(it.key, existing?.exactMatch ? { ...it, exactMatch: true } : it);
      }
      const merged = Array.from(mergedMap.values()).sort((a, b) => {
        if (Boolean(a.exactMatch) !== Boolean(b.exactMatch)) return a.exactMatch ? -1 : 1;
        return a.key.localeCompare(b.key);
      });
      const effectiveTotal = res.totalDbKeys || (redisKeyspace?.[activeConn.id]?.[targetDb] ?? 0);
      let nextScanned = prevScanned + res.scannedEstimate;
      if (effectiveTotal > 0) {
        if (!res.hasMore && res.truncatedBy === 'done') nextScanned = effectiveTotal;
        else if (nextScanned > effectiveTotal) nextScanned = effectiveTotal;
      }
      setLiveSearch({
        connId: activeConn.id,
        db: res.db || targetDb,
        query: queryStr,
        pattern: res.pattern || pattern,
        serverGlob: res.serverGlob && res.serverGlob !== '*' ? res.serverGlob : (res.pattern || pattern),
        caseInsensitive: ci,
        keyType: kt,
        running: false,
        runId,
        items: merged,
        nextCursor: res.nextCursor ?? '',
        hasMore: res.hasMore,
        scannedEstimate: nextScanned,
        totalDbKeys: effectiveTotal,
        durationMs: prevDuration + res.durationMs,
        truncatedBy: res.truncatedBy,
      });
    } catch (err) {
      if (searchSeqRef.current !== seq) return;
      setLiveSearch((prev) =>
        prev
          ? {
              ...prev,
              running: false,
              error: err instanceof Error ? err.message : String(err),
            }
          : null
      );
    }
  };

  const stopLiveSearch = () => {
    if (!liveSearch?.running) return;
    searchSeqRef.current++;
    if (!demoMode && liveSearch.runId) {
      void cancelQueryBackend(liveSearch.runId).catch(() => {});
    }
    setLiveSearch((prev) => (prev ? { ...prev, running: false, truncatedBy: 'cancelled' } : null));
  };

  const fetchGroupShards = (connId: string, db: string, groupKey: string, filterText: string) => {
    if (demoMode) return;
    const cacheKey = `${connId}:${db}:${groupKey}:${filterText}`;
    listGroupShards({ connId, schema: db, groupKey, filter: filterText, offset: 0, limit: SHARD_PREVIEW })
      .then((res) => setRemoteShards((prev) => ({ ...prev, [cacheKey]: res })))
      .catch(() => {});
  };

  const activeLiveSearch = isActiveRedis && liveSearch && liveSearch.connId === activeConnId ? liveSearch : null;

  const nodes = useMemo(() => {
    const out: FlatNode[] = [];
    const isOpen = (id: string) => q.length > 0 || expanded.has(id);

    if (activeLiveSearch && activeConn) {
      const pushSearchTreeNodes = (items: RedisSearchTreeNode[], depth: number) => {
        for (const item of items) {
          if (item.kind === 'folder') {
            const fid = `rsf:${activeLiveSearch.connId}:${activeLiveSearch.db}:${item.id}`;
            const fOpen = !searchCollapsed.has(fid);
            out.push({
              id: fid,
              kind: 'redisSearchFolder',
              depth,
              label: item.label,
              expandable: true,
              expanded: fOpen,
              conn: activeConn,
              db: activeLiveSearch.db,
              redisSearchFolder: item,
              meta: item.keyCount.toLocaleString(locale),
            });
            if (fOpen) {
              pushSearchTreeNodes(item.children, depth + 1);
            }
          } else {
            out.push({
              id: `rsk:${activeLiveSearch.connId}:${activeLiveSearch.db}:${item.item.key}`,
              kind: 'redisSearchKey',
              depth,
              label: item.label,
              expandable: false,
              expanded: false,
              conn: activeConn,
              db: activeLiveSearch.db,
              physical: item.item.key,
              redisSearchItem: item.item,
            });
          }
        }
      };

      const exactItems = activeLiveSearch.items.filter((it) => it.exactMatch);
      const scanItems = activeLiveSearch.items.filter((it) => !it.exactMatch);

      for (const it of exactItems) {
        out.push({
          id: `rsk-exact:${activeLiveSearch.connId}:${activeLiveSearch.db}:${it.key}`,
          kind: 'redisSearchKey',
          depth: 0,
          label: it.key,
          expandable: false,
          expanded: false,
          conn: activeConn,
          db: activeLiveSearch.db,
          physical: it.key,
          redisSearchItem: it,
        });
      }

      if (redisViewMode === 'tree') {
        const treeNodes = buildRedisSearchPrefixTree(scanItems);
        pushSearchTreeNodes(treeNodes, 0);
      } else {
        for (const it of scanItems) {
          out.push({
            id: `rsk:${activeLiveSearch.connId}:${activeLiveSearch.db}:${it.key}`,
            kind: 'redisSearchKey',
            depth: 0,
            label: it.key,
            expandable: false,
            expanded: false,
            conn: activeConn,
            db: activeLiveSearch.db,
            physical: it.key,
            redisSearchItem: it,
          });
        }
      }

      if (activeLiveSearch.hasMore && !activeLiveSearch.running) {
        out.push({
          id: `rsearch-more:${activeLiveSearch.connId}:${activeLiveSearch.db}`,
          kind: 'redisSearchMore',
          depth: 0,
          label: t('explorer.redisSearchScanNextBtn'),
          expandable: false,
          expanded: false,
          conn: activeConn,
          db: activeLiveSearch.db,
        });
      }
      return out;
    }

    const pushRedisGroupKeys = (conn: ConnectionInfo, dbScope: string, g: GroupInfo, keyDepth: number, matchShards?: string[]) => {
      const shardCache = remoteShards[`${conn.id}:${dbScope}:${g.key}:${q}`] ?? remoteShards[`${conn.id}:${dbScope}:${g.key}:`];
      const names = demoMode ? (q && matchShards ? matchShards : physicalNames(g)) : shardCache?.shards ?? [g.templateName];
      const totalInGroup = demoMode ? (q && matchShards ? names.length : g.count) : shardCache?.total ?? g.count;
      for (const name of names.slice(0, SHARD_PREVIEW)) {
        out.push({
          id: `rk:${conn.id}:${dbScope}:${g.key}:${name}`,
          kind: 'shard',
          depth: keyDepth,
          label: name,
          expandable: false,
          expanded: false,
          conn,
          db: dbScope,
          group: g,
          physical: name,
        });
      }
      const rest = totalInGroup - Math.min(names.length, SHARD_PREVIEW);
      if (rest > 0) {
        out.push({
          id: `rkmore:${conn.id}:${dbScope}:${g.key}`,
          kind: 'hint',
          depth: keyDepth,
          label: t('explorer.shardsMore', { count: rest.toLocaleString(locale) }),
          expandable: false,
          expanded: false,
          conn,
        });
      }
    };

    const pushRedisTreeNodes = (conn: ConnectionInfo, dbScope: string, items: RedisTreeNode[], depth: number, shardMatches: Map<string, string[]>) => {
      for (const item of items) {
        if (item.kind === 'folder') {
          const fid = `rf:${conn.id}:${dbScope}:${item.id}`;
          const fOpen = isOpen(fid);
          out.push({
            id: fid,
            kind: 'redisFolder',
            depth,
            label: item.label,
            expandable: true,
            expanded: fOpen,
            conn,
            db: dbScope,
            redisFolder: item,
            meta: item.keyCount.toLocaleString(locale),
          });
          if (fOpen) {
            pushRedisTreeNodes(conn, dbScope, item.children, depth + 1, shardMatches);
          }
        } else {
          const g = item.group;
          const matched = shardMatches.get(g.key);
          const gid = `g:${conn.id}:${dbScope}:${g.key}`;
          const gExpandable = !item.isSingleKey && g.count > 0;
          const gOpen = gExpandable && (expanded.has(gid) || (q.length > 0 && Boolean(matched?.length)));
          out.push({
            id: gid,
            kind: 'group',
            depth,
            label: item.label,
            expandable: gExpandable,
            expanded: gOpen,
            conn,
            db: dbScope,
            group: g,
            isSingleRedisKey: item.isSingleKey,
          });
          if (gOpen) {
            pushRedisGroupKeys(conn, dbScope, g, depth + 1, matched);
          }
        }
      }
    };

    const filterRedisGroupsForDb = (conn: ConnectionInfo, dbScope: string) => {
      const groups = groupsForDb(conn.id, dbScope);
      const filteredGroups: GroupInfo[] = [];
      const shardMatches = new Map<string, string[]>();
      for (const g of groups) {
        const shardCache = remoteShards[`${conn.id}:${dbScope}:${g.key}:${q}`] ?? remoteShards[`${conn.id}:${dbScope}:${g.key}:`];
        const m = rawFilter ? matches(g, rawFilter, demoMode, shardCache?.shards, true, redisCaseInsensitive) : { group: true, shards: [] };
        if (rawFilter && !m.group && m.shards.length === 0) continue;
        filteredGroups.push(g);
        if (m.shards.length > 0) shardMatches.set(g.key, m.shards);
      }
      return { groups, filteredGroups, shardMatches };
    };

    const pushRedisDbBranch = (
      conn: ConnectionInfo,
      dbScope: string,
      baseDepth: number,
      dbCount?: number,
      precomputed?: { groups: GroupInfo[]; filteredGroups: GroupInfo[]; shardMatches: Map<string, string[]> }
    ) => {
      const { groups, filteredGroups, shardMatches } = precomputed ?? filterRedisGroupsForDb(conn, dbScope);
      const did = `d:${conn.id}:${dbScope}`;
      const dbOpen = rawFilter
        ? expanded.has(did) || filteredGroups.length > 0 || (conn.id === activeConnId && dbScope === activeDb)
        : isOpen(did);
      const dbKey = `${conn.id}:${dbScope}`;
      const isSyncing = syncingDbs.has(dbKey);
      const isLoaded = demoMode || loadedDbs.has(dbKey);
      const sampledCount = groups.reduce((s, g) => s + g.count, 0);
      const countNum = dbCount !== undefined ? dbCount : isLoaded ? sampledCount : undefined;
      const meta = isSyncing
        ? t('explorer.syncingMeta')
        : countNum !== undefined
          ? t('explorer.redisDbKeysMeta', { keys: countNum.toLocaleString(locale) })
          : !isLoaded
            ? t('explorer.notSyncedMeta')
            : undefined;
      out.push({ id: did, kind: 'db', depth: baseDepth, label: dbScope, expandable: true, expanded: dbOpen, conn, db: dbScope, meta });
      if (!dbOpen) return;

      if (redisViewMode === 'tree') {
        const treeNodes = buildRedisPrefixTree(filteredGroups);
        pushRedisTreeNodes(conn, dbScope, treeNodes, baseDepth + 1, shardMatches);
        return;
      }

      for (const g of filteredGroups) {
        const matched = shardMatches.get(g.key);
        const gid = `g:${conn.id}:${dbScope}:${g.key}`;
        const isSingle = g.kind === 'single' && g.count <= 1;
        const gExpandable = !isSingle && g.count > 0;
        const gOpen = gExpandable && (expanded.has(gid) || (q.length > 0 && Boolean(matched?.length)));
        out.push({
          id: gid,
          kind: 'group',
          depth: baseDepth + 1,
          label: isSingle ? (g.templateName || g.key) : g.key,
          expandable: gExpandable,
          expanded: gOpen,
          conn,
          db: dbScope,
          group: g,
          isSingleRedisKey: isSingle,
        });
        if (gOpen) {
          pushRedisGroupKeys(conn, dbScope, g, baseDepth + 2, matched);
        }
      }
    };

    const pushMongoDbBranch = (conn: ConnectionInfo, dbScope: string, baseDepth: number) => {
      const groups = groupsForDb(conn.id, dbScope);
      const did = `d:${conn.id}:${dbScope}`;
      const dbOpen = isOpen(did);
      const cachedSz = dbSizesByConn?.[conn.id]?.[dbScope];
      const meta = cachedSz !== undefined && cachedSz > 0 ? formatBytes(cachedSz) : undefined;
      out.push({ id: did, kind: 'db', depth: baseDepth, label: dbScope, expandable: true, expanded: dbOpen, conn, db: dbScope, meta });
      if (!dbOpen) return;

      const dbKey = `${conn.id}:${dbScope}`;
      const pinnedNames = pinnedByDb[dbKey] ?? [];
      const pinnedSet = new Set(pinnedNames);

      const pushMongoGroup = (g: GroupInfo, prefixId: string, parentDepth: number, inPinned: boolean) => {
        const shardCache = remoteShards[`${conn.id}:${dbScope}:${g.key}:${q}`] ?? remoteShards[`${conn.id}:${dbScope}:${g.key}:`];
        const m = q ? matches(g, q, demoMode, shardCache?.shards) : { group: true, shards: [] };
        if (q && !m.group && m.shards.length === 0) return;
        const gid = `${prefixId}:${conn.id}:${dbScope}:${g.key}`;
        const gOpen = expanded.has(gid) || (q.length > 0 && m.shards.length > 0);
        out.push({
          id: gid,
          kind: 'group',
          depth: parentDepth,
          label: g.key,
          expandable: true,
          expanded: gOpen,
          conn,
          db: dbScope,
          group: g,
          isPinnedMongo: pinnedSet.has(g.templateName || g.key),
        });
        if (!gOpen) return;
        const colsId = `gc:${gid}`;
        const colsOpen = expanded.has(colsId);
        out.push({
          id: colsId,
          kind: 'cols',
          depth: parentDepth + 1,
          label: g.columns.length > 0 ? t('explorer.mongoFieldsNode', { count: g.columns.length }) : t('explorer.mongoFieldsLazy'),
          expandable: true,
          expanded: colsOpen,
          conn,
          db: dbScope,
          group: g,
        });
        if (colsOpen) {
          for (const c of g.columns) {
            out.push({ id: `${colsId}:${c.name}`, kind: 'col', depth: parentDepth + 2, label: c.name, expandable: false, expanded: false, conn, db: dbScope, group: g, column: c, meta: c.type });
          }
        }
        const idxCount = g.indexes.length > 0 ? g.indexes.length : (g.indexCount ?? 0);
        const idxId = `gi:${gid}`;
        const idxOpen = expanded.has(idxId);
        out.push({
          id: idxId,
          kind: 'idxs',
          depth: parentDepth + 1,
          label: idxCount > 0 ? t('explorer.mongoIndexesNode', { count: idxCount }) : t('explorer.mongoIndexesLazy'),
          expandable: true,
          expanded: idxOpen,
          conn,
          db: dbScope,
          group: g,
        });
        if (idxOpen) {
          for (const ix of g.indexes) {
            out.push({ id: `${idxId}:${ix.name}`, kind: 'idx', depth: parentDepth + 2, label: ix.name, expandable: false, expanded: false, conn, db: dbScope, group: g, meta: `(${ix.columns.join(', ')})${ix.unique ? ' UNIQUE' : ''}` });
          }
        }
        out.push({
          id: `gval:${gid}`,
          kind: 'mongoValidator',
          depth: parentDepth + 1,
          label: t('explorer.mongoValidatorNode'),
          expandable: false,
          expanded: false,
          conn,
          db: dbScope,
          group: g,
          meta: g.hasValidator ? (g.validationLevel || 'strict') : 'off',
        });
        if (!inPinned && g.count > 1) {
          const sid = `gs:${gid}`;
          const sOpen = expanded.has(sid) || (q.length > 0 && m.shards.length > 0);
          out.push({ id: sid, kind: 'shards', depth: parentDepth + 1, label: t('explorer.mongoBucketsNode'), expandable: true, expanded: sOpen, conn, db: dbScope, group: g, meta: g.namePattern });
          if (sOpen) {
            const names = demoMode ? (q ? m.shards : physicalNames(g)) : shardCache?.shards ?? [g.templateName];
            const totalInGroup = demoMode ? (q ? names.length : g.count) : shardCache?.total ?? g.count;
            for (const name of names.slice(0, SHARD_PREVIEW)) {
              out.push({
                id: `${sid}:${name}`,
                kind: 'shard',
                depth: parentDepth + 2,
                label: formatShardDisplayLabel(name, g),
                expandable: false,
                expanded: false,
                conn,
                db: dbScope,
                group: g,
                physical: name,
              });
            }
            const rest = totalInGroup - Math.min(names.length, SHARD_PREVIEW);
            if (rest > 0) {
              out.push({ id: `${sid}:more`, kind: 'hint', depth: parentDepth + 2, label: t('explorer.shardsMore', { count: rest.toLocaleString(locale) }), expandable: false, expanded: false, conn });
            }
          }
        }
      };

      const pinnedGroups = groups.filter((g) => pinnedSet.has(g.templateName || g.key));
      if (pinnedGroups.length > 0) {
        const pid = `mpin:${conn.id}:${dbScope}`;
        const pinOpen = q.length > 0 || !expanded.has(`collapse:${pid}`);
        out.push({
          id: pid,
          kind: 'mongoPinned',
          depth: baseDepth + 1,
          label: t('explorer.mongoPinnedNode', { count: pinnedGroups.length }),
          expandable: true,
          expanded: pinOpen,
          conn,
          db: dbScope,
        });
        if (pinOpen) {
          for (const g of pinnedGroups) {
            pushMongoGroup(g, 'gp', baseDepth + 2, true);
          }
        }
      }

      const tid = `t:${conn.id}:${dbScope}`;
      const collsOpen = isOpen(tid);
      const isSyncing = syncingDbs.has(dbKey);
      const isLoaded = demoMode || loadedDbs.has(dbKey);
      const drift = driftByDb[dbKey];
      const collsMeta = isSyncing
        ? t('explorer.syncingMeta')
        : !isLoaded
          ? t('explorer.notSyncedMeta')
          : `${groups.length.toLocaleString(locale)}${drift?.changed ? t('explorer.tablesMetaChanged') : ''}`;
      out.push({
        id: tid,
        kind: 'tables',
        depth: baseDepth + 1,
        label: t('explorer.mongoCollectionsNode'),
        expandable: true,
        expanded: collsOpen,
        conn,
        db: dbScope,
        meta: collsMeta,
      });
      if (collsOpen) {
        for (const g of groups) {
          pushMongoGroup(g, 'g', baseDepth + 2, false);
        }
      }
    };

    const pushDbBranch = (conn: ConnectionInfo, dbScope: string, displayLabel: string, baseDepth: number, pgDb?: string) => {
      const groups = groupsForDb(conn.id, dbScope);
      const did = `d:${conn.id}:${dbScope}`;
      const dbOpen = isOpen(did);
      const cachedSz = !pgDb ? dbSizesByConn?.[conn.id]?.[dbScope] : undefined;
      const meta = cachedSz !== undefined && cachedSz > 0 ? formatBytes(cachedSz) : undefined;
      out.push({ id: did, kind: 'db', depth: baseDepth, label: displayLabel, expandable: true, expanded: dbOpen, conn, pgDb, db: dbScope, meta });
      if (!dbOpen) return;
      const tid = `t:${conn.id}:${dbScope}`;
      const tablesOpen = isOpen(tid);
      const physical = groups.reduce((s, g) => s + g.count, 0);
      const dbKey = `${conn.id}:${dbScope}`;
      const isSyncing = syncingDbs.has(dbKey);
      const isLoaded = demoMode || loadedDbs.has(dbKey);
      const drift = driftByDb[dbKey];
      const tablesMeta = isSyncing
        ? t('explorer.syncingMeta')
        : !isLoaded
          ? t('explorer.notSyncedMeta')
          : `${t('explorer.tablesMeta', { groups: groups.length, physical: physical.toLocaleString(locale) })}${drift?.changed ? t('explorer.tablesMetaChanged') : ''}`;
      out.push({
        id: tid,
        kind: 'tables',
        depth: baseDepth + 1,
        label: t('explorer.tablesNode'),
        expandable: true,
        expanded: tablesOpen,
        conn,
        db: dbScope,
        meta: tablesMeta,
      });
      if (tablesOpen) {
        for (const g of groups) {
          const shardCache = remoteShards[`${conn.id}:${dbScope}:${g.key}:${q}`] ?? remoteShards[`${conn.id}:${dbScope}:${g.key}:`];
          const m = q ? matches(g, q, demoMode, shardCache?.shards) : { group: true, shards: [] };
          if (q && !m.group && m.shards.length === 0) continue;
          const gid = `g:${conn.id}:${dbScope}:${g.key}`;
          const gOpen = expanded.has(gid) || (q.length > 0 && m.shards.length > 0);
          out.push({ id: gid, kind: 'group', depth: baseDepth + 2, label: g.key, expandable: true, expanded: gOpen, conn, db: dbScope, group: g });
          if (!gOpen) continue;
          const colsId = `gc:${gid}`;
          const colsOpen = expanded.has(colsId);
          out.push({
            id: colsId,
            kind: 'cols',
            depth: baseDepth + 3,
            label: g.columns.length > 0 ? t('explorer.colsCount', { count: g.columns.length }) : t('explorer.colsLazy'),
            expandable: true,
            expanded: colsOpen,
            conn,
            db: dbScope,
            group: g,
            meta: g.count > 1 ? t('explorer.colsSharedHint') : undefined,
          });
          if (colsOpen) {
            for (const c of g.columns) {
              out.push({ id: `${colsId}:${c.name}`, kind: 'col', depth: baseDepth + 4, label: c.name, expandable: false, expanded: false, conn, db: dbScope, group: g, column: c, meta: c.type });
            }
          }
          const idxId = `gi:${gid}`;
          const idxOpen = expanded.has(idxId);
          out.push({
            id: idxId,
            kind: 'idxs',
            depth: baseDepth + 3,
            label: g.indexes.length > 0 ? t('explorer.idxsCount', { count: g.indexes.length }) : t('explorer.idxsLabel'),
            expandable: true,
            expanded: idxOpen,
            conn,
            db: dbScope,
            group: g,
          });
          if (idxOpen) {
            for (const ix of g.indexes) {
              out.push({ id: `${idxId}:${ix.name}`, kind: 'idx', depth: baseDepth + 4, label: ix.name, expandable: false, expanded: false, conn, db: dbScope, group: g, meta: `(${ix.columns.join(', ')})${ix.unique ? ' UNIQUE' : ''}` });
            }
          }
          if (g.count > 1) {
            const sid = `gs:${gid}`;
            const sOpen = expanded.has(sid) || (q.length > 0 && m.shards.length > 0);
            out.push({ id: sid, kind: 'shards', depth: baseDepth + 3, label: t('explorer.shardsLabel'), expandable: true, expanded: sOpen, conn, db: dbScope, group: g, meta: g.namePattern });
            if (sOpen) {
              const names = demoMode ? (q ? m.shards : physicalNames(g)) : shardCache?.shards ?? [g.templateName];
              const totalInGroup = demoMode ? (q ? names.length : g.count) : shardCache?.total ?? g.count;
              for (const name of names.slice(0, SHARD_PREVIEW)) {
                out.push({
                  id: `${sid}:${name}`,
                  kind: 'shard',
                  depth: baseDepth + 4,
                  label: formatShardDisplayLabel(name, g),
                  expandable: false,
                  expanded: false,
                  conn,
                  db: dbScope,
                  group: g,
                  physical: name,
                });
              }
              const rest = totalInGroup - Math.min(names.length, SHARD_PREVIEW);
              if (rest > 0) {
                out.push({ id: `${sid}:more`, kind: 'hint', depth: baseDepth + 4, label: t('explorer.shardsMore', { count: rest.toLocaleString(locale) }), expandable: false, expanded: false, conn });
              }
            }
          }
        }
      }
      if (!q && demoMode) {
        out.push({ id: `v:${conn.id}:${dbScope}`, kind: 'views', depth: baseDepth + 1, label: t('explorer.viewsNode'), expandable: false, expanded: false, conn, db: dbScope, meta: String(VIEW_COUNT) });
        out.push({ id: `r:${conn.id}:${dbScope}`, kind: 'routines', depth: baseDepth + 1, label: t('explorer.routinesNode'), expandable: false, expanded: false, conn, db: dbScope, meta: String(ROUTINE_COUNT) });
      }
    };

    const pushConnBranch = (conn: ConnectionInfo, connDepth: number, inEnvGroup: boolean) => {
      const cid = `c:${conn.id}`;
      const connOpen = q ? conn.id === activeConnId : expanded.has(cid);
      out.push({ id: cid, kind: 'conn', depth: connDepth, label: conn.name, expandable: true, expanded: connOpen, conn, inEnvGroup });
      if (!connOpen) return;
      if (conn.databases.length === 0 && !demoMode) {
        out.push({
          id: `nodbs:${conn.id}`,
          kind: 'refreshDbs',
          depth: connDepth + 1,
          label: refreshingConns.has(conn.id) ? t('explorer.fetchingDbs') : t('explorer.noDbsClickRefresh'),
          expandable: false,
          expanded: false,
          conn,
        });
        return;
      }
      if (!demoMode && conn.dialect === 'postgres') {
        const activePgDb = conn.id === activeConnId && activeDb ? splitPgScope(activeDb, conn.defaultDatabase, conn.databases).database : '';
        for (const pgDb of conn.databases) {
          const pgId = `pgdb:${conn.id}:${pgDb}`;
          const pgOpen = q ? pgDb === activePgDb || (!activePgDb && pgDb === (conn.defaultDatabase || conn.databases[0])) : expanded.has(pgId);
          const pgSize = dbSizesByConn?.[conn.id]?.[pgDb];
          const pgMeta =
            pgSize !== undefined && pgSize > 0
              ? formatBytes(pgSize)
              : pgDb === conn.defaultDatabase
                ? t('explorer.pgDefaultTag')
                : undefined;
          out.push({
            id: pgId,
            kind: 'pgdb',
            depth: connDepth + 1,
            label: pgDb,
            expandable: true,
            expanded: pgOpen,
            conn,
            pgDb,
            meta: pgMeta,
          });
          if (!pgOpen) continue;
          const dbKey = `${conn.id}:${pgDb}`;
          const cachedSchemas = pgSchemasByDb?.[dbKey];
          if (loadingPgDbs?.has(dbKey) && (!cachedSchemas || cachedSchemas.length === 0)) {
            out.push({ id: `${pgId}:loading`, kind: 'hint', depth: connDepth + 2, label: t('explorer.loadingSchemas'), expandable: false, expanded: false, conn });
            continue;
          }
          const schemas = cachedSchemas && cachedSchemas.length > 0 ? cachedSchemas : ['public'];
          for (const nsp of schemas) {
            pushDbBranch(conn, `${pgDb}/${nsp}`, nsp, connDepth + 2, pgDb);
          }
        }
        return;
      }
      if (conn.dialect === 'redis') {
        const sortedDbs = sortRedisDbs(conn.databases);
        const ks = redisKeyspace?.[conn.id];
        const hasAnyNonEmpty = Boolean(ks && sortedDbs.some((d) => (ks[d] ?? 0) > 0));
        const shouldHideEmpty = redisNonEmptyOnly && sortedDbs.length > 1 && hasAnyNonEmpty;
        const precomputedByDb = new Map<string, { groups: GroupInfo[]; filteredGroups: GroupInfo[]; shardMatches: Map<string, string[]> }>();
        if (rawFilter) {
          for (const d of sortedDbs) {
            precomputedByDb.set(d, filterRedisGroupsForDb(conn, d));
          }
        }
        const visibleDbs = sortedDbs.filter((d) => {
          const isCur = conn.id === activeConnId && d === activeDb;
          if (rawFilter) {
            return isCur || (precomputedByDb.get(d)?.filteredGroups.length ?? 0) > 0;
          }
          if (shouldHideEmpty) {
            return isCur || (ks?.[d] ?? 0) > 0;
          }
          return true;
        });
        for (const db of visibleDbs) {
          const cnt = ks && Object.keys(ks).length > 0 ? (ks[db] ?? 0) : undefined;
          pushRedisDbBranch(conn, db, connDepth + 1, cnt, precomputedByDb.get(db));
        }
        const hiddenCount = sortedDbs.length - visibleDbs.length;
        if (hiddenCount > 0 && !rawFilter) {
          out.push({
            id: `redis-hidden:${conn.id}`,
            kind: 'redisToggleEmpty',
            depth: connDepth + 1,
            label: t('explorer.redisEmptyHiddenHint', { count: hiddenCount }),
            expandable: false,
            expanded: false,
            conn,
            redisHiddenCount: hiddenCount,
          });
        }
        return;
      }
      if (conn.dialect === 'mongodb') {
        for (const db of conn.databases) {
          pushMongoDbBranch(conn, db, connDepth + 1);
        }
        return;
      }
      for (const db of conn.databases) {
        pushDbBranch(conn, db, db, connDepth + 1);
      }
    };

    const scopedConnections =
      focusActiveConn && connections.length > 1
        ? (() => {
            const matched = connections.filter((c) => c.id === activeConnId);
            return matched.length > 0 ? matched : connections;
          })()
        : connections;

    if (!groupByEnv || (focusActiveConn && scopedConnections.length <= 1)) {
      for (const conn of scopedConnections) {
        pushConnBranch(conn, 0, false);
      }
    } else {
      const buckets = new Map<ConnectionInfo['env'], ConnectionInfo[]>();
      for (const conn of scopedConnections) {
        const list = buckets.get(conn.env) ?? [];
        list.push(conn);
        buckets.set(conn.env, list);
      }
      const orderedEnvs: ConnectionInfo['env'][] = [
        ...ENV_GROUP_ORDER.filter((env) => buckets.has(env)),
        ...Array.from(buckets.keys()).filter((env) => !ENV_GROUP_ORDER.includes(env)),
      ];
      for (const env of orderedEnvs) {
        const list = buckets.get(env)!;
        const envId = `env:${env}`;
        const envOpen = q ? list.some((c) => c.id === activeConnId) || !collapsedEnvs.has(envId) : !collapsedEnvs.has(envId);
        out.push({
          id: envId,
          kind: 'envGroup',
          depth: 0,
          label: env,
          expandable: true,
          expanded: envOpen,
          conn: list[0],
          envTag: env,
          meta: String(list.length),
        });
        if (!envOpen) continue;
        for (const conn of list) {
          pushConnBranch(conn, 1, true);
        }
      }
    }
    return out;
  }, [connections, expanded, focusActiveConn, groupByEnv, collapsedEnvs, pinnedByDb, q, rawFilter, activeConnId, activeConn, activeDb, activeLiveSearch, searchCollapsed, groupsForDb, loadedDbs, syncingDbs, refreshingConns, pgSchemasByDb, loadingPgDbs, driftByDb, demoMode, remoteShards, redisKeyspace, dbSizesByConn, redisViewMode, redisNonEmptyOnly, redisCaseInsensitive, locale, t]);

  const virt = useVirtualizer({
    count: nodes.length,
    getScrollElement: () => scrollRef.current,
    estimateSize: () => rowHeight,
    overscan: 12,
  });

  useEffect(() => {
    virt.measure();
  }, [rowHeight, virt]);

  useEffect(() => {
    if (!reveal) return;
    const targetConn = connectionsRef.current.find((c) => c.id === reveal.connId);
    if (targetConn) {
      setCollapsedEnvs((prev) => {
        const key = `env:${targetConn.env}`;
        if (!prev.has(key)) return prev;
        const next = new Set(prev);
        next.delete(key);
        return next;
      });
    }
    const gid = `g:${reveal.connId}:${reveal.db}:${reveal.groupKey}`;
    setFilter(reveal.physical ?? '');
    if (reveal.physical && !demoMode) {
      fetchGroupShards(reveal.connId, reveal.db, reveal.groupKey, reveal.physical);
    }
    setExpanded((prev) => {
      const next = new Set(prev);
      next.add(`c:${reveal.connId}`);
      if (reveal.db.includes('/')) {
        next.add(`pgdb:${reveal.connId}:${reveal.db.split('/')[0]}`);
      }
      next.add(`d:${reveal.connId}:${reveal.db}`);
      next.add(`t:${reveal.connId}:${reveal.db}`);
      next.add(gid);
      if (reveal.physical) next.add(`gs:${gid}`);
      return next;
    });
    setSelected(reveal.physical ? `gs:${gid}:${reveal.physical}` : gid);
  }, [reveal]);

  useEffect(() => {
    if (!selected) return;
    const i = nodes.findIndex((n) => n.id === selected);
    if (i >= 0) virt.scrollToIndex(i, { align: 'auto' });
  }, [selected, nodes, virt]);

  const toggle = (n: FlatNode) => {
    if (n.kind === 'envGroup') {
      setCollapsedEnvs((prev) => {
        const next = new Set(prev);
        if (next.has(n.id)) next.delete(n.id);
        else next.add(n.id);
        return next;
      });
      return;
    }
    if (n.kind === 'redisSearchFolder') {
      setSearchCollapsed((prev) => {
        const next = new Set(prev);
        if (next.has(n.id)) next.delete(n.id);
        else next.add(n.id);
        return next;
      });
      return;
    }
    if (n.kind === 'mongoPinned') {
      const ck = `collapse:${n.id}`;
      setExpanded((prev) => {
        const next = new Set(prev);
        if (next.has(ck)) next.delete(ck);
        else next.add(ck);
        return next;
      });
      return;
    }
    const opening = !expanded.has(n.id);
    if (opening && n.conn.dialect === 'mongodb' && n.kind === 'db' && n.db) {
      ensureMongoPinsLoaded(n.conn.id, n.db);
    }
    if (opening && !demoMode) {
      if (
        n.kind === 'conn' &&
        (n.conn.databases.length === 0 ||
          (n.conn.dialect === 'postgres' && n.conn.databases.length === 1 && n.conn.databases[0] === 'public'))
      ) {
        props.onRefreshDbs(n.conn.id);
      }
      if (n.kind === 'pgdb' && n.pgDb) {
        props.onEnsurePgSchemas?.(n.conn.id, n.pgDb);
      }
      if (n.db) {
        if (n.kind === 'db' || n.kind === 'tables') {
          props.onEnsureDb(n.conn.id, n.db);
        }
        if (n.group) {
          if (n.conn.dialect === 'redis' && (n.kind === 'group' || n.kind === 'shards')) {
            fetchGroupShards(n.conn.id, n.db, n.group.key, q);
          } else {
            if (
              (n.kind === 'group' || n.kind === 'cols' || n.kind === 'idxs') &&
              (n.group.columns.length === 0 || (n.kind === 'idxs' && n.group.indexes.length === 0 && (n.group.indexCount ?? 0) > 0))
            ) {
              props.onLoadSchema(n.conn.id, n.db, n.group.key);
            }
            if (n.kind === 'shards') {
              fetchGroupShards(n.conn.id, n.db, n.group.key, q);
            }
          }
        }
      }
    }
    setExpanded((prev) => {
      const next = new Set(prev);
      if (next.has(n.id)) {
        next.delete(n.id);
      } else {
        next.add(n.id);
        if (n.kind === 'db' && n.db) {
          next.add(`t:${n.conn.id}:${n.db}`);
        }
      }
      return next;
    });
  };

  const tableRef = (n: FlatNode): TableRef | null =>
    n.group && n.db ? { connId: n.conn.id, db: n.db, group: n.group, physical: n.physical ?? null } : null;

  const openMenu = (e: ReactMouseEvent, n: FlatNode) => {
    e.preventDefault();
    setSelected(n.id);
    const tblRef = tableRef(n);
    let items: MenuItem[] = [];
    if (n.kind === 'envGroup') {
      items = [
        {
          label: n.expanded ? t('explorer.ctxCollapseEnvGroup') : t('explorer.ctxExpandEnvGroup'),
          onSelect: () => toggle(n),
        },
        { label: t('explorer.ctxDisableEnvGrouping'), onSelect: toggleGroupByEnv },
        { separator: true },
        { label: t('explorer.manageConnTitle'), onSelect: props.onNewConnection },
      ];
    } else if (n.kind === 'conn' && n.conn.dialect === 'redis') {
      const firstDb = sortRedisDbs(n.conn.databases)[0] ?? 'db0';
      items = [
        ...(props.onOverview
          ? [
              { label: t('explorer.ctxServerOverview'), kbd: 'Ctrl+Shift+O', onSelect: () => props.onOverview!(n.conn.id, 'overview') },
              { label: t('explorer.ctxVariables'), onSelect: () => props.onOverview!(n.conn.id, 'variables') },
              { label: t('explorer.ctxSessions'), kbd: 'Ctrl+Shift+M', onSelect: () => props.onOverview!(n.conn.id, 'processes') },
              { separator: true } as MenuItem,
            ]
          : []),
        { label: t('explorer.ctxUseConn'), onSelect: () => props.onUseConnection(n.conn.id, firstDb) },
        { label: t('explorer.ctxRedisRefreshKeyspace'), onSelect: () => props.onRefreshDbs(n.conn.id) },
        ...(props.onNewRedisKey && !n.conn.readOnly
          ? [{ label: t('explorer.ctxRedisNewKey'), onSelect: () => props.onNewRedisKey!(n.conn.id, firstDb) }]
          : []),
        { separator: true },
        ...(props.onRules
          ? [{ label: t('explorer.ctxRulePackDots'), onSelect: () => props.onRules!(n.conn.id, firstDb) }]
          : []),
        { label: t('explorer.ctxRedisMemReport'), onSelect: () => props.onCapacity(n.conn.id, firstDb) },
        { separator: true },
        { label: t('explorer.ctxRedisResampleKeys'), onSelect: () => props.onSyncDb(n.conn.id, firstDb) },
        { label: groupByEnv ? t('explorer.ctxDisableEnvGrouping') : t('explorer.ctxEnableEnvGrouping'), onSelect: toggleGroupByEnv },
        ...(props.onEditConnection
          ? [{ label: t('explorer.ctxEditConn'), onSelect: () => props.onEditConnection!(n.conn.id) }]
          : []),
        { label: t('explorer.ctxCopyHost'), hint: n.conn.host, onSelect: () => props.onCopy(n.conn.host) },
      ];
    } else if (n.kind === 'conn') {
      const firstScope =
        !demoMode && n.conn.dialect === 'postgres'
          ? splitPgScope('', n.conn.defaultDatabase, n.conn.databases).canonical
          : (n.conn.databases[0] ?? '');
      const canCreateDb = n.conn.dialect === 'postgres' || isMySQLFamily(n.conn.dialect) || n.conn.dialect === 'mongodb';
      items = [
        ...(props.onOverview
          ? [
              { label: t('explorer.ctxServerOverview'), kbd: 'Ctrl+Shift+O', onSelect: () => props.onOverview!(n.conn.id, 'overview') },
              { label: t('explorer.ctxVariables'), onSelect: () => props.onOverview!(n.conn.id, 'variables') },
              ...(n.conn.dialect !== 'sqlite'
                ? [{ label: t('explorer.ctxSessions'), kbd: 'Ctrl+Shift+M', onSelect: () => props.onOverview!(n.conn.id, 'processes') }]
                : []),
              { separator: true } as MenuItem,
            ]
          : []),
        { label: t('explorer.ctxUseConn'), onSelect: () => props.onUseConnection(n.conn.id, firstScope) },
        { label: t('explorer.ctxRefreshDbs'), onSelect: () => props.onRefreshDbs(n.conn.id) },
        ...(canCreateDb && props.onCreateContainer
          ? [
              {
                label: n.conn.dialect === 'mongodb' ? t('explorer.ctxNewMongoDb') : t('explorer.ctxNewDatabase'),
                onSelect: () => props.onCreateContainer!(n.conn.id, 'database'),
              },
            ]
          : []),
        ...(props.onRules && firstScope
          ? [{ label: t('explorer.ctxRulePackDots'), onSelect: () => props.onRules!(n.conn.id, firstScope) }]
          : []),
        { label: t('explorer.ctxCapacityReport'), onSelect: () => props.onCapacity(n.conn.id, firstScope) },
        { separator: true },
        { label: t('explorer.ctxRefreshCatalog'), onSelect: props.onRefresh },
        { label: groupByEnv ? t('explorer.ctxDisableEnvGrouping') : t('explorer.ctxEnableEnvGrouping'), onSelect: toggleGroupByEnv },
        ...(props.onEditConnection
          ? [{ label: t('explorer.ctxEditConn'), onSelect: () => props.onEditConnection!(n.conn.id) }]
          : []),
        { label: t('explorer.ctxCopyHost'), hint: n.conn.host, onSelect: () => props.onCopy(n.conn.host) },
      ];
    } else if (n.kind === 'pgdb' && n.pgDb) {
      const targetScope = `${n.pgDb}/public`;
      items = [
        { label: t('explorer.ctxUseDbScope', { scope: targetScope }), onSelect: () => props.onUseConnection(n.conn.id, targetScope) },
        ...(props.onInspectContainer
          ? [{ label: t('explorer.ctxDbDetails'), onSelect: () => props.onInspectContainer!(n.conn.id, { catalog: n.pgDb!, kind: 'database', name: n.pgDb! }) }]
          : []),
        ...(props.onCreateContainer
          ? [
              { label: t('explorer.ctxNewPgSchema'), onSelect: () => props.onCreateContainer!(n.conn.id, 'schema', n.pgDb!) },
              { label: t('explorer.ctxNewDatabase'), onSelect: () => props.onCreateContainer!(n.conn.id, 'database') },
            ]
          : []),
        { separator: true },
        { label: t('explorer.ctxRefreshPgSchemas'), onSelect: () => props.onEnsurePgSchemas?.(n.conn.id, n.pgDb!, true) },
        { label: t('explorer.ctxSyncPublicCatalog'), onSelect: () => props.onSyncDb(n.conn.id, targetScope) },
        { label: t('explorer.ctxCapacityDb'), onSelect: () => props.onCapacity(n.conn.id, targetScope) },
        ...(props.onOpenTransfer
          ? [{ label: t('explorer.ctxTransferWizard'), onSelect: () => props.onOpenTransfer!(n.conn.id, targetScope, 'backup') }]
          : []),
        { separator: true },
        { label: t('explorer.ctxCopyDbName'), hint: n.pgDb, onSelect: () => props.onCopy(n.pgDb!) },
      ];
    } else if (n.kind === 'db' && n.db && n.conn.dialect === 'redis') {
      items = [
        { label: t('explorer.ctxSetCurrentDb'), onSelect: () => props.onUseConnection(n.conn.id, n.db!) },
        ...(props.onInspectContainer
          ? [
              {
                label: t('explorer.ctxRedisDbDetails'),
                onSelect: () => props.onInspectContainer!(n.conn.id, { catalog: n.db!, kind: 'database', name: n.db! }),
              },
            ]
          : []),
        ...(props.onOverview
          ? [{ label: t('explorer.ctxServerOverview'), onSelect: () => props.onOverview!(n.conn.id, 'databases') }]
          : []),
        { separator: true },
        {
          label: t('explorer.ctxRedisSearchInDb', { db: n.db }),
          onSelect: () => {
            props.onUseConnection(n.conn.id, n.db!);
            setLiveSearch(null);
            setTimeout(() => {
              filterInputRef.current?.focus();
              filterInputRef.current?.select();
            }, 0);
          },
        },
        ...(props.onScanRedisPrefix
          ? [{ label: t('explorer.ctxScanRedisPattern'), onSelect: () => props.onScanRedisPrefix!(n.conn.id, n.db!, '*') }]
          : []),
        ...(props.onNewRedisKey && !n.conn.readOnly
          ? [{ label: t('explorer.ctxRedisNewKeyInDb', { db: n.db }), onSelect: () => props.onNewRedisKey!(n.conn.id, n.db!) }]
          : []),
        { separator: true },
        { label: t('explorer.ctxRedisResampleKeys'), onSelect: () => props.onSyncDb(n.conn.id, n.db!) },
        ...(props.onRules
          ? [{ label: t('explorer.ctxRulePackDb'), onSelect: () => props.onRules!(n.conn.id, n.db!) }]
          : []),
        { label: t('explorer.ctxRedisMemReport'), onSelect: () => props.onCapacity(n.conn.id, n.db!) },
        { separator: true },
        { label: t('explorer.ctxCopyDbName'), hint: n.db, onSelect: () => props.onCopy(n.db!) },
      ];
    } else if ((n.kind === 'redisFolder' && n.redisFolder && n.db) || (n.kind === 'redisSearchFolder' && n.redisSearchFolder && n.db)) {
      const folder = (n.redisFolder ?? n.redisSearchFolder)!;
      items = [
        ...(props.onScanRedisPrefix
          ? [{ label: t('explorer.ctxRedisScanPrefix', { pattern: folder.scanPattern }), onSelect: () => props.onScanRedisPrefix!(n.conn.id, n.db!, folder.scanPattern) }]
          : []),
        ...(props.onNewRedisKey && !n.conn.readOnly
          ? [{ label: t('explorer.ctxRedisNewKeyPrefix', { prefix: folder.prefix }), onSelect: () => props.onNewRedisKey!(n.conn.id, n.db!, `${folder.prefix}:`) }]
          : []),
        { separator: true },
        { label: t('explorer.ctxRedisCopyPrefix'), hint: folder.prefix, onSelect: () => props.onCopy(folder.prefix) },
      ];
    } else if (n.kind === 'redisSearchKey' && n.redisSearchItem && n.db) {
      const keyName = n.redisSearchItem.key;
      const synthGroup: GroupInfo = {
        key: keyName,
        displayName: keyName,
        kind: 'single',
        count: 1,
        templateName: keyName,
        namePattern: keyName,
        matcher: /^$/,
        columns: [],
        indexes: [],
        estimatedRows: 1,
        dataBytes: 0,
        indexBytes: 0,
      };
      const synthRef: TableRef = { connId: n.conn.id, db: n.db, group: synthGroup, physical: keyName };
      items = [
        {
          label: t('explorer.ctxRedisOpenValue'),
          kbd: 'Enter',
          onSelect: () => (props.onOpenRedisKey ? props.onOpenRedisKey(n.conn.id, n.db!, keyName) : props.onOpenSelect(synthRef)),
        },
        {
          label: t('explorer.ctxInspectRedisKey'),
          kbd: 'Ctrl+I',
          onSelect: () => (props.onInspectObject ? props.onInspectObject(synthRef, 'columns') : props.onDescribe(synthRef)),
        },
        { separator: true },
        { label: t('explorer.ctxInsertName'), onSelect: () => props.onInsert(quoteRedisArg(keyName)) },
        { label: t('explorer.ctxCopyName'), hint: keyName, onSelect: () => props.onCopy(keyName) },
        ...(props.onDeleteRedisKey && !n.conn.readOnly
          ? [
              { separator: true } as MenuItem,
              { label: t('explorer.ctxRedisDeleteKey'), onSelect: () => props.onDeleteRedisKey!(n.conn.id, n.db!, keyName) },
            ]
          : []),
      ];
    } else if (n.kind === 'db' && n.db) {
      const isPgSchema = Boolean(n.pgDb);
      const isMySQL = isMySQLFamily(n.conn.dialect);
      const isMongo = n.conn.dialect === 'mongodb';
      items = [
        {
          label: isPgSchema ? t('explorer.ctxSetCurrentSchema', { scope: n.db }) : t('explorer.ctxSetCurrentDb'),
          onSelect: () => props.onUseConnection(n.conn.id, n.db!),
        },
        ...(props.onInspectContainer
          ? [
              {
                label: isPgSchema ? t('explorer.ctxSchemaDetails') : t('explorer.ctxDbDetails'),
                onSelect: () =>
                  props.onInspectContainer!(
                    n.conn.id,
                    isPgSchema
                      ? { catalog: n.pgDb!, namespace: n.label, kind: 'schema', name: n.label }
                      : { catalog: n.db!, kind: 'database', name: n.db! }
                  ),
              },
            ]
          : []),
        ...(props.onCreateContainer && isPgSchema
          ? [{ label: t('explorer.ctxNewPgSchema'), onSelect: () => props.onCreateContainer!(n.conn.id, 'schema', n.pgDb!) }]
          : []),
        ...(props.onCreateContainer && !isPgSchema && isMySQL
          ? [{ label: t('explorer.ctxNewMysqlDatabase'), onSelect: () => props.onCreateContainer!(n.conn.id, 'database') }]
          : []),
        ...(props.onCreateContainer && !isPgSchema && isMongo
          ? [
              { label: t('explorer.ctxNewMongoCollection'), onSelect: () => props.onCreateContainer!(n.conn.id, 'collection', n.db!) },
              { label: t('explorer.ctxNewMongoDb'), onSelect: () => props.onCreateContainer!(n.conn.id, 'database') },
            ]
          : []),
        ...(props.onCreateContainer && !isPgSchema && n.conn.dialect === 'postgres'
          ? [
              { label: t('explorer.ctxNewPgSchema'), onSelect: () => props.onCreateContainer!(n.conn.id, 'schema', n.db!) },
              { label: t('explorer.ctxNewDatabase'), onSelect: () => props.onCreateContainer!(n.conn.id, 'database') },
            ]
          : []),
        { separator: true },
        {
          label: isPgSchema ? t('explorer.ctxSyncSchemaCatalog') : t('explorer.ctxSyncDbCatalog'),
          onSelect: () => props.onSyncDb(n.conn.id, n.db!),
        },
        { label: t('explorer.ctxInspectDiff'), onSelect: () => props.onInspectDiff(n.conn.id, n.db!) },
        ...(props.onRules
          ? [{ label: isPgSchema ? t('explorer.ctxRulePackSchema') : t('explorer.ctxRulePackDb'), onSelect: () => props.onRules!(n.conn.id, n.db!) }]
          : []),
        { label: isPgSchema ? t('explorer.ctxCapacitySchema') : t('explorer.ctxCapacityDb'), onSelect: () => props.onCapacity(n.conn.id, n.db!) },
        ...(props.onOpenSchemaDiff
          ? [{ label: t('explorer.ctxSchemaDiff'), kbd: 'Ctrl+Shift+I', onSelect: () => props.onOpenSchemaDiff!(n.conn.id, n.db!) }]
          : []),
        ...(props.onDesignTable && (isMySQL || n.conn.dialect === 'postgres')
          ? [{ label: t('explorer.ctxNewTable'), onSelect: () => props.onDesignTable!(n.conn.id, n.db!, '', 'create') }]
          : []),
        ...(props.onOpenTransfer
          ? [{ label: t('explorer.ctxTransferWizard'), onSelect: () => props.onOpenTransfer!(n.conn.id, n.db!, 'backup') }]
          : []),
        { separator: true },
        {
          label: isPgSchema ? t('explorer.ctxCopySchemaName') : t('explorer.ctxCopyDbName'),
          hint: isPgSchema ? n.label : n.db,
          onSelect: () => props.onCopy(isPgSchema ? n.label : n.db!),
        },
      ];
    } else if (n.kind === 'tables' && n.db) {
      items = [
        { label: t('explorer.ctxSyncDbCatalog'), onSelect: () => props.onSyncDb(n.conn.id, n.db!) },
        { label: t('explorer.ctxInspectDiff'), onSelect: () => props.onInspectDiff(n.conn.id, n.db!) },
        ...(props.onDesignTable && (isMySQLFamily(n.conn.dialect) || n.conn.dialect === 'postgres')
          ? [{ label: t('explorer.ctxNewTable'), onSelect: () => props.onDesignTable!(n.conn.id, n.db!, '', 'create') }]
          : []),
        ...(props.onCreateContainer && n.conn.dialect === 'mongodb'
          ? [{ label: t('explorer.ctxNewMongoCollection'), onSelect: () => props.onCreateContainer!(n.conn.id, 'collection', n.db!) }]
          : []),
      ];
    } else if ((n.kind === 'group' || n.kind === 'shard') && tblRef && n.conn.dialect === 'redis') {
      const isConcreteKey = Boolean(n.physical || n.isSingleRedisKey || n.group!.kind === 'single');
      const keyName = n.physical ?? n.group!.templateName ?? n.group!.key;
      const scanPat = n.redisFolder?.scanPattern ?? (n.group!.namePattern && n.group!.namePattern.includes('*') ? n.group!.namePattern : `${n.group!.key.replace(/^@/, '')}:*`);
      if (isConcreteKey) {
        items = [
          {
            label: t('explorer.ctxRedisOpenValue'),
            kbd: 'Enter',
            onSelect: () => (props.onOpenRedisKey ? props.onOpenRedisKey(n.conn.id, n.db!, keyName) : props.onOpenSelect({ ...tblRef, physical: keyName })),
          },
          {
            label: t('explorer.ctxInspectRedisKey'),
            kbd: 'Ctrl+I',
            onSelect: () => (props.onInspectObject ? props.onInspectObject({ ...tblRef, physical: keyName }, 'columns') : props.onDescribe({ ...tblRef, physical: keyName })),
          },
          { separator: true },
          { label: t('explorer.ctxInsertName'), onSelect: () => props.onInsert(quoteRedisArg(keyName)) },
          { label: t('explorer.ctxCopyName'), hint: keyName, onSelect: () => props.onCopy(keyName) },
          ...(props.onDeleteRedisKey && !n.conn.readOnly
            ? [
                { separator: true } as MenuItem,
                { label: t('explorer.ctxRedisDeleteKey'), onSelect: () => props.onDeleteRedisKey!(n.conn.id, n.db!, keyName) },
              ]
            : []),
        ];
      } else {
        items = [
          {
            label: t('explorer.ctxScanRedisPattern'),
            kbd: 'Enter',
            onSelect: () => (props.onScanRedisPrefix ? props.onScanRedisPrefix(n.conn.id, n.db!, scanPat) : props.onOpenSelect(tblRef)),
          },
          {
            label: t('explorer.ctxRedisSampleFirstKey'),
            onSelect: () => (props.onOpenRedisKey ? props.onOpenRedisKey(n.conn.id, n.db!, n.group!.templateName) : props.onOpenSelect({ ...tblRef, physical: n.group!.templateName })),
          },
          {
            label: t('explorer.ctxInspectRedisKey'),
            kbd: 'Ctrl+I',
            onSelect: () => (props.onInspectObject ? props.onInspectObject(tblRef, 'columns') : props.onDescribe(tblRef)),
          },
          ...(props.onOpenTransfer
            ? [{ label: t('explorer.ctxRedisExportKeys'), onSelect: () => props.onOpenTransfer!(n.conn.id, n.db!, 'export', n.group!.key) }]
            : []),
          { separator: true },
          ...(props.onRules
            ? [{ label: t('explorer.ctxConfigureRules'), onSelect: () => props.onRules!(n.conn.id, n.db!) }]
            : []),
          { label: t('explorer.ctxCopyName'), onSelect: () => props.onCopy(n.group!.key) },
        ];
      }
    } else if ((n.kind === 'group' || n.kind === 'shard') && tblRef && n.conn.dialect === 'mongodb') {
      const collName = n.physical ?? n.group!.templateName ?? n.group!.key;
      const dbName = n.db!;
      const idxCount = n.group!.indexCount ?? n.group!.indexes.length;
      const isRo = n.conn.readOnly;
      const isView = n.group!.collectionType === 'view' || Boolean(n.group!.badges?.includes('View'));
      const capManifest = props.capabilitiesByConn?.[n.conn.id];
      const watchCap = capManifest?.features?.['mongo.change_stream'];
      const watchDisabled = watchCap?.level === 'none';
      const isPinned = Boolean(n.isPinnedMongo);
      const fieldNames = n.group!.columns.map((c) => c.name);
      items = [
        {
          label: t('explorer.ctxMongoViewDocs'),
          kbd: t('explorer.ctxMongoViewDocsHint'),
          onSelect: () => props.onOpenSelect(tblRef),
        },
        ...(props.onOpenPipeline
          ? [{ label: t('explorer.ctxMongoPipelineStudio'), kbd: 'Ctrl+Shift+A', onSelect: () => props.onOpenPipeline!(tblRef) }]
          : []),
        {
          label: t('explorer.ctxMongoSchemaValidator'),
          onSelect: () => (props.onInspectObject ? props.onInspectObject(tblRef, 'schema_profile') : props.onDescribe(tblRef)),
        },
        {
          label: idxCount > 0 ? t('explorer.ctxMongoIndexesStats', { count: idxCount }) : t('explorer.ctxMongoIndexesStatsBase'),
          onSelect: () => (props.onInspectObject ? props.onInspectObject(tblRef, 'indexes') : props.onDescribe(tblRef)),
        },
        {
          label: t('explorer.ctxMongoCollStats'),
          onSelect: () => (props.onInspectObject ? props.onInspectObject(tblRef, 'storage') : props.onDescribe(tblRef)),
        },
        { separator: true },
        ...(props.onMongoInsertDoc && !isView
          ? [{ label: t('explorer.ctxMongoInsertDoc'), disabled: isRo, onSelect: () => props.onMongoInsertDoc!(n.conn.id, dbName, collName) }]
          : []),
        ...(props.onOpenMongoWatch && !isView
          ? [
              {
                label: t('explorer.ctxMongoWatchColl'),
                hint: watchDisabled ? (watchCap?.reason || 'ReplicaSet 3.6+') : '3.6+ RS',
                disabled: watchDisabled,
                onSelect: () => props.onOpenMongoWatch!(n.conn.id, dbName, collName),
              },
            ]
          : []),
        ...(props.onOpenMonitorNs
          ? [{ label: t('explorer.ctxMongoCurrentOp'), hint: 'ns filter', onSelect: () => props.onOpenMonitorNs!(n.conn.id, dbName, collName) }]
          : []),
        { separator: true },
        ...(props.onOpenTransfer
          ? [
              { label: t('explorer.ctxMongoExportColl'), onSelect: () => props.onOpenTransfer!(n.conn.id, dbName, 'export', collName) },
              ...(!isView ? [{ label: t('explorer.ctxMongoImportColl'), disabled: isRo, onSelect: () => props.onOpenTransfer!(n.conn.id, dbName, 'import', collName) }] : []),
            ]
          : []),
        ...(props.onMongoCreateIndex && !isView
          ? [{ label: t('explorer.ctxMongoNewIndex'), disabled: isRo, onSelect: () => props.onMongoCreateIndex!(n.conn.id, dbName, collName, fieldNames) }]
          : []),
        ...(props.onMongoCollectionAction
          ? [
              ...(!isView
                ? [{ label: t('explorer.ctxMongoRenameColl'), disabled: isRo, onSelect: () => props.onMongoCollectionAction!(n.conn.id, dbName, collName, 'rename') }]
                : []),
              { label: t('explorer.ctxMongoDuplicateColl'), disabled: isRo, onSelect: () => props.onMongoCollectionAction!(n.conn.id, dbName, collName, 'duplicate') },
              { label: t('explorer.ctxMongoCreateView'), disabled: isRo, onSelect: () => props.onMongoCollectionAction!(n.conn.id, dbName, collName, 'createView') },
              ...(!isView
                ? [{ label: t('explorer.ctxMongoValidateColl'), onSelect: () => props.onMongoCollectionAction!(n.conn.id, dbName, collName, 'validate') }]
                : []),
              ...(!isView ? [{ label: t('explorer.ctxMongoCompactColl'), disabled: isRo, onSelect: () => props.onMongoCollectionAction!(n.conn.id, dbName, collName, 'compact') }] : []),
              { separator: true } as MenuItem,
              ...(!isView ? [{ label: t('explorer.ctxMongoClearColl'), disabled: isRo, danger: true, onSelect: () => props.onMongoCollectionAction!(n.conn.id, dbName, collName, 'clear') }] : []),
              { label: t('explorer.ctxMongoDropColl'), kbd: 'Del', disabled: isRo, danger: true, onSelect: () => props.onMongoCollectionAction!(n.conn.id, dbName, collName, 'drop') },
            ]
          : []),
        { separator: true },
        { label: isPinned ? t('explorer.ctxMongoUnpinColl') : t('explorer.ctxMongoPinColl'), onSelect: () => toggleMongoPin(n.conn.id, dbName, collName) },
        { label: t('explorer.ctxInsertName'), onSelect: () => props.onInsert(collName) },
        { label: t('explorer.ctxMongoCopyCollName'), kbd: 'Alt+Ctrl+C', onSelect: () => props.onCopy(collName) },
        ...(props.onOpenSchemaDiff
          ? [{ label: t('explorer.ctxSchemaDiff'), onSelect: () => props.onOpenSchemaDiff!(n.conn.id, dbName, collName) }]
          : []),
        { label: t('explorer.ctxSyncDbCatalog'), kbd: 'Ctrl+R', onSelect: () => props.onSyncDb(n.conn.id, dbName) },
      ];
    } else if (n.kind === 'idxs' && n.conn.dialect === 'mongodb' && tblRef && props.onMongoCreateIndex) {
      const collName = n.group!.templateName || n.group!.key;
      items = [
        {
          label: t('explorer.ctxMongoNewIndex'),
          disabled: n.conn.readOnly,
          onSelect: () => props.onMongoCreateIndex!(n.conn.id, n.db!, collName, n.group!.columns.map((c) => c.name)),
        },
        ...(props.onInspectObject
          ? [{ label: t('explorer.ctxMongoIndexesStatsBase'), onSelect: () => props.onInspectObject!(tblRef, 'indexes') }]
          : []),
      ];
    } else if (n.kind === 'mongoValidator' && tblRef && props.onInspectObject) {
      items = [{ label: t('explorer.ctxMongoSchemaValidator'), onSelect: () => props.onInspectObject!(tblRef, 'schema_profile') }];
    } else if ((n.kind === 'group' || n.kind === 'shard') && tblRef) {
      const name = n.physical ?? n.group!.key;
      items = [
        {
          label: n.conn.dialect === 'redis' && !n.physical ? t('explorer.ctxScanRedisPattern') : t('explorer.ctxSelectTop200'),
          kbd: 'Enter',
          onSelect: () => props.onOpenSelect(tblRef),
        },
        {
          label: n.conn.dialect === 'redis' ? t('explorer.ctxInspectRedisKey') : t('explorer.ctxObjectInspector'),
          kbd: 'Ctrl+I',
          onSelect: () => (props.onInspectObject ? props.onInspectObject(tblRef, 'columns') : props.onDescribe(tblRef)),
        },
        ...(n.conn.dialect === 'sqlite' && props.onInspectObject
          ? [
              { label: t('explorer.ctxAffinityScan'), onSelect: () => props.onInspectObject!(tblRef, 'columns') },
              {
                label: t('explorer.ctxRebuildWizard'),
                hint: n.conn.readOnly ? t('explorer.ctxScriptOnlyHint') : undefined,
                onSelect: () => props.onInspectObject!(tblRef, 'rebuild'),
              },
            ]
          : []),
        ...(props.onDesignTable && (n.conn.dialect === 'mysql' || n.conn.dialect === 'postgres')
          ? [
              {
                label: n.kind === 'group' && n.group!.count > 1 ? t('explorer.ctxAlterGroup') : t('explorer.ctxAlterTable'),
                onSelect: () =>
                  props.onDesignTable!(
                    n.conn.id,
                    n.db!,
                    n.physical ?? n.group!.templateName,
                    'alter',
                    n.group!.count > 1 ? n.group!.key : undefined
                  ),
              },
            ]
          : []),
        ...(props.onOpenTransfer
          ? [
              {
                label: t('explorer.ctxImportToTable'),
                onSelect: () => props.onOpenTransfer!(n.conn.id, n.db!, 'import', name),
              },
            ]
          : []),
        { separator: true },
        { label: t('explorer.ctxInsertName'), onSelect: () => props.onInsert(name) },
        { label: t('explorer.ctxCopyName'), onSelect: () => props.onCopy(name) },
      ];
      if (n.kind === 'group' && n.group!.count > 1) {
        items.push(
          { separator: true },
          ...(props.onInspectObject
            ? [{ label: t('explorer.ctxShardDrift'), onSelect: () => props.onInspectObject!(tblRef, 'drift') }]
            : []),
          ...(props.onOpenSchemaDiff
            ? [{ label: t('explorer.ctxSchemaDiff'), onSelect: () => props.onOpenSchemaDiff!(n.conn.id, n.db!, n.group!.key) }]
            : []),
          ...(props.onRules
            ? [{ label: t('explorer.ctxConfigureRules'), onSelect: () => props.onRules!(n.conn.id, n.db!) }]
            : []),
          { label: t('explorer.ctxCapacityShort'), onSelect: () => props.onCapacity(n.conn.id, n.db!) }
        );
      } else if (props.onOpenSchemaDiff) {
        items.push(
          { separator: true },
          ...(props.onRules && n.group!.kind === 'rule'
            ? [{ label: t('explorer.ctxConfigureRules'), onSelect: () => props.onRules!(n.conn.id, n.db!) }]
            : []),
          { label: t('explorer.ctxSchemaDiff'), onSelect: () => props.onOpenSchemaDiff!(n.conn.id, n.db!, n.group!.templateName) }
        );
      }
    } else if (n.kind === 'col') {
      items = [
        { label: t('explorer.ctxInsertCol'), onSelect: () => props.onInsert(n.label) },
        { label: t('explorer.ctxCopyCol'), onSelect: () => props.onCopy(n.label) },
      ];
    }
    if (items.length) setMenu({ x: e.clientX, y: e.clientY, items });
  };

  const activate = (n: FlatNode, shiftKey = false) => {
    if (n.kind === 'redisToggleEmpty') {
      toggleRedisNonEmpty();
      return;
    }
    if (n.kind === 'redisSearchMore') {
      void runLiveSearch(true);
      return;
    }
    if (n.kind === 'redisSearchFolder') {
      toggle(n);
      return;
    }
    if (n.kind === 'redisSearchKey' && n.redisSearchItem && n.db) {
      if (props.onOpenRedisKey) props.onOpenRedisKey(n.conn.id, n.db, n.redisSearchItem.key);
      return;
    }
    if (n.kind === 'envGroup' || n.kind === 'conn' || n.kind === 'pgdb' || n.kind === 'db') {
      toggle(n);
      return;
    }
    if (n.conn.dialect === 'redis') {
      if (n.kind === 'redisFolder' && n.redisFolder && n.db) {
        if (props.onScanRedisPrefix) props.onScanRedisPrefix(n.conn.id, n.db, n.redisFolder.scanPattern);
        else toggle(n);
        return;
      }
      if ((n.kind === 'group' || n.kind === 'shard') && n.db && n.group) {
        if (n.physical || n.isSingleRedisKey || n.group.kind === 'single') {
          const keyName = n.physical ?? n.group.templateName ?? n.group.key;
          if (props.onOpenRedisKey) props.onOpenRedisKey(n.conn.id, n.db, keyName);
          else if (tableRef(n)) props.onOpenSelect({ ...tableRef(n)!, physical: keyName });
          return;
        }
        const tRef = tableRef(n);
        if (tRef) {
          props.onOpenSelect(tRef);
          return;
        }
      }
    }
    const t = tableRef(n);
    if (n.kind === 'mongoValidator' && t && props.onInspectObject) {
      props.onInspectObject(t, 'schema_profile');
      return;
    }
    if (n.kind === 'idxs' && n.conn.dialect === 'mongodb' && t && props.onInspectObject) {
      props.onInspectObject(t, 'indexes');
      return;
    }
    if (t && (n.kind === 'group' || n.kind === 'shard')) props.onOpenSelect(t, { skipAutoExec: shiftKey });
    else if (n.expandable) toggle(n);
    else if (n.kind === 'col') props.onInsert(n.label);
  };

  const onKeyDown = (e: ReactKeyboardEvent) => {
    const i = nodes.findIndex((n) => n.id === selected);
    const cur = nodes[i];
    if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
      e.preventDefault();
      const j = Math.min(nodes.length - 1, Math.max(0, i + (e.key === 'ArrowDown' ? 1 : -1)));
      setSelected(nodes[j]?.id ?? null);
    } else if (e.key === 'ArrowRight' && cur?.expandable && !cur.expanded) {
      e.preventDefault();
      toggle(cur);
    } else if (e.key === 'ArrowLeft' && cur) {
      e.preventDefault();
      if (cur.expandable && cur.expanded) toggle(cur);
      else {
        const parent = nodes.slice(0, i).reverse().find((n) => n.depth < cur.depth);
        if (parent) setSelected(parent.id);
      }
    } else if (e.key === 'Enter' && cur) {
      e.preventDefault();
      activate(cur, e.shiftKey);
    } else if (
      e.key === 'Delete' &&
      cur &&
      cur.conn.dialect === 'mongodb' &&
      (cur.kind === 'group' || cur.kind === 'shard') &&
      !cur.conn.readOnly &&
      cur.db &&
      cur.group &&
      props.onMongoCollectionAction
    ) {
      e.preventDefault();
      props.onMongoCollectionAction(cur.conn.id, cur.db, cur.physical ?? cur.group.templateName ?? cur.group.key, 'drop');
    } else if (
      e.altKey &&
      (e.ctrlKey || e.metaKey) &&
      e.key.toLowerCase() === 'c' &&
      cur &&
      cur.conn.dialect === 'mongodb' &&
      (cur.kind === 'group' || cur.kind === 'shard') &&
      cur.group
    ) {
      e.preventDefault();
      props.onCopy(cur.physical ?? cur.group.templateName ?? cur.group.key);
    }
  };

  const activeGroups = groupsForDb(activeConnId, activeDb);
  const total = activeGroups.reduce((s, g) => s + g.count, 0);
  const activeDrift = isActiveRedis ? undefined : (driftByDb[`${activeConnId}:${activeDb}`] ?? Object.values(driftByDb).find((d) => d.changed));
  const targetSearchDb = activeDb || 'db0';
  const promptPattern = rawFilter ? (hasRedisGlobMeta(rawFilter) ? rawFilter : `*${rawFilter}*`) : '*';
  const hasLocalRedisHit =
    isActiveRedis &&
    nodes.some((n) => n.conn.dialect === 'redis' && (n.kind === 'group' || n.kind === 'shard' || n.kind === 'redisFolder'));

  return (
    <>
      <div className="side-head">
        <span className="side-title">{t('explorer.title')}</span>
        <span style={{ display: 'flex', alignItems: 'center', gap: 3 }}>
          {connections.length > 1 && (
            <button
              type="button"
              className={`explorer-scope-pill${focusActiveConn ? ' active' : ''}`}
              aria-pressed={focusActiveConn}
              title={focusActiveConn ? t('explorer.focusActiveTitle') : t('explorer.focusAllTitle')}
              onClick={toggleFocusActiveConn}
            >
              {focusActiveConn
                ? t('explorer.focusActiveBtn')
                : t('explorer.focusAllBtn', { count: connections.length })}
            </button>
          )}
          {!focusActiveConn && (
            <button
              type="button"
              className={`icon-btn sm ${groupByEnv ? 'active' : ''}`}
              aria-label={t('explorer.groupByEnvTitle')}
              aria-pressed={groupByEnv}
              title={t('explorer.groupByEnvTitle')}
              onClick={toggleGroupByEnv}
            >
              <Icon name="groupEnv" size={14} />
            </button>
          )}
          <button className="icon-btn sm" aria-label={t('explorer.manageConnTitle')} title={t('explorer.manageConnTitle')} onClick={props.onNewConnection}>
            <Icon name="plus" size={14} />
          </button>
          <button className="icon-btn sm" aria-label={t('explorer.refreshCatalogAria')} title={t('explorer.refreshCatalogTitle')} onClick={props.onRefresh}>
            <Icon name="refresh" size={14} />
          </button>
        </span>
      </div>
      <div className={`side-filter ${activeLiveSearch ? 'live' : ''}`}>
        <Icon name={isActiveRedis ? 'search' : 'filter'} size={14} />
        <input
          ref={filterInputRef}
          aria-label={t('explorer.filterAria')}
          placeholder={
            isActiveRedis
              ? t('explorer.redisSearchPlaceholder', { db: targetSearchDb })
              : t('explorer.filterPlaceholder')
          }
          value={filter}
          onChange={(e) => {
            const val = e.target.value;
            setFilter(val);
            if (liveSearch) setLiveSearch(null);
          }}
          onKeyDown={(e) => {
            if (e.key === 'Enter' && isActiveRedis && filter.trim()) {
              e.preventDefault();
              void runLiveSearch(false);
            } else if (e.key === 'Escape') {
              if (liveSearch) {
                if (liveSearch.running) stopLiveSearch();
                setLiveSearch(null);
              } else {
                setFilter('');
              }
            }
          }}
        />
        {filter.length > 0 && (
          <button
            type="button"
            className="side-filter-clear"
            aria-label={t('explorer.redisClearFilterAria')}
            title={t('explorer.redisClearFilterAria')}
            onClick={() => {
              if (liveSearch?.running) stopLiveSearch();
              setFilter('');
              setLiveSearch(null);
              filterInputRef.current?.focus();
            }}
          >
            <Icon name="x" size={11} />
          </button>
        )}
        {isActiveRedis && (
          <>
            <button
              type="button"
              className={`side-filter-aa ${redisCaseInsensitive ? 'active' : ''}`}
              aria-pressed={redisCaseInsensitive}
              title={t('explorer.redisCaseInsensitiveTip')}
              onClick={toggleRedisCaseInsensitive}
            >
              Aa
            </button>
            {activeLiveSearch?.running ? (
              <button
                type="button"
                className="side-filter-go stop"
                title={t('explorer.redisStopSearchTip')}
                onClick={stopLiveSearch}
              >
                <Icon name="stop" size={10} />
              </button>
            ) : (
              <button
                type="button"
                className="side-filter-go"
                disabled={!rawFilter}
                title={t('explorer.redisLiveSearchBtnTip', { db: targetSearchDb })}
                onClick={() => void runLiveSearch(false)}
              >
                ↵
              </button>
            )}
          </>
        )}
      </div>
      {isActiveRedis && activeConn && (
        <div className="redis-explorer-bar">
          <div className="redis-seg" role="group" aria-label="Redis Explorer View">
            <button
              type="button"
              className={redisViewMode === 'tree' ? 'active' : ''}
              onClick={() => changeRedisViewMode('tree')}
            >
              {t('explorer.redisViewTree')}
            </button>
            <button
              type="button"
              className={redisViewMode === 'patterns' ? 'active' : ''}
              onClick={() => changeRedisViewMode('patterns')}
            >
              {t('explorer.redisViewPatterns')}
            </button>
          </div>
          <select
            className="redis-type-select"
            aria-label={t('explorer.redisTypeAll')}
            value={redisTypeFilter}
            onChange={(e) => {
              const nextType = e.target.value;
              setRedisTypeFilter(nextType);
              if (liveSearch && !liveSearch.running && filter.trim()) {
                void runLiveSearch(false, liveSearch.db, redisCaseInsensitive, nextType);
              }
            }}
          >
            <option value="">{t('explorer.redisTypeAll')}</option>
            {REDIS_SEARCH_TYPES.map((rt) => (
              <option key={rt} value={rt}>
                {t('explorer.redisTypeOption', { type: rt })}
              </option>
            ))}
          </select>
          {activeConn.databases.length > 1 && !activeLiveSearch && (
            <button
              type="button"
              className={`redis-pill-toggle ${redisNonEmptyOnly ? 'active' : ''}`}
              title={t('explorer.redisShowNonEmptyHint')}
              onClick={toggleRedisNonEmpty}
            >
              {t('explorer.redisNonEmptyOnly')}
            </button>
          )}
          {props.onNewRedisKey && (
            <button
              type="button"
              className="btn sm primary"
              style={{ marginLeft: 'auto', height: 22, padding: '0 7px', fontSize: 11 }}
              disabled={activeConn.readOnly}
              title={activeConn.readOnly ? t('shell.readOnlyChip') : t('explorer.redisNewKeyBtn')}
              onClick={() => props.onNewRedisKey!(activeConn.id, activeDb || 'db0')}
            >
              {t('explorer.redisNewKeyBtn')}
            </button>
          )}
        </div>
      )}
      {activeLiveSearch && (
        <div className={`redis-search-banner ${activeLiveSearch.running ? 'scanning' : ''} ${activeLiveSearch.error ? 'err' : ''}`} role="status">
          <div className="redis-search-banner-top">
            <span className="chip">{activeLiveSearch.db}</span>
            <code className="mono redis-search-pat" title={activeLiveSearch.pattern}>
              {activeLiveSearch.pattern}
              {activeLiveSearch.caseInsensitive ? ' (Aa)' : ''}
            </code>
            <div style={{ marginLeft: 'auto', display: 'inline-flex', alignItems: 'center', gap: 4 }}>
              {props.onScanRedisPrefix && (
                <button
                  type="button"
                  className="btn sm"
                  style={{ height: 19, padding: '0 5px', fontSize: 10 }}
                  onClick={() =>
                    props.onScanRedisPrefix!(
                      activeLiveSearch.connId,
                      activeLiveSearch.db,
                      activeLiveSearch.serverGlob || activeLiveSearch.pattern
                    )
                  }
                >
                  {t('explorer.redisSearchOpenGrid')}
                </button>
              )}
              <button
                type="button"
                className="icon-btn sm"
                style={{ width: 18, height: 18 }}
                aria-label={t('explorer.redisSearchExitAria')}
                title={t('explorer.redisSearchExitAria')}
                onClick={() => {
                  if (activeLiveSearch.running) stopLiveSearch();
                  setLiveSearch(null);
                }}
              >
                <Icon name="x" size={11} />
              </button>
            </div>
          </div>
          <div className="redis-search-banner-meta">
            {activeLiveSearch.running ? (
              <span>
                <span className="spinner" style={{ width: 10, height: 10, marginRight: 5, verticalAlign: 'middle' }} />
                {t('explorer.redisSearchBannerScanning', { db: activeLiveSearch.db })}
              </span>
            ) : activeLiveSearch.error ? (
              <span style={{ color: 'var(--danger)' }}>{activeLiveSearch.error}</span>
            ) : (
              <>
                <span>
                  {activeLiveSearch.totalDbKeys > 0
                    ? t('explorer.redisSearchBannerHitsTotal', {
                        hits: activeLiveSearch.items.length.toLocaleString(locale),
                        scanned: `~${formatCompactCount(activeLiveSearch.scannedEstimate)}`,
                        total: formatCompactCount(activeLiveSearch.totalDbKeys),
                      })
                    : t('explorer.redisSearchBannerHits', {
                        hits: activeLiveSearch.items.length.toLocaleString(locale),
                        scanned: `~${formatCompactCount(activeLiveSearch.scannedEstimate)}`,
                      })}
                </span>
                <span className="mono" style={{ color: 'var(--ok)' }}>
                  {activeLiveSearch.durationMs}ms
                </span>
              </>
            )}
          </div>
        </div>
      )}
      {activeDrift?.changed && !syncingDbs.has(`${activeDrift.connId}:${activeDrift.schema}`) && (
        <div className="drift-banner" role="status">
          <div
            className="drift-text"
            style={{ cursor: 'pointer' }}
            title={t('explorer.driftBannerTitle')}
            onClick={() => props.onInspectDiff(activeDrift.connId, activeDrift.schema)}
          >
            <Icon name="layers" size={13} style={{ color: 'var(--accent-text)', flexShrink: 0, marginTop: 2 }} />
            <span>
              <b className="mono">{activeDrift.schema}</b>{' '}
              {activeDrift.delta > 0
                ? t('explorer.driftDeltaAdded', { delta: activeDrift.delta })
                : activeDrift.delta < 0
                  ? t('explorer.driftDeltaRemoved', { delta: activeDrift.delta })
                  : t('explorer.driftDeltaChanged')}
              {t('explorer.driftTotalCount', { total: activeDrift.remoteCount.toLocaleString(locale) })}
            </span>
          </div>
          <div className="drift-actions">
            <button className="btn sm" onClick={() => props.onInspectDiff(activeDrift.connId, activeDrift.schema)}>
              {t('explorer.driftDetailsBtn')}
            </button>
            <button className="btn sm primary" onClick={() => props.onSyncDb(activeDrift.connId, activeDrift.schema)}>
              {t('explorer.driftSyncBtn')}
            </button>
            <button
              className="btn sm ghost"
              onClick={() => props.onDismissDrift(activeDrift.connId, activeDrift.schema, activeDrift.remoteFingerprint)}
            >
              {t('explorer.driftIgnoreBtn')}
            </button>
          </div>
        </div>
      )}
      <div className="tree" ref={scrollRef} role="tree" aria-label={t('explorer.treeAria')} tabIndex={0} onKeyDown={onKeyDown}>
        <div style={{ height: virt.getTotalSize(), position: 'relative' }}>
          {virt.getVirtualItems().map((v) => {
            const n = nodes[v.index];
            return (
              <TreeRow
                key={n.id}
                node={n}
                top={v.start}
                height={rowHeight}
                active={selected === n.id}
                locale={locale}
                t={t}
                onClick={() => {
                  setSelected(n.id);
                  if (n.kind === 'refreshDbs') {
                    props.onRefreshDbs(n.conn.id);
                    return;
                  }
                  if (n.kind === 'redisToggleEmpty') {
                    toggleRedisNonEmpty();
                    return;
                  }
                  if (n.kind === 'redisSearchMore') {
                    void runLiveSearch(true);
                    return;
                  }
                  if (n.kind === 'redisSearchKey' && n.redisSearchItem && n.db) {
                    props.onOpenRedisKey?.(n.conn.id, n.db, n.redisSearchItem.key);
                    return;
                  }
                  if (n.expandable) toggle(n);
                  if (n.kind === 'db') props.onUseConnection(n.conn.id, n.db!);
                }}
                onDoubleClick={(e) => {
                  if (
                    n.kind === 'group' ||
                    n.kind === 'shard' ||
                    n.kind === 'redisFolder' ||
                    n.kind === 'redisSearchKey' ||
                    n.kind === 'mongoValidator' ||
                    (n.kind === 'idxs' && n.conn.dialect === 'mongodb')
                  ) {
                    activate(n, e.shiftKey);
                  }
                }}
                onToggleMongoPin={
                  n.conn.dialect === 'mongodb' && n.kind === 'group' && n.db && n.group
                    ? () => toggleMongoPin(n.conn.id, n.db!, n.group!.templateName || n.group!.key)
                    : undefined
                }
                onScanFolder={
                  n.kind === 'redisFolder' && n.redisFolder && n.db
                    ? () => props.onScanRedisPrefix?.(n.conn.id, n.db!, n.redisFolder!.scanPattern)
                    : n.kind === 'redisSearchFolder' && n.redisSearchFolder && n.db
                      ? () => props.onScanRedisPrefix?.(n.conn.id, n.db!, n.redisSearchFolder!.scanPattern)
                      : undefined
                }
                onOpenConnOverview={n.kind === 'conn' && props.onOverview ? () => props.onOverview!(n.conn.id, 'overview') : undefined}
                onContextMenu={(e) => openMenu(e, n)}
              />
            );
          })}
        </div>
        {nodes.length === 0 && (
          <div className="empty-state">
            {activeLiveSearch && !activeLiveSearch.running ? (
              <div style={{ display: 'flex', flexDirection: 'column', gap: 8, alignItems: 'center' }}>
                <span>
                  {activeLiveSearch.hasMore
                    ? t('explorer.redisSearchEmptyMore', {
                        scanned: `~${formatCompactCount(activeLiveSearch.scannedEstimate)}`,
                      })
                    : t('explorer.redisSearchEmptyDone', { db: activeLiveSearch.db })}
                </span>
                {activeLiveSearch.hasMore && (
                  <button type="button" className="btn sm primary" onClick={() => void runLiveSearch(true)}>
                    {t('explorer.redisSearchScanNextBtn')}
                  </button>
                )}
              </div>
            ) : (
              t('explorer.emptyTree')
            )}
          </div>
        )}
      </div>
      {isActiveRedis && rawFilter && !activeLiveSearch && (
        <div className="redis-search-cta">
          <div className="redis-search-cta-note">
            {t(
              hasLocalRedisHit
                ? 'explorer.redisSearchPromptPartialSample'
                : 'explorer.redisSearchPromptLocalMiss',
              { db: targetSearchDb }
            )}
          </div>
          <button
            type="button"
            className="btn sm primary"
            style={{ width: '100%', justifyContent: 'center' }}
            onClick={() => void runLiveSearch(false)}
          >
            {t('explorer.redisSearchPromptScanBtn', { pattern: promptPattern, db: targetSearchDb })}
          </button>
          {!hasRedisGlobMeta(rawFilter) && props.onOpenRedisKey && (
            <button
              type="button"
              className="btn sm"
              style={{ width: '100%', justifyContent: 'center' }}
              onClick={() => props.onOpenRedisKey!(activeConnId, targetSearchDb, rawFilter)}
            >
              {t('explorer.redisSearchPromptExactBtn', { key: rawFilter })}
            </button>
          )}
        </div>
      )}
      <div className="side-foot">
        <Icon name={syncingDbs.has(`${activeConnId}:${activeDb}`) ? 'refresh' : 'check'} size={13} />
        {syncingDbs.has(`${activeConnId}:${activeDb}`)
          ? t(isActiveRedis ? 'explorer.redisSyncingFooter' : 'explorer.syncingFooter', { db: activeDb })
          : demoMode
            ? t(isActiveRedis ? 'explorer.redisDemoFooter' : 'explorer.demoCatalogFooter', { total: total.toLocaleString(locale) })
            : t(isActiveRedis ? 'explorer.redisCachedFooter' : 'explorer.sqliteCatalogFooter', { total: total.toLocaleString(locale) })}
      </div>
      {menu && <ContextMenu {...menu} label={t('explorer.menuLabel')} onClose={() => setMenu(null)} />}
    </>
  );
}

const KIND_ICON: Partial<Record<Kind, IconName>> = {
  conn: 'server',
  refreshDbs: 'refresh',
  pgdb: 'database',
  db: 'database',
  tables: 'folder',
  views: 'folder',
  routines: 'folder',
  redisFolder: 'folder',
  redisSearchFolder: 'folder',
  redisSearchKey: 'key',
  cols: 'columns',
  idxs: 'index',
  mongoPinned: 'starFilled',
  mongoValidator: 'shield',
  shards: 'layers',
  shard: 'key',
  idx: 'index',
};

interface TreeRowProps {
  node: FlatNode;
  top: number;
  height: number;
  active: boolean;
  locale: string;
  t: TranslateFn;
  onClick: () => void;
  onDoubleClick: (e: ReactMouseEvent) => void;
  onToggleMongoPin?: () => void;
  onScanFolder?: () => void;
  onOpenConnOverview?: () => void;
  onContextMenu: (e: ReactMouseEvent) => void;
}

function TreeRow({ node: n, top, height, active, locale, t, onClick, onDoubleClick, onToggleMongoPin, onScanFolder, onOpenConnOverview, onContextMenu }: TreeRowProps) {
  const pad = 4 + n.depth * 12 + (n.expandable ? 0 : 18);
  const g = n.group;
  if (n.kind === 'envGroup' && n.envTag) {
    return (
      <div
        className={`tnode env-group-row env-${n.envTag} ${active ? 'active' : ''}`}
        style={{ top, height, paddingLeft: pad }}
        role="treeitem"
        aria-level={n.depth + 1}
        aria-expanded={n.expanded}
        aria-selected={active}
        onClick={onClick}
        onContextMenu={onContextMenu}
      >
        <span className="chev">
          <Icon name={n.expanded ? 'chevronDown' : 'chevronRight'} size={12} />
        </span>
        <span className="env-dot" />
        <span className="label">{n.label}</span>
        {n.meta && <span className="count">{n.meta}</span>}
      </div>
    );
  }
  let icon: IconName | undefined = KIND_ICON[n.kind];
  let iconColor = 'var(--muted)';
  if (n.kind === 'conn') {
    iconColor = active
      ? 'var(--accent-text-2)'
      : n.conn.env === 'PROD'
        ? 'var(--danger)'
        : n.conn.env === 'STAGING'
          ? 'var(--warn)'
          : 'var(--text-2)';
  }
  if (n.kind === 'db' && n.pgDb) icon = 'layers';
  if (n.kind === 'shard' && n.conn.dialect !== 'redis') icon = 'table';
  if (n.kind === 'shard' && n.conn.dialect === 'redis') iconColor = 'var(--syn-string)';
  if (n.kind === 'redisFolder' || n.kind === 'redisSearchFolder') iconColor = 'var(--accent-text)';
  if (n.kind === 'mongoPinned') iconColor = 'var(--warn)';
  if (n.kind === 'mongoValidator') {
    iconColor = n.meta && n.meta !== 'off' ? 'var(--ok)' : 'var(--muted)';
  }
  if (n.kind === 'redisSearchKey') {
    iconColor = n.redisSearchItem?.exactMatch ? 'var(--ok)' : 'var(--syn-string)';
  }
  if (n.kind === 'group' && g) {
    if (n.conn.dialect === 'redis') {
      icon = n.isSingleRedisKey || g.kind === 'single' ? 'key' : 'layers';
      iconColor = n.isSingleRedisKey || g.kind === 'single' ? 'var(--syn-string)' : g.kind === 'rule' ? 'var(--accent-text)' : 'var(--muted)';
    } else {
      icon = g.kind === 'single' ? 'table' : 'layers';
      iconColor = g.kind === 'rule' ? 'var(--accent-text)' : 'var(--muted)';
    }
  }
  if (n.kind === 'col') {
    icon = n.column?.pk ? 'key' : 'column';
    iconColor = n.column?.pk ? 'var(--syn-number)' : 'var(--muted)';
  }
  const mono = ['conn', 'pgdb', 'db', 'redisFolder', 'redisSearchFolder', 'redisSearchKey', 'group', 'shard', 'col', 'idx'].includes(n.kind);

  if (n.kind === 'hint') {
    return (
      <div className="tnode hint" style={{ top, height, paddingLeft: pad }} role="treeitem" aria-level={n.depth + 1}>
        <span className="label">{n.label}</span>
      </div>
    );
  }
  if (n.kind === 'redisToggleEmpty') {
    return (
      <button
        type="button"
        className="tnode hint redis-empty-toggle"
        style={{ top, height, paddingLeft: pad, cursor: 'pointer', color: 'var(--accent-text)' }}
        role="treeitem"
        aria-level={n.depth + 1}
        onClick={onClick}
      >
        <span className="label">{n.label}</span>
      </button>
    );
  }
  if (n.kind === 'redisSearchMore') {
    return (
      <button
        type="button"
        className="tnode redis-search-more-row"
        style={{ top, height }}
        role="treeitem"
        aria-level={n.depth + 1}
        onClick={onClick}
      >
        <span className="label">{n.label}</span>
      </button>
    );
  }

  const rowTitle =
    n.kind === 'conn'
      ? `${n.conn.name} — ${formatConnVersionLabel(n.conn)} · ${n.conn.env} · ${n.conn.readOnly ? t('explorer.connReadOnlyTip') : t('explorer.connReadWriteTip')}`
      : n.kind === 'redisFolder' && n.redisFolder
        ? t('explorer.redisFolderTitleTip', { prefix: n.redisFolder.prefix })
        : n.kind === 'redisSearchFolder' && n.redisSearchFolder
          ? t('explorer.redisFolderTitleTip', { prefix: n.redisSearchFolder.prefix })
          : n.kind === 'redisSearchKey' && n.redisSearchItem
            ? t('explorer.redisKeyTitleTip', { name: n.redisSearchItem.key })
            : n.conn.dialect === 'redis' && (n.kind === 'shard' || (n.kind === 'group' && (n.isSingleRedisKey || g?.kind === 'single')))
              ? t('explorer.redisKeyTitleTip', { name: n.physical ?? g?.templateName ?? n.label })
              : g && n.kind === 'group' && n.conn.dialect === 'mongodb'
                ? `${g.displayName} · ${t('explorer.mongoShiftSkipTip')}`
                : g && n.kind === 'group'
                  ? t('explorer.groupTitleTip', { name: g.displayName })
                  : n.kind === 'shard' && n.physical
                    ? `${n.physical} · ${t('explorer.shardTitleTip')}`
                    : undefined;

  const isConnAlertEnv = n.kind === 'conn' && (n.conn.env === 'PROD' || n.conn.env === 'STAGING');
  const connPillLabel =
    n.kind === 'conn'
      ? n.inEnvGroup
        ? connDialectShort(n.conn.dialect)
        : isConnAlertEnv
          ? `${connEnvShort(n.conn.env)} · ${connDialectShort(n.conn.dialect)}`
          : connDialectShort(n.conn.dialect)
      : '';

  return (
    <div
      className={`tnode ${active ? 'active' : ''} ${n.kind === 'conn' ? `conn-row env-${n.conn.env}` : ''} ${n.redisSearchItem?.exactMatch ? 'redis-exact-hit' : ''}`}
      style={{ top, height, paddingLeft: pad }}
      role="treeitem"
      aria-level={n.depth + 1}
      aria-expanded={n.expandable ? n.expanded : undefined}
      aria-selected={active}
      onClick={onClick}
      onDoubleClick={onDoubleClick}
      onContextMenu={onContextMenu}
      title={rowTitle}
    >
      {n.expandable && (
        <span className="chev">
          <Icon name={n.expanded ? 'chevronDown' : 'chevronRight'} size={12} />
        </span>
      )}
      {icon && <Icon name={icon} size={n.kind === 'col' || n.kind === 'idx' ? 13 : 15} style={{ color: iconColor }} />}
      <span className={`label ${mono ? 'mono' : ''}`}>{n.label}</span>
      {n.kind === 'conn' && (
        <>
          <span className={`conn-pill ${isConnAlertEnv ? 'alert' : 'calm'}`}>
            {!n.inEnvGroup && !isConnAlertEnv && <span className="conn-pill-dot" />}
            <span>{connPillLabel}</span>
          </span>
          {onOpenConnOverview && (
            <button
              type="button"
              className="tree-conn-info-btn"
              title={t('explorer.connOverviewBtnTitle')}
              aria-label={t('explorer.connOverviewBtnTitle')}
              onClick={(e) => {
                e.stopPropagation();
                onOpenConnOverview();
              }}
            >
              <Icon name="info" size={12} />
            </button>
          )}
          <span className="conn-lock-slot" aria-hidden="true">
            {n.conn.readOnly && <Icon name="lock" size={12} />}
          </span>
        </>
      )}
      {n.kind === 'group' && n.conn.dialect === 'mongodb' && g?.badges?.map((b) => (
        <span
          key={b}
          className={`tag ${b === 'TS' ? 'ok' : b === 'Capped' ? 'warn' : b === 'View' ? 'rule' : ''}`}
          style={{ fontSize: 10, padding: '0 4px' }}
        >
          {b}
        </span>
      ))}
      {n.kind === 'group' && n.conn.dialect === 'mongodb' && (g?.indexCount ?? 0) > 0 && (
        <span className="count">{g!.indexCount} idx</span>
      )}
      {n.kind === 'group' && n.conn.dialect === 'mongodb' && onToggleMongoPin && (
        <button
          type="button"
          className={`tree-conn-info-btn ${n.isPinnedMongo ? 'active' : ''}`}
          style={n.isPinnedMongo ? { opacity: 1, color: 'var(--warn)' } : undefined}
          title={t('explorer.mongoPinBtnTitle')}
          aria-label={t('explorer.mongoPinBtnTitle')}
          onClick={(e) => {
            e.stopPropagation();
            onToggleMongoPin();
          }}
        >
          <Icon name={n.isPinnedMongo ? 'starFilled' : 'star'} size={11} />
        </button>
      )}
      {n.kind === 'group' && n.conn.dialect !== 'mongodb' && g?.kind === 'rule' && <span className="tag rule">{t('explorer.tagRule')}</span>}
      {n.kind === 'group' && n.conn.dialect !== 'mongodb' && g?.kind === 'auto' && !g.noPK && <span className="tag">{t('explorer.tagAuto')}</span>}
      {n.kind === 'group' && n.conn.dialect !== 'mongodb' && g?.noPK && <span className="tag warn">{t('explorer.tagNoPk')}</span>}
      {n.kind === 'group' && g && g.count > 1 && <span className="count">{g.count.toLocaleString(locale)}</span>}
      {n.kind === 'redisSearchKey' && n.redisSearchItem?.exactMatch && (
        <span className="tnode-exact-tag">{t('explorer.redisSearchExactTag')}</span>
      )}
      {n.kind === 'redisSearchKey' && n.redisSearchItem && (
        <span className={`tnode-type-pill ${redisTypePillClass(n.redisSearchItem.type)}`}>
          {n.redisSearchItem.type.toUpperCase()} · {formatCompactRedisTTL(n.redisSearchItem.pttlMs)}
        </span>
      )}
      {(n.kind === 'redisFolder' || n.kind === 'redisSearchFolder') && onScanFolder && (
        <button
          type="button"
          className="tnode-action"
          onClick={(e) => {
            e.stopPropagation();
            onScanFolder();
          }}
        >
          {t('explorer.redisFolderScanBtn')}
        </button>
      )}
      {(n.kind === 'col' || n.kind === 'idx' || n.kind === 'mongoValidator') && n.meta && <span className="type">{n.meta}</span>}
      {(n.kind === 'db' || n.kind === 'redisFolder' || n.kind === 'redisSearchFolder' || n.kind === 'pgdb' || n.kind === 'tables' || n.kind === 'views' || n.kind === 'routines' || n.kind === 'cols' || n.kind === 'shards') && n.meta && (
        <span className="count">{n.meta}</span>
      )}
    </div>
  );
}
