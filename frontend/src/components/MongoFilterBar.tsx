import { useEffect, useMemo, useState } from 'react';
import { useI18n } from '../i18n';
import { Icon } from './Icon';

export interface MongoFilterBarProps {
  sql: string;
  onApplySql: (nextSql: string) => void;
  onRunSql?: (nextSql: string) => void;
  collapsed?: boolean;
  onToggleCollapse?: () => void;
}

interface ParsedFindQuery {
  accessor: string;
  filter: string;
  project: string;
  sort: string;
  limit: string;
  extraChains: string[];
  hadTrailingSemicolon: boolean;
}

function readBalancedGroup(src: string, openIdx: number, openChar: string, closeChar: string): { content: string; endIdx: number } | null {
  if (src[openIdx] !== openChar) return null;
  let depth = 1;
  let inStr: string | null = null;
  for (let i = openIdx + 1; i < src.length; i++) {
    const ch = src[i];
    if (inStr) {
      if (ch === '\\') {
        i++;
        continue;
      }
      if (ch === inStr) inStr = null;
      continue;
    }
    if (ch === '"' || ch === "'" || ch === '`') inStr = ch;
    else if (ch === openChar) depth++;
    else if (ch === closeChar) {
      depth--;
      if (depth === 0) {
        return { content: src.slice(openIdx + 1, i), endIdx: i };
      }
    }
  }
  return null;
}

function splitTopLevelArgs(argsRaw: string): string[] {
  const out: string[] = [];
  let depth = 0;
  let inStr: string | null = null;
  let start = 0;
  for (let i = 0; i < argsRaw.length; i++) {
    const ch = argsRaw[i];
    if (inStr) {
      if (ch === '\\') {
        i++;
        continue;
      }
      if (ch === inStr) inStr = null;
      continue;
    }
    if (ch === '"' || ch === "'" || ch === '`') inStr = ch;
    else if (ch === '(' || ch === '{' || ch === '[') depth++;
    else if (ch === ')' || ch === '}' || ch === ']') depth--;
    else if (ch === ',' && depth === 0) {
      out.push(argsRaw.slice(start, i).trim());
      start = i + 1;
    }
  }
  const tail = argsRaw.slice(start).trim();
  if (tail || out.length > 0) out.push(tail);
  return out;
}

export function parseSimpleFindMql(rawSql: string): ParsedFindQuery | null {
  let trimmed = rawSql.trim();
  if (!trimmed) return null;
  const hadTrailingSemicolon = trimmed.endsWith(';');
  if (hadTrailingSemicolon) trimmed = trimmed.slice(0, -1).trim();
  // Reject multi-statement scripts containing stray semicolons
  if (trimmed.includes(';')) {
    // Allow semicolons inside strings only? Quick conservative check:
    let inStr: string | null = null;
    for (let i = 0; i < trimmed.length; i++) {
      const ch = trimmed[i];
      if (inStr) {
        if (ch === '\\') {
          i++;
          continue;
        }
        if (ch === inStr) inStr = null;
      } else if (ch === '"' || ch === "'" || ch === '`') {
        inStr = ch;
      } else if (ch === ';') {
        return null;
      }
    }
  }

  let accessor = '';
  let restIdx = -1;

  const getCollPrefix = trimmed.match(/^db\.getCollection\(\s*(['"])(.*?)\1\s*\)\s*\.find\s*\(/);
  if (getCollPrefix) {
    accessor = `db.getCollection(${getCollPrefix[1]}${getCollPrefix[2]}${getCollPrefix[1]})`;
    restIdx = getCollPrefix[0].length - 1;
  } else {
    const dotPrefix = trimmed.match(/^db\.([A-Za-z_]\w*)\s*\.find\s*\(/);
    if (!dotPrefix) return null;
    accessor = `db.${dotPrefix[1]}`;
    restIdx = dotPrefix[0].length - 1;
  }

  const findCall = readBalancedGroup(trimmed, restIdx, '(', ')');
  if (!findCall) return null;

  const findArgs = splitTopLevelArgs(findCall.content);
  const filter = findArgs[0] || '{}';
  const project = findArgs[1] || '';

  let sort = '';
  let limit = '';
  const extraChains: string[] = [];

  let cursor = findCall.endIdx + 1;
  while (cursor < trimmed.length) {
    while (cursor < trimmed.length && /\s/.test(trimmed[cursor])) cursor++;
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
    accessor,
    filter,
    project,
    sort,
    limit,
    extraChains,
    hadTrailingSemicolon,
  };
}

function buildFindMql(parsed: ParsedFindQuery, filter: string, project: string, sort: string, limit: string): string {
  const f = filter.trim() || '{}';
  const p = project.trim();
  const s = sort.trim();
  const l = limit.trim();
  let out = p ? `${parsed.accessor}.find(${f}, ${p})` : `${parsed.accessor}.find(${f})`;
  if (s) out += `.sort(${s})`;
  if (l) out += `.limit(${l})`;
  for (const chain of parsed.extraChains) {
    out += chain;
  }
  return out;
}

export function MongoFilterBar({
  sql,
  onApplySql,
  onRunSql,
  collapsed = false,
  onToggleCollapse,
}: MongoFilterBarProps) {
  const { t } = useI18n();
  const parsed = useMemo(() => parseSimpleFindMql(sql), [sql]);

  const [filterVal, setFilterVal] = useState(parsed?.filter ?? '{}');
  const [projectVal, setProjectVal] = useState(parsed?.project ?? '');
  const [sortVal, setSortVal] = useState(parsed?.sort ?? '');
  const [limitVal, setLimitVal] = useState(parsed?.limit ?? '');

  useEffect(() => {
    if (!parsed) return;
    setFilterVal(parsed.filter);
    setProjectVal(parsed.project);
    setSortVal(parsed.sort);
    setLimitVal(parsed.limit);
  }, [parsed]);

  const commit = (runAfter: boolean) => {
    if (!parsed) return;
    const next = buildFindMql(parsed, filterVal, projectVal, sortVal, limitVal);
    onApplySql(next);
    if (runAfter && onRunSql) {
      onRunSql(next);
    }
  };

  const resetFields = () => {
    if (!parsed) return;
    setFilterVal('{}');
    setProjectVal('');
    setSortVal('');
    setLimitVal('');
    const next = buildFindMql(parsed, '{}', '', '', '');
    onApplySql(next);
  };

  if (!parsed) {
    return (
      <div
        className="toolbar"
        style={{
          borderTop: 'none',
          paddingTop: 4,
          paddingBottom: 4,
          gap: 8,
          background: 'var(--panel)',
        }}
      >
        <Icon name="filter" size={12} />
        <span className="muted" style={{ fontSize: 11.5 }}>{t('mongo.fbPausedNotice')}</span>
      </div>
    );
  }

  return (
    <div
      className="toolbar"
      style={{
        borderTop: 'none',
        paddingTop: 5,
        paddingBottom: 5,
        gap: 8,
        flexWrap: 'wrap',
        background: 'var(--panel)',
      }}
    >
      {onToggleCollapse && (
        <button
          type="button"
          className="icon-btn sm"
          title={t('mongo.fbCollapseTitle')}
          onClick={onToggleCollapse}
        >
          <Icon name={collapsed ? 'chevronRight' : 'chevronDown'} size={12} />
        </button>
      )}
      {collapsed ? (
        <span className="muted mono" style={{ fontSize: 11.5 }}>
          {t('mongo.fbFilterLabel')}: {filterVal}
          {sortVal ? ` · ${t('mongo.fbSortLabel')}: ${sortVal}` : ''}
          {limitVal ? ` · ${t('mongo.fbLimitLabel')}: ${limitVal}` : ''}
        </span>
      ) : (
        <>
          <label style={{ display: 'inline-flex', alignItems: 'center', gap: 5, fontSize: 11.5 }}>
            <span className="muted">{t('mongo.fbFilterLabel')}</span>
            <input
              className="field mono"
              style={{ width: 220, height: 24, fontSize: 11.5, padding: '2px 6px' }}
              value={filterVal}
              placeholder='{ status: "paid" }'
              onChange={(e) => setFilterVal(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === 'Enter') {
                  e.preventDefault();
                  commit(true);
                }
              }}
            />
          </label>
          <label style={{ display: 'inline-flex', alignItems: 'center', gap: 5, fontSize: 11.5 }}>
            <span className="muted">{t('mongo.fbProjectLabel')}</span>
            <input
              className="field mono"
              style={{ width: 145, height: 24, fontSize: 11.5, padding: '2px 6px' }}
              value={projectVal}
              placeholder="{ name: 1 }"
              onChange={(e) => setProjectVal(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === 'Enter') {
                  e.preventDefault();
                  commit(true);
                }
              }}
            />
          </label>
          <label style={{ display: 'inline-flex', alignItems: 'center', gap: 5, fontSize: 11.5 }}>
            <span className="muted">{t('mongo.fbSortLabel')}</span>
            <input
              className="field mono"
              style={{ width: 135, height: 24, fontSize: 11.5, padding: '2px 6px' }}
              value={sortVal}
              placeholder="{ _id: -1 }"
              onChange={(e) => setSortVal(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === 'Enter') {
                  e.preventDefault();
                  commit(true);
                }
              }}
            />
          </label>
          <label style={{ display: 'inline-flex', alignItems: 'center', gap: 5, fontSize: 11.5 }}>
            <span className="muted">{t('mongo.fbLimitLabel')}</span>
            <input
              className="field mono"
              style={{ width: 64, height: 24, fontSize: 11.5, padding: '2px 6px' }}
              value={limitVal}
              placeholder="50"
              onChange={(e) => setLimitVal(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === 'Enter') {
                  e.preventDefault();
                  commit(true);
                }
              }}
            />
          </label>
          <button type="button" className="btn sm primary" onClick={() => commit(false)}>
            {t('mongo.fbApplyBtn')}
          </button>
          <button type="button" className="btn sm ghost" onClick={resetFields}>
            {t('mongo.fbResetBtn')}
          </button>
        </>
      )}
    </div>
  );
}
