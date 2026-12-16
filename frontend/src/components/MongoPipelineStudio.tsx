import { useCallback, useEffect, useState } from 'react';
import { useI18n } from '../i18n';
import { formatMongoCollRef } from '../lib/mongoHelpers';
import { Icon } from './Icon';
import { MongoBsonTree } from './MongoBsonTree';
import {
  type MongoPipelinePreviewResult,
  type MongoPipelineStage,
  mongoFormatPipelineBackend,
  mongoParsePipelineBackend,
  mongoPipelinePreviewBackend,
} from '../api/client';
import type { ConnectionInfo, GroupInfo } from '../demo/catalog';

interface MongoPipelineStudioProps {
  conn: ConnectionInfo;
  db: string;
  groups: GroupInfo[];
  demoMode: boolean;
  initialCode: string;
  onDraftChange?: (code: string) => void;
  onSyncCode: (code: string) => void;
  onRunFull: (code: string) => void;
  onExplain: (code: string) => void;
  onCopy: (text: string, what: string) => void;
}

function formatLocalMongoPipeline(collection: string, stages: MongoPipelineStage[]): string {
  const lines = stages.map((st, idx) => {
    const comma = idx === stages.length - 1 ? '' : ',';
    return st.enabled ? `  { ${st.op}: ${st.body} }${comma}` : `  /* @tf-disabled { ${st.op}: ${st.body} } */`;
  });
  return `${formatMongoCollRef(collection)}.aggregate([\n${lines.join('\n')}\n])\n`;
}

const STAGE_OPS = ['$match', '$project', '$group', '$unwind', '$sort', '$limit', '$skip', '$lookup', '$addFields', '$set', '$count', '$out', '$merge'];

const DEFAULT_STAGES: MongoPipelineStage[] = [
  { id: 'st-1', op: '$match', body: '{ status: "PAID" }', enabled: true },
  { id: 'st-2', op: '$unwind', body: '"$items"', enabled: true },
  { id: 'st-3', op: '$group', body: '{ _id: "$vipTier", total: { $sum: "$amount" }, cnt: { $sum: 1 } }', enabled: true },
  { id: 'st-4', op: '$sort', body: '{ total: -1 }', enabled: false },
];

export function MongoPipelineStudio({
  conn,
  db,
  groups,
  demoMode,
  initialCode,
  onDraftChange,
  onSyncCode,
  onRunFull,
  onExplain,
  onCopy,
}: MongoPipelineStudioProps) {
  const { t, locale } = useI18n();
  const defaultColl = groups[0]?.templateName || groups[0]?.key.replace(/^@/, '') || 'orders';
  const [collection, setCollection] = useState(defaultColl);
  const [stages, setStages] = useState<MongoPipelineStage[]>(DEFAULT_STAGES);
  const [selectedIdx, setSelectedIdx] = useState(0);
  const [inputSample, setInputSample] = useState(true);
  const [loading, setLoading] = useState(false);
  const [errMsg, setErrMsg] = useState<string | null>(null);
  const [preview, setPreview] = useState<MongoPipelinePreviewResult | null>(null);

  useEffect(() => {
    if (!initialCode.trim() || !/\.aggregate\s*\(/i.test(initialCode)) return;
    if (demoMode) {
      const mGet = initialCode.match(/db\s*\.\s*getCollection\(\s*(['"])((?:\\.|(?!\1).)*)\1\s*\)\s*\.\s*aggregate/);
      const mDot = initialCode.match(/db\s*\.\s*([A-Za-z_]\w*)\s*\.\s*aggregate/);
      if (mGet?.[2]) setCollection(mGet[2]);
      else if (mDot?.[1]) setCollection(mDot[1]);
      return;
    }
    let live = true;
    mongoParsePipelineBackend(db || 'app', initialCode)
      .then((res) => {
        if (!live) return;
        if (res.collection) setCollection(res.collection);
        if (res.stages?.length) {
          setStages(res.stages);
          setSelectedIdx(Math.min(selectedIdx, res.stages.length - 1));
        }
      })
      .catch(() => {
        // Keep current cards when editor does not contain a valid aggregate() yet
      });
    return () => {
      live = false;
    };
  }, [initialCode, db, demoMode]);

  const runPreview = useCallback(
    async (upToIndex: number, curStages = stages, curColl = collection, curSample = inputSample) => {
      if (!curStages.length) return;
      setSelectedIdx(upToIndex);
      setLoading(true);
      setErrMsg(null);
      try {
        if (demoMode) {
          const skipped = curStages
            .slice(0, upToIndex + 1)
            .filter((s) => s.enabled && (s.op === '$out' || s.op === '$merge'))
            .map((s, i) => `#${i + 1} ${s.op}`);
          const demoDocs = [
            JSON.stringify({ _id: 'BLACK_VIP', total: { $numberDecimal: '98420.50' }, cnt: { $numberLong: '1204' } }),
            JSON.stringify({ _id: 'GOLD', total: { $numberDecimal: '31205.00' }, cnt: { $numberLong: '4890' } }),
            JSON.stringify({ _id: 'STANDARD', total: { $numberDecimal: '14990.20' }, cnt: { $numberLong: '9120' } }),
          ];
          setPreview({
            docsEjson: demoDocs,
            columns: [],
            rows: [],
            inputFields: ['_id', 'userId', 'vipTier', 'amount', 'status'],
            outputFields: upToIndex >= 2 ? ['_id', 'total', 'cnt'] : ['_id', 'userId', 'vipTier', 'amount', 'status'],
            skippedStages: skipped,
            durationMs: 18,
            sampledInput: curSample,
          });
          return;
        }
        const res = await mongoPipelinePreviewBackend({
          connId: conn.id,
          db: db || 'app',
          collection: curColl,
          stages: curStages,
          upTo: upToIndex,
          inputSample: curSample,
          limit: 20,
        });
        setPreview(res);
      } catch (e) {
        setErrMsg(e instanceof Error ? e.message : String(e));
      } finally {
        setLoading(false);
      }
    },
    [conn.id, db, demoMode, stages, collection, inputSample]
  );

  useEffect(() => {
    void runPreview(Math.min(selectedIdx, Math.max(0, stages.length - 1)));
  }, []);

  const buildCodeText = async (): Promise<string> => {
    if (!demoMode) {
      try {
        return await mongoFormatPipelineBackend(collection, stages);
      } catch {
        // Fallback local formatter
      }
    }
    return formatLocalMongoPipeline(collection, stages);
  };

  const moveStage = (idx: number, dir: -1 | 1) => {
    const nextIdx = idx + dir;
    if (nextIdx < 0 || nextIdx >= stages.length) return;
    const copy = [...stages];
    const [item] = copy.splice(idx, 1);
    copy.splice(nextIdx, 0, item);
    setStages(copy);
    setSelectedIdx(nextIdx);
    onDraftChange?.(formatLocalMongoPipeline(collection, copy));
  };

  const updateStage = (idx: number, patch: Partial<MongoPipelineStage>) => {
    setStages((prev) => {
      const next = prev.map((s, i) => (i === idx ? { ...s, ...patch } : s));
      onDraftChange?.(formatLocalMongoPipeline(collection, next));
      return next;
    });
  };

  const addStage = () => {
    const next = [...stages, { id: `st-${Date.now()}`, op: '$limit', body: '20', enabled: true }];
    setStages(next);
    setSelectedIdx(next.length - 1);
    onDraftChange?.(formatLocalMongoPipeline(collection, next));
  };

  const hasWriteStage = stages.some((s) => s.enabled && (s.op === '$out' || s.op === '$merge'));

  return (
    <div style={{ display: 'flex', flexDirection: 'column', flex: 1, minHeight: 0, gap: 8, padding: 10 }}>
      <div className="toolbar" style={{ flexWrap: 'wrap', gap: 8, padding: '6px 10px', borderRadius: 6, background: 'var(--bg-elev)', border: '1px solid var(--border)' }}>
        <label style={{ display: 'inline-flex', alignItems: 'center', gap: 6, fontSize: 12 }}>
          <span>{t('mongo.collectionLabel')}</span>
          <select
            className="select mono"
            value={collection}
            onChange={(e) => {
              const nextColl = e.target.value;
              setCollection(nextColl);
              onDraftChange?.(formatLocalMongoPipeline(nextColl, stages));
            }}
          >
            {groups.map((g) => {
              const name = g.templateName || g.key.replace(/^@/, '');
              return (
                <option key={g.key} value={name}>
                  {name}
                </option>
              );
            })}
            {!groups.some((g) => (g.templateName || g.key.replace(/^@/, '')) === collection) && (
              <option value={collection}>{collection}</option>
            )}
          </select>
        </label>

        <label className="check-row" style={{ margin: 0, fontSize: 12 }}>
          <input
            type="checkbox"
            checked={inputSample}
            onChange={(e) => {
              setInputSample(e.target.checked);
              void runPreview(selectedIdx, stages, collection, e.target.checked);
            }}
          />
          <span>{t('mongo.sampleInputLabel')}</span>
        </label>

        <div style={{ marginLeft: 'auto', display: 'flex', gap: 6 }}>
          <button
            type="button"
            className="btn sm"
            onClick={() => void buildCodeText().then((code) => onSyncCode(code))}
          >
            {t('mongo.syncToEditorBtn')}
          </button>
          <button
            type="button"
            className="btn sm"
            onClick={() => void buildCodeText().then((code) => onExplain(code))}
          >
            <Icon name="plan" size={13} />
            {t('mongo.explainBtn')}
          </button>
          <button
            type="button"
            className="btn sm primary"
            onClick={() => void buildCodeText().then((code) => onRunFull(code))}
          >
            <Icon name="play" size={13} />
            {t('mongo.runFullPipelineBtn')}
          </button>
        </div>
      </div>

      <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(min(280px, 100%), 1fr))', gap: 10, flex: 1, minHeight: 0 }}>
        <div className="card" style={{ display: 'flex', flexDirection: 'column', gap: 8, overflow: 'auto', padding: 10, minWidth: 0 }}>
          <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between' }}>
            <span style={{ fontWeight: 600, fontSize: 12.5 }}>{t('mongo.stageListHeader')}</span>
            <button type="button" className="btn sm" onClick={addStage}>
              <Icon name="plus" size={12} />
              {t('mongo.addStageBtn')}
            </button>
          </div>

          {stages.map((st, idx) => {
            const active = idx === selectedIdx;
            const isWrite = st.op === '$out' || st.op === '$merge';
            return (
              <div
                key={st.id}
                onClick={() => setSelectedIdx(idx)}
                style={{
                  border: `1px solid ${active ? 'var(--accent)' : 'var(--border)'}`,
                  background: active ? 'var(--bg-soft)' : 'var(--bg)',
                  borderRadius: 6,
                  padding: 8,
                  opacity: st.enabled ? 1 : 0.6,
                  display: 'flex',
                  flexDirection: 'column',
                  gap: 6,
                }}
              >
                <div style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
                  <input
                    type="checkbox"
                    checked={st.enabled}
                    onChange={(e) => updateStage(idx, { enabled: e.target.checked })}
                    onClick={(e) => e.stopPropagation()}
                  />
                  <span className="mono" style={{ fontSize: 11.5, color: 'var(--muted)' }}>
                    #{idx + 1}
                  </span>
                  <select
                    className="select mono"
                    style={{ fontSize: 12, padding: '2px 6px' }}
                    value={st.op}
                    onChange={(e) => updateStage(idx, { op: e.target.value })}
                    onClick={(e) => e.stopPropagation()}
                  >
                    {STAGE_OPS.map((op) => (
                      <option key={op} value={op}>
                        {op}
                      </option>
                    ))}
                  </select>
                  {isWrite && <span className="chip warn">{t('mongo.writeStageBadge')}</span>}
                  {active && <span className="chip blue">{t('mongo.previewingBadge')}</span>}
                  <span style={{ marginLeft: 'auto', display: 'inline-flex', gap: 3 }}>
                    <button
                      type="button"
                      className="btn sm"
                      onClick={(e) => {
                        e.stopPropagation();
                        void runPreview(idx);
                      }}
                    >
                      {t('mongo.previewToBtn', { index: idx + 1 })}
                    </button>
                    <button
                      type="button"
                      className="icon-btn sm"
                      disabled={idx === 0}
                      onClick={(e) => {
                        e.stopPropagation();
                        moveStage(idx, -1);
                      }}
                      title={t('mongo.moveUpTitle')}
                    >
                      ↑
                    </button>
                    <button
                      type="button"
                      className="icon-btn sm"
                      disabled={idx === stages.length - 1}
                      onClick={(e) => {
                        e.stopPropagation();
                        moveStage(idx, 1);
                      }}
                      title={t('mongo.moveDownTitle')}
                    >
                      ↓
                    </button>
                    <button
                      type="button"
                      className="icon-btn sm"
                      onClick={(e) => {
                        e.stopPropagation();
                        setStages((prev) => {
                          const next = prev.filter((_, i) => i !== idx);
                          onDraftChange?.(formatLocalMongoPipeline(collection, next));
                          return next;
                        });
                      }}
                      title={t('mongo.deleteTitle')}
                    >
                      <Icon name="x" size={12} />
                    </button>
                  </span>
                </div>
                <textarea
                  className="field mono"
                  rows={2}
                  style={{ fontSize: 12, resize: 'vertical' }}
                  value={st.body}
                  onChange={(e) => updateStage(idx, { body: e.target.value })}
                  onClick={(e) => e.stopPropagation()}
                />
              </div>
            );
          })}

          {hasWriteStage && (
            <div className="notice" style={{ marginTop: 'auto', fontSize: 11.5 }}>
              <Icon name="warning" size={13} style={{ color: 'var(--warn)' }} />
              <span>{t('mongo.writeStageNotice')}</span>
            </div>
          )}
        </div>

        <div className="card" style={{ display: 'flex', flexDirection: 'column', gap: 8, minHeight: 0, padding: 10, minWidth: 0 }}>
          <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between' }}>
            <span style={{ fontWeight: 600, fontSize: 12.5 }}>
              {t('mongo.stagePreviewTitle', { index: selectedIdx + 1, op: stages[selectedIdx]?.op ?? '' })}
              {preview ? t('mongo.stagePreviewStats', { count: preview.docsEjson.length.toLocaleString(locale), ms: preview.durationMs }) : ''}
            </span>
            <button type="button" className="btn sm" disabled={loading} onClick={() => void runPreview(selectedIdx)}>
              {loading ? t('mongo.samplingBtn') : t('mongo.refreshPreviewBtn')}
            </button>
          </div>

          {preview && (
            <div className="muted mono" style={{ fontSize: 11 }}>
              {t('mongo.fieldFlowSummary', {
                input: preview.inputFields.join(' · ') || '—',
                output: preview.outputFields.join(' · ') || '—',
              })}
            </div>
          )}
          {preview?.skippedStages && preview.skippedStages.length > 0 && (
            <div className="notice" style={{ fontSize: 11.5 }}>
              <Icon name="warning" size={13} style={{ color: 'var(--warn)' }} />
              <span>{t('mongo.skippedWriteStagesNotice', { stages: preview.skippedStages.join(', ') })}</span>
            </div>
          )}
          {errMsg && (
            <div className="notice error" style={{ fontSize: 12 }}>
              <Icon name="error" size={13} />
              <span>{errMsg}</span>
            </div>
          )}

          <div style={{ flex: 1, minHeight: 0, display: 'flex', flexDirection: 'column', border: '1px solid var(--border)', borderRadius: 6 }}>
            <MongoBsonTree docsEjson={preview?.docsEjson ?? []} readOnly onCopy={onCopy} />
          </div>
        </div>
      </div>
    </div>
  );
}
