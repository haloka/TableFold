import { useCallback, useEffect, useMemo, useState } from 'react';
import { Icon } from './Icon';
import { type CatalogDiffResult, inspectCatalogDiff } from '../api/client';
import { useI18n } from '../i18n';

interface CatalogDiffModalProps {
  connId: string;
  connName: string;
  db: string;
  muted: boolean;
  onToggleMute: (muted: boolean) => void;
  onSync: () => Promise<void>;
  onDismiss: (fingerprint?: string) => void;
  onCopy: (text: string, what: string) => void;
  onClose: () => void;
}

export function CatalogDiffModal({
  connId,
  connName,
  db,
  muted,
  onToggleMute,
  onSync,
  onDismiss,
  onCopy,
  onClose,
}: CatalogDiffModalProps) {
  const { locale, t } = useI18n();
  const [diff, setDiff] = useState<CatalogDiffResult | null>(null);
  const [loading, setLoading] = useState(true);
  const [syncing, setSyncing] = useState(false);
  const [err, setErr] = useState<string | null>(null);
  const [filter, setFilter] = useState('');
  const [collapsed, setCollapsed] = useState<Set<string>>(() => new Set());

  const load = useCallback(async () => {
    setLoading(true);
    setErr(null);
    try {
      const res = await inspectCatalogDiff(connId, db);
      setDiff(res);
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
    } finally {
      setLoading(false);
    }
  }, [connId, db]);

  useEffect(() => {
    void load();
  }, [load]);

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') onClose();
    };
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  }, [onClose]);

  const q = filter.trim().toLowerCase();
  const filteredGroups = useMemo(() => {
    if (!diff) return [];
    if (!q) return diff.groups;
    return diff.groups
      .map((g) => {
        const hitGroup = g.groupKey.toLowerCase().includes(q) || g.displayName.toLowerCase().includes(q);
        const added = hitGroup ? g.added ?? [] : (g.added ?? []).filter((t) => t.toLowerCase().includes(q));
        const removed = hitGroup ? g.removed ?? [] : (g.removed ?? []).filter((t) => t.toLowerCase().includes(q));
        return { ...g, added, removed };
      })
      .filter((g) => (g.added?.length ?? 0) > 0 || (g.removed?.length ?? 0) > 0);
  }, [diff, q]);

  const handleSyncNow = async () => {
    setSyncing(true);
    try {
      await onSync();
      onClose();
    } finally {
      setSyncing(false);
    }
  };

  const copyManifest = () => {
    if (!diff) return;
    const lines: string[] = [
      t('explorer.diffManifestHeader', { conn: connName, db }),
      t('explorer.diffManifestCounts', {
        cached: diff.cachedCount,
        remote: diff.remoteCount,
        added: diff.addedTotal,
        removed: diff.removedTotal,
      }),
      '',
    ];
    for (const g of diff.groups) {
      lines.push(`## ${g.groupKey} (+${g.added?.length ?? 0} / -${g.removed?.length ?? 0})`);
      for (const tbl of g.added ?? []) lines.push(`+ ${tbl}`);
      for (const tbl of g.removed ?? []) lines.push(`- ${tbl}`);
      lines.push('');
    }
    onCopy(lines.join('\n'), t('explorer.diffCopiedManifest'));
  };

  const toggleGroup = (k: string) => {
    setCollapsed((prev) => {
      const next = new Set(prev);
      if (next.has(k)) next.delete(k);
      else next.add(k);
      return next;
    });
  };

  return (
    <div className="scrim" onMouseDown={(e) => e.target === e.currentTarget && onClose()}>
      <div className="dialog diff-dialog" role="dialog" aria-label={t('explorer.diffDialogTitle')}>
        <div className="modal-head">
          <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
            <Icon name="layers" size={16} style={{ color: 'var(--accent-text)' }} />
            <h2>
              {t('explorer.diffDialogTitle')} · <span className="mono">{connName} / {db}</span>
            </h2>
          </div>
          <div style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
            <button className="btn sm" onClick={() => void load()} disabled={loading}>
              <Icon name="refresh" size={12} />
              {t('explorer.diffRecompare')}
            </button>
            <button className="icon-btn" onClick={onClose} aria-label={t('explorer.diffClose')}>
              <Icon name="x" size={16} />
            </button>
          </div>
        </div>

        <div className="diff-body">
          {err && (
            <div className="notice error" style={{ marginBottom: 10 }}>
              <Icon name="error" size={14} />
              {err}
            </div>
          )}

          {loading && !diff && (
            <div className="muted" style={{ padding: '28px 0', textAlign: 'center' }}>
              {t('explorer.diffLoading')}
            </div>
          )}

          {diff && (
            <>
              <div className="diff-kpis">
                <div className="kpi">
                  <div className="kpi-label">{t('explorer.diffKpiCached')}</div>
                  <div className="kpi-value">{diff.cachedCount.toLocaleString(locale)}</div>
                </div>
                <div className="kpi">
                  <div className="kpi-label">{t('explorer.diffKpiRemote')}</div>
                  <div className="kpi-value">{diff.remoteCount.toLocaleString(locale)}</div>
                </div>
                <div className="kpi">
                  <div className="kpi-label">{t('explorer.diffKpiAdded')}</div>
                  <div className="kpi-value" style={{ color: diff.addedTotal > 0 ? 'var(--ok)' : undefined }}>
                    +{diff.addedTotal.toLocaleString(locale)}
                  </div>
                </div>
                <div className="kpi">
                  <div className="kpi-label">{t('explorer.diffKpiRemoved')}</div>
                  <div className="kpi-value" style={{ color: diff.removedTotal > 0 ? 'var(--danger)' : undefined }}>
                    -{diff.removedTotal.toLocaleString(locale)}
                  </div>
                </div>
              </div>

              <div className="diff-meta">
                <span>
                  {t('explorer.diffLastSynced', {
                    time: diff.lastSyncedAt ? `${diff.lastSyncedAt} UTC` : t('explorer.diffNotRecorded'),
                    ms: diff.durationMs,
                  })}
                </span>
                {diff.addedTotal + diff.removedTotal > 0 && (
                  <button className="btn sm" onClick={copyManifest}>
                    <Icon name="copy" size={12} />
                    {t('explorer.diffCopyManifest')}
                  </button>
                )}
              </div>

              {diff.addedTotal === 0 && diff.removedTotal === 0 ? (
                <div className="notice ok" style={{ marginTop: 8 }}>
                  <Icon name="check" size={14} />
                  {t('explorer.diffInSync')}
                </div>
              ) : (
                <>
                  <label className="side-filter" style={{ margin: '10px 0 8px' }}>
                    <Icon name="filter" size={14} />
                    <input
                      placeholder={t('explorer.diffFilterPlaceholder')}
                      value={filter}
                      onChange={(e) => setFilter(e.target.value)}
                    />
                  </label>

                  {diff.truncated && (
                    <div className="muted" style={{ fontSize: 12, marginBottom: 6 }}>
                      {t('explorer.diffTruncatedNote')}
                    </div>
                  )}

                  <div className="diff-groups">
                    {filteredGroups.map((g) => {
                      const isCollapsed = collapsed.has(g.groupKey);
                      const addN = g.added?.length ?? 0;
                      const remN = g.removed?.length ?? 0;
                      return (
                        <div key={g.groupKey} className="diff-group">
                          <div className="diff-group-head" onClick={() => toggleGroup(g.groupKey)}>
                            <Icon name={isCollapsed ? 'chevronRight' : 'chevronDown'} size={12} />
                            <span className="mono" style={{ fontWeight: 600 }}>
                              {g.groupKey}
                            </span>
                            {g.kind === 'rule' && <span className="tag rule">{t('explorer.tagRule')}</span>}
                            {g.kind === 'auto' && <span className="tag">{t('explorer.tagAuto')}</span>}
                            <span style={{ marginLeft: 'auto', display: 'flex', gap: 8, fontSize: 12 }}>
                              {addN > 0 && <span className="diff-badge-add">+{addN}</span>}
                              {remN > 0 && <span className="diff-badge-rem">-{remN}</span>}
                            </span>
                          </div>
                          {!isCollapsed && (
                            <div className="diff-items">
                              {(g.added ?? []).map((tbl) => (
                                <div key={`+${tbl}`} className="diff-item diff-added">
                                  <span className="diff-sign">+</span>
                                  <span className="mono">{tbl}</span>
                                </div>
                              ))}
                              {(g.removed ?? []).map((tbl) => (
                                <div key={`-${tbl}`} className="diff-item diff-removed">
                                  <span className="diff-sign">-</span>
                                  <span className="mono">{tbl}</span>
                                </div>
                              ))}
                            </div>
                          )}
                        </div>
                      );
                    })}
                    {filteredGroups.length === 0 && <div className="muted" style={{ padding: 14, textAlign: 'center' }}>{t('explorer.diffNoMatch')}</div>}
                  </div>
                </>
              )}
            </>
          )}
        </div>

        <div className="modal-foot" style={{ justifyContent: 'space-between', flexWrap: 'wrap', gap: 10 }}>
          <label style={{ display: 'inline-flex', alignItems: 'center', gap: 6, fontSize: 12.5, cursor: 'pointer' }}>
            <input type="checkbox" checked={muted} onChange={(e) => onToggleMute(e.target.checked)} />
            {t('explorer.diffMuteLabel', { db })}
          </label>
          <div style={{ display: 'flex', gap: 8 }}>
            <button
              className="btn"
              onClick={() => {
                onDismiss(diff?.remoteFingerprint);
                onClose();
              }}
            >
              {t('explorer.diffIgnoreBtn')}
            </button>
            <button className="btn primary" onClick={() => void handleSyncNow()} disabled={syncing}>
              <Icon name="refresh" size={13} />
              {syncing ? t('explorer.diffSyncingBtn') : t('explorer.diffSyncNowBtn')}
            </button>
          </div>
        </div>
      </div>
    </div>
  );
}
