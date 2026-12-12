/**
 * Demo catalog used until the Go drivers expose real metadata.
 * Shapes mirror internal/metadata.TableGroup and internal/driver.TableDetail so
 * swapping in backend calls later only changes where the data comes from.
 */
import type { Dialect, WhereBinding } from '../api/client';
import { getLocale, getT, type I18nKey } from '../i18n/runtime.ts';

export type EnvTag = 'PROD' | 'STAGING' | 'DEV' | 'LOCAL';

export interface ConnectionInfo {
  id: string;
  name: string;
  dialect: Dialect;
  env: EnvTag;
  host: string;
  serverVersion: string;
  readOnly: boolean;
  databases: string[];
  defaultDatabase?: string;
}

export interface ColumnInfo {
  name: string;
  type: string;
  pk?: boolean;
  nullable?: boolean;
}

export interface IndexInfo {
  name: string;
  columns: string[];
  unique?: boolean;
}

export type GroupKind = 'rule' | 'auto' | 'single';

export interface RouteSpec {
  strategy: string;
  params: string[];
  branches?: string[];
  whereBindings?: WhereBinding[];
  divisor?: number;
  channels?: number;
  days?: number;
  format?: string;
}

export interface GroupInfo {
  key: string;
  displayName: string;
  kind: GroupKind;
  ruleId?: string;
  count: number;
  templateName: string;
  namePattern: string;
  matcher: RegExp;
  columns: ColumnInfo[];
  indexes: IndexInfo[];
  route?: RouteSpec;
  estimatedRows: number;
  dataBytes: number;
  indexBytes: number;
  noPK?: boolean;
  badges?: string[];
  collectionType?: string;
  hasValidator?: boolean;
  validationLevel?: string;
  indexCount?: number;
}

export const CONNECTIONS: ConnectionInfo[] = [
  {
    id: 'prod-mysql-01',
    name: 'prod-mysql-01',
    dialect: 'mysql',
    env: 'PROD',
    host: '192.0.2.41:3306',
    serverVersion: 'MySQL 8.0.36',
    readOnly: true,
    databases: ['app_db', 'reporting_db'],
  },
  {
    id: 'prod-mysql-ops',
    name: 'prod-mysql-ops',
    dialect: 'mysql',
    env: 'PROD',
    host: '192.0.2.41:3306',
    serverVersion: 'MySQL 8.0.36',
    readOnly: false,
    databases: ['app_db'],
  },
  {
    id: 'staging-pg',
    name: 'staging-pg',
    dialect: 'postgres',
    env: 'STAGING',
    host: '198.51.100.15:5432',
    serverVersion: 'PostgreSQL 16.4',
    readOnly: false,
    databases: ['app'],
  },
  {
    id: 'local-mysql',
    name: 'local-mysql',
    dialect: 'mysql',
    env: 'DEV',
    host: '127.0.0.1:3306',
    serverVersion: 'MySQL 8.4.2',
    readOnly: false,
    databases: ['app_db'],
  },
  {
    id: 'local-sqlite-app',
    name: 'local-sqlite-app',
    dialect: 'sqlite',
    env: 'LOCAL',
    host: '~/.tablefold/demo/shop_dev.db',
    serverVersion: 'SQLite 3.54.1 (WAL)',
    readOnly: false,
    databases: ['main', 'archive'],
  },
  {
    id: 'stg-mongo-rs0',
    name: 'stg-mongo-rs0',
    dialect: 'mongodb',
    env: 'STAGING',
    host: '198.51.100.11:27017,198.51.100.12:27017/shop_mongo?replicaSet=rs0',
    serverVersion: 'MongoDB 7.0.14 (rs0)',
    readOnly: false,
    databases: ['shop_mongo'],
  },
  {
    id: 'prod-redis-cluster',
    name: 'prod-redis-cluster',
    dialect: 'redis',
    env: 'PROD',
    host: '198.51.100.21:6379,198.51.100.22:6379,198.51.100.23:6379',
    serverVersion: 'Redis 7.4.1 (Cluster 3M/3R)',
    readOnly: false,
    databases: ['db0'],
  },
];

const GB = 1024 ** 3;

const APP_GROUPS: GroupInfo[] = [
  {
    key: '@biz_detail_log',
    displayName: 'biz_detail_log',
    kind: 'rule',
    ruleId: 'detail_log_script',
    count: 58420,
    templateName: 'biz_detail_log_101_20261207',
    namePattern: 'biz_detail_log_{ch}_{ymd}',
    matcher: /^biz_detail_log_\d+_\d{8}$/,
    columns: [
      { name: 'id', type: 'bigint', pk: true },
      { name: 'channel_id', type: 'int' },
      { name: 'status', type: 'varchar(16)' },
      { name: 'amount', type: 'decimal(12,2)' },
      { name: 'created_at', type: 'datetime' },
      { name: 'created_by', type: 'varchar(32)', nullable: true },
      { name: 'credit_flag', type: 'tinyint(1)' },
      { name: 'note', type: 'varchar(255)', nullable: true },
      { name: 'updated_at', type: 'datetime', nullable: true },
    ],
    indexes: [
      { name: 'PRIMARY', columns: ['id'], unique: true },
      { name: 'idx_channel', columns: ['channel_id'] },
      { name: 'idx_created', columns: ['created_at'] },
    ],
    route: { strategy: 'channel_date', params: ['channel_id', 'start_date', 'end_date'], channels: 40, days: 1461 },
    estimatedRows: 120_000_000,
    dataBytes: 82.4 * GB,
    indexBytes: 31.2 * GB,
  },
  {
    key: '@wallet_transactions',
    displayName: 'wallet_transactions',
    kind: 'rule',
    ruleId: 'wallet_tx_mod128',
    count: 128,
    templateName: 'wallet_transactions_000',
    namePattern: 'wallet_transactions_{000-127}',
    matcher: /^wallet_transactions_\d{3}$/,
    columns: [
      { name: 'id', type: 'bigint', pk: true },
      { name: 'user_id', type: 'bigint' },
      { name: 'tx_type', type: 'varchar(16)' },
      { name: 'amount', type: 'decimal(14,2)' },
      { name: 'balance_after', type: 'decimal(14,2)' },
      { name: 'created_at', type: 'datetime' },
    ],
    indexes: [
      { name: 'PRIMARY', columns: ['id'], unique: true },
      { name: 'idx_user_created', columns: ['user_id', 'created_at'] },
    ],
    route: { strategy: 'mod', params: ['user_id'], divisor: 128, format: 'wallet_transactions_%03d' },
    estimatedRows: 96_000_000,
    dataBytes: 18.6 * GB,
    indexBytes: 6.1 * GB,
  },
  {
    key: 'metric_rollup_1m_*',
    displayName: 'metric_rollup_1m',
    kind: 'auto',
    count: 128,
    templateName: 'metric_rollup_1m_000',
    namePattern: 'metric_rollup_1m_{000-127}',
    matcher: /^metric_rollup_1m_\d{3}$/,
    columns: [
      { name: 'id', type: 'bigint', pk: true },
      { name: 'bucket_key', type: 'varchar(32)' },
      { name: 'result', type: 'varchar(64)' },
      { name: 'sampled_at', type: 'datetime' },
    ],
    indexes: [
      { name: 'PRIMARY', columns: ['id'], unique: true },
      { name: 'uk_bucket', columns: ['bucket_key'], unique: true },
    ],
    estimatedRows: 4_100_000,
    dataBytes: 1.9 * GB,
    indexBytes: 0.7 * GB,
  },
  {
    key: 'audit_log_no_pk_*',
    displayName: 'audit_log_no_pk',
    kind: 'auto',
    count: 365,
    templateName: 'audit_log_no_pk_20261207',
    namePattern: 'audit_log_no_pk_{ymd}',
    matcher: /^audit_log_no_pk_\d{8}$/,
    columns: [
      { name: 'actor', type: 'varchar(64)' },
      { name: 'action', type: 'varchar(32)' },
      { name: 'status', type: 'varchar(16)' },
      { name: 'created_at', type: 'datetime' },
    ],
    indexes: [{ name: 'idx_created', columns: ['created_at'] }],
    estimatedRows: 2_200_000,
    dataBytes: 0.9 * GB,
    indexBytes: 0.2 * GB,
    noPK: true,
  },
  {
    key: 'sys_config',
    displayName: 'sys_config',
    kind: 'single',
    count: 1,
    templateName: 'sys_config',
    namePattern: 'sys_config',
    matcher: /^sys_config$/,
    columns: [
      { name: 'id', type: 'int', pk: true },
      { name: 'cfg_key', type: 'varchar(64)' },
      { name: 'cfg_value', type: 'text', nullable: true },
      { name: 'updated_at', type: 'datetime' },
    ],
    indexes: [
      { name: 'PRIMARY', columns: ['id'], unique: true },
      { name: 'uk_cfg_key', columns: ['cfg_key'], unique: true },
    ],
    estimatedRows: 42,
    dataBytes: 16 * 1024,
    indexBytes: 16 * 1024,
  },
];

const REPORTING_GROUPS: GroupInfo[] = [
  {
    key: 'daily_summary',
    displayName: 'daily_summary',
    kind: 'single',
    count: 1,
    templateName: 'daily_summary',
    namePattern: 'daily_summary',
    matcher: /^daily_summary$/,
    columns: [
      { name: 'id', type: 'bigint', pk: true },
      { name: 'stat_date', type: 'date' },
      { name: 'channel_id', type: 'int' },
      { name: 'orders', type: 'int' },
      { name: 'gmv', type: 'decimal(16,2)' },
    ],
    indexes: [{ name: 'PRIMARY', columns: ['id'], unique: true }],
    estimatedRows: 58_000,
    dataBytes: 12 * 1024 * 1024,
    indexBytes: 4 * 1024 * 1024,
  },
];

export const SQLITE_GROUPS: GroupInfo[] = [
  {
    key: 'sqlite_orders',
    displayName: 'sqlite_orders',
    kind: 'single',
    count: 1,
    templateName: 'sqlite_orders',
    namePattern: 'sqlite_orders',
    matcher: /^sqlite_orders$/,
    columns: [
      { name: 'id', type: 'INTEGER', pk: true },
      { name: 'user_id', type: 'INTEGER' },
      { name: 'amount', type: 'INT' },
      { name: 'note', type: 'TEXT', nullable: true },
    ],
    indexes: [
      { name: 'PRIMARY', columns: ['id'], unique: true },
      { name: 'idx_orders_user', columns: ['user_id'] },
    ],
    estimatedRows: 12400,
    dataBytes: 2.1 * 1024 * 1024,
    indexBytes: 0.6 * 1024 * 1024,
  },
  {
    key: 'events_strict',
    displayName: 'events_strict [STRICT]',
    kind: 'single',
    count: 1,
    templateName: 'events_strict',
    namePattern: 'events_strict',
    matcher: /^events_strict$/,
    columns: [
      { name: 'id', type: 'INTEGER', pk: true },
      { name: 'payload', type: 'TEXT' },
    ],
    indexes: [{ name: 'PRIMARY', columns: ['id'], unique: true }],
    estimatedRows: 82000,
    dataBytes: 18.4 * 1024 * 1024,
    indexBytes: 1.9 * 1024 * 1024,
  },
  {
    key: 'kv_cache',
    displayName: 'kv_cache [WITHOUT ROWID]',
    kind: 'single',
    count: 1,
    templateName: 'kv_cache',
    namePattern: 'kv_cache',
    matcher: /^kv_cache$/,
    columns: [
      { name: 'k', type: 'TEXT', pk: true },
      { name: 'v', type: 'BLOB', nullable: true },
    ],
    indexes: [{ name: 'PRIMARY', columns: ['k'], unique: true }],
    estimatedRows: 4200,
    dataBytes: 640 * 1024,
    indexBytes: 0,
  },
];

export const MONGO_GROUPS: GroupInfo[] = [
  {
    key: 'orders',
    displayName: 'orders',
    kind: 'single',
    count: 1,
    templateName: 'orders',
    namePattern: 'orders',
    matcher: /^orders$/,
    columns: [
      { name: '_id', type: 'ObjectId', pk: true },
      { name: 'userId', type: 'Int64' },
      { name: 'status', type: 'String' },
      { name: 'amount', type: 'Decimal128' },
      { name: 'vipTier', type: 'String', nullable: true },
      { name: 'discountCode', type: 'String', nullable: true },
      { name: 'items', type: 'Array' },
      { name: 'createdAt', type: 'Date' },
    ],
    indexes: [
      { name: '_id_', columns: ['_id'], unique: true },
      { name: 'idx_userId_createdAt', columns: ['userId', 'createdAt'] },
    ],
    estimatedRows: 284_200,
    dataBytes: 480 * 1024 * 1024,
    indexBytes: 124 * 1024 * 1024,
  },
  {
    key: 'users',
    displayName: 'users',
    kind: 'single',
    count: 1,
    templateName: 'users',
    namePattern: 'users',
    matcher: /^users$/,
    columns: [
      { name: '_id', type: 'ObjectId', pk: true },
      { name: 'uid', type: 'Int64' },
      { name: 'email', type: 'String' },
      { name: 'profile.tier', type: 'String', nullable: true },
    ],
    indexes: [{ name: '_id_', columns: ['_id'], unique: true }],
    estimatedRows: 92_100,
    dataBytes: 86 * 1024 * 1024,
    indexBytes: 24 * 1024 * 1024,
  },
  {
    key: '@app_logs',
    displayName: 'app_logs',
    kind: 'rule',
    ruleId: 'mongo_app_logs_daily',
    count: 30,
    templateName: 'app_logs_20261207',
    namePattern: 'app_logs_{ymd}',
    matcher: /^app_logs_\d{8}$/,
    columns: [
      { name: '_id', type: 'ObjectId', pk: true },
      { name: 'level', type: 'String' },
      { name: 'service', type: 'String' },
      { name: 'ts', type: 'Date' },
    ],
    indexes: [{ name: '_id_', columns: ['_id'], unique: true }],
    estimatedRows: 18_400_000,
    dataBytes: 14.2 * GB,
    indexBytes: 2.1 * GB,
  },
];

export const VIEW_COUNT = 12;
export const ROUTINE_COUNT = 34;

const REDIS_GROUPS: GroupInfo[] = [
  {
    key: '@user_profile',
    displayName: 'user:profile',
    kind: 'rule',
    ruleId: 'redis_user_profile',
    count: 148200,
    templateName: 'user:profile:10086',
    namePattern: 'user:{id}:profile',
    matcher: /^user:[^:]+:profile$/,
    columns: [
      { name: 'field', type: 'string', pk: true },
      { name: 'value', type: 'string' },
    ],
    indexes: [{ name: 'HASH', columns: ['field'], unique: true }],
    route: { strategy: 'template', params: ['id'] },
    estimatedRows: 148_200,
    dataBytes: 3.8 * GB,
    indexBytes: 0,
  },
  {
    key: '@cart_items',
    displayName: 'cart:{uid}:items',
    kind: 'rule',
    ruleId: 'redis_cart_items',
    count: 52400,
    templateName: 'cart:{10086}:items',
    namePattern: 'cart:{uid}:items',
    matcher: /^cart:\{[^:]+\}:items$/,
    columns: [
      { name: 'member', type: 'string', pk: true },
      { name: 'score', type: 'double' },
    ],
    indexes: [{ name: 'ZSET', columns: ['member'], unique: true }],
    route: { strategy: 'template', params: ['uid'] },
    estimatedRows: 52_400,
    dataBytes: 1.4 * GB,
    indexBytes: 0,
  },
  {
    key: '@order_lock',
    displayName: 'order:lock',
    kind: 'auto',
    count: 420,
    templateName: 'order:lock:9001',
    namePattern: 'order:lock:*',
    matcher: /^order:lock:[^:]+$/,
    columns: [{ name: 'value', type: 'string' }],
    indexes: [],
    estimatedRows: 420,
    dataBytes: 64 * 1024,
    indexBytes: 0,
  },
  {
    key: 'stream:trade_events',
    displayName: 'stream:trade_events',
    kind: 'single',
    count: 1,
    templateName: 'stream:trade_events',
    namePattern: 'stream:trade_events',
    matcher: /^stream:trade_events$/,
    columns: [
      { name: 'id', type: 'string', pk: true },
      { name: 'fields', type: 'json' },
    ],
    indexes: [],
    estimatedRows: 245_000,
    dataBytes: 1.9 * GB,
    indexBytes: 0,
  },
  {
    key: 'cfg:feature_flags',
    displayName: 'cfg:feature_flags',
    kind: 'single',
    count: 1,
    templateName: 'cfg:feature_flags',
    namePattern: 'cfg:feature_flags',
    matcher: /^cfg:feature_flags$/,
    columns: [{ name: 'value', type: 'json' }],
    indexes: [],
    estimatedRows: 1,
    dataBytes: 8 * 1024,
    indexBytes: 0,
  },
  {
    key: 'leaderboard:global',
    displayName: 'leaderboard:global',
    kind: 'single',
    count: 1,
    templateName: 'leaderboard:global',
    namePattern: 'leaderboard:global',
    matcher: /^leaderboard:global$/,
    columns: [
      { name: 'rank', type: 'int' },
      { name: 'member', type: 'string', pk: true },
      { name: 'score', type: 'double' },
    ],
    indexes: [],
    estimatedRows: 10_000,
    dataBytes: 4.2 * 1024 * 1024,
    indexBytes: 0,
  },
  {
    key: 'gamelist',
    displayName: 'gamelist',
    kind: 'single',
    count: 1,
    templateName: 'gamelist',
    namePattern: 'gamelist',
    matcher: /^gamelist$/,
    columns: [
      { name: 'field', type: 'string', pk: true },
      { name: 'value', type: 'string' },
    ],
    indexes: [],
    estimatedRows: 42,
    dataBytes: 18 * 1024,
    indexBytes: 0,
  },
];

const DEMO_DISPLAY_KEYS: Record<string, I18nKey> = {
  '@biz_detail_log': 'demo.groupBizDetailLog',
  '@wallet_transactions': 'demo.groupWalletTx',
  'metric_rollup_1m_*': 'demo.groupMetricRollup',
  'audit_log_no_pk_*': 'demo.groupAuditNoPk',
  '@app_logs': 'demo.groupAppLogsMongo',
  '@user_profile': 'demo.groupRedisUserProfile',
  '@cart_items': 'demo.groupRedisCartItems',
  '@order_lock': 'demo.groupRedisOrderLock',
};

function localizeGroups(list: GroupInfo[]): GroupInfo[] {
  const t = getT();
  return list.map((g) => {
    const k = DEMO_DISPLAY_KEYS[g.key];
    return k ? { ...g, displayName: t(k) } : g;
  });
}

export function groupsFor(db: string): GroupInfo[] {
  if (db === 'app_db' || db === 'app') return localizeGroups(APP_GROUPS);
  if (db === 'reporting_db') return localizeGroups(REPORTING_GROUPS);
  if (db === 'main' || db === 'archive') return localizeGroups(SQLITE_GROUPS);
  if (db === 'shop_mongo') return localizeGroups(MONGO_GROUPS);
  if (db === 'db0' || /^db([1-9]|1[0-5])$/.test(db)) return localizeGroups(REDIS_GROUPS);
  return [];
}

export function connectionById(id: string): ConnectionInfo {
  return CONNECTIONS.find((c) => c.id === id) ?? CONNECTIONS[0];
}

export function demoRedisKeyspace(connId: string): Record<string, number> {
  if (connId === 'prod-redis-cluster') {
    const total = REDIS_GROUPS.reduce((sum, g) => sum + g.count, 0);
    return { db0: total };
  }
  return { db0: 0 };
}

// ---------- physical shard names ----------

const TODAY_UTC = Date.UTC(2026, 11, 7);
const DAY_MS = 86_400_000;

export function ymdDaysAgo(daysAgo: number): string {
  const d = new Date(TODAY_UTC - daysAgo * DAY_MS);
  return `${d.getUTCFullYear()}${String(d.getUTCMonth() + 1).padStart(2, '0')}${String(d.getUTCDate()).padStart(2, '0')}`;
}

function pad3(n: number): string {
  return String(n).padStart(3, '0');
}

const physicalCache = new Map<string, string[]>();

/**
 * A searchable subset of physical names per group. The real catalog lives in
 * the local SQLite FTS5 index; the demo generates the most recent shards only.
 */
export function physicalNames(g: GroupInfo): string[] {
  const cached = physicalCache.get(g.key);
  if (cached) return cached;
  let names: string[] = [];
  if (g.key === '@biz_detail_log') {
    for (let day = 0; day < 30; day++) {
      for (let ch = 101; ch <= 108; ch++) names.push(`biz_detail_log_${ch}_${ymdDaysAgo(day)}`);
    }
  } else if (g.key === '@wallet_transactions') {
    names = Array.from({ length: 128 }, (_, i) => `wallet_transactions_${pad3(i)}`);
  } else if (g.key === 'metric_rollup_1m_*') {
    names = Array.from({ length: 128 }, (_, i) => `metric_rollup_1m_${pad3(i)}`);
  } else if (g.key === 'audit_log_no_pk_*') {
    names = Array.from({ length: 365 }, (_, i) => `audit_log_no_pk_${ymdDaysAgo(i)}`);
  } else if (g.key === '@app_logs') {
    names = Array.from({ length: 30 }, (_, i) => `app_logs_${ymdDaysAgo(i)}`);
  } else if (g.key === '@user_profile') {
    names = Array.from({ length: 24 }, (_, i) => `user:${10080 + i}:profile`);
  } else if (g.key === '@cart_items') {
    names = Array.from({ length: 20 }, (_, i) => `cart:{${10080 + i}}:items`);
  } else if (g.key === '@order_lock') {
    names = Array.from({ length: 16 }, (_, i) => `order:lock:${9001 + i}`);
  } else {
    names = [g.templateName];
  }
  physicalCache.set(g.key, names);
  return names;
}

export interface ResolvedTable {
  group: GroupInfo;
  /** Physical table name, or null when the logical `@name` was used. */
  physical: string | null;
}

export function resolveTable(name: string, groups: GroupInfo[]): ResolvedTable | null {
  const clean = name.replace(/[`"]/g, '').trim();
  if (!clean) return null;
  const lower = clean.toLowerCase();
  if (clean.startsWith('@')) {
    const g = groups.find((x) => x.key.toLowerCase() === lower);
    return g ? { group: g, physical: null } : null;
  }
  // Exact single/template/key match first so prefix patterns never shadow a real single table.
  const exact = groups.find(
    (x) =>
      (x.kind === 'single' && x.key.toLowerCase() === lower) ||
      x.templateName.toLowerCase() === lower ||
      x.key.toLowerCase() === lower
  );
  if (exact) return { group: exact, physical: clean };
  const byPattern = groups.find((x) => x.matcher.test(clean));
  return byPattern ? { group: byPattern, physical: clean } : null;
}

/** All names the user could mean, for "did you mean" suggestions. */
export function knownTableNames(groups: GroupInfo[]): string[] {
  return groups.flatMap((g) => (g.kind === 'rule' && g.key.startsWith('@') ? [g.key, g.templateName] : [g.templateName]));
}

// ---------- routing ----------

export interface RouteResult {
  hits: number;
  total: number;
  /** Target physical tables when the set is small enough to list. */
  tables: string[];
  /** True when every routing parameter is filled in. */
  complete: boolean;
  note?: string;
}

function parseDay(v: string | undefined): number | null {
  if (!v) return null;
  const s = v.replace(/['"\s-]/g, '');
  if (!/^\d{8}$/.test(s)) return null;
  const t = Date.UTC(Number(s.slice(0, 4)), Number(s.slice(4, 6)) - 1, Number(s.slice(6, 8)));
  return Number.isNaN(t) ? null : t;
}

export function routeTargets(g: GroupInfo, params: Record<string, string>): RouteResult {
  const spec = g.route;
  if (!spec) return { hits: g.count, total: g.count, tables: [], complete: true };

  if (spec.strategy === 'mod') {
    const raw = (params[spec.params[0]] ?? '').replace(/['"]/g, '').trim();
    if (raw && spec.divisor) {
      const tokens = raw.split('|').map((t) => t.trim()).filter(Boolean);
      if (tokens.length > 0 && tokens.every((t) => /^\d+$/.test(t))) {
        const seen = new Set<string>();
        const tables: string[] = [];
        const notes: string[] = [];
        for (const tok of tokens) {
          const idx = Number(BigInt(tok) % BigInt(spec.divisor));
          const table = (spec.format ?? '').replace('%03d', pad3(idx));
          if (!seen.has(table)) {
            seen.add(table);
            tables.push(table);
          }
          if (tokens.length === 1) notes.push(`${tok} mod ${spec.divisor} = ${idx}`);
        }
        return { hits: tables.length, total: g.count, tables, complete: true, note: notes[0] };
      }
    }
    return { hits: g.count, total: g.count, tables: [], complete: false };
  }

  if (spec.strategy !== 'channel_date') {
    return { hits: g.count, total: g.count, tables: [], complete: false };
  }

  const channel = (params.channel_id ?? '').replace(/['"]/g, '').trim();
  let startRaw = params.start_date;
  let endRaw = params.end_date;
  if (!startRaw && params.created_at) {
    if (params.created_at.includes('..')) {
      [startRaw, endRaw] = params.created_at.split('..', 2);
    } else {
      startRaw = params.created_at;
      endRaw = params.created_at;
    }
  }
  const start = parseDay(startRaw);
  const end = parseDay(endRaw ?? startRaw);
  const days = start !== null && end !== null && end >= start ? Math.round((end - start) / DAY_MS) + 1 : null;
  const channels = channel ? 1 : spec.channels ?? 1;
  const hits = Math.min(g.count, channels * (days ?? spec.days ?? 1));
  const tables: string[] = [];
  if (channel && days !== null && start !== null) {
    for (let i = 0; i < Math.min(days, 400); i++) {
      const d = new Date(start + i * DAY_MS);
      const ymd = `${d.getUTCFullYear()}${String(d.getUTCMonth() + 1).padStart(2, '0')}${String(d.getUTCDate()).padStart(2, '0')}`;
      tables.push(`biz_detail_log_${channel}_${ymd}`);
    }
  }
  return { hits, total: g.count, tables, complete: Boolean(channel) && days !== null };
}

// ---------- formatting helpers ----------

export function formatCount(n: number): string {
  const loc = getLocale();
  if (loc === 'zh-CN') {
    const t = getT();
    if (n >= 1e8) return t('demo.countYi', { n: (n / 1e8).toFixed(1) });
    if (n >= 1e4) return t('demo.countWan', { n: (n / 1e4).toFixed(n >= 1e6 ? 0 : 1) });
    return n.toLocaleString('zh-CN');
  }
  if (n >= 1e9) return `${(n / 1e9).toFixed(1)}B`;
  if (n >= 1e6) return `${(n / 1e6).toFixed(1)}M`;
  if (n >= 1e4) return `${(n / 1e3).toFixed(0)}K`;
  return n.toLocaleString(loc);
}

export function formatBytes(b: number): string {
  if (b >= GB) return `${(b / GB).toFixed(1)} GB`;
  if (b >= 1024 * 1024) return `${(b / 1024 / 1024).toFixed(1)} MB`;
  return `${Math.round(b / 1024)} KB`;
}

export function isNumericType(type: string): boolean {
  return /^(tinyint|smallint|mediumint|int|integer|bigint|decimal|numeric|float|double|real)/i.test(type);
}
