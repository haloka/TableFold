import type { Dialect } from '../api/client';
import type { CellEnvelope } from '../types';

export function isCellEnvelope(v: unknown): v is CellEnvelope {
  return typeof v === 'object' && v !== null && 'v' in v && 'k' in v;
}

export function unwrapCell(v: unknown): unknown {
  return isCellEnvelope(v) ? v.v : v;
}

export function getCellDrift(v: unknown): string | undefined {
  if (!isCellEnvelope(v)) return undefined;
  const d = v.m?.drift;
  return typeof d === 'string' && d.length > 0 ? d : undefined;
}

export function getCellStorageClass(v: unknown): string | undefined {
  if (!isCellEnvelope(v)) return undefined;
  const sc = v.raw ?? v.m?.storageClass;
  return typeof sc === 'string' && sc.length > 0 ? sc : undefined;
}

export function usesDoubleQuoteIdent(dialect: Dialect): boolean {
  return dialect === 'postgres' || dialect === 'sqlite';
}

export function isMySQLFamily(dialect: Dialect | string): boolean {
  return dialect === 'mysql' || dialect === 'mariadb';
}

export function isCellTruncated(v: unknown): boolean {
  return isCellEnvelope(v) && Boolean(v.m?.truncated);
}

export function isBinaryPreviewCell(v: unknown, colKind?: string): boolean {
  if (colKind === 'binary') return true;
  return isCellEnvelope(v) && (v.k === 'binary' || v.k === 'bytes');
}

export function isMissingCell(v: unknown): boolean {
  return isCellEnvelope(v) && v.k === 'missing';
}

export function splitPgScope(
  scope: string,
  defaultDb = 'postgres',
  knownDbs?: readonly string[]
): { database: string; schema: string; canonical: string } {
  const def = (defaultDb && defaultDb !== 'public' ? defaultDb : '') || knownDbs?.find((d) => d && d !== 'public') || 'postgres';
  const raw = (scope || '').trim();
  if (!raw) {
    return { database: def, schema: 'public', canonical: `${def}/public` };
  }
  const slash = raw.indexOf('/');
  if (slash >= 0) {
    const dbPart = raw.slice(0, slash).trim() || def;
    const nspPart = raw.slice(slash + 1).trim() || 'public';
    return { database: dbPart, schema: nspPart, canonical: `${dbPart}/${nspPart}` };
  }
  if (raw !== 'public' && (raw === def || knownDbs?.includes(raw))) {
    return { database: raw, schema: 'public', canonical: `${raw}/public` };
  }
  return { database: def, schema: raw, canonical: `${def}/${raw}` };
}

export function pgSqlNamespace(scope: string): string {
  const raw = (scope || '').trim();
  if (!raw) return 'public';
  const slash = raw.indexOf('/');
  if (slash >= 0) {
    return raw.slice(slash + 1).trim() || 'public';
  }
  return raw;
}

export function buildConnScopeOptions(
  conn: { id: string; dialect: string; databases: string[]; defaultDatabase?: string },
  pgSchemasByDb?: Record<string, string[]>,
  demoMode?: boolean,
  current?: string
): string[] {
  if (demoMode || conn.dialect !== 'postgres') {
    const base = conn.databases.filter(Boolean);
    return current && !base.includes(current) ? [current, ...base] : base;
  }
  const dbs = conn.databases.filter(Boolean);
  const out: string[] = [];
  const seen = new Set<string>();
  const add = (val: string) => {
    if (val && !seen.has(val)) {
      seen.add(val);
      out.push(val);
    }
  };
  const defDb = conn.defaultDatabase || dbs[0] || 'postgres';
  if (current) {
    add(splitPgScope(current, defDb, dbs).canonical);
  }
  for (const pgDb of dbs.length > 0 ? dbs : [defDb]) {
    const schemas = pgSchemasByDb?.[`${conn.id}:${pgDb}`];
    if (schemas && schemas.length > 0) {
      for (const s of schemas) add(`${pgDb}/${s}`);
    } else {
      add(`${pgDb}/public`);
    }
  }
  return out;
}
