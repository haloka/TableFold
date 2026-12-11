import { useEffect, useMemo, useState } from 'react';
import { Icon } from './Icon';
import type { Dialect } from '../api/client';
import { getCellDrift, getCellStorageClass, isCellEnvelope, isMySQLFamily, unwrapCell } from '../lib/cell';
import { useI18n } from '../i18n';
import type { CellEnvelope, ResultColumn } from '../types';

interface CellInspectorProps {
  column: ResultColumn;
  value: unknown;
  dialect?: Dialect;
  canLoadFull?: boolean;
  onLoadFull?: () => Promise<CellEnvelope>;
  canStageFix?: boolean;
  onStageFix?: (newVal: unknown) => void;
  onCopy: (text: string, what: string) => void;
  onClose: () => void;
}

type ViewMode = 'text' | 'hex' | 'geometry' | 'vector' | 'id';

interface ParsedGeom {
  srid?: number;
  kind: string;
  points: [number, number][];
  lines: [number, number][][];
  polygons: [number, number][][][];
}

function stripEWKT(raw: string): { srid?: number; wkt: string } {
  const m = raw.trim().match(/^SRID=(\d+)\s*;(.*)$/is);
  if (m) return { srid: Number(m[1]), wkt: m[2].trim() };
  return { wkt: raw.trim() };
}

function parseTuplePoints(seg: string): [number, number][] {
  const out: [number, number][] = [];
  for (const part of seg.split(',')) {
    const nums = part
      .trim()
      .split(/\s+/)
      .map((s) => Number(s));
    if (nums.length >= 2 && Number.isFinite(nums[0]) && Number.isFinite(nums[1])) {
      out.push([nums[0], nums[1]]);
    }
  }
  return out;
}

function extractParenGroups(inner: string): string[] {
  const groups: string[] = [];
  let depth = 0;
  let start = -1;
  for (let i = 0; i < inner.length; i++) {
    const ch = inner[i];
    if (ch === '(') {
      if (depth === 0) start = i + 1;
      depth++;
    } else if (ch === ')') {
      depth--;
      if (depth === 0 && start >= 0) {
        groups.push(inner.slice(start, i));
        start = -1;
      }
    }
  }
  return groups;
}

function parseGeometry(val: unknown, metaSrid?: number): ParsedGeom | null {
  if (typeof val !== 'string') return null;
  const trimmed = val.trim();
  if (!trimmed) return null;

  // Try GeoJSON first
  if (trimmed.startsWith('{')) {
    try {
      const obj = JSON.parse(trimmed) as { type?: string; coordinates?: unknown };
      if (obj && typeof obj.type === 'string' && obj.coordinates) {
        const res: ParsedGeom = { srid: metaSrid, kind: obj.type, points: [], lines: [], polygons: [] };
        const t = obj.type.toLowerCase();
        if (t === 'point' && Array.isArray(obj.coordinates) && obj.coordinates.length >= 2) {
          res.points.push([Number(obj.coordinates[0]), Number(obj.coordinates[1])]);
          return res;
        }
        if (t === 'linestring' && Array.isArray(obj.coordinates)) {
          res.lines.push((obj.coordinates as number[][]).map((c) => [Number(c[0]), Number(c[1])]));
          return res;
        }
        if (t === 'polygon' && Array.isArray(obj.coordinates)) {
          res.polygons.push((obj.coordinates as number[][][]).map((ring) => ring.map((c) => [Number(c[0]), Number(c[1])])));
          return res;
        }
      }
    } catch {
      // fall through to WKT
    }
  }

  const { srid, wkt } = stripEWKT(trimmed);
  const m = wkt.match(/^(POINT|LINESTRING|POLYGON|MULTIPOINT|MULTILINESTRING|MULTIPOLYGON)\s*(?:Z|M|ZM)?\s*\(([\s\S]+)\)$/i);
  if (!m) return null;
  const kind = m[1].toUpperCase();
  const body = m[2].trim();
  const out: ParsedGeom = { srid: srid ?? metaSrid, kind, points: [], lines: [], polygons: [] };

  if (kind === 'POINT') {
    const pts = parseTuplePoints(body);
    if (pts.length > 0) out.points.push(pts[0]);
  } else if (kind === 'LINESTRING') {
    out.lines.push(parseTuplePoints(body));
  } else if (kind === 'MULTIPOINT') {
    for (const seg of extractParenGroups(body)) out.points.push(...parseTuplePoints(seg));
    if (out.points.length === 0) out.points.push(...parseTuplePoints(body));
  } else if (kind === 'POLYGON') {
    const rings = extractParenGroups(body).map(parseTuplePoints).filter((r) => r.length > 0);
    if (rings.length > 0) out.polygons.push(rings);
  } else if (kind === 'MULTILINESTRING') {
    for (const seg of extractParenGroups(body)) {
      const pts = parseTuplePoints(seg);
      if (pts.length > 0) out.lines.push(pts);
    }
  } else if (kind === 'MULTIPOLYGON') {
    for (const poly of extractParenGroups(body)) {
      const rings = extractParenGroups(poly).map(parseTuplePoints).filter((r) => r.length > 0);
      if (rings.length > 0) out.polygons.push(rings);
    }
  }

  if (out.points.length + out.lines.length + out.polygons.length === 0) return null;
  return out;
}

function parseVector(val: unknown): number[] | null {
  if (Array.isArray(val) && val.length >= 2 && val.every((x) => typeof x === 'number' && Number.isFinite(x))) {
    return val as number[];
  }
  if (typeof val !== 'string') return null;
  const t = val.trim();
  if ((t.startsWith('[') && t.endsWith(']')) || (t.startsWith('{') && t.endsWith('}'))) {
    const inner = t.slice(1, -1).trim();
    if (!inner) return null;
    const parts = inner.split(',').map((s) => Number(s.trim()));
    if (parts.length >= 2 && parts.every((n) => Number.isFinite(n))) {
      return parts;
    }
  }
  return null;
}

function decodeBytesForHex(val: unknown, isBinaryHint: boolean): Uint8Array {
  if (val === null || val === undefined) return new Uint8Array(0);
  if (val instanceof Uint8Array) return val;
  const s = String(val);
  const t = s.trim();
  if (t.startsWith('0x') || t.startsWith('0X')) {
    const hex = t.slice(2);
    if (/^[0-9a-fA-F]+$/.test(hex) && hex.length % 2 === 0) {
      const out = new Uint8Array(hex.length / 2);
      for (let i = 0; i < out.length; i++) out[i] = parseInt(hex.slice(i * 2, i * 2 + 2), 16);
      return out;
    }
  }
  if (isBinaryHint) {
    if (/^[0-9a-fA-F]+$/.test(t) && t.length >= 2 && t.length % 2 === 0) {
      const out = new Uint8Array(t.length / 2);
      for (let i = 0; i < out.length; i++) out[i] = parseInt(t.slice(i * 2, i * 2 + 2), 16);
      return out;
    }
    if (/^[A-Za-z0-9+/=]+$/.test(t) && t.length % 4 === 0) {
      try {
        const bin = atob(t);
        const out = new Uint8Array(bin.length);
        for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
        return out;
      } catch {
        // fall through to UTF-8
      }
    }
  }
  return new TextEncoder().encode(s);
}

function decodeIdTimestamp(val: string, locale: string): { kind: 'ObjectId' | 'UUIDv7'; isoUtc: string; localStr: string; hex: string } | null {
  const t = val.trim();
  if (/^[0-9a-fA-F]{24}$/.test(t)) {
    const sec = parseInt(t.slice(0, 8), 16);
    const d = new Date(sec * 1000);
    if (!Number.isNaN(d.getTime())) {
      return { kind: 'ObjectId', isoUtc: d.toISOString(), localStr: d.toLocaleString(locale), hex: t };
    }
  }
  const uuidM = t.match(/^([0-9a-fA-F]{8})-([0-9a-fA-F]{4})-7([0-9a-fA-F]{3})-([89abAB][0-9a-fA-F]{3})-([0-9a-fA-F]{12})$/);
  if (uuidM) {
    const msHex = uuidM[1] + uuidM[2];
    const ms = parseInt(msHex, 16);
    const d = new Date(ms);
    if (!Number.isNaN(d.getTime())) {
      return { kind: 'UUIDv7', isoUtc: d.toISOString(), localStr: d.toLocaleString(locale), hex: t };
    }
  }
  return null;
}

function buildSqlJsonExpr(colName: string, jsonPath: string, dialect: Dialect = 'mysql'): string {
  if (dialect === 'postgres') {
    const segs = jsonPath
      .replace(/^\$\.?/, '')
      .replace(/\[(\d+)\]/g, '.$1')
      .split('.')
      .filter(Boolean);
    return `"${colName}" #>> '{${segs.join(',')}}'`;
  }
  if (isMySQLFamily(dialect)) {
    return `JSON_UNQUOTE(JSON_EXTRACT(\`${colName}\`, '${jsonPath}'))`;
  }
  return `json_extract("${colName}", '${jsonPath}')`;
}

function JsonTreeNode({
  label,
  value,
  path,
  depth,
  onPickPath,
}: {
  label: string;
  value: unknown;
  path: string;
  depth: number;
  onPickPath: (p: string) => void;
}) {
  const { t } = useI18n();
  const [open, setOpen] = useState(depth < 2);
  const isObj = typeof value === 'object' && value !== null;
  const entries: [string, unknown, string][] = isObj
    ? Array.isArray(value)
      ? value.map((v, i): [string, unknown, string] => [`[${i}]`, v, `${path}[${i}]`])
      : Object.entries(value as Record<string, unknown>).map(([k, v]): [string, unknown, string] => [k, v, `${path}.${k}`])
    : [];

  return (
    <div style={{ paddingLeft: depth > 0 ? 14 : 0, fontSize: 12, lineHeight: 1.55 }} className="mono">
      <div
        onClick={() => {
          onPickPath(path);
          if (isObj) setOpen((o) => !o);
        }}
        style={{ cursor: 'pointer', display: 'flex', alignItems: 'center', gap: 5 }}
      >
        {isObj ? <span className="muted">{open ? '▾' : '▸'}</span> : <span className="muted">•</span>}
        <span style={{ color: 'var(--syn-ident)' }}>{label}</span>
        <span className="muted">:</span>
        {isObj ? (
          <span className="muted" style={{ fontSize: 11 }}>
            {Array.isArray(value) ? `Array(${value.length})` : `Object(${entries.length})`}
          </span>
        ) : (
          <span style={{ color: typeof value === 'number' ? 'var(--syn-number)' : 'var(--syn-string)' }}>
            {value === null ? 'null' : JSON.stringify(value)}
          </span>
        )}
      </div>
      {isObj && open && (
        <div>
          {entries.slice(0, 120).map(([k, v, childPath]) => (
            <JsonTreeNode key={childPath} label={k} value={v} path={childPath} depth={depth + 1} onPickPath={onPickPath} />
          ))}
          {entries.length > 120 && <div className="muted" style={{ paddingLeft: 14 }}>{t('results.ciTreeTruncated', { count: entries.length - 120 })}</div>}
        </div>
      )}
    </div>
  );
}

export function CellInspector({
  column,
  value,
  dialect = 'mysql',
  canLoadFull,
  onLoadFull,
  canStageFix,
  onStageFix,
  onCopy,
  onClose,
}: CellInspectorProps) {
  const { locale, t } = useI18n();
  const [loadedEnv, setLoadedEnv] = useState<CellEnvelope | null>(null);
  const [loadingFull, setLoadingFull] = useState(false);
  const [loadErr, setLoadErr] = useState<string | null>(null);

  useEffect(() => {
    setLoadedEnv(null);
    setLoadErr(null);
  }, [column.name, value]);

  const activeVal = loadedEnv ?? value;
  const env = isCellEnvelope(activeVal) ? activeVal : undefined;
  const unwrapped = unwrapCell(activeVal);
  const drift = getCellDrift(activeVal);
  const storageClass = getCellStorageClass(activeVal);
  const isTruncated = Boolean(env?.m?.truncated);
  const byteLen = typeof env?.m?.len === 'number' ? env.m.len : undefined;
  const metaSrid = typeof env?.m?.srid === 'number' ? env.m.srid : undefined;

  const rawText = unwrapped === null || unwrapped === undefined ? 'NULL' : typeof unwrapped === 'string' ? unwrapped : JSON.stringify(unwrapped, null, 2);

  const parsedJson = useMemo(() => {
    if (typeof unwrapped === 'object' && unwrapped !== null && !Array.isArray(unwrapped)) return unwrapped;
    if (typeof unwrapped !== 'string') return null;
    const t = unwrapped.trim();
    if (!(t.startsWith('{') || t.startsWith('['))) return null;
    try {
      return JSON.parse(t) as unknown;
    } catch {
      return null;
    }
  }, [unwrapped]);

  const geom = useMemo(() => parseGeometry(unwrapped, metaSrid), [unwrapped, metaSrid]);
  const vec = useMemo(() => parseVector(unwrapped), [unwrapped]);
  const idInfo = useMemo(() => (typeof unwrapped === 'string' ? decodeIdTimestamp(unwrapped, locale) : null), [unwrapped, locale]);

  const defaultMode: ViewMode = useMemo(() => {
    if (geom || env?.k === 'geometry' || column.kind === 'geometry') return 'geometry';
    if (env?.k === 'bytes' || column.kind === 'binary' || column.kind === 'bits') return 'hex';
    if (vec || column.kind === 'vector') return 'vector';
    if (idInfo) return 'id';
    return 'text';
  }, [geom, env?.k, column.kind, vec, idInfo]);

  const [mode, setMode] = useState<ViewMode>(defaultMode);
  useEffect(() => {
    setMode(defaultMode);
  }, [defaultMode]);

  const [jsonView, setJsonView] = useState<'tree' | 'pretty' | 'raw'>('tree');
  const [selectedJsonPath, setSelectedJsonPath] = useState('$');
  const [writebackMode, setWritebackMode] = useState<'preserve' | 'fix'>('preserve');

  const formattedJson = useMemo(() => (parsedJson !== null ? JSON.stringify(parsedJson, null, 2) : null), [parsedJson]);
  const display = jsonView === 'pretty' && formattedJson ? formattedJson : rawText;

  const hexLines = useMemo(() => {
    if (mode !== 'hex') return [];
    const bytes = decodeBytesForHex(unwrapped, env?.k === 'bytes' || column.kind === 'binary');
    const slice = bytes.subarray(0, 4096);
    const rows: string[] = [];
    for (let off = 0; off < slice.length; off += 16) {
      const chunk = slice.subarray(off, off + 16);
      const hexCols = Array.from(chunk, (b) => b.toString(16).padStart(2, '0')).join(' ').padEnd(47, ' ');
      const ascii = Array.from(chunk, (b) => (b >= 32 && b <= 126 ? String.fromCharCode(b) : '.')).join('');
      rows.push(`${off.toString(16).padStart(8, '0')}  ${hexCols}  |${ascii}|`);
    }
    if (bytes.length > 4096) rows.push(t('results.ciHexTruncated', { total: bytes.length.toLocaleString(locale) }));
    return rows;
  }, [mode, unwrapped, env?.k, column.kind, locale, t]);

  const geomSvg = useMemo(() => {
    if (!geom) return null;
    const allPts: [number, number][] = [
      ...geom.points,
      ...geom.lines.flat(),
      ...geom.polygons.flat(2),
    ];
    if (allPts.length === 0) return null;
    let minX = Infinity,
      maxX = -Infinity,
      minY = Infinity,
      maxY = -Infinity;
    for (const [x, y] of allPts) {
      if (x < minX) minX = x;
      if (x > maxX) maxX = x;
      if (y < minY) minY = y;
      if (y > maxY) maxY = y;
    }
    const spanX = maxX - minX || 1;
    const spanY = maxY - minY || 1;
    const W = 280;
    const H = 170;
    const pad = 18;
    const project = ([x, y]: [number, number]): [number, number] => [
      pad + ((x - minX) / spanX) * (W - pad * 2),
      H - pad - ((y - minY) / spanY) * (H - pad * 2),
    ];
    return { W, H, minX, maxX, minY, maxY, project };
  }, [geom]);

  const vecStats = useMemo(() => {
    if (!vec) return null;
    let min = Infinity,
      max = -Infinity,
      sq = 0;
    for (const n of vec) {
      if (n < min) min = n;
      if (n > max) max = n;
      sq += n * n;
    }
    const span = max - min || 1;
    const sample = vec.length <= 140 ? vec : Array.from({ length: 140 }, (_, i) => vec[Math.floor((i * vec.length) / 140)]);
    const W = 280;
    const H = 96;
    const pts = sample
      .map((v, i) => {
        const x = (i / Math.max(1, sample.length - 1)) * (W - 8) + 4;
        const y = H - 8 - ((v - min) / span) * (H - 16);
        return `${x.toFixed(1)},${y.toFixed(1)}`;
      })
      .join(' ');
    return { dim: vec.length, min, max, norm: Math.sqrt(sq), W, H, pts };
  }, [vec]);

  const suggestedLiteral = useMemo(() => {
    if (!drift) return null;
    const escaped = `'${rawText.replace(/'/g, "''")}'`;
    if (writebackMode === 'preserve') {
      return `${escaped}  -- ${t('results.ciCommentPreserve', { cls: storageClass ?? 'TEXT' })}`;
    }
    const targetAff = column.affinity === 'REAL' ? 'REAL' : 'INTEGER';
    return `CAST(${escaped} AS ${targetAff})  -- ${t('results.ciCommentFix', { affinity: column.affinity ?? targetAff })}`;
  }, [drift, rawText, writebackMode, storageClass, column.affinity, t]);

  const handleLoadFull = async () => {
    if (!onLoadFull) return;
    setLoadingFull(true);
    setLoadErr(null);
    try {
      const full = await onLoadFull();
      setLoadedEnv(full);
    } catch (e) {
      setLoadErr(e instanceof Error ? e.message : String(e));
    } finally {
      setLoadingFull(false);
    }
  };

  const applyStageFix = () => {
    if (!onStageFix || isTruncated) return;
    const aff = (column.affinity ?? '').toUpperCase();
    if (aff === 'INTEGER' && /^-?\d+$/.test(rawText.trim())) {
      onStageFix(Number(rawText.trim()));
      return;
    }
    if ((aff === 'REAL' || aff === 'NUMERIC') && rawText.trim() !== '' && Number.isFinite(Number(rawText.trim()))) {
      onStageFix(Number(rawText.trim()));
      return;
    }
    onStageFix(rawText);
  };

  return (
    <aside className="cell-inspector" aria-label={t('results.ciAria')}>
      <div className="inspector-head">
        <div style={{ minWidth: 0 }}>
          <div className="mono" style={{ fontWeight: 600, display: 'flex', alignItems: 'center', gap: 6, flexWrap: 'wrap' }}>
            {column.name}
            {env?.k && <span className="tag">{env.k}</span>}
            {isTruncated && <span className="tag warn">{t('results.ciTruncated')}</span>}
            {drift && <span className="drift-pill">{drift}</span>}
          </div>
          <div className="muted" style={{ fontSize: 11.5 }}>
            {column.type || '(untyped)'}
            {column.affinity ? t('results.ciAffinity', { affinity: column.affinity }) : ''}
            {storageClass ? t('results.ciStorageClass', { cls: storageClass }) : ''}
            {byteLen !== undefined ? ` · ${byteLen.toLocaleString(locale)} B` : t('results.ciLengthChars', { count: rawText.length.toLocaleString(locale) })}
            {metaSrid !== undefined ? ` · SRID=${metaSrid}` : ''}
          </div>
        </div>
        <div style={{ display: 'flex', gap: 4, flexWrap: 'wrap' }}>
          {canLoadFull && onLoadFull && (isTruncated || env?.k === 'bytes' || rawText.length > 512) && (
            <button className="btn sm primary" disabled={loadingFull} onClick={() => void handleLoadFull()}>
              {loadingFull ? t('results.ciLoadingFull') : t('results.ciLoadFullBtn')}
            </button>
          )}
          <button className="btn sm" onClick={() => onCopy(display, t('results.ciCopiedCol', { col: column.name }))}>
            <Icon name="copy" size={12} />
            {t('results.ciCopyBtn')}
          </button>
          <button className="icon-btn sm" onClick={onClose} aria-label={t('results.ciCloseAria')}>
            <Icon name="x" size={14} />
          </button>
        </div>
      </div>

      <div className="subtabs" style={{ padding: '4px 10px', borderBottom: '1px solid var(--border)' }}>
        {(
          [
            { id: 'text', label: parsedJson !== null ? t('results.ciTabJsonText') : t('results.ciTabText') },
            { id: 'hex', label: t('results.ciTabHex') },
            ...(geom ? [{ id: 'geometry' as const, label: t('results.ciTabGeometry') }] : []),
            ...(vec ? [{ id: 'vector' as const, label: t('results.ciTabVector', { dim: vec.length }) }] : []),
            ...(idInfo ? [{ id: 'id' as const, label: idInfo.kind }] : []),
          ] as const
        ).map((tab) => (
          <button key={tab.id} className={`subtab ${mode === tab.id ? 'active' : ''}`} onClick={() => setMode(tab.id)}>
            {tab.label}
          </button>
        ))}
      </div>

      {loadErr && (
        <div className="notice error" style={{ margin: '6px 10px 0' }}>
          <Icon name="error" size={13} />
          {loadErr}
        </div>
      )}

      {drift && (
        <div className="inspector-drift-box">
          <div style={{ display: 'flex', alignItems: 'center', gap: 6, fontSize: 12, fontWeight: 600 }}>
            <Icon name="warning" size={13} style={{ color: 'var(--warn)' }} />
            <span>{t('results.ciDriftAlertTitle', { drift })}</span>
          </div>
          <div className="muted" style={{ fontSize: 11.5, marginTop: 4 }}>
            {t('results.ciDriftAlertDesc', { affinity: column.affinity ?? '', storageClass: storageClass ?? '' })}
          </div>
          <div style={{ display: 'flex', gap: 6, marginTop: 6, alignItems: 'center', flexWrap: 'wrap' }}>
            <button
              className={`btn sm ${writebackMode === 'preserve' ? 'primary' : ''}`}
              onClick={() => setWritebackMode('preserve')}
            >
              {t('results.ciWritebackPreserve', { cls: storageClass ?? '' })}
            </button>
            <button
              className={`btn sm ${writebackMode === 'fix' ? 'primary' : ''}`}
              onClick={() => setWritebackMode('fix')}
            >
              {t('results.ciWritebackFix', { affinity: column.affinity ?? '' })}
            </button>
            {suggestedLiteral && (
              <button className="btn sm" onClick={() => onCopy(suggestedLiteral.split('  --')[0], t('results.ciCopiedLiteralToast'))}>
                {t('results.ciCopyLiteralBtn')}
              </button>
            )}
            {canStageFix && onStageFix && (
              <button
                className="btn sm primary"
                disabled={isTruncated}
                title={isTruncated ? t('results.ciStageFixTruncatedTitle') : undefined}
                onClick={applyStageFix}
              >
                {t('results.ciStageFixBtn')}
              </button>
            )}
          </div>
          {suggestedLiteral && (
            <pre className="mono muted" style={{ fontSize: 11, margin: '6px 0 0', whiteSpace: 'pre-wrap' }}>
              {suggestedLiteral}
            </pre>
          )}
        </div>
      )}

      {mode === 'text' && (
        <div style={{ display: 'flex', flexDirection: 'column', flex: 1, minHeight: 0 }}>
          {parsedJson !== null && (
            <div style={{ display: 'flex', alignItems: 'center', gap: 6, padding: '6px 10px', borderBottom: '1px solid var(--border)', flexWrap: 'wrap' }}>
              <button className={`btn sm ${jsonView === 'tree' ? 'primary' : ''}`} onClick={() => setJsonView('tree')}>
                {t('results.ciViewTree')}
              </button>
              <button className={`btn sm ${jsonView === 'pretty' ? 'primary' : ''}`} onClick={() => setJsonView('pretty')}>
                {t('results.ciViewPretty')}
              </button>
              <button className={`btn sm ${jsonView === 'raw' ? 'primary' : ''}`} onClick={() => setJsonView('raw')}>
                {t('results.ciViewRaw')}
              </button>
              <span className="mono muted" style={{ fontSize: 11, marginLeft: 'auto' }}>
                {selectedJsonPath}
              </span>
              <button className="btn sm" onClick={() => onCopy(selectedJsonPath, t('results.ciCopiedJsonPath'))}>
                JSONPath
              </button>
              <button
                className="btn sm"
                onClick={() => onCopy(buildSqlJsonExpr(column.name, selectedJsonPath, dialect), t('results.ciCopiedSqlExpr'))}
              >
                {t('results.ciSqlExprBtn')}
              </button>
            </div>
          )}
          {parsedJson !== null && jsonView === 'tree' ? (
            <div className="inspector-body" style={{ overflowY: 'auto' }}>
              <JsonTreeNode label="$" value={parsedJson} path="$" depth={0} onPickPath={setSelectedJsonPath} />
            </div>
          ) : (
            <pre className="inspector-body mono">{display}</pre>
          )}
        </div>
      )}

      {mode === 'hex' && (
        <pre className="inspector-body mono" style={{ fontSize: 11.5, lineHeight: 1.5 }}>
          {hexLines.join('\n') || t('results.ciHexEmpty')}
        </pre>
      )}

      {mode === 'geometry' && geom && geomSvg && (
        <div className="inspector-body" style={{ display: 'flex', flexDirection: 'column', gap: 8 }}>
          <div style={{ display: 'flex', gap: 6, alignItems: 'center', flexWrap: 'wrap', fontSize: 12 }}>
            <span className="tag ok">{geom.kind}</span>
            {geom.srid !== undefined && <span className="tag">SRID {geom.srid}</span>}
            <span className="muted mono" style={{ fontSize: 11 }}>
              X:[{geomSvg.minX.toFixed(4)}, {geomSvg.maxX.toFixed(4)}] · Y:[{geomSvg.minY.toFixed(4)}, {geomSvg.maxY.toFixed(4)}]
            </span>
          </div>
          <svg
            width={geomSvg.W}
            height={geomSvg.H}
            viewBox={`0 0 ${geomSvg.W} ${geomSvg.H}`}
            style={{ background: 'var(--bg-elev)', border: '1px solid var(--border)', borderRadius: 6 }}
          >
            {geom.polygons.map((poly, pi) =>
              poly.map((ring, ri) => (
                <polygon
                  key={`p-${pi}-${ri}`}
                  points={ring.map((pt) => geomSvg.project(pt).join(',')).join(' ')}
                  fill="rgba(59, 130, 246, 0.22)"
                  stroke="var(--accent)"
                  strokeWidth={1.6}
                />
              ))
            )}
            {geom.lines.map((line, li) => (
              <polyline
                key={`l-${li}`}
                points={line.map((pt) => geomSvg.project(pt).join(',')).join(' ')}
                fill="none"
                stroke="var(--accent)"
                strokeWidth={2}
              />
            ))}
            {geom.points.map((pt, i) => {
              const [cx, cy] = geomSvg.project(pt);
              return <circle key={`pt-${i}`} cx={cx} cy={cy} r={4} fill="var(--accent)" stroke="#fff" strokeWidth={1.2} />;
            })}
          </svg>
          <pre className="pending-sql mono" style={{ maxHeight: 160 }}>
            {rawText}
          </pre>
        </div>
      )}

      {mode === 'vector' && vecStats && vec && (
        <div className="inspector-body" style={{ display: 'flex', flexDirection: 'column', gap: 8 }}>
          <div className="kpi-grid">
            <div className="kpi">
              <div className="kpi-label">{t('results.ciVecDim')}</div>
              <div className="kpi-value">{vecStats.dim}</div>
            </div>
            <div className="kpi">
              <div className="kpi-label">{t('results.ciVecMinMax')}</div>
              <div className="kpi-value mono" style={{ fontSize: 12 }}>
                {vecStats.min.toFixed(4)} / {vecStats.max.toFixed(4)}
              </div>
            </div>
            <div className="kpi">
              <div className="kpi-label">{t('results.ciVecNorm')}</div>
              <div className="kpi-value mono" style={{ fontSize: 12 }}>
                {vecStats.norm.toFixed(4)}
              </div>
            </div>
          </div>
          <svg
            width={vecStats.W}
            height={vecStats.H}
            viewBox={`0 0 ${vecStats.W} ${vecStats.H}`}
            style={{ background: 'var(--bg-elev)', border: '1px solid var(--border)', borderRadius: 6 }}
          >
            <polyline points={vecStats.pts} fill="none" stroke="var(--accent)" strokeWidth={1.6} />
          </svg>
          <pre className="pending-sql mono" style={{ maxHeight: 140 }}>
            {JSON.stringify(vec.slice(0, 64))}
            {vec.length > 64 ? ` ... (${t('results.ciVecDimsSuffix', { dim: vec.length })})` : ''}
          </pre>
        </div>
      )}

      {mode === 'id' && idInfo && (
        <div className="inspector-body" style={{ display: 'flex', flexDirection: 'column', gap: 8 }}>
          <div className="panel-soft" style={{ padding: 10 }}>
            <div style={{ display: 'flex', alignItems: 'center', gap: 6, marginBottom: 6 }}>
              <span className="tag ok">{idInfo.kind}</span>
              <span className="mono" style={{ fontWeight: 600 }}>{t('results.ciIdDecodedTitle')}</span>
            </div>
            <div className="mono" style={{ fontSize: 12 }}>
              <div>UTC ISO: {idInfo.isoUtc}</div>
              <div>{t('results.ciIdLocalTime', { time: idInfo.localStr })}</div>
              <div className="muted" style={{ marginTop: 4 }}>{t('results.ciIdRawValue', { hex: idInfo.hex })}</div>
            </div>
          </div>
        </div>
      )}
    </aside>
  );
}
