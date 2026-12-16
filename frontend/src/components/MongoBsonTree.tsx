import { useState } from 'react';
import { useI18n } from '../i18n';
import { tryEncodeMongoValueToEjson } from '../lib/mongoHelpers';
import { Icon } from './Icon';

export interface MongoNodeEdit {
  op?: 'set' | 'addField' | 'unset' | 'push';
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

interface TreeNodeRowProps {
  docIndex: number;
  docIdEjson: string;
  fieldKey: string;
  pathSegments: string[];
  value: unknown;
  depth: number;
  parentIsArray?: boolean;
  readOnly?: boolean;
  onEditField?: (edit: MongoNodeEdit) => void;
  onCopy?: (text: string, what: string) => void;
}

function TreeNodeRow({ docIndex, docIdEjson, fieldKey, pathSegments, value, depth, parentIsArray, readOnly, onEditField, onCopy }: TreeNodeRowProps) {
  const { t } = useI18n();
  const decoded = decodeEjsonNode(value);
  const [expanded, setExpanded] = useState(depth < 2);
  const [editing, setEditing] = useState(false);
  const [addingChild, setAddingChild] = useState<'addField' | 'push' | null>(null);
  const [childKey, setChildKey] = useState('');
  const [childType, setChildType] = useState('String');
  const [childDraft, setChildDraft] = useState('');
  const [draft, setDraft] = useState('');
  const [targetType, setTargetType] = useState(decoded.typeLabel);
  const [inputErr, setInputErr] = useState<string | null>(null);

  const isRootId = pathSegments.length === 1 && fieldKey === '_id';
  const canMutate = Boolean(onEditField && !readOnly && docIdEjson && !isRootId);
  const canEdit = canMutate && !decoded.isContainer;

  const startEdit = () => {
    if (!canEdit) return;
    let init = decoded.display;
    if (decoded.typeLabel === 'Null') {
      init = '';
    } else if (decoded.typeLabel === 'String' && init.startsWith('"') && init.endsWith('"')) {
      try {
        init = JSON.parse(init) as string;
      } catch {
        init = init.slice(1, -1);
      }
    }
    setDraft(init);
    setTargetType(decoded.typeLabel);
    setInputErr(null);
    setAddingChild(null);
    setEditing(true);
  };

  const commitEdit = () => {
    if (!onEditField) return;
    const enc = tryEncodeMongoValueToEjson(draft, targetType);
    if (!enc.ok) {
      setInputErr(t('mongo.invalidFieldValueErr', { type: targetType, err: enc.reason }));
      return;
    }
    setInputErr(null);
    setEditing(false);
    onEditField({
      op: 'set',
      docIndex,
      docIdEjson,
      pathSegments,
      oldValueEjson: JSON.stringify(value),
      oldMissing: false,
      newValueEjson: enc.ejson,
    });
  };

  const triggerUnset = () => {
    if (!canMutate || parentIsArray || !onEditField) return;
    onEditField({
      op: 'unset',
      docIndex,
      docIdEjson,
      pathSegments,
      oldValueEjson: JSON.stringify(value),
      oldMissing: false,
      newValueEjson: 'null',
    });
  };

  const startAddChild = (mode: 'addField' | 'push') => {
    if (!canMutate) return;
    setEditing(false);
    setExpanded(true);
    setChildKey('');
    setChildDraft('');
    setChildType('String');
    setInputErr(null);
    setAddingChild(mode);
  };

  const commitAddChild = () => {
    if (!onEditField || !addingChild) return;
    if (addingChild === 'addField' && !childKey.trim()) return;
    const enc = tryEncodeMongoValueToEjson(childDraft, childType);
    if (!enc.ok) {
      setInputErr(t('mongo.invalidFieldValueErr', { type: childType, err: enc.reason }));
      return;
    }
    const segs = addingChild === 'addField' ? [...pathSegments, childKey.trim()] : pathSegments;
    const mode = addingChild;
    setInputErr(null);
    setAddingChild(null);
    onEditField({
      op: mode,
      docIndex,
      docIdEjson,
      pathSegments: segs,
      oldValueEjson: 'null',
      oldMissing: true,
      newValueEjson: enc.ejson,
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
          <span style={{ display: 'inline-flex', gap: 4, alignItems: 'center', flex: 1, flexWrap: 'wrap' }} onDoubleClick={(e) => e.stopPropagation()}>
            <select
              className="select"
              style={{ fontSize: 11, padding: '1px 4px', height: 22 }}
              value={targetType}
              onChange={(e) => {
                setTargetType(e.target.value);
                setInputErr(null);
              }}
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
              style={{ height: 22, fontSize: 11.5, padding: '1px 6px', flex: 1, minWidth: 100 }}
              disabled={targetType === 'Null'}
              placeholder={targetType === 'Null' ? 'null' : undefined}
              value={targetType === 'Null' ? '' : draft}
              onChange={(e) => {
                setDraft(e.target.value);
                setInputErr(null);
              }}
              onKeyDown={(e) => {
                if (e.key === 'Enter') commitEdit();
                if (e.key === 'Escape') {
                  setInputErr(null);
                  setEditing(false);
                }
              }}
            />
            <button type="button" className="btn sm primary" onClick={commitEdit}>
              {t('mongo.generateSet')}
            </button>
            <button
              type="button"
              className="btn sm ghost"
              onClick={() => {
                setInputErr(null);
                setEditing(false);
              }}
            >
              {t('mongo.cancel')}
            </button>
            {inputErr && (
              <span className="tag danger" style={{ fontSize: 10.5 }}>
                {inputErr}
              </span>
            )}
          </span>
        ) : (
          <>
            <span className="mono" style={{ color: decoded.typeLabel === 'Null' ? 'var(--dim)' : 'var(--muted)', fontStyle: decoded.typeLabel === 'Null' ? 'italic' : undefined, overflow: 'hidden', textOverflow: 'ellipsis' }}>
              {decoded.display}
            </span>
            <span className="mongo-tree-actions" style={{ marginLeft: 'auto', display: 'inline-flex', gap: 3, alignItems: 'center' }} onDoubleClick={(e) => e.stopPropagation()}>
              {canEdit && (
                <button
                  type="button"
                  className="btn sm mongo-tree-edit-btn"
                  style={{ height: 18, padding: '0 5px', fontSize: 10 }}
                  title={t('mongo.editFieldTitle')}
                  onClick={startEdit}
                >
                  $set
                </button>
              )}
              {canMutate && decoded.typeLabel === 'Object' && (
                <button
                  type="button"
                  className="btn sm mongo-tree-edit-btn"
                  style={{ height: 18, padding: '0 5px', fontSize: 10, color: 'var(--ok)' }}
                  onClick={() => startAddChild('addField')}
                >
                  {t('mongo.addFieldBtn')}
                </button>
              )}
              {canMutate && decoded.typeLabel === 'Array' && (
                <button
                  type="button"
                  className="btn sm mongo-tree-edit-btn"
                  style={{ height: 18, padding: '0 5px', fontSize: 10, color: 'var(--ok)' }}
                  onClick={() => startAddChild('push')}
                >
                  {t('mongo.pushItemBtn')}
                </button>
              )}
              {canMutate && !parentIsArray && (
                <button
                  type="button"
                  className="btn sm mongo-tree-edit-btn"
                  style={{ height: 18, padding: '0 5px', fontSize: 10, color: 'var(--danger)' }}
                  title={t('mongo.unsetFieldTitle')}
                  onClick={triggerUnset}
                >
                  {t('mongo.unsetFieldBtn')}
                </button>
              )}
              {onCopy && (
                <button
                  type="button"
                  className="btn sm mongo-tree-edit-btn"
                  style={{ height: 18, padding: '0 5px', fontSize: 10 }}
                  onClick={() => onCopy(pathSegments.join('.'), t('mongo.copiedPathToast'))}
                >
                  {t('mongo.copyPathBtn')}
                </button>
              )}
            </span>
          </>
        )}
      </div>
      {addingChild && (
        <div
          className="mongo-tree-row"
          style={{ paddingLeft: (depth + 1) * 16 + 22, gap: 4, display: 'flex', alignItems: 'center', flexWrap: 'wrap' }}
          onDoubleClick={(e) => e.stopPropagation()}
        >
          {addingChild === 'addField' && (
            <input
              autoFocus
              className="field mono"
              style={{ height: 22, fontSize: 11.5, padding: '1px 6px', width: 120 }}
              placeholder={t('mongo.addFieldKeyPlaceholder')}
              value={childKey}
              onChange={(e) => setChildKey(e.target.value)}
            />
          )}
          <select
            className="select"
            style={{ fontSize: 11, padding: '1px 4px', height: 22 }}
            value={childType}
            onChange={(e) => {
              setChildType(e.target.value);
              setInputErr(null);
            }}
          >
            <option value="String">String</option>
            <option value="Int32">Int32</option>
            <option value="Int64">Int64</option>
            <option value="Decimal128">Decimal128</option>
            <option value="Double">Double</option>
            <option value="Boolean">Boolean</option>
            <option value="Date">Date</option>
            <option value="ObjectId">ObjectId</option>
            <option value="Object">Object {'{}'}</option>
            <option value="Array">Array {'[]'}</option>
            <option value="Null">Null</option>
          </select>
          <input
            autoFocus={addingChild === 'push'}
            className="field mono"
            style={{ height: 22, fontSize: 11.5, padding: '1px 6px', flex: 1, minWidth: 100 }}
            disabled={childType === 'Null'}
            placeholder={childType === 'Null' ? 'null' : t('mongo.addFieldValPlaceholder')}
            value={childType === 'Null' ? '' : childDraft}
            onChange={(e) => {
              setChildDraft(e.target.value);
              setInputErr(null);
            }}
            onKeyDown={(e) => {
              if (e.key === 'Enter') commitAddChild();
              if (e.key === 'Escape') {
                setInputErr(null);
                setAddingChild(null);
              }
            }}
          />
          <button type="button" className="btn sm primary" onClick={commitAddChild}>
            {t('mongo.generateSet')}
          </button>
          <button
            type="button"
            className="btn sm ghost"
            onClick={() => {
              setInputErr(null);
              setAddingChild(null);
            }}
          >
            {t('mongo.cancel')}
          </button>
          {inputErr && (
            <span className="tag danger" style={{ fontSize: 10.5 }}>
              {inputErr}
            </span>
          )}
        </div>
      )}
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
              parentIsArray={decoded.typeLabel === 'Array'}
              readOnly={readOnly}
              onEditField={onEditField}
              onCopy={onCopy}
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
  const [addingRootDocIdx, setAddingRootDocIdx] = useState<number | null>(null);
  const [rootKey, setRootKey] = useState('');
  const [rootType, setRootType] = useState('String');
  const [rootVal, setRootVal] = useState('');
  const [rootErr, setRootErr] = useState<string | null>(null);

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
            {onEditField && !readOnly && idEjson && (
              <button
                type="button"
                className="btn sm"
                style={{ marginLeft: 'auto' }}
                onClick={() => {
                  setExpandedDocs((prev) => ({ ...prev, [idx]: true }));
                  setRootKey('');
                  setRootType('String');
                  setRootVal('');
                  setRootErr(null);
                  setAddingRootDocIdx(idx);
                }}
              >
                {t('mongo.addFieldBtn')}
              </button>
            )}
            {onCopy && (
              <button
                type="button"
                className="btn sm ghost"
                style={{ marginLeft: onEditField && !readOnly && idEjson ? 4 : 'auto' }}
                onClick={() => onCopy(raw, t('mongo.copiedCanonicalEjson'))}
              >
                {t('mongo.copyEjson')}
              </button>
            )}
            </div>
            {addingRootDocIdx === idx && onEditField && idEjson && (
              <div
                className="mongo-tree-row"
                style={{ marginTop: 6, paddingLeft: 18, gap: 4, display: 'flex', alignItems: 'center', flexWrap: 'wrap' }}
              >
                <input
                  autoFocus
                  className="field mono"
                  style={{ height: 22, fontSize: 11.5, padding: '1px 6px', width: 130 }}
                  placeholder={t('mongo.addFieldKeyPlaceholder')}
                  value={rootKey}
                  onChange={(e) => setRootKey(e.target.value)}
                />
                <select
                  className="select"
                  style={{ fontSize: 11, padding: '1px 4px', height: 22 }}
                  value={rootType}
                  onChange={(e) => {
                    setRootType(e.target.value);
                    setRootErr(null);
                  }}
                >
                  <option value="String">String</option>
                  <option value="Int32">Int32</option>
                  <option value="Int64">Int64</option>
                  <option value="Decimal128">Decimal128</option>
                  <option value="Double">Double</option>
                  <option value="Boolean">Boolean</option>
                  <option value="Date">Date</option>
                  <option value="ObjectId">ObjectId</option>
                  <option value="Object">Object {'{}'}</option>
                  <option value="Array">Array {'[]'}</option>
                  <option value="Null">Null</option>
                </select>
                <input
                  className="field mono"
                  style={{ height: 22, fontSize: 11.5, padding: '1px 6px', flex: 1, minWidth: 100 }}
                  disabled={rootType === 'Null'}
                  placeholder={rootType === 'Null' ? 'null' : t('mongo.addFieldValPlaceholder')}
                  value={rootType === 'Null' ? '' : rootVal}
                  onChange={(e) => {
                    setRootVal(e.target.value);
                    setRootErr(null);
                  }}
                  onKeyDown={(e) => {
                    if (e.key === 'Enter' && rootKey.trim()) {
                      const enc = tryEncodeMongoValueToEjson(rootVal, rootType);
                      if (!enc.ok) {
                        setRootErr(t('mongo.invalidFieldValueErr', { type: rootType, err: enc.reason }));
                        return;
                      }
                      setRootErr(null);
                      setAddingRootDocIdx(null);
                      onEditField({
                        op: 'addField',
                        docIndex: idx,
                        docIdEjson: idEjson,
                        pathSegments: [rootKey.trim()],
                        oldValueEjson: 'null',
                        oldMissing: true,
                        newValueEjson: enc.ejson,
                      });
                    }
                    if (e.key === 'Escape') {
                      setRootErr(null);
                      setAddingRootDocIdx(null);
                    }
                  }}
                />
                <button
                  type="button"
                  className="btn sm primary"
                  disabled={!rootKey.trim()}
                  onClick={() => {
                    if (!rootKey.trim()) return;
                    const enc = tryEncodeMongoValueToEjson(rootVal, rootType);
                    if (!enc.ok) {
                      setRootErr(t('mongo.invalidFieldValueErr', { type: rootType, err: enc.reason }));
                      return;
                    }
                    setRootErr(null);
                    setAddingRootDocIdx(null);
                    onEditField({
                      op: 'addField',
                      docIndex: idx,
                      docIdEjson: idEjson,
                      pathSegments: [rootKey.trim()],
                      oldValueEjson: 'null',
                      oldMissing: true,
                      newValueEjson: enc.ejson,
                    });
                  }}
                >
                  {t('mongo.generateSet')}
                </button>
                <button
                  type="button"
                  className="btn sm ghost"
                  onClick={() => {
                    setRootErr(null);
                    setAddingRootDocIdx(null);
                  }}
                >
                  {t('mongo.cancel')}
                </button>
                {rootErr && (
                  <span className="tag danger" style={{ fontSize: 10.5 }}>
                    {rootErr}
                  </span>
                )}
              </div>
            )}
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
                    onCopy={onCopy}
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
