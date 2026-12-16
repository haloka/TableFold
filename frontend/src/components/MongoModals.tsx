import { useEffect, useMemo, useRef, useState } from 'react';
import {
  type MongoCollectionActionParams,
  type MongoCreateIndexKey,
  type MongoCreateIndexSpec,
  mongoCheckDocValidatorBackend,
  mongoGenerateMutationBackend,
  mongoRunBackend,
  planMongoCollectionActionBackend,
  planMongoCreateIndexBackend,
} from '../api/client';
import type { ConnectionInfo, GroupInfo } from '../demo/catalog';
import { useI18n } from '../i18n';
import { formatJsonPreservingLiterals, formatMongoCollRef } from '../lib/mongoHelpers';
import type { ChangePlan, Job } from '../types';
import { ChangePlanBar } from './ChangePlanBar';
import { Icon } from './Icon';

function formatCollAccessor(coll: string): string {
  return formatMongoCollRef(coll);
}

function genFreshObjectIdHex(): string {
  const tsHex = Math.floor(Date.now() / 1000).toString(16).padStart(8, '0');
  let randHex = '';
  for (let i = 0; i < 16; i++) {
    randHex += Math.floor(Math.random() * 16).toString(16);
  }
  return (tsHex + randHex).slice(0, 24);
}

function buildSkeletonFromColumns(group?: GroupInfo): string {
  const obj: Record<string, unknown> = {
    _id: { $oid: genFreshObjectIdHex() },
  };
  for (const col of group?.columns ?? []) {
    if (col.name === '_id' || col.name.includes('.')) continue;
    const t = col.type.toLowerCase();
    if (t.includes('int64')) obj[col.name] = { $numberLong: '0' };
    else if (t.includes('int')) obj[col.name] = 0;
    else if (t.includes('decimal')) obj[col.name] = { $numberDecimal: '0.00' };
    else if (t.includes('double') || t.includes('float')) obj[col.name] = 0.0;
    else if (t.includes('bool')) obj[col.name] = false;
    else if (t.includes('date')) obj[col.name] = { $date: new Date().toISOString() };
    else if (t.includes('objectid')) obj[col.name] = { $oid: '675a10f2a1b2c3d4e5f60001' };
    else if (t.includes('array')) obj[col.name] = [];
    else if (t.includes('object')) obj[col.name] = {};
    else obj[col.name] = '';
  }
  if (Object.keys(obj).length === 1) {
    obj.name = '';
    obj.status = 1;
    obj.createdAt = { $date: new Date().toISOString() };
  }
  return JSON.stringify(obj, null, 2);
}

// ---------- Insert / Clone / Replace Document Modal ----------

export interface MongoDocModalProps {
  conn: ConnectionInfo;
  db: string;
  collection: string;
  initialMode: 'insertOne' | 'replaceOne';
  selectedDocEjson?: string;
  group?: GroupInfo;
  demoMode: boolean;
  onInsertToEditor: (mql: string) => void;
  onExecute: (mql: string) => void;
  onClose: () => void;
}

export function MongoDocModal({
  conn,
  db,
  collection,
  initialMode,
  selectedDocEjson,
  group,
  demoMode,
  onInsertToEditor,
  onExecute,
  onClose,
}: MongoDocModalProps) {
  const { t } = useI18n();
  const [mode, setMode] = useState<'insertOne' | 'replaceOne'>(initialMode);
  const [rawJson, setRawJson] = useState<string>(() => {
    if (selectedDocEjson) {
      try {
        if (initialMode === 'replaceOne') {
          return formatJsonPreservingLiterals(selectedDocEjson, 2);
        }
        const parsed = JSON.parse(selectedDocEjson) as Record<string, unknown>;
        if (initialMode === 'insertOne') {
          if (parsed._id && typeof parsed._id === 'object' && '$oid' in (parsed._id as Record<string, unknown>)) {
            parsed._id = { $oid: genFreshObjectIdHex() };
          } else {
            delete parsed._id;
          }
        }
        return JSON.stringify(parsed, null, 2);
      } catch {
        return selectedDocEjson;
      }
    }
    return buildSkeletonFromColumns(group);
  });
  const [precheckState, setPrecheckState] = useState<{ ok: boolean; msg: string } | null>(null);
  const [busy, setBusy] = useState(false);

  const parsedCheck = useMemo(() => {
    try {
      const obj = JSON.parse(rawJson) as unknown;
      if (!obj || typeof obj !== 'object' || Array.isArray(obj)) {
        return { ok: false, error: 'Root must be a JSON/EJSON object {}', obj: null as Record<string, unknown> | null };
      }
      return { ok: true, error: '', obj: obj as Record<string, unknown> };
    } catch (e) {
      return { ok: false, error: e instanceof Error ? e.message : String(e), obj: null };
    }
  }, [rawJson]);

  const hasTopLevelId = Boolean(parsedCheck.obj && '_id' in parsedCheck.obj);

  const applySkeleton = () => {
    setRawJson(buildSkeletonFromColumns(group));
    setPrecheckState(null);
  };

  const applyCloneSelected = () => {
    if (!selectedDocEjson) return;
    try {
      if (mode === 'replaceOne') {
        setRawJson(formatJsonPreservingLiterals(selectedDocEjson, 2));
        setPrecheckState(null);
        return;
      }
      const parsed = JSON.parse(selectedDocEjson) as Record<string, unknown>;
      if (mode === 'insertOne') {
        if (parsed._id && typeof parsed._id === 'object' && '$oid' in (parsed._id as Record<string, unknown>)) {
          parsed._id = { $oid: genFreshObjectIdHex() };
        } else {
          delete parsed._id;
        }
      }
      setRawJson(JSON.stringify(parsed, null, 2));
      setPrecheckState(null);
    } catch {
      setRawJson(selectedDocEjson);
    }
  };

  const formatJson = () => {
    if (!parsedCheck.obj) return;
    try {
      setRawJson(formatJsonPreservingLiterals(rawJson, 2));
    } catch {
      setRawJson(JSON.stringify(parsedCheck.obj, null, 2));
    }
  };

  const runValidatorPrecheck = async () => {
    if (!parsedCheck.obj) return;
    setBusy(true);
    setPrecheckState(null);
    try {
      if (demoMode) {
        setPrecheckState({ ok: true, msg: t('mongo.docModalPrecheckOk') });
        return;
      }
      const res = await mongoCheckDocValidatorBackend(conn.id, db || 'test', collection, rawJson);
      setPrecheckState({ ok: res.valid, msg: res.message || (res.valid ? t('mongo.docModalPrecheckOk') : t('mongo.docModalPrecheckFail', { err: '' })) });
    } catch (e) {
      setPrecheckState({ ok: false, msg: t('mongo.docModalPrecheckFail', { err: e instanceof Error ? e.message : String(e) }) });
    } finally {
      setBusy(false);
    }
  };

  const buildMqlStatement = async (): Promise<string | null> => {
    if (!parsedCheck.obj) return null;
    if (mode === 'replaceOne' && !hasTopLevelId) {
      setPrecheckState({ ok: false, msg: t('mongo.docModalNoIdReplaceErr') });
      return null;
    }
    if (demoMode) {
      const acc = formatCollAccessor(collection);
      let formattedDoc = rawJson;
      try {
        formattedDoc = formatJsonPreservingLiterals(rawJson, 2);
      } catch {
        formattedDoc = JSON.stringify(parsedCheck.obj, null, 2);
      }
      if (mode === 'insertOne') {
        return `${acc}.insertOne(${formattedDoc})`;
      }
      return `${acc}.replaceOne({ _id: ${JSON.stringify(parsedCheck.obj._id)} }, ${formattedDoc})`;
    }
    const res = await mongoGenerateMutationBackend({
      op: mode,
      collection,
      documentEjson: rawJson,
      guardOld: false,
    });
    return res.statement;
  };

  return (
    <div className="modal-backdrop" onClick={onClose}>
      <div className="modal" style={{ width: 680, maxWidth: '94vw' }} onClick={(e) => e.stopPropagation()}>
        <div className="modal-head">
          <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
            <Icon name="code" size={16} style={{ color: 'var(--accent-text)' }} />
            <h2>{mode === 'insertOne' ? t('mongo.docModalInsertTitle', { coll: collection }) : t('mongo.docModalReplaceTitle', { coll: collection })}</h2>
          </div>
          <button type="button" className="icon-btn" onClick={onClose}>
            <Icon name="x" size={16} />
          </button>
        </div>

        <div className="diff-body" style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
          <div style={{ display: 'flex', alignItems: 'center', gap: 6, flexWrap: 'wrap' }}>
            <button
              type="button"
              className={`btn sm ${mode === 'insertOne' ? 'route' : ''}`}
              onClick={() => setMode('insertOne')}
            >
              {t('mongo.docModalInsertTab')}
            </button>
            <button
              type="button"
              className={`btn sm ${mode === 'replaceOne' ? 'route' : ''}`}
              onClick={() => setMode('replaceOne')}
            >
              {t('mongo.docModalReplaceTab')}
            </button>
            <span style={{ marginLeft: 'auto', display: 'inline-flex', gap: 6 }}>
              <button type="button" className="btn sm" onClick={applySkeleton}>
                {t('mongo.docModalSkeletonBtn')}
              </button>
              {selectedDocEjson && (
                <button type="button" className="btn sm" onClick={applyCloneSelected}>
                  {t('mongo.docModalCloneBtn')}
                </button>
              )}
              <button type="button" className="btn sm" disabled={!parsedCheck.ok} onClick={formatJson}>
                {t('mongo.docModalFormatBtn')}
              </button>
              <button type="button" className="btn sm" disabled={!parsedCheck.ok || busy} onClick={() => void runValidatorPrecheck()}>
                {t('mongo.docModalPrecheckBtn')}
              </button>
            </span>
          </div>

          <textarea
            className="field mono"
            rows={13}
            spellCheck={false}
            style={{ width: '100%', fontSize: 12.5, lineHeight: 1.5, padding: 10, resize: 'vertical' }}
            value={rawJson}
            onChange={(e) => {
              setRawJson(e.target.value);
              setPrecheckState(null);
            }}
          />

          <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
            <span className={`tag ${parsedCheck.ok ? 'ok' : 'danger'}`}>
              <Icon name={parsedCheck.ok ? 'check' : 'error'} size={12} />
              {parsedCheck.ok ? t('mongo.docModalValidEjson') : t('mongo.docModalInvalidEjson', { err: parsedCheck.error })}
            </span>
            {precheckState && (
              <span className={`tag ${precheckState.ok ? 'ok' : 'warn'}`}>{precheckState.msg}</span>
            )}
          </div>
        </div>

        <div className="modal-foot" style={{ justifyContent: 'space-between' }}>
          <button type="button" className="btn ghost" onClick={onClose}>
            {t('mongo.cancel')}
          </button>
          <div style={{ display: 'flex', gap: 8 }}>
            <button
              type="button"
              className="btn"
              disabled={!parsedCheck.ok || busy}
              onClick={async () => {
                setBusy(true);
                try {
                  const stmt = await buildMqlStatement();
                  if (stmt) {
                    onInsertToEditor(stmt + '\n');
                    onClose();
                  }
                } catch (e) {
                  setPrecheckState({ ok: false, msg: e instanceof Error ? e.message : String(e) });
                } finally {
                  setBusy(false);
                }
              }}
            >
              {t('mongo.docModalSendEditorBtn')}
            </button>
            <button
              type="button"
              className="btn primary"
              disabled={!parsedCheck.ok || conn.readOnly || busy}
              onClick={async () => {
                setBusy(true);
                try {
                  const stmt = await buildMqlStatement();
                  if (stmt) {
                    onExecute(stmt);
                    onClose();
                  }
                } catch (e) {
                  setPrecheckState({ ok: false, msg: e instanceof Error ? e.message : String(e) });
                } finally {
                  setBusy(false);
                }
              }}
            >
              {mode === 'insertOne' ? t('mongo.docModalExecInsertBtn') : t('mongo.docModalExecReplaceBtn')}
            </button>
          </div>
        </div>
      </div>
    </div>
  );
}

// ---------- Visual Create Index Modal ----------

export interface MongoCreateIndexModalProps {
  conn: ConnectionInfo;
  db: string;
  collection: string;
  fieldSuggestions?: string[];
  demoMode: boolean;
  onOpenInEditor: (mql: string, title: string) => void;
  onJobTrack?: (job: Job) => void;
  onApplied?: () => void;
  onClose: () => void;
}

export function MongoCreateIndexModal({
  conn,
  db,
  collection,
  fieldSuggestions = [],
  demoMode,
  onOpenInEditor,
  onJobTrack,
  onApplied,
  onClose,
}: MongoCreateIndexModalProps) {
  const { t } = useI18n();
  const [keys, setKeys] = useState<MongoCreateIndexKey[]>(() => [
    { field: fieldSuggestions.find((f) => f !== '_id') || 'status', direction: 1 },
  ]);
  const [indexName, setIndexName] = useState('');
  const [hidden, setHidden] = useState(true);
  const [unique, setUnique] = useState(false);
  const [sparse, setSparse] = useState(false);
  const [ttlSec, setTtlSec] = useState('');
  const [partialFilter, setPartialFilter] = useState('');
  const [showCollation, setShowCollation] = useState(false);
  const [collLocale, setCollLocale] = useState('');
  const [collStrength, setCollStrength] = useState(3);
  const [plan, setPlan] = useState<ChangePlan | null>(null);
  const [err, setErr] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const reqSeqRef = useRef(0);

  const clearPlan = () => {
    reqSeqRef.current++;
    setPlan(null);
  };

  const ttlTrim = ttlSec.trim();
  const ttlValidationError = useMemo(() => {
    if (!ttlTrim) return null;
    if (!/^\d+$/.test(ttlTrim)) return t('mongo.createIdxTtlInvalidErr');
    const n = Number(ttlTrim);
    if (!Number.isSafeInteger(n) || n < 0 || n > 2147483647) return t('mongo.createIdxTtlInvalidErr');
    return null;
  }, [ttlTrim, t]);
  const ttlIsZero = ttlTrim === '0';

  const previewMql = useMemo(() => {
    const validKeys = keys.filter((k) => k.field.trim());
    const keyPart = validKeys.map((k) => `${JSON.stringify(k.field.trim())}: ${typeof k.direction === 'string' ? JSON.stringify(k.direction) : k.direction}`).join(', ');
    const autoName = indexName.trim() || `idx_${validKeys.map((k) => `${k.field.trim()}_${k.direction}`).join('_')}`;
    const opts: string[] = [`name: ${JSON.stringify(autoName)}`];
    if (unique) opts.push('unique: true');
    if (sparse) opts.push('sparse: true');
    if (hidden) opts.push('hidden: true');
    if (ttlTrim !== '' && !ttlValidationError) {
      opts.push(`expireAfterSeconds: ${ttlTrim}`);
    }
    if (partialFilter.trim() && partialFilter.trim() !== '{}') {
      opts.push(`partialFilterExpression: ${partialFilter.trim()}`);
    }
    if (collLocale.trim()) {
      opts.push(`collation: { locale: ${JSON.stringify(collLocale.trim())}, strength: ${collStrength} }`);
    }
    return `${formatCollAccessor(collection)}.createIndex({ ${keyPart} }, { ${opts.join(', ')} });`;
  }, [keys, indexName, unique, sparse, hidden, ttlTrim, ttlValidationError, partialFilter, collLocale, collStrength, collection]);

  const ttlHuman = useMemo(() => {
    if (!ttlTrim || ttlValidationError) return '';
    const n = Number(ttlTrim);
    if (!Number.isFinite(n) || n < 0) return '';
    if (n >= 86400) return `${(n / 86400).toFixed(1).replace(/\.0$/, '')}d`;
    if (n >= 3600) return `${(n / 3600).toFixed(1).replace(/\.0$/, '')}h`;
    if (n >= 60) return `${(n / 60).toFixed(1).replace(/\.0$/, '')}m`;
    return `${n}s`;
  }, [ttlTrim, ttlValidationError]);

  const buildPlan = async () => {
    if (ttlValidationError) {
      setErr(ttlValidationError);
      return;
    }
    const mySeq = ++reqSeqRef.current;
    setErr(null);
    setBusy(true);
    try {
      const validKeys = keys
        .filter((k) => k.field.trim() !== '')
        .map((k) => ({ field: k.field.trim(), direction: k.direction }));
      const spec: MongoCreateIndexSpec = {
        keys: validKeys,
        name: indexName.trim() || undefined,
        unique,
        sparse,
        hidden,
        expireAfterSeconds: ttlTrim !== '' ? Number(ttlTrim) : undefined,
        partialFilterEjson: partialFilter.trim() || undefined,
        collationLocale: collLocale.trim() || undefined,
        collationStrength: collLocale.trim() ? collStrength : undefined,
      };
      if (demoMode) {
        const autoName = spec.name || `idx_${spec.keys.map((k) => `${k.field}_${k.direction}`).join('_')}`;
        const demoWarns: string[] = [];
        if (spec.expireAfterSeconds === 0) demoWarns.push(t('mongo.createIdxTtlZeroWarn'));
        if (spec.expireAfterSeconds !== undefined && spec.keys.length !== 1) demoWarns.push(t('mongo.createIdxTtlSingleKeyWarn'));
        if (mySeq !== reqSeqRef.current) return;
        setPlan({
          id: `demo-idx-${Date.now()}`,
          connId: conn.id,
          kind: 'mongo_create_index',
          schema: db || 'test',
          engine: 'mongodb',
          env: conn.env,
          title: t('mongo.createIdxModalTitle', { db: db || 'test', coll: collection }),
          targetObject: `${collection}.${autoName}`,
          risk: 'high',
          confirmMode: conn.env === 'PROD' ? 'conn_name' : 'click',
          warnings: demoWarns,
          steps: [{ index: 1, title: `createIndex ${autoName}`, statement: previewMql, lock: 'none' }],
          combinedScript: previewMql,
          rollbackScript: `${formatCollAccessor(collection)}.dropIndex(${JSON.stringify(autoName)})`,
          createdAt: Date.now(),
        });
        return;
      }
      const p = await planMongoCreateIndexBackend(conn.id, db || 'test', collection, spec);
      if (mySeq !== reqSeqRef.current) return;
      setPlan(p);
    } catch (e) {
      if (mySeq !== reqSeqRef.current) return;
      setErr(e instanceof Error ? e.message : String(e));
    } finally {
      if (mySeq === reqSeqRef.current) {
        setBusy(false);
      }
    }
  };

  return (
    <div className="modal-backdrop" onClick={onClose}>
      <div className="modal" style={{ width: 680, maxWidth: '94vw' }} onClick={(e) => e.stopPropagation()}>
        <div className="modal-head">
          <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
            <Icon name="key" size={16} style={{ color: 'var(--accent-text)' }} />
            <h2>{t('mongo.createIdxModalTitle', { db: db || 'test', coll: collection })}</h2>
          </div>
          <button type="button" className="icon-btn" onClick={onClose}>
            <Icon name="x" size={16} />
          </button>
        </div>

        <div className="diff-body" style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
          {err && (
            <div className="notice error">
              <Icon name="error" size={14} />
              <span>{err}</span>
            </div>
          )}

          <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between' }}>
            <span style={{ fontSize: 12, fontWeight: 600 }}>{t('mongo.createIdxKeysLabel')}</span>
            <button
              type="button"
              className="btn sm"
              onClick={() => {
                clearPlan();
                setKeys((prev) => [...prev, { field: '', direction: 1 }]);
              }}
            >
              <Icon name="plus" size={12} />
              {t('mongo.createIdxAddFieldBtn')}
            </button>
          </div>

          <datalist id="mongo-idx-field-suggestions">
            {fieldSuggestions.map((f) => (
              <option key={f} value={f} />
            ))}
          </datalist>

          <div style={{ display: 'flex', flexDirection: 'column', gap: 6 }}>
            {keys.map((k, idx) => (
              <div key={idx} style={{ display: 'flex', gap: 6, alignItems: 'center' }}>
                <input
                  className="field mono"
                  list="mongo-idx-field-suggestions"
                  style={{ flex: 1 }}
                  placeholder="fieldName"
                  value={k.field}
                  onChange={(e) => {
                    clearPlan();
                    setKeys((prev) => prev.map((it, i) => (i === idx ? { ...it, field: e.target.value } : it)));
                  }}
                />
                <select
                  className="select mono"
                  style={{ width: 170 }}
                  value={String(k.direction)}
                  onChange={(e) => {
                    clearPlan();
                    const raw = e.target.value;
                    const dir = raw === '1' ? 1 : raw === '-1' ? -1 : (raw as 'text' | 'hashed' | '2dsphere');
                    setKeys((prev) => prev.map((it, i) => (i === idx ? { ...it, direction: dir } : it)));
                  }}
                >
                  <option value="1">{t('mongo.createIdxDirAsc')}</option>
                  <option value="-1">{t('mongo.createIdxDirDesc')}</option>
                  <option value="text">{t('mongo.createIdxDirText')}</option>
                  <option value="hashed">{t('mongo.createIdxDirHashed')}</option>
                  <option value="2dsphere">{t('mongo.createIdxDirGeo')}</option>
                </select>
                {keys.length > 1 && (
                  <>
                    <button
                      type="button"
                      className="icon-btn sm"
                      disabled={idx === 0}
                      title={t('mongo.moveUpTitle')}
                      onClick={() => {
                        clearPlan();
                        setKeys((prev) => {
                          if (idx <= 0) return prev;
                          const copy = [...prev];
                          [copy[idx - 1], copy[idx]] = [copy[idx], copy[idx - 1]];
                          return copy;
                        });
                      }}
                    >
                      ↑
                    </button>
                    <button
                      type="button"
                      className="icon-btn sm"
                      disabled={idx === keys.length - 1}
                      title={t('mongo.moveDownTitle')}
                      onClick={() => {
                        clearPlan();
                        setKeys((prev) => {
                          if (idx >= prev.length - 1) return prev;
                          const copy = [...prev];
                          [copy[idx + 1], copy[idx]] = [copy[idx], copy[idx + 1]];
                          return copy;
                        });
                      }}
                    >
                      ↓
                    </button>
                    <button
                      type="button"
                      className="icon-btn sm"
                      onClick={() => {
                        clearPlan();
                        setKeys((prev) => prev.filter((_, i) => i !== idx));
                      }}
                    >
                      <Icon name="x" size={12} />
                    </button>
                  </>
                )}
              </div>
            ))}
          </div>

          <div className="form-grid-2">
            <label>
              {t('mongo.createIdxNameLabel')}
              <input
                className="field mono"
                placeholder="idx_status_1"
                value={indexName}
                onChange={(e) => {
                  clearPlan();
                  setIndexName(e.target.value);
                }}
              />
            </label>
            <label>
              <span style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between' }}>
                <span>{t('mongo.createIdxTtlLabel')}</span>
                {ttlHuman && <span className="tag warn">{ttlHuman}</span>}
              </span>
              <input
                className="field mono"
                type="number"
                min={0}
                step={1}
                placeholder="2592000"
                value={ttlSec}
                onChange={(e) => {
                  clearPlan();
                  setTtlSec(e.target.value);
                }}
              />
            </label>
          </div>

          {ttlValidationError && (
            <div className="notice error">
              <Icon name="error" size={13} />
              <span>{ttlValidationError}</span>
            </div>
          )}

          {ttlIsZero && (
            <div className="notice warn">
              <Icon name="warning" size={13} />
              <span>{t('mongo.createIdxTtlZeroWarn')}</span>
            </div>
          )}

          {ttlTrim !== '' && !ttlValidationError && keys.filter((k) => k.field.trim() !== '').length !== 1 && (
            <div className="notice warn">
              <Icon name="warning" size={13} />
              <span>{t('mongo.createIdxTtlSingleKeyWarn')}</span>
            </div>
          )}

          <div style={{ display: 'flex', gap: 12, flexWrap: 'wrap', alignItems: 'center' }}>
            <label className="check-row" style={{ margin: 0, color: 'var(--ok)' }}>
              <input
                type="checkbox"
                checked={hidden}
                onChange={(e) => {
                  clearPlan();
                  setHidden(e.target.checked);
                }}
              />
              <span>{t('mongo.createIdxHiddenLabel')}</span>
            </label>
            <label className="check-row" style={{ margin: 0 }}>
              <input
                type="checkbox"
                checked={unique}
                onChange={(e) => {
                  clearPlan();
                  setUnique(e.target.checked);
                }}
              />
              <span>{t('mongo.createIdxUniqueLabel')}</span>
            </label>
            <label className="check-row" style={{ margin: 0 }}>
              <input
                type="checkbox"
                checked={sparse}
                onChange={(e) => {
                  clearPlan();
                  setSparse(e.target.checked);
                }}
              />
              <span>{t('mongo.createIdxSparseLabel')}</span>
            </label>
          </div>

          <label>
            {t('mongo.createIdxPartialLabel')}
            <input
              className="field mono"
              placeholder='{ "status": { "$gt": 0 } }'
              value={partialFilter}
              onChange={(e) => {
                clearPlan();
                setPartialFilter(e.target.value);
              }}
            />
          </label>

          <div>
            <button type="button" className="btn sm ghost" onClick={() => setShowCollation((v) => !v)}>
              <Icon name={showCollation ? 'chevronDown' : 'chevronRight'} size={12} />
              {t('mongo.createIdxCollationToggle')}
            </button>
            {showCollation && (
              <div className="form-grid-2" style={{ marginTop: 6 }}>
                <label>
                  {t('mongo.createIdxCollationLocale')}
                  <input
                    className="field mono"
                    placeholder="en"
                    value={collLocale}
                    onChange={(e) => {
                      clearPlan();
                      setCollLocale(e.target.value);
                    }}
                  />
                </label>
                <label>
                  {t('mongo.createIdxCollationStrength')}
                  <input
                    className="field mono"
                    type="number"
                    min={1}
                    max={5}
                    value={collStrength}
                    onChange={(e) => {
                      clearPlan();
                      setCollStrength(Number(e.target.value) || 3);
                    }}
                  />
                </label>
              </div>
            )}
          </div>

          <div>
            <div style={{ fontSize: 11.5, color: 'var(--muted)', marginBottom: 4 }}>{t('mongo.createIdxPreviewLabel')}</div>
            <pre className="pending-sql mono" style={{ margin: 0, maxHeight: 110, overflow: 'auto' }}>
              {previewMql}
            </pre>
          </div>

          {plan && (
            <ChangePlanBar
              plan={plan}
              connName={conn.name}
              readOnly={conn.readOnly}
              demoMode={demoMode}
              onOpenInEditor={onOpenInEditor}
              onJobTrack={onJobTrack}
              onApplied={() => {
                onApplied?.();
                onClose();
              }}
              onClear={clearPlan}
            />
          )}
        </div>

        <div className="modal-foot" style={{ justifyContent: 'space-between' }}>
          <button type="button" className="btn ghost" onClick={onClose}>
            {t('mongo.cancel')}
          </button>
          <button
            type="button"
            className="btn primary"
            disabled={busy || Boolean(ttlValidationError) || keys.every((k) => !k.field.trim())}
            onClick={() => void buildPlan()}
          >
            {t('mongo.createIdxBuildPlanBtn')}
          </button>
        </div>
      </div>
    </div>
  );
}

// ---------- Collection Maintenance & Destructive Action Modal ----------

export interface MongoCollectionActionModalProps {
  conn: ConnectionInfo;
  db: string;
  collection: string;
  action: 'rename' | 'duplicate' | 'createView' | 'validate' | 'compact' | 'clear' | 'drop';
  demoMode: boolean;
  onOpenInEditor: (mql: string, title: string) => void;
  onJobTrack?: (job: Job) => void;
  onApplied?: () => void;
  onClose: () => void;
}

export function MongoCollectionActionModal({
  conn,
  db,
  collection,
  action,
  demoMode,
  onOpenInEditor,
  onJobTrack,
  onApplied,
  onClose,
}: MongoCollectionActionModalProps) {
  const { t } = useI18n();
  const [targetName, setTargetName] = useState(() =>
    action === 'rename'
      ? `${collection}_new`
      : action === 'duplicate'
        ? `${collection}_copy`
        : action === 'createView'
          ? `v_${collection}`
          : ''
  );
  const [dropTarget, setDropTarget] = useState(false);
  const [pipelineJson, setPipelineJson] = useState('[\n  { "$match": {} }\n]');
  const [fullValidate, setFullValidate] = useState(false);
  const [validateReport, setValidateReport] = useState<Record<string, unknown> | null>(null);
  const [prodConfirmInput, setProdConfirmInput] = useState('');
  const [plan, setPlan] = useState<ChangePlan | null>(null);
  const [err, setErr] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const reqSeqRef = useRef(0);

  const clearActionPlan = () => {
    reqSeqRef.current++;
    setPlan(null);
  };

  const title =
    action === 'rename'
      ? t('mongo.collActRenameTitle', { coll: collection })
      : action === 'duplicate'
        ? t('mongo.collActDuplicateTitle', { coll: collection })
        : action === 'createView'
          ? t('mongo.collActCreateViewTitle', { coll: collection })
          : action === 'validate'
            ? t('mongo.collActValidateTitle', { coll: collection })
            : action === 'compact'
              ? t('mongo.collActCompactTitle', { coll: collection })
              : action === 'clear'
                ? t('mongo.collActClearTitle', { coll: collection })
                : t('mongo.collActDropTitle', { coll: collection });

  const validateStmt = `${formatCollAccessor(collection)}.validate(${fullValidate ? '{ full: true }' : '{ background: true }'});`;

  const runValidate = async () => {
    setErr(null);
    setBusy(true);
    setValidateReport(null);
    try {
      if (demoMode) {
        setValidateReport({
          ns: `${db || 'test'}.${collection}`,
          valid: true,
          nInvalidDocuments: 0,
          nrecords: 1240,
          nIndexes: 3,
          warnings: [],
          errors: [],
          full: fullValidate,
          background: !fullValidate,
          ok: 1,
        });
        return;
      }
      const outcome = await mongoRunBackend({
        runId: `mval-${Date.now().toString(36)}`,
        tabId: 'modal-validate',
        connId: conn.id,
        db: db || 'test',
        script: validateStmt,
        limit: 5,
      });
      const errMsg = outcome.messages?.find((m) => m.level === 'error');
      if (errMsg) {
        setErr(errMsg.text);
        return;
      }
      const rawDoc = outcome.resultSets?.[0]?.docsEjson?.[0];
      if (rawDoc) {
        setValidateReport(JSON.parse(rawDoc) as Record<string, unknown>);
      } else if (outcome.resultSets?.[0]?.rows?.[0]) {
        setValidateReport(outcome.resultSets[0].rows[0]);
      } else {
        setErr(outcome.messages?.[0]?.text || 'No validation report returned');
      }
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
    } finally {
      setBusy(false);
    }
  };

  const generatePlan = async () => {
    const mySeq = ++reqSeqRef.current;
    setErr(null);
    setBusy(true);
    try {
      const params: MongoCollectionActionParams = {
        targetName: targetName.trim() || undefined,
        dropTarget,
        pipelineEjson: action === 'createView' ? pipelineJson : undefined,
        fullValidate,
      };
      if (demoMode) {
        const acc = formatCollAccessor(collection);
        const stmt =
          action === 'rename'
            ? `${acc}.renameCollection(${JSON.stringify(targetName.trim())}, ${dropTarget})`
            : action === 'duplicate'
              ? `${acc}.aggregate([{ $match: {} }, { $out: ${JSON.stringify(targetName.trim())} }])`
              : action === 'createView'
                ? `db.createView(${JSON.stringify(targetName.trim())}, ${JSON.stringify(collection)}, ${pipelineJson})`
                : action === 'validate'
                  ? validateStmt
                  : action === 'compact'
                    ? `${acc}.compact()`
                    : action === 'clear'
                      ? `${acc}.deleteMany({})`
                      : `${acc}.drop()`;
        const isDestructive = action === 'clear' || action === 'drop' || (action === 'rename' && dropTarget);
        const demoWarnings =
          action === 'rename' && dropTarget
            ? [t('mongo.collActRenameDropWarn', { target: targetName.trim() })]
            : undefined;
        if (mySeq !== reqSeqRef.current) return;
        setPlan({
          id: `demo-coll-${Date.now()}`,
          connId: conn.id,
          kind: 'mongo_collection',
          schema: db || 'test',
          engine: 'mongodb',
          env: conn.env,
          title,
          targetObject: action === 'rename' && dropTarget ? targetName.trim() : collection,
          risk: isDestructive ? 'destructive' : action === 'createView' ? 'low' : action === 'validate' ? 'read' : 'high',
          confirmMode: isDestructive ? (conn.env === 'PROD' ? 'conn_and_object' : 'object_name') : conn.env === 'PROD' ? 'conn_name' : 'click',
          warnings: demoWarnings,
          steps: [{ index: 1, title, statement: stmt, lock: action === 'clear' ? 'none' : 'metadata' }],
          combinedScript: stmt,
          createdAt: Date.now(),
        });
        return;
      }
      const p = await planMongoCollectionActionBackend(conn.id, db || 'test', collection, action, params);
      if (mySeq !== reqSeqRef.current) return;
      setPlan(p);
    } catch (e) {
      if (mySeq !== reqSeqRef.current) return;
      setErr(e instanceof Error ? e.message : String(e));
    } finally {
      if (mySeq === reqSeqRef.current) {
        setBusy(false);
      }
    }
  };

  useEffect(() => {
    if (action === 'compact' || action === 'clear' || action === 'drop') {
      void generatePlan();
    }
  }, [action]);

  const needsTarget = action === 'rename' || action === 'duplicate' || action === 'createView';
  const isValidateValid = validateReport ? Boolean(validateReport.valid) : null;
  const validateErrors = validateReport && Array.isArray(validateReport.errors) ? (validateReport.errors as unknown[]) : [];
  const validateWarnings = validateReport && Array.isArray(validateReport.warnings) ? (validateReport.warnings as unknown[]) : [];
  const prodGateBlocked = action === 'validate' && conn.env === 'PROD' && prodConfirmInput.trim() !== conn.name;

  return (
    <div className="modal-backdrop" onClick={onClose}>
      <div className="modal" style={{ width: 640, maxWidth: '94vw' }} onClick={(e) => e.stopPropagation()}>
        <div className="modal-head">
          <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
            <Icon name={action === 'clear' || action === 'drop' ? 'warning' : 'sliders'} size={16} style={{ color: action === 'clear' || action === 'drop' ? 'var(--danger)' : 'var(--accent-text)' }} />
            <h2>{title}</h2>
          </div>
          <button type="button" className="icon-btn" onClick={onClose}>
            <Icon name="x" size={16} />
          </button>
        </div>

        <div className="diff-body" style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
          {err && (
            <div className="notice error">
              <Icon name="error" size={14} />
              <span>{err}</span>
            </div>
          )}

          {needsTarget && (
            <label>
              {t('mongo.collActTargetLabel')}
              <input
                className="field mono"
                value={targetName}
                onChange={(e) => {
                  clearActionPlan();
                  setTargetName(e.target.value);
                }}
              />
            </label>
          )}

          {action === 'rename' && (
            <label className="check-row" style={{ margin: 0 }}>
              <input
                type="checkbox"
                checked={dropTarget}
                onChange={(e) => {
                  clearActionPlan();
                  setDropTarget(e.target.checked);
                }}
              />
              <span>{t('mongo.collActDropTargetLabel')}</span>
            </label>
          )}

          {action === 'createView' && (
            <label>
              {t('mongo.collActPipelineLabel')}
              <textarea
                className="field mono"
                rows={4}
                value={pipelineJson}
                onChange={(e) => {
                  clearActionPlan();
                  setPipelineJson(e.target.value);
                }}
              />
            </label>
          )}

          {action === 'validate' && (
            <>
              <label className="check-row" style={{ margin: 0 }}>
                <input
                  type="checkbox"
                  checked={fullValidate}
                  onChange={(e) => {
                    setValidateReport(null);
                    setErr(null);
                    setFullValidate(e.target.checked);
                  }}
                />
                <span>{t('mongo.collActFullValidateLabel')}</span>
              </label>

              {fullValidate && (
                <div className="notice warn">
                  <Icon name="warning" size={13} />
                  <span>{t('mongo.collActFullValidateWarn')}</span>
                </div>
              )}

              <pre className="pending-sql mono" style={{ margin: 0 }}>
                {validateStmt}
              </pre>

              {conn.env === 'PROD' && (
                <label>
                  {t('mongo.collActProdConfirmLabel', { conn: conn.name })}
                  <input
                    className="field mono"
                    placeholder={conn.name}
                    value={prodConfirmInput}
                    onChange={(e) => setProdConfirmInput(e.target.value)}
                  />
                </label>
              )}

              {validateReport && (
                <div className="card" style={{ padding: 10, display: 'flex', flexDirection: 'column', gap: 8 }}>
                  <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
                    <span className={`tag ${isValidateValid ? 'ok' : 'danger'}`}>
                      <Icon name={isValidateValid ? 'check' : 'error'} size={12} />
                      {isValidateValid ? t('mongo.validateReportOk') : t('mongo.validateReportCorrupt')}
                    </span>
                    {'nInvalidDocuments' in validateReport && (
                      <span className="chip">{t('mongo.validateReportInvalidDocs', { count: Number(validateReport.nInvalidDocuments ?? 0) })}</span>
                    )}
                    {'nrecords' in validateReport && (
                      <span className="chip">nrecords: {String(validateReport.nrecords)}</span>
                    )}
                    {'nIndexes' in validateReport && (
                      <span className="chip">nIndexes: {String(validateReport.nIndexes)}</span>
                    )}
                  </div>
                  {validateErrors.length > 0 && (
                    <div className="notice error" style={{ flexDirection: 'column', alignItems: 'flex-start', gap: 4 }}>
                      {validateErrors.map((eItem, i) => (
                        <div key={i} className="mono" style={{ fontSize: 12 }}>
                          {typeof eItem === 'string' ? eItem : JSON.stringify(eItem)}
                        </div>
                      ))}
                    </div>
                  )}
                  {(validateWarnings.length > 0 || Boolean(validateReport.advice)) && (
                    <div className="notice warn" style={{ flexDirection: 'column', alignItems: 'flex-start', gap: 4 }}>
                      {validateWarnings.map((wItem, i) => (
                        <div key={i} className="mono" style={{ fontSize: 12 }}>
                          {typeof wItem === 'string' ? wItem : JSON.stringify(wItem)}
                        </div>
                      ))}
                      {Boolean(validateReport.advice) && (
                        <div style={{ fontSize: 12 }}>{String(validateReport.advice)}</div>
                      )}
                    </div>
                  )}
                  <pre className="pending-sql mono" style={{ margin: 0, maxHeight: 180, overflow: 'auto', fontSize: 11.5 }}>
                    {JSON.stringify(validateReport, null, 2)}
                  </pre>
                </div>
              )}
            </>
          )}

          {action !== 'validate' && plan && (
            <ChangePlanBar
              plan={plan}
              connName={conn.name}
              readOnly={conn.readOnly}
              demoMode={demoMode}
              onOpenInEditor={onOpenInEditor}
              onJobTrack={onJobTrack}
              onApplied={() => {
                onApplied?.();
                onClose();
              }}
              onClear={clearActionPlan}
            />
          )}
        </div>

        <div className="modal-foot" style={{ justifyContent: 'space-between' }}>
          <button type="button" className="btn ghost" onClick={onClose}>
            {t('mongo.cancel')}
          </button>
          {action === 'validate' ? (
            <div style={{ display: 'flex', gap: 8 }}>
              <button
                type="button"
                className="btn"
                onClick={() => {
                  onOpenInEditor(validateStmt + '\n', title);
                  onClose();
                }}
              >
                {t('mongo.docModalSendEditorBtn')}
              </button>
              <button
                type="button"
                className="btn primary"
                disabled={busy || prodGateBlocked}
                onClick={() => void runValidate()}
              >
                {busy ? t('mongo.samplingBtn') : t('mongo.collActRunValidateBtn')}
              </button>
            </div>
          ) : (
            <button
              type="button"
              className="btn primary"
              disabled={busy || (needsTarget && !targetName.trim())}
              onClick={() => void generatePlan()}
            >
              {t('mongo.collActGenPlanBtn')}
            </button>
          )}
        </div>
      </div>
    </div>
  );
}
