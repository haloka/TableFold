import { format as formatSql } from 'sql-formatter';
import type { Dialect, WhereBinding } from '../api/client';
import { getT } from '../i18n/runtime.ts';

export interface Statement {
  /** Index among executable statements, 0-based. */
  index: number;
  /** Offset of the first significant character (leading whitespace and `--` comments skipped). */
  from: number;
  /** Offset just past the terminating `;` (or end of text). */
  to: number;
  /** Raw text between from and to, including a trailing `;` if present. */
  text: string;
}

function isMySQLDialect(dialect: Dialect | string): boolean {
  return dialect === 'mysql' || dialect === 'mariadb';
}

/**
 * Splits a script into statements on top-level `;`, ignoring semicolons inside
 * quotes, backticks, PostgreSQL `$tag$...$tag$` dollar-quoted strings, `--` line
 * comments and block comments. Block comments stay attached so `/*+ SHARD(...) *\/`
 * stays paired with the statement that follows it.
 */
export function splitStatements(text: string, dialect: Dialect = 'mysql'): Statement[] {
  if (dialect === 'mongodb') {
    return splitMQLStatements(text);
  }
  if (dialect === 'redis') {
    return splitRedisCommands(text);
  }
  const out: Statement[] = [];
  let start = 0;
  let i = 0;
  const n = text.length;

  const push = (end: number) => {
    const from = skipLeadingNoise(text, start, end);
    if (from < end && hasCode(text.slice(from, end), dialect)) {
      out.push({ index: out.length, from, to: end, text: text.slice(from, end) });
    }
  };

  while (i < n) {
    const c = text[i];
    const next = text[i + 1];
    if (c === '-' && next === '-') {
      const nl = text.indexOf('\n', i);
      i = nl === -1 ? n : nl + 1;
    } else if (c === '#' && isMySQLDialect(dialect) && /(^|\n)[ \t]*$/.test(text.slice(Math.max(0, i - 200), i))) {
      const nl = text.indexOf('\n', i);
      i = nl === -1 ? n : nl + 1;
    } else if (c === '/' && next === '*') {
      const end = text.indexOf('*/', i + 2);
      i = end === -1 ? n : end + 2;
    } else if (c === "'" || c === '"' || c === '`') {
      i = skipQuoted(text, i, c, dialect);
    } else if (c === '$' && dialect === 'postgres') {
      const jumped = skipDollarQuoted(text, i);
      i = jumped > i ? jumped : i + 1;
    } else if (c === ';') {
      push(i + 1);
      start = i + 1;
      i++;
    } else {
      i++;
    }
  }
  if (start < n) push(n);
  return out;
}

function splitRedisCommands(text: string): Statement[] {
  const out: Statement[] = [];
  const lines = text.split('\n');
  let offset = 0;
  for (const rawLine of lines) {
    const lineEnd = offset + rawLine.length;
    const clean = rawLine.replace(/\r$/, '').trim();
    if (clean && !clean.startsWith('#') && !clean.startsWith('--') && !clean.startsWith('//')) {
      const lead = rawLine.search(/\S/);
      out.push({
        index: out.length,
        from: offset + Math.max(0, lead),
        to: lineEnd,
        text: clean,
      });
    }
    offset = lineEnd + 1;
  }
  return out;
}

export function tokenizeRedisArgs(cmd: string): string[] {
  const args: string[] = [];
  let i = 0;
  const n = cmd.length;
  while (i < n) {
    while (i < n && /\s/.test(cmd[i])) i++;
    if (i >= n) break;
    const q = cmd[i];
    if (q === '"' || q === "'") {
      i++;
      let buf = '';
      while (i < n && cmd[i] !== q) {
        if (cmd[i] === '\\' && i + 1 < n) {
          const esc = cmd[i + 1];
          buf += esc === 'n' ? '\n' : esc === 'r' ? '\r' : esc === 't' ? '\t' : esc;
          i += 2;
        } else {
          buf += cmd[i++];
        }
      }
      if (i < n && cmd[i] === q) i++;
      args.push(buf);
    } else {
      let j = i;
      while (j < n && !/\s/.test(cmd[j])) j++;
      args.push(cmd.slice(i, j));
      i = j;
    }
  }
  return args;
}

export function quoteRedisArg(s: string): string {
  if (s.length > 0 && !s.startsWith('--') && /^[A-Za-z0-9_:.\-{}\/@*]+$/.test(s)) return s;
  return `"${s
    .replace(/\\/g, '\\\\')
    .replace(/"/g, '\\"')
    .replace(/\r/g, '\\r')
    .replace(/\n/g, '\\n')
    .replace(/\t/g, '\\t')}"`;
}

export function sortRedisDbs(dbs: string[]): string[] {
  const parseIdx = (name: string): number | null => {
    const m = /^db(\d+)$/i.exec(name.trim());
    return m ? Number(m[1]) : null;
  };
  return [...dbs].sort((a, b) => {
    const ia = parseIdx(a);
    const ib = parseIdx(b);
    if (ia !== null && ib !== null) return ia - ib;
    if (ia !== null) return -1;
    if (ib !== null) return 1;
    return a.localeCompare(b);
  });
}

export function extractHashTag(key: string): string {
  const s = key.indexOf('{');
  if (s >= 0) {
    const e = key.indexOf('}', s + 1);
    if (e > s + 1) return key.slice(s + 1, e);
  }
  return key;
}

export function crc16Slot(key: string): number {
  const part = extractHashTag(key);
  const bytes = new TextEncoder().encode(part);
  let crc = 0;
  for (let i = 0; i < bytes.length; i++) {
    crc ^= bytes[i] << 8;
    for (let b = 0; b < 8; b++) {
      crc = (crc & 0x8000) !== 0 ? ((crc << 1) ^ 0x1021) & 0xffff : (crc << 1) & 0xffff;
    }
  }
  return crc % 16384;
}

function splitMQLStatements(text: string): Statement[] {
  const out: Statement[] = [];
  const n = text.length;
  let start = 0;
  let i = 0;
  let depthParen = 0;
  let depthBrace = 0;
  let depthBrack = 0;
  let canStartRegex = true;

  const push = (end: number) => {
    let from = start;
    while (from < end && /\s/.test(text[from])) from++;
    if (from < end && text.slice(from, end).replace(/\/\/[^\n]*/g, '').replace(/\/\*[\s\S]*?\*\//g, '').replace(/;/g, '').trim().length > 0) {
      out.push({ index: out.length, from, to: end, text: text.slice(from, end) });
    }
  };

  while (i < n) {
    const c = text[i];
    const next = text[i + 1];
    if (c === '/' && next === '/') {
      const nl = text.indexOf('\n', i);
      i = nl === -1 ? n : nl + 1;
      canStartRegex = true;
    } else if (c === '/' && next === '*') {
      const end = text.indexOf('*/', i + 2);
      i = end === -1 ? n : end + 2;
    } else if (c === "'" || c === '"' || c === '`') {
      let j = i + 1;
      while (j < n) {
        if (text[j] === '\\') {
          j += 2;
          continue;
        }
        if (text[j] === c) {
          j++;
          break;
        }
        j++;
      }
      i = j;
      canStartRegex = false;
    } else if (c === '/' && canStartRegex) {
      let j = i + 1;
      while (j < n) {
        if (text[j] === '\\') {
          j += 2;
          continue;
        }
        if (text[j] === '/') {
          j++;
          break;
        }
        j++;
      }
      i = j;
      canStartRegex = false;
    } else if (c === '(') {
      depthParen++;
      canStartRegex = true;
      i++;
    } else if (c === ')') {
      if (depthParen > 0) depthParen--;
      canStartRegex = false;
      i++;
    } else if (c === '{') {
      depthBrace++;
      canStartRegex = true;
      i++;
    } else if (c === '}') {
      if (depthBrace > 0) depthBrace--;
      canStartRegex = false;
      i++;
    } else if (c === '[') {
      depthBrack++;
      canStartRegex = true;
      i++;
    } else if (c === ']') {
      if (depthBrack > 0) depthBrack--;
      canStartRegex = false;
      i++;
    } else if (c === ';' && depthParen === 0 && depthBrace === 0 && depthBrack === 0) {
      push(i + 1);
      start = i + 1;
      canStartRegex = true;
      i++;
    } else if (c === '\n' && depthParen === 0 && depthBrace === 0 && depthBrack === 0) {
      const rest = text.slice(i + 1).replace(/^[ \t\r]+/, '');
      if (/^(?:db\.|db\[|use\s+)/.test(rest)) {
        push(i);
        start = i + 1;
        canStartRegex = true;
      }
      i++;
    } else {
      if (',:=!?&|+-*'.includes(c)) canStartRegex = true;
      else if (!/\s/.test(c)) canStartRegex = false;
      i++;
    }
  }
  if (start < n) push(n);
  return out;
}

function skipQuoted(text: string, i: number, q: string, dialect: Dialect = 'mysql'): number {
  const backslashEscapes =
    isMySQLDialect(dialect)
      ? q !== '`'
      : dialect === 'postgres'
        ? q === "'" && i > 0 && (text[i - 1] === 'e' || text[i - 1] === 'E') && (i === 1 || !/[A-Za-z0-9_]/.test(text[i - 2]))
        : false;
  let j = i + 1;
  while (j < text.length) {
    if (backslashEscapes && text[j] === '\\') {
      j += 2;
      continue;
    }
    if (text[j] === q) {
      if (text[j + 1] === q) {
        j += 2;
        continue;
      }
      return j + 1;
    }
    j++;
  }
  return text.length;
}

function skipDollarQuoted(text: string, i: number): number {
  let j = i + 1;
  while (j < text.length && /[A-Za-z0-9_]/.test(text[j])) j++;
  if (j >= text.length || text[j] !== '$') return i;
  const tag = text.slice(i, j + 1);
  const end = text.indexOf(tag, j + 1);
  return end === -1 ? text.length : end + tag.length;
}

function skipLeadingNoise(text: string, from: number, to: number): number {
  let i = from;
  while (i < to) {
    if (/\s/.test(text[i])) {
      i++;
    } else if (text[i] === '-' && text[i + 1] === '-') {
      const nl = text.indexOf('\n', i);
      i = nl === -1 || nl > to ? to : nl + 1;
    } else {
      break;
    }
  }
  return i;
}

function hasCode(stmt: string, dialect: Dialect = 'mysql'): boolean {
  return stripComments(stmt, dialect).replace(/;/g, '').trim().length > 0;
}

export function stripComments(sql: string, dialect: Dialect = 'mysql'): string {
  const out = sql
    .replace(/\/\*[\s\S]*?\*\//g, ' ')
    .replace(/--[^\n]*/g, ' ');
  return isMySQLDialect(dialect) ? out.replace(/^[ \t]*#[^\n]*/gm, ' ') : out;
}

/**
 * The statement Ctrl+Enter should run for a cursor position: the one containing
 * it, else the one ending on the cursor's line, else the next one below.
 */
export function statementAt(text: string, stmts: Statement[], pos: number): Statement | null {
  if (stmts.length === 0) return null;
  for (const s of stmts) {
    if (pos >= s.from && pos <= s.to) return s;
  }
  const lineStart = text.lastIndexOf('\n', pos - 1) + 1;
  let prev: Statement | null = null;
  for (const s of stmts) {
    if (s.to <= pos) prev = s;
  }
  if (prev && prev.to >= lineStart) return prev;
  const nextStmt = stmts.find((s) => s.from > pos);
  return nextStmt ?? prev;
}

export function lineOf(text: string, offset: number): number {
  let line = 1;
  for (let i = 0; i < offset && i < text.length; i++) {
    if (text.charCodeAt(i) === 10) line++;
  }
  return line;
}

export type StatementKind = 'query' | 'write' | 'ddl' | 'other';

interface SqlToken {
  upper: string;
  start: number;
  end: number;
  depth: number;
}

function tokenizeSQL(stmt: string, dialect: Dialect = 'mysql'): SqlToken[] {
  const tokens: SqlToken[] = [];
  let depth = 0;
  let i = 0;
  const n = stmt.length;
  while (i < n) {
    const c = stmt[i];
    if (c === '-' && stmt[i + 1] === '-') {
      const nl = stmt.indexOf('\n', i);
      i = nl === -1 ? n : nl + 1;
    } else if (c === '#' && isMySQLDialect(dialect) && /(^|\n)[ \t]*$/.test(stmt.slice(Math.max(0, i - 200), i))) {
      const nl = stmt.indexOf('\n', i);
      i = nl === -1 ? n : nl + 1;
    } else if (c === '/' && stmt[i + 1] === '*') {
      const end = stmt.indexOf('*/', i + 2);
      i = end === -1 ? n : end + 2;
    } else if (c === "'" || c === '"' || c === '`') {
      i = skipQuoted(stmt, i, c, dialect);
    } else if (c === '$' && dialect === 'postgres') {
      const jumped = skipDollarQuoted(stmt, i);
      i = jumped > i ? jumped : i + 1;
    } else if (c === '(') {
      depth++;
      i++;
    } else if (c === ')') {
      if (depth > 0) depth--;
      i++;
    } else if (c === '=') {
      tokens.push({ upper: '=', start: i, end: i + 1, depth });
      i++;
    } else if (/[A-Za-z_]/.test(c)) {
      let j = i + 1;
      while (j < n && /[A-Za-z0-9_]/.test(stmt[j])) j++;
      tokens.push({ upper: stmt.slice(i, j).toUpperCase(), start: i, end: j, depth });
      i = j;
    } else {
      i++;
    }
  }
  return tokens;
}

const MONGO_READONLY_COMMANDS = new Set([
  'find',
  'count',
  'distinct',
  'explain',
  'listCollections',
  'listIndexes',
  'collStats',
  'dbStats',
  'serverStatus',
  'replSetGetStatus',
  'hello',
  'isMaster',
  'ismaster',
  'currentOp',
  'getParameter',
  'connectionStatus',
  'usersInfo',
  'rolesInfo',
  'ping',
  'buildInfo',
  'balancerStatus',
]);

export function statementKind(stmt: string, dialect: Dialect = 'mysql'): StatementKind {
  if (dialect === 'mongodb') {
    const clean = stmt.replace(/\/\/[^\n]*/g, ' ').replace(/\/\*[\s\S]*?\*\//g, ' ');
    if (
      /\.\s*(?:drop|dropDatabase|dropIndex|createIndex|createIndexes|createCollection|createView|renameCollection|compact|validate|setProfilingLevel|hideIndex|unhideIndex)\s*\(/.test(
        clean
      ) ||
      /collMod/.test(clean)
    ) {
      return 'ddl';
    }
    if (/\.\s*(?:insertOne|insertMany|updateOne|updateMany|replaceOne|deleteOne|deleteMany|bulkWrite)\s*\(/.test(clean) || /\$(?:out|merge)\b/.test(clean)) {
      return 'write';
    }
    const runCmdMatch = /\.\s*(?:runCommand|adminCommand)\s*\(\s*\{\s*(?:["']([A-Za-z_]\w*)["']|([A-Za-z_]\w*))\s*:/.exec(clean);
    if (runCmdMatch) {
      const cmdName = runCmdMatch[1] || runCmdMatch[2] || '';
      if (cmdName === 'aggregate') {
        return /\$(?:out|merge)\b/.test(clean) ? 'write' : 'query';
      }
      return MONGO_READONLY_COMMANDS.has(cmdName) ? 'query' : 'ddl';
    }
    if (/\.\s*(?:runCommand|adminCommand)\s*\(/.test(clean)) {
      return 'ddl';
    }
    if (/\.\s*(?:find|findOne|aggregate|countDocuments|estimatedDocumentCount|distinct|getIndexes|getCollectionNames|stats|explain)\s*\(/.test(clean) || /^use\s+/i.test(clean.trim())) {
      return 'query';
    }
    return 'other';
  }
  if (dialect === 'redis') {
    const parts = tokenizeRedisArgs(stmt);
    const head = (parts[0] ?? '').toUpperCase();
    const sub = (parts[1] ?? '').toUpperCase();
    if (
      [
        'VIEW', 'GET', 'MGET', 'STRLEN', 'GETRANGE', 'HGET', 'HMGET', 'HGETALL', 'HKEYS', 'HVALS', 'HLEN', 'HEXISTS', 'HSCAN',
        'SCAN', 'SSCAN', 'ZSCAN', 'LRANGE', 'LLEN', 'LINDEX', 'SMEMBERS', 'SISMEMBER', 'SCARD', 'SRANDMEMBER',
        'ZRANGE', 'ZREVRANGE', 'ZRANGEBYSCORE', 'ZSCORE', 'ZCARD', 'ZRANK', 'ZREVRANK',
        'XRANGE', 'XREVRANGE', 'XLEN', 'XINFO', 'XREAD',
        'TYPE', 'TTL', 'PTTL', 'EXISTS', 'DBSIZE', 'PING', 'ECHO', 'INFO', 'SLOWLOG', 'CLUSTER',
        'GEOPOS', 'GEODIST', 'GEOSEARCH', 'BITCOUNT', 'GETBIT',
        'JSON.GET', 'JSON.MGET', 'JSON.TYPE', 'JSON.OBJKEYS', 'JSON.ARRLEN', 'JSON.STRLEN',
        'FT.SEARCH', 'FT.INFO', 'FT._LIST', 'TS.RANGE', 'BF.EXISTS',
      ].includes(head)
    ) {
      return 'query';
    }
    if (head === 'CLIENT' && sub === 'LIST') return 'query';
    if ((head === 'MEMORY' || head === 'OBJECT') && (sub === 'USAGE' || sub === 'ENCODING' || sub === 'STATS' || sub === 'DOCTOR')) return 'query';
    if (head === 'CONFIG' && sub === 'GET') return 'query';
    if (head === 'ACL' && (sub === 'LIST' || sub === 'WHOAMI' || sub === 'USERS')) return 'query';
    if (['FLUSHDB', 'FLUSHALL', 'SWAPDB', 'SHUTDOWN', 'CONFIG', 'ACL'].includes(head)) return 'ddl';
    if (head) return 'write';
    return 'other';
  }
  const tokens = tokenizeSQL(stmt, dialect);
  const head = tokens[0]?.upper ?? '';
  if (head === 'WITH') {
    let mainVerb = '';
    for (let i = 1; i < tokens.length; i++) {
      const t = tokens[i];
      if (['INSERT', 'UPDATE', 'DELETE', 'MERGE', 'REPLACE'].includes(t.upper)) {
        return 'write';
      }
      if (t.depth === 0 && ['SELECT', 'VALUES', 'TABLE', 'SHOW', 'EXPLAIN', 'CREATE', 'ALTER', 'DROP'].includes(t.upper)) {
        mainVerb = t.upper;
      }
    }
    if (['CREATE', 'ALTER', 'DROP'].includes(mainVerb)) return 'ddl';
    return 'query';
  }
  if (['SELECT', 'WITH', 'SHOW', 'EXPLAIN', 'DESC', 'DESCRIBE', 'VALUES', 'TABLE'].includes(head)) return 'query';
  if (head === 'PRAGMA') {
    const hasTopAssign = tokens.some((t) => t.depth === 0 && t.upper === '=');
    return hasTopAssign ? 'write' : 'query';
  }
  if (['UPDATE', 'DELETE', 'INSERT', 'REPLACE', 'MERGE', 'ANALYZE'].includes(head)) return 'write';
  if (['CREATE', 'ALTER', 'DROP', 'TRUNCATE', 'RENAME', 'GRANT', 'REVOKE', 'VACUUM', 'REINDEX', 'ATTACH', 'DETACH'].includes(head)) return 'ddl';
  return 'other';
}

/**
 * Depth-aware check: true for top-level UPDATE / DELETE or WITH-CTE data-modifying
 * UPDATE / DELETE that have NO WHERE clause at their corresponding paren depth.
 */
export function isUnboundedWrite(stmt: string, dialect: Dialect = 'mysql'): boolean {
  if (dialect === 'mongodb') {
    const clean = stmt.replace(/\/\/[^\n]*/g, ' ').replace(/\/\*[\s\S]*?\*\//g, ' ');
    return /\.\s*(?:updateMany|deleteMany)\s*\(\s*\{\s*\}\s*(?:,|\))/.test(clean);
  }
  if (dialect === 'redis') {
    const parts = tokenizeRedisArgs(stmt);
    const head = (parts[0] ?? '').toUpperCase();
    return ['FLUSHDB', 'FLUSHALL', 'SWAPDB', 'KEYS'].includes(head);
  }
  const tokens = tokenizeSQL(stmt, dialect);
  if (!tokens.length) return false;
  const activeWriteAtDepth = new Map<number, { hasWhere: boolean }>();
  let prevDepth = 0;

  for (const t of tokens) {
    if (t.depth < prevDepth) {
      for (let d = prevDepth; d > t.depth; d--) {
        const w = activeWriteAtDepth.get(d);
        if (w && !w.hasWhere) return true;
        activeWriteAtDepth.delete(d);
      }
    }
    prevDepth = t.depth;

    if (t.upper === 'UPDATE' || t.upper === 'DELETE') {
      if (!activeWriteAtDepth.has(t.depth)) {
        activeWriteAtDepth.set(t.depth, { hasWhere: false });
      }
    } else if (t.upper === 'WHERE') {
      const w = activeWriteAtDepth.get(t.depth);
      if (w) w.hasWhere = true;
    } else if (t.depth >= 1 && (t.upper === 'SELECT' || t.upper === 'INSERT' || t.upper === 'MERGE')) {
      const w = activeWriteAtDepth.get(t.depth);
      if (w && !w.hasWhere) return true;
      activeWriteAtDepth.delete(t.depth);
    }
  }

  for (const w of activeWriteAtDepth.values()) {
    if (!w.hasWhere) return true;
  }
  return false;
}

const SQL_NON_ALIAS_KEYWORDS = new Set([
  'WHERE', 'SET', 'JOIN', 'INNER', 'LEFT', 'RIGHT', 'FULL', 'OUTER', 'CROSS', 'NATURAL',
  'STRAIGHT_JOIN', 'ON', 'USING', 'GROUP', 'ORDER', 'LIMIT', 'OFFSET', 'HAVING', 'UNION',
  'INTERSECT', 'EXCEPT', 'VALUES', 'SELECT', 'FETCH', 'FOR', 'WINDOW', 'LOCK', 'RETURNING',
  'INTO', 'AS', 'AND', 'OR', 'NOT', 'NULL', 'TRUE', 'FALSE', 'FORCE', 'USE', 'IGNORE',
]);

interface LexToken {
  kind: 'word' | 'quoted' | 'string' | 'number' | 'op' | 'paren_l' | 'paren_r' | 'comma' | 'dot' | 'semi';
  text: string;
  upper: string;
  start: number;
  end: number;
}

const FUNC_LIKE_OPENERS_EXCLUDED = new Set([
  'SELECT', 'DISTINCT', 'ALL', 'WHERE', 'AND', 'OR', 'NOT', 'XOR', 'FROM', 'JOIN',
  'INNER', 'LEFT', 'RIGHT', 'FULL', 'OUTER', 'CROSS', 'ON', 'USING', 'HAVING', 'SET',
  'VALUES', 'IN', 'EXISTS', 'ANY', 'SOME', 'UNION', 'INTERSECT', 'EXCEPT', 'WITH',
  'AS', 'CASE', 'WHEN', 'THEN', 'ELSE', 'INTO', 'OVER', 'FILTER', 'WITHIN',
]);

function tokenizeForRefs(stmt: string, dialect: Dialect = 'mysql'): LexToken[] {
  const tokens: LexToken[] = [];
  let i = 0;
  const n = stmt.length;
  while (i < n) {
    const c = stmt[i];
    const next = stmt[i + 1];
    if (/\s/.test(c)) {
      i++;
    } else if (c === '-' && next === '-') {
      const nl = stmt.indexOf('\n', i);
      i = nl === -1 ? n : nl + 1;
    } else if (c === '#' && isMySQLDialect(dialect) && /(^|\n)[ \t]*$/.test(stmt.slice(Math.max(0, i - 200), i))) {
      const nl = stmt.indexOf('\n', i);
      i = nl === -1 ? n : nl + 1;
    } else if (c === '/' && next === '*') {
      const end = stmt.indexOf('*/', i + 2);
      i = end === -1 ? n : end + 2;
    } else if (c === "'") {
      const end = skipQuoted(stmt, i, "'", dialect);
      tokens.push({ kind: 'string', text: stmt.slice(i, end), upper: '', start: i, end });
      i = end;
    } else if (c === '"') {
      const end = skipQuoted(stmt, i, '"', dialect);
      if (isMySQLDialect(dialect)) {
        tokens.push({ kind: 'string', text: stmt.slice(i, end), upper: '', start: i, end });
      } else {
        const inner = stmt.slice(i + 1, end > i + 1 && stmt[end - 1] === '"' ? end - 1 : end).replace(/""/g, '"');
        tokens.push({ kind: 'quoted', text: inner, upper: inner.toUpperCase(), start: i, end });
      }
      i = end;
    } else if (c === '`') {
      const end = skipQuoted(stmt, i, '`', dialect);
      const inner = stmt.slice(i + 1, end > i + 1 && stmt[end - 1] === '`' ? end - 1 : end).replace(/``/g, '`');
      tokens.push({ kind: 'quoted', text: inner, upper: inner.toUpperCase(), start: i, end });
      i = end;
    } else if (c === '$' && dialect === 'postgres') {
      const jumped = skipDollarQuoted(stmt, i);
      if (jumped > i) {
        tokens.push({ kind: 'string', text: stmt.slice(i, jumped), upper: '', start: i, end: jumped });
        i = jumped;
      } else {
        i++;
      }
    } else if (c === '(') {
      tokens.push({ kind: 'paren_l', text: '(', upper: '(', start: i, end: i + 1 });
      i++;
    } else if (c === ')') {
      tokens.push({ kind: 'paren_r', text: ')', upper: ')', start: i, end: i + 1 });
      i++;
    } else if (c === ',') {
      tokens.push({ kind: 'comma', text: ',', upper: ',', start: i, end: i + 1 });
      i++;
    } else if (c === '.') {
      tokens.push({ kind: 'dot', text: '.', upper: '.', start: i, end: i + 1 });
      i++;
    } else if (c === ';') {
      tokens.push({ kind: 'semi', text: ';', upper: ';', start: i, end: i + 1 });
      i++;
    } else if (c === '@' && /[A-Za-z_]/.test(next ?? '')) {
      let j = i + 2;
      while (j < n && /[A-Za-z0-9_]/.test(stmt[j])) j++;
      const text = stmt.slice(i, j);
      tokens.push({ kind: 'word', text, upper: text.toUpperCase(), start: i, end: j });
      i = j;
    } else if (/[A-Za-z_]/.test(c)) {
      let j = i + 1;
      while (j < n && /[A-Za-z0-9_]/.test(stmt[j])) j++;
      const text = stmt.slice(i, j);
      tokens.push({ kind: 'word', text, upper: text.toUpperCase(), start: i, end: j });
      i = j;
    } else if (/[0-9]/.test(c)) {
      let j = i + 1;
      while (j < n && /[0-9.]/.test(stmt[j])) j++;
      const text = stmt.slice(i, j);
      tokens.push({ kind: 'number', text, upper: text, start: i, end: j });
      i = j;
    } else if ('=!<>+-*/%'.includes(c)) {
      let j = i + 1;
      if (j < n && ((c === '<' && (stmt[j] === '=' || stmt[j] === '>')) || ((c === '>' || c === '!' || c === '=') && stmt[j] === '='))) {
        j++;
      }
      const text = stmt.slice(i, j);
      tokens.push({ kind: 'op', text, upper: text, start: i, end: j });
      i = j;
    } else {
      i++;
    }
  }
  return tokens;
}

function readQualifiedTableName(tokens: LexToken[], idx: number): { name: string; nextIdx: number } | null {
  const first = tokens[idx];
  if (!first) return null;
  if (first.kind !== 'quoted' && !(first.kind === 'word' && (first.text.startsWith('@') || !SQL_NON_ALIAS_KEYWORDS.has(first.upper)))) {
    return null;
  }
  let name = first.text;
  let k = idx + 1;
  while (k + 1 < tokens.length && tokens[k].kind === 'dot' && (tokens[k + 1].kind === 'word' || tokens[k + 1].kind === 'quoted')) {
    name = tokens[k + 1].text;
    k += 2;
  }
  return { name, nextIdx: k };
}

function extractTableAndAliasInfo(stmt: string, dialect: Dialect = 'mysql'): { tables: string[]; aliases: Record<string, string> } {
  const tokens = tokenizeForRefs(stmt, dialect);
  const tables: string[] = [];
  const aliases: Record<string, string> = {};
  const parenFuncStack: boolean[] = [];
  let inFromList = false;

  const pushTable = (name: string) => {
    if (name && !tables.includes(name)) tables.push(name);
  };

  const tryReadTableWithAlias = (startIdx: number, allowAlias: boolean): number => {
    const res = readQualifiedTableName(tokens, startIdx);
    if (!res) return startIdx;
    pushTable(res.name);
    let k = res.nextIdx;
    if (allowAlias && k < tokens.length) {
      if (tokens[k].kind === 'word' && tokens[k].upper === 'AS') {
        const aliasTok = tokens[k + 1];
        if (aliasTok && (aliasTok.kind === 'word' || aliasTok.kind === 'quoted')) {
          aliases[aliasTok.text.toLowerCase()] = res.name;
          k += 2;
        }
      } else {
        const nextTok = tokens[k];
        if (
          nextTok.kind === 'quoted' ||
          (nextTok.kind === 'word' && !nextTok.text.startsWith('@') && !SQL_NON_ALIAS_KEYWORDS.has(nextTok.upper))
        ) {
          aliases[nextTok.text.toLowerCase()] = res.name;
          k += 1;
        }
      }
    }
    return k;
  };

  for (let i = 0; i < tokens.length; i++) {
    const t = tokens[i];
    if (t.kind === 'paren_l') {
      const prev = tokens[i - 1];
      const isFunc = Boolean(prev && prev.kind === 'word' && !FUNC_LIKE_OPENERS_EXCLUDED.has(prev.upper));
      parenFuncStack.push(isFunc);
      inFromList = false;
      continue;
    }
    if (t.kind === 'paren_r') {
      parenFuncStack.pop();
      inFromList = false;
      continue;
    }
    if (t.kind !== 'word') {
      if (t.kind === 'comma' && inFromList) {
        const nextIdx = tryReadTableWithAlias(i + 1, true);
        if (nextIdx > i + 1) i = nextIdx - 1;
      } else if (t.kind !== 'comma') {
        inFromList = false;
      }
      continue;
    }

    const inFuncArgs = parenFuncStack[parenFuncStack.length - 1] === true;
    const prev = tokens[i - 1];
    const u = t.upper;

    if (u === 'SELECT' || u === 'WITH' || u === 'VALUES') {
      if (parenFuncStack.length > 0 && prev?.kind === 'paren_l') {
        parenFuncStack[parenFuncStack.length - 1] = false;
      }
      inFromList = false;
      continue;
    }

    if (u === 'FROM') {
      if (inFuncArgs) continue;
      inFromList = true;
      const nextIdx = tryReadTableWithAlias(i + 1, true);
      if (nextIdx > i + 1) i = nextIdx - 1;
      continue;
    }

    if (u === 'JOIN') {
      inFromList = false;
      const nextIdx = tryReadTableWithAlias(i + 1, true);
      if (nextIdx > i + 1) i = nextIdx - 1;
      continue;
    }

    if (u === 'UPDATE') {
      if (prev && prev.kind === 'word' && (prev.upper === 'KEY' || prev.upper === 'DO' || prev.upper === 'FOR')) {
        inFromList = false;
        continue;
      }
      inFromList = true;
      const nextIdx = tryReadTableWithAlias(i + 1, true);
      if (nextIdx > i + 1) i = nextIdx - 1;
      continue;
    }

    if (u === 'INTO') {
      inFromList = false;
      const nextIdx = tryReadTableWithAlias(i + 1, false);
      if (nextIdx > i + 1) i = nextIdx - 1;
      continue;
    }

    if (u === 'TABLE' && prev?.kind === 'word' && ['ALTER', 'DROP', 'TRUNCATE', 'RENAME', 'ANALYZE', 'OPTIMIZE', 'CHECK', 'CREATE'].includes(prev.upper)) {
      inFromList = false;
      let targetIdx = i + 1;
      if (tokens[targetIdx]?.upper === 'IF' && tokens[targetIdx + 1]?.upper === 'NOT' && tokens[targetIdx + 2]?.upper === 'EXISTS') {
        targetIdx += 3;
      } else if (tokens[targetIdx]?.upper === 'IF' && tokens[targetIdx + 1]?.upper === 'EXISTS') {
        targetIdx += 2;
      }
      const nextIdx = tryReadTableWithAlias(targetIdx, false);
      if (nextIdx > targetIdx) i = nextIdx - 1;
      continue;
    }

    if ((u === 'DESC' || u === 'DESCRIBE') && i === 0) {
      inFromList = false;
      const nextIdx = tryReadTableWithAlias(i + 1, false);
      if (nextIdx > i + 1) i = nextIdx - 1;
      continue;
    }

    if (SQL_NON_ALIAS_KEYWORDS.has(u)) {
      inFromList = false;
    }
  }

  return { tables, aliases };
}

/** Table references after FROM / JOIN / UPDATE / INTO / ALTER TABLE / leading DESC, unquoted and without schema prefix. */
export function referencedTables(stmt: string, dialect: Dialect = 'mysql'): string[] {
  return extractTableAndAliasInfo(stmt, dialect).tables;
}

/** Maps table aliases (e.g. `FROM @biz_detail_log AS t` or `JOIN orders_001 o`) to table names. */
export function tableAliases(stmt: string, dialect: Dialect = 'mysql'): Record<string, string> {
  return extractTableAndAliasInfo(stmt, dialect).aliases;
}

export type SqlCompletionRole =
  | 'none'
  | 'shard_hint'
  | 'table'
  | 'column_only'
  | 'expression'
  | 'keyword'
  | 'alias_def';

export interface SqlCompletionContext {
  role: SqlCompletionRole;
  inQuotedIdent: boolean;
  afterTableTarget: boolean;
  hintUsedParams?: string[];
}

type ClauseScopeKind =
  | 'START'
  | 'SELECT'
  | 'FROM'
  | 'WHERE'
  | 'ON'
  | 'SET'
  | 'GROUP_BY'
  | 'HAVING'
  | 'ORDER_BY'
  | 'LIMIT'
  | 'VALUES'
  | 'UPDATE'
  | 'INSERT'
  | 'INSERT_COLS'
  | 'INDEX_COLS'
  | 'DDL_TABLE'
  | 'ALTER_TABLE'
  | 'CREATE_INDEX'
  | 'FUNC_ARGS';

interface ParenScopeFrame {
  clause: ClauseScopeKind;
  isFuncArgs: boolean;
  funcName: string;
  tokens: LexToken[];
}

const EXPR_CLAUSE_SET = new Set<ClauseScopeKind>([
  'SELECT',
  'WHERE',
  'ON',
  'SET',
  'GROUP_BY',
  'HAVING',
  'ORDER_BY',
  'VALUES',
  'FUNC_ARGS',
]);

const EXPR_PREFIX_KEYWORDS = new Set([
  'SELECT', 'DISTINCT', 'ALL', 'WHERE', 'AND', 'OR', 'NOT', 'XOR',
  'ON', 'HAVING', 'SET', 'BY', 'CASE', 'WHEN', 'THEN', 'ELSE',
  'BETWEEN', 'LIKE', 'ILIKE', 'RLIKE', 'REGEXP', 'RETURNING', 'VALUES',
]);

const DDL_TABLE_OPENERS = new Set(['DROP', 'TRUNCATE', 'RENAME', 'ANALYZE', 'OPTIMIZE', 'CHECK', 'CREATE']);

function scanLexicalBoundary(
  stmtText: string,
  cursorOffset: number,
  dialect: Dialect
): { blocked: boolean; inQuotedIdent: boolean; openQuoteIdx: number; shardHintBody: string | null } {
  let i = 0;
  const end = Math.min(cursorOffset, stmtText.length);
  while (i < end) {
    const c = stmtText[i];
    const next = stmtText[i + 1];
    if (c === '-' && next === '-') {
      const nl = stmtText.indexOf('\n', i);
      if (nl === -1 || nl >= end) return { blocked: true, inQuotedIdent: false, openQuoteIdx: -1, shardHintBody: null };
      i = nl + 1;
    } else if (c === '#' && isMySQLDialect(dialect) && /(^|\n)[ \t]*$/.test(stmtText.slice(Math.max(0, i - 200), i))) {
      const nl = stmtText.indexOf('\n', i);
      if (nl === -1 || nl >= end) return { blocked: true, inQuotedIdent: false, openQuoteIdx: -1, shardHintBody: null };
      i = nl + 1;
    } else if (c === '/' && next === '*') {
      const close = stmtText.indexOf('*/', i + 2);
      if (close === -1 || close + 2 > end) {
        const inside = stmtText.slice(i, end);
        const m = /^\/\*\+\s*SHARD\s*\(([\s\S]*)$/i.exec(inside);
        if (m) {
          return { blocked: false, inQuotedIdent: false, openQuoteIdx: -1, shardHintBody: m[1] };
        }
        return { blocked: true, inQuotedIdent: false, openQuoteIdx: -1, shardHintBody: null };
      }
      i = close + 2;
    } else if (c === "'") {
      const close = findQuoteClose(stmtText, i, "'", dialect);
      if (close === -1 || close > end) return { blocked: true, inQuotedIdent: false, openQuoteIdx: -1, shardHintBody: null };
      i = close;
    } else if (c === '"') {
      const close = findQuoteClose(stmtText, i, '"', dialect);
      if (close === -1 || close > end) {
        if (isMySQLDialect(dialect)) return { blocked: true, inQuotedIdent: false, openQuoteIdx: -1, shardHintBody: null };
        return { blocked: false, inQuotedIdent: true, openQuoteIdx: i, shardHintBody: null };
      }
      i = close;
    } else if (c === '`') {
      const close = findQuoteClose(stmtText, i, '`', dialect);
      if (close === -1 || close > end) {
        return { blocked: false, inQuotedIdent: true, openQuoteIdx: i, shardHintBody: null };
      }
      i = close;
    } else if (c === '$' && dialect === 'postgres') {
      let j = i + 1;
      while (j < end && /[A-Za-z0-9_]/.test(stmtText[j])) j++;
      if (j < stmtText.length && stmtText[j] === '$') {
        const tag = stmtText.slice(i, j + 1);
        const close = stmtText.indexOf(tag, j + 1);
        if (close === -1 || close + tag.length > end) {
          return { blocked: true, inQuotedIdent: false, openQuoteIdx: -1, shardHintBody: null };
        }
        i = close + tag.length;
      } else {
        i++;
      }
    } else {
      i++;
    }
  }
  return { blocked: false, inQuotedIdent: false, openQuoteIdx: -1, shardHintBody: null };
}

function findQuoteClose(text: string, i: number, q: string, dialect: Dialect): number {
  const backslashEscapes =
    isMySQLDialect(dialect)
      ? q !== '`'
      : dialect === 'postgres'
        ? q === "'" && i > 0 && (text[i - 1] === 'e' || text[i - 1] === 'E') && (i === 1 || !/[A-Za-z0-9_]/.test(text[i - 2]))
        : false;
  let j = i + 1;
  while (j < text.length) {
    if (backslashEscapes && text[j] === '\\') {
      j += 2;
      continue;
    }
    if (text[j] === q) {
      if (text[j + 1] === q) {
        j += 2;
        continue;
      }
      return j + 1;
    }
    j++;
  }
  return -1;
}

/**
 * Classifies the SQL syntactic position at `cursorOffset` inside a statement so
 * completion only proposes tables, columns, SHARD hint parameters, or keywords where valid.
 */
export function analyzeSqlCompletion(
  stmtText: string,
  cursorOffset: number,
  wordFromOffset: number,
  dialect: Dialect = 'mysql'
): SqlCompletionContext {
  const lex = scanLexicalBoundary(stmtText, cursorOffset, dialect);
  if (lex.blocked) {
    return { role: 'none', inQuotedIdent: false, afterTableTarget: false };
  }
  if (lex.shardHintBody !== null) {
    const parts = lex.shardHintBody.split(',');
    const lastPart = parts[parts.length - 1] ?? '';
    if (lastPart.includes('=')) {
      return { role: 'none', inQuotedIdent: false, afterTableTarget: false };
    }
    const hintUsedParams = parts
      .slice(0, -1)
      .map((p) => p.split('=')[0]?.trim() ?? '')
      .filter(Boolean);
    return { role: 'shard_hint', inQuotedIdent: false, afterTableTarget: false, hintUsedParams };
  }

  const inQuotedIdent = lex.inQuotedIdent;
  if (!inQuotedIdent) {
    const rawWord = stmtText.slice(wordFromOffset, cursorOffset);
    if (/^\d/.test(rawWord)) {
      return { role: 'none', inQuotedIdent: false, afterTableTarget: false };
    }
    if (wordFromOffset > 0 && stmtText[wordFromOffset - 1] === '.') {
      let k = wordFromOffset - 2;
      while (k >= 0 && /[0-9]/.test(stmtText[k])) k--;
      if (k < wordFromOffset - 2 && (k < 0 || !/[A-Za-z_@]/.test(stmtText[k]))) {
        return { role: 'none', inQuotedIdent: false, afterTableTarget: false };
      }
    }
  }

  const contextEnd = inQuotedIdent ? Math.min(lex.openQuoteIdx, wordFromOffset) : wordFromOffset;
  const prefix = stmtText.slice(0, Math.max(0, contextEnd));
  const tokens = tokenizeForRefs(prefix, dialect);

  const stack: ParenScopeFrame[] = [{ clause: 'START', isFuncArgs: false, funcName: '', tokens: [] }];
  let updateAsSetClause = false;

  const pushToken = (tok: LexToken) => {
    const top = stack[stack.length - 1];
    const prev1 = top.tokens[top.tokens.length - 1];
    const prev2 = top.tokens[top.tokens.length - 2];
    top.tokens.push(tok);

    if (tok.kind !== 'word') {
      updateAsSetClause = false;
      return;
    }
    const u = tok.upper;
    if (u === 'SELECT' || u === 'RETURNING') {
      top.clause = 'SELECT';
      top.isFuncArgs = false;
      updateAsSetClause = false;
    } else if (u === 'WITH') {
      top.clause = 'START';
      top.isFuncArgs = false;
      updateAsSetClause = false;
    } else if (u === 'FROM') {
      if (!top.isFuncArgs) {
        top.clause = 'FROM';
      }
      updateAsSetClause = false;
    } else if (u === 'WHERE') {
      top.clause = 'WHERE';
      updateAsSetClause = false;
    } else if (u === 'ON') {
      if (top.clause !== 'CREATE_INDEX') {
        top.clause = 'ON';
      }
      updateAsSetClause = false;
    } else if (u === 'SET') {
      top.clause = 'SET';
      updateAsSetClause = false;
    } else if (u === 'HAVING') {
      top.clause = 'HAVING';
      updateAsSetClause = false;
    } else if (u === 'VALUES') {
      top.clause = 'VALUES';
      top.isFuncArgs = false;
      updateAsSetClause = false;
    } else if (u === 'LIMIT' || u === 'OFFSET') {
      top.clause = 'LIMIT';
      updateAsSetClause = false;
    } else if (u === 'BY' && prev1?.kind === 'word' && prev1.upper === 'GROUP') {
      top.clause = 'GROUP_BY';
      updateAsSetClause = false;
    } else if (u === 'BY' && prev1?.kind === 'word' && prev1.upper === 'ORDER') {
      top.clause = 'ORDER_BY';
      updateAsSetClause = false;
    } else if (u === 'UPDATE') {
      if (prev1?.kind === 'word' && (prev1.upper === 'KEY' || prev1.upper === 'DO')) {
        top.clause = 'SET';
        updateAsSetClause = true;
      } else if (prev1?.kind === 'word' && prev1.upper === 'FOR') {
        updateAsSetClause = false;
      } else {
        top.clause = 'UPDATE';
        updateAsSetClause = false;
      }
    } else if (u === 'INSERT' || u === 'REPLACE') {
      top.clause = 'INSERT';
      updateAsSetClause = false;
    } else if (u === 'ALTER' && top.tokens.length === 1) {
      top.clause = 'ALTER_TABLE';
      updateAsSetClause = false;
    } else if (u === 'INDEX' && prev1?.kind === 'word' && (prev1.upper === 'CREATE' || prev1.upper === 'UNIQUE')) {
      top.clause = 'CREATE_INDEX';
      updateAsSetClause = false;
    } else if (u === 'TABLE' && prev1?.kind === 'word' && DDL_TABLE_OPENERS.has(prev1.upper)) {
      if (top.clause !== 'CREATE_INDEX' && top.clause !== 'ALTER_TABLE') {
        top.clause = 'DDL_TABLE';
      }
      updateAsSetClause = false;
    } else if (u === 'JOIN' || u === 'INTO') {
      top.clause = 'FROM';
      updateAsSetClause = false;
    } else if (u === 'USING') {
      if (prev1?.kind === 'word' && prev1.upper === 'FROM') {
        top.clause = 'FROM';
      } else if (top.clause === 'FROM') {
        // JOIN ... USING (col)
        top.clause = 'ON';
      }
      updateAsSetClause = false;
    } else if (u === 'EXISTS' && prev1?.kind === 'word' && prev1.upper === 'IF' && prev2?.kind === 'word' && prev2.upper === 'TABLE') {
      // keep DDL_TABLE / ALTER_TABLE
      updateAsSetClause = false;
    } else {
      updateAsSetClause = false;
    }
  };

  const keywordBeforeTarget = (arr: LexToken[]): LexToken | undefined => {
    let idx = arr.length - 1;
    if (idx < 0 || (arr[idx].kind !== 'word' && arr[idx].kind !== 'quoted')) return undefined;
    idx--;
    while (idx >= 1 && arr[idx].kind === 'dot' && (arr[idx - 1].kind === 'word' || arr[idx - 1].kind === 'quoted')) {
      idx -= 2;
    }
    return arr[idx];
  };

  for (const tok of tokens) {
    if (tok.kind === 'paren_l') {
      const parent = stack[stack.length - 1];
      const p1 = parent.tokens[parent.tokens.length - 1];
      const p2 = parent.tokens[parent.tokens.length - 2];
      const p3 = parent.tokens[parent.tokens.length - 3];
      const kwBeforeTbl = keywordBeforeTarget(parent.tokens);

      let nextClause: ClauseScopeKind = parent.clause;
      let isFuncArgs = false;
      let funcName = '';

      if ((parent.clause === 'INSERT' || parent.clause === 'FROM') && kwBeforeTbl?.kind === 'word' && kwBeforeTbl.upper === 'INTO') {
        nextClause = 'INSERT_COLS';
      } else if (parent.clause === 'CREATE_INDEX' && kwBeforeTbl?.kind === 'word' && kwBeforeTbl.upper === 'ON') {
        nextClause = 'INDEX_COLS';
      } else if (p1?.kind === 'word' && p1.upper === 'USING') {
        nextClause = 'INDEX_COLS';
      } else if (p1?.kind === 'word' && p1.upper === 'KEY' && p2?.kind === 'word' && (p2.upper === 'PRIMARY' || p2.upper === 'UNIQUE')) {
        nextClause = 'INDEX_COLS';
      } else if (p1?.kind === 'word' && p1.upper === 'INDEX' && (p2?.upper === 'CREATE' || p3?.upper === 'CREATE')) {
        nextClause = 'INDEX_COLS';
      } else if (p1?.kind === 'word' && !FUNC_LIKE_OPENERS_EXCLUDED.has(p1.upper)) {
        nextClause = 'FUNC_ARGS';
        isFuncArgs = true;
        funcName = p1.upper;
      }

      stack.push({ clause: nextClause, isFuncArgs, funcName, tokens: [] });
      updateAsSetClause = false;
    } else if (tok.kind === 'paren_r') {
      if (stack.length > 1) {
        const closed = stack.pop()!;
        const parent = stack[stack.length - 1];
        const firstTok = closed.tokens[0];
        parent.tokens.push({
          kind: 'word',
          text: '(...)',
          upper: 'PAREN_GROUP',
          start: firstTok?.start ?? tok.start,
          end: tok.end,
        });
      }
      updateAsSetClause = false;
    } else if (tok.kind === 'semi') {
      stack.length = 1;
      stack[0] = { clause: 'START', isFuncArgs: false, funcName: '', tokens: [] };
      updateAsSetClause = false;
    } else {
      pushToken(tok);
    }
  }

  const scope = stack[stack.length - 1];
  const prev1 = scope.tokens[scope.tokens.length - 1];
  const prev2 = scope.tokens[scope.tokens.length - 2];

  if (scope.clause === 'LIMIT') {
    return { role: 'none', inQuotedIdent, afterTableTarget: false };
  }

  if (prev1?.kind === 'word' && prev1.upper === 'WITH') {
    return { role: 'alias_def', inQuotedIdent, afterTableTarget: false };
  }

  if (prev1?.kind === 'word' && prev1.upper === 'AS') {
    if (scope.isFuncArgs && scope.funcName === 'CAST') {
      return { role: 'keyword', inQuotedIdent, afterTableTarget: false };
    }
    return { role: 'alias_def', inQuotedIdent, afterTableTarget: false };
  }

  if (prev1?.kind === 'word') {
    const p1u = prev1.upper;
    if (p1u === 'FROM' && !scope.isFuncArgs) {
      return { role: 'table', inQuotedIdent, afterTableTarget: false };
    }
    if (p1u === 'JOIN' || p1u === 'INTO' || p1u === 'TRUNCATE') {
      return { role: 'table', inQuotedIdent, afterTableTarget: false };
    }
    if (p1u === 'UPDATE' && scope.clause === 'UPDATE' && !updateAsSetClause) {
      return { role: 'table', inQuotedIdent, afterTableTarget: false };
    }
    if ((p1u === 'DESC' || p1u === 'DESCRIBE') && stack.length === 1 && scope.tokens.length === 1) {
      return { role: 'table', inQuotedIdent, afterTableTarget: false };
    }
    if (p1u === 'TABLE' && (scope.clause === 'DDL_TABLE' || scope.clause === 'ALTER_TABLE')) {
      return { role: 'table', inQuotedIdent, afterTableTarget: false };
    }
    if (p1u === 'EXISTS' && prev2?.kind === 'word' && prev2.upper === 'IF' && (scope.clause === 'DDL_TABLE' || scope.clause === 'ALTER_TABLE')) {
      return { role: 'table', inQuotedIdent, afterTableTarget: false };
    }
    if (p1u === 'ON' && scope.clause === 'CREATE_INDEX') {
      return { role: 'table', inQuotedIdent, afterTableTarget: false };
    }
  }

  if (prev1?.kind === 'comma' && (scope.clause === 'FROM' || scope.clause === 'UPDATE')) {
    return { role: 'table', inQuotedIdent, afterTableTarget: false };
  }

  if (scope.clause === 'INSERT_COLS' || scope.clause === 'INDEX_COLS') {
    if (!prev1 || prev1.kind === 'comma') {
      return { role: 'column_only', inQuotedIdent, afterTableTarget: false };
    }
    return { role: 'keyword', inQuotedIdent, afterTableTarget: false };
  }

  if (scope.clause === 'ALTER_TABLE' && prev1?.kind === 'word' && ['MODIFY', 'CHANGE', 'DROP', 'ALTER', 'COLUMN'].includes(prev1.upper)) {
    return { role: 'column_only', inQuotedIdent, afterTableTarget: false };
  }

  if (EXPR_CLAUSE_SET.has(scope.clause)) {
    if (!prev1 || prev1.kind === 'comma' || prev1.kind === 'op' || prev1.kind === 'dot') {
      return { role: 'expression', inQuotedIdent, afterTableTarget: false };
    }
    if (prev1.kind === 'word') {
      const p1u = prev1.upper;
      if (p1u === 'NOT') {
        const prev2IsValue = Boolean(
          prev2 &&
            (prev2.kind === 'quoted' ||
              prev2.kind === 'string' ||
              prev2.kind === 'number' ||
              (prev2.kind === 'word' && (prev2.upper === 'PAREN_GROUP' || !SQL_NON_ALIAS_KEYWORDS.has(prev2.upper))))
        );
        if (prev2IsValue) {
          return { role: 'keyword', inQuotedIdent, afterTableTarget: false };
        }
        return { role: 'expression', inQuotedIdent, afterTableTarget: false };
      }
      if (p1u === 'UPDATE' && updateAsSetClause) {
        return { role: 'expression', inQuotedIdent, afterTableTarget: false };
      }
      if (p1u === 'FROM' && scope.isFuncArgs) {
        return { role: 'expression', inQuotedIdent, afterTableTarget: false };
      }
      if (EXPR_PREFIX_KEYWORDS.has(p1u)) {
        return { role: 'expression', inQuotedIdent, afterTableTarget: false };
      }
    }
  }

  const afterTableTarget =
    (scope.clause === 'FROM' || scope.clause === 'UPDATE') &&
    Boolean(
      prev1 &&
        (prev1.kind === 'quoted' ||
          (prev1.kind === 'word' && prev1.upper !== 'FROM' && prev1.upper !== 'JOIN' && prev1.upper !== 'UPDATE' && prev1.upper !== 'PAREN_GROUP'))
    );

  return { role: 'keyword', inQuotedIdent, afterTableTarget };
}

export interface ShardHint {
  /** Offsets relative to the statement text. */
  from: number;
  to: number;
  params: Record<string, string>;
}

const HINT_RE = /\/\*\+\s*SHARD\s*\(([^)]*)\)\s*\*\//i;

export function parseShardHint(stmt: string): ShardHint | null {
  const m = HINT_RE.exec(stmt);
  if (!m) return null;
  const params: Record<string, string> = {};
  for (const part of m[1].split(',')) {
    const [k, ...rest] = part.split('=');
    const key = k?.trim();
    if (key) params[key] = rest.join('=').trim();
  }
  return { from: m.index, to: m.index + m[0].length, params };
}

export function buildShardHint(params: Record<string, string>, keepEmptyKeys?: string[]): string {
  const entries = keepEmptyKeys
    ? keepEmptyKeys.map((k) => [k, params[k] ?? ''] as const)
    : Object.entries(params).filter(([, v]) => v !== '');
  const body = entries.map(([k, v]) => `${k}=${v}`).join(', ');
  return `/*+ SHARD(${body}) */`;
}

/** Formats a routing value as an SQL literal according to its WhereBinding value type. */
export function formatBindingLiteral(val: string, binding?: WhereBinding): string {
  const trimmed = val.trim();
  if (!trimmed) return getT()('query.paramFillComment', { param: binding?.param ?? 'value' });
  if (binding?.type === 'number' && /^-?\d+(\.\d+)?$/.test(trimmed)) return trimmed;
  return `'${trimmed.replace(/'/g, "''")}'`;
}

function escapeRegExp(s: string): string {
  return s.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
}

const SINGLE_LIT_RE_SRC = `(?:'((?:''|\\\\.|[^'\\\\])*)'|"((?:""|[^"])*)"|([+-]?\\d+(?:\\.\\d+)?))`;
const SINGLE_LIT_FULL_RE = new RegExp(`^\\s*${SINGLE_LIT_RE_SRC}\\s*$`);

function decodeMatchedLit(singleQ?: string, doubleQ?: string, num?: string): string {
  if (singleQ !== undefined) {
    return singleQ.replace(/''/g, "'").replace(/\\'/g, "'").replace(/\\\\/g, '\\').trim();
  }
  if (doubleQ !== undefined) {
    return doubleQ.replace(/""/g, '"').trim();
  }
  return (num ?? '').trim();
}

function splitTopLevelCSV(body: string): string[] {
  const out: string[] = [];
  let inSingle = false;
  let inDouble = false;
  let start = 0;
  for (let i = 0; i < body.length; i++) {
    const c = body[i];
    if (inSingle) {
      if (c === "'") {
        if (body[i + 1] === "'") {
          i++;
          continue;
        }
        inSingle = false;
      } else if (c === '\\' && i + 1 < body.length) {
        i++;
      }
      continue;
    }
    if (inDouble) {
      if (c === '"') {
        if (body[i + 1] === '"') {
          i++;
          continue;
        }
        inDouble = false;
      }
      continue;
    }
    if (c === "'") inSingle = true;
    else if (c === '"') inDouble = true;
    else if (c === ',') {
      out.push(body.slice(start, i).trim());
      start = i + 1;
    }
  }
  const tail = body.slice(start).trim();
  if (tail || out.length > 0) out.push(tail);
  return out;
}

function parsePureLiteralList(body: string): string | null {
  const items = splitTopLevelCSV(body);
  if (!items.length) return null;
  const vals: string[] = [];
  const seen = new Set<string>();
  for (const item of items) {
    const m = SINGLE_LIT_FULL_RE.exec(item);
    if (!m) return null;
    const v = decodeMatchedLit(m[1], m[2], m[3]);
    if (!v) return null;
    if (!seen.has(v)) {
      seen.add(v);
      vals.push(v);
    }
  }
  return vals.join('|');
}

function extractLikePrefixValue(pat: string): string {
  if (!pat) return '';
  let prefix = '';
  let hasWildcard = false;
  for (let i = 0; i < pat.length; i++) {
    const c = pat[i];
    if (c === '\\' && i + 1 < pat.length && (pat[i + 1] === '%' || pat[i + 1] === '_' || pat[i + 1] === '\\')) {
      prefix += pat[i + 1];
      i++;
      continue;
    }
    if (c === '%' || c === '_') {
      hasWildcard = true;
      break;
    }
    prefix += c;
  }
  if (!hasWildcard) return prefix;
  if (!prefix) return '';
  return `${prefix}*`;
}

function splitSafeWhereConjuncts(clause: string): string[] | null {
  const conjuncts: string[] = [];
  let cur = '';
  let depth = 0;
  let inSingle = false;
  let inDouble = false;
  let inBacktick = false;
  let prevWord = '';
  let inBetween = false;

  const flush = () => {
    const s = cur.trim();
    cur = '';
    if (s) conjuncts.push(s);
    prevWord = '';
    inBetween = false;
  };

  for (let i = 0; i < clause.length; ) {
    const c = clause[i];
    if (inSingle) {
      if (depth <= 1) cur += c;
      if (c === "'") {
        if (clause[i + 1] === "'") {
          if (depth <= 1) cur += "'";
          i += 2;
          continue;
        }
        inSingle = false;
      } else if (c === '\\' && i + 1 < clause.length) {
        if (depth <= 1) cur += clause[i + 1];
        i += 2;
        continue;
      }
      i++;
      continue;
    }
    if (inDouble) {
      if (depth <= 1) cur += c;
      if (c === '"') {
        if (clause[i + 1] === '"') {
          if (depth <= 1) cur += '"';
          i += 2;
          continue;
        }
        inDouble = false;
      }
      i++;
      continue;
    }
    if (inBacktick) {
      if (depth <= 1) cur += c;
      if (c === '`') {
        if (clause[i + 1] === '`') {
          if (depth <= 1) cur += '`';
          i += 2;
          continue;
        }
        inBacktick = false;
      }
      i++;
      continue;
    }

    if (c === "'") {
      inSingle = true;
      if (depth <= 1) cur += c;
      i++;
      continue;
    }
    if (c === '"') {
      inDouble = true;
      if (depth <= 1) cur += c;
      i++;
      continue;
    }
    if (c === '`') {
      inBacktick = true;
      if (depth <= 1) cur += c;
      i++;
      continue;
    }
    if (c === '(') {
      if (depth <= 1) cur += ' (';
      depth++;
      i++;
      continue;
    }
    if (c === ')') {
      if (depth > 0) {
        depth--;
        if (depth <= 1) cur += ') ';
      }
      i++;
      continue;
    }
    if (depth > 1) {
      i++;
      continue;
    }
    if (depth === 1) {
      cur += c;
      i++;
      continue;
    }
    if (/[A-Za-z_]/.test(c)) {
      let j = i + 1;
      while (j < clause.length && /[A-Za-z0-9_]/.test(clause[j])) j++;
      const raw = clause.slice(i, j);
      const word = raw.toUpperCase();
      if (word === 'OR') return null;
      if (word === 'NOT' && prevWord !== 'IS') return null;
      if (word === 'BETWEEN') {
        inBetween = true;
        cur += raw;
        prevWord = word;
        i = j;
        continue;
      }
      if (word === 'AND') {
        if (inBetween) {
          inBetween = false;
          cur += raw;
          prevWord = word;
          i = j;
          continue;
        }
        flush();
        i = j;
        continue;
      }
      cur += raw;
      prevWord = word;
      i = j;
      continue;
    }
    cur += c;
    i++;
  }
  flush();
  return conjuncts;
}

/** Extracts top-level WHERE literal values matching the rule's WhereBindings (supporting =, IN, BETWEEN, >=/<=, and prefix LIKE). */
export function extractWhereParams(stmt: string, bindings: WhereBinding[], dialect: Dialect = 'mysql'): Record<string, string> {
  if (!bindings.length) return {};
  const code = stripComments(stmt);
  const tokens = tokenizeSQL(code, dialect);
  let whereIdx = -1;
  let endIdx = code.length;
  for (const t of tokens) {
    if (t.depth !== 0) continue;
    if (whereIdx < 0 && t.upper === 'WHERE') {
      whereIdx = t.end;
    } else if (
      whereIdx >= 0 &&
      ['GROUP', 'ORDER', 'HAVING', 'LIMIT', 'OFFSET', 'FETCH', 'UNION', 'INTERSECT', 'EXCEPT', 'FOR', 'WINDOW', 'LOCK'].includes(t.upper)
    ) {
      endIdx = t.start;
      break;
    }
  }
  if (whereIdx < 0) return {};
  const conjuncts = splitSafeWhereConjuncts(code.slice(whereIdx, endIdx));
  if (!conjuncts || !conjuncts.length) return {};
  const out: Record<string, string> = {};
  for (const b of bindings) {
    const col = b.column || b.param;
    const op = (b.op || '=').trim();
    const qCol = escapeRegExp(col);
    const colPrefix = `^\\s*(?:[A-Za-z_]\\w*\\.)?(?:\`${qCol}\`|\"${qCol}\"|${qCol}\\b)`;

    if (op !== '=') {
      const reOp = new RegExp(`${colPrefix}\\s*${escapeRegExp(op)}\\s*${SINGLE_LIT_RE_SRC}\\s*$`, 'i');
      let matched = '';
      for (const conj of conjuncts) {
        const m = reOp.exec(conj);
        if (m) {
          matched = decodeMatchedLit(m[1], m[2], m[3]);
          if (matched) break;
        }
      }
      if (!matched && (op === '>=' || op === '<=')) {
        const reBet = new RegExp(`${colPrefix}\\s+BETWEEN\\s+${SINGLE_LIT_RE_SRC}\\s+AND\\s+${SINGLE_LIT_RE_SRC}\\s*$`, 'i');
        for (const conj of conjuncts) {
          const m = reBet.exec(conj);
          if (m) {
            matched = op === '>=' ? decodeMatchedLit(m[1], m[2], m[3]) : decodeMatchedLit(m[4], m[5], m[6]);
            if (matched) break;
          }
        }
      }
      if (matched) out[b.param] = matched;
      continue;
    }

    const reEq = new RegExp(`${colPrefix}\\s*=\\s*${SINGLE_LIT_RE_SRC}\\s*$`, 'i');
    const reIn = new RegExp(`${colPrefix}\\s+IN\\s*\\(([^()]*)\\)\\s*$`, 'i');
    const reBetween = new RegExp(`${colPrefix}\\s+BETWEEN\\s+${SINGLE_LIT_RE_SRC}\\s+AND\\s+${SINGLE_LIT_RE_SRC}\\s*$`, 'i');
    const reGe = new RegExp(`${colPrefix}\\s*>=\\s*${SINGLE_LIT_RE_SRC}\\s*$`, 'i');
    const reGt = new RegExp(`${colPrefix}\\s*>\\s*${SINGLE_LIT_RE_SRC}\\s*$`, 'i');
    const reLe = new RegExp(`${colPrefix}\\s*<=\\s*${SINGLE_LIT_RE_SRC}\\s*$`, 'i');
    const reLt = new RegExp(`${colPrefix}\\s*<\\s*${SINGLE_LIT_RE_SRC}\\s*$`, 'i');
    const reLike = new RegExp(`${colPrefix}\\s+I?LIKE\\s+${SINGLE_LIT_RE_SRC}\\s*$`, 'i');

    let exactVal = '';
    let inVal = '';
    let lowerVal = '';
    let upperVal = '';
    let likeVal = '';

    for (const conj of conjuncts) {
      let m = reEq.exec(conj);
      if (m) {
        const v = decodeMatchedLit(m[1], m[2], m[3]);
        if (v) {
          exactVal = v;
          break;
        }
      }
      m = reIn.exec(conj);
      if (m) {
        const list = parsePureLiteralList(m[1]);
        if (list) {
          inVal = list;
          continue;
        }
      }
      m = reBetween.exec(conj);
      if (m) {
        const lo = decodeMatchedLit(m[1], m[2], m[3]);
        const hi = decodeMatchedLit(m[4], m[5], m[6]);
        if (lo && hi) {
          lowerVal = lo;
          upperVal = hi;
          continue;
        }
      }
      m = reGe.exec(conj);
      if (m) {
        const v = decodeMatchedLit(m[1], m[2], m[3]);
        if (v) {
          lowerVal = v;
          continue;
        }
      }
      m = reGt.exec(conj);
      if (m) {
        const v = decodeMatchedLit(m[1], m[2], m[3]);
        if (v && !lowerVal) {
          lowerVal = v;
          continue;
        }
      }
      m = reLe.exec(conj);
      if (m) {
        const v = decodeMatchedLit(m[1], m[2], m[3]);
        if (v) {
          upperVal = v;
          continue;
        }
      }
      m = reLt.exec(conj);
      if (m) {
        const v = decodeMatchedLit(m[1], m[2], m[3]);
        if (v && !upperVal) {
          upperVal = v;
          continue;
        }
      }
      m = reLike.exec(conj);
      if (m && (m[1] !== undefined || m[2] !== undefined)) {
        const pat = decodeMatchedLit(m[1], m[2]);
        const lv = extractLikePrefixValue(pat);
        if (lv) likeVal = lv;
      }
    }

    if (exactVal) out[b.param] = exactVal;
    else if (inVal) out[b.param] = inVal;
    else if (lowerVal && upperVal) out[b.param] = `${lowerVal}..${upperVal}`;
    else if ((lowerVal || upperVal) && b.type === 'date') out[b.param] = `${lowerVal}..${upperVal}`;
    else if (likeVal) out[b.param] = likeVal;
  }
  return out;
}

export interface TextChange {
  from: number;
  to: number;
  insert: string;
}

/**
 * Computes minimal surgical edits for BOTH the `/*+ SHARD(...) *\/` hint AND matching bound WHERE literal(s),
 * instead of replacing the entire SQL statement (which would reset cursor or expand CodeMirror selection).
 */
export function computeRoutingChanges(
  stmtText: string,
  stmtFrom: number,
  paramOrder: string[],
  nextParams: Record<string, string>,
  bindings: WhereBinding[],
  changedParam?: string
): TextChange[] {
  const changes: TextChange[] = [];
  const hint = parseShardHint(stmtText);
  const hintKeys = paramOrder.filter((k) => (nextParams[k] ?? '') !== '' || (hint?.params && k in hint.params));
  const nextHint = buildShardHint(nextParams, hintKeys.length ? hintKeys : undefined);

  if (hint) {
    if (stmtText.slice(hint.from, hint.to) !== nextHint) {
      changes.push({ from: stmtFrom + hint.from, to: stmtFrom + hint.to, insert: nextHint });
    }
  } else {
    changes.push({ from: stmtFrom, to: stmtFrom, insert: `${nextHint}\n` });
  }

  const toSync = changedParam ? bindings.filter((b) => b.param === changedParam) : bindings;
  if (!toSync.length) return changes;

  const whereMatch = /\bWHERE\b/i.exec(stmtText);
  if (!whereMatch) return changes;

  const tailOffset = whereMatch.index;
  const tail = stmtText.slice(tailOffset);
  const singleValPat = `\\/\\*[^*]*\\*\\/|(?:${SINGLE_LIT_RE_SRC})(?:\\s*\\/\\*\\s*(?:填|fill\\b)[^*]*\\*\\/)?`;

  for (const b of toSync) {
    const col = b.column || b.param;
    const op = (b.op || '=').trim();
    const rawVal = (nextParams[b.param] ?? '').trim();
    const colAnchor = `((?:^|[\\s(])(?:[A-Za-z_]\\w*\\.)?[\`"]?${escapeRegExp(col)}[\`"]?)`;

    if (op === '=' && rawVal.includes('..')) {
      const [loRaw, hiRaw] = rawVal.split('..', 2);
      if (loRaw?.trim() && hiRaw?.trim()) {
        const nextRhs = ` BETWEEN ${formatBindingLiteral(loRaw, b)} AND ${formatBindingLiteral(hiRaw, b)}`;
        const reBetOrEq = new RegExp(
          `${colAnchor}(\\s+BETWEEN\\s+(?:${SINGLE_LIT_RE_SRC})\\s+AND\\s+(?:${SINGLE_LIT_RE_SRC})|\\s*=\\s*(?:${singleValPat}))`,
          'i'
        );
        const m = reBetOrEq.exec(tail);
        if (m && m[2] !== nextRhs) {
          const valStart = stmtFrom + tailOffset + m.index + m[1].length;
          changes.push({ from: valStart, to: valStart + m[2].length, insert: nextRhs });
        }
      }
      continue;
    }

    if (op === '=' && rawVal.includes('|')) {
      const parts = rawVal
        .split('|')
        .map((x) => x.trim())
        .filter(Boolean);
      if (parts.length > 0) {
        const nextRhs = ` IN (${parts.map((p) => formatBindingLiteral(p, b)).join(', ')})`;
        const reInOrEq = new RegExp(`${colAnchor}(\\s+IN\\s*\\([^()]*\\)|\\s*=\\s*(?:${singleValPat}))`, 'i');
        const m = reInOrEq.exec(tail);
        if (m && m[2] !== nextRhs) {
          const valStart = stmtFrom + tailOffset + m.index + m[1].length;
          changes.push({ from: valStart, to: valStart + m[2].length, insert: nextRhs });
        }
      }
      continue;
    }

    if (op === '=' && rawVal.length > 1 && (rawVal.endsWith('*') || rawVal.endsWith('%'))) {
      const pfx = rawVal.slice(0, -1).replace(/'/g, "''");
      const nextRhs = ` LIKE '${pfx}%'`;
      const reLikeOrEq = new RegExp(`${colAnchor}(\\s+I?LIKE\\s+(?:${SINGLE_LIT_RE_SRC})|\\s*=\\s*(?:${singleValPat}))`, 'i');
      const m = reLikeOrEq.exec(tail);
      if (m && m[2] !== nextRhs) {
        const valStart = stmtFrom + tailOffset + m.index + m[1].length;
        changes.push({ from: valStart, to: valStart + m[2].length, insert: nextRhs });
      }
      continue;
    }

    const lit = formatBindingLiteral(rawVal, b);
    if (op === '=') {
      const reAnySingle = new RegExp(
        `${colAnchor}(\\s*=\\s*(?:${singleValPat})|\\s+BETWEEN\\s+(?:${SINGLE_LIT_RE_SRC})\\s+AND\\s+(?:${SINGLE_LIT_RE_SRC})|\\s+IN\\s*\\([^()]*\\)|\\s+I?LIKE\\s+(?:${SINGLE_LIT_RE_SRC}))`,
        'i'
      );
      const m = reAnySingle.exec(tail);
      const nextRhs = ` = ${lit}`;
      if (m && m[2] !== nextRhs) {
        const valStart = stmtFrom + tailOffset + m.index + m[1].length;
        changes.push({ from: valStart, to: valStart + m[2].length, insert: nextRhs });
      }
      continue;
    }

    const re = new RegExp(
      `((?:^|[\\s(])(?:[A-Za-z_]\\w*\\.)?[\`"]?${escapeRegExp(col)}[\`"]?\\s*${escapeRegExp(op)}\\s*)(${singleValPat})`,
      'i'
    );
    const m = re.exec(tail);
    if (m && m[2] !== lit) {
      const valStart = stmtFrom + tailOffset + m.index + m[1].length;
      const valEnd = valStart + m[2].length;
      changes.push({ from: valStart, to: valEnd, insert: lit });
    }
  }

  // Sort ascending and drop any overlapping ranges defensively.
  changes.sort((a, b) => a.from - b.from || a.to - b.to);
  const clean: TextChange[] = [];
  let cursor = -1;
  for (const ch of changes) {
    if (ch.from < cursor) continue;
    clean.push(ch);
    cursor = ch.to;
  }
  return clean;
}

/**
 * Rewrites a `@logical` query into an explicit UNION ALL over its target shards.
 */
export function unionAllSQL(stmtText: string, logical: string, tables: string[], dialect: Dialect = 'mysql'): string {
  const body = stmtText.replace(HINT_RE, '').replace(/;\s*$/, '').trim();
  const tokens = tokenizeSQL(body, dialect);
  const hasGroup = tokens.some(
    (t, idx) => t.depth === 0 && t.upper === 'GROUP' && tokens[idx + 1]?.depth === 0 && tokens[idx + 1]?.upper === 'BY'
  );
  let cut = -1;
  for (let i = 0; i < tokens.length; i++) {
    const t = tokens[i];
    if (t.depth !== 0) continue;
    if (t.upper === 'UNION' || t.upper === 'INTERSECT' || t.upper === 'EXCEPT') {
      cut = -1;
    } else if (t.upper === 'ORDER' && tokens[i + 1]?.depth === 0 && tokens[i + 1]?.upper === 'BY') {
      if (cut < 0) cut = t.start;
    } else if (t.upper === 'LIMIT' || t.upper === 'OFFSET' || t.upper === 'FETCH') {
      if (cut < 0) cut = t.start;
    }
  }
  const inner = (cut >= 0 ? body.slice(0, cut) : body).trim();
  const tail = cut >= 0 ? body.slice(cut).trim() : '';
  const name = new RegExp(`${logical.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}\\b`, 'g');
  const branches = tables.map((t) => {
    let sel = inner.replace(name, t);
    if (!hasGroup) sel = sel.replace(/^SELECT\s+/i, `SELECT '${t}' AS _shard_table, `);
    const text = tail && !hasGroup ? `(${sel}\n ${tail}\n)` : `(${sel}\n)`;
    return text
      .split('\n')
      .map((l) => `  ${l}`)
      .join('\n');
  });
  const t = getT();
  const warn = hasGroup ? t('query.unionGroupByWarn') : '';
  return `${t('query.unionHeaderComment', { logical, count: tables.length })}${warn}SELECT *\nFROM (\n${branches.join('\n  UNION ALL\n')}\n) AS u${tail ? `\n${tail}` : ''};\n`;
}

/** First `@logical_table` used by the statement (outside strings and comments). */
export function logicalTableIn(stmt: string): string | null {
  const code = stripComments(stmt).replace(/'(?:[^']|'')*'/g, "''");
  const m = /(^|[^\w@])@([A-Za-z_]\w*)/.exec(code);
  return m ? `@${m[2]}` : null;
}

/**
 * Formats SQL with sql-formatter. `@logical` names are swapped for placeholders
 * first: PostgreSQL treats `@` as an operator and would split them.
 */
export function formatSQL(text: string, dialect: Dialect): string {
  if (dialect === 'redis') {
    return text
      .split(/\r?\n/)
      .map((line) => {
        const trimmed = line.trim();
        if (!trimmed || trimmed.startsWith('#') || trimmed.startsWith('--') || trimmed.startsWith('//')) {
          return line.trimEnd();
        }
        const m = /^([A-Za-z0-9_.:-]+)(.*)$/.exec(trimmed);
        return m ? `${m[1].toUpperCase()}${m[2]}` : trimmed;
      })
      .join('\n');
  }
  const names: string[] = [];
  const masked = text.replace(/@([A-Za-z_]\w*)/g, (_m, name: string) => {
    names.push(name);
    return `tf_logical_${names.length - 1}_x`;
  });
  const out = formatSql(masked, {
    language: dialect === 'sqlite' ? 'sqlite' : dialect === 'postgres' ? 'postgresql' : 'mysql',
    keywordCase: 'upper',
    tabWidth: 2,
    linesBetweenQueries: 1,
  });
  return out.replace(/tf_logical_(\d+)_x/g, (_m, i: string) => `@${names[Number(i)]}`);
}

const REDIS_NON_KEY_COMMANDS = new Set([
  'SCAN',
  'PING',
  'ECHO',
  'INFO',
  'DBSIZE',
  'FLUSHDB',
  'FLUSHALL',
  'SWAPDB',
  'SELECT',
  'AUTH',
  'QUIT',
  'RESET',
  'MULTI',
  'EXEC',
  'DISCARD',
  'UNWATCH',
  'TIME',
  'ROLE',
  'BGSAVE',
  'BGREWRITEAOF',
  'SAVE',
  'LASTSAVE',
  'SHUTDOWN',
  'MONITOR',
  'COMMAND',
  'LOLWUT',
  'LATENCY',
  'SLOWLOG',
  'CLIENT',
  'CLUSTER',
  'CONFIG',
  'ACL',
  'SCRIPT',
  'FUNCTION',
  'PUBSUB',
  'FT._LIST',
]);

const REDIS_STRUCTURED_KEY_READ_COMMANDS = new Set([
  'VIEW',
  'GET',
  'JSON.GET',
  'HSCAN',
  'HGETALL',
  'LRANGE',
  'SSCAN',
  'SMEMBERS',
  'ZSCAN',
  'ZRANGE',
  'ZREVRANGE',
  'XRANGE',
  'XREVRANGE',
]);

export function extractRedisCommandKey(stmtText: string): string | undefined {
  const trimmed = stmtText.trim();
  if (!trimmed || /^(\/\*|--|#|\/\/)/.test(trimmed) || /^\s*SELECT\b/i.test(trimmed)) {
    return undefined;
  }
  const parts = tokenizeRedisArgs(trimmed);
  const head = (parts[0] ?? '').toUpperCase();
  if (!head || REDIS_NON_KEY_COMMANDS.has(head)) {
    return undefined;
  }
  const sub = (parts[1] ?? '').toUpperCase();
  if (head === 'OBJECT') {
    return ['ENCODING', 'FREQ', 'IDLETIME', 'REFCOUNT'].includes(sub) ? parts[2] || undefined : undefined;
  }
  if (head === 'MEMORY') {
    return sub === 'USAGE' ? parts[2] || undefined : undefined;
  }
  if (head === 'XINFO') {
    return ['STREAM', 'GROUPS', 'CONSUMERS'].includes(sub) ? parts[2] || undefined : undefined;
  }
  if (head === 'EVAL' || head === 'EVALSHA' || head === 'EVAL_RO' || head === 'EVALSHA_RO') {
    return Number(parts[2]) >= 1 ? parts[3] || undefined : undefined;
  }
  return parts[1] || undefined;
}

export interface RedisScriptClassification {
  singleLine: boolean;
  kind: 'key-read' | 'scan-read' | 'other-read' | 'write-or-multi' | 'empty';
  key?: string;
  commandName?: string;
}

export function classifyRedisScript(sql: string): RedisScriptClassification {
  const stmts = splitStatements(sql, 'redis');
  const trimmed = sql.trim();
  if (stmts.length === 0) {
    return { singleLine: !trimmed.includes('\n'), kind: 'empty' };
  }
  const singleLine = stmts.length === 1 && !trimmed.includes('\n');
  if (stmts.length > 1) {
    return { singleLine: false, kind: 'write-or-multi' };
  }
  if (statementKind(stmts[0].text, 'redis') !== 'query') {
    return { singleLine, kind: 'write-or-multi' };
  }
  const parts = tokenizeRedisArgs(stmts[0].text);
  const head = (parts[0] ?? '').toUpperCase();
  if (head === 'SCAN') {
    return { singleLine, kind: 'scan-read', commandName: head };
  }
  if (REDIS_STRUCTURED_KEY_READ_COMMANDS.has(head) && parts.length >= 2 && parts[1]) {
    return { singleLine, kind: 'key-read', key: parts[1], commandName: head };
  }
  return {
    singleLine,
    kind: 'other-read',
    key: extractRedisCommandKey(stmts[0].text),
    commandName: head,
  };
}

export interface MongoEnclosingCall {
  collection: string;
  method: string;
  argIndex: number;
  inOpenCall: boolean;
  chainPrefix: string | null;
}

export function findEnclosingMongoCall(src: string): MongoEnclosingCall | null {
  const n = src.length;
  let stmtStart = 0;
  let depth = 0;
  let inStr: string | null = null;
  let inLineComment = false;
  let inBlockComment = false;

  for (let i = 0; i < n; i++) {
    const ch = src[i];
    if (inLineComment) {
      if (ch === '\n') inLineComment = false;
      continue;
    }
    if (inBlockComment) {
      if (ch === '*' && src[i + 1] === '/') {
        inBlockComment = false;
        i++;
      }
      continue;
    }
    if (inStr) {
      if (ch === '\\') {
        i++;
        continue;
      }
      if (ch === inStr) inStr = null;
      continue;
    }
    if (ch === '/' && src[i + 1] === '/') {
      inLineComment = true;
      i++;
      continue;
    }
    if (ch === '/' && src[i + 1] === '*') {
      inBlockComment = true;
      i++;
      continue;
    }
    if (ch === "'" || ch === '"' || ch === '`') {
      inStr = ch;
      continue;
    }
    if (ch === '(' || ch === '{' || ch === '[') {
      depth++;
      continue;
    }
    if (ch === ')' || ch === '}' || ch === ']') {
      if (depth > 0) depth--;
      continue;
    }
    if (depth === 0) {
      if (ch === ';') {
        stmtStart = i + 1;
      } else if (ch === '\n') {
        let j = i + 1;
        while (j < n && (src[j] === ' ' || src[j] === '\t' || src[j] === '\r')) j++;
        if (src.startsWith('db.', j) || src.startsWith('db[', j) || src.startsWith('use ', j) || src.startsWith('use\t', j)) {
          stmtStart = j;
        }
      }
    }
  }

  const active = src.slice(stmtStart);
  const headerRe = /^\s*(?:\/\/[^\n]*\n\s*|\/\*[\s\S]*?\*\/\s*)*(?:db\s*(?:\.\s*getSiblingDB\s*\(\s*["'][^"']*["']\s*\))?)\s*\.\s*(?:getCollection\(\s*["']([^"']+)["']\s*\)|([A-Za-z_]\w*))/;
  const hm = headerRe.exec(active);
  if (!hm) return null;

  const collection = hm[1] || hm[2] || '';
  if (!collection) return null;

  let pos = hm.index + hm[0].length;
  const len = active.length;
  let stackDepth = 0;
  let currentCall: { method: string; argIndex: number } | null = null;
  let closedCall = false;
  let afterLastClosePos = pos;

  while (pos < len) {
    // Skip whitespace & comments at depth 0
    while (pos < len) {
      const c = active[pos];
      if (c === ' ' || c === '\t' || c === '\r' || c === '\n') {
        pos++;
      } else if (c === '/' && active[pos + 1] === '/') {
        const nl = active.indexOf('\n', pos + 2);
        pos = nl === -1 ? len : nl + 1;
      } else if (c === '/' && active[pos + 1] === '*') {
        const end = active.indexOf('*/', pos + 2);
        pos = end === -1 ? len : end + 2;
      } else {
        break;
      }
    }
    if (pos >= len) break;
    if (active[pos] !== '.') return null;
    pos++;
    while (pos < len && (active[pos] === ' ' || active[pos] === '\t' || active[pos] === '\r' || active[pos] === '\n')) pos++;

    const idStart = pos;
    if (pos < len && /[A-Za-z_]/.test(active[pos])) {
      pos++;
      while (pos < len && /\w/.test(active[pos])) pos++;
    }
    const ident = active.slice(idStart, pos);

    let afterIdent = pos;
    while (afterIdent < len && (active[afterIdent] === ' ' || active[afterIdent] === '\t' || active[afterIdent] === '\r' || active[afterIdent] === '\n')) {
      afterIdent++;
    }

    if (afterIdent >= len || active[afterIdent] !== '(') {
      // Partial trailing chain like `db.orders.find({}).so` or `db.orders.find({}).`
      if (closedCall && afterIdent >= len) {
        return {
          collection,
          method: '',
          argIndex: 0,
          inOpenCall: false,
          chainPrefix: ident,
        };
      }
      return null;
    }

    if (!ident) return null;
    currentCall = { method: ident, argIndex: 0 };
    stackDepth = 1;
    pos = afterIdent + 1;

    let callInStr: string | null = null;
    let callLineComment = false;
    let callBlockComment = false;
    while (pos < len && stackDepth > 0) {
      const ch = active[pos];
      if (callLineComment) {
        if (ch === '\n') callLineComment = false;
        pos++;
        continue;
      }
      if (callBlockComment) {
        if (ch === '*' && active[pos + 1] === '/') {
          callBlockComment = false;
          pos += 2;
          continue;
        }
        pos++;
        continue;
      }
      if (callInStr) {
        if (ch === '\\') {
          pos += 2;
          continue;
        }
        if (ch === callInStr) callInStr = null;
        pos++;
        continue;
      }
      if (ch === '/' && active[pos + 1] === '/') {
        callLineComment = true;
        pos += 2;
        continue;
      }
      if (ch === '/' && active[pos + 1] === '*') {
        callBlockComment = true;
        pos += 2;
        continue;
      }
      if (ch === "'" || ch === '"' || ch === '`') {
        callInStr = ch;
        pos++;
        continue;
      }
      if (ch === '(' || ch === '{' || ch === '[') {
        stackDepth++;
      } else if (ch === ')' || ch === '}' || ch === ']') {
        stackDepth--;
        if (stackDepth === 0) {
          closedCall = true;
          currentCall = null;
          afterLastClosePos = pos + 1;
          pos++;
          break;
        }
      } else if (ch === ',' && stackDepth === 1 && currentCall) {
        currentCall.argIndex++;
      }
      pos++;
    }
    if (stackDepth > 0 && currentCall) {
      return {
        collection,
        method: currentCall.method,
        argIndex: currentCall.argIndex,
        inOpenCall: true,
        chainPrefix: null,
      };
    }
  }

  if (closedCall && stackDepth === 0) {
    const tailMatch = /^\s*\.([A-Za-z_]\w*)?$/.exec(active.slice(afterLastClosePos));
    if (tailMatch) {
      return {
        collection,
        method: '',
        argIndex: 0,
        inOpenCall: false,
        chainPrefix: tailMatch[1] ?? '',
      };
    }
  }
  return null;
}
