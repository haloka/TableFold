/**
 * Demo query engine. It imitates what the Go executor will return (bounded
 * result pages, keyset continuation, fan-out provenance, messages, plans) so
 * the workbench can be built and reviewed before real drivers exist.
 * Nothing here talks to a database.
 */
import {
  type Statement,
  crc16Slot,
  isUnboundedWrite,
  parseShardHint,
  quoteRedisArg,
  referencedTables,
  statementKind,
  stripComments,
  tokenizeRedisArgs,
} from '../lib/sql';
import { getLocale, getT } from '../i18n/runtime.ts';
import {
  type ConnectionInfo,
  type GroupInfo,
  groupsFor,
  isNumericType,
  knownTableNames,
  resolveTable,
  routeTargets,
} from './catalog';
import type {
  ExecOutcome,
  Message,
  MessageLevel,
  PlanDiagnostic,
  PlanNode,
  PlanResult,
  RedisKeyMeta,
  ResultColumn,
  ResultCursor,
  ResultSet,
  Row,
} from '../types';

export interface ExecContext {
  conn: ConnectionInfo;
  db: string;
  /** Row guard from the toolbar; 0 means "no limit" (the demo still caps at 5,000). */
  limit: number;
  signal: AbortSignal;
  lineOf: (offset: number) => number;
}

export class Cancelled extends Error {}

let seq = 0;
const uid = (p: string) => `${p}-${Date.now().toString(36)}-${(seq++).toString(36)}`;

function clock(): string {
  const d = new Date();
  return `${d.toTimeString().slice(0, 8)}.${String(d.getMilliseconds()).padStart(3, '0')}`;
}

function message(level: MessageLevel, text: string, extra: Partial<Message> = {}): Message {
  return { id: uid('m'), time: clock(), level, text, ...extra };
}

function sleep(ms: number, signal: AbortSignal): Promise<void> {
  return new Promise((resolve, reject) => {
    if (signal.aborted) return reject(new Cancelled());
    const t = setTimeout(resolve, ms);
    signal.addEventListener(
      'abort',
      () => {
        clearTimeout(t);
        reject(new Cancelled());
      },
      { once: true }
    );
  });
}

function hash(s: string): number {
  let h = 2166136261;
  for (let i = 0; i < s.length; i++) {
    h ^= s.charCodeAt(i);
    h = Math.imul(h, 16777619);
  }
  return h >>> 0;
}

function prng(seed: number): () => number {
  let a = seed | 0;
  return () => {
    a = (a + 0x6d2b79f5) | 0;
    let t = Math.imul(a ^ (a >>> 15), 1 | a);
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

function levenshtein(a: string, b: string): number {
  const dp = Array.from({ length: b.length + 1 }, (_, i) => i);
  for (let i = 1; i <= a.length; i++) {
    let prev = dp[0];
    dp[0] = i;
    for (let j = 1; j <= b.length; j++) {
      const tmp = dp[j];
      dp[j] = Math.min(dp[j] + 1, dp[j - 1] + 1, prev + (a[i - 1] === b[j - 1] ? 0 : 1));
      prev = tmp;
    }
  }
  return dp[b.length];
}

function closest(name: string, candidates: string[]): string | undefined {
  let best: string | undefined;
  let bestD = Infinity;
  for (const c of candidates) {
    const d = levenshtein(name.toLowerCase(), c.toLowerCase());
    if (d < bestD) {
      bestD = d;
      best = c;
    }
  }
  return bestD <= Math.max(2, Math.floor(name.length / 4)) ? best : undefined;
}

const pad2 = (n: number) => String(n).padStart(2, '0');

function fmtTime(t: number): string {
  const d = new Date(t);
  return `${d.getUTCFullYear()}-${pad2(d.getUTCMonth() + 1)}-${pad2(d.getUTCDate())} ${pad2(d.getUTCHours())}:${pad2(d.getUTCMinutes())}:${pad2(d.getUTCSeconds())}`;
}

function ymdOf(t: number): string {
  const d = new Date(t);
  return `${d.getUTCFullYear()}${pad2(d.getUTCMonth() + 1)}${pad2(d.getUTCDate())}`;
}

function dayStart(v: string | undefined): number | null {
  const s = (v ?? '').replace(/['"\s-]/g, '');
  if (!/^\d{8}$/.test(s)) return null;
  return Date.UTC(Number(s.slice(0, 4)), Number(s.slice(4, 6)) - 1, Number(s.slice(6, 8)));
}

const LATEST = Date.UTC(2026, 11, 7, 9, 41, 19);
const EARLIEST = Date.UTC(2023, 0, 1, 0, 0, 0);

const CFG_KEYS = ['site.name', 'risk.max_amount', 'risk.night_review', 'payout.batch_size', 'feature.keyset_paging', 'export.max_rows'];

function pick<T>(r: () => number, xs: T[]): T {
  return xs[Math.floor(r() * xs.length)];
}

function valueFor(g: GroupInfo, col: string, type: string, r: () => number, id: number, t: number, idx: number): unknown {
  switch (col) {
    case 'id':
      return id;
    case 'channel_id':
      return 101 + Math.floor(r() * 8);
    case 'status':
      return pick(r, ['pending', 'settled', 'refunded', 'failed']);
    case 'amount':
      if (g.key === 'sqlite_orders' && idx % 5 === 1) {
        return {
          v: `${(12 + (idx % 90)).toFixed(2)}${getT()('demo.driftCurrencySuffix')}`,
          k: 'string',
          raw: 'TEXT',
          m: { drift: 'TEXT≠INT', storageClass: 'TEXT', affinity: 'INTEGER' },
        };
      }
      return Math.round(r() * 200000) / 100;
    case 'balance_after':
      return Math.round(r() * 5_000_000) / 100;
    case 'gmv':
      return Math.round(r() * 90_000_000) / 100;
    case 'created_at':
    case 'sampled_at':
      return fmtTime(t);
    case 'updated_at':
      return r() < 0.3 ? null : fmtTime(t + Math.floor(r() * 3600) * 1000);
    case 'created_by':
      return pick(r, ['ops_li', 'sys', 'ops_wang', null]);
    case 'credit_flag':
      return r() < 0.2 ? 1 : 0;
    case 'note': {
      const t = getT();
      return pick(r, [t('demo.driftNote1'), t('demo.driftNote2'), t('demo.driftNote3'), null, null, t('demo.driftNote4')]);
    }
    case 'user_id':
      return 1_000_000 + Math.floor(r() * 8_999_999);
    case 'tx_type':
      return pick(r, ['deposit', 'withdraw', 'transfer', 'refund']);
    case 'bucket_key':
      return `B${ymdOf(t)}${String(idx % 1440).padStart(4, '0')}`;
    case 'result':
      return Array.from({ length: 4 }, () => Math.floor(r() * 10)).join(',');
    case 'actor':
      return pick(r, ['ops_li', 'ops_wang', 'sys', 'auditor']);
    case 'action':
      return pick(r, ['login', 'export', 'update_cfg', 'kill_query']);
    case 'cfg_key':
      return CFG_KEYS[idx % CFG_KEYS.length] + (idx >= CFG_KEYS.length ? `.${idx}` : '');
    case 'cfg_value':
      return r() < 0.1 ? null : pick(r, ['true', 'false', '200', '50000', 'TableFold']);
    case 'stat_date':
      return fmtTime(t).slice(0, 10);
    case 'orders':
      return Math.floor(r() * 20000);
    default:
      if (isNumericType(type)) return Math.floor(r() * 1000);
      return `${g.templateName}_${idx}`;
  }
}

function shardFor(g: GroupInfo, row: Row, t: number): string {
  if (g.key === '@biz_detail_log') return `biz_detail_log_${row.channel_id}_${ymdOf(t)}`;
  if (g.key === '@wallet_transactions') return `wallet_transactions_${String(Number(row.user_id) % 128).padStart(3, '0')}`;
  return g.templateName;
}

function genPage(g: GroupInfo, cur: ResultCursor, count: number): { rows: Row[]; cursor: ResultCursor; exhausted: boolean } {
  const r = prng(cur.seed + cur.produced * 7919);
  let id = cur.lastId;
  let t = cur.lastTime;
  const rows: Row[] = [];
  let exhausted = false;
  for (let i = 0; i < count; i++) {
    if (cur.produced + rows.length >= cur.available) {
      exhausted = true;
      break;
    }
    const step = 1 + Math.floor(r() * 7);
    const dt = (30 + Math.floor(r() * 2400)) * 1000;
    id = cur.desc ? id - step : id + step;
    t = cur.desc ? t - dt : t + dt;
    if (id < 1 || (cur.minTime !== undefined && t < cur.minTime)) {
      exhausted = true;
      break;
    }
    const row: Row = {};
    for (const c of g.columns) {
      row[c.name] = c.name in cur.forced ? cur.forced[c.name] : valueFor(g, c.name, c.type, r, id, t, cur.produced + i);
    }
    if (cur.shards.length > 0) row._shard_table = shardFor(g, row, t);
    rows.push(row);
  }
  return {
    rows,
    exhausted,
    cursor: { ...cur, produced: cur.produced + rows.length, lastId: id, lastTime: t },
  };
}

// ---------- statement parsing helpers ----------

interface SelectItem {
  kind: 'star' | 'column' | 'aggregate' | 'expr';
  text: string;
  name: string;
}

function splitTopLevel(s: string, sep: string): string[] {
  const out: string[] = [];
  let depth = 0;
  let cur = '';
  let quote = '';
  for (const ch of s) {
    if (quote) {
      cur += ch;
      if (ch === quote) quote = '';
      continue;
    }
    if (ch === "'" || ch === '"' || ch === '`') quote = ch;
    if (ch === '(') depth++;
    if (ch === ')') depth--;
    if (ch === sep && depth === 0) {
      out.push(cur);
      cur = '';
    } else {
      cur += ch;
    }
  }
  if (cur.trim()) out.push(cur);
  return out.map((x) => x.trim()).filter(Boolean);
}

function selectItems(code: string): SelectItem[] | null {
  const m = /^\s*SELECT\s+(?:DISTINCT\s+)?([\s\S]*?)(?:\s+FROM\s[\s\S]*)?;?\s*$/i.exec(code);
  if (!m) return null;
  return splitTopLevel(m[1], ',').map((text) => {
    const alias = /\s+AS\s+[`"]?(\w+)[`"]?$/i.exec(text);
    const expr = alias ? text.slice(0, alias.index).trim() : text;
    const name = alias ? alias[1] : expr.replace(/[`"]/g, '');
    if (expr === '*' || /\.\*$/.test(expr)) return { kind: 'star', text: expr, name: '*' };
    if (/^[`"]?[A-Za-z_]\w*[`"]?(\.[`"]?[A-Za-z_]\w*[`"]?)?$/.test(expr)) {
      const col = expr.replace(/[`"]/g, '');
      return { kind: 'column', text: expr, name: alias ? alias[1] : col.slice(col.lastIndexOf('.') + 1) };
    }
    if (/^(COUNT|SUM|AVG|MIN|MAX)\s*\(/i.test(expr)) return { kind: 'aggregate', text: expr, name };
    return { kind: 'expr', text: expr, name };
  });
}

interface Filters {
  equals: Record<string, unknown>;
  columns: string[];
}

function whereFilters(code: string): Filters {
  const m = /\bWHERE\b([\s\S]*?)(?:\bORDER\s+BY\b|\bGROUP\s+BY\b|\bLIMIT\b|;|$)/i.exec(code);
  const out: Filters = { equals: {}, columns: [] };
  if (!m) return out;
  for (const cond of m[1].split(/\bAND\b/i)) {
    const c = /^\s*\(?\s*[`"]?(?:\w+\.)?(\w+)[`"]?\s*(=|>=|<=|<>|!=|>|<|\bIS\b|\bIN\b|\bLIKE\b|\bBETWEEN\b)\s*(.*?)\)?\s*$/i.exec(cond);
    if (!c) continue;
    const col = c[1];
    if (!out.columns.includes(col)) out.columns.push(col);
    if (c[2] === '=') {
      const v = c[3].trim();
      if (/^'.*'$/.test(v)) out.equals[col] = v.slice(1, -1).replace(/''/g, "'");
      else if (/^-?\d+(\.\d+)?$/.test(v)) out.equals[col] = Number(v);
    } else if (/^IS$/i.test(c[2]) && /^NULL$/i.test(c[3].trim())) {
      out.equals[col] = null;
    }
  }
  return out;
}

function orderBy(code: string): { column: string; desc: boolean } | null {
  const m = /\bORDER\s+BY\s+[`"]?(?:\w+\.)?(\w+)[`"]?\s*(ASC|DESC)?/i.exec(code);
  return m ? { column: m[1], desc: (m[2] ?? '').toUpperCase() === 'DESC' } : null;
}

function limitOf(code: string): number | null {
  const m = /\bLIMIT\s+(\d+)(?:\s*,\s*(\d+))?/i.exec(code);
  if (!m) return null;
  return Number(m[2] ?? m[1]);
}

function scaleOf(type: string): number | undefined {
  const m = /^(?:decimal|numeric)\(\d+,\s*(\d+)\)/i.exec(type);
  return m ? Number(m[1]) : undefined;
}

function toColumn(name: string, type: string, pk = false): ResultColumn {
  return { name, type, numeric: isNumericType(type), pk, scale: scaleOf(type) };
}

function indexedLeading(g: GroupInfo): string[] {
  return g.indexes.map((i) => i.columns[0]);
}

function dbError(ctx: ExecContext, kind: 'table' | 'column', name: string): string {
  if (ctx.conn.dialect === 'postgres') {
    return kind === 'table'
      ? `ERROR 42P01: relation "${name}" does not exist`
      : `ERROR 42703: column "${name}" does not exist`;
  }
  return kind === 'table'
    ? `Error 1146 (42S02): Table '${ctx.db}.${name}' doesn't exist`
    : `Error 1054 (42S22): Unknown column '${name}' in 'field list'`;
}

function lineRange(stmt: Statement, ctx: Pick<ExecContext, 'lineOf'>): string {
  const t = getT();
  const a = ctx.lineOf(stmt.from);
  const b = ctx.lineOf(Math.max(stmt.from, stmt.to - 1));
  return a === b ? t('demo.lineSingle', { line: a }) : t('demo.lineRange', { from: a, to: b });
}

function lineOfToken(stmt: Statement, token: string, ctx: ExecContext): number {
  const i = stmt.text.indexOf(token);
  return ctx.lineOf(stmt.from + Math.max(0, i));
}

// ---------- execution ----------

interface StatementOutcome {
  resultSet?: ResultSet;
  messages: Message[];
  ms: number;
  rows: number;
  stop?: boolean;
  plan?: PlanResult;
}

function runMongoDemo(stmt: Statement, ctx: ExecContext, resultIndex: number): StatementOutcome {
  const code = stmt.text.trim();
  const where = lineRange(stmt, ctx);
  const collMatch = /db\.(?:getCollection\(\s*['"]([^'"]+)['"]\s*\)|([A-Za-z_]\w*))\s*\./.exec(code);
  const coll = collMatch?.[1] || collMatch?.[2] || 'orders';

  const t = getT();
  const isWrite = /\.(insertOne|insertMany|updateOne|updateMany|replaceOne|deleteOne|deleteMany|drop|createIndex|dropIndex|bulkWrite)\s*\(/i.test(code) || /\$out|\$merge/.test(code);
  if (isWrite) {
    if (ctx.conn.readOnly) {
      return {
        messages: [message('error', t('demo.mongoReadOnlyErr', { idx: stmt.index + 1, where }), { line: ctx.lineOf(stmt.from), rejected: true, code: 'ERR_READ_ONLY' })],
        ms: 1,
        rows: 0,
        stop: true,
      };
    }
    if (ctx.conn.env === 'PROD' && /\.(updateMany|deleteMany)\s*\(\s*\{\s*\}/i.test(code)) {
      return {
        messages: [message('error', t('demo.mongoProdEmptyFilterErr', { idx: stmt.index + 1, where }), { line: ctx.lineOf(stmt.from), rejected: true, code: 'ERR_PROD_EMPTY_FILTER' })],
        ms: 1,
        rows: 0,
        stop: true,
      };
    }
    return {
      messages: [message('ok', t('demo.mongoWriteOk', { idx: stmt.index + 1, where }))],
      ms: 14,
      rows: 0,
    };
  }

  const lim = Math.min(limitOf(code) ?? (ctx.limit > 0 ? ctx.limit : 20), 20);
  const rows: Row[] = [];
  const docsEjson: string[] = [];
  for (let i = 0; i < lim; i++) {
    const oid = `675401a0b1c2d3e4f5000${String(i + 1).padStart(3, '0')}`;
    const uidNum = (BigInt('9007199254740993') + BigInt(i)).toString();
    const status = i % 3 === 0 ? 'PAID' : i % 3 === 1 ? 'PENDING' : 'REFUNDED';
    const amount = `${(128.5 + i * 17.25).toFixed(2)}`;
    const hasVip = i % 2 === 0;
    const isNullDiscount = i % 3 === 0;
    const isMissingDiscount = i % 3 === 1;
    const createdIso = `2026-12-0${(i % 7) + 1}T09:${pad2(10 + i)}:00Z`;
    const itemCount = (i % 3) + 1;
    const itemsArr = Array.from({ length: itemCount }, (_, k) => ({ sku: `SKU-${100 + k}`, qty: { $numberInt: String(k + 1) } }));

    const doc: Record<string, unknown> = {
      _id: { $oid: oid },
      userId: { $numberLong: uidNum },
      status,
      amount: { $numberDecimal: amount },
      ...(hasVip ? { vipTier: i % 4 === 0 ? 'BLACK_VIP' : 'GOLD' } : {}),
      ...(isNullDiscount ? { discountCode: null } : isMissingDiscount ? {} : { discountCode: `SAVE${10 + i}` }),
      items: itemsArr,
      createdAt: { $date: { $numberLong: String(Date.parse(createdIso)) } },
    };
    docsEjson.push(JSON.stringify(doc));

    rows.push({
      _id: oid,
      userId: { v: uidNum, k: 'int64', raw: `NumberLong("${uidNum}")` },
      status,
      amount: { v: amount, k: 'decimal128', raw: `NumberDecimal("${amount}")` },
      vipTier: hasVip
        ? i % 4 === 0
          ? 'BLACK_VIP'
          : 'GOLD'
        : { v: null, k: 'missing', raw: 'missing' },
      discountCode: isNullDiscount
        ? { v: null, k: 'null', raw: 'null' }
        : isMissingDiscount
          ? { v: null, k: 'missing', raw: 'missing' }
          : `SAVE${10 + i}`,
      items: { v: `[ ${itemCount} ]`, k: 'array', raw: `Array(${itemCount})` },
      createdAt: createdIso,
    });
  }

  const columns: ResultColumn[] = [
    { name: '_id', type: 'ObjectId', numeric: false, pk: true },
    { name: 'userId', type: 'Int64', numeric: true, rawNumeric: true },
    { name: 'status', type: 'String', numeric: false },
    { name: 'amount', type: 'Decimal128', numeric: true, rawNumeric: true },
    { name: 'vipTier', type: 'String', numeric: false },
    { name: 'discountCode', type: 'String', numeric: false },
    { name: 'items', type: 'Array', numeric: false, kind: 'array' },
    { name: 'createdAt', type: 'Date', numeric: false },
  ];

  const mongoOp = /\.aggregate\s*\(/.test(code)
    ? 'aggregate'
    : /\.findOne\s*\(/.test(code)
      ? 'findOne'
      : /\.find\s*\(/.test(code)
        ? 'find'
        : 'other';
  const findProjMatch = /\.find(?:One)?\s*\([^,)]*,\s*\{/.test(code) || /\.project(?:ion)?\s*\(\s*\{/.test(code);

  return {
    resultSet: {
      id: uid('rs'),
      title: t('demo.resultTitle', { n: resultIndex + 1 }),
      stmtIndex: stmt.index,
      stmtLine: ctx.lineOf(stmt.from),
      columns,
      rows,
      docsEjson,
      hasMore: false,
      editable: false,
      primaryKeys: mongoOp === 'find' || mongoOp === 'findOne' ? ['_id'] : [],
      uniqueKeys: [],
      sourceTable: coll,
      sourceDb: ctx.db,
      mongoOp,
      mongoHasProjection: findProjMatch,
      baseSql: stmt.text,
      durationMs: 14,
    },
    messages: [message('ok', t('demo.mongoDocsOk', { idx: stmt.index + 1, where, count: rows.length, coll }))],
    ms: 14,
    rows: rows.length,
  };
}

export function inferDemoRedisType(k: string): string {
  if (k.includes(':profile') || k.includes('redisson') || k.toLowerCase().includes('gamelist')) return 'hash';
  if (k.includes('cart:') || k.includes('leaderboard')) return 'zset';
  if (k.startsWith('stream:')) return 'stream';
  if (k.includes('queue:') || k.includes('list:')) return 'list';
  if (k.includes('tags:') || k.startsWith('set:')) return 'set';
  return 'string';
}

export function demoNativeCommandForKey(keyName: string, limit = 200): string {
  const pageSize = limit > 0 ? Math.min(limit, 5000) : 200;
  const arg = quoteRedisArg(keyName);
  const tpe = inferDemoRedisType(keyName);
  if (tpe === 'hash') return `HSCAN ${arg} 0 COUNT ${pageSize}`;
  if (tpe === 'zset') return `ZRANGE ${arg} 0 ${pageSize - 1} WITHSCORES`;
  if (tpe === 'stream') return `XRANGE ${arg} - + COUNT ${pageSize}`;
  if (tpe === 'list') return `LRANGE ${arg} 0 ${pageSize - 1}`;
  if (tpe === 'set') return `SSCAN ${arg} 0 COUNT ${pageSize}`;
  return `GET ${arg}`;
}

function runRedisDemo(stmt: Statement, ctx: ExecContext, resultIndex: number): StatementOutcome {
  const t = getT();
  const args = tokenizeRedisArgs(stmt.text);
  const cmd = (args[0] ?? '').toUpperCase();
  const where = lineRange(stmt, ctx);
  if (!cmd) {
    return { messages: [], ms: 1, rows: 0 };
  }
  if (ctx.conn.readOnly && statementKind(stmt.text, 'redis') !== 'query') {
    return {
      messages: [message('error', t('demo.redisReadOnlyErr', { idx: stmt.index + 1, where }), { line: ctx.lineOf(stmt.from), rejected: true })],
      ms: 2,
      rows: 0,
      stop: true,
    };
  }
  if (ctx.conn.env === 'PROD' && ['KEYS', 'FLUSHDB', 'FLUSHALL', 'SWAPDB', 'SUBSCRIBE', 'PSUBSCRIBE', 'SSUBSCRIBE', 'MONITOR'].includes(cmd)) {
    return {
      messages: [message('error', t('demo.redisProdBlockedErr', { idx: stmt.index + 1, where, cmd }), { line: ctx.lineOf(stmt.from), rejected: true })],
      ms: 2,
      rows: 0,
      stop: true,
    };
  }

  let columns: ResultColumn[] = [toColumn('key', 'string'), toColumn('value', 'string')];
  let rows: Row[] = [];
  const sourceTable = args[1] ?? '';
  let primaryKeys: string[] = [];
  let redisKey: RedisKeyMeta | undefined;

  if (sourceTable) {
    const actualType = inferDemoRedisType(sourceTable);
    const mismatch =
      (cmd === 'GET' && actualType !== 'string') ||
      (['HGET', 'HGETALL', 'HSCAN'].includes(cmd) && actualType !== 'hash') ||
      (cmd === 'LRANGE' && actualType !== 'list') ||
      (['SSCAN', 'SMEMBERS'].includes(cmd) && actualType !== 'set') ||
      (['ZRANGE', 'ZREVRANGE', 'ZSCAN'].includes(cmd) && actualType !== 'zset') ||
      (['XRANGE', 'XREVRANGE'].includes(cmd) && actualType !== 'stream');
    if (mismatch) {
      return {
        messages: [
          message(
            'error',
            'WRONGTYPE Operation against a key holding the wrong kind of value',
            {
              line: ctx.lineOf(stmt.from),
              code: `WRONGTYPE:${actualType}`,
              suggestion: demoNativeCommandForKey(sourceTable, ctx.limit || 200),
            }
          ),
        ],
        ms: 2,
        rows: 0,
        stop: true,
      };
    }
  }

  const effCmd = cmd === 'VIEW' ? (() => {
    const tpe = inferDemoRedisType(sourceTable);
    if (tpe === 'hash') return 'HSCAN';
    if (tpe === 'zset') return 'ZRANGE';
    if (tpe === 'stream') return 'XRANGE';
    if (tpe === 'list') return 'LRANGE';
    if (tpe === 'set') return 'SSCAN';
    return 'GET';
  })() : cmd;

  if (effCmd === 'SCAN') {
    const matchIdx = args.findIndex((a) => a.toUpperCase() === 'MATCH');
    const pat = matchIdx >= 0 && args[matchIdx + 1] ? args[matchIdx + 1] : '*';
    const sampleKeys = [
      'user:10086:profile',
      'user:10087:profile',
      'cart:{10086}:items',
      'cart:{10087}:items',
      'order:lock:9001',
      'stream:trade_events',
      'cfg:feature_flags',
      'leaderboard:global',
      'gamelist',
    ].filter((k) => {
      if (pat === '*') return true;
      const re = new RegExp('^' + pat.replace(/[.+^${}()|[\]\\]/g, '\\$&').replace(/\*/g, '.*').replace(/\?/g, '.') + '$');
      return re.test(k);
    });
    columns = [
      toColumn('key', 'string', true),
      toColumn('type', 'string'),
      toColumn('pttl_ms', 'bigint'),
      toColumn('slot', 'int'),
    ];
    primaryKeys = ['key'];
    rows = sampleKeys.map((k) => ({
      key: k,
      type: inferDemoRedisType(k),
      pttl_ms: k.startsWith('order:lock:') ? 28400 : k.includes(':profile') ? 83640000 : -1,
      slot: crc16Slot(k),
    }));
  } else if (effCmd === 'GET') {
    const strVal = sourceTable.startsWith('order:lock:')
      ? JSON.stringify({ holder: 'worker-ap-03', orderId: 9001, leaseMs: 30000, acquiredAt: '2026-12-10T03:14:00Z' })
      : JSON.stringify({ checkoutV2: true, maxCartItems: 100, darkLaunchRegions: ['ap-east-1', 'eu-central-1'], rateLimitRps: 2500 });
    const pttlMs = sourceTable.startsWith('order:lock:') ? 28400 : -1;
    columns = [toColumn('key', 'string', true), toColumn('value', 'string'), toColumn('pttl_ms', 'bigint'), toColumn('bytes', 'int')];
    primaryKeys = ['key'];
    rows = [{ key: sourceTable || 'cfg:feature_flags', value: strVal, pttl_ms: pttlMs, bytes: strVal.length }];
    redisKey = {
      key: sourceTable || 'cfg:feature_flags',
      type: 'string',
      pttlMs,
      encoding: 'embstr',
      length: strVal.length,
      memoryBytes: strVal.length + 72,
      slot: crc16Slot(sourceTable || 'cfg:feature_flags'),
    };
  } else if (effCmd === 'HGETALL' || effCmd === 'HSCAN') {
    columns = [toColumn('field', 'string', true), toColumn('value', 'string'), toColumn('bytes', 'int')];
    primaryKeys = ['field'];
    rows = [
      { field: 'uid', value: '10086', bytes: 5 },
      { field: 'tier', value: 'gold', bytes: 4 },
      { field: 'nickname', value: 'Alice Chen', bytes: 10 },
      { field: 'locale', value: 'en-US', bytes: 5 },
      { field: 'preferences', value: '{"notify":true,"currency":"USD"}', bytes: 32 },
      { field: 'updated_at', value: '2026-12-10T03:15:00Z', bytes: 20 },
    ];
    redisKey = {
      key: sourceTable || 'user:10086:profile',
      type: 'hash',
      pttlMs: 83640000,
      encoding: 'listpack',
      length: rows.length,
      memoryBytes: 428,
      slot: crc16Slot(sourceTable || 'user:10086:profile'),
    };
  } else if (effCmd === 'LRANGE') {
    columns = [toColumn('index', 'int', true), toColumn('value', 'string'), toColumn('bytes', 'int')];
    primaryKeys = ['index'];
    rows = [
      { index: 0, value: 'item:alpha', bytes: 10 },
      { index: 1, value: 'item:beta', bytes: 9 },
    ];
    redisKey = {
      key: sourceTable || 'queue:events',
      type: 'list',
      pttlMs: -1,
      encoding: 'listpack',
      length: rows.length,
      memoryBytes: 184,
      slot: crc16Slot(sourceTable || 'queue:events'),
    };
  } else if (effCmd === 'SSCAN' || effCmd === 'SMEMBERS') {
    columns = [toColumn('member', 'string', true), toColumn('bytes', 'int')];
    primaryKeys = ['member'];
    rows = [
      { member: 'tag:vip', bytes: 7 },
      { member: 'tag:promo', bytes: 9 },
    ];
    redisKey = {
      key: sourceTable || 'tags:active',
      type: 'set',
      pttlMs: -1,
      encoding: 'listpack',
      length: rows.length,
      memoryBytes: 140,
      slot: crc16Slot(sourceTable || 'tags:active'),
    };
  } else if (effCmd === 'ZRANGE' || effCmd === 'ZREVRANGE' || effCmd === 'ZSCAN') {
    columns = [toColumn('rank', 'int'), toColumn('member', 'string', true), toColumn('score', 'double')];
    primaryKeys = ['member'];
    rows = [
      { rank: 0, member: 'sku:8801', score: 2 },
      { rank: 1, member: 'sku:4412', score: 1 },
      { rank: 2, member: 'sku:1029', score: 5 },
    ];
    redisKey = {
      key: sourceTable || 'cart:{10086}:items',
      type: 'zset',
      pttlMs: -1,
      encoding: 'skiplist',
      length: rows.length,
      memoryBytes: 312,
      slot: crc16Slot(sourceTable || 'cart:{10086}:items'),
    };
  } else if (effCmd === 'XRANGE' || effCmd === 'XREVRANGE') {
    columns = [toColumn('id', 'string', true), toColumn('fields', 'json')];
    primaryKeys = ['id'];
    rows = [
      { id: '1765088100001-0', fields: '{"orderId":9001,"symbol":"BTC-USDT","side":"BUY","qty":"0.25"}' },
      { id: '1765088100120-0', fields: '{"orderId":9002,"symbol":"ETH-USDT","side":"SELL","qty":"1.50"}' },
    ];
    redisKey = {
      key: sourceTable || 'stream:trade_events',
      type: 'stream',
      pttlMs: -1,
      encoding: 'stream',
      length: 245000,
      memoryBytes: 1900 * 1024 * 1024,
      slot: crc16Slot(sourceTable || 'stream:trade_events'),
    };
  } else if (effCmd === 'JSON.GET') {
    columns = [toColumn('path', 'string'), toColumn('value', 'json')];
    rows = [{ path: args[2] ?? '$', value: '{"checkoutV2":true,"maxCartItems":100,"region":"ap-east"}' }];
    redisKey = {
      key: sourceTable || 'cfg:feature_flags',
      type: 'ReJSON-RL',
      pttlMs: -1,
      encoding: 'ReJSON-RL',
      length: 62,
      memoryBytes: 168,
      slot: crc16Slot(sourceTable || 'cfg:feature_flags'),
    };
  } else if (cmd === 'TYPE') {
    columns = [toColumn('key', 'string'), toColumn('type', 'string')];
    rows = [{ key: args[1] ?? '', type: inferDemoRedisType(sourceTable) }];
  } else if (cmd === 'TTL' || cmd === 'PTTL') {
    columns = [toColumn('key', 'string'), toColumn(cmd.toLowerCase(), 'bigint')];
    rows = [{ key: args[1] ?? '', [cmd.toLowerCase()]: sourceTable.startsWith('order:lock:') ? (cmd === 'PTTL' ? 28400 : 28) : -1 }];
  } else if (cmd === 'INFO') {
    columns = [toColumn('section', 'string'), toColumn('metric', 'string'), toColumn('value', 'string')];
    rows = [
      { section: 'Server', metric: 'redis_version', value: '7.4.1' },
      { section: 'Memory', metric: 'used_memory_human', value: '4.12G' },
      { section: 'Memory', metric: 'mem_fragmentation_ratio', value: '1.14' },
      { section: 'Cluster', metric: 'cluster_enabled', value: '1' },
    ];
  } else {
    rows = [{ key: args[1] ?? cmd, value: 'OK' }];
  }

  return {
    resultSet: {
      id: uid('rs'),
      title: sourceTable ? `${sourceTable}` : `${t('demo.resultTitle', { n: resultIndex + 1 })} · ${cmd}`,
      stmtIndex: stmt.index,
      stmtLine: ctx.lineOf(stmt.from),
      columns,
      rows,
      hasMore: false,
      editable: !ctx.conn.readOnly && ['HGETALL', 'HSCAN', 'GET', 'LRANGE', 'SSCAN', 'SMEMBERS', 'ZRANGE', 'ZREVRANGE', 'ZSCAN', 'JSON.GET'].includes(effCmd),
      primaryKeys,
      uniqueKeys: [],
      durationMs: 4,
      sourceTable,
      baseSql: stmt.text,
      redisKey,
    },
    messages: [message('ok', t('demo.redisOkMsg', { idx: stmt.index + 1, where, cmd, count: rows.length }))],
    ms: 4,
    rows: rows.length,
  };
}

function runQuery(stmt: Statement, ctx: ExecContext, resultIndex: number): StatementOutcome {
  if (ctx.conn.dialect === 'mongodb') {
    return runMongoDemo(stmt, ctx, resultIndex);
  }
  if (ctx.conn.dialect === 'redis') {
    return runRedisDemo(stmt, ctx, resultIndex);
  }
  const t = getT();
  const loc = getLocale();
  const groups = groupsFor(ctx.db);
  const code = stripComments(stmt.text);
  const head = code.trim().split(/\s+/)[0].toUpperCase();
  const where = lineRange(stmt, ctx);

  if (head === 'SHOW' || head === 'EXPLAIN') {
    return {
      messages: [message('info', t('demo.descDemoInfo', { idx: stmt.index + 1, where }))],
      ms: 5,
      rows: 0,
    };
  }

  const tables = referencedTables(stmt.text);

  if (head === 'DESC' || head === 'DESCRIBE') {
    const res = tables[0] ? resolveTable(tables[0], groups) : null;
    if (!res) {
      const name = tables[0] ?? '?';
      return {
        messages: [message('error', dbError(ctx, 'table', name), { line: lineOfToken(stmt, name, ctx), suggestion: closest(name, knownTableNames(groups)) })],
        ms: 4,
        rows: 0,
        stop: true,
      };
    }
    const unique = new Set(res.group.indexes.filter((i) => i.unique && i.name !== 'PRIMARY').map((i) => i.columns[0]));
    const rows: Row[] = res.group.columns.map((c) => ({
      Field: c.name,
      Type: c.type,
      Null: c.nullable ? 'YES' : 'NO',
      Key: c.pk ? 'PRI' : unique.has(c.name) ? 'UNI' : indexedLeading(res.group).includes(c.name) ? 'MUL' : '',
      Default: null,
    }));
    return {
      resultSet: {
        id: uid('rs'),
        title: t('demo.resultTitle', { n: resultIndex + 1 }),
        stmtIndex: stmt.index,
        stmtLine: ctx.lineOf(stmt.from),
        columns: ['Field', 'Type', 'Null', 'Key', 'Default'].map((n) => toColumn(n, 'varchar')),
        rows,
        hasMore: false,
        editable: false,
        primaryKeys: [],
        uniqueKeys: [],
        durationMs: 6,
        sourceTable: res.physical ?? res.group.templateName,
        baseSql: stmt.text,
      },
      messages: [message('ok', t('demo.descResultOk', { idx: stmt.index + 1, where, count: rows.length, template: res.group.templateName }))],
      ms: 6,
      rows: rows.length,
    };
  }

  const items = selectItems(code);
  if (!items || items.length === 0) {
    return { messages: [message('info', t('demo.unsupportedStmtInfo', { idx: stmt.index + 1, where }))], ms: 3, rows: 0 };
  }

  // SELECT without FROM: evaluate literals.
  if (tables.length === 0) {
    const row: Row = {};
    for (const it of items) {
      const e = it.text.trim();
      if (/^-?\d+(\.\d+)?$/.test(e)) row[it.name] = Number(e);
      else if (/^'.*'$/.test(e)) row[it.name] = e.slice(1, -1);
      else if (/^(NOW|CURRENT_TIMESTAMP)(\(\))?$/i.test(e)) row[it.name] = fmtTime(Date.now());
      else if (/^VERSION\(\)$/i.test(e)) row[it.name] = ctx.conn.serverVersion;
      else row[it.name] = null;
    }
    return {
      resultSet: {
        id: uid('rs'),
        title: t('demo.resultTitle', { n: resultIndex + 1 }),
        stmtIndex: stmt.index,
        stmtLine: ctx.lineOf(stmt.from),
        columns: items.map((it) => toColumn(it.name, typeof row[it.name] === 'number' ? 'int' : 'varchar')),
        rows: [row],
        hasMore: false,
        editable: false,
        primaryKeys: [],
        uniqueKeys: [],
        baseSql: stmt.text,
        durationMs: 2,
      },
      messages: [message('ok', t('demo.countResultOk', { idx: stmt.index + 1, where }))],
      ms: 2,
      rows: 1,
    };
  }

  const res = resolveTable(tables[0], groups);
  if (!res) {
    const name = tables[0];
    return {
      messages: [message('error', dbError(ctx, 'table', name), { line: lineOfToken(stmt, name, ctx), suggestion: closest(name, knownTableNames(groups)) })],
      ms: 3,
      rows: 0,
      stop: true,
    };
  }
  const g = res.group;
  const colByName = new Map(g.columns.map((c) => [c.name, c]));

  for (const it of items) {
    if (it.kind === 'column' && !colByName.has(it.text.replace(/[`"]/g, '').replace(/^\w+\./, ''))) {
      const bad = it.text.replace(/[`"]/g, '');
      return {
        messages: [message('error', dbError(ctx, 'column', bad), { line: lineOfToken(stmt, it.text, ctx), suggestion: closest(bad, g.columns.map((c) => c.name)) })],
        ms: 3,
        rows: 0,
        stop: true,
      };
    }
  }

  const messages: Message[] = [];
  const hint = parseShardHint(stmt.text);
  const route = res.physical ? null : routeTargets(g, hint?.params ?? {});
  const fanout = route ? route.hits : 1;
  if (route && g.route && !route.complete) {
    messages.push(
      message(
        'warn',
        t('demo.missingParamsWarn', {
          idx: stmt.index + 1,
          key: g.key.slice(1),
          params: g.route.params.join(', '),
          fanout: fanout.toLocaleString(loc),
        }),
        {
          line: ctx.lineOf(stmt.from),
        }
      )
    );
  }

  const filters = whereFilters(code);
  const forced: Record<string, unknown> = { ...filters.equals };
  if (hint?.params.channel_id && /^\d+$/.test(hint.params.channel_id) && colByName.has('channel_id')) forced.channel_id = Number(hint.params.channel_id);
  if (hint?.params.user_id && /^\d+$/.test(hint.params.user_id) && colByName.has('user_id')) forced.user_id = Number(hint.params.user_id);

  const perShard = g.estimatedRows / g.count;
  const selectivity = Object.keys(filters.equals).length > 0 ? 0.15 : 1;
  const available = Math.max(1, Math.round((res.physical ? perShard : perShard * fanout) * selectivity));

  // Aggregate-only select: one row.
  if (items.every((it) => it.kind === 'aggregate' || it.kind === 'expr')) {
    const r = prng(hash(stmt.text));
    const row: Row = {};
    for (const it of items) {
      row[it.name] = /^COUNT/i.test(it.text) ? available : Math.round(r() * 1_000_000) / 100;
    }
    const ms = 40 + Math.round(fanout * 0.8);
    return {
      resultSet: {
        id: uid('rs'),
        title: t('demo.resultTitle', { n: resultIndex + 1 }),
        stmtIndex: stmt.index,
        stmtLine: ctx.lineOf(stmt.from),
        columns: items.map((it) => toColumn(it.name, 'bigint')),
        rows: [row],
        hasMore: false,
        editable: false,
        primaryKeys: [],
        uniqueKeys: [],
        baseSql: stmt.text,
        durationMs: ms,
        shardsHit: fanout,
      },
      messages: [
        ...messages,
        message(
          'ok',
          t('demo.aggResultOk', {
            idx: stmt.index + 1,
            where,
            ms,
            suffix: fanout > 1 ? t('demo.aggShardsSuffix', { fanout: fanout.toLocaleString(loc) }) : '',
          })
        ),
      ],
      ms,
      rows: 1,
    };
  }

  const selected: ResultColumn[] = [];
  for (const it of items) {
    if (it.kind === 'star') g.columns.forEach((c) => selected.push(toColumn(c.name, c.type, c.pk)));
    else if (it.kind === 'column') {
      const c = colByName.get(it.text.replace(/[`"]/g, '').replace(/^\w+\./, ''))!;
      selected.push({ ...toColumn(c.name, c.type, c.pk), name: it.name });
    } else selected.push(toColumn(it.name, 'varchar'));
  }
  const shards = res.physical ? [] : route?.tables.length ? route.tables : [g.templateName];
  const columns: ResultColumn[] = shards.length > 0 ? [{ name: '_shard_table', type: 'varchar', numeric: false, provenance: true }, ...selected] : selected;

  const ord = orderBy(code);
  const desc = ord ? ord.desc : false;
  const stmtLimit = limitOf(code);
  const guard = ctx.limit > 0 ? ctx.limit : 5000;
  const page = Math.min(stmtLimit ?? guard, guard);
  const endDay = dayStart(hint?.params.end_date);
  const startDay = dayStart(hint?.params.start_date);
  const cursor: ResultCursor = {
    groupKey: g.key,
    physical: res.physical,
    seed: hash(stmt.text + ctx.conn.id),
    produced: 0,
    lastId: desc ? 10087 : 1000,
    lastTime: desc ? Math.min(LATEST, endDay !== null ? endDay + 86_399_000 : LATEST) : startDay ?? EARLIEST,
    forced,
    shards,
    pageSize: page,
    desc,
    minTime: desc && startDay !== null ? startDay : undefined,
    available,
  };
  const { rows: fullRows, cursor: next, exhausted } = genPage(g, cursor, page);
  const rows = fullRows.map((row) => {
    const out: Row = {};
    for (const c of columns) {
      const src = items.find((it) => it.name === c.name && it.kind === 'column');
      const key = src ? src.text.replace(/[`"]/g, '').replace(/^\w+\./, '') : c.name;
      out[c.name] = key in row ? row[key] : null;
    }
    return out;
  });

  const pks = g.columns.filter((c) => c.pk).map((c) => c.name);
  const uks = g.indexes.filter((i) => i.unique && i.name !== 'PRIMARY').map((i) => i.columns);
  const ms = Math.round(30 + rows.length * 0.25 + Math.min(fanout, 64) * 6 + (filters.columns.some((c) => !indexedLeading(g).includes(c)) ? 40 : 0));
  const keyset = ord?.column && pks.includes(ord.column) ? ord.column : pks[0];

  const resultSet: ResultSet = {
    id: uid('rs'),
    title: t('demo.resultTitle', { n: resultIndex + 1 }),
    stmtIndex: stmt.index,
    stmtLine: ctx.lineOf(stmt.from),
    columns,
    rows,
    hasMore: !exhausted && rows.length === page,
    keysetColumn: keyset,
    keysetDesc: desc,
    estimatedTotal: available,
    sourceTable: res.physical ?? g.templateName,
    baseSql: stmt.text,
    editable: items.every((it) => it.kind === 'star' || it.kind === 'column'),
    primaryKeys: pks,
    uniqueKeys: uks,
    shardsHit: res.physical ? 1 : fanout,
    durationMs: ms,
    cursor: next,
  };

  messages.push(
    message(
      'ok',
      t('demo.queryResultOk', {
        idx: stmt.index + 1,
        where,
        rows: rows.length.toLocaleString(loc),
        ms,
        suffix: !res.physical && fanout > 1 ? t('demo.fanoutSuffix', { fanout: fanout.toLocaleString(loc) }) : '',
      })
    )
  );
  const unindexed = filters.columns.filter((c) => colByName.has(c) && !indexedLeading(g).includes(c));
  if (unindexed.length > 0 && filters.columns.every((c) => !indexedLeading(g).includes(c))) {
    messages.push(
      message(
        'warn',
        t('demo.unindexedScanWarn', {
          idx: stmt.index + 1,
          cols: unindexed.join(', '),
          rows: Math.round(perShard).toLocaleString(loc),
        }),
        {
          line: ctx.lineOf(stmt.from),
          planLink: true,
        }
      )
    );
  }
  return { resultSet, messages, ms, rows: rows.length };
}

function runWrite(stmt: Statement, ctx: ExecContext): StatementOutcome {
  const t = getT();
  const head = stripComments(stmt.text).trim().split(/\s+/)[0].toUpperCase();
  const where = lineRange(stmt, ctx);
  if (ctx.conn.readOnly) {
    return {
      messages: [message('error', t('demo.sqlReadOnlyErr', { idx: stmt.index + 1, where, head }), { line: ctx.lineOf(stmt.from), rejected: true, code: 'ERR_READ_ONLY' })],
      ms: 1,
      rows: 0,
      stop: true,
    };
  }
  if (isUnboundedWrite(stmt.text, ctx.conn.dialect) && ctx.conn.env === 'PROD') {
    return {
      messages: [message('error', t('demo.sqlProdUnboundedErr', { idx: stmt.index + 1, where, head }), { line: ctx.lineOf(stmt.from), rejected: true, code: 'ERR_PROD_UNBOUNDED_WRITE' })],
      ms: 1,
      rows: 0,
      stop: true,
    };
  }
  const kind = statementKind(stmt.text, ctx.conn.dialect);
  const affected = /\bWHERE\b[\s\S]*\b(id|cfg_key)\s*=/i.test(stmt.text) ? 1 : 3 + (hash(stmt.text) % 40);
  const text =
    kind === 'ddl'
      ? t('demo.ddlSuccessOk', { idx: stmt.index + 1, where, head })
      : t('demo.dmlSuccessOk', { idx: stmt.index + 1, where, head, affected });
  return { messages: [message('ok', text)], ms: 12, rows: kind === 'ddl' ? 0 : affected };
}

/**
 * Whole-batch safety check before anything runs: on a writable PROD connection,
 * an UPDATE / DELETE without WHERE blocks the entire batch, so no earlier
 * statement in the same script gets executed either.
 */
export function preflight(stmts: Statement[], ctx: Omit<ExecContext, 'signal'>): ExecOutcome | null {
  const t = getT();
  if (ctx.conn.dialect === 'mongodb') {
    const badMongo = ctx.conn.readOnly
      ? stmts.filter(
          (s) =>
            /\.(insertOne|insertMany|updateOne|updateMany|replaceOne|deleteOne|deleteMany|drop|dropDatabase|createIndex|createIndexes|dropIndex|hideIndex|unhideIndex|createCollection|createView|renameCollection|compact|setProfilingLevel|bulkWrite)\s*\(/i.test(
              s.text
            ) ||
            /\$out|\$merge/.test(s.text) ||
            /\.validate\s*\([\s\S]*?\brepair\s*:\s*(?:true|[1-9])/i.test(s.text)
        )
      : ctx.conn.env === 'PROD'
        ? stmts.filter((s) => /\.(updateMany|deleteMany)\s*\(\s*\{\s*\}/i.test(s.text))
        : [];
    if (badMongo.length === 0) return null;
    const messages = badMongo.map((s) =>
      message(
        'error',
        t('demo.preflightMongoMsg', {
          idx: s.index + 1,
          where: lineRange(s, ctx),
          reason: ctx.conn.readOnly ? t('demo.preflightMongoReadOnly') : t('demo.preflightMongoEmptyFilter'),
        }),
        { line: ctx.lineOf(s.from), rejected: true, code: ctx.conn.readOnly ? 'ERR_READ_ONLY' : 'ERR_PROD_EMPTY_FILTER' }
      )
    );
    return { resultSets: [], messages, durationMs: 0, rowsTotal: 0 };
  }
  if (ctx.conn.dialect === 'redis') {
    const badRedis = stmts.filter((s) => {
      const cmd = (tokenizeRedisArgs(s.text)[0] ?? '').toUpperCase();
      if (ctx.conn.readOnly && statementKind(s.text, 'redis') !== 'query') return true;
      return ctx.conn.env === 'PROD' && ['KEYS', 'FLUSHDB', 'FLUSHALL', 'SWAPDB', 'MONITOR', 'SUBSCRIBE', 'PSUBSCRIBE', 'SSUBSCRIBE'].includes(cmd);
    });
    if (badRedis.length === 0) return null;
    const messages = badRedis.map((s) => {
      const cmd = (tokenizeRedisArgs(s.text)[0] ?? '').toUpperCase();
      return message(
        'error',
        ctx.conn.readOnly
          ? t('demo.redisReadOnlyErr', { idx: s.index + 1, where: lineRange(s, ctx) })
          : t('demo.redisProdBlockedErr', { idx: s.index + 1, where: lineRange(s, ctx), cmd }),
        { line: ctx.lineOf(s.from), rejected: true }
      );
    });
    return { resultSets: [], messages, durationMs: 0, rowsTotal: 0 };
  }
  if (ctx.conn.env !== 'PROD' || ctx.conn.readOnly) return null;
  const bad = stmts.filter((s) => isUnboundedWrite(s.text, ctx.conn.dialect));
  if (bad.length === 0) return null;
  const messages = bad.map((s) => {
    const head = stripComments(s.text, ctx.conn.dialect).trim().split(/\s+/)[0].toUpperCase();
    return message('error', t('demo.preflightSqlProdMsg', { idx: s.index + 1, where: lineRange(s, ctx), head }), {
      line: ctx.lineOf(s.from),
      rejected: true,
      code: 'ERR_PROD_UNBOUNDED_WRITE',
    });
  });
  messages.push(message('info', t('demo.preflightBatchAborted', { count: stmts.length })));
  return { resultSets: [], messages, durationMs: 0, rowsTotal: 0 };
}

export async function executeStatements(stmts: Statement[], ctx: ExecContext): Promise<ExecOutcome> {
  const t = getT();
  const outcome: ExecOutcome = { resultSets: [], messages: [], durationMs: 0, rowsTotal: 0 };
  try {
    for (const stmt of stmts) {
      const kind = statementKind(stmt.text, ctx.conn.dialect);
      const res =
        ctx.conn.dialect === 'mongodb' || ctx.conn.dialect === 'redis'
          ? runQuery(stmt, ctx, outcome.resultSets.length)
          : kind === 'query'
            ? runQuery(stmt, ctx, outcome.resultSets.length)
            : kind === 'other'
              ? null
              : runWrite(stmt, ctx);
      const step = res ?? { messages: [message('info', t('demo.unsupportedStmtInfo', { idx: stmt.index + 1, where: lineRange(stmt, ctx) }))], ms: 2, rows: 0 };
      await sleep(Math.min(900, step.ms + 40), ctx.signal);
      if (step.resultSet) outcome.resultSets.push(step.resultSet);
      outcome.messages.push(...step.messages);
      outcome.durationMs += step.ms;
      outcome.rowsTotal += step.rows;
      if (step.stop) {
        if (stmts.indexOf(stmt) < stmts.length - 1) {
          outcome.messages.push(message('info', t('demo.stoppedAfterErr')));
        }
        break;
      }
    }
  } catch (err) {
    if (!(err instanceof Cancelled)) throw err;
    outcome.cancelled = true;
    outcome.messages.push(
      message('warn', ctx.conn.dialect === 'postgres' ? t('demo.cancelledPg') : t('demo.cancelledMysql'))
    );
  }
  return outcome;
}

export async function loadMore(rs: ResultSet, ctx: ExecContext): Promise<ResultSet> {
  if (!rs.cursor) return rs;
  const g = groupsFor(ctx.db).find((x) => x.key === rs.cursor!.groupKey);
  if (!g) return { ...rs, hasMore: false };
  await sleep(160, ctx.signal);
  const { rows: fullRows, cursor, exhausted } = genPage(g, rs.cursor, rs.cursor.pageSize);
  const rows = fullRows.map((row) => {
    const out: Row = {};
    for (const c of rs.columns) out[c.name] = c.name in row ? row[c.name] : null;
    return out;
  });
  return { ...rs, rows: [...rs.rows, ...rows], cursor, hasMore: !exhausted && rows.length === rs.cursor.pageSize };
}

export async function exactCount(rs: ResultSet, ctx: ExecContext): Promise<{ count: number; ms: number }> {
  const ms = 600 + Math.min(rs.shardsHit ?? 1, 200) * 9;
  await sleep(Math.min(ms, 1500), ctx.signal);
  const base = rs.estimatedTotal ?? rs.rows.length;
  const jitter = 0.96 + (hash(rs.id) % 80) / 1000;
  return { count: Math.max(rs.rows.length, Math.round(base * jitter)), ms };
}

export async function applyUpdates(sqls: string[], ctx: ExecContext): Promise<Message> {
  await sleep(240, ctx.signal);
  return message('ok', getT()('demo.appliedUpdatesOk', { count: sqls.length, conn: ctx.conn.name }));
}

// ---------- plans ----------

export async function explainStatement(stmt: Statement, ctx: ExecContext, mode: 'estimate' | 'analyze'): Promise<ExecOutcome> {
  const t = getT();
  const loc = getLocale();
  await sleep(mode === 'analyze' ? 260 : 90, ctx.signal);
  const label = t('demo.planStmtLabel', { idx: stmt.index + 1, where: lineRange(stmt, ctx) });
  if (ctx.conn.dialect === 'redis') {
    const args = tokenizeRedisArgs(stmt.text);
    const cmd = (args[0] ?? 'PING').toUpperCase();
    const key = args[1] ?? '';
    const slot = key ? crc16Slot(key) : 0;
    const isDanger = ['KEYS', 'HGETALL', 'SMEMBERS', 'LRANGE', 'FLUSHDB', 'FLUSHALL'].includes(cmd);
    const root: PlanNode = {
      op: `${cmd}`,
      detail: key ? `${key} (Cluster Slot #${slot} · HashTag ${key.includes('{') ? 'active' : 'whole key'})` : 'Node-level command',
      selfMs: isDanger ? 18.5 : 0.4,
      rows: cmd === 'SCAN' ? 100 : 1,
      estRows: cmd === 'SCAN' ? 100 : 1,
      tag: isDanger ? 'O(N) Guarded' : 'O(1)',
      tagKind: isDanger ? 'warn' : 'ok',
    };
    const plan: PlanResult = {
      stmtLabel: label,
      stmtText: stmt.text,
      mode: 'estimate',
      shard: key ? `slot-${slot} (198.51.100.2${(slot % 3) + 1}:6379)` : 'cluster-any',
      shardMs: root.selfMs,
      totalMs: root.selfMs,
      fanout: 1,
      root,
      diagnostics: isDanger
        ? [
            {
              level: 'warn',
              title: `${cmd} linear scan warning`,
              detail: 'Large collections trigger preflight SCARD/HLEN guard before executing in production.',
            },
          ]
        : [
            {
              level: 'info',
              title: `${cmd} constant-time execution`,
              detail: key ? `Routed cleanly to Slot #${slot}.` : 'Cursor-based incremental operation.',
            },
          ],
    };
    return { resultSets: [], plan, messages: [message('info', t('demo.redisPlanGeneratedMsg', { label }))], durationMs: 20, rowsTotal: 0 };
  }
  if (ctx.conn.dialect === 'mongodb') {
    const collMatch = /db\.(?:getCollection\(\s*['"]([^'"]+)['"]\s*\)|([A-Za-z_]\w*))\s*\./.exec(stmt.text);
    const coll = collMatch?.[1] || collMatch?.[2] || 'orders';
    const hasFilter = /\.(find|aggregate)\s*\(\s*\{[^}]+\}/.test(stmt.text) && !/\.(find|aggregate)\s*\(\s*\{\s*\}\s*\)/.test(stmt.text);
    const root: PlanNode = hasFilter
      ? {
          op: 'PROJECTION_SIMPLE',
          detail: '{ _id: 1, userId: 1, status: 1, amount: 1 }',
          selfMs: 0.4,
          rows: 20,
          estRows: 20,
          children: [
            {
              op: 'FETCH',
              detail: coll,
              selfMs: 4.1,
              rows: 20,
              estRows: 20,
              children: [
                {
                  op: 'IXSCAN',
                  detail: `${coll} · idx_userId_createdAt { userId: 1, createdAt: -1 }`,
                  selfMs: 1.8,
                  rows: 20,
                  estRows: 20,
                },
              ],
            },
          ],
        }
      : {
          op: 'COLLSCAN',
          detail: t('demo.mongoPlanCollScanNodeDetail', { coll }),
          selfMs: 142.6,
          rows: 20,
          estRows: 284200,
          hot: true,
          tag: 'COLLSCAN',
          tagKind: 'collscan',
        };
    const plan: PlanResult = {
      stmtLabel: label,
      stmtText: stmt.text,
      mode,
      shard: coll,
      shardMs: hasFilter ? 6 : 143,
      totalMs: hasFilter ? 6 : 143,
      fanout: 1,
      root,
      diagnostics: hasFilter
        ? [{ level: 'info', code: 'index_hit', title: t('demo.mongoPlanIndexHitTitle'), detail: t('demo.mongoPlanIndexHitDetail') }]
        : [
            {
              level: 'warn',
              code: 'collscan',
              title: t('demo.mongoPlanCollScanTitle'),
              detail: t('demo.mongoPlanCollScanDetail'),
              sql: `db.${coll}.createIndex({ status: 1, createdAt: -1 })`,
            },
          ],
    };
    return {
      resultSets: [],
      messages: [message('info', t('demo.mongoPlanGeneratedMsg', { label }), { planLink: true })],
      plan,
      durationMs: plan.totalMs ?? 0,
      rowsTotal: 0,
    };
  }
  const groups = groupsFor(ctx.db);
  const code = stripComments(stmt.text, ctx.conn.dialect);
  const tables = referencedTables(stmt.text, ctx.conn.dialect);
  const res = tables[0] ? resolveTable(tables[0], groups) : null;
  if (statementKind(stmt.text, ctx.conn.dialect) !== 'query' || !res) {
    return {
      resultSets: [],
      messages: [
        message(
          'info',
          t('demo.explainSelectOnlyMsg', {
            label,
            missing: tables[0] && !res ? t('demo.explainTableMissingSuffix', { table: tables[0] }) : '',
          })
        ),
      ],
      durationMs: 0,
      rowsTotal: 0,
    };
  }
  const g = res.group;
  const hint = parseShardHint(stmt.text);
  const route = res.physical ? null : routeTargets(g, hint?.params ?? {});
  const fanout = route?.hits ?? 1;
  const shard = res.physical ?? route?.tables[0] ?? g.templateName;
  const filters = whereFilters(code);
  const idx = g.indexes.find((i) => filters.columns.includes(i.columns[0]));
  const residual = filters.columns.filter((c) => !idx || c !== idx.columns[0]);
  const ord = orderBy(code);
  const limit = limitOf(code);
  const perShard = Math.round(g.estimatedRows / g.count);
  const analyze = mode === 'analyze';

  const pkCol = g.columns.find((c) => c.pk)?.name;
  // No filter + ORDER BY primary key + LIMIT reads the PK index in order and stops early.
  const pkOrdered = !idx && filters.columns.length === 0 && Boolean(ord) && ord?.column === pkCol;
  const fullScan = !idx && !pkOrdered;
  const scanRows = idx ? Math.round(perShard * 0.016) : pkOrdered ? Math.min(limit ?? perShard, perShard) : perShard;
  const filtered = residual.length ? Math.round(scanRows * (idx ? 0.6 : 0.015)) : scanRows;
  const estFiltered = residual.length ? Math.max(1, Math.round(filtered / (idx ? 1.3 : 12))) : filtered;
  const misestimate = estFiltered > 0 ? filtered / estFiltered : 1;
  const sortNeeded = Boolean(ord) && !pkOrdered && !(idx && ord?.column === idx.columns[0]);

  const isPG = ctx.conn.dialect === 'postgres';
  const access: PlanNode = idx
    ? {
        op: isPG ? 'Index Only Scan' : 'Index range scan',
        detail: `${shard} using ${idx.name} (${idx.columns.join(', ')})`,
        selfMs: analyze ? 6.2 : null,
        rows: analyze ? scanRows : null,
        estRows: Math.round(scanRows * 0.9),
        ...(isPG && analyze ? { sharedHitBlocks: 642, sharedReadBlocks: 38, heapFetches: 120, tag: t('demo.planTagHeapFetch', { n: 120 }), tagKind: 'heap_fetch' } : {}),
      }
    : pkOrdered
      ? {
          op: isPG ? 'Index Scan' : 'Index scan',
          detail: t('demo.planDetailPkScan', { shard, dir: ord?.desc ? t('demo.planDetailOrderDesc') : t('demo.planDetailOrderAsc') }),
          selfMs: analyze ? 0.4 : null,
          rows: analyze ? scanRows : null,
          estRows: scanRows,
          ...(isPG && analyze ? { sharedHitBlocks: 48, sharedReadBlocks: 2 } : {}),
        }
      : {
          op: isPG ? 'Seq Scan' : 'Table scan',
          detail: shard,
          selfMs: analyze ? (filters.columns.length ? 41.7 : 12.5) : null,
          rows: analyze ? scanRows : null,
          estRows: Math.round(scanRows * 0.98),
          tag: t('demo.planTagFullScan'),
          tagKind: 'full_scan',
          hot: filters.columns.length > 0,
          ...(isPG && analyze ? { sharedHitBlocks: 1820, sharedReadBlocks: 1460 } : {}),
        };
  let node: PlanNode = access;
  if (residual.length) {
    node = {
      op: 'Filter',
      detail: residual.map((c) => (c in filters.equals ? `${c} = ${JSON.stringify(filters.equals[c])}` : `${c} …`)).join(' AND '),
      selfMs: analyze ? 0.9 : null,
      rows: analyze ? filtered : null,
      estRows: estFiltered,
      misestimate: analyze && misestimate >= 4 ? Math.round(misestimate) : undefined,
      ...(isPG && analyze ? { sharedHitBlocks: 12, sharedReadBlocks: 0 } : {}),
      children: [node],
    };
  }
  if (sortNeeded && ord) {
    node = {
      op: 'Sort',
      detail: `${ord.column} ${ord.desc ? 'DESC' : 'ASC'}`,
      selfMs: analyze ? (idx ? 2.1 : 18.4) : null,
      rows: analyze ? filtered : null,
      estRows: estFiltered,
      tag: 'filesort',
      tagKind: 'filesort',
      ...(isPG && analyze
        ? {
            sharedHitBlocks: 4,
            sharedReadBlocks: 0,
            tempWrittenBlocks: idx ? 0 : 1280,
            sortMethod: idx ? 'quicksort' : 'external merge',
            sortSpaceKb: idx ? 64 : 10240,
            sortSpaceType: idx ? 'Memory' : 'Disk',
          }
        : {}),
      children: [node],
    };
  }
  if (limit !== null) {
    node = {
      op: 'Limit',
      detail: `${limit} row(s)`,
      selfMs: analyze ? 0.06 : null,
      rows: analyze ? Math.min(limit, filtered) : null,
      estRows: Math.min(limit, estFiltered),
      children: [node],
    };
  }
  const shardMs = analyze ? Math.max(1, Math.round((access.selfMs ?? 0) + (residual.length ? 0.9 : 0) + (sortNeeded ? (idx ? 2.1 : 18.4) : 0))) : null;

  const diagnostics: PlanDiagnostic[] = [];
  const fanoutTables = route?.tables.length ? route.tables : [shard];
  if (fullScan && filters.columns.length > 0) {
    const cols = filters.columns.filter((c) => g.columns.some((x) => x.name === c)).slice(0, 2);
    const name = `idx_${cols.join('_')}`;
    diagnostics.push({
      level: 'warn',
      code: 'full_scan',
      title: t('demo.diagFullScanTitle', { rows: perShard.toLocaleString(loc) }),
      detail: t('demo.diagFullScanDetail', { cols: cols.join(', ') }),
      sql: `ALTER TABLE ${shard}\n  ADD INDEX ${name} (${cols.join(', ')});`,
      fanoutTables: fanoutTables.length > 1 ? fanoutTables : undefined,
    });
  }
  if (analyze && misestimate >= 4) {
    diagnostics.push({
      level: 'warn',
      code: 'misestimate',
      title: t('demo.diagMisestimateTitle', { factor: Math.round(misestimate) }),
      detail: t('demo.diagMisestimateDetail'),
      sql: `ANALYZE TABLE ${shard};`,
    });
  }
  if (fanout > 1) {
    diagnostics.push({
      level: 'info',
      code: 'fanout_skew',
      title: t('demo.diagSkewTitle'),
      detail: analyze
        ? t('demo.diagSkewAnalyzeDetail', { shard, ms: shardMs ?? 0, others: (fanout - 1).toLocaleString(loc) })
        : t('demo.diagSkewEstimateDetail', { fanout: fanout.toLocaleString(loc), shard }),
    });
  }
  if (diagnostics.length === 0) {
    diagnostics.push({
      level: 'info',
      code: 'ok',
      title: t('demo.diagOkTitle'),
      detail: idx ? t('demo.diagOkIdx', { name: idx.name }) : pkOrdered ? t('demo.diagOkPk') : t('demo.diagOkNoFilter'),
    });
  }

  const plan: PlanResult = {
    stmtLabel: label,
    stmtText: stmt.text,
    mode,
    shard,
    shardMs,
    totalMs: analyze ? Math.round((shardMs ?? 0) * 2 + Math.min(fanout, 64) * 6) : null,
    fanout,
    root: node,
    diagnostics,
  };
  return {
    resultSets: [],
    messages: [message('info', t('demo.planGeneratedMsg', { label, mode: analyze ? t('demo.planModeAnalyze') : t('demo.planModeEstimate') }), { planLink: true })],
    plan,
    durationMs: shardMs ?? 0,
    rowsTotal: 0,
  };
}
