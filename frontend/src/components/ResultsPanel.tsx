import { useCallback, useEffect, useMemo, useState, type MouseEvent as ReactMouseEvent, type ReactNode } from 'react';
import { Icon } from './Icon';
import { ContextMenu, type MenuItem } from './ContextMenu';
import { ResultGrid, formatCell, type GridContextMenuEvent } from './ResultGrid';
import { CellInspector } from './CellInspector';
import { MongoBsonTree, type MongoNodeEdit } from './MongoBsonTree';
import { PlanView } from './PlanView';
import { RedisCollectionAddBar, RedisKeyHeaderBar, RedisStringValueEditor, detectRedisStringDefaultMode, type RedisMutationAction } from './RedisWorkbench';
import { formatRedisTabKey } from '../lib/redisTree';
import { quoteRedisArg } from '../lib/sql';
import {
  type Dialect,
  type MongoGenerateSetResult,
  generateSafeDeleteSQL,
  generateSafeUpdateSQL,
  loadCellFullBackend,
  mongoGenerateMutationBackend,
  redisGenerateMutationBackend,
} from '../api/client';
import { isCellTruncated, isMissingCell, isMySQLFamily, unwrapCell, usesDoubleQuoteIdent } from '../lib/cell';
import { ejsonToShellLiteral, formatMongoCollRef, tryEncodeMongoValueToEjson } from '../lib/mongoHelpers';
import { type ConnectionInfo, formatCount } from '../demo/catalog';
import { useI18n, type TranslateFn } from '../i18n';
import type { ApplyMutationItem, HistoryEntry, PendingEdit, QueryRunState, ResultColumn, ResultSet, ResultsView, Row, SelectionStats } from '../types';

interface ResultsPanelProps {
  run: QueryRunState;
  conn: ConnectionInfo;
  db: string;
  demoMode?: boolean;
  rowHeight: number;
  history: HistoryEntry[];
  onView: (v: ResultsView) => void;
  onStageEdit: (rsId: string, e: PendingEdit) => void;
  onStageDeleteRows: (rsId: string, rowIndices: number[], mode: 'toggle' | 'mark' | 'unmark') => void;
  onUndoPending: (rsId: string) => void;
  onDiscard: (rsId: string) => void;
  onApply: (rsId: string, items: ApplyMutationItem[], skipped: number) => void;
  onRefreshResult?: (rs: ResultSet) => void;
  onLoadMore: (rsId: string) => void;
  onExactCount: (rsId: string) => Promise<{ count: number; ms: number } | null>;
  onStreamExport: (rs: ResultSet) => void;
  onGotoLine: (line: number) => void;
  onOpenSql: (sql: string, title: string) => void;
  onOpenHistoryEntry?: (entry: HistoryEntry) => void;
  onInsertSql: (sql: string) => void;
  onRunMongoSnippet?: (mql: string, targetDb?: string) => void;
  onMongoInsertDoc?: (collection: string, initialDocEjson?: string, targetDb?: string) => void;
  onMongoCloneDoc?: (collection: string, docEjson: string, targetDb?: string) => void;
  onMongoReplaceDoc?: (collection: string, docEjson: string, targetDb?: string) => void;
  hasRedisScanBack?: boolean;
  onBackToRedisScan?: () => void;
  onOpenRedisKey?: (key: string) => void;
  onRefreshRedisKey?: (key: string, isRename?: boolean) => void;
  onRunRedisMutation?: (action: RedisMutationAction) => void;
  onApplyRedisSuggestion?: (cmd: string) => void;
  redisCommandDrawer?: ReactNode;
  redisCmdDrawerOpen?: boolean;
  redisNativeCommand?: string;
  onToggleRedisCmdDrawer?: () => void;
  onCopyRedisCommand?: () => void;
  onSaveRedisQuery?: () => void;
  onExplain: (mode: 'estimate' | 'analyze') => void;
  onSelectionStats: (s: SelectionStats | null) => void;
  onCopy: (text: string, what: string) => void;
  onNotify?: (msg: string) => void;
  onCapacity: () => void;
  onCancel: () => void;
}

const NO_EDITS: PendingEdit[] = [];
const NO_DELETES: number[] = [];

interface GeneratedMutation {
  kind: 'update' | 'delete';
  rowIndex: number;
  edit?: PendingEdit;
  sql: string;
  needsManualWhere: boolean;
  keySource: string;
}

function shortText(s: string, maxLen = 28): string {
  return s.length > maxLen ? `${s.slice(0, maxLen)}…` : s;
}

function hasReliableRowKey(rs: ResultSet, dataIndex: number): boolean {
  const row = rs.rows[dataIndex];
  if (!row) return false;
  const isUsableKey = (k: string) => row[k] !== null && row[k] !== undefined && !isCellTruncated(row[k]);
  if (rs.primaryKeys.length > 0 && rs.primaryKeys.every(isUsableKey)) return true;
  return rs.uniqueKeys.some((cols) => cols.length > 0 && cols.every(isUsableKey));
}

function quoteIdentClient(ident: string, dialect: Dialect): string {
  return usesDoubleQuoteIdent(dialect) ? `"${ident.replace(/"/g, '""')}"` : `\`${ident.replace(/`/g, '``')}\``;
}

function buildWhereCondition(col: ResultColumn, values: unknown[], dialect: Dialect): string {
  const qCol = quoteIdentClient(col.name, dialect);
  const seen = new Set<string>();
  const nonNullLits: string[] = [];
  let hasNull = false;
  for (const raw of values) {
    const uv = unwrapCell(raw);
    if (uv === null || uv === undefined) {
      hasNull = true;
      continue;
    }
    const lit = sqlLiteral(uv, col.rawNumeric, dialect);
    if (!seen.has(lit)) {
      seen.add(lit);
      nonNullLits.push(lit);
    }
  }
  if (nonNullLits.length === 0) return `${qCol} IS NULL`;
  if (nonNullLits.length === 1 && !hasNull) return `${qCol} = ${nonNullLits[0]}`;
  const inPart = nonNullLits.length === 1 ? `${qCol} = ${nonNullLits[0]}` : `${qCol} IN (${nonNullLits.join(', ')})`;
  return hasNull ? `(${inPart} OR ${qCol} IS NULL)` : inPart;
}

function sqlLiteral(v: unknown, rawNum = false, dialect: Dialect = 'mysql'): string {
  const uv = unwrapCell(v);
  if (uv === null || uv === undefined) return 'NULL';
  if (typeof uv === 'boolean') return dialect === 'sqlite' ? (uv ? '1' : '0') : String(uv);
  if (typeof uv === 'number') return String(uv);
  if (rawNum && /^-?\d+(\.\d+)?$/.test(String(uv).trim())) return String(uv).trim();
  const s = String(uv);
  const escaped = isMySQLFamily(dialect) ? s.replace(/\\/g, '\\\\').replace(/'/g, "''") : s.replace(/'/g, "''");
  return `'${escaped}'`;
}

function copyRowsAs(kind: string, rs: ResultSet, rows: Row[], dialect: Dialect): string {
  const cols = rs.columns.filter((c) => !c.provenance);
  const cell = (r: Row, name: string) => {
    const col = rs.columns.find((c) => c.name === name)!;
    return formatCell(r[name], col);
  };
  const q = (s: string) => (usesDoubleQuoteIdent(dialect) ? `"${s.replace(/"/g, '""')}"` : `\`${s.replace(/`/g, '``')}\``);
  switch (kind) {
    case 'csv':
      return [
        cols.map((c) => c.name).join(','),
        ...rows.map((r) =>
          cols
            .map((c) => {
              const s = cell(r, c.name);
              return /[",\n]/.test(s) ? `"${s.replace(/"/g, '""')}"` : s;
            })
            .join(',')
        ),
      ].join('\n');
    case 'md':
      return [
        `| ${cols.map((c) => c.name).join(' | ')} |`,
        `| ${cols.map((c) => (c.numeric ? '---:' : '---')).join(' | ')} |`,
        ...rows.map((r) => `| ${cols.map((c) => cell(r, c.name).replace(/\|/g, '\\|')).join(' | ')} |`),
      ].join('\n');
    case 'json':
      return JSON.stringify(
        rows.map((r) => Object.fromEntries(cols.map((c) => [c.name, unwrapCell(r[c.name]) ?? null]))),
        null,
        2
      );
    case 'insert':
      return rows
        .map((r) => {
          const table = String(r._shard_table ?? rs.sourceTable ?? 'table_name');
          return `INSERT INTO ${q(table)} (${cols.map((c) => q(c.name)).join(', ')}) VALUES (${cols.map((c) => sqlLiteral(r[c.name], c.rawNumeric, dialect)).join(', ')});`;
        })
        .join('\n');
    default:
      return [cols.map((c) => c.name).join('\t'), ...rows.map((r) => cols.map((c) => cell(r, c.name)).join('\t'))].join('\n');
  }
}

function copyAs(kind: string, rs: ResultSet, dialect: Dialect): string {
  return copyRowsAs(kind, rs, rs.rows, dialect);
}

function download(name: string, text: string, type: string) {
  const blob = new Blob([text], { type });
  const url = URL.createObjectURL(blob);
  const a = document.createElement('a');
  a.href = url;
  a.download = name;
  a.click();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}

function ejsonTypeAndValue(ejsonStr: string): { typeLabel: string; val: unknown } {
  let v: unknown = null;
  try {
    v = JSON.parse(ejsonStr);
  } catch {
    return { typeLabel: 'String', val: ejsonStr };
  }
  if (v === null) return { typeLabel: 'Null', val: null };
  if (typeof v === 'boolean') return { typeLabel: 'Boolean', val: v };
  if (typeof v === 'number') return { typeLabel: Number.isInteger(v) ? 'Int32' : 'Double', val: v };
  if (typeof v === 'string') return { typeLabel: 'String', val: v };
  if (Array.isArray(v)) return { typeLabel: 'Array', val: v };
  if (typeof v === 'object') {
    const obj = v as Record<string, unknown>;
    if ('$oid' in obj) return { typeLabel: 'ObjectId', val: v };
    if ('$numberLong' in obj) return { typeLabel: 'Int64', val: v };
    if ('$numberInt' in obj) return { typeLabel: 'Int32', val: v };
    if ('$numberDecimal' in obj) return { typeLabel: 'Decimal128', val: v };
    if ('$numberDouble' in obj) return { typeLabel: 'Double', val: v };
    if ('$date' in obj) return { typeLabel: 'Date', val: v };
    if ('$timestamp' in obj) return { typeLabel: 'Timestamp', val: v };
    if ('$binary' in obj) return { typeLabel: 'Binary', val: v };
    if ('$regularExpression' in obj) return { typeLabel: 'Regex', val: v };
    if ('$minKey' in obj) return { typeLabel: 'MinKey', val: v };
    if ('$maxKey' in obj) return { typeLabel: 'MaxKey', val: v };
    return { typeLabel: 'Object', val: v };
  }
  return { typeLabel: 'Unknown', val: v };
}

function buildNestedGetFieldExpr(segs: string[]): string {
  let cur = '"$$ROOT"';
  for (const s of segs) {
    cur = `{ $getField: { field: { $literal: ${JSON.stringify(s)} }, input: ${cur} } }`;
  }
  return cur;
}

function buildNestedUnsetFieldExpr(segs: string[]): string {
  if (segs.length === 1) {
    return `{ $unsetField: { field: { $literal: ${JSON.stringify(segs[0])} }, input: "$$ROOT" } }`;
  }
  const build = (idx: number, inputExpr: string): string => {
    const fieldLit = `{ $literal: ${JSON.stringify(segs[idx])} }`;
    if (idx === segs.length - 1) {
      return `{ $unsetField: { field: ${fieldLit}, input: ${inputExpr} } }`;
    }
    const childInput = `{ $ifNull: [{ $getField: { field: ${fieldLit}, input: ${inputExpr} } }, {}] }`;
    const childVal = build(idx + 1, childInput);
    return `{ $setField: { field: ${fieldLit}, input: ${inputExpr}, value: ${childVal} } }`;
  };
  return build(0, '"$$ROOT"');
}

function buildLocalMongoSet(edit: MongoNodeEdit & { collection: string }, guardOld: boolean, t: TranslateFn, targetDb?: string): MongoGenerateSetResult {
  const collRef = formatMongoCollRef(edit.collection, targetDb);
  const idLit = ejsonToShellLiteral(edit.docIdEjson);
  const newLit = ejsonToShellLiteral(edit.newValueEjson);
  const dotPath = edit.pathSegments.join('.');
  const unsafe = edit.pathSegments.some((seg) => seg.includes('.') || seg.startsWith('$'));
  const op = edit.op ?? 'set';

  let filterStr = `{ _id: ${idLit}`;
  if (guardOld) {
    if (unsafe) {
      const getExpr = buildNestedGetFieldExpr(edit.pathSegments);
      if (edit.oldMissing) {
        filterStr += `, $expr: { $eq: [{ $type: ${getExpr} }, "missing"] }`;
      } else {
        filterStr += `, $expr: { $eq: [${getExpr}, { $literal: ${ejsonToShellLiteral(edit.oldValueEjson)} }] }`;
      }
    } else if (edit.oldMissing) {
      filterStr += `, ${JSON.stringify(dotPath)}: { $exists: false }`;
    } else {
      filterStr += `, ${JSON.stringify(dotPath)}: ${ejsonToShellLiteral(edit.oldValueEjson)}`;
    }
  }
  filterStr += ' }';

  const oldType = edit.oldMissing ? 'Missing' : ejsonTypeAndValue(edit.oldValueEjson).typeLabel;
  const newType = ejsonTypeAndValue(edit.newValueEjson).typeLabel;
  const typeChangeNote = op !== 'unset' && op !== 'push' && !edit.oldMissing && oldType !== newType ? t('results.mongoTypeChange', { old: oldType, new: newType }) : undefined;

  if (op === 'unset') {
    if (unsafe) {
      const unsetFilterStr = `{ _id: ${idLit} }`;
      return {
        statement: `${collRef}.updateOne(\n  ${unsetFilterStr},\n  [{ $replaceWith: ${buildNestedUnsetFieldExpr(edit.pathSegments)} }]\n)`,
        usedSetField: true,
      };
    }
    return {
      statement: `${collRef}.updateOne(\n  ${filterStr},\n  { $unset: { ${JSON.stringify(dotPath)}: "" } }\n)`,
      usedSetField: false,
    };
  }

  if (op === 'push') {
    if (unsafe) {
      const buildPushRec = (segs: string[], inputExpr: string): string => {
        const head = segs[0];
        const fieldLit = `{ $literal: ${JSON.stringify(head)} }`;
        if (segs.length === 1) {
          const curField = `{ $getField: { field: ${fieldLit}, input: ${inputExpr} } }`;
          const arrExpr = `{ $concatArrays: [{ $cond: [{ $isArray: ${curField} }, ${curField}, []] }, [{ $literal: ${newLit} }]] }`;
          return `{ $setField: { field: ${fieldLit}, input: ${inputExpr}, value: ${arrExpr} } }`;
        }
        const subGet = `{ $ifNull: [{ $getField: { field: ${fieldLit}, input: ${inputExpr} } }, {}] }`;
        return `{ $setField: { field: ${fieldLit}, input: ${inputExpr}, value: ${buildPushRec(segs.slice(1), subGet)} } }`;
      };
      return {
        statement: `${collRef}.updateOne(\n  { _id: ${idLit} },\n  [{ $replaceWith: ${buildPushRec(edit.pathSegments, '"$$ROOT"')} }]\n)`,
        usedSetField: true,
      };
    }
    return {
      statement: `${collRef}.updateOne(\n  { _id: ${idLit} },\n  { $push: { ${JSON.stringify(dotPath)}: ${newLit} } }\n)`,
      usedSetField: false,
    };
  }

  if (unsafe) {
    let expr = `"$$ROOT"`;
    const buildRec = (segs: string[], inputExpr: string): string => {
      const head = segs[0];
      const fieldLit = `{ $literal: ${JSON.stringify(head)} }`;
      if (segs.length === 1) {
        return `{ $setField: { field: ${fieldLit}, input: ${inputExpr}, value: { $literal: ${newLit} } } }`;
      }
      const subGet = `{ $ifNull: [{ $getField: { field: ${fieldLit}, input: ${inputExpr} } }, {}] }`;
      const inner = buildRec(segs.slice(1), subGet);
      return `{ $setField: { field: ${fieldLit}, input: ${inputExpr}, value: ${inner} } }`;
    };
    expr = buildRec(edit.pathSegments, `"$$ROOT"`);
    return {
      statement: `${collRef}.updateOne(\n  ${filterStr},\n  [{ $replaceWith: ${expr} }]\n)`,
      usedSetField: true,
      typeChangeNote,
    };
  }

  return {
    statement: `${collRef}.updateOne(\n  ${filterStr},\n  { $set: { ${JSON.stringify(dotPath)}: ${newLit} } }\n)`,
    usedSetField: false,
    typeChangeNote,
  };
}

export function ResultsPanel(props: ResultsPanelProps) {
  const { locale, t } = useI18n();
  const { run, conn, db, demoMode, rowHeight, history } = props;
  const outcome = run.outcome;
  const sets = outcome?.resultSets ?? [];
  const view = run.view;
  const rs = view.kind === 'result' ? sets[view.index] : undefined;
  const pending = (rs && run.pending[rs.id]) || NO_EDITS;
  const pendingDeletes = (rs && run.pendingDeletes?.[rs.id]) || NO_DELETES;
  const pendingDeleteSet = useMemo(() => new Set(pendingDeletes), [pendingDeletes]);
  const activeEdits = useMemo(() => pending.filter((p) => !pendingDeleteSet.has(p.rowIndex)), [pending, pendingDeleteSet]);
  const isMongo = conn.dialect === 'mongodb';
  const isRedis = conn.dialect === 'redis';
  const hasDocs = Boolean(isMongo && rs?.docsEjson && rs.docsEjson.length > 0);
  const singleRedisSet = isRedis && sets.length === 1 && sets[0]?.redisKey && sets[0].redisKey.type !== 'none' ? sets[0] : undefined;
  const headerRedisMeta = singleRedisSet?.redisKey;
  const isSingleRedisKey = Boolean(headerRedisMeta);
  const redisMeta = isRedis ? rs?.redisKey : undefined;
  const isRedisStringType = Boolean(redisMeta && ['string', 'rejson-rl'].includes(redisMeta.type.toLowerCase()));
  const isRedisCollection = Boolean(redisMeta && ['hash', 'list', 'set', 'zset', 'stream'].includes(redisMeta.type.toLowerCase()));
  const isRedisScanSet = Boolean(
    isRedis &&
      rs &&
      !redisMeta &&
      rs.columns.some((c) => c.name === 'key') &&
      rs.columns.some((c) => c.name === 'type')
  );

  const [filter, setFilter] = useState('');
  const [filtered, setFiltered] = useState(0);
  const [selectedRowIndices, setSelectedRowIndices] = useState<number[]>([]);
  const [clearSelSeq, setClearSelSeq] = useState(0);
  const [menu, setMenu] = useState<{ x: number; y: number; items: MenuItem[]; anchor?: HTMLElement | null } | null>(null);
  const [showSql, setShowSql] = useState(false);
  const [generated, setGenerated] = useState<GeneratedMutation[]>([]);
  const [counts, setCounts] = useState<Record<string, { state: 'running' | 'done'; count?: number; ms?: number }>>({});
  const [inspected, setInspected] = useState<{ col: ResultColumn; value: unknown; rowIndex: number } | null>(null);
  const [mongoView, setMongoView] = useState<'grid' | 'split' | 'tree' | 'ejson'>('split');
  const [mongoGuardOld, setMongoGuardOld] = useState(true);
  const [redisStringMode, setRedisStringMode] = useState<'pretty' | 'raw' | 'hex' | 'grid' | null>(null);
  const defaultRedisStringMode = useMemo(() => (rs && isRedisStringType ? detectRedisStringDefaultMode(rs) : 'raw'), [rs, isRedisStringType]);
  const effectiveRedisStringMode = redisStringMode ?? defaultRedisStringMode;
  const [redisAddOpen, setRedisAddOpen] = useState(false);
  const [mongoEdit, setMongoEdit] = useState<(MongoNodeEdit & { collection: string; sourceDb?: string }) | null>(null);
  const [mongoSetRes, setMongoSetRes] = useState<MongoGenerateSetResult | null>(null);
  const [gridMongoDraft, setGridMongoDraft] = useState<{
    rowIndex: number;
    column: string;
    pathSegments: string[];
    docIdEjson: string;
    oldValueEjson: string;
    oldMissing: boolean;
    value: string;
    targetType: string;
  } | null>(null);

  const effectiveMongoDb = isMongo && rs?.sourceDb ? rs.sourceDb : db;
  const needsSiblingDb = Boolean(isMongo && rs?.sourceDb && rs.sourceDb !== db);
  const isMongoFindResult = Boolean(
    isMongo && rs?.sourceTable && rs.sourceTable !== '$cmd' && (rs.mongoOp === 'find' || rs.mongoOp === 'findOne')
  );
  const isMongoFullDocResult = Boolean(isMongoFindResult && !rs?.mongoHasProjection);

  useEffect(() => {
    setFilter('');
    setSelectedRowIndices([]);
    setClearSelSeq((n) => n + 1);
    setInspected(null);
    setMongoEdit(null);
    setMongoSetRes(null);
    setGridMongoDraft(null);
    setRedisStringMode(null);
    setRedisAddOpen(false);
  }, [rs?.id]);

  useEffect(() => {
    if (!mongoEdit) {
      setMongoSetRes(null);
      return;
    }
    const editDb = mongoEdit.sourceDb && mongoEdit.sourceDb !== db ? mongoEdit.sourceDb : undefined;
    if (demoMode) {
      setMongoSetRes(buildLocalMongoSet(mongoEdit, mongoGuardOld, t, editDb));
      return;
    }
    let live = true;
    mongoGenerateMutationBackend({
      op: mongoEdit.op ?? 'set',
      db: editDb,
      collection: mongoEdit.collection,
      docIdEjson: mongoEdit.docIdEjson,
      pathSegments: mongoEdit.pathSegments,
      oldValueEjson: mongoEdit.oldValueEjson,
      oldMissing: mongoEdit.oldMissing,
      newValueEjson: mongoEdit.newValueEjson,
      guardOld: mongoGuardOld,
    })
      .then((res) => {
        if (live) setMongoSetRes(res);
      })
      .catch(() => {
        if (live) setMongoSetRes(buildLocalMongoSet(mongoEdit, mongoGuardOld, t, editDb));
      });
    return () => {
      live = false;
    };
  }, [mongoEdit, mongoGuardOld, demoMode, db, t]);

  const [mongoDeleteStmt, setMongoDeleteStmt] = useState<string>('');
  useEffect(() => {
    if (!isMongo || !rs || !isMongoFullDocResult || pendingDeletes.length === 0) {
      setMongoDeleteStmt('');
      return;
    }
    const coll = rs.sourceTable || 'collection';
    const collRef = formatMongoCollRef(coll, needsSiblingDb ? effectiveMongoDb : undefined);
    const docIdsEjson = pendingDeletes
      .map((idx) => {
        const raw = rs.docsEjson?.[idx];
        if (raw) {
          try {
            const p = JSON.parse(raw) as { _id?: unknown };
            if (p._id !== undefined) return JSON.stringify(p._id);
          } catch {
            // fallback to row._id
          }
        }
        const idVal = unwrapCell(rs.rows[idx]?._id);
        return idVal !== null && idVal !== undefined ? JSON.stringify(idVal) : '';
      })
      .filter(Boolean);
    if (docIdsEjson.length === 0) {
      setMongoDeleteStmt('');
      return;
    }
    const localStmt =
      docIdsEjson.length === 1
        ? `${collRef}.deleteOne({ _id: ${ejsonToShellLiteral(docIdsEjson[0])} });`
        : `${collRef}.deleteMany({ _id: { $in: [${docIdsEjson.map((id) => ejsonToShellLiteral(id)).join(', ')}] } });`;
    setMongoDeleteStmt(localStmt);
    if (demoMode) return;
    let live = true;
    mongoGenerateMutationBackend({
      op: 'deleteMany',
      db: needsSiblingDb ? effectiveMongoDb : undefined,
      collection: coll,
      docIdsEjson,
      guardOld: false,
    })
      .then((res) => {
        if (live && res.statement) setMongoDeleteStmt(res.statement);
      })
      .catch(() => {
        // keep localStmt fallback
      });
    return () => {
      live = false;
    };
  }, [isMongo, rs, isMongoFullDocResult, needsSiblingDb, effectiveMongoDb, pendingDeletes, demoMode]);

  const rawNumericCols = useMemo(() => {
    const m: Record<string, boolean> = {};
    for (const c of rs?.columns ?? []) {
      if (c.rawNumeric) m[c.name] = true;
    }
    return m;
  }, [rs?.columns]);

  const errors = (outcome?.messages ?? []).filter((m) => m.level === 'error').length;
  const warns = (outcome?.messages ?? []).filter((m) => m.level === 'warn').length;

  useEffect(() => {
    if (!rs || (activeEdits.length === 0 && pendingDeletes.length === 0)) {
      setGenerated([]);
      return;
    }
    let live = true;
    const updatePromises = activeEdits.map(async (p): Promise<GeneratedMutation> => {
      const row = rs.rows[p.rowIndex];
      const rowValues: Record<string, unknown> = { ...row };
      delete rowValues._shard_table;
      if (conn.dialect === 'redis') {
        const key = String(rowValues.key ?? rs.sourceTable ?? '');
        const fieldVal = rowValues.field !== undefined ? String(unwrapCell(rowValues.field) ?? '') : '';
        const memberVal = rowValues.member !== undefined ? String(unwrapCell(rowValues.member) ?? '') : '';
        const pathVal = rowValues.path !== undefined ? String(unwrapCell(rowValues.path) ?? '$') : '$';
        const listIdx = rowValues.index !== undefined ? Number(unwrapCell(rowValues.index) ?? 0) : 0;
        const curScore = Number(unwrapCell(rowValues.score) ?? 0) || 0;
        const newStr = String(unwrapCell(p.newValue) ?? '');
        const oldStr = String(unwrapCell(p.oldValue) ?? '');

        if (['bytes', 'rank', 'slot', 'type', 'index', 'key', 'path'].includes(p.column)) {
          return {
            kind: 'update',
            rowIndex: p.rowIndex,
            edit: p,
            sql: `# Read-only metadata column: ${p.column}`,
            needsManualWhere: true,
            keySource: 'primary_key',
          };
        }

        const redisType =
          'field' in rowValues
            ? 'hash'
            : 'member' in rowValues && 'score' in rowValues
              ? 'zset'
              : 'member' in rowValues
                ? 'set'
                : 'index' in rowValues && !('key' in rowValues) && !('path' in rowValues)
                  ? 'list'
                  : 'path' in rowValues
                    ? 'ReJSON-RL'
                    : 'id' in rowValues && !('key' in rowValues)
                      ? 'stream'
                      : 'string';

        const buildLocalRedisStmt = () => {
          if (p.column === 'pttl_ms') {
            const ttlNum = Number(newStr);
            if (!Number.isFinite(ttlNum) || ttlNum <= 0) {
              return `PERSIST ${quoteRedisArg(key)}`;
            }
            return `PEXPIRE ${quoteRedisArg(key)} ${Math.round(ttlNum)}`;
          }
          if (redisType === 'hash' && p.column === 'field') {
            const curVal = String(unwrapCell(rowValues.value) ?? '');
            return `MULTI\nHDEL ${quoteRedisArg(key)} ${quoteRedisArg(oldStr)}\nHSET ${quoteRedisArg(key)} ${quoteRedisArg(newStr)} ${quoteRedisArg(curVal)}\nEXEC`;
          }
          if (redisType === 'hash') return `HSET ${quoteRedisArg(key)} ${quoteRedisArg(fieldVal)} ${quoteRedisArg(newStr)}`;
          if (redisType === 'list') return `LSET ${quoteRedisArg(key)} ${listIdx} ${quoteRedisArg(newStr)}`;
          if (redisType === 'set') {
            return `MULTI\nSREM ${quoteRedisArg(key)} ${quoteRedisArg(oldStr)}\nSADD ${quoteRedisArg(key)} ${quoteRedisArg(newStr)}\nEXEC`;
          }
          if (redisType === 'zset' && p.column === 'score') {
            return `ZADD ${quoteRedisArg(key)} ${Number(newStr) || 0} ${quoteRedisArg(memberVal)}`;
          }
          if (redisType === 'zset') {
            return `MULTI\nZREM ${quoteRedisArg(key)} ${quoteRedisArg(oldStr)}\nZADD ${quoteRedisArg(key)} ${curScore} ${quoteRedisArg(newStr)}\nEXEC`;
          }
          if (redisType === 'ReJSON-RL') return `JSON.SET ${quoteRedisArg(key)} ${quoteRedisArg(pathVal)} ${quoteRedisArg(newStr)}`;
          if (redisType === 'stream') return `# Streams are append-only; use XADD / XDEL manually for ${key}`;
          return `SET ${quoteRedisArg(key)} ${quoteRedisArg(newStr)} KEEPTTL`;
        };

        if (demoMode || p.column === 'pttl_ms' || (redisType === 'hash' && p.column === 'field')) {
          return { kind: 'update', rowIndex: p.rowIndex, edit: p, sql: buildLocalRedisStmt(), needsManualWhere: redisType === 'stream', keySource: 'primary_key' };
        }
        try {
          const m = await redisGenerateMutationBackend({
            key,
            redisType,
            action: 'update',
            field: redisType === 'hash' ? fieldVal : redisType === 'zset' && p.column === 'score' ? memberVal : undefined,
            index: redisType === 'list' ? listIdx : undefined,
            oldValue: oldStr,
            newValue: newStr,
            score: redisType === 'zset' ? (p.column === 'score' ? Number(newStr) || 0 : curScore) : undefined,
            jsonPath: redisType === 'ReJSON-RL' ? pathVal : undefined,
            serverVersion: conn.serverVersion,
          });
          return { kind: 'update', rowIndex: p.rowIndex, edit: p, sql: m.statement, needsManualWhere: redisType === 'stream', keySource: 'primary_key' };
        } catch {
          return { kind: 'update', rowIndex: p.rowIndex, edit: p, sql: buildLocalRedisStmt(), needsManualWhere: redisType === 'stream', keySource: 'primary_key' };
        }
      }
      const res = await generateSafeUpdateSQL({
        dialect: conn.dialect,
        schema: db,
        table: String(row._shard_table ?? rs.sourceTable ?? ''),
        targetColumn: p.column,
        newValue: p.newValue,
        hasNewValue: true,
        rowValues,
        primaryKeys: rs.primaryKeys.filter((k) => k in rowValues),
        uniqueKeys: rs.uniqueKeys.filter((cols) => cols.every((k) => k in rowValues)),
        rawNumericCols,
      });
      return { kind: 'update', rowIndex: p.rowIndex, edit: p, ...res };
    });

    const deletePromises = pendingDeletes.map(async (rowIndex): Promise<GeneratedMutation> => {
      const row = rs.rows[rowIndex] ?? {};
      const rowValues: Record<string, unknown> = { ...row };
      delete rowValues._shard_table;
      const res = await generateSafeDeleteSQL({
        dialect: conn.dialect,
        schema: db,
        table: String(row._shard_table ?? rs.sourceTable ?? ''),
        rowValues,
        primaryKeys: rs.primaryKeys.filter((k) => k in rowValues),
        uniqueKeys: rs.uniqueKeys.filter((cols) => cols.every((k) => k in rowValues)),
        rawNumericCols,
      });
      return { kind: 'delete', rowIndex, ...res };
    });

    Promise.all([...updatePromises, ...deletePromises]).then((res) => {
      if (live) setGenerated(res);
    });
    return () => {
      live = false;
    };
  }, [rs, activeEdits, pendingDeletes, conn.dialect, conn.serverVersion, db, demoMode, rawNumericCols]);

  const handleManualUpdateTemplate = async (rowIndex: number, column: string) => {
    if (!rs) return;
    const row = rs.rows[rowIndex];
    const rowValues: Record<string, unknown> = { ...row };
    delete rowValues._shard_table;
    const res = await generateSafeUpdateSQL({
      dialect: conn.dialect,
      schema: db,
      table: String(row._shard_table ?? rs.sourceTable ?? ''),
      targetColumn: column,
      newValue: row[column],
      hasNewValue: true,
      rowValues,
      primaryKeys: rs.primaryKeys.filter((k) => k in rowValues),
      uniqueKeys: rs.uniqueKeys.filter((cols) => cols.every((k) => k in rowValues)),
      rawNumericCols,
    });
    props.onOpenSql(res.sql + '\n', t('results.safeUpdateTitle', { table: String(row._shard_table ?? rs.sourceTable ?? 'table') }));
  };

  const handleMongoGridCellEdit = (rowIndex: number, column: string, rawCell: unknown) => {
    if (!isMongoFindResult || conn.readOnly || !rs?.docsEjson?.[rowIndex]) return;
    let docObj: Record<string, unknown> = {};
    try {
      docObj = JSON.parse(rs.docsEjson[rowIndex]) as Record<string, unknown>;
    } catch {
      return;
    }
    if (!('_id' in docObj)) {
      notifyMsg(t('results.mongoMissingIdError'));
      return;
    }
    const docIdEjson = JSON.stringify(docObj._id);
    const colMeta = rs.columns.find((c) => c.name === column);
    const segs =
      colMeta?.pathSegments && colMeta.pathSegments.length > 0
        ? colMeta.pathSegments
        : column in docObj
          ? [column]
          : column.split('.');
    let cur: unknown = docObj;
    let missing = isMissingCell(rawCell);
    if (!missing) {
      for (const s of segs) {
        if (cur && typeof cur === 'object' && !Array.isArray(cur) && s in (cur as Record<string, unknown>)) {
          cur = (cur as Record<string, unknown>)[s];
        } else {
          missing = true;
          cur = null;
          break;
        }
      }
    }
    const oldValueEjson = missing ? 'null' : JSON.stringify(cur);
    const decoded = ejsonTypeAndValue(oldValueEjson);
    const uv = unwrapCell(rawCell);
    const initText =
      missing || uv === null || uv === undefined
        ? ''
        : typeof uv === 'string'
          ? uv
          : formatCell(rawCell, colMeta ?? { name: column, type: '', numeric: false });
    setGridMongoDraft({
      rowIndex,
      column,
      pathSegments: segs,
      docIdEjson,
      oldValueEjson,
      oldMissing: missing,
      value: missing || decoded.typeLabel === 'Null' ? '' : initText,
      targetType: missing || decoded.typeLabel === 'Array' || decoded.typeLabel === 'Object' ? 'String' : decoded.typeLabel,
    });
  };

  const runnable = generated.filter((g) => !g.needsManualWhere);
  const manual = generated.length - runnable.length;
  const allSql = generated.map((g) => g.sql).join('\n\n');
  const deleteCount = pendingDeletes.length;
  const editCount = activeEdits.length;

  const onFilteredCount = useCallback((n: number) => setFiltered(n), []);
  const notifyMsg = (msg: string) => (props.onNotify ? props.onNotify(msg) : props.onCopy('', msg));

  const buildDeleteSqlForRows = async (targetIndices: number[]): Promise<string> => {
    if (!rs) return '';
    const stmts = await Promise.all(
      targetIndices.map(async (idx) => {
        const row = rs.rows[idx] ?? {};
        const rowValues: Record<string, unknown> = { ...row };
        delete rowValues._shard_table;
        const res = await generateSafeDeleteSQL({
          dialect: conn.dialect,
          schema: db,
          table: String(row._shard_table ?? rs.sourceTable ?? ''),
          rowValues,
          primaryKeys: rs.primaryKeys.filter((k) => k in rowValues),
          uniqueKeys: rs.uniqueKeys.filter((cols) => cols.every((k) => k in rowValues)),
          rawNumericCols,
        });
        return res.sql;
      })
    );
    return stmts.join('\n\n');
  };

  const openDeleteSqlTab = (targetIndices: number[]) => {
    if (!rs || targetIndices.length === 0) return;
    const firstRow = rs.rows[targetIndices[0]];
    const tbl = String(firstRow?._shard_table ?? rs.sourceTable ?? 'table');
    void buildDeleteSqlForRows(targetIndices).then((sql) => {
      props.onOpenSql(sql + '\n', t('results.safeDeleteTitle', { table: tbl }));
    });
  };

  const tryStageDeleteRows = (targetIndices: number[], mode: 'toggle' | 'mark' | 'unmark') => {
    if (!rs || targetIndices.length === 0) return;
    if (isMongo && (!isMongoFullDocResult || conn.readOnly)) return;
    if (mode === 'unmark') {
      props.onStageDeleteRows(rs.id, targetIndices, 'unmark');
      return;
    }
    const valid = targetIndices.filter((idx) => hasReliableRowKey(rs, idx));
    if (valid.length === 0) {
      notifyMsg(isMongo ? t('results.mongoNoIdGuardWarn') : t('results.deleteNoKeyError'));
      return;
    }
    props.onStageDeleteRows(rs.id, valid, mode);
    if (valid.length < targetIndices.length) {
      notifyMsg(t('results.deletePartialNoKeyToast', { skipped: targetIndices.length - valid.length }));
    }
  };

  const copySelectedMenu = (e: ReactMouseEvent) => {
    if (!rs || selectedRowIndices.length === 0) return;
    const targetRows = selectedRowIndices.map((idx) => rs.rows[idx]).filter(Boolean);
    const el = e.currentTarget as HTMLElement;
    const r = el.getBoundingClientRect();
    const copySel = (label: string, kind: string): MenuItem => ({
      label,
      onSelect: () =>
        props.onCopy(copyRowsAs(kind, rs, targetRows, conn.dialect), t('results.copiedRows', { count: targetRows.length.toLocaleString(locale), format: label })),
    });
    const items: MenuItem[] = [
      { heading: t('results.copySelectedHeading', { count: targetRows.length.toLocaleString(locale) }) },
      copySel(t('results.copyTsv'), 'tsv'),
      copySel(t('results.copyCsv'), 'csv'),
      copySel(t('results.copyMarkdown'), 'md'),
      ...(!isMongo && !isRedis ? [copySel(t('results.copyInsert'), 'insert')] : []),
      copySel(t('results.copyJson'), 'json'),
      ...(!isMongo && !isRedis && (rs.sourceTable || targetRows.some((row) => '_shard_table' in row))
        ? [
            { separator: true } as MenuItem,
            {
              label: t('results.copyDeleteSqlItem'),
              icon: 'trash',
              onSelect: () =>
                void buildDeleteSqlForRows(selectedRowIndices).then((sql) =>
                  props.onCopy(sql, t('results.copiedDeleteSqlToast', { count: selectedRowIndices.length }))
                ),
            } as MenuItem,
          ]
        : []),
    ];
    setMenu({ x: r.left, y: r.bottom + 4, items, anchor: el });
  };

  const handleGridContextMenu = (ev: GridContextMenuEvent) => {
    if (!rs) return;
    const items: MenuItem[] = [];
    const targetIndices = ev.targetRowIndices.length > 0 ? ev.targetRowIndices : [ev.dataIndex];
    const targetRows = targetIndices.map((idx) => rs.rows[idx]).filter(Boolean);
    const allTargetsDeleted = targetIndices.every((idx) => pendingDeleteSet.has(idx));
    const isSqlGrid = !isMongo && !isRedis;

    if (ev.zone === 'cell' && ev.col) {
      const col = ev.col;
      const cellStr = formatCell(ev.rawValue, col);
      const unwrapped = unwrapCell(ev.rawValue);
      const lit = sqlLiteral(ev.rawValue, col.rawNumeric, conn.dialect);
      items.push({ heading: `${col.name} = ${shortText(cellStr, 26)}` });
      items.push({
        label: t('results.ctxInspectCell'),
        icon: 'view',
        kbd: 'Space',
        onSelect: () => setInspected({ col, value: ev.rawValue, rowIndex: ev.dataIndex }),
      });
      items.push({
        label: t('results.ctxCopyCellValue'),
        icon: 'copy',
        kbd: 'Ctrl+C',
        onSelect: () => props.onCopy(cellStr, t('results.ciCopiedCol', { col: col.name })),
      });
      if (isSqlGrid && !col.provenance) {
        items.push({
          label: t('results.ctxCopySqlLiteral'),
          icon: 'braces',
          hint: shortText(lit, 18),
          onSelect: () => props.onCopy(lit, t('results.ctxCopiedLiteralToast')),
        });
        const whereVals = ev.selectedColValues.length > 1 ? ev.selectedColValues : [ev.rawValue];
        const whereExpr = buildWhereCondition(col, whereVals, conn.dialect);
        items.push({
          label: t('results.ctxCopyWhere'),
          icon: 'filter',
          hint: whereVals.length > 1 ? `IN (${whereVals.length})` : undefined,
          onSelect: () => props.onCopy(whereExpr, t('results.ctxCopiedWhereToast')),
        });
      }
      if (
        isSqlGrid &&
        rs.editable &&
        !conn.readOnly &&
        !col.provenance &&
        !pendingDeleteSet.has(ev.dataIndex) &&
        hasReliableRowKey(rs, ev.dataIndex) &&
        unwrapped !== null &&
        unwrapped !== undefined
      ) {
        items.push({
          label: t('results.ctxSetNull'),
          icon: 'pencil',
          onSelect: () => {
            const original = rs.rows[ev.dataIndex]?.[col.name];
            props.onStageEdit(rs.id, { rowIndex: ev.dataIndex, column: col.name, oldValue: original, newValue: null });
          },
        });
      }
      if (/^\w+$/.test(col.name)) {
        const filterVal = unwrapped === null || unwrapped === undefined ? '' : String(unwrapped);
        const quotedVal = /^-?\d+(\.\d+)?$/.test(filterVal) ? filterVal : `'${filterVal}'`;
        items.push({
          label: unwrapped === null || unwrapped === undefined ? t('results.ctxFilterIsNull') : t('results.ctxFilterEq'),
          icon: 'search',
          onSelect: () => setFilter(unwrapped === null || unwrapped === undefined ? `${col.name} is null` : `${col.name} = ${quotedVal}`),
        });
        items.push({
          label: unwrapped === null || unwrapped === undefined ? t('results.ctxFilterNotNull') : t('results.ctxFilterNeq'),
          icon: 'filter',
          onSelect: () => setFilter(unwrapped === null || unwrapped === undefined ? `${col.name} is not null` : `${col.name} != ${quotedVal}`),
        });
      }
      items.push({ separator: true });
    }

    items.push({
      heading:
        targetIndices.length > 1
          ? t('results.ctxRowHeadingMulti', { count: targetIndices.length })
          : t('results.ctxRowHeadingSingle', { row: ev.viewIndex + 1 }),
    });
    items.push({
      label: t('results.ctxCopyRowsTsv'),
      icon: 'copy',
      onSelect: () =>
        props.onCopy(copyRowsAs('tsv', rs, targetRows, conn.dialect), t('results.copiedRows', { count: targetRows.length, format: 'TSV' })),
    });
    items.push({
      label: t('results.ctxCopyRowsJson'),
      icon: 'braces',
      onSelect: () =>
        props.onCopy(copyRowsAs('json', rs, targetRows, conn.dialect), t('results.copiedRows', { count: targetRows.length, format: 'JSON' })),
    });
    if (isSqlGrid) {
      items.push({
        label: t('results.ctxCopyRowsInsert'),
        icon: 'file',
        onSelect: () =>
          props.onCopy(copyRowsAs('insert', rs, targetRows, conn.dialect), t('results.copiedRows', { count: targetRows.length, format: 'INSERT' })),
      });
    }

    if (isSqlGrid && (rs.sourceTable || targetRows.some((row) => '_shard_table' in row))) {
      items.push({
        label: t('results.ctxGenerateDeleteNewTab'),
        icon: 'file',
        onSelect: () => openDeleteSqlTab(targetIndices),
      });
      items.push({ separator: true });
      if (allTargetsDeleted) {
        items.push({
          label: t('results.ctxUnstageDeleteRows', { count: targetIndices.length }),
          icon: 'refresh',
          onSelect: () => tryStageDeleteRows(targetIndices, 'unmark'),
        });
      } else {
        const hasAnyKey = targetIndices.some((idx) => hasReliableRowKey(rs, idx));
        const reason = conn.readOnly
          ? t('results.readOnlyChip')
          : !rs.editable
            ? t('results.ctxDeleteReadOnlyResultHint')
            : !hasAnyKey
              ? t('results.ctxDeleteNoKeyHint')
              : undefined;
        items.push({
          label: t('results.ctxStageDeleteRows', { count: targetIndices.length }),
          icon: 'trash',
          danger: true,
          disabled: Boolean(reason),
          hint: reason ?? 'Del',
          onSelect: () => tryStageDeleteRows(targetIndices, 'mark'),
        });
      }
    } else if (hasDocs && rs.docsEjson) {
      const coll = rs.sourceTable || 'collection';
      const collAcc = formatMongoCollRef(coll, needsSiblingDb ? effectiveMongoDb : undefined);
      if (isMongoFindResult && !conn.readOnly) {
        items.push({ separator: true });
        if (props.onMongoInsertDoc) {
          items.push({
            label: t('results.mongoInsertDocBtn'),
            icon: 'plus',
            onSelect: () => props.onMongoInsertDoc!(rs.sourceTable!, undefined, effectiveMongoDb),
          });
        }
        if (isMongoFullDocResult && targetIndices.length === 1 && rs.docsEjson[targetIndices[0]]) {
          const singleEjson = rs.docsEjson[targetIndices[0]];
          if (props.onMongoCloneDoc) {
            items.push({
              label: t('results.mongoCloneDocBtn'),
              icon: 'copy',
              onSelect: () => props.onMongoCloneDoc!(rs.sourceTable!, singleEjson, effectiveMongoDb),
            });
          }
          if (props.onMongoReplaceDoc) {
            items.push({
              label: t('results.mongoReplaceDocBtn'),
              icon: 'pencil',
              onSelect: () => props.onMongoReplaceDoc!(rs.sourceTable!, singleEjson, effectiveMongoDb),
            });
          }
        }
        if (isMongoFullDocResult) {
          if (allTargetsDeleted) {
            items.push({
              label: t('results.mongoUnstageDeleteBtn'),
              icon: 'refresh',
              onSelect: () => tryStageDeleteRows(targetIndices, 'unmark'),
            });
          } else {
            const hasAnyKey = targetIndices.some((idx) => hasReliableRowKey(rs, idx));
            items.push({
              label: t('results.mongoStageDeleteBtn', { count: targetIndices.length }),
              icon: 'trash',
              danger: true,
              disabled: !hasAnyKey,
              hint: !hasAnyKey ? t('results.mongoNoIdGuardWarn') : 'Del',
              onSelect: () => tryStageDeleteRows(targetIndices, 'mark'),
            });
          }
          const stmts = targetIndices
            .map((idx) => {
              const rawDoc = rs.docsEjson?.[idx];
              if (!rawDoc) return '';
              try {
                const parsed = JSON.parse(rawDoc) as { _id?: unknown };
                if (parsed._id === undefined) return '';
                return `${collAcc}.deleteOne({ _id: ${ejsonToShellLiteral(JSON.stringify(parsed._id))} });`;
              } catch {
                return '';
              }
            })
            .filter(Boolean);
          if (stmts.length > 0) {
            items.push({
              label: t('results.ctxMongoDeleteOneNewTab'),
              icon: 'file',
              onSelect: () => props.onOpenSql(stmts.join('\n') + '\n', `deleteOne · ${coll}`),
            });
          }
        }
      }
    } else if (isRedisScanSet) {
      const keys = targetRows.map((row) => unwrapCell(row.key)).filter((k): k is string | number => k !== null && k !== undefined);
      if (keys.length > 0) {
        items.push({
          label: t('results.ctxRedisCopyUnlink', { count: keys.length }),
          icon: 'trash',
          danger: true,
          onSelect: () =>
            props.onCopy(`UNLINK ${keys.map((k) => quoteRedisArg(String(k))).join(' ')}`, t('results.ctxRedisCopiedUnlinkToast', { count: keys.length })),
        });
      }
    }

    setMenu({ x: ev.x, y: ev.y, items });
  };

  const copyMenu = (e: ReactMouseEvent) => {
    if (!rs) return;
    const r = (e.currentTarget as HTMLElement).getBoundingClientRect();
    const item = (label: string, kind: string): MenuItem => ({
      label,
      onSelect: () => props.onCopy(copyAs(kind, rs, conn.dialect), t('results.copiedRows', { count: rs.rows.length.toLocaleString(locale), format: label })),
    });
    const items: MenuItem[] = [
      { heading: t('results.copyHeading', { count: rs.rows.length.toLocaleString(locale) }) },
      item(t('results.copyTsv'), 'tsv'),
      item(t('results.copyCsv'), 'csv'),
      item(t('results.copyMarkdown'), 'md'),
      ...(!isMongo ? [item(t('results.copyInsert'), 'insert')] : []),
      item(t('results.copyJson'), 'json'),
      ...(hasDocs && rs.docsEjson
        ? [
            {
              label: t('results.copyEjson'),
              onSelect: () => props.onCopy(rs.docsEjson!.join('\n'), t('results.copiedEjson', { count: rs.docsEjson!.length })),
            } as MenuItem,
          ]
        : []),
      { separator: true },
      { label: t('results.copyShortcutHint'), disabled: true },
    ];
    setMenu({ x: r.left, y: r.bottom + 4, items });
  };

  const exportMenu = (e: ReactMouseEvent) => {
    if (!rs) return;
    const r = (e.currentTarget as HTMLElement).getBoundingClientRect();
    const base = (rs.sourceTable ?? 'result').replace(/[^\w-]/g, '_');
    setMenu({
      x: r.left,
      y: r.bottom + 4,
      items: [
        { heading: t('results.exportHeading') },
        { label: t('results.exportCsvFile'), onSelect: () => download(`${base}.csv`, copyAs('csv', rs, conn.dialect), 'text/csv') },
        { label: t('results.exportJsonFile'), onSelect: () => download(`${base}.json`, copyAs('json', rs, conn.dialect), 'application/json') },
        ...(hasDocs && rs.docsEjson
          ? [{ label: t('results.exportEjsonFile'), onSelect: () => download(`${base}.ejson`, rs.docsEjson!.join('\n'), 'application/x-ndjson') }]
          : []),
        ...(!isMongo ? [{ label: t('results.exportInsertFile'), onSelect: () => download(`${base}.sql`, copyAs('insert', rs, conn.dialect), 'text/plain') }] : []),
        { separator: true },
        { label: t('results.exportStreamItem'), onSelect: () => props.onStreamExport(rs) },
      ],
    });
  };

  const exactCount = async () => {
    if (!rs) return;
    setCounts((c) => ({ ...c, [rs.id]: { state: 'running' } }));
    const res = await props.onExactCount(rs.id);
    setCounts((c) => ({ ...c, [rs.id]: res ? { state: 'done', ...res } : { state: 'done' } }));
  };

  const tabs = useMemo(
    () => [
      ...sets.map((s, i) => {
        if (isSingleRedisKey && s.redisKey) {
          const rtype = s.redisKey.type.toLowerCase();
          const isStr = rtype === 'string' || rtype === 'rejson-rl';
          const label = isStr
            ? t('results.redisTabValue')
            : rtype === 'hash'
              ? t('results.redisTabFields')
              : rtype === 'list'
                ? t('results.redisTabElements')
                : rtype === 'stream'
                  ? t('results.redisTabEntries')
                  : rtype === 'set' || rtype === 'zset'
                    ? t('results.redisTabMembers')
                    : formatRedisTabKey(s.title, 24);
          return {
            v: { kind: 'result', index: i } as ResultsView,
            label,
            tooltip: undefined as string | undefined,
            count: isStr ? undefined : s.rows.length,
            cls: '',
          };
        }
        const shortLabel = isRedis && s.redisKey ? formatRedisTabKey(s.title, 24) : s.title;
        return {
          v: { kind: 'result', index: i } as ResultsView,
          label: shortLabel,
          tooltip: shortLabel !== s.title ? s.title : undefined,
          count: s.rows.length,
          cls: '',
        };
      }),
      { v: { kind: 'messages' } as ResultsView, label: t('results.tabMessages'), tooltip: undefined, count: errors || warns || undefined, cls: errors ? 'danger' : warns ? 'warn' : '' },
      { v: { kind: 'plan' } as ResultsView, label: isRedis ? t('results.tabRedisPlan') : t('results.tabPlan'), tooltip: undefined, count: undefined, cls: '' },
      { v: { kind: 'history' } as ResultsView, label: t('results.tabHistory'), tooltip: undefined, count: undefined, cls: '' },
    ],
    [sets, errors, warns, isRedis, isSingleRedisKey, t]
  );

  const sameView = (a: ResultsView, b: ResultsView) => a.kind === b.kind && (a.kind !== 'result' || (b.kind === 'result' && a.index === b.index));
  const countState = rs ? counts[rs.id] : undefined;
  const toolBtnClass = isSingleRedisKey ? 'btn sm' : 'btn';

  return (
    <section className="results" aria-label={t('results.sectionAria')}>
      {isSingleRedisKey && headerRedisMeta && props.onRunRedisMutation && props.onRefreshRedisKey && (
        <>
          <RedisKeyHeaderBar
            meta={headerRedisMeta}
            conn={conn}
            demoMode={Boolean(demoMode)}
            hasScanBack={props.hasRedisScanBack}
            cmdDrawerOpen={props.redisCmdDrawerOpen}
            nativeCommand={props.redisNativeCommand}
            onBackToScan={props.onBackToRedisScan}
            onRefreshKey={(nextKey) => props.onRefreshRedisKey!(nextKey ?? headerRedisMeta.key, Boolean(nextKey && nextKey !== headerRedisMeta.key))}
            onToggleCmdDrawer={props.onToggleRedisCmdDrawer}
            onCopyCommand={props.onCopyRedisCommand}
            onSaveQuery={props.onSaveRedisQuery}
            onOpenSlotPlan={() => {
              props.onView({ kind: 'plan' });
              if (!outcome?.plan) props.onExplain('estimate');
            }}
            onRunMutation={props.onRunRedisMutation}
            onCopy={props.onCopy}
          />
          {props.redisCmdDrawerOpen && props.redisCommandDrawer}
          {redisAddOpen && !conn.readOnly && (
            <RedisCollectionAddBar
              meta={headerRedisMeta}
              conn={conn}
              demoMode={Boolean(demoMode)}
              onDone={() => {
                setRedisAddOpen(false);
                props.onRefreshRedisKey!(headerRedisMeta.key);
              }}
              onCancel={() => setRedisAddOpen(false)}
              onRunMutation={props.onRunRedisMutation}
            />
          )}
        </>
      )}
      <div className={`results-head ${isSingleRedisKey ? 'redis-single-head' : ''}`}>
        <div className="rtabs" role="tablist" aria-label={t('results.tabsAria')}>
          {tabs.map((tab, i) => (
            <button key={i} role="tab" className="rtab" title={tab.tooltip} aria-selected={sameView(view, tab.v)} onClick={() => props.onView(tab.v)}>
              {tab.v.kind === 'result' && <Icon name="table" size={14} />}
              {tab.v.kind === 'plan' && <Icon name="plan" size={14} />}
              {tab.label}
              {tab.count !== undefined && (
                <span className={`count-pill ${tab.cls}`}>
                  {tab.v.kind === 'messages'
                    ? errors
                      ? t('results.errorCount', { count: errors })
                      : t('results.warnCount', { count: warns })
                    : tab.count.toLocaleString(locale)}
                </span>
              )}
            </button>
          ))}
        </div>
        {rs && (
          <div className="results-tools">
            {hasDocs && (
              <div style={{ display: 'inline-flex', gap: 3, marginRight: 4 }} role="group" aria-label={t('results.mongoViewsAria')}>
                {(
                  [
                    { id: 'grid', label: t('results.mongoViewGrid') },
                    { id: 'split', label: t('results.mongoViewSplit') },
                    { id: 'tree', label: t('results.mongoViewTree') },
                    { id: 'ejson', label: t('results.mongoViewEjson') },
                  ] as const
                ).map((m) => (
                  <button
                    key={m.id}
                    type="button"
                    className={`btn sm ${mongoView === m.id ? 'route' : ''}`}
                    onClick={() => setMongoView(m.id)}
                  >
                    {m.label}
                  </button>
                ))}
              </div>
            )}
            {isMongoFindResult && !conn.readOnly && (
              <div style={{ display: 'inline-flex', gap: 4, marginRight: 4 }} role="group">
                {props.onMongoInsertDoc && (
                  <button
                    type="button"
                    className="btn sm"
                    onClick={() => props.onMongoInsertDoc!(rs.sourceTable!, undefined, effectiveMongoDb)}
                  >
                    <Icon name="plus" size={11} />
                    {t('results.mongoInsertDocBtn')}
                  </button>
                )}
                {isMongoFullDocResult && selectedRowIndices.length === 1 && rs.docsEjson?.[selectedRowIndices[0]] && (
                  <>
                    {props.onMongoCloneDoc && (
                      <button
                        type="button"
                        className="btn sm"
                        onClick={() => props.onMongoCloneDoc!(rs.sourceTable!, rs.docsEjson![selectedRowIndices[0]], effectiveMongoDb)}
                      >
                        <Icon name="copy" size={11} />
                        {t('results.mongoCloneDocBtn')}
                      </button>
                    )}
                    {props.onMongoReplaceDoc && (
                      <button
                        type="button"
                        className="btn sm"
                        onClick={() => props.onMongoReplaceDoc!(rs.sourceTable!, rs.docsEjson![selectedRowIndices[0]], effectiveMongoDb)}
                      >
                        <Icon name="pencil" size={11} />
                        {t('results.mongoReplaceDocBtn')}
                      </button>
                    )}
                  </>
                )}
              </div>
            )}
            {selectedRowIndices.length > 0 && !(isRedisStringType && effectiveRedisStringMode !== 'grid') && (
              <div className="selection-bar" role="group" aria-label={t('results.selectionBarAria')}>
                <span className="sel-count">{t('results.selectedRowsCount', { count: selectedRowIndices.length })}</span>
                {((!isMongo && !isRedis && rs.editable) || isMongoFullDocResult) && (() => {
                  const allSelectedDeleted = selectedRowIndices.every((idx) => pendingDeleteSet.has(idx));
                  const hasAnyKey = selectedRowIndices.some((idx) => hasReliableRowKey(rs, idx));
                  const disabled = !allSelectedDeleted && (conn.readOnly || !hasAnyKey);
                  const title = allSelectedDeleted
                    ? t('results.unstageDeleteBtnTitle')
                    : conn.readOnly
                      ? t('results.readOnlyApplyHint')
                      : !hasAnyKey
                        ? (isMongo ? t('results.mongoNoIdGuardWarn') : t('results.ctxDeleteNoKeyHint'))
                        : t('results.stageDeleteBtnTitle');
                  return (
                    <button
                      type="button"
                      className={`btn sm ${allSelectedDeleted ? '' : 'danger-soft'}`}
                      disabled={disabled}
                      title={title}
                      onClick={() => tryStageDeleteRows(selectedRowIndices, allSelectedDeleted ? 'unmark' : 'mark')}
                    >
                      <Icon name={allSelectedDeleted ? 'refresh' : 'trash'} size={11} />
                      {allSelectedDeleted
                        ? isMongo
                          ? t('results.mongoUnstageDeleteBtn')
                          : t('results.unstageDeleteBtn')
                        : isMongo
                          ? t('results.mongoStageDeleteBtn', { count: selectedRowIndices.length })
                          : t('results.stageDeleteBtn')}
                    </button>
                  );
                })()}
                <button type="button" className="btn sm" onClick={copySelectedMenu}>
                  {t('results.copySelectedBtn')}
                </button>
                <button
                  type="button"
                  className="icon-btn sm"
                  title={t('results.clearSelectionTitle')}
                  aria-label={t('results.clearSelectionTitle')}
                  onClick={() => setClearSelSeq((n) => n + 1)}
                >
                  <Icon name="x" size={11} />
                </button>
              </div>
            )}
            {isRedisStringType && redisMeta && redisMeta.type !== 'none' ? (
              <>
                <div className="redis-seg" role="tablist">
                  <button
                    type="button"
                    className={effectiveRedisStringMode === 'pretty' ? 'active' : ''}
                    onClick={() => setRedisStringMode('pretty')}
                  >
                    {t('results.redisViewJsonPretty')}
                  </button>
                  <button
                    type="button"
                    className={effectiveRedisStringMode === 'raw' ? 'active' : ''}
                    onClick={() => setRedisStringMode('raw')}
                  >
                    {t('results.redisViewRawText')}
                  </button>
                  <button
                    type="button"
                    className={effectiveRedisStringMode === 'hex' ? 'active' : ''}
                    onClick={() => setRedisStringMode('hex')}
                  >
                    {t('results.redisViewHex')}
                  </button>
                  <button
                    type="button"
                    className={effectiveRedisStringMode === 'grid' ? 'active' : ''}
                    onClick={() => setRedisStringMode('grid')}
                  >
                    {t('results.redisViewGrid')}
                  </button>
                </div>
                {effectiveRedisStringMode === 'grid' && (
                  <label className="grid-filter">
                    <Icon name="filter" size={14} />
                    <input
                      aria-label={t('results.filterAria')}
                      placeholder={t('results.redisFilterPlaceholder')}
                      value={filter}
                      onChange={(e) => setFilter(e.target.value)}
                      onKeyDown={(e) => e.key === 'Escape' && setFilter('')}
                    />
                  </label>
                )}
              </>
            ) : (
              <>
                <label className="grid-filter">
                  <Icon name="filter" size={14} />
                  <input
                    aria-label={t('results.filterAria')}
                    placeholder={isRedis ? t('results.redisFilterPlaceholder') : t('results.filterPlaceholder')}
                    value={filter}
                    onChange={(e) => setFilter(e.target.value)}
                    onKeyDown={(e) => e.key === 'Escape' && setFilter('')}
                  />
                </label>
                {isSingleRedisKey && isRedisCollection && !conn.readOnly && props.onRunRedisMutation && (
                  <button
                    type="button"
                    className={`btn sm ${redisAddOpen ? 'route' : 'primary'}`}
                    onClick={() => setRedisAddOpen((v) => !v)}
                  >
                    <Icon name="plus" size={12} />
                    {t('results.redisAddShortBtn')}
                  </button>
                )}
              </>
            )}
            {props.onRefreshResult && (
              <button
                type="button"
                className="icon-btn"
                disabled={run.running || !rs.baseSql}
                title={t('results.refreshResultTitle')}
                aria-label={t('results.refreshResultTitle')}
                onClick={() => props.onRefreshResult?.(rs)}
              >
                <Icon name="refresh" size={isSingleRedisKey ? 12 : 14} />
              </button>
            )}
            <button className={toolBtnClass} onClick={copyMenu}>
              <Icon name="copy" size={isSingleRedisKey ? 12 : 14} />
              {t('results.copyAsBtn')}
            </button>
            <button className={toolBtnClass} onClick={exportMenu}>
              <Icon name="download" size={isSingleRedisKey ? 12 : 14} />
              {t('results.exportBtn')}
            </button>
          </div>
        )}
      </div>

      <div className="results-body" style={{ display: 'flex' }}>
        {run.running && (
          <div className="running-overlay" role="status">
            <span className="spinner" />
            {t('results.runningText')}
            <button className="btn sm" onClick={props.onCancel}>
              <Icon name="stop" size={11} />
              {t('results.cancelRun')}
            </button>
          </div>
        )}

        {view.kind === 'result' &&
          (rs ? (
            <div style={{ display: 'flex', flexDirection: 'column', flex: 1, minWidth: 0, minHeight: 0 }}>
              {!isSingleRedisKey && redisMeta && redisMeta.type !== 'none' && props.onRunRedisMutation && props.onRefreshRedisKey && (
                <RedisKeyHeaderBar
                  meta={redisMeta}
                  conn={conn}
                  demoMode={Boolean(demoMode)}
                  hasScanBack={props.hasRedisScanBack}
                  showAddBar={redisAddOpen}
                  onBackToScan={props.onBackToRedisScan}
                  onRefreshKey={(nextKey) => props.onRefreshRedisKey!(nextKey ?? redisMeta.key, Boolean(nextKey && nextKey !== redisMeta.key))}
                  onToggleAddBar={() => setRedisAddOpen((v) => !v)}
                  onOpenSlotPlan={() => {
                    props.onView({ kind: 'plan' });
                    if (!outcome?.plan) props.onExplain('estimate');
                  }}
                  onRunMutation={props.onRunRedisMutation}
                  onCopy={props.onCopy}
                />
              )}
              {!isSingleRedisKey && redisMeta && redisAddOpen && !conn.readOnly && props.onRunRedisMutation && props.onRefreshRedisKey && (
                <RedisCollectionAddBar
                  meta={redisMeta}
                  conn={conn}
                  demoMode={Boolean(demoMode)}
                  onDone={() => {
                    setRedisAddOpen(false);
                    props.onRefreshRedisKey!(redisMeta.key);
                  }}
                  onCancel={() => setRedisAddOpen(false)}
                  onRunMutation={props.onRunRedisMutation}
                />
              )}
              {redisMeta && redisMeta.type === 'none' ? (
                <div className="empty-state" style={{ flex: 1 }}>
                  <Icon name="key" size={20} />
                  <div className="big">{t('results.redisKeyMissingNotice', { key: redisMeta.key })}</div>
                  {props.hasRedisScanBack && props.onBackToRedisScan && (
                    <button type="button" className="btn sm" onClick={props.onBackToRedisScan}>
                      {t('results.redisBackToScan')}
                    </button>
                  )}
                </div>
              ) : isRedisStringType && redisMeta && effectiveRedisStringMode !== 'grid' && props.onRunRedisMutation && props.onRefreshRedisKey ? (
                <RedisStringValueEditor
                  rs={rs}
                  meta={redisMeta}
                  conn={conn}
                  demoMode={Boolean(demoMode)}
                  mode={effectiveRedisStringMode}
                  hideModeSwitcher
                  onChangeMode={(m) => setRedisStringMode(m)}
                  onRefreshKey={() => props.onRefreshRedisKey!(redisMeta.key, false)}
                  onRunMutation={props.onRunRedisMutation}
                  onSwitchToGrid={() => setRedisStringMode('grid')}
                />
              ) : (
            <div style={{ display: 'flex', flexDirection: 'column', flex: 1, minWidth: 0, minHeight: 0 }}>
            <div style={{ display: 'flex', flex: 1, minWidth: 0, minHeight: 0 }}>
              {(!hasDocs || mongoView === 'grid' || mongoView === 'split') && (
                <div style={{ display: 'flex', flex: mongoView === 'split' && hasDocs ? '1 1 56%' : 1, minWidth: 0, minHeight: 0 }}>
                  <ResultGrid
                    rs={rs}
                    readOnly={conn.readOnly}
                    rowHeight={rowHeight}
                    pending={pending}
                    pendingDeletes={pendingDeletes}
                    clearSelectionSeq={clearSelSeq}
                    filterText={filter}
                    onStageEdit={(e) => props.onStageEdit(rs.id, e)}
                    onToggleDeleteRows={(indices) => tryStageDeleteRows(indices, 'toggle')}
                    onUndoPending={() => props.onUndoPending(rs.id)}
                    onSelectedRowsChange={setSelectedRowIndices}
                    onGridContextMenu={handleGridContextMenu}
                    onManualUpdateTemplate={(rIdx, col) => void handleManualUpdateTemplate(rIdx, col)}
                    onNonEditableDoubleClick={
                      isRedisScanSet && props.onOpenRedisKey
                        ? (rIdx) => {
                            const k = unwrapCell(rs.rows[rIdx]?.key);
                            if (k !== null && k !== undefined) props.onOpenRedisKey!(String(k));
                          }
                        : isMongo
                          ? (rIdx, colName) => {
                              const colMeta = rs.columns.find((c) => c.name === colName);
                              if (colMeta) setInspected({ col: colMeta, value: rs.rows[rIdx]?.[colName], rowIndex: rIdx });
                            }
                          : undefined
                    }
                    rowAction={
                      isRedisScanSet && props.onOpenRedisKey
                        ? {
                            col: 'key',
                            label: t('results.redisOpenValueBtn'),
                            kind: 'open',
                            onTrigger: (_rIdx, r) => {
                              const k = unwrapCell(r.key);
                              if (k !== null && k !== undefined) props.onOpenRedisKey!(String(k));
                            },
                          }
                        : redisMeta && !conn.readOnly && props.onRunRedisMutation && props.onRefreshRedisKey && ['hash', 'set', 'zset', 'stream'].includes(redisMeta.type.toLowerCase())
                          ? {
                              col: rs.primaryKeys[0] || 'field',
                              label: '✕',
                              kind: 'delete',
                              title: t('results.redisDeleteRowTitle', {
                                cmd:
                                  redisMeta.type === 'hash'
                                    ? 'HDEL'
                                    : redisMeta.type === 'zset'
                                      ? 'ZREM'
                                      : redisMeta.type === 'set'
                                        ? 'SREM'
                                        : 'XDEL',
                              }),
                              onTrigger: (_rIdx, r) => {
                                const rtype = redisMeta.type.toLowerCase();
                                const pkCol = rs.primaryKeys[0] || (rtype === 'hash' ? 'field' : rtype === 'stream' ? 'id' : 'member');
                                const targetVal = String(unwrapCell(r[pkCol]) ?? '');
                                if (!targetVal) return;
                                const qk = quoteRedisArg(redisMeta.key);
                                const qt = quoteRedisArg(targetVal);
                                const cmd =
                                  rtype === 'hash'
                                    ? `HDEL ${qk} ${qt}`
                                    : rtype === 'zset'
                                      ? `ZREM ${qk} ${qt}`
                                      : rtype === 'set'
                                        ? `SREM ${qk} ${qt}`
                                        : `XDEL ${qk} ${qt}`;
                                props.onRunRedisMutation!({
                                  title: t('results.redisConfirmDeleteRowTitle', { key: redisMeta.key }),
                                  statement: cmd,
                                  alwaysConfirm: true,
                                  afterSuccess: () => props.onRefreshRedisKey!(redisMeta.key),
                                });
                              },
                            }
                          : undefined
                    }
                    onMongoCellEdit={hasDocs && isMongoFindResult && !conn.readOnly ? handleMongoGridCellEdit : undefined}
                    onInspectCell={(col, value, rowIndex) => setInspected({ col, value, rowIndex })}
                    onSelectionStats={props.onSelectionStats}
                    onCopy={props.onCopy}
                    onFilteredCount={onFilteredCount}
                  />
                </div>
              )}
              {hasDocs && (mongoView === 'split' || mongoView === 'tree') && rs.docsEjson && (
                <div
                  style={{
                    display: 'flex',
                    flex: mongoView === 'split' ? '1 1 44%' : 1,
                    minWidth: mongoView === 'split' ? 280 : 0,
                    minHeight: 0,
                    borderLeft: mongoView === 'split' ? '1px solid var(--border)' : undefined,
                  }}
                >
                  <MongoBsonTree
                    docsEjson={rs.docsEjson}
                    readOnly={conn.readOnly}
                    onEditField={
                      isMongoFindResult && !conn.readOnly
                        ? (ed) => {
                            setGridMongoDraft(null);
                            setMongoEdit({ ...ed, collection: rs.sourceTable || 'collection', sourceDb: effectiveMongoDb });
                          }
                        : undefined
                    }
                    onCopy={props.onCopy}
                  />
                </div>
              )}
              {hasDocs && mongoView === 'ejson' && rs.docsEjson && (
                <pre className="mono" style={{ flex: 1, margin: 0, padding: 12, overflow: 'auto', fontSize: 12 }}>
                  {rs.docsEjson
                    .map((d) => {
                      try {
                        return JSON.stringify(JSON.parse(d), null, 2);
                      } catch {
                        return d;
                      }
                    })
                    .join('\n\n')}
                </pre>
              )}
              {inspected && (() => {
                const row = rs.rows[inspected.rowIndex];
                const keyCols = rs.primaryKeys.length > 0 ? rs.primaryKeys : rs.uniqueKeys[0] ?? [];
                const rowKey: Record<string, unknown> = {};
                if (row && keyCols.length > 0) {
                  for (const k of keyCols) {
                    const kv = unwrapCell(row[k]);
                    if (kv !== undefined && kv !== null) rowKey[k] = kv;
                  }
                }
                const hasFullKey = keyCols.length > 0 && Object.keys(rowKey).length === keyCols.length;
                const shardTbl = row ? unwrapCell(row['_shard_table']) : undefined;
                const targetTable = typeof shardTbl === 'string' && shardTbl ? shardTbl : rs.sourceTable;
                return (
                  <CellInspector
                    column={inspected.col}
                    value={inspected.value}
                    dialect={conn.dialect}
                    canLoadFull={!demoMode && Boolean(targetTable && hasFullKey)}
                    onLoadFull={
                      !demoMode && targetTable && hasFullKey
                        ? () =>
                            loadCellFullBackend({
                              connId: conn.id,
                              schema: db || (conn.dialect === 'sqlite' ? 'main' : conn.dialect === 'postgres' ? 'public' : ''),
                              table: targetTable,
                              column: inspected.col.name,
                              rowKey,
                            })
                        : undefined
                    }
                    canStageFix={rs.editable && !conn.readOnly && hasFullKey}
                    onStageFix={(newVal) =>
                      props.onStageEdit(rs.id, {
                        rowIndex: inspected.rowIndex,
                        column: inspected.col.name,
                        oldValue: inspected.value,
                        newValue: newVal,
                      })
                    }
                    onCopy={props.onCopy}
                    onClose={() => setInspected(null)}
                  />
                );
              })()}
            </div>
            </div>
              )}
            </div>
          ) : (
            <div className="empty-state" style={{ flex: 1 }}>
              <Icon name="play" size={20} />
              <div className="big">{outcome ? t('results.emptyExecutedNoSet') : t('results.emptyNotRunYet')}</div>
              <div>
                <kbd>Ctrl+Enter</kbd> / <kbd>F5</kbd> · {t('results.emptyShortcutHint')}
              </div>
            </div>
          ))}

        {view.kind === 'messages' && (
          <div className="messages" style={{ flex: 1 }} role="log" aria-label={t('results.messagesAria')}>
            {(outcome?.messages ?? []).length === 0 && <div className="empty-state">{t('results.noMessages')}</div>}
            {(outcome?.messages ?? []).map((m) => (
              <div key={m.id} className={`msg ${m.level === 'error' ? 'error' : ''}`}>
                <span className="time">{m.time}</span>
                <Icon
                  name={m.level === 'ok' ? 'check' : m.level === 'warn' ? 'warning' : m.level === 'error' ? 'error' : 'message'}
                  size={14}
                  className={m.level === 'ok' ? 'ok' : m.level === 'warn' ? 'warn' : m.level === 'error' ? 'err' : 'info'}
                />
                <span>{m.text}</span>
                {m.suggestion && (
                  isRedis && m.code?.startsWith('WRONGTYPE:') && props.onApplyRedisSuggestion ? (
                    <button
                      type="button"
                      className="btn sm primary"
                      style={{ marginLeft: 6 }}
                      onClick={() => props.onApplyRedisSuggestion!(m.suggestion!)}
                    >
                      <Icon name="play" size={11} />
                      {t('results.redisWrongTypeFixBtn', {
                        type: m.code.slice('WRONGTYPE:'.length),
                        cmd: m.suggestion,
                      })}
                    </button>
                  ) : (
                    <span className="suggest">
                      {t('results.didYouMean', { suggestion: m.suggestion })}
                    </span>
                  )
                )}
                {m.planLink && (
                  <button className="btn link" onClick={() => props.onExplain('analyze')}>
                    {t('results.viewPlanLink')}
                  </button>
                )}
                {m.line !== undefined && (
                  <button className="btn link" onClick={() => props.onGotoLine(m.line!)}>
                    {t('results.gotoLineLink', { line: m.line })}
                  </button>
                )}
              </div>
            ))}
          </div>
        )}

        {view.kind === 'plan' && (
          <div style={{ flex: 1, minWidth: 0, overflow: 'auto' }}>
            <PlanView plan={outcome?.plan} dialect={conn.dialect} onMode={props.onExplain} onCopy={props.onCopy} onOpenSql={props.onOpenSql} onCapacity={props.onCapacity} />
          </div>
        )}

        {view.kind === 'history' && (
          <div className="list" style={{ flex: 1 }} aria-label={t('results.tabHistoryAria')}>
            {history.length === 0 && <div className="empty-state">{t('results.tabHistoryEmpty')}</div>}
            {history.map((h) => (
              <div key={h.id} className="list-item" style={{ flexDirection: 'row', alignItems: 'center', gap: 10 }}>
                <Icon name={h.ok ? 'check' : 'error'} size={14} style={{ color: h.ok ? 'var(--ok)' : 'var(--danger)' }} />
                <div style={{ flex: 1, minWidth: 0 }}>
                  <div className="sql">{h.sql.replace(/\s+/g, ' ')}</div>
                  <div className="meta">
                    {new Date(h.at).toLocaleTimeString(locale)} · {h.connId} / {h.db} · {t('results.historyRowsCount', { count: h.rows.toLocaleString(locale) })} · {h.durationMs} ms
                  </div>
                </div>
                <button className="btn sm" onClick={() => props.onInsertSql(h.sql)}>
                  {t('results.insertBtn')}
                </button>
                <button className="btn sm" onClick={() => (props.onOpenHistoryEntry ? props.onOpenHistoryEntry(h) : props.onOpenSql(h.sql, t('app.tabTitleHistoryQuery')))}>
                  {t('results.openTabBtn')}
                </button>
              </div>
            ))}
          </div>
        )}
      </div>

      {view.kind === 'result' && rs && (
        <div className="grid-foot">
          <span>
            {t('results.loadedRows', { count: rs.rows.length.toLocaleString(locale) })}
            {filter && filtered !== rs.rows.length ? t('results.filteredRowsSuffix', { count: filtered.toLocaleString(locale) }) : ''}
            {rs.keysetColumn && rs.rows.length > 0 && (
              <>
                {t('results.keysetCursorLabel')}
                <code>
                  {rs.keysetColumn} {rs.keysetDesc ? '<' : '>'} {String(rs.rows[rs.rows.length - 1][rs.keysetColumn])}
                </code>
              </>
            )}
          </span>
          {rs.hasMore && (
            <button className="btn sm" onClick={() => props.onLoadMore(rs.id)} disabled={run.running}>
              {t('results.loadNextRows', { count: (rs.backendCursor?.pageSize ?? rs.cursor?.pageSize ?? 200).toLocaleString(locale) })}
            </button>
          )}
          {rs.estimatedTotal !== undefined && rs.hasMore && (
            <span>
              {t('results.estTotalPrefix', { total: formatCount(rs.estimatedTotal) })}
              {countState?.state === 'done' && countState.count !== undefined && (
                <>
                  {t('results.exactCountResult', { count: countState.count.toLocaleString(locale), secs: (countState.ms! / 1000).toFixed(1) })}
                </>
              )}
            </span>
          )}
          {rs.hasMore && countState?.state !== 'done' && (
            <button className="btn link" disabled={countState?.state === 'running'} onClick={exactCount} title={t('results.exactCountTitle')}>
              {countState?.state === 'running' ? t('results.exactCountRunning') : t('results.exactCountBtn')}
            </button>
          )}
          <span className="right">
            {rs.shardsHit && rs.shardsHit > 1 ? t('results.fanoutShardsPrefix', { count: rs.shardsHit.toLocaleString(locale) }) : ''}
            {rs.durationMs} ms
          </span>
        </div>
      )}

      {view.kind === 'result' && rs && gridMongoDraft && (
        <div className="pending-bar" style={{ gap: 8 }}>
          <span className="title">
            <Icon name="pencil" size={14} />
            {t('results.mongoEditField', { col: gridMongoDraft.column })}
          </span>
          <select
            className="select"
            style={{ height: 24, fontSize: 11.5 }}
            value={gridMongoDraft.targetType}
            onChange={(e) => setGridMongoDraft((prev) => (prev ? { ...prev, targetType: e.target.value } : prev))}
          >
            <option value="String">String</option>
            <option value="Int32">Int32</option>
            <option value="Int64">Int64</option>
            <option value="Decimal128">Decimal128</option>
            <option value="Double">Double</option>
            <option value="Boolean">Boolean</option>
            <option value="Date">Date</option>
            <option value="ObjectId">ObjectId</option>
            <option value="Null">Null</option>
          </select>
          <input
            autoFocus
            className="field mono"
            style={{ height: 24, fontSize: 12, flex: 1, minWidth: 160 }}
            disabled={gridMongoDraft.targetType === 'Null'}
            placeholder={gridMongoDraft.targetType === 'Null' ? 'null' : undefined}
            value={gridMongoDraft.targetType === 'Null' ? '' : gridMongoDraft.value}
            onChange={(e) => setGridMongoDraft((prev) => (prev ? { ...prev, value: e.target.value } : prev))}
            onKeyDown={(e) => {
              if (e.key === 'Escape') setGridMongoDraft(null);
              if (e.key === 'Enter') {
                const enc = tryEncodeMongoValueToEjson(gridMongoDraft.value, gridMongoDraft.targetType);
                if (!enc.ok) {
                  notifyMsg(t('mongo.invalidFieldValueErr', { type: gridMongoDraft.targetType, err: enc.reason }));
                  return;
                }
                setMongoEdit({
                  docIndex: gridMongoDraft.rowIndex,
                  docIdEjson: gridMongoDraft.docIdEjson,
                  pathSegments: gridMongoDraft.pathSegments,
                  oldValueEjson: gridMongoDraft.oldValueEjson,
                  oldMissing: gridMongoDraft.oldMissing,
                  newValueEjson: enc.ejson,
                  collection: rs.sourceTable || 'collection',
                  sourceDb: effectiveMongoDb,
                });
                setGridMongoDraft(null);
              }
            }}
          />
          <button
            className="btn sm primary"
            onClick={() => {
              const enc = tryEncodeMongoValueToEjson(gridMongoDraft.value, gridMongoDraft.targetType);
              if (!enc.ok) {
                notifyMsg(t('mongo.invalidFieldValueErr', { type: gridMongoDraft.targetType, err: enc.reason }));
                return;
              }
              setMongoEdit({
                docIndex: gridMongoDraft.rowIndex,
                docIdEjson: gridMongoDraft.docIdEjson,
                pathSegments: gridMongoDraft.pathSegments,
                oldValueEjson: gridMongoDraft.oldValueEjson,
                oldMissing: gridMongoDraft.oldMissing,
                newValueEjson: enc.ejson,
                collection: rs.sourceTable || 'collection',
                sourceDb: effectiveMongoDb,
              });
              setGridMongoDraft(null);
            }}
          >
            {t('results.mongoGenSetBtn')}
          </button>
          <button className="btn sm ghost" onClick={() => setGridMongoDraft(null)}>
            {t('results.cancelBtn')}
          </button>
        </div>
      )}

      {view.kind === 'result' && rs && mongoSetRes && mongoEdit && (
        <>
          <div className="pending-bar" style={{ flexWrap: 'wrap', gap: 8 }}>
            <span className="title">
              <Icon name="pencil" size={14} />
              {mongoEdit.op && mongoEdit.op !== 'set'
                ? t('results.mongoMutationBarTitle', { op: `$${mongoEdit.op}`, path: mongoEdit.pathSegments.join('.') || '_id' })
                : t('results.mongoSetTitle', { path: mongoEdit.pathSegments.join('.') })}
            </span>
            {mongoSetRes.typeChangeNote && <span className="tag warn">{mongoSetRes.typeChangeNote}</span>}
            {mongoSetRes.usedSetField && <span className="tag">MongoDB 5.0+ $setField</span>}
            <label className="check-row" style={{ margin: 0, fontSize: 12 }}>
              <input type="checkbox" checked={mongoGuardOld} onChange={(e) => setMongoGuardOld(e.target.checked)} />
              <span>{t('results.mongoGuardOld')}</span>
            </label>
            <span className="actions">
              <button className="btn sm" onClick={() => props.onCopy(mongoSetRes.statement, t('results.copiedMqlToast'))}>
                {t('results.copyMqlBtn')}
              </button>
              <button className="btn sm" onClick={() => props.onInsertSql(mongoSetRes.statement + '\n')}>
                {t('results.insertEditorBtn')}
              </button>
              <button className="btn sm" onClick={() => props.onOpenSql(mongoSetRes.statement + '\n', `$set · ${mongoEdit.collection}`)}>
                {t('results.openInNewTabBtn')}
              </button>
              <button className="btn sm ghost" onClick={() => setMongoEdit(null)}>
                {t('results.discardBtn')}
              </button>
              {conn.readOnly ? (
                <span className="ro-note">
                  <Icon name="lock" size={13} />
                  {t('results.readOnlyChip')}
                </span>
              ) : (
                props.onRunMongoSnippet && (
                  <button
                    className="btn sm primary"
                    onClick={() => {
                      const stmt = mongoSetRes.statement;
                      const targetDb = mongoEdit.sourceDb || effectiveMongoDb;
                      setMongoEdit(null);
                      props.onRunMongoSnippet!(stmt, targetDb);
                    }}
                  >
                    {t('results.runNowBtn')}
                  </button>
                )
              )}
            </span>
          </div>
          <pre className="pending-sql" aria-label={t('results.mongoSetPreAria')}>
            {mongoSetRes.statement}
          </pre>
        </>
      )}

      {view.kind === 'result' && rs && isMongo && pendingDeletes.length > 0 && mongoDeleteStmt && (
        <>
          <div className="pending-bar has-deletes" style={{ flexWrap: 'wrap', gap: 8 }}>
            <span className="title">
              <Icon name="trash" size={14} />
              {t('results.mongoDeletePendingTitle', { count: pendingDeletes.length })}
            </span>
            <span className="pending-pill danger">{t('results.pendingDeletePill', { count: pendingDeletes.length })}</span>
            <span className="actions">
              <button className="btn sm" onClick={() => props.onCopy(mongoDeleteStmt, t('results.copiedMqlToast'))}>
                {t('results.copyMqlBtn')}
              </button>
              <button className="btn sm" onClick={() => props.onInsertSql(mongoDeleteStmt + '\n')}>
                {t('results.insertEditorBtn')}
              </button>
              <button className="btn sm" onClick={() => props.onOpenSql(mongoDeleteStmt + '\n', `deleteMany · ${rs.sourceTable || 'collection'}`)}>
                {t('results.openInNewTabBtn')}
              </button>
              <button className="btn sm ghost" onClick={() => props.onDiscard(rs.id)}>
                {t('results.discardBtn')}
              </button>
              {conn.readOnly ? (
                <span className="ro-note">
                  <Icon name="lock" size={13} />
                  {t('results.readOnlyChip')}
                </span>
              ) : (
                props.onRunMongoSnippet && (
                  <button
                    className="btn sm danger"
                    onClick={() => {
                      const stmt = mongoDeleteStmt;
                      props.onDiscard(rs.id);
                      props.onRunMongoSnippet!(stmt, effectiveMongoDb);
                    }}
                  >
                    {t('results.runNowBtn')}
                  </button>
                )
              )}
            </span>
          </div>
          <pre className="pending-sql" aria-label={t('results.mongoSetPreAria')}>
            {mongoDeleteStmt}
          </pre>
        </>
      )}

      {view.kind === 'result' && rs && (activeEdits.length > 0 || (!isMongo && pendingDeletes.length > 0)) && (
        <>
          <div className={`pending-bar ${deleteCount > 0 ? 'has-deletes' : ''}`}>
            <span className="title">
              <Icon name={deleteCount > 0 && editCount === 0 ? 'trash' : 'pencil'} size={14} />
              {t('results.pendingChangesCount', { count: activeEdits.length + pendingDeletes.length })}
            </span>
            {deleteCount > 0 && <span className="pending-pill danger">{t('results.pendingDeletePill', { count: deleteCount })}</span>}
            {editCount > 0 && <span className="pending-pill warn">{t('results.pendingEditPill', { count: editCount })}</span>}
            <span className="desc">
              {activeEdits.length === 1 && deleteCount === 0
                ? `${activeEdits[0].column}: ${formatCell(activeEdits[0].oldValue, rs.columns.find((c) => c.name === activeEdits[0].column)!)} → ${formatCell(activeEdits[0].newValue, rs.columns.find((c) => c.name === activeEdits[0].column)!)}`
                : t('results.pendingRowsTouched', { rows: new Set([...activeEdits.map((p) => p.rowIndex), ...pendingDeletes]).size })}
              {generated.length > 0 &&
                (manual > 0
                  ? t('results.pendingManualSuffix', { count: manual })
                  : generated[0].keySource === 'unique_key'
                    ? t('results.pendingKeySourceUk')
                    : t('results.pendingKeySourcePk'))}
            </span>
            <span className="actions">
              <button className="btn sm" onClick={() => setShowSql((s) => !s)} aria-expanded={showSql}>
                {showSql ? t('results.hideSqlBtn') : t('results.showSqlBtn')}
              </button>
              <button className="btn sm" onClick={() => props.onCopy(allSql, t('results.copiedSqlToast'))} disabled={!allSql}>
                {t('results.copySqlBtn')}
              </button>
              <button className="btn sm" onClick={() => props.onOpenSql(allSql + '\n', t('results.pendingTabTitle'))} disabled={!allSql}>
                {t('results.openInNewTabBtn')}
              </button>
              <button className="btn sm ghost" onClick={() => props.onDiscard(rs.id)}>
                {t('results.discardBtn')}
              </button>
              {conn.readOnly ? (
                <span className="ro-note">
                  <Icon name="lock" size={13} />
                  {t('results.readOnlyApplyHint')}
                </span>
              ) : (
                <button
                  className={`btn sm ${deleteCount > 0 ? 'danger' : 'primary'}`}
                  disabled={runnable.length === 0}
                  onClick={() =>
                    props.onApply(
                      rs.id,
                      generated
                        .filter((g) => !g.needsManualWhere)
                        .map((g) => ({
                          kind: g.kind,
                          rowIndex: g.rowIndex,
                          edit: g.edit,
                          sql: g.sql,
                          keySource: g.keySource,
                        })),
                      manual
                    )
                  }
                >
                  {t('results.applyBtn', { count: runnable.length })}
                </button>
              )}
            </span>
          </div>
          {showSql && (
            <pre className="pending-sql" aria-label={t('results.generatedUpdateAria')}>
              {generated.map((g, i) => (
                <div key={i} className={['stmt-row', g.kind === 'delete' ? 'stmt-delete' : '', g.needsManualWhere ? 'manual' : ''].filter(Boolean).join(' ')}>
                  {g.sql}
                </div>
              ))}
            </pre>
          )}
        </>
      )}
      {menu && <ContextMenu {...menu} onClose={() => setMenu(null)} />}
    </section>
  );
}
