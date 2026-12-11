import { useState } from 'react';
import { useI18n } from '../i18n';
import { Icon } from './Icon';

export interface MongoNodeEdit {
  docIndex: number;
  docIdEjson: string;
  pathSegments: string[];
  oldValueEjson: string;
  oldMissing: boolean;
  newValueEjson: string;
}

interface MongoBsonTreeProps {
  docsEjson: string[];
  readOnly?: boolean;
  onEditField?: (edit: MongoNodeEdit) => void;
  onCopy?: (text: string, what: string) => void;
}

interface DecodedEjson {
  typeLabel: string;
  badgeCls: string;
  display: string;
  isContainer: boolean;
  children?: { key: string; val: unknown }[];
}

function decodeEjsonNode(val: unknown): DecodedEjson {
  if (val === null) return { typeLabel: 'Null', badgeCls: 'muted', display: 'null', isContainer: false };
  if (typeof val === 'boolean') return { typeLabel: 'Boolean', badgeCls: 'blue', display: String(val), isContainer: false };
  if (typeof val === 'number') {
    return {
      typeLabel: Number.isInteger(val) ? 'Int32' : 'Double',
      badgeCls: 'ok',
      display: String(val),
      isContainer: false,
    };
  }
  if (typeof val === 'string') {
    return { typeLabel: 'String', badgeCls: '', display: JSON.stringify(val), isContainer: false };
  }
  if (Array.isArray(val)) {
    return {
      typeLabel: 'Array',
      badgeCls: 'blue',
      display: `[ ${val.length} items ]`,
      isContainer: true,
      children: val.map((item, idx) => ({ key: String(idx), val: item })),
    };
  }
  if (typeof val === 'object') {
    const obj = val as Record<string, unknown>;
    if (typeof obj.$oid === 'string') {
      return { typeLabel: 'ObjectId', badgeCls: 'blue', display: `"${obj.$oid}"`, isContainer: false };
    }
    if (typeof obj.$numberLong === 'string') {
      return { typeLabel: 'Int64', badgeCls: 'ok', display: obj.$numberLong, isContainer: false };
    }
    if (typeof obj.$numberInt === 'string') {
      return { typeLabel: 'Int32', badgeCls: 'ok', display: obj.$numberInt, isContainer: false };
    }
    if (typeof obj.$numberDecimal === 'string') {
      return { typeLabel: 'Decimal128', badgeCls: 'ok', display: obj.$numberDecimal, isContainer: false };
    }
    if (typeof obj.$numberDouble === 'string') {
      return { typeLabel: 'Double', badgeCls: 'ok', display: obj.$numberDouble, isContainer: false };
    }
    if (obj.$date !== undefined) {
      const inner = obj.$date as unknown;
      let iso = '';
      if (typeof inner === 'object' && inner !== null && '$numberLong' in inner) {
        const ms = Number((inner as { $numberLong: string }).$numberLong);
        iso = Number.isFinite(ms) ? new Date(ms).toISOString() : String((inner as { $numberLong: string }).$numberLong);
      } else {
        iso = String(inner);
      }
      return { typeLabel: 'Date', badgeCls: 'warn', display: iso, isContainer: false };
    }
    if (obj.$timestamp && typeof obj.$timestamp === 'object') {
      const ts = obj.$timestamp as { t?: number; i?: number };
      return { typeLabel: 'Timestamp', badgeCls: 'warn', display: `(${ts.t ?? 0}, ${ts.i ?? 0})`, isContainer: false };
    }
    if (obj.$binary && typeof obj.$binary === 'object') {
      const b = obj.$binary as { subType?: string; base64?: string };
      const isUuid = b.subType === '04' || b.subType === '4';
      return {
        typeLabel: isUuid ? 'UUID' : `BinData(${b.subType ?? '00'})`,
        badgeCls: 'blue',
        display: b.base64 ? `${b.base64.slice(0, 28)}${b.base64.length > 28 ? '…' : ''}` : '""',
        isContainer: false,
      };
    }
    if (obj.$regularExpression && typeof obj.$regularExpression === 'object') {
      const rx = obj.$regularExpression as { pattern?: string; options?: string };
      return { typeLabel: 'Regex', badgeCls: 'warn', display: `/${rx.pattern ?? ''}/${rx.options ?? ''}`, isContainer: false };
    }
    if ('$minKey' in obj) return { typeLabel: 'MinKey', badgeCls: 'muted', display: 'MinKey', isContainer: false };
    if ('$maxKey' in obj) return { typeLabel: 'MaxKey', badgeCls: 'muted', display: 'MaxKey', isContainer: false };
    const keys = Object.keys(obj);
    return {
      typeLabel: 'Object',
      badgeCls: '',
      display: `{ ${keys.length} keys }`,
      isContainer: true,
      children: keys.map((k) => ({ key: k, val: obj[k] })),
    };
  }
  return { typeLabel: 'Unknown', badgeCls: 'muted', display: String(val), isContainer: false };
}

function buildNewEjsonValue(rawInput: string, targetType: string): string {
  const t = rawInput.trim();
  if (targetType === 'Null' || t === 'null') return 'null';
  if (targetType === 'Boolean') return t.toLowerCase() === 'true' ? 'true' : 'false';
  if (targetType === 'Int32') return JSON.stringify({ $numberInt: String(parseInt(t, 10) || 0) });
  if (targetType === 'Int64') return JSON.stringify({ $numberLong: t });
  if (targetType === 'Decimal128') return JSON.stringify({ $numberDecimal: t });
  if (targetType === 'Double') return JSON.stringify({ $numberDouble: t.includes('.') ? t : `${t}.0` });
  if (targetType === 'ObjectId') return JSON.stringify({ $oid: t.replace(/^"|"$/g, '') });
  if (targetType === 'Date') {
    const ms = Date.parse(t.replace(/^"|"$/g, ''));
    return JSON.stringify({ $date: { $numberLong: String(Number.isFinite(ms) ? ms : Date.now()) } });
  }
  // String default
  const unquoted = t.startsWith('"') && t.endsWith('"') && t.length >= 2 ? t.slice(1, -1) : t;
  return JSON.stringify(unquoted);
}

interface TreeNodeRowProps {
  docIndex: number;
  docIdEjson: string;
  fieldKey: string;
  pathSegments: string[];
  value: unknown;
  depth: number;
  readOnly?: boolean;
  onEditField?: (edit: MongoNodeEdit) => void;
}

function TreeNodeRow({ docIndex, docIdEjson, fieldKey, pathSegments, value, depth, readOnly, onEditField }: TreeNodeRowProps) {
  const { t } = useI18n();
  const decoded = decodeEjsonNode(value);
  const [expanded, setExpanded] = useState(depth < 2);
  const [editing, setEditing] = useState(false);
  const [draft, setDraft] = useState('');
  const [targetType, setTargetType] = useState(decoded.typeLabel);

  const canEdit = Boolean(onEditField && !readOnly && docIdEjson && !decoded.isContainer && !(pathSegments.length === 1 && fieldKey === '_id'));

  const startEdit = () => {
    if (!canEdit) return;
    let init = decoded.display;
    if (decoded.typeLabel === 'String' && init.startsWith('"') && init.endsWith('"')) {
      try {
        init = JSON.parse(init) as string;
      } catch {
        init = init.slice(1, -1);
      }
    }
    setDraft(init);
    setTargetType(decoded.typeLabel === 'Null' ? 'String' : decoded.typeLabel);
    setEditing(true);
  };

  const commitEdit = () => {
    setEditing(false);
    if (!onEditField) return;
    onEditField({
      docIndex,
      docIdEjson,
      pathSegments,
      oldValueEjson: JSON.stringify(value),
      oldMissing: false,
      newValueEjson: buildNewEjsonValue(draft, targetType),
    });
  };

  return (
    <div>
      <div
        className="mongo-tree-row"
        style={{ paddingLeft: depth * 16 + 6 }}
        onDoubleClick={() => (decoded.isContainer ? setExpanded((e) => !e) : startEdit())}
      >
        {decoded.isContainer ? (
          <button type="button" className="icon-btn sm" style={{ width: 16, height: 16 }} onClick={() => setExpanded((e) => !e)}>
            <Icon name={expanded ? 'chevronDown' : 'chevronRight'} size={11} />
          </button>
        ) : (
          <span style={{ width: 16, display: 'inline-block' }} />
        )}
        <span className="mono" style={{ fontWeight: 600, color: 'var(--text)' }}>
          {fieldKey}:
        </span>
        <span className={`chip ${decoded.badgeCls}`} style={{ fontSize: 10, padding: '1px 5px' }}>
          {decoded.typeLabel}
        </span>
        {editing ? (
          <span style={{ display: 'inline-flex', gap: 4, alignItems: 'center', flex: 1 }} onDoubleClick={(e) => e.stopPropagation()}>
            <select className="select" style={{ fontSize: 11, padding: '1px 4px', height: 22 }} value={targetType} onChange={(e) => setTargetType(e.target.value)}>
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
              style={{ height: 22, fontSize: 11.5, padding: '1px 6px', flex: 1, minWidth: 100 }}
              value={draft}
              onChange={(e) => setDraft(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === 'Enter') commitEdit();
                if (e.key === 'Escape') setEditing(false);
              }}
            />
            <button type="button" className="btn sm primary" onClick={commitEdit}>
              {t('mongo.generateSet')}
            </button>
            <button type="button" className="btn sm ghost" onClick={() => setEditing(false)}>
              {t('mongo.cancel')}
            </button>
          </span>
        ) : (
          <>
            <span className="mono" style={{ color: decoded.typeLabel === 'Null' ? 'var(--dim)' : 'var(--muted)', fontStyle: decoded.typeLabel === 'Null' ? 'italic' : undefined, overflow: 'hidden', textOverflow: 'ellipsis' }}>
              {decoded.display}
            </span>
            {canEdit && (
              <button
                type="button"
                className="icon-btn sm mongo-tree-edit-btn"
                title={t('mongo.editFieldTitle')}
                onClick={startEdit}
              >
                <Icon name="pencil" size={11} />
              </button>
            )}
          </>
        )}
      </div>
      {decoded.isContainer && expanded && decoded.children && (
        <div>
          {decoded.children.map((ch) => (
            <TreeNodeRow
              key={ch.key}
              docIndex={docIndex}
              docIdEjson={docIdEjson}
              fieldKey={ch.key}
              pathSegments={[...pathSegments, ch.key]}
              value={ch.val}
              depth={depth + 1}
              readOnly={readOnly}
              onEditField={onEditField}
            />
          ))}
        </div>
      )}
    </div>
  );
}

export function MongoBsonTree({ docsEjson, readOnly, onEditField, onCopy }: MongoBsonTreeProps) {
  const { t, locale } = useI18n();
  const [expandedDocs, setExpandedDocs] = useState<Record<number, boolean>>({ 0: true, 1: true, 2: true });

  if (!docsEjson.length) {
    return <div className="empty-state">{t('mongo.noBsonDocs')}</div>;
  }

  return (
    <div className="mongo-bson-tree" style={{ flex: 1, overflow: 'auto', padding: 8 }}>
      {docsEjson.map((raw, idx) => {
        let parsed: Record<string, unknown> = {};
        try {
          parsed = JSON.parse(raw) as Record<string, unknown>;
        } catch {
          return (
            <pre key={idx} className="mono" style={{ fontSize: 11.5, margin: '4px 0' }}>
              {raw}
            </pre>
          );
        }
        const isOpen = expandedDocs[idx] ?? idx < 3;
        const idEjson = '_id' in parsed ? JSON.stringify(parsed._id) : '';
        const idLabel = '_id' in parsed ? decodeEjsonNode(parsed._id).display : `#${idx}`;
        const keys = Object.keys(parsed);

        return (
          <div key={idx} className="card" style={{ marginBottom: 8, padding: 6 }}>
            <div style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
              <button
                type="button"
                className="icon-btn sm"
                onClick={() => setExpandedDocs((prev) => ({ ...prev, [idx]: !isOpen }))}
              >
                <Icon name={isOpen ? 'chevronDown' : 'chevronRight'} size={12} />
              </button>
              <span className="mono" style={{ fontSize: 12, fontWeight: 600 }}>
                doc[{idx}]
              </span>
              <span className="chip blue mono" style={{ fontSize: 10.5 }}>
                _id: {idLabel}
              </span>
              <span className="muted" style={{ fontSize: 11 }}>
                {t('mongo.fieldCount', { count: keys.length.toLocaleString(locale) })}
              </span>
              {onCopy && (
                <button
                  type="button"
                  className="btn sm ghost"
                  style={{ marginLeft: 'auto' }}
                  onClick={() => onCopy(raw, t('mongo.copiedCanonicalEjson'))}
                >
                  {t('mongo.copyEjson')}
                </button>
              )}
            </div>
            {isOpen && (
              <div style={{ marginTop: 4 }}>
                {keys.map((k) => (
                  <TreeNodeRow
                    key={k}
                    docIndex={idx}
                    docIdEjson={idEjson}
                    fieldKey={k}
                    pathSegments={[k]}
                    value={parsed[k]}
                    depth={0}
                    readOnly={readOnly}
                    onEditField={onEditField}
                  />
                ))}
              </div>
            )}
          </div>
        );
      })}
    </div>
  );
}
