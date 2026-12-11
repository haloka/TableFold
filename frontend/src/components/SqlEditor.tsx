import { forwardRef, useEffect, useImperativeHandle, useRef } from 'react';
import { basicSetup } from 'codemirror';
import { Compartment, EditorSelection, EditorState, Facet, RangeSetBuilder, StateField, type Extension } from '@codemirror/state';
import { Decoration, type DecorationSet, EditorView, MatchDecorator, ViewPlugin, type ViewUpdate } from '@codemirror/view';
import { HighlightStyle, LanguageSupport, syntaxHighlighting, syntaxTree } from '@codemirror/language';
import { tags } from '@lezer/highlight';
import { MySQL, PostgreSQL, SQLite, keywordCompletionSource } from '@codemirror/lang-sql';
import { javascript } from '@codemirror/lang-javascript';
import type { Completion, CompletionContext, CompletionResult, CompletionSource } from '@codemirror/autocomplete';
import type { Dialect, SearchHit } from '../api/client';
import { type ColumnInfo, type GroupInfo, physicalNames, resolveTable } from '../demo/catalog';
import { getLocale, getT } from '../i18n/runtime.ts';
import {
  type Statement,
  type TextChange,
  analyzeSqlCompletion,
  logicalTableIn,
  referencedTables,
  splitStatements,
  statementAt,
  tableAliases,
} from '../lib/sql';

export type { Dialect };

export interface CursorInfo {
  line: number;
  col: number;
  selectedChars: number;
  statement: Statement | null;
  statementCount: number;
}

export interface SqlEditorHandle {
  focus(): void;
  getText(): string;
  getSelection(): { from: number; to: number; text: string } | null;
  getCursorStatement(): Statement | null;
  replaceRange(from: number, to: number, insert: string): void;
  applyChanges(changes: TextChange[]): void;
  insertAtCursor(text: string): void;
  replaceAll(text: string): void;
  gotoLine(line: number): void;
  lineOf(offset: number): number;
  wordAtCursor(): string | null;
  forget(docId: string): void;
}

interface SqlEditorProps {
  docId: string;
  initialDoc: string;
  dialect: Dialect;
  theme: 'dark' | 'light';
  schemaName?: string;
  groups: GroupInfo[];
  /** Optional async SQLite FTS5 catalog lookup for 60,000+ table real connections. */
  onSearchTables?: (prefix: string) => Promise<SearchHit[]>;
  /** Optional on-demand level-2 schema loader when a referenced table has no cached columns yet. */
  onEnsureColumns?: (groupKey: string) => Promise<ColumnInfo[]>;
  onChange: (docId: string, text: string) => void;
  onCursor: (info: CursorInfo) => void;
}

const MAX_ANALYZE = 300_000;

const dialectFacet = Facet.define<Dialect, Dialect>({
  combine: (vals) => vals[0] ?? 'mysql',
});

// ---------- current statement highlight ----------

const stmtLine = Decoration.line({ class: 'cm-current-stmt' });

function currentStatement(state: EditorState): { stmt: Statement | null; count: number } {
  if (state.doc.length > MAX_ANALYZE) return { stmt: null, count: 0 };
  const text = state.doc.toString();
  const stmts = splitStatements(text, state.facet(dialectFacet));
  return { stmt: statementAt(text, stmts, state.selection.main.head), count: stmts.length };
}

function stmtDecorations(state: EditorState): DecorationSet {
  if (!state.selection.main.empty) return Decoration.none;
  const { stmt } = currentStatement(state);
  if (!stmt) return Decoration.none;
  const b = new RangeSetBuilder<Decoration>();
  const first = state.doc.lineAt(stmt.from).number;
  const last = state.doc.lineAt(Math.max(stmt.from, stmt.to - 1)).number;
  for (let l = first; l <= last; l++) {
    const line = state.doc.line(l);
    b.add(line.from, line.from, stmtLine);
  }
  return b.finish();
}

const statementField = StateField.define<DecorationSet>({
  create: stmtDecorations,
  update: (deco, tr) => (tr.docChanged || tr.selection || tr.reconfigured ? stmtDecorations(tr.state) : deco),
  provide: (f) => EditorView.decorations.from(f),
});

// ---------- @logical tables and SHARD hints ----------

function marker(regexp: RegExp, cls: string): Extension {
  const deco = new MatchDecorator({ regexp, decoration: Decoration.mark({ class: cls }) });
  return ViewPlugin.fromClass(
    class {
      decorations: DecorationSet;
      constructor(view: EditorView) {
        this.decorations = deco.createDeco(view);
      }
      update(u: ViewUpdate) {
        this.decorations = deco.updateDeco(u, this.decorations);
      }
    },
    { decorations: (v) => v.decorations }
  );
}

const logicalMarks = marker(/(?<![\w@])@[A-Za-z_]\w*/g, 'cm-logical-table');
const hintMarks = marker(/\/\*\+[\s\S]*?\*\//g, 'cm-shard-hint');

// ---------- theme ----------

const highlight = HighlightStyle.define([
  { tag: [tags.keyword, tags.operatorKeyword, tags.typeName], color: 'var(--syn-keyword)' },
  { tag: [tags.string, tags.special(tags.string)], color: 'var(--syn-string)' },
  { tag: [tags.number, tags.bool, tags.null], color: 'var(--syn-number)' },
  { tag: [tags.lineComment, tags.blockComment, tags.comment], color: 'var(--syn-comment)', fontStyle: 'italic' },
  { tag: tags.standard(tags.name), color: 'var(--syn-function)' },
  { tag: tags.special(tags.name), color: 'var(--syn-logical)' },
]);

function editorTheme(mode: 'dark' | 'light'): Extension {
  return EditorView.theme(
    {
      '&': { height: '100%', backgroundColor: 'var(--bg)', color: 'var(--text)', fontSize: '13px' },
      '&.cm-focused': { outline: 'none' },
      '.cm-scroller': { fontFamily: 'var(--mono)', lineHeight: '20px', overflow: 'auto' },
      '.cm-content': { caretColor: 'var(--text)', padding: '8px 0' },
      '.cm-cursor, .cm-dropCursor': { borderLeftColor: 'var(--text)', borderLeftWidth: '2px' },
      '.cm-selectionBackground': {
        backgroundColor: 'var(--editor-selection-inactive) !important',
      },
      '&.cm-focused > .cm-scroller > .cm-selectionLayer .cm-selectionBackground': {
        backgroundColor: 'var(--editor-selection) !important',
      },
      '.cm-content ::selection': {
        backgroundColor: 'var(--editor-selection)',
      },
      '.cm-gutters': { backgroundColor: 'var(--bg)', color: 'var(--dim)', border: 'none' },
      '.cm-lineNumbers .cm-gutterElement': { padding: '0 8px 0 12px' },
      '.cm-activeLineGutter': { backgroundColor: 'transparent', color: 'var(--text-2)' },
      '.cm-activeLine': { backgroundColor: 'var(--active-line)' },
      '.cm-current-stmt': { backgroundColor: 'var(--current-stmt)', boxShadow: 'inset 2px 0 0 var(--accent-hi)' },
      '.cm-current-stmt.cm-activeLine': { backgroundColor: 'var(--active-line)' },
      '.cm-logical-table': { textDecoration: 'underline dotted', textUnderlineOffset: '3px', color: 'var(--syn-logical)' },
      '.cm-shard-hint, .cm-shard-hint span': { color: 'var(--syn-hint) !important', fontStyle: 'normal !important' },
      '.cm-matchingBracket': {
        backgroundColor: 'color-mix(in srgb, var(--accent-hi) 22%, transparent)',
        outline: '1px solid var(--accent-border)',
      },
      '.cm-selectionMatch': {
        backgroundColor: 'var(--editor-match)',
        boxShadow: 'inset 0 0 0 1px var(--editor-match-border)',
        borderRadius: '2px',
      },
      '.cm-searchMatch': { backgroundColor: 'color-mix(in srgb, var(--warn-solid) 28%, transparent)' },
      '.cm-searchMatch.cm-searchMatch-selected': {
        backgroundColor: 'color-mix(in srgb, var(--warn-solid) 48%, transparent)',
        boxShadow: 'inset 0 0 0 1px var(--warn-solid)',
      },
      '.cm-foldPlaceholder': { backgroundColor: 'var(--raised)', border: '1px solid var(--border-strong)', color: 'var(--muted)' },
      '.cm-panels': { backgroundColor: 'var(--panel)', color: 'var(--text)' },
      '.cm-panels.cm-panels-top': { borderBottom: '1px solid var(--border)' },
      '.cm-panels.cm-panels-bottom': { borderTop: '1px solid var(--border)' },
      '.cm-textfield': { backgroundColor: 'var(--bg)', border: '1px solid var(--border-strong)', borderRadius: '4px' },
      '.cm-button': { backgroundImage: 'none', backgroundColor: 'var(--raised)', border: '1px solid var(--border-strong)', borderRadius: '4px' },
      '.cm-tooltip': {
        backgroundColor: 'var(--raised)',
        border: '1px solid var(--border-strong)',
        borderRadius: '8px',
        boxShadow: 'var(--shadow)',
        color: 'var(--text)',
        overflow: 'hidden',
      },
      '.cm-tooltip-autocomplete > ul': { fontFamily: 'var(--mono)', fontSize: '12.5px', maxHeight: '18em', minWidth: '320px' },
      '.cm-tooltip-autocomplete > ul > li': { padding: '3px 10px', lineHeight: '20px' },
      '.cm-tooltip-autocomplete > ul > li[aria-selected]': { backgroundColor: 'var(--selected-strong)', color: 'var(--text)' },
      '.cm-completionMatchedText': { textDecoration: 'none', color: 'var(--accent-text-2)', fontWeight: '700' },
      '.cm-completionDetail': { color: 'var(--muted)', fontStyle: 'normal', marginLeft: '12px', float: 'right' },
      '.cm-completionInfo': { padding: '6px 10px', fontSize: '12px', fontFamily: 'var(--sans)', color: 'var(--text-2)' },
    },
    { dark: mode === 'dark' }
  );
}

// ---------- async context- & alias-aware completion ----------

const BLOCKED_SYNTAX_NODES = new Set(['String', 'LineComment', 'Number', 'Bits', 'Bytes']);

const MYSQL_FUNCTIONS = [
  'COUNT', 'SUM', 'AVG', 'MIN', 'MAX', 'COALESCE', 'IFNULL', 'NULLIF', 'IF',
  'CONCAT', 'CONCAT_WS', 'SUBSTRING', 'LENGTH', 'CHAR_LENGTH', 'LOWER', 'UPPER', 'TRIM',
  'ROUND', 'FLOOR', 'CEIL', 'ABS', 'NOW', 'CURDATE', 'DATE', 'YEAR', 'MONTH', 'DAY',
  'DATE_FORMAT', 'DATE_ADD', 'DATE_SUB', 'DATEDIFF', 'FROM_UNIXTIME', 'UNIX_TIMESTAMP',
  'CAST', 'CONVERT', 'JSON_EXTRACT', 'JSON_UNQUOTE', 'GROUP_CONCAT',
];

const COMMON_SQL_FUNCTIONS: Record<Dialect, string[]> = {
  mysql: MYSQL_FUNCTIONS,
  mariadb: MYSQL_FUNCTIONS,
  postgres: [
    'COUNT', 'SUM', 'AVG', 'MIN', 'MAX', 'COALESCE', 'NULLIF', 'GREATEST', 'LEAST',
    'CONCAT', 'SUBSTRING', 'LENGTH', 'LOWER', 'UPPER', 'TRIM', 'REPLACE', 'SPLIT_PART',
    'ROUND', 'FLOOR', 'CEIL', 'ABS', 'NOW', 'CURRENT_DATE', 'CURRENT_TIMESTAMP',
    'DATE_TRUNC', 'EXTRACT', 'TO_CHAR', 'TO_DATE', 'CAST', 'STRING_AGG', 'ARRAY_AGG',
    'JSONB_EXTRACT_PATH_TEXT',
  ],
  sqlite: [
    'COUNT', 'SUM', 'AVG', 'MIN', 'MAX', 'COALESCE', 'IFNULL', 'NULLIF', 'IIF',
    'SUBSTR', 'LENGTH', 'LOWER', 'UPPER', 'TRIM', 'REPLACE', 'INSTR',
    'ROUND', 'ABS', 'DATE', 'TIME', 'DATETIME', 'STRFTIME', 'UNIXEPOCH',
    'CAST', 'TYPEOF', 'GROUP_CONCAT', 'JSON_EXTRACT',
  ],
  mongodb: ['COUNT', 'SUM', 'AVG', 'MIN', 'MAX'],
  redis: ['SCAN', 'GET', 'HSCAN', 'LRANGE', 'SSCAN', 'ZSCAN', 'XRANGE', 'TYPE', 'PTTL', 'OBJECT', 'MEMORY'],
};

function columnOptions(g: GroupInfo, cols: ColumnInfo[] = g.columns, qualifier?: string, qualifyLabel = false): Completion[] {
  const t = getT();
  const loc = getLocale();
  const tableLabel = qualifier || g.templateName || g.key.replace(/^@/, '');
  return cols.map((c) => ({
    label: qualifyLabel ? `${tableLabel}.${c.name}` : c.name,
    type: 'property',
    detail: `${tableLabel} · ${c.pk ? `${c.type} · PK` : c.type}`,
    info: `${t('query.cmTemplateInfo', { template: g.templateName })}${g.count > 1 ? t('query.cmTemplateShared', { count: g.count.toLocaleString(loc) }) : ''}`,
    boost: 10,
  }));
}

function logicalOptions(groups: GroupInfo[], boost = 6): Completion[] {
  const t = getT();
  const loc = getLocale();
  return groups
    .filter((g) => g.key.startsWith('@'))
    .map((g) => ({
      label: g.key,
      type: 'namespace',
      detail: t('query.cmLogicalTable', { count: g.count.toLocaleString(loc) }),
      boost,
    }));
}

async function ensureColumnsWithTimeout(
  ensureFn: (groupKey: string) => Promise<ColumnInfo[]>,
  groupKey: string,
  timeoutMs = 1500
): Promise<ColumnInfo[]> {
  let timer: ReturnType<typeof setTimeout> | undefined;
  try {
    return await Promise.race([
      ensureFn(groupKey).catch(() => []),
      new Promise<ColumnInfo[]>((resolve) => {
        timer = setTimeout(() => resolve([]), timeoutMs);
      }),
    ]);
  } finally {
    if (timer !== undefined) clearTimeout(timer);
  }
}

async function buildTableCompletions(
  prefix: string,
  groups: GroupInfo[],
  searchFn: ((prefix: string) => Promise<SearchHit[]>) | undefined,
  context: CompletionContext
): Promise<Completion[] | null> {
  const t = getT();
  const seen = new Set<string>();
  const options: Completion[] = [];

  for (const o of logicalOptions(groups, 6)) {
    if (!seen.has(o.label)) {
      seen.add(o.label);
      options.push(o);
    }
  }
  for (const g of groups) {
    if (g.kind === 'single') {
      const label = g.templateName || g.key;
      if (label && !seen.has(label)) {
        seen.add(label);
        options.push({ label, type: 'class', detail: t('query.cmTable'), boost: 5 });
      }
    } else if (g.kind === 'auto' && g.templateName && !seen.has(g.templateName)) {
      seen.add(g.templateName);
      options.push({ label: g.templateName, type: 'class', detail: t('query.cmTemplateTable', { key: g.key }), boost: 3 });
    }
  }

  if (prefix.length >= 2) {
    if (searchFn) {
      try {
        const hits = await searchFn(prefix);
        if (context.aborted) return null;
        for (const h of hits) {
          if (!seen.has(h.tableName)) {
            seen.add(h.tableName);
            options.push({
              label: h.tableName,
              type: 'class',
              detail: h.groupKey === h.tableName ? t('query.cmTable') : t('query.cmShard', { key: h.groupKey }),
              boost: 1,
            });
          }
        }
      } catch {
        // Graceful fallback to local group names
      }
    } else {
      for (const g of groups) {
        let n = 0;
        for (const name of physicalNames(g)) {
          if (!name.toLowerCase().startsWith(prefix) || seen.has(name)) continue;
          seen.add(name);
          options.push({ label: name, type: 'class', detail: g.kind === 'single' ? t('query.cmTable') : t('query.cmShard', { key: g.key }), boost: 1 });
          if (++n >= 40) break;
        }
      }
    }
  }
  return options;
}

function tableFoldCompletion(
  dialectRef: { current: Dialect },
  schemaRef: { current: string | undefined },
  groupsRef: { current: GroupInfo[] },
  searchRef: { current?: (prefix: string) => Promise<SearchHit[]> },
  ensureColumnsRef: { current?: (groupKey: string) => Promise<ColumnInfo[]> },
  keywordSource: CompletionSource
) {
  return async (context: CompletionContext): Promise<CompletionResult | null> => {
    const node = syntaxTree(context.state).resolveInner(context.pos, -1);
    if (BLOCKED_SYNTAX_NODES.has(node.name)) return null;

    const word = context.matchBefore(/(?:[`"][^`"\n]+[`"]\.)?[@\w.]*/);
    const dialect = dialectRef.current;
    const doc = context.state.doc.length > MAX_ANALYZE ? '' : context.state.doc.toString();
    const stmt = doc ? statementAt(doc, splitStatements(doc, dialect), context.pos) : null;
    const stmtText = stmt ? stmt.text : '';
    const stmtPos = stmt ? context.pos - stmt.from : 0;
    const wordFrom = word?.from ?? context.pos;
    const wordFromRel = stmt ? Math.max(0, wordFrom - stmt.from) : 0;

    const ctx = analyzeSqlCompletion(stmtText, stmtPos, wordFromRel, dialect);
    if (ctx.role === 'none' || ctx.role === 'alias_def') return null;

    const text = word?.text ?? '';
    if (!word || (word.from === word.to && !context.explicit)) return null;

    const groups = groupsRef.current;

    if (ctx.role === 'shard_hint') {
      const t = getT();
      const logical = logicalTableIn(stmtText);
      const res = logical ? resolveTable(logical, groups) : null;
      const params = res?.group.route?.params ?? [];
      const used = new Set((ctx.hintUsedParams ?? []).map((p) => p.toLowerCase()));
      const options: Completion[] = params
        .filter((p) => !used.has(p.toLowerCase()))
        .map((p) => ({ label: p, apply: `${p}=`, type: 'property', detail: t('query.cmRouteParam'), boost: 10 }));
      return options.length ? { from: word.from, options, validFor: /^\w*$/ } : null;
    }

    const dot = text.lastIndexOf('.');
    const quotedQualMatch =
      dot <= 0 && ctx.inQuotedIdent
        ? /([`"][^`"\n]+[`"]|[@\w]+)\.\s*[`"]$/.exec(stmtText.slice(0, wordFromRel))
        : null;
    if (dot > 0 || quotedQualMatch) {
      const qualifier = (quotedQualMatch ? quotedQualMatch[1] : text.slice(0, dot)).replace(/[`"]/g, '');
      const member = quotedQualMatch ? text : text.slice(dot + 1);
      const memberFrom = quotedQualMatch ? word.from : word.from + dot + 1;
      if (ctx.role === 'table') {
        if (schemaRef.current && qualifier.toLowerCase() === schemaRef.current.toLowerCase()) {
          const options = await buildTableCompletions(member.toLowerCase(), groups, searchRef.current, context);
          return options ? { from: memberFrom, options } : null;
        }
        return null;
      }

      const aliases = stmt ? tableAliases(stmt.text, dialect) : {};
      const resolvedTarget = aliases[qualifier.toLowerCase()] ?? qualifier;
      const res = resolveTable(resolvedTarget, groups);
      if (!res) return null;

      let cols = res.group.columns;
      if (cols.length === 0 && ensureColumnsRef.current) {
        const fetched = await ensureColumnsWithTimeout(ensureColumnsRef.current, res.group.key);
        if (context.aborted) return null;
        const refreshed = resolveTable(resolvedTarget, groupsRef.current);
        cols = refreshed?.group.columns.length ? refreshed.group.columns : fetched;
      }
      return cols.length
        ? { from: memberFrom, options: columnOptions(res.group, cols, qualifier, false), validFor: /^\w*$/ }
        : null;
    }

    if (text.startsWith('@')) {
      if (ctx.role === 'table' || ctx.role === 'keyword') {
        return { from: word.from, options: logicalOptions(groups), validFor: /^@\w*$/ };
      }
      return null;
    }

    if (ctx.role === 'table') {
      const options = await buildTableCompletions(text.toLowerCase(), groups, searchRef.current, context);
      return options ? { from: word.from, options } : null;
    }

    if (ctx.role === 'column_only' || ctx.role === 'expression') {
      const refs = stmt ? referencedTables(stmt.text, dialect) : [];
      const aliases = stmt ? tableAliases(stmt.text, dialect) : {};
      const aliasForTable = new Map<string, string>();
      for (const [alias, tbl] of Object.entries(aliases)) {
        const lowerTbl = tbl.toLowerCase();
        if (!aliasForTable.has(lowerTbl)) aliasForTable.set(lowerTbl, alias);
      }

      const resolvedRefs: { refName: string; group: GroupInfo; qualifier: string }[] = [];
      const needLoad = new Set<string>();
      for (const t of refs) {
        const res = resolveTable(t, groups);
        if (!res) continue;
        const qualifier = aliasForTable.get(t.toLowerCase()) ?? t;
        resolvedRefs.push({ refName: t, group: res.group, qualifier });
        if (res.group.columns.length === 0) needLoad.add(res.group.key);
      }

      const loadedMap = new Map<string, ColumnInfo[]>();
      if (needLoad.size > 0 && ensureColumnsRef.current) {
        const ensureFn = ensureColumnsRef.current;
        await Promise.all(
          Array.from(needLoad).map(async (gk) => {
            const cols = await ensureColumnsWithTimeout(ensureFn, gk);
            if (cols.length > 0) loadedMap.set(gk, cols);
          })
        );
        if (context.aborted) return null;
      }

      const latestGroups = groupsRef.current;
      const latestByKey = new Map(latestGroups.map((g) => [g.key, g]));
      const entries = resolvedRefs.map((entry) => {
        const latestGroup = latestByKey.get(entry.group.key) ?? entry.group;
        const cols = latestGroup.columns.length > 0 ? latestGroup.columns : (loadedMap.get(entry.group.key) ?? entry.group.columns);
        return { ...entry, group: latestGroup, cols };
      });

      const colCounts = new Map<string, number>();
      if (entries.length > 1) {
        for (const e of entries) {
          const seenInEntry = new Set<string>();
          for (const c of e.cols) {
            const k = c.name.toLowerCase();
            if (!seenInEntry.has(k)) {
              seenInEntry.add(k);
              colCounts.set(k, (colCounts.get(k) ?? 0) + 1);
            }
          }
        }
      }

      const seen = new Set<string>();
      const options: Completion[] = [];
      for (const e of entries) {
        for (const c of e.cols) {
          const ambiguous = entries.length > 1 && (colCounts.get(c.name.toLowerCase()) ?? 0) > 1;
          for (const o of columnOptions(e.group, [c], e.qualifier, ambiguous)) {
            if (!seen.has(o.label)) {
              seen.add(o.label);
              options.push(o);
            }
          }
        }
      }

      if (ctx.role === 'column_only') {
        return { from: word.from, options, validFor: /^\w*$/ };
      }

      const t = getT();
      for (const [alias, tbl] of Object.entries(aliases)) {
        if (!seen.has(alias)) {
          seen.add(alias);
          options.push({ label: alias, type: 'constant', detail: t('query.cmAlias', { table: tbl }), boost: 4 });
        }
      }
      for (const tbl of refs) {
        if (!seen.has(tbl)) {
          seen.add(tbl);
          options.push({ label: tbl, type: 'class', detail: t('query.cmCurrentTable'), boost: 3 });
        }
      }
      for (const fn of COMMON_SQL_FUNCTIONS[dialect] ?? COMMON_SQL_FUNCTIONS.mysql) {
        if (!seen.has(fn)) {
          seen.add(fn);
          options.push({ label: fn, type: 'function', detail: t('query.cmFunction'), boost: 1 });
        }
      }

      const kwRes = await keywordSource(context);
      if (kwRes && !context.aborted) {
        for (const k of kwRes.options) {
          if (!seen.has(k.label)) {
            seen.add(k.label);
            options.push({ ...k, boost: -2 });
          }
        }
      }
      return { from: word.from, options };
    }

    if (ctx.afterTableTarget && !context.explicit && text.length < 2) {
      return null;
    }
    return keywordSource(context);
  };
}

function redisCompletionSource(groupsRef: { current: GroupInfo[] }): CompletionSource {
  const REDIS_COMMANDS: { cmd: string; detail: string; apply?: string; boost?: number }[] = [
    { cmd: 'SCAN', detail: 'O(1)/step cursor key scan', apply: 'SCAN 0 MATCH * COUNT 100', boost: 10 },
    { cmd: 'GET', detail: 'O(1) string value', boost: 9 },
    { cmd: 'SET', detail: 'O(1) set string [EX|PX|KEEPTTL]', boost: 8 },
    { cmd: 'MGET', detail: 'O(N) multi-key string get', boost: 6 },
    { cmd: 'TYPE', detail: 'O(1) key data type', boost: 8 },
    { cmd: 'TTL', detail: 'O(1) remaining seconds', boost: 8 },
    { cmd: 'PTTL', detail: 'O(1) remaining milliseconds', boost: 8 },
    { cmd: 'HGETALL', detail: 'O(N) hash fields (guarded >10k)', boost: 8 },
    { cmd: 'HSCAN', detail: 'O(1)/step cursor hash scan', apply: 'HSCAN  0 MATCH * COUNT 100', boost: 8 },
    { cmd: 'HSET', detail: 'O(1) set hash field', boost: 7 },
    { cmd: 'HDEL', detail: 'O(N) delete hash field', boost: 6 },
    { cmd: 'LRANGE', detail: 'O(S+N) list slice', boost: 7 },
    { cmd: 'LLEN', detail: 'O(1) list length', boost: 6 },
    { cmd: 'SSCAN', detail: 'O(1)/step cursor set scan', boost: 7 },
    { cmd: 'SADD', detail: 'O(1) add set member', boost: 6 },
    { cmd: 'SREM', detail: 'O(N) remove set member', boost: 6 },
    { cmd: 'ZRANGE', detail: 'O(log N + M) zset range', boost: 8 },
    { cmd: 'ZREVRANGE', detail: 'O(log N + M) descending zset', boost: 7 },
    { cmd: 'ZSCAN', detail: 'O(1)/step cursor zset scan', boost: 7 },
    { cmd: 'ZADD', detail: 'O(log N) upsert zset member', boost: 6 },
    { cmd: 'XRANGE', detail: 'O(N) stream entry slice', apply: 'XRANGE  - + COUNT 50', boost: 7 },
    { cmd: 'XLEN', detail: 'O(1) stream length', boost: 6 },
    { cmd: 'JSON.GET', detail: 'O(N) ReJSON path read', boost: 7 },
    { cmd: 'JSON.SET', detail: 'O(N) ReJSON path write', boost: 6 },
    { cmd: 'MEMORY USAGE', detail: 'O(N) sampled byte size', boost: 7 },
    { cmd: 'OBJECT ENCODING', detail: 'O(1) internal encoding', boost: 7 },
    { cmd: 'EXPIRE', detail: 'O(1) set TTL seconds', boost: 7 },
    { cmd: 'PERSIST', detail: 'O(1) remove TTL', boost: 6 },
    { cmd: 'UNLINK', detail: 'O(1) async non-blocking delete', boost: 7 },
    { cmd: 'INFO', detail: 'O(1) server & memory metrics', boost: 7 },
    { cmd: 'SLOWLOG GET', detail: 'O(N) slowlog entries', apply: 'SLOWLOG GET 25', boost: 6 },
    { cmd: 'CLIENT LIST', detail: 'O(N) connected sessions', boost: 6 },
    { cmd: 'ACL LIST', detail: 'O(N) ACL rules', boost: 5 },
    { cmd: 'CLUSTER SLOTS', detail: 'O(N) cluster slot map', boost: 5 },
  ];
  return (context: CompletionContext): CompletionResult | null => {
    const word = context.matchBefore(/[A-Za-z0-9_.:@{-][A-Za-z0-9_.:@{}-]*/);
    if (!word || (word.from === word.to && !context.explicit)) return null;
    const text = word.text.toLowerCase();
    const options: Completion[] = [];
    for (const c of REDIS_COMMANDS) {
      if (!text || c.cmd.toLowerCase().startsWith(text)) {
        options.push({
          label: c.cmd,
          type: 'keyword',
          detail: c.detail,
          apply: c.apply ?? c.cmd,
          boost: c.boost ?? 5,
        });
      }
    }
    for (const g of groupsRef.current) {
      const sample = g.templateName || g.key.replace(/^@/, '');
      if (!text || sample.toLowerCase().includes(text) || g.key.toLowerCase().includes(text)) {
        options.push({
          label: sample,
          type: 'class',
          detail: `${g.displayName} (${g.namePattern})`,
          boost: 4,
        });
      }
    }
    return options.length > 0 ? { from: word.from, options } : null;
  };
}

function mongoCompletionSource(groupsRef: { current: GroupInfo[] }): CompletionSource {
  return (context: CompletionContext): CompletionResult | null => {
    const t = getT();
    const methods: Completion[] = [
      { label: 'find', type: 'method', detail: t('query.cmMongoFind'), apply: 'find({})', boost: 8 },
      { label: 'findOne', type: 'method', detail: t('query.cmMongoFindOne'), apply: 'findOne({})', boost: 7 },
      { label: 'aggregate', type: 'method', detail: t('query.cmMongoAggregate'), apply: 'aggregate([])', boost: 8 },
      { label: 'countDocuments', type: 'method', detail: t('query.cmMongoCount'), apply: 'countDocuments({})', boost: 6 },
      { label: 'distinct', type: 'method', detail: t('query.cmMongoDistinct'), boost: 5 },
      { label: 'updateOne', type: 'method', detail: t('query.cmMongoUpdateOne'), boost: 5 },
      { label: 'updateMany', type: 'method', detail: t('query.cmMongoUpdateMany'), boost: 4 },
      { label: 'deleteOne', type: 'method', detail: t('query.cmMongoDeleteOne'), boost: 4 },
      { label: 'explain', type: 'method', detail: t('query.cmMongoExplain'), apply: 'explain("executionStats")', boost: 6 },
      { label: 'getIndexes', type: 'method', detail: t('query.cmMongoGetIndexes'), apply: 'getIndexes()', boost: 5 },
      { label: 'createIndex', type: 'method', detail: t('query.cmMongoCreateIndex'), boost: 5 },
      { label: 'ObjectId', type: 'function', detail: 'BSON ObjectId', apply: 'ObjectId("")', boost: 6 },
      { label: 'ISODate', type: 'function', detail: 'BSON Date', apply: 'ISODate("")', boost: 6 },
      { label: 'NumberLong', type: 'function', detail: 'BSON Int64', apply: 'NumberLong("")', boost: 5 },
      { label: 'NumberDecimal', type: 'function', detail: 'BSON Decimal128', apply: 'NumberDecimal("")', boost: 5 },
      { label: '$match', type: 'keyword', detail: t('query.cmStageMatch'), boost: 5 },
      { label: '$group', type: 'keyword', detail: t('query.cmStageGroup'), boost: 5 },
      { label: '$project', type: 'keyword', detail: t('query.cmStageProject'), boost: 5 },
      { label: '$unwind', type: 'keyword', detail: t('query.cmStageUnwind'), boost: 5 },
      { label: '$sort', type: 'keyword', detail: t('query.cmStageSort'), boost: 5 },
      { label: '$limit', type: 'keyword', detail: t('query.cmStageLimit'), boost: 5 },
      { label: '$set', type: 'keyword', detail: t('query.cmStageSet'), boost: 5 },
    ];
    const word = context.matchBefore(/[\w.$]*/);
    if (!word || (word.from === word.to && !context.explicit)) return null;
    const text = word.text;
    const options: Completion[] = [];
    if (text.startsWith('db.')) {
      const prefix = text.slice(3).toLowerCase();
      for (const g of groupsRef.current) {
        const name = g.templateName || g.key.replace(/^@/, '');
        if (!prefix || name.toLowerCase().startsWith(prefix)) {
          options.push({ label: name, type: 'class', detail: t('query.cmCollection'), boost: 10 });
        }
      }
      return { from: word.from + 3, options };
    }
    const dot = text.lastIndexOf('.');
    if (dot >= 0) {
      const mFrom = word.from + dot + 1;
      return { from: mFrom, options: methods.filter((m) => !m.label.startsWith('$')) };
    }
    return { from: word.from, options: methods };
  };
}

function languageFor(
  dialect: Dialect,
  dialectRef: { current: Dialect },
  schemaRef: { current: string | undefined },
  groupsRef: { current: GroupInfo[] },
  searchRef: { current?: (prefix: string) => Promise<SearchHit[]> },
  ensureColumnsRef: { current?: (groupKey: string) => Promise<ColumnInfo[]> }
): Extension {
  if (dialect === 'mongodb') {
    const js = javascript();
    return [
      dialectFacet.of(dialect),
      new LanguageSupport(js.language, [
        js.language.data.of({
          autocomplete: mongoCompletionSource(groupsRef),
        }),
      ]),
    ];
  }
  if (dialect === 'redis') {
    const js = javascript();
    return [
      dialectFacet.of(dialect),
      new LanguageSupport(js.language, [
        js.language.data.of({
          autocomplete: redisCompletionSource(groupsRef),
        }),
      ]),
    ];
  }
  const sqlDialect = dialect === 'sqlite' ? SQLite : dialect === 'postgres' ? PostgreSQL : MySQL;
  const keywordSource = keywordCompletionSource(sqlDialect, true);
  return [
    dialectFacet.of(dialect),
    new LanguageSupport(sqlDialect.language, [
      sqlDialect.language.data.of({
        autocomplete: tableFoldCompletion(dialectRef, schemaRef, groupsRef, searchRef, ensureColumnsRef, keywordSource),
      }),
    ]),
  ];
}

// ---------- component ----------

export const SqlEditor = forwardRef<SqlEditorHandle, SqlEditorProps>(function SqlEditor(
  { docId, initialDoc, dialect, theme, schemaName, groups, onSearchTables, onEnsureColumns, onChange, onCursor },
  ref
) {
  const hostRef = useRef<HTMLDivElement | null>(null);
  const viewRef = useRef<EditorView | null>(null);
  const states = useRef(new Map<string, EditorState>());
  const dialects = useRef(new Map<string, Dialect>());
  const currentDoc = useRef(docId);
  const dialectRef = useRef(dialect);
  const schemaRef = useRef(schemaName);
  const groupsRef = useRef(groups);
  const searchRef = useRef(onSearchTables);
  const ensureColumnsRef = useRef(onEnsureColumns);
  const cb = useRef({ onChange, onCursor });
  const langComp = useRef(new Compartment());
  const themeComp = useRef(new Compartment());
  const themeRef = useRef(theme);
  const preloadTimerRef = useRef<number | null>(null);

  dialectRef.current = dialect;
  schemaRef.current = schemaName;
  groupsRef.current = groups;
  searchRef.current = onSearchTables;
  ensureColumnsRef.current = onEnsureColumns;
  cb.current = { onChange, onCursor };
  themeRef.current = theme;

  const preloadReferencedSchemas = (state: EditorState) => {
    const ensureFn = ensureColumnsRef.current;
    const currentGroups = groupsRef.current;
    if (!ensureFn || currentGroups.length === 0 || state.doc.length > MAX_ANALYZE) return;

    const text = state.doc.toString();
    const activeDialect = dialectRef.current;
    const stmts = splitStatements(text, activeDialect);
    const activeStmt = statementAt(text, stmts, state.selection.main.head);

    const candidateTables: string[] = [];
    if (activeStmt) {
      candidateTables.push(...referencedTables(activeStmt.text, activeDialect));
    }
    for (const s of stmts) {
      if (candidateTables.length >= 5) break;
      for (const t of referencedTables(s.text, activeDialect)) {
        if (!candidateTables.includes(t)) candidateTables.push(t);
        if (candidateTables.length >= 5) break;
      }
    }

    const seenKeys = new Set<string>();
    for (const t of candidateTables) {
      const res = resolveTable(t, currentGroups);
      if (res && res.group.columns.length === 0 && !seenKeys.has(res.group.key)) {
        seenKeys.add(res.group.key);
        void ensureFn(res.group.key);
      }
    }
  };

  const schedulePreload = (state: EditorState) => {
    if (preloadTimerRef.current !== null) window.clearTimeout(preloadTimerRef.current);
    preloadTimerRef.current = window.setTimeout(() => {
      preloadTimerRef.current = null;
      preloadReferencedSchemas(state);
    }, 120);
  };

  const report = (state: EditorState) => {
    const head = state.selection.main.head;
    const line = state.doc.lineAt(head);
    const { stmt, count } = currentStatement(state);
    cb.current.onCursor({
      line: line.number,
      col: head - line.from + 1,
      selectedChars: Math.abs(state.selection.main.to - state.selection.main.from),
      statement: stmt,
      statementCount: count,
    });
  };

  const createState = (doc: string, d: Dialect) =>
    EditorState.create({
      doc,
      extensions: [
        basicSetup,
        langComp.current.of(languageFor(d, dialectRef, schemaRef, groupsRef, searchRef, ensureColumnsRef)),
        themeComp.current.of(editorTheme(themeRef.current)),
        syntaxHighlighting(highlight),
        statementField,
        logicalMarks,
        hintMarks,
        EditorView.updateListener.of((u) => {
          if (u.docChanged) {
            cb.current.onChange(currentDoc.current, u.state.doc.toString());
            schedulePreload(u.state);
          }
          if (u.docChanged || u.selectionSet) report(u.state);
        }),
      ],
    });

  useEffect(() => {
    if (!hostRef.current) return;
    const state = createState(initialDoc, dialect);
    dialects.current.set(docId, dialect);
    const view = new EditorView({ state, parent: hostRef.current });
    viewRef.current = view;
    report(state);
    preloadReferencedSchemas(state);
    return () => {
      if (preloadTimerRef.current !== null) {
        window.clearTimeout(preloadTimerRef.current);
        preloadTimerRef.current = null;
      }
      view.destroy();
      viewRef.current = null;
    };
  }, []);

  useEffect(() => {
    const view = viewRef.current;
    if (!view || currentDoc.current === docId) return;
    states.current.set(currentDoc.current, view.state);
    currentDoc.current = docId;
    const saved = states.current.get(docId);
    view.setState(saved ?? createState(initialDoc, dialect));
    if (!saved) dialects.current.set(docId, dialect);
    view.dispatch({ effects: themeComp.current.reconfigure(editorTheme(themeRef.current)) });
    report(view.state);
    preloadReferencedSchemas(view.state);
  }, [docId]);

  useEffect(() => {
    const view = viewRef.current;
    if (!view || dialects.current.get(docId) === dialect) return;
    dialects.current.set(docId, dialect);
    view.dispatch({ effects: langComp.current.reconfigure(languageFor(dialect, dialectRef, schemaRef, groupsRef, searchRef, ensureColumnsRef)) });
  }, [dialect, docId]);

  useEffect(() => {
    if (viewRef.current && groups.length > 0 && onEnsureColumns) {
      preloadReferencedSchemas(viewRef.current.state);
    }
  }, [groups, onEnsureColumns]);

  useEffect(() => {
    viewRef.current?.dispatch({ effects: themeComp.current.reconfigure(editorTheme(theme)) });
  }, [theme]);

  useImperativeHandle(
    ref,
    () => ({
      focus: () => viewRef.current?.focus(),
      getText: () => viewRef.current?.state.doc.toString() ?? '',
      getSelection: () => {
        const v = viewRef.current;
        if (!v) return null;
        const { from, to } = v.state.selection.main;
        if (from === to) return null;
        return { from, to, text: v.state.sliceDoc(from, to) };
      },
      getCursorStatement: () => (viewRef.current ? currentStatement(viewRef.current.state).stmt : null),
      replaceRange: (from, to, insert) => {
        const v = viewRef.current;
        if (!v) return;
        const max = v.state.doc.length;
        v.dispatch({ changes: { from: Math.max(0, Math.min(from, max)), to: Math.max(0, Math.min(to, max)), insert } });
      },
      applyChanges: (changes) => {
        const v = viewRef.current;
        if (!v || !changes.length) return;
        const max = v.state.doc.length;
        const clamped = changes
          .map((c) => {
            const from = Math.max(0, Math.min(c.from, max));
            const to = Math.max(from, Math.min(c.to, max));
            return { from, to, insert: c.insert };
          })
          .sort((a, b) => a.from - b.from);
        const sel = v.state.selection.main;
        const touchesSelection = sel.from !== sel.to && clamped.some((c) => c.from <= sel.to && c.to >= sel.from);
        const tr = v.state.update({ changes: clamped });
        if (touchesSelection) {
          const pos = Math.min(tr.state.doc.length, tr.changes.mapPos(sel.head, 1));
          v.dispatch({ changes: clamped, selection: EditorSelection.cursor(pos) });
        } else {
          v.dispatch({ changes: clamped });
        }
      },
      insertAtCursor: (text) => {
        const v = viewRef.current;
        if (!v) return;
        v.dispatch(v.state.replaceSelection(text));
        v.focus();
      },
      replaceAll: (text) => {
        const v = viewRef.current;
        if (!v) return;
        v.dispatch({ changes: { from: 0, to: v.state.doc.length, insert: text } });
      },
      gotoLine: (line) => {
        const v = viewRef.current;
        if (!v) return;
        const l = v.state.doc.line(Math.min(Math.max(1, line), v.state.doc.lines));
        v.dispatch({ selection: EditorSelection.cursor(l.from), effects: EditorView.scrollIntoView(l.from, { y: 'center' }) });
        v.focus();
      },
      lineOf: (offset) => viewRef.current?.state.doc.lineAt(Math.min(offset, viewRef.current.state.doc.length)).number ?? 1,
      wordAtCursor: () => {
        const v = viewRef.current;
        if (!v) return null;
        const pos = v.state.selection.main.head;
        const line = v.state.doc.lineAt(pos);
        const text = line.text;
        let a = pos - line.from;
        let b = a;
        while (a > 0 && /[\w@.`"]/.test(text[a - 1])) a--;
        while (b < text.length && /[\w`"]/.test(text[b])) b++;
        const word = text.slice(a, b).replace(/[`"]/g, '');
        return word ? word.slice(word.lastIndexOf('.') + 1) || word : null;
      },
      forget: (id) => {
        states.current.delete(id);
        dialects.current.delete(id);
      },
    }),
    []
  );

  return <div className="editor-cm" ref={hostRef} style={{ flex: 1, minWidth: 0, display: 'flex' }} />;
});
