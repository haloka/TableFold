export type EncodeMongoValueResult =
  | { ok: true; ejson: string }
  | { ok: false; reason: string };

const OID_HEX_RE = /^[0-9a-fA-F]{24}$/;
const INT_RE = /^[+-]?\d+$/;
const NUM_RE = /^[+-]?(?:\d+\.?\d*|\.\d+)(?:[eE][+-]?\d+)?$/;
const INT32_MIN = -2147483648n;
const INT32_MAX = 2147483647n;
const INT64_MIN = -9223372036854775808n;
const INT64_MAX = 9223372036854775807n;

export function tryEncodeMongoValueToEjson(rawInput: string, targetType: string): EncodeMongoValueResult {
  const t = rawInput.trim();
  switch (targetType) {
    case 'Null':
      return { ok: true, ejson: 'null' };
    case 'Boolean': {
      const lower = t.toLowerCase();
      if (lower === 'true' || lower === 'false') {
        return { ok: true, ejson: lower };
      }
      return { ok: false, reason: 'Boolean must be true or false' };
    }
    case 'Int32': {
      if (!INT_RE.test(t)) {
        return { ok: false, reason: 'Int32 must be a base-10 integer' };
      }
      try {
        const n = BigInt(t);
        if (n < INT32_MIN || n > INT32_MAX) {
          return { ok: false, reason: 'Int32 out of 32-bit signed integer range' };
        }
        return { ok: true, ejson: JSON.stringify({ $numberInt: n.toString() }) };
      } catch {
        return { ok: false, reason: 'Invalid Int32 literal' };
      }
    }
    case 'Int64': {
      if (!INT_RE.test(t)) {
        return { ok: false, reason: 'Int64 must be a base-10 integer' };
      }
      try {
        const n = BigInt(t);
        if (n < INT64_MIN || n > INT64_MAX) {
          return { ok: false, reason: 'Int64 out of 64-bit signed integer range' };
        }
        return { ok: true, ejson: JSON.stringify({ $numberLong: n.toString() }) };
      } catch {
        return { ok: false, reason: 'Invalid Int64 literal' };
      }
    }
    case 'Decimal128': {
      if (t === 'Infinity' || t === '-Infinity' || t === 'NaN') {
        return { ok: true, ejson: JSON.stringify({ $numberDecimal: t }) };
      }
      if (!NUM_RE.test(t)) {
        return { ok: false, reason: 'Decimal128 must be a valid decimal number' };
      }
      const normalized = t.startsWith('+') ? t.slice(1) : t;
      return { ok: true, ejson: JSON.stringify({ $numberDecimal: normalized }) };
    }
    case 'Double': {
      if (t === 'Infinity' || t === '-Infinity' || t === 'NaN') {
        return { ok: true, ejson: JSON.stringify({ $numberDouble: t }) };
      }
      if (!NUM_RE.test(t)) {
        return { ok: false, reason: 'Double must be a valid floating-point number' };
      }
      const parsed = Number(t);
      if (!Number.isFinite(parsed)) {
        return { ok: false, reason: 'Double value overflows finite IEEE-754 range' };
      }
      let numStr = t.startsWith('+') ? t.slice(1) : t;
      if (numStr.startsWith('.')) numStr = '0' + numStr;
      if (numStr.startsWith('-.')) numStr = '-0' + numStr.slice(1);
      if (!numStr.includes('.') && !numStr.includes('e') && !numStr.includes('E')) {
        numStr += '.0';
      }
      return { ok: true, ejson: JSON.stringify({ $numberDouble: numStr }) };
    }
    case 'ObjectId': {
      const hex = t.startsWith('"') && t.endsWith('"') && t.length >= 2 ? t.slice(1, -1) : t;
      if (!OID_HEX_RE.test(hex)) {
        return { ok: false, reason: 'ObjectId must be a 24-character hex string' };
      }
      return { ok: true, ejson: JSON.stringify({ $oid: hex }) };
    }
    case 'Date': {
      const rawDate = t.startsWith('"') && t.endsWith('"') && t.length >= 2 ? t.slice(1, -1) : t;
      if (!rawDate) {
        return { ok: false, reason: 'Date cannot be empty' };
      }
      const ms = Date.parse(rawDate);
      if (!Number.isFinite(ms)) {
        return { ok: false, reason: 'Invalid ISO/Date value' };
      }
      return { ok: true, ejson: JSON.stringify({ $date: { $numberLong: String(Math.trunc(ms)) } }) };
    }
    case 'Object': {
      if (!t) {
        return { ok: false, reason: 'Object must be valid JSON {}' };
      }
      try {
        const parsed = JSON.parse(t) as unknown;
        if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
          return { ok: false, reason: 'Value must be a JSON object {}' };
        }
        return { ok: true, ejson: formatJsonCompactPreservingLiterals(t) };
      } catch {
        return { ok: false, reason: 'Invalid JSON object syntax (keys and strings must be double-quoted)' };
      }
    }
    case 'Array': {
      if (!t) {
        return { ok: false, reason: 'Array must be valid JSON []' };
      }
      try {
        const parsed = JSON.parse(t) as unknown;
        if (!Array.isArray(parsed)) {
          return { ok: false, reason: 'Value must be a JSON array []' };
        }
        return { ok: true, ejson: formatJsonCompactPreservingLiterals(t) };
      } catch {
        return { ok: false, reason: 'Invalid JSON array syntax (strings must be double-quoted)' };
      }
    }
    default: {
      return { ok: true, ejson: JSON.stringify(rawInput) };
    }
  }
}

/**
 * Formats valid JSON while keeping raw numeric tokens verbatim (no float rounding or int64 precision loss).
 */
export function formatJsonPreservingLiterals(src: string, indentSize = 2): string {
  // Validate first using JSON.parse so malformed JSON falls back to src unchanged.
  JSON.parse(src);
  return tokenizeAndPrintJson(src, indentSize);
}

function formatJsonCompactPreservingLiterals(src: string): string {
  JSON.parse(src);
  return tokenizeAndPrintJson(src, 0);
}

function tokenizeAndPrintJson(src: string, indentSize: number): string {
  const n = src.length;
  const pretty = indentSize > 0;
  let out = '';
  let depth = 0;
  let i = 0;

  const writeIndent = (d: number) => {
    out += '\n' + ' '.repeat(d * indentSize);
  };

  while (i < n) {
    const ch = src[i];
    if (ch === ' ' || ch === '\t' || ch === '\r' || ch === '\n') {
      i++;
      continue;
    }
    if (ch === '"') {
      let j = i + 1;
      while (j < n) {
        if (src[j] === '\\') {
          j += 2;
          continue;
        }
        if (src[j] === '"') {
          j++;
          break;
        }
        j++;
      }
      out += src.slice(i, j);
      i = j;
      continue;
    }
    if (ch === '{' || ch === '[') {
      const closeChar = ch === '{' ? '}' : ']';
      let k = i + 1;
      while (k < n && (src[k] === ' ' || src[k] === '\t' || src[k] === '\r' || src[k] === '\n')) k++;
      if (src[k] === closeChar) {
        out += ch + closeChar;
        i = k + 1;
        continue;
      }
      out += ch;
      depth++;
      if (pretty) writeIndent(depth);
      i++;
      continue;
    }
    if (ch === '}' || ch === ']') {
      depth = Math.max(0, depth - 1);
      if (pretty) writeIndent(depth);
      out += ch;
      i++;
      continue;
    }
    if (ch === ':') {
      out += pretty ? ': ' : ':';
      i++;
      continue;
    }
    if (ch === ',') {
      out += ',';
      if (pretty) writeIndent(depth);
      i++;
      continue;
    }
    // Numbers, booleans, null: copy literal token verbatim
    let j = i;
    while (j < n && !' \t\r\n{}[],:'.includes(src[j])) j++;
    out += src.slice(i, j);
    i = j;
  }
  return out;
}

export function formatMongoCollRef(coll: string, targetDb?: string): string {
  const prefix = targetDb && targetDb.trim() ? `db.getSiblingDB(${JSON.stringify(targetDb.trim())})` : 'db';
  return /^[A-Za-z_]\w*$/.test(coll) ? `${prefix}.${coll}` : `${prefix}.getCollection(${JSON.stringify(coll)})`;
}

function tryBase64ToUuid(b64: string): string | null {
  if (typeof atob !== 'function') return null;
  try {
    const bin = atob(b64);
    if (bin.length !== 16) return null;
    const hex = Array.from(bin, (ch) => ch.charCodeAt(0).toString(16).padStart(2, '0')).join('');
    return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`;
  } catch {
    return null;
  }
}

export function ejsonValueToShellLiteral(val: unknown): string {
  if (val === null) return 'null';
  if (val === undefined) return 'undefined';
  if (typeof val === 'boolean' || typeof val === 'number') return String(val);
  if (typeof val === 'string') return JSON.stringify(val);
  if (Array.isArray(val)) {
    return `[${val.map((item) => ejsonValueToShellLiteral(item)).join(', ')}]`;
  }
  if (typeof val === 'object') {
    const obj = val as Record<string, unknown>;
    if (typeof obj.$oid === 'string') return `ObjectId(${JSON.stringify(obj.$oid)})`;
    if (typeof obj.$numberLong === 'string') return `NumberLong(${JSON.stringify(obj.$numberLong)})`;
    if (typeof obj.$numberInt === 'string') {
      return `NumberInt(${/^-?\d+$/.test(obj.$numberInt) ? obj.$numberInt : JSON.stringify(obj.$numberInt)})`;
    }
    if (typeof obj.$numberDecimal === 'string') return `NumberDecimal(${JSON.stringify(obj.$numberDecimal)})`;
    if (typeof obj.$numberDouble === 'string') return `NumberDouble(${JSON.stringify(obj.$numberDouble)})`;
    if (obj.$date !== undefined) {
      const inner = obj.$date;
      let iso = '';
      if (typeof inner === 'object' && inner !== null && '$numberLong' in inner) {
        const ms = Number((inner as { $numberLong: string }).$numberLong);
        iso = Number.isFinite(ms) ? new Date(ms).toISOString() : String((inner as { $numberLong: string }).$numberLong);
      } else {
        iso = String(inner);
      }
      return `ISODate(${JSON.stringify(iso)})`;
    }
    if (obj.$timestamp && typeof obj.$timestamp === 'object') {
      const ts = obj.$timestamp as { t?: number; i?: number };
      return `Timestamp(${Number(ts.t ?? 0)}, ${Number(ts.i ?? 0)})`;
    }
    if (obj.$regularExpression && typeof obj.$regularExpression === 'object') {
      const rx = obj.$regularExpression as { pattern?: string; options?: string };
      return `RegExp(${JSON.stringify(rx.pattern ?? '')}, ${JSON.stringify(rx.options ?? '')})`;
    }
    if (typeof obj.$uuid === 'string') {
      return `UUID(${JSON.stringify(obj.$uuid)})`;
    }
    if (obj.$binary && typeof obj.$binary === 'object') {
      const b = obj.$binary as { base64?: string; subType?: string };
      const b64 = String(b.base64 ?? '');
      const subStr = String(b.subType ?? '0').trim();
      const subInt = parseInt(subStr, 16);
      const safeSub = Number.isFinite(subInt) ? subInt : 0;
      if (safeSub === 4) {
        const uuidStr = tryBase64ToUuid(b64);
        if (uuidStr) return `UUID(${JSON.stringify(uuidStr)})`;
      }
      return `BinData(${safeSub}, ${JSON.stringify(b64)})`;
    }
    if ('$minKey' in obj) return 'MinKey';
    if ('$maxKey' in obj) return 'MaxKey';
    if ('$undefined' in obj) return 'undefined';

    const entries = Object.entries(obj);
    if (entries.length === 0) return '{}';
    return `{ ${entries
      .map(([k, v]) => `${/^[A-Za-z_$][\w$]*$/.test(k) ? k : JSON.stringify(k)}: ${ejsonValueToShellLiteral(v)}`)
      .join(', ')} }`;
  }
  return String(val);
}

export function ejsonToShellLiteral(ejsonStr: string): string {
  try {
    const parsed = JSON.parse(ejsonStr) as unknown;
    return ejsonValueToShellLiteral(parsed);
  } catch {
    return ejsonStr;
  }
}

export interface ParsedFindQuery {
  leadingTrivia: string;
  accessor: string;
  filter: string;
  project: string;
  sort: string;
  limit: string;
  extraChains: string[];
  hadTrailingSemicolon: boolean;
}

function skipStringLiteral(src: string, start: number): number | null {
  const quote = src[start];
  for (let i = start + 1; i < src.length; i++) {
    if (src[i] === '\\') {
      i++;
      continue;
    }
    if (src[i] === quote) return i + 1;
  }
  return null;
}

function skipRegexLiteral(src: string, start: number): number | null {
  let inClass = false;
  for (let i = start + 1; i < src.length; i++) {
    const ch = src[i];
    if (ch === '\\') {
      i++;
      continue;
    }
    if (ch === '\n' || ch === '\r') return null;
    if (ch === '[') {
      inClass = true;
      continue;
    }
    if (ch === ']' && inClass) {
      inClass = false;
      continue;
    }
    if (ch === '/' && !inClass) {
      let j = i + 1;
      while (j < src.length && /[a-z]/i.test(src[j])) j++;
      return j;
    }
  }
  return null;
}

function isRegexStart(src: string, slashIdx: number, prevTokenChar: string): boolean {
  if (src[slashIdx + 1] === '/' || src[slashIdx + 1] === '*') return false;
  if (!prevTokenChar) return true;
  if ('([{,:;=!&|?~^+-*%<>'.includes(prevTokenChar)) return true;
  return false;
}

function extractLeadingTrivia(src: string): { trivia: string; body: string } {
  let i = 0;
  while (i < src.length) {
    if (/\s/.test(src[i])) {
      i++;
      continue;
    }
    if (src[i] === '/' && src[i + 1] === '/') {
      const nl = src.indexOf('\n', i + 2);
      i = nl === -1 ? src.length : nl + 1;
      continue;
    }
    if (src[i] === '/' && src[i + 1] === '*') {
      const end = src.indexOf('*/', i + 2);
      if (end === -1) break;
      i = end + 2;
      continue;
    }
    break;
  }
  return { trivia: src.slice(0, i), body: src.slice(i) };
}

function readBalancedGroup(src: string, openIdx: number, openChar: string, closeChar: string): { content: string; endIdx: number } | null {
  if (src[openIdx] !== openChar) return null;
  let depth = 1;
  let prevTokenChar = '(';
  for (let i = openIdx + 1; i < src.length; i++) {
    const ch = src[i];
    if (ch === '"' || ch === "'" || ch === '`') {
      const next = skipStringLiteral(src, i);
      if (next === null) return null;
      i = next - 1;
      prevTokenChar = ch;
      continue;
    }
    if (ch === '/' && src[i + 1] === '/') {
      const nl = src.indexOf('\n', i + 2);
      i = nl === -1 ? src.length - 1 : nl;
      continue;
    }
    if (ch === '/' && src[i + 1] === '*') {
      const end = src.indexOf('*/', i + 2);
      if (end === -1) return null;
      i = end + 1;
      continue;
    }
    if (ch === '/' && isRegexStart(src, i, prevTokenChar)) {
      const next = skipRegexLiteral(src, i);
      if (next !== null) {
        i = next - 1;
        prevTokenChar = '/';
        continue;
      }
    }
    if (ch === openChar) depth++;
    else if (ch === closeChar) {
      depth--;
      if (depth === 0) {
        return { content: src.slice(openIdx + 1, i), endIdx: i };
      }
    }
    if (!/\s/.test(ch)) prevTokenChar = ch;
  }
  return null;
}

function splitTopLevelArgs(argsRaw: string): string[] {
  const out: string[] = [];
  let depth = 0;
  let start = 0;
  let prevTokenChar = '';
  for (let i = 0; i < argsRaw.length; i++) {
    const ch = argsRaw[i];
    if (ch === '"' || ch === "'" || ch === '`') {
      const next = skipStringLiteral(argsRaw, i);
      if (next === null) break;
      i = next - 1;
      prevTokenChar = ch;
      continue;
    }
    if (ch === '/' && argsRaw[i + 1] === '/') {
      const nl = argsRaw.indexOf('\n', i + 2);
      i = nl === -1 ? argsRaw.length - 1 : nl;
      continue;
    }
    if (ch === '/' && argsRaw[i + 1] === '*') {
      const end = argsRaw.indexOf('*/', i + 2);
      if (end === -1) break;
      i = end + 1;
      continue;
    }
    if (ch === '/' && isRegexStart(argsRaw, i, prevTokenChar)) {
      const next = skipRegexLiteral(argsRaw, i);
      if (next !== null) {
        i = next - 1;
        prevTokenChar = '/';
        continue;
      }
    }
    if (ch === '(' || ch === '{' || ch === '[') depth++;
    else if (ch === ')' || ch === '}' || ch === ']') depth--;
    else if (ch === ',' && depth === 0) {
      out.push(argsRaw.slice(start, i).trim());
      start = i + 1;
    }
    if (!/\s/.test(ch)) prevTokenChar = ch;
  }
  const tail = argsRaw.slice(start).trim();
  if (tail || out.length > 0) out.push(tail);
  return out;
}

export function isSafeMongoExprFragment(raw: string, allowEmpty = true): boolean {
  const trimmed = raw.trim();
  if (!trimmed) return allowEmpty;
  const stack: string[] = [];
  let prevTokenChar = '';
  for (let i = 0; i < trimmed.length; i++) {
    const ch = trimmed[i];
    if (ch === '"' || ch === "'" || ch === '`') {
      const next = skipStringLiteral(trimmed, i);
      if (next === null) return false;
      i = next - 1;
      prevTokenChar = ch;
      continue;
    }
    if (ch === '/' && trimmed[i + 1] === '/') {
      const nl = trimmed.indexOf('\n', i + 2);
      if (nl === -1) return false;
      i = nl;
      continue;
    }
    if (ch === '/' && trimmed[i + 1] === '*') {
      const end = trimmed.indexOf('*/', i + 2);
      if (end === -1) return false;
      i = end + 1;
      continue;
    }
    if (ch === '/' && isRegexStart(trimmed, i, prevTokenChar)) {
      const next = skipRegexLiteral(trimmed, i);
      if (next === null) return false;
      i = next - 1;
      prevTokenChar = '/';
      continue;
    }
    if (ch === '(' || ch === '{' || ch === '[') {
      stack.push(ch === '(' ? ')' : ch === '{' ? '}' : ']');
    } else if (ch === ')' || ch === '}' || ch === ']') {
      if (stack.pop() !== ch) return false;
    } else if ((ch === ',' || ch === ';') && stack.length === 0) {
      return false;
    }
    if (!/\s/.test(ch)) prevTokenChar = ch;
  }
  return stack.length === 0;
}

export function parseSimpleFindMql(rawSql: string): ParsedFindQuery | null {
  const { trivia: leadingTrivia, body } = extractLeadingTrivia(rawSql);
  let trimmed = body.trim();
  if (!trimmed) return null;
  const hadTrailingSemicolon = trimmed.endsWith(';');
  if (hadTrailingSemicolon) trimmed = trimmed.slice(0, -1).trim();

  {
    let prevTokenChar = '';
    for (let i = 0; i < trimmed.length; i++) {
      const ch = trimmed[i];
      if (ch === '"' || ch === "'" || ch === '`') {
        const next = skipStringLiteral(trimmed, i);
        if (next === null) return null;
        i = next - 1;
        prevTokenChar = ch;
        continue;
      }
      if (ch === '/' && trimmed[i + 1] === '/') {
        const nl = trimmed.indexOf('\n', i + 2);
        i = nl === -1 ? trimmed.length - 1 : nl;
        continue;
      }
      if (ch === '/' && trimmed[i + 1] === '*') {
        const end = trimmed.indexOf('*/', i + 2);
        if (end === -1) return null;
        i = end + 1;
        continue;
      }
      if (ch === '/' && isRegexStart(trimmed, i, prevTokenChar)) {
        const next = skipRegexLiteral(trimmed, i);
        if (next !== null) {
          i = next - 1;
          prevTokenChar = '/';
          continue;
        }
      }
      if (ch === ';') return null;
      if (!/\s/.test(ch)) prevTokenChar = ch;
    }
  }

  let dbPrefix = 'db';
  let afterDbIdx = -1;
  const sibMatch = trimmed.match(/^db\.getSiblingDB\(\s*(['"])((?:\\.|(?!\1).)*)\1\s*\)\s*\./);
  if (sibMatch) {
    dbPrefix = `db.getSiblingDB(${sibMatch[1]}${sibMatch[2]}${sibMatch[1]})`;
    afterDbIdx = sibMatch[0].length;
  } else if (/^db\s*\./.test(trimmed)) {
    const m = trimmed.match(/^db\s*\./)!;
    afterDbIdx = m[0].length;
  } else {
    return null;
  }

  const tail = trimmed.slice(afterDbIdx);
  let accessor = '';
  let restIdx = -1;

  const getCollPrefix = tail.match(/^getCollection\(\s*(['"])((?:\\.|(?!\1).)*)\1\s*\)\s*\.find\s*\(/);
  if (getCollPrefix) {
    accessor = `${dbPrefix}.getCollection(${getCollPrefix[1]}${getCollPrefix[2]}${getCollPrefix[1]})`;
    restIdx = afterDbIdx + getCollPrefix[0].length - 1;
  } else {
    const dotPrefix = tail.match(/^([A-Za-z_]\w*)\s*\.find\s*\(/);
    if (!dotPrefix) return null;
    accessor = `${dbPrefix}.${dotPrefix[1]}`;
    restIdx = afterDbIdx + dotPrefix[0].length - 1;
  }

  const findCall = readBalancedGroup(trimmed, restIdx, '(', ')');
  if (!findCall) return null;

  const findArgs = splitTopLevelArgs(findCall.content);
  if (findArgs.length > 2) return null;
  const filter = findArgs[0] || '{}';
  const project = findArgs[1] || '';

  let sort = '';
  let limit = '';
  const extraChains: string[] = [];

  let cursor = findCall.endIdx + 1;
  while (cursor < trimmed.length) {
    while (cursor < trimmed.length && /\s/.test(trimmed[cursor])) cursor++;
    if (trimmed[cursor] === '/' && trimmed[cursor + 1] === '/') {
      const nl = trimmed.indexOf('\n', cursor + 2);
      cursor = nl === -1 ? trimmed.length : nl + 1;
      continue;
    }
    if (trimmed[cursor] === '/' && trimmed[cursor + 1] === '*') {
      const end = trimmed.indexOf('*/', cursor + 2);
      if (end === -1) return null;
      cursor = end + 2;
      continue;
    }
    if (cursor >= trimmed.length) break;
    if (trimmed[cursor] !== '.') return null;
    cursor++;
    while (cursor < trimmed.length && /\s/.test(trimmed[cursor])) cursor++;
    const nameMatch = trimmed.slice(cursor).match(/^([A-Za-z_]\w*)\s*\(/);
    if (!nameMatch) return null;
    const methodName = nameMatch[1];
    const openIdx = cursor + nameMatch[0].length - 1;
    const call = readBalancedGroup(trimmed, openIdx, '(', ')');
    if (!call) return null;
    const argText = call.content.trim();
    if (methodName === 'sort') sort = argText;
    else if (methodName === 'limit') limit = argText;
    else extraChains.push(`.${methodName}(${call.content})`);
    cursor = call.endIdx + 1;
  }

  return {
    leadingTrivia,
    accessor,
    filter,
    project,
    sort,
    limit,
    extraChains,
    hadTrailingSemicolon,
  };
}

export function tryBuildFindMql(
  parsed: ParsedFindQuery,
  filter: string,
  project: string,
  sort: string,
  limit: string
): { ok: true; sql: string } | { ok: false } {
  if (
    !isSafeMongoExprFragment(filter, true) ||
    !isSafeMongoExprFragment(project, true) ||
    !isSafeMongoExprFragment(sort, true) ||
    !isSafeMongoExprFragment(limit, true)
  ) {
    return { ok: false };
  }
  const f = filter.trim() || '{}';
  const p = project.trim();
  const s = sort.trim();
  const l = limit.trim();
  if (l && !/^\d+$/.test(l)) {
    return { ok: false };
  }
  let out = p ? `${parsed.accessor}.find(${f}, ${p})` : `${parsed.accessor}.find(${f})`;
  if (s) out += `.sort(${s})`;
  if (l) out += `.limit(${l})`;
  for (const chain of parsed.extraChains) {
    out += chain;
  }
  if (parsed.hadTrailingSemicolon) {
    out += ';';
  }
  const full = `${parsed.leadingTrivia}${out}`;
  if (!parseSimpleFindMql(full)) {
    return { ok: false };
  }
  return { ok: true, sql: full };
}
