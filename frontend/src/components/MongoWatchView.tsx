import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  type MongoWatchEvent,
  pollMongoWatchBackend,
  startMongoWatchBackend,
  stopMongoWatchBackend,
} from '../api/client';
import type { ConnectionInfo } from '../demo/catalog';
import { useI18n } from '../i18n';
import type { CapabilityManifest } from '../types';
import { Icon } from './Icon';

interface MongoWatchViewProps {
  conn: ConnectionInfo;
  db: string;
  collection: string;
  demoMode: boolean;
  capabilities?: CapabilityManifest;
  onOpenSql: (sql: string, title: string, autoRun?: boolean) => void;
  onCopy: (text: string, what: string) => void;
}

const ALL_OPS = ['insert', 'update', 'replace', 'delete', 'invalidate'] as const;
const MAX_RING_EVENTS = 500;

function formatWatchTimeMs(ms: number): string {
  const d = new Date(ms);
  return `${d.toTimeString().slice(0, 8)}.${String(d.getMilliseconds()).padStart(3, '0')}`;
}

function formatWatchCollAccessor(coll: string): string {
  return /^[A-Za-z_]\w*$/.test(coll) ? `db.${coll}` : `db.getCollection(${JSON.stringify(coll)})`;
}

function formatWatchIdLiteral(docIdEjson?: string): string {
  if (!docIdEjson) return '""';
  try {
    const parsed = JSON.parse(docIdEjson) as Record<string, unknown>;
    if (parsed && typeof parsed === 'object' && '$oid' in parsed) {
      return `ObjectId(${JSON.stringify(String(parsed.$oid))})`;
    }
    if (parsed && typeof parsed === 'object' && '$numberLong' in parsed) {
      return `NumberLong(${JSON.stringify(String(parsed.$numberLong))})`;
    }
    return JSON.stringify(parsed);
  } catch {
    return docIdEjson;
  }
}

function buildDemoWatchEvent(seq: number, coll: string, ops: string[]): MongoWatchEvent {
  const pool = ops.length > 0 ? ops : ['insert', 'update', 'replace', 'delete'];
  const op = pool[seq % pool.length];
  const oid = `675a10f2a1b2c3d4e5${String(100000 + seq).slice(-6)}`;
  const docIdEjson = JSON.stringify({ $oid: oid });
  const now = Date.now();
  const fullDoc = {
    _id: { $oid: oid },
    orderNo: `ORD-2026-${9000 + seq}`,
    status: op === 'insert' ? 'pending' : 'paid',
    amount: { $numberDecimal: (18.5 + (seq % 7) * 12).toFixed(2) },
    updatedAt: { $date: new Date(now).toISOString() },
  };
  const updated = op === 'update' ? { status: 'paid', paidAt: { $date: new Date(now).toISOString() } } : undefined;
  return {
    seq,
    timestampMs: now,
    opType: op,
    docIdEjson,
    docIdDisplay: `ObjectId("${oid}")`,
    summary: op === 'update' ? `updated status, paidAt on ${coll}` : `${op} on ${coll}`,
    updatedFields: op === 'update' ? ['status', 'paidAt'] : undefined,
    removedFields: op === 'update' && seq % 3 === 0 ? ['tempHold'] : undefined,
    updatedEjson: updated ? JSON.stringify(updated, null, 2) : undefined,
    fullDocumentEjson: op === 'delete' ? undefined : JSON.stringify(fullDoc, null, 2),
    rawEventEjson: JSON.stringify(
      {
        _id: { _data: `demo_resume_${seq}` },
        operationType: op,
        ns: { db: 'demo', coll },
        documentKey: { _id: { $oid: oid } },
        ...(updated ? { updateDescription: { updatedFields: updated, removedFields: seq % 3 === 0 ? ['tempHold'] : [] } } : {}),
        ...(op === 'delete' ? {} : { fullDocument: fullDoc }),
      },
      null,
      2
    ),
  };
}

export function MongoWatchView({
  conn,
  db,
  collection,
  demoMode,
  capabilities,
  onOpenSql,
  onCopy,
}: MongoWatchViewProps) {
  const { t } = useI18n();
  const csLevel = capabilities?.features?.['mongo.change_stream']?.level;
  const standaloneBlocked = !demoMode && csLevel === 'none';

  const [selectedOps, setSelectedOps] = useState<string[]>([...ALL_OPS]);
  const [matchInput, setMatchInput] = useState('');
  const [matchApplied, setMatchApplied] = useState('');
  const [listening, setListening] = useState(!standaloneBlocked);
  const [statusKind, setStatusKind] = useState<'listening' | 'paused' | 'stopped' | 'timeout' | 'error'>(
    standaloneBlocked ? 'stopped' : 'listening'
  );
  const [errMsg, setErrMsg] = useState<string | null>(null);
  const [events, setEvents] = useState<MongoWatchEvent[]>([]);
  const [selectedSeq, setSelectedSeq] = useState<number | null>(null);
  const [detailTab, setDetailTab] = useState<'diff' | 'full' | 'raw'>('diff');

  const watchIdRef = useRef<string | null>(null);
  const nextSeqRef = useRef<number>(0);
  const demoSeqRef = useRef<number>(1);

  const appendEvents = useCallback((incoming: MongoWatchEvent[]) => {
    if (incoming.length === 0) return;
    setEvents((prev) => {
      const seen = new Set(prev.map((x) => x.seq));
      const fresh = incoming.filter((ev) => !seen.has(ev.seq));
      if (fresh.length === 0) return prev;
      const combined = [...prev, ...fresh];
      return combined.length > MAX_RING_EVENTS
        ? combined.slice(combined.length - MAX_RING_EVENTS)
        : combined;
    });
    setSelectedSeq((cur) => cur ?? incoming[0].seq);
  }, []);

  const stopActiveWatch = useCallback(async () => {
    const id = watchIdRef.current;
    watchIdRef.current = null;
    if (id) {
      await stopMongoWatchBackend(id).catch(() => {});
    }
  }, []);

  useEffect(() => {
    if (standaloneBlocked) {
      setListening(false);
      setStatusKind('stopped');
      return;
    }
    if (!listening) {
      void stopActiveWatch();
      return;
    }

    if (demoMode) {
      setStatusKind('listening');
      setErrMsg(null);
      const timer = setInterval(() => {
        const ev = buildDemoWatchEvent(demoSeqRef.current++, collection, selectedOps);
        appendEvents([ev]);
      }, 3200);
      return () => clearInterval(timer);
    }

    let cancelled = false;
    let pollTimeout: ReturnType<typeof setTimeout> | null = null;
    nextSeqRef.current = 0;

    const schedulePoll = () => {
      if (cancelled) return;
      pollTimeout = setTimeout(async () => {
        if (cancelled || !watchIdRef.current) return;
        let shouldContinue = false;
        try {
          const res = await pollMongoWatchBackend(watchIdRef.current, nextSeqRef.current);
          if (cancelled) return;
          nextSeqRef.current = res.nextSeq;
          appendEvents(res.events ?? []);
          if (res.status === 'paused_timeout') {
            setStatusKind('timeout');
            setListening(false);
          } else if (res.status === 'error') {
            setStatusKind('error');
            setErrMsg(res.error || 'Unknown stream error');
            setListening(false);
          } else if (res.status === 'stopped') {
            setStatusKind('stopped');
            setListening(false);
          } else {
            shouldContinue = true;
          }
        } catch (pe) {
          if (!cancelled) {
            setStatusKind('error');
            setErrMsg(pe instanceof Error ? pe.message : String(pe));
            setListening(false);
          }
        } finally {
          if (shouldContinue && !cancelled) {
            schedulePoll();
          }
        }
      }, 650);
    };

    (async () => {
      try {
        setErrMsg(null);
        setStatusKind('listening');
        const wid = await startMongoWatchBackend({
          connId: conn.id,
          db,
          collection,
          opTypes: selectedOps,
          matchFilterEjson: matchApplied.trim() || undefined,
          fullDocument: 'updateLookup',
        });
        if (cancelled) {
          await stopMongoWatchBackend(wid).catch(() => {});
          return;
        }
        watchIdRef.current = wid;
        schedulePoll();
      } catch (e) {
        if (!cancelled) {
          setStatusKind('error');
          setErrMsg(e instanceof Error ? e.message : String(e));
          setListening(false);
        }
      }
    })();

    return () => {
      cancelled = true;
      if (pollTimeout) clearTimeout(pollTimeout);
      void stopActiveWatch();
    };
  }, [standaloneBlocked, listening, demoMode, conn.id, db, collection, selectedOps, matchApplied, appendEvents, stopActiveWatch]);

  const activeEvent = useMemo(
    () => events.find((e) => e.seq === selectedSeq) ?? events[events.length - 1] ?? null,
    [events, selectedSeq]
  );

  const toggleOp = (op: string) => {
    setSelectedOps((prev) =>
      prev.includes(op) ? (prev.length > 1 ? prev.filter((x) => x !== op) : prev) : [...prev, op]
    );
  };

  const exportNdjson = () => {
    if (events.length === 0) return;
    const content = events.map((e) => e.rawEventEjson).join('\n') + '\n';
    const blob = new Blob([content], { type: 'application/x-ndjson;charset=utf-8' });
    const url = URL.createObjectURL(blob);
    const a = document.createElement('a');
    a.href = url;
    a.download = `${db}_${collection}_watch.ndjson`;
    a.click();
    setTimeout(() => URL.revokeObjectURL(url), 1000);
  };

  const opTagClass = (op: string) => {
    if (op === 'insert') return 'tag ok';
    if (op === 'update') return 'tag';
    if (op === 'replace') return 'tag warn';
    if (op === 'delete' || op === 'invalidate') return 'tag danger';
    return 'tag';
  };

  return (
    <div style={{ display: 'flex', flexDirection: 'column', height: '100%', minHeight: 0, background: 'var(--bg)' }}>
      <div className="toolbar" style={{ gap: 8, flexWrap: 'wrap', borderTop: 'none' }}>
        <span style={{ display: 'inline-flex', alignItems: 'center', gap: 6, fontWeight: 600, fontSize: 12.5 }}>
          <Icon name="radio" size={14} />
          {t('mongo.watchTitle', { db, coll: collection })}
        </span>

        <span className={`tag ${statusKind === 'listening' ? 'ok' : statusKind === 'error' ? 'danger' : 'warn'}`}>
          {statusKind === 'listening'
            ? t('mongo.watchListening', { target: `${db}.${collection}` })
            : statusKind === 'paused'
              ? t('mongo.watchPaused')
              : statusKind === 'timeout'
                ? t('mongo.watchTimeout')
                : statusKind === 'error'
                  ? t('mongo.watchError', { err: errMsg || '' })
                  : t('mongo.watchStopped')}
        </span>

        <div style={{ display: 'inline-flex', gap: 4 }}>
          {ALL_OPS.map((op) => {
            const on = selectedOps.includes(op);
            return (
              <button
                key={op}
                type="button"
                className={`btn sm ${on ? 'route' : 'ghost'}`}
                onClick={() => toggleOp(op)}
              >
                {op}
              </button>
            );
          })}
        </div>

        <input
          className="field mono"
          style={{ width: 220, height: 26, fontSize: 11.5 }}
          placeholder='{ "fullDocument.status": "paid" }'
          value={matchInput}
          onChange={(e) => setMatchInput(e.target.value)}
          onKeyDown={(e) => {
            if (e.key === 'Enter') {
              setMatchApplied(matchInput);
            }
          }}
        />
        <button
          type="button"
          className="btn sm"
          disabled={matchInput === matchApplied}
          onClick={() => setMatchApplied(matchInput)}
        >
          {t('mongo.fbApplyBtn')}
        </button>
        <span className="tag mono" style={{ fontSize: 11 }}>
          {events.length} / {MAX_RING_EVENTS}
        </span>

        <div style={{ marginLeft: 'auto', display: 'inline-flex', gap: 6 }}>
          {demoMode && (
            <button
              type="button"
              className="btn sm"
              onClick={() => appendEvents([buildDemoWatchEvent(demoSeqRef.current++, collection, selectedOps)])}
            >
              <Icon name="zap" size={12} />
              {t('mongo.watchSimulateEventBtn')}
            </button>
          )}
          <button
            type="button"
            className="btn sm"
            disabled={standaloneBlocked}
            onClick={() => {
              if (listening) {
                setListening(false);
                setStatusKind('paused');
              } else {
                if (matchInput !== matchApplied) {
                  setMatchApplied(matchInput);
                }
                setListening(true);
                setStatusKind('listening');
              }
            }}
          >
            {listening ? t('mongo.watchPauseBtn') : t('mongo.watchResumeBtn')}
          </button>
          <button
            type="button"
            className="btn sm"
            disabled={events.length === 0}
            onClick={() => {
              setEvents([]);
              setSelectedSeq(null);
            }}
          >
            {t('mongo.watchClearBtn')}
          </button>
          <button
            type="button"
            className="btn sm"
            disabled={events.length === 0}
            onClick={exportNdjson}
          >
            <Icon name="download" size={12} />
            {t('mongo.watchExportNdjsonBtn')}
          </button>
        </div>
      </div>

      {standaloneBlocked && (
        <div className="notice warn" style={{ margin: '8px 12px 0' }}>
          <Icon name="warning" size={14} />
          <span>{t('mongo.watchStandaloneBanner')}</span>
        </div>
      )}

      {demoMode && (
        <div className="notice" style={{ margin: '8px 12px 0', fontSize: 11.5 }}>
          <Icon name="info" size={13} />
          <span>{t('mongo.watchDemoNotice')}</span>
        </div>
      )}

      <div
        style={{
          flex: 1,
          minHeight: 0,
          display: 'grid',
          gridTemplateColumns: 'minmax(260px, 0.9fr) minmax(340px, 1.1fr)',
          gap: 10,
          padding: 12,
        }}
      >
        <div className="card" style={{ display: 'flex', flexDirection: 'column', minHeight: 0, padding: 8, overflow: 'auto' }}>
          {events.length === 0 ? (
            <div className="empty-state" style={{ flex: 1, minHeight: 160 }}>
              <span className="muted">{t('mongo.watchNoEvents')}</span>
            </div>
          ) : (
            <div style={{ display: 'flex', flexDirection: 'column', gap: 4 }}>
              {[...events].reverse().map((ev) => {
                const selected = activeEvent?.seq === ev.seq;
                return (
                  <button
                    key={ev.seq}
                    type="button"
                    onClick={() => setSelectedSeq(ev.seq)}
                    style={{
                      display: 'flex',
                      alignItems: 'center',
                      gap: 8,
                      textAlign: 'left',
                      padding: '6px 8px',
                      borderRadius: 6,
                      border: `1px solid ${selected ? 'var(--accent)' : 'var(--border)'}`,
                      background: selected ? 'var(--panel-2)' : 'transparent',
                      color: 'var(--text)',
                      cursor: 'pointer',
                    }}
                  >
                    <span className="mono muted" style={{ fontSize: 10.5, whiteSpace: 'nowrap' }}>
                      {formatWatchTimeMs(ev.timestampMs)}
                    </span>
                    <span className={opTagClass(ev.opType)} style={{ fontSize: 10.5 }}>
                      {ev.opType}
                    </span>
                    <span style={{ display: 'flex', flexDirection: 'column', minWidth: 0, flex: 1 }}>
                      <span className="mono" style={{ fontSize: 11.5, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>
                        {ev.docIdDisplay || ev.docIdEjson || ev.summary}
                      </span>
                      {ev.summary && (ev.docIdDisplay || ev.docIdEjson) && (
                        <span className="muted" style={{ fontSize: 10.5, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>
                          {ev.summary}
                        </span>
                      )}
                    </span>
                  </button>
                );
              })}
            </div>
          )}
        </div>

        <div className="card" style={{ display: 'flex', flexDirection: 'column', minHeight: 0, padding: 10 }}>
          {activeEvent ? (
            <>
              <div style={{ display: 'flex', alignItems: 'center', gap: 6, marginBottom: 8, flexWrap: 'wrap' }}>
                <button
                  type="button"
                  className={`btn sm ${detailTab === 'diff' ? 'route' : ''}`}
                  onClick={() => setDetailTab('diff')}
                >
                  {t('mongo.watchTabDiff')}
                </button>
                <button
                  type="button"
                  className={`btn sm ${detailTab === 'full' ? 'route' : ''}`}
                  onClick={() => setDetailTab('full')}
                >
                  {t('mongo.watchTabFullDoc')}
                </button>
                <button
                  type="button"
                  className={`btn sm ${detailTab === 'raw' ? 'route' : ''}`}
                  onClick={() => setDetailTab('raw')}
                >
                  {t('mongo.watchTabRawEjson')}
                </button>
                <div style={{ marginLeft: 'auto', display: 'inline-flex', gap: 6 }}>
                  {activeEvent.docIdEjson && (
                    <button
                      type="button"
                      className="btn sm primary"
                      onClick={() => {
                        const lit = formatWatchIdLiteral(activeEvent.docIdEjson);
                        onOpenSql(`${formatWatchCollAccessor(collection)}.find({ _id: ${lit} }).limit(1)`, `find · _id`, true);
                      }}
                    >
                      <Icon name="arrowUpRight" size={12} />
                      {t('mongo.watchOpenIdBtn')}
                    </button>
                  )}
                  <button
                    type="button"
                    className="btn sm"
                    onClick={() => onCopy(activeEvent.rawEventEjson, t('mongo.copiedCanonicalEjson'))}
                  >
                    <Icon name="copy" size={12} />
                    {t('mongo.copyEjson')}
                  </button>
                </div>
              </div>

              {(activeEvent.clusterTime || activeEvent.resumeToken) && (
                <div style={{ display: 'flex', gap: 6, flexWrap: 'wrap', marginBottom: 8 }}>
                  {activeEvent.clusterTime && (
                    <span className="tag mono" style={{ fontSize: 10.5 }}>
                      clusterTime: {activeEvent.clusterTime}
                    </span>
                  )}
                  {activeEvent.resumeToken && (
                    <span className="tag mono" style={{ fontSize: 10.5 }}>
                      resumeToken: {activeEvent.resumeToken}
                    </span>
                  )}
                </div>
              )}

              <div style={{ flex: 1, minHeight: 0, overflow: 'auto' }}>
                {detailTab === 'diff' && (
                  <div style={{ display: 'flex', flexDirection: 'column', gap: 8 }}>
                    {activeEvent.updatedFields && activeEvent.updatedFields.length > 0 && (
                      <div>
                        <div className="muted" style={{ fontSize: 11.5, marginBottom: 4 }}>
                          {t('mongo.watchUpdatedFieldsLabel')}
                        </div>
                        <div style={{ display: 'flex', gap: 4, flexWrap: 'wrap', marginBottom: 6 }}>
                          {activeEvent.updatedFields.map((f) => (
                            <span key={f} className="tag ok mono" style={{ fontSize: 10.5 }}>
                              + {f}
                            </span>
                          ))}
                        </div>
                        <pre className="mono" style={{ margin: 0, fontSize: 12 }}>
                          {activeEvent.updatedEjson || JSON.stringify(activeEvent.updatedFields, null, 2)}
                        </pre>
                      </div>
                    )}
                    {activeEvent.removedFields && activeEvent.removedFields.length > 0 && (
                      <div>
                        <div className="muted" style={{ fontSize: 11.5, marginBottom: 4 }}>
                          {t('mongo.watchRemovedFieldsLabel')}
                        </div>
                        <div style={{ display: 'flex', flexDirection: 'column', gap: 3 }}>
                          {activeEvent.removedFields.map((f) => (
                            <span
                              key={f}
                              className="mono"
                              style={{ fontSize: 12, color: 'var(--danger)', textDecoration: 'line-through' }}
                            >
                              - {f}
                            </span>
                          ))}
                        </div>
                      </div>
                    )}
                    {(!activeEvent.updatedFields || activeEvent.updatedFields.length === 0) &&
                      (!activeEvent.removedFields || activeEvent.removedFields.length === 0) && (
                        <pre className="mono" style={{ margin: 0, fontSize: 12 }}>
                          {activeEvent.fullDocumentEjson || activeEvent.rawEventEjson}
                        </pre>
                      )}
                  </div>
                )}

                {detailTab === 'full' && (
                  <pre className="mono" style={{ margin: 0, fontSize: 12 }}>
                    {activeEvent.fullDocumentEjson || '// fullDocument not present (e.g. delete event)'}
                  </pre>
                )}

                {detailTab === 'raw' && (
                  <pre className="mono" style={{ margin: 0, fontSize: 12 }}>
                    {activeEvent.rawEventEjson}
                  </pre>
                )}
              </div>
            </>
          ) : (
            <div className="empty-state" style={{ flex: 1, minHeight: 160 }}>
              <span className="muted">{t('mongo.watchNoEvents')}</span>
            </div>
          )}
        </div>
      </div>
    </div>
  );
}
