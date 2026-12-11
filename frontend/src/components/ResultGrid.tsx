import { useEffect, useMemo, useRef, useState, type KeyboardEvent as ReactKeyboardEvent, type MouseEvent as ReactMouseEvent } from 'react';
import { useVirtualizer } from '@tanstack/react-virtual';
import { Icon } from './Icon';
import { getCellDrift, isBinaryPreviewCell, isCellEnvelope, isCellTruncated, isMissingCell, unwrapCell } from '../lib/cell';
import { useI18n } from '../i18n';
import type { PendingEdit, ResultColumn, ResultSet, Row, SelectionStats } from '../types';

export interface GridContextMenuEvent {
  x: number;
  y: number;
  zone: 'cell' | 'rownum';
  dataIndex: number;
  viewIndex: number;
  col: ResultColumn | null;
  rawValue: unknown;
  targetRowIndices: number[];
  selectedColValues: unknown[];
}

interface ResultGridProps {
  rs: ResultSet;
  readOnly: boolean;
  rowHeight: number;
  pending: PendingEdit[];
  pendingDeletes?: number[];
  clearSelectionSeq?: number;
  filterText: string;
  onStageEdit: (edit: PendingEdit) => void;
  onToggleDeleteRows?: (dataIndices: number[]) => void;
  onUndoPending?: () => void;
  onSelectedRowsChange?: (dataIndices: number[]) => void;
  onGridContextMenu?: (ev: GridContextMenuEvent) => void;
  onManualUpdateTemplate: (rowIndex: number, column: string) => void;
  onNonEditableDoubleClick?: (rowIndex: number, column: string) => void;
  rowAction?: {
    col: string;
    label: string;
    kind?: 'open' | 'delete';
    alwaysVisible?: boolean;
    title?: string;
    onTrigger: (rowIndex: number, row: Row) => void;
  };
  onMongoCellEdit?: (rowIndex: number, column: string, rawCell: unknown) => void;
  onInspectCell: (col: ResultColumn, value: unknown, rowIndex: number) => void;
  onSelectionStats: (s: SelectionStats | null) => void;
  onCopy: (text: string, what: string) => void;
  onFilteredCount: (n: number) => void;
}

interface Cell {
  r: number;
  c: number;
}

const HEADER_H = 33;
const ROWNUM_W = 56;

export function formatCell(v: unknown, col: ResultColumn): string {
  if (isMissingCell(v)) return '∅';
  if (isCellEnvelope(v) && v.k === 'array') {
    return typeof v.v === 'string' ? v.v : Array.isArray(v.v) ? `[ ${v.v.length} ]` : '[ ]';
  }
  if (isCellEnvelope(v) && v.raw === 'null') return 'null';
  const uv = unwrapCell(v);
  if (uv === null || uv === undefined) return 'NULL';
  // Never coerce rawNumeric strings (64-bit BIGINT / DECIMAL) through JS Number.
  if (col.rawNumeric && typeof uv === 'string') return uv;
  if (col.numeric && typeof uv === 'number' && col.scale !== undefined) return uv.toFixed(col.scale);
  return String(uv);
}

function defaultWidth(col: ResultColumn): number {
  let w = 140;
  if (col.provenance) w = 230;
  else if (col.numeric) w = col.pk ? 110 : 120;
  else if (/datetime|timestamp/i.test(col.type)) w = 170;
  else if (/^date$/i.test(col.type)) w = 110;
  else if (/^text|json/i.test(col.type)) w = 240;
  else {
    const m = /\((\d+)\)/.exec(col.type);
    if (m) w = Math.min(260, Math.max(100, Number(m[1]) * 7));
  }
  return Math.max(w, col.name.length * 8 + 44);
}

function parseInput(text: string, col: ResultColumn): unknown {
  if (text === 'NULL') return null;
  const trimmed = text.trim();
  // Preserve exact string for rawNumeric (BIGINT / DECIMAL) to prevent 2^53 precision loss.
  if (col.rawNumeric && /^-?\d+(\.\d+)?$/.test(trimmed)) return trimmed;
  if (col.numeric && /^-?\d+(\.\d+)?$/.test(trimmed)) {
    const n = Number(trimmed);
    return Number.isSafeInteger(n) || trimmed.includes('.') ? n : trimmed;
  }
  return text;
}

function compareCells(vaRaw: unknown, vbRaw: unknown, col: ResultColumn): number {
  const ma = isMissingCell(vaRaw);
  const mb = isMissingCell(vbRaw);
  if (ma !== mb) return ma ? 1 : -1;
  if (ma && mb) return 0;
  const va = unwrapCell(vaRaw);
  const vb = unwrapCell(vbRaw);
  if (va === vb) return 0;
  if (va === null || va === undefined) return 1;
  if (vb === null || vb === undefined) return -1;
  if (typeof va === 'number' && typeof vb === 'number') return va - vb;
  if (col.numeric) {
    const sa = String(va).trim();
    const sb = String(vb).trim();
    if (/^-?\d+$/.test(sa) && /^-?\d+$/.test(sb)) {
      const ba = BigInt(sa);
      const bb = BigInt(sb);
      return ba < bb ? -1 : ba > bb ? 1 : 0;
    }
    const na = Number(sa);
    const nb = Number(sb);
    if (!Number.isNaN(na) && !Number.isNaN(nb)) return na - nb;
  }
  return String(va).localeCompare(String(vb));
}

function makeFilter(text: string, cols: ResultColumn[]): ((row: Row) => boolean) | null {
  const t = text.trim();
  if (!t) return null;
  const isNull = /^(\w+)\s+is\s+(not\s+)?null$/i.exec(t);
  if (isNull && cols.some((c) => c.name === isNull[1])) {
    const col = isNull[1];
    const not = Boolean(isNull[2]);
    return (row) => (row[col] === null || row[col] === undefined) !== not;
  }
  const m = /^(\w+)\s*(=|!=|<>|>=|<=|>|<|~)\s*(.+)$/.exec(t);
  if (m && cols.some((c) => c.name === m[1])) {
    const [, col, op, rawVal] = m;
    const val = rawVal.trim().replace(/^'(.*)'$/, '$1');
    const num = Number(val);
    return (row) => {
      const v = unwrapCell(row[col]);
      if (op === '~') return String(v ?? '').toLowerCase().includes(val.toLowerCase());
      const vNum = typeof v === 'number' ? v : typeof v === 'string' && /^-?\d+(\.\d+)?$/.test(v) ? Number(v) : NaN;
      const bothNum = !Number.isNaN(vNum) && !Number.isNaN(num) && val !== '';
      const a = bothNum ? vNum : String(v ?? 'NULL');
      const b = bothNum ? num : val;
      switch (op) {
        case '=':
          return a === b;
        case '!=':
        case '<>':
          return a !== b;
        case '>':
          return a > b;
        case '<':
          return a < b;
        case '>=':
          return a >= b;
        default:
          return a <= b;
      }
    };
  }
  const needle = t.toLowerCase();
  return (row) => Object.values(row).some((v) => String(v ?? 'NULL').toLowerCase().includes(needle));
}

export function ResultGrid({
  rs,
  readOnly,
  rowHeight,
  pending,
  pendingDeletes,
  clearSelectionSeq,
  filterText,
  onStageEdit,
  onToggleDeleteRows,
  onUndoPending,
  onSelectedRowsChange,
  onGridContextMenu,
  onManualUpdateTemplate,
  onNonEditableDoubleClick,
  rowAction,
  onMongoCellEdit,
  onInspectCell,
  onSelectionStats,
  onCopy,
  onFilteredCount,
}: ResultGridProps) {
  const { locale, t } = useI18n();
  const scrollRef = useRef<HTMLDivElement | null>(null);
  const [widths, setWidths] = useState<number[]>(() => rs.columns.map(defaultWidth));
  const [sort, setSort] = useState<{ c: number; desc: boolean } | null>(null);
  const [anchor, setAnchor] = useState<Cell | null>(null);
  const [focus, setFocus] = useState<Cell | null>(null);
  const [selectedRows, setSelectedRows] = useState<Set<number>>(() => new Set());
  const [lastRowAnchor, setLastRowAnchor] = useState<number | null>(null);
  const [editing, setEditing] = useState<{ cell: Cell; value: string } | null>(null);
  const dragging = useRef(false);

  useEffect(() => {
    setWidths(rs.columns.map(defaultWidth));
    setSort(null);
    setAnchor(null);
    setFocus(null);
    setSelectedRows(new Set());
    setLastRowAnchor(null);
    setEditing(null);
  }, [rs.id, rs.columns]);

  useEffect(() => {
    if (clearSelectionSeq) {
      setSelectedRows(new Set());
      setLastRowAnchor(null);
      setAnchor(null);
      setFocus(null);
    }
  }, [clearSelectionSeq]);

  useEffect(() => {
    setSelectedRows((prev) => {
      let changed = false;
      for (const idx of prev) {
        if (idx < 0 || idx >= rs.rows.length) {
          changed = true;
          break;
        }
      }
      if (!changed) return prev;
      const next = new Set<number>();
      for (const idx of prev) {
        if (idx >= 0 && idx < rs.rows.length) next.add(idx);
      }
      return next;
    });
  }, [rs.rows.length]);

  const pendingMap = useMemo(() => {
    const m = new Map<string, PendingEdit>();
    for (const p of pending) m.set(`${p.rowIndex}:${p.column}`, p);
    return m;
  }, [pending]);

  const pendingDeleteSet = useMemo(() => new Set(pendingDeletes ?? []), [pendingDeletes]);

  const valueAt = (dataIndex: number, col: ResultColumn): unknown => {
    const p = pendingMap.get(`${dataIndex}:${col.name}`);
    return p ? p.newValue : rs.rows[dataIndex]?.[col.name];
  };

  const view = useMemo(() => {
    const pred = makeFilter(filterText, rs.columns);
    let idx = rs.rows.map((_, i) => i);
    if (pred) idx = idx.filter((i) => pred(rs.rows[i]));
    if (sort) {
      const col = rs.columns[sort.c];
      idx.sort((a, b) => {
        const cmp = compareCells(rs.rows[a][col.name], rs.rows[b][col.name], col);
        return sort.desc ? -cmp : cmp;
      });
    }
    return idx;
  }, [rs.rows, rs.columns, filterText, sort]);

  useEffect(() => onFilteredCount(view.length), [view.length, onFilteredCount]);

  const orderedSelectedRows = useMemo(
    () => (selectedRows.size === 0 ? [] : view.filter((idx) => selectedRows.has(idx))),
    [selectedRows, view]
  );

  useEffect(() => {
    onSelectedRowsChange?.(orderedSelectedRows);
  }, [orderedSelectedRows, onSelectedRowsChange]);

  const virt = useVirtualizer({
    count: view.length,
    getScrollElement: () => scrollRef.current,
    estimateSize: () => rowHeight,
    overscan: 16,
    scrollMargin: HEADER_H,
  });

  useEffect(() => {
    virt.measure();
  }, [rowHeight, virt]);

  const rect =
    anchor && focus
      ? {
          r1: Math.min(anchor.r, focus.r),
          r2: Math.max(anchor.r, focus.r),
          c1: Math.min(anchor.c, focus.c),
          c2: Math.max(anchor.c, focus.c),
        }
      : null;

  useEffect(() => {
    if (orderedSelectedRows.length > 0) {
      let cells = 0;
      let numeric = 0;
      let sum = 0;
      let max = -Infinity;
      let min = Infinity;
      const totalCells = orderedSelectedRows.length * rs.columns.length;
      if (totalCells > 200_000) {
        onSelectionStats({ cells: totalCells, numeric: 0, sum: 0, avg: 0, max: 0, min: 0 });
        return;
      }
      for (const dataIndex of orderedSelectedRows) {
        for (let c = 0; c < rs.columns.length; c++) {
          cells++;
          const col = rs.columns[c];
          const v = unwrapCell(valueAt(dataIndex, col));
          if (col.numeric && v !== null && v !== undefined) {
            const num = typeof v === 'number' ? v : Number(v);
            if (!Number.isNaN(num) && Number.isFinite(num)) {
              numeric++;
              sum += num;
              max = Math.max(max, num);
              min = Math.min(min, num);
            }
          }
        }
      }
      onSelectionStats({ cells, numeric, sum, avg: numeric ? sum / numeric : 0, max: numeric ? max : 0, min: numeric ? min : 0 });
      return;
    }
    if (!rect) {
      onSelectionStats(null);
      return;
    }
    let cells = 0;
    let numeric = 0;
    let sum = 0;
    let max = -Infinity;
    let min = Infinity;
    const rowsN = Math.min(rect.r2, view.length - 1) - rect.r1 + 1;
    if (rowsN * (rect.c2 - rect.c1 + 1) > 200_000) {
      onSelectionStats({ cells: rowsN * (rect.c2 - rect.c1 + 1), numeric: 0, sum: 0, avg: 0, max: 0, min: 0 });
      return;
    }
    for (let r = rect.r1; r <= rect.r2 && r < view.length; r++) {
      for (let c = rect.c1; c <= rect.c2; c++) {
        cells++;
        const col = rs.columns[c];
        const v = unwrapCell(valueAt(view[r], col));
        if (col.numeric && v !== null && v !== undefined) {
          const num = typeof v === 'number' ? v : Number(v);
          if (!Number.isNaN(num) && Number.isFinite(num)) {
            numeric++;
            sum += num;
            max = Math.max(max, num);
            min = Math.min(min, num);
          }
        }
      }
    }
    onSelectionStats({ cells, numeric, sum, avg: numeric ? sum / numeric : 0, max: numeric ? max : 0, min: numeric ? min : 0 });
  }, [anchor, focus, view, pendingMap, orderedSelectedRows]);

  const hasReliableKey = (dataIndex: number) => {
    const row = rs.rows[dataIndex];
    if (!row) return false;
    const isUsableKey = (k: string) => row[k] !== null && row[k] !== undefined && !isCellTruncated(row[k]);
    if (rs.primaryKeys.length > 0 && rs.primaryKeys.every(isUsableKey)) return true;
    return rs.uniqueKeys.some((cols) => cols.length > 0 && cols.every(isUsableKey));
  };

  const startEdit = (cell: Cell) => {
    const col = rs.columns[cell.c];
    if (!col || col.provenance) return;
    if (onMongoCellEdit) {
      const dataIndex = view[cell.r];
      const raw = rs.rows[dataIndex]?.[col.name];
      if (col.name === '_id') {
        onInspectCell(col, raw, dataIndex);
        return;
      }
      onMongoCellEdit(dataIndex, col.name, raw);
      return;
    }
    if (!rs.editable) {
      if (onNonEditableDoubleClick) {
        onNonEditableDoubleClick(view[cell.r], col.name);
      }
      return;
    }
    const dataIndex = view[cell.r];
    if (pendingDeleteSet.has(dataIndex)) return;
    const v = valueAt(dataIndex, col);
    const raw = rs.rows[dataIndex]?.[col.name];
    const hasPending = pendingMap.has(`${dataIndex}:${col.name}`);
    if (isCellTruncated(v) || (!hasPending && isCellTruncated(raw)) || isBinaryPreviewCell(v, col.kind)) {
      onInspectCell(col, v, dataIndex);
      return;
    }
    // For read-only connections or tables without PK/UK, jump directly to a safe reviewable UPDATE template.
    if (readOnly || !hasReliableKey(dataIndex)) {
      onManualUpdateTemplate(dataIndex, col.name);
      return;
    }
    setEditing({ cell, value: v === null || v === undefined ? 'NULL' : formatCell(v, col) });
  };

  const commitEdit = () => {
    if (!editing) return;
    const { cell, value } = editing;
    const col = rs.columns[cell.c];
    const dataIndex = view[cell.r];
    const original = rs.rows[dataIndex][col.name];
    const next = parseInput(value, col);
    setEditing(null);
    const unchanged = next === original || (next !== null && original !== null && formatCell(next, col) === formatCell(original, col));
    const existing = pendingMap.get(`${dataIndex}:${col.name}`);
    if (unchanged && !existing) return;
    onStageEdit({ rowIndex: dataIndex, column: col.name, oldValue: original, newValue: unchanged ? original : next });
    scrollRef.current?.focus();
  };

  const copySelection = (withHeaders: boolean) => {
    if (orderedSelectedRows.length > 0) {
      const cols = rs.columns;
      const lines: string[] = [];
      if (withHeaders) lines.push(cols.map((c) => c.name).join('\t'));
      for (const dataIndex of orderedSelectedRows) {
        lines.push(cols.map((c) => formatCell(valueAt(dataIndex, c), c)).join('\t'));
      }
      const n = orderedSelectedRows.length * cols.length;
      onCopy(
        lines.join('\n'),
        withHeaders ? t('results.copiedCellsWithHeaders', { count: n.toLocaleString(locale) }) : t('results.copiedCells', { count: n.toLocaleString(locale) })
      );
      return;
    }
    if (!rect) return;
    const lines: string[] = [];
    if (withHeaders) lines.push(rs.columns.slice(rect.c1, rect.c2 + 1).map((c) => c.name).join('\t'));
    for (let r = rect.r1; r <= rect.r2 && r < view.length; r++) {
      const cells: string[] = [];
      for (let c = rect.c1; c <= rect.c2; c++) cells.push(formatCell(valueAt(view[r], rs.columns[c]), rs.columns[c]));
      lines.push(cells.join('\t'));
    }
    const n = (Math.min(rect.r2, view.length - 1) - rect.r1 + 1) * (rect.c2 - rect.c1 + 1);
    onCopy(
      lines.join('\n'),
      withHeaders ? t('results.copiedCellsWithHeaders', { count: n.toLocaleString(locale) }) : t('results.copiedCells', { count: n.toLocaleString(locale) })
    );
  };

  const moveTo = (cell: Cell, extend: boolean) => {
    const c = { r: Math.max(0, Math.min(view.length - 1, cell.r)), c: Math.max(0, Math.min(rs.columns.length - 1, cell.c)) };
    setSelectedRows(new Set());
    setLastRowAnchor(null);
    if (!extend) setAnchor(c);
    setFocus(c);
    virt.scrollToIndex(c.r, { align: 'auto' });
  };

  const onKeyDown = (e: ReactKeyboardEvent) => {
    if (editing) return;
    const mod = e.ctrlKey || e.metaKey;
    if (mod && e.key.toLowerCase() === 'z' && !e.shiftKey) {
      if (onUndoPending) {
        e.preventDefault();
        onUndoPending();
      }
      return;
    }
    if (mod && e.key.toLowerCase() === 'c') {
      e.preventDefault();
      copySelection(e.shiftKey);
      return;
    }
    if (mod && e.key.toLowerCase() === 'a') {
      e.preventDefault();
      setSelectedRows(new Set());
      setLastRowAnchor(null);
      setAnchor({ r: 0, c: 0 });
      setFocus({ r: view.length - 1, c: rs.columns.length - 1 });
      return;
    }
    if (e.key === 'Delete') {
      // Anti-misclick: only full-row selection triggers staged row delete; single-cell Delete does nothing.
      if (orderedSelectedRows.length > 0 && !readOnly && rs.editable && onToggleDeleteRows) {
        e.preventDefault();
        onToggleDeleteRows(orderedSelectedRows);
      }
      return;
    }
    if (e.key === 'Escape') {
      setSelectedRows(new Set());
      setLastRowAnchor(null);
      setAnchor(null);
      setFocus(null);
      return;
    }
    if (!focus) return;
    if (e.key === ' ') {
      e.preventDefault();
      const col = rs.columns[focus.c];
      const dataIndex = view[focus.r];
      if (col && dataIndex !== undefined) onInspectCell(col, valueAt(dataIndex, col), dataIndex);
      return;
    }
    if (selectedRows.size > 0 && (e.key === 'ArrowUp' || e.key === 'ArrowDown')) {
      e.preventDefault();
      const nextR = Math.max(0, Math.min(view.length - 1, focus.r + (e.key === 'ArrowUp' ? -1 : 1)));
      const nextDataIdx = view[nextR];
      if (nextDataIdx === undefined) return;
      if (e.shiftKey) {
        const startR = lastRowAnchor ?? focus.r;
        const lo = Math.min(startR, nextR);
        const hi = Math.max(startR, nextR);
        const nextSet = new Set<number>();
        for (let i = lo; i <= hi; i++) nextSet.add(view[i]);
        setSelectedRows(nextSet);
      } else {
        setSelectedRows(new Set([nextDataIdx]));
        setLastRowAnchor(nextR);
      }
      setAnchor(null);
      setFocus({ r: nextR, c: 0 });
      virt.scrollToIndex(nextR, { align: 'auto' });
      return;
    }
    const d: Record<string, [number, number]> = { ArrowUp: [-1, 0], ArrowDown: [1, 0], ArrowLeft: [0, -1], ArrowRight: [0, 1], PageDown: [20, 0], PageUp: [-20, 0] };
    if (d[e.key]) {
      e.preventDefault();
      moveTo({ r: focus.r + d[e.key][0], c: focus.c + d[e.key][1] }, e.shiftKey);
    } else if (e.key === 'Home' || e.key === 'End') {
      e.preventDefault();
      moveTo(mod ? { r: e.key === 'Home' ? 0 : view.length - 1, c: focus.c } : { r: focus.r, c: e.key === 'Home' ? 0 : rs.columns.length - 1 }, e.shiftKey);
    } else if (e.key === 'F2' || e.key === 'Enter') {
      e.preventDefault();
      startEdit(focus);
    }
  };

  const onCellMouseDown = (e: ReactMouseEvent, cell: Cell) => {
    if (e.button !== 0) return;
    if (editing && (editing.cell.r !== cell.r || editing.cell.c !== cell.c)) commitEdit();
    setSelectedRows(new Set());
    setLastRowAnchor(null);
    if (e.shiftKey && anchor) setFocus(cell);
    else {
      setAnchor(cell);
      setFocus(cell);
    }
    dragging.current = true;
  };

  const onRowNumMouseDown = (e: ReactMouseEvent, r: number, dataIndex: number) => {
    if (e.button !== 0) return;
    if (editing) commitEdit();
    const mod = e.ctrlKey || e.metaKey;
    if (e.shiftKey && (lastRowAnchor !== null || focus)) {
      const startR = lastRowAnchor ?? focus!.r;
      const lo = Math.min(startR, r);
      const hi = Math.max(startR, r);
      setSelectedRows((prev) => {
        const next = mod ? new Set(prev) : new Set<number>();
        for (let i = lo; i <= hi; i++) {
          if (view[i] !== undefined) next.add(view[i]);
        }
        return next;
      });
      if (lastRowAnchor === null) setLastRowAnchor(startR);
    } else if (mod) {
      setSelectedRows((prev) => {
        const next = new Set(prev);
        if (next.has(dataIndex)) next.delete(dataIndex);
        else next.add(dataIndex);
        return next;
      });
      setLastRowAnchor(r);
    } else {
      setSelectedRows(new Set([dataIndex]));
      setLastRowAnchor(r);
    }
    setAnchor(null);
    setFocus({ r, c: 0 });
  };

  useEffect(() => {
    const up = () => (dragging.current = false);
    window.addEventListener('mouseup', up);
    return () => window.removeEventListener('mouseup', up);
  }, []);

  const startResize = (e: ReactMouseEvent, c: number) => {
    e.preventDefault();
    e.stopPropagation();
    const startX = e.clientX;
    const startW = widths[c];
    const move = (ev: MouseEvent) => setWidths((w) => w.map((x, i) => (i === c ? Math.max(48, startW + ev.clientX - startX) : x)));
    const up = () => {
      window.removeEventListener('mousemove', move);
      window.removeEventListener('mouseup', up);
    };
    window.addEventListener('mousemove', move);
    window.addEventListener('mouseup', up);
  };

  const totalWidth = ROWNUM_W + widths.reduce((s, w) => s + w, 0);

  return (
    <div
      className="grid-scroll"
      ref={scrollRef}
      tabIndex={0}
      role="grid"
      aria-label={t('results.gridAria', { title: rs.title, rows: view.length })}
      aria-rowcount={view.length}
      onKeyDown={onKeyDown}
    >
      <div style={{ width: totalWidth, minWidth: '100%', position: 'relative' }}>
        <div className="grid-head" style={{ width: totalWidth, minWidth: '100%' }} role="row">
          <div
            className="gcell rownum"
            style={{ width: ROWNUM_W }}
            role="columnheader"
            title={t('results.selectAllTitle')}
            onMouseDown={() => {
              setSelectedRows(new Set());
              setLastRowAnchor(null);
              setAnchor({ r: 0, c: 0 });
              setFocus({ r: view.length - 1, c: rs.columns.length - 1 });
            }}
          >
            #
          </div>
          {rs.columns.map((col, c) => (
            <div
              key={col.name + c}
              className={`gcell ghead ${col.numeric ? 'num' : ''}`}
              style={{ width: widths[c] }}
              role="columnheader"
              aria-sort={sort?.c === c ? (sort.desc ? 'descending' : 'ascending') : undefined}
              title={`${col.name} ${col.type}${col.affinity ? t('results.colHeadAffinity', { affinity: col.affinity }) : ''}${col.pk ? t('results.colHeadPk') : ''}${col.rawNumeric ? t('results.colHeadRawNumeric') : ''}${t('results.colHeadSortHint')}`}
              onClick={() => setSort((s) => (s?.c !== c ? { c, desc: false } : s.desc ? null : { c, desc: true }))}
            >
              {col.pk && <Icon name="key" size={12} style={{ color: 'var(--syn-number)' }} />}
              <span>{col.name}</span>
              {!col.provenance && <span className="type">{col.type.replace(/\(.*\)/, '')}</span>}
              {sort?.c === c && <span className="sort">{sort.desc ? '↓' : '↑'}</span>}
              <span className="col-resize" onMouseDown={(e) => startResize(e, c)} onClick={(e) => e.stopPropagation()} />
            </div>
          ))}
        </div>
        <div style={{ height: virt.getTotalSize(), position: 'relative' }}>
          {virt.getVirtualItems().map((v) => {
            const dataIndex = view[v.index];
            const r = v.index;
            const isRowDeleted = pendingDeleteSet.has(dataIndex);
            const isRowSelected = selectedRows.has(dataIndex);
            const rowCls = ['grid-row', isRowDeleted ? 'deleted' : '', isRowSelected ? 'row-selected' : ''].filter(Boolean).join(' ');
            return (
              <div
                key={v.key}
                className={rowCls}
                role="row"
                aria-rowindex={r + 1}
                style={{ top: v.start - HEADER_H, height: rowHeight, width: totalWidth, minWidth: '100%' }}
              >
                <div
                  className="gcell rownum"
                  style={{ width: ROWNUM_W }}
                  role="rowheader"
                  title={isRowDeleted ? t('results.rowMarkedDeleteTitle') : t('results.rowNumMultiSelectHint')}
                  onMouseDown={(e) => onRowNumMouseDown(e, r, dataIndex)}
                  onContextMenu={(e) => {
                    e.preventDefault();
                    scrollRef.current?.focus();
                    let nextTargets = orderedSelectedRows;
                    if (!selectedRows.has(dataIndex)) {
                      setSelectedRows(new Set([dataIndex]));
                      setLastRowAnchor(r);
                      setAnchor(null);
                      setFocus({ r, c: 0 });
                      nextTargets = [dataIndex];
                    }
                    onGridContextMenu?.({
                      x: e.clientX,
                      y: e.clientY,
                      zone: 'rownum',
                      dataIndex,
                      viewIndex: r,
                      col: null,
                      rawValue: null,
                      targetRowIndices: nextTargets.length > 0 ? nextTargets : [dataIndex],
                      selectedColValues: [],
                    });
                  }}
                >
                  {isRowDeleted && (
                    <span
                      className="row-del-mark"
                      onMouseDown={(e) => e.stopPropagation()}
                      onClick={(e) => {
                        e.stopPropagation();
                        if (!readOnly && rs.editable) onToggleDeleteRows?.([dataIndex]);
                      }}
                    >
                      −
                    </span>
                  )}
                  {!isRowDeleted && isRowSelected && <span className="row-sel-dot" />}
                  <span>{r + 1}</span>
                </div>
                {rs.columns.map((col, c) => {
                  const p = pendingMap.get(`${dataIndex}:${col.name}`);
                  const rawCell = p ? p.newValue : rs.rows[dataIndex][col.name];
                  const v2 = unwrapCell(rawCell);
                  const missing = !p && isMissingCell(rawCell);
                  const isArr = !p && isCellEnvelope(rawCell) && rawCell.k === 'array';
                  const drift = p ? undefined : getCellDrift(rawCell);
                  const sel = isRowSelected || (selectedRows.size === 0 && Boolean(rect && r >= rect.r1 && r <= rect.r2 && c >= rect.c1 && c <= rect.c2));
                  const isEditing = editing && editing.cell.r === r && editing.cell.c === c;
                  const cls = [
                    'gcell',
                    col.numeric ? 'num' : '',
                    col.provenance ? 'prov' : '',
                    missing ? 'missing' : (v2 === null || v2 === undefined ? 'null' : ''),
                    p ? 'edited' : '',
                    sel ? 'selected' : '',
                  ].join(' ');
                  return (
                    <div
                      key={col.name + c}
                      className={cls}
                      style={{ width: widths[c] }}
                      role="gridcell"
                      aria-selected={Boolean(sel)}
                      title={
                        isRowDeleted
                          ? t('results.rowMarkedDeleteTitle')
                          : p
                            ? t('results.cellPendingTitle', { old: formatCell(p.oldValue, col) })
                            : missing
                              ? t('results.cellMissingTitle')
                              : drift
                                ? t('results.cellDriftTitle', { drift, affinity: col.affinity ?? '' })
                                : t('results.cellDefaultTitle')
                      }
                      onMouseDown={(e) => onCellMouseDown(e, { r, c })}
                      onMouseEnter={() => {
                        if (dragging.current && anchor) setFocus({ r, c });
                      }}
                      onContextMenu={(e) => {
                        e.preventDefault();
                        scrollRef.current?.focus();
                        if (!onGridContextMenu) {
                          onInspectCell(col, rawCell, dataIndex);
                          return;
                        }
                        const inRect = Boolean(rect && r >= rect.r1 && r <= rect.r2 && c >= rect.c1 && c <= rect.c2);
                        if (!isRowSelected && !inRect) {
                          setSelectedRows(new Set());
                          setLastRowAnchor(null);
                          setAnchor({ r, c });
                          setFocus({ r, c });
                        }
                        const targetRows = isRowSelected && orderedSelectedRows.length > 0 ? orderedSelectedRows : [dataIndex];
                        let selectedColValues: unknown[] = [rawCell];
                        if (isRowSelected && orderedSelectedRows.length > 1) {
                          selectedColValues = orderedSelectedRows.map((idx) => valueAt(idx, col));
                        } else if (inRect && rect && rect.r2 > rect.r1) {
                          const vals: unknown[] = [];
                          for (let rr = rect.r1; rr <= rect.r2 && rr < view.length; rr++) {
                            vals.push(valueAt(view[rr], col));
                          }
                          selectedColValues = vals;
                        }
                        onGridContextMenu({
                          x: e.clientX,
                          y: e.clientY,
                          zone: 'cell',
                          dataIndex,
                          viewIndex: r,
                          col,
                          rawValue: rawCell,
                          targetRowIndices: targetRows,
                          selectedColValues,
                        });
                      }}
                      onDoubleClick={() => startEdit({ r, c })}
                    >
                      {isEditing ? (
                        <input
                          className="cell-input"
                          autoFocus
                          aria-label={t('results.editCellAria', { col: col.name })}
                          value={editing.value}
                          onChange={(e) => setEditing({ ...editing, value: e.target.value })}
                          onKeyDown={(e) => {
                            e.stopPropagation();
                            if (e.key === 'Enter') commitEdit();
                            if (e.key === 'Escape') {
                              setEditing(null);
                              scrollRef.current?.focus();
                            }
                            if (e.key === 'Tab') {
                              e.preventDefault();
                              commitEdit();
                              moveTo({ r, c: c + 1 }, false);
                            }
                          }}
                          onBlur={commitEdit}
                        />
                      ) : (
                        <>
                          {isArr ? (
                            <span className="chip blue" style={{ fontSize: 10.5, padding: '0 5px' }}>
                              {formatCell(rawCell, col)}
                            </span>
                          ) : (
                            <span>{formatCell(rawCell, col)}</span>
                          )}
                          {drift && <span className="drift-pill">{drift}</span>}
                          {p && <span className="old">{t('results.oldPrefix', { val: formatCell(p.oldValue, col) })}</span>}
                          {rowAction && rowAction.col === col.name && (
                            <button
                              type="button"
                              className={`gcell-action ${rowAction.kind === 'delete' ? 'danger' : ''} ${rowAction.alwaysVisible ? 'always' : ''}`}
                              title={rowAction.title ?? rowAction.label}
                              onMouseDown={(e) => e.stopPropagation()}
                              onDoubleClick={(e) => e.stopPropagation()}
                              onClick={(e) => {
                                e.stopPropagation();
                                rowAction.onTrigger(dataIndex, rs.rows[dataIndex]);
                              }}
                            >
                              {rowAction.label}
                            </button>
                          )}
                        </>
                      )}
                    </div>
                  );
                })}
              </div>
            );
          })}
        </div>
      </div>
    </div>
  );
}
