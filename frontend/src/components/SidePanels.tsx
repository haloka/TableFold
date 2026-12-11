import { useEffect, useMemo, useState } from 'react';
import { Icon } from './Icon';
import { getSnippets } from '../lib/templates';
import type { Dialect } from '../api/client';
import type { ConnectionInfo } from '../demo/catalog';
import { useI18n } from '../i18n';
import type { CustomSnippet, HistoryEntry, SavedQuery } from '../types';

interface HistoryPanelProps {
  history: HistoryEntry[];
  onInsert: (sql: string) => void;
  onOpen: (entry: HistoryEntry) => void;
  onClear: () => void;
}

export function HistoryPanel({ history, onInsert, onOpen, onClear }: HistoryPanelProps) {
  const { locale, t } = useI18n();
  const [q, setQ] = useState('');
  const list = q ? history.filter((h) => h.sql.toLowerCase().includes(q.toLowerCase()) || h.connId.includes(q)) : history;
  return (
    <>
      <div className="side-head">
        <span className="side-title">{t('query.historyTitle')}</span>
        <button className="icon-btn sm" aria-label={t('query.clearHistory')} title={t('query.clearHistory')} onClick={onClear} disabled={history.length === 0}>
          <Icon name="x" size={14} />
        </button>
      </div>
      <label className="side-filter">
        <Icon name="search" size={14} />
        <input aria-label={t('query.searchHistoryAria')} placeholder={t('query.searchHistoryPlaceholder')} value={q} onChange={(e) => setQ(e.target.value)} />
      </label>
      <div className="list">
        {list.length === 0 && <div className="empty-state">{history.length ? t('query.historyNoMatch') : t('query.historyEmpty')}</div>}
        {list.map((h) => (
          <button key={h.id} className="list-item" onClick={() => onInsert(h.sql)} onDoubleClick={() => onOpen(h)} title={t('query.historyItemTitle')}>
            <span className="sql">{h.sql.replace(/\s+/g, ' ')}</span>
            <span className="meta">
              <Icon name={h.ok ? 'check' : 'error'} size={12} style={{ color: h.ok ? 'var(--ok)' : 'var(--danger)' }} />
              {new Date(h.at).toLocaleString(locale, { month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit' })}
              <span>{h.connId}</span>
              <span>{t('query.historyRows', { count: h.rows.toLocaleString(locale) })}</span>
              <span>{h.durationMs} ms</span>
            </span>
          </button>
        ))}
      </div>
      <div className="side-foot">{t('query.historyFooter')}</div>
    </>
  );
}

const HIDDEN_BUILTINS_KEY = 'tf.snippets.hiddenBuiltins';

function loadHiddenBuiltins(): string[] {
  try {
    const raw = localStorage.getItem(HIDDEN_BUILTINS_KEY);
    const parsed = raw ? JSON.parse(raw) : [];
    return Array.isArray(parsed) ? parsed.filter((x): x is string => typeof x === 'string') : [];
  } catch {
    return [];
  }
}

function saveHiddenBuiltins(ids: string[]) {
  try {
    localStorage.setItem(HIDDEN_BUILTINS_KEY, JSON.stringify(ids));
  } catch {
    // ignore
  }
}

function dialectMatches(itemDialect: string, activeDialect: Dialect): boolean {
  if (!itemDialect) return activeDialect !== 'mongodb' && activeDialect !== 'redis';
  if (itemDialect === activeDialect) return true;
  if (itemDialect === 'mysql' && (activeDialect === 'mariadb' || activeDialect === 'postgres' || activeDialect === 'sqlite')) {
    return true;
  }
  return false;
}

export interface SnippetEditDraft {
  id?: string;
  title: string;
  description: string;
  dialect: string;
  tags: string;
  body: string;
  isBuiltinOverride?: boolean;
}

interface SqlLibraryPanelProps {
  savedQueries: SavedQuery[];
  customSnippets: CustomSnippet[];
  connections: ConnectionInfo[];
  activeConnId: string;
  activeDb: string;
  dialect: Dialect;
  canSaveCurrentTab?: boolean;
  openSavedIds: ReadonlySet<string>;
  onOpenSavedQuery: (q: SavedQuery) => void;
  onInsertSql: (sql: string) => void;
  onOpenSnippetInTab: (title: string, body: string) => void;
  onSaveCurrentTab: () => void;
  onOpenLocalFile: () => void;
  onEditSavedQuery: (q: SavedQuery) => void;
  onTogglePinSavedQuery: (q: SavedQuery) => void;
  onExportSavedQuerySql: (q: SavedQuery) => void;
  onDeleteSavedQuery: (q: SavedQuery) => void;
  onNewSnippet: () => void;
  onEditSnippet: (draft: SnippetEditDraft) => void;
  onDeleteCustomSnippet: (s: CustomSnippet, isBuiltinReset: boolean) => void;
  onRequestHideBuiltin: (builtinId: string, title: string, onConfirm: () => void) => void;
}

const LIBRARY_TAB_KEY = 'tf.library.tab';

function loadLibraryTab(hasSaved: boolean): 'saved' | 'snippets' {
  try {
    const raw = localStorage.getItem(LIBRARY_TAB_KEY);
    if (raw === 'saved' || raw === 'snippets') return raw;
  } catch {
    // ignore
  }
  return hasSaved ? 'saved' : 'snippets';
}

export function SqlLibraryPanel({
  savedQueries,
  customSnippets,
  connections,
  activeConnId,
  activeDb: _activeDb,
  dialect,
  canSaveCurrentTab = true,
  openSavedIds,
  onOpenSavedQuery,
  onInsertSql,
  onOpenSnippetInTab,
  onSaveCurrentTab,
  onOpenLocalFile,
  onEditSavedQuery,
  onTogglePinSavedQuery,
  onExportSavedQuerySql,
  onDeleteSavedQuery,
  onNewSnippet,
  onEditSnippet,
  onDeleteCustomSnippet,
  onRequestHideBuiltin,
}: SqlLibraryPanelProps) {
  const { locale, t } = useI18n();
  const [tab, setTab] = useState<'saved' | 'snippets'>(() => loadLibraryTab(savedQueries.length > 0));
  const [search, setSearch] = useState('');
  const [savedScope, setSavedScope] = useState<'all' | 'conn' | 'pinned'>('all');
  const [snipScope, setSnipScope] = useState<'all' | 'dialect' | 'custom'>('all');
  const [hiddenBuiltins, setHiddenBuiltins] = useState<string[]>(loadHiddenBuiltins);

  useEffect(() => {
    saveHiddenBuiltins(hiddenBuiltins);
  }, [hiddenBuiltins]);

  useEffect(() => {
    try {
      if (!localStorage.getItem(LIBRARY_TAB_KEY) && savedQueries.length > 0) {
        setTab('saved');
      }
    } catch {
      // ignore
    }
  }, [savedQueries.length]);

  const pickTab = (next: 'saved' | 'snippets') => {
    setTab(next);
    try {
      localStorage.setItem(LIBRARY_TAB_KEY, next);
    } catch {
      // ignore
    }
  };

  const connNameOf = (cid: string) => connections.find((c) => c.id === cid)?.name ?? cid;

  const filteredSaved = useMemo(() => {
    const q = search.trim().toLowerCase();
    return savedQueries.filter((item) => {
      if (savedScope === 'conn' && item.connId && item.connId !== activeConnId) return false;
      if (savedScope === 'pinned' && !item.pinned) return false;
      if (!q) return true;
      return (
        item.title.toLowerCase().includes(q) ||
        item.description.toLowerCase().includes(q) ||
        item.sql.toLowerCase().includes(q) ||
        item.db.toLowerCase().includes(q)
      );
    });
  }, [savedQueries, savedScope, activeConnId, search]);

  const mergedSnippets = useMemo(() => {
    const overrideMap = new Map<string, CustomSnippet>();
    const pureCustom: CustomSnippet[] = [];
    for (const s of customSnippets) {
      if (s.id.startsWith('builtin:')) {
        overrideMap.set(s.id.slice('builtin:'.length), s);
      } else {
        pureCustom.push(s);
      }
    }

    const hiddenSet = new Set(hiddenBuiltins);
    const builtins: {
      key: string;
      builtinId: string;
      title: string;
      description: string;
      dialect: string;
      tags: string;
      body: string;
      kind: 'builtin' | 'builtin-modified';
      overrideRec?: CustomSnippet;
    }[] = [];

    const seenBuiltin = new Set<string>();
    const dialectBuckets: { d: Dialect; storedDialect: string }[] = [
      { d: 'mysql', storedDialect: 'mysql' },
      { d: 'mongodb', storedDialect: 'mongodb' },
      { d: 'redis', storedDialect: 'redis' },
    ];
    for (const bucket of dialectBuckets) {
      for (const b of getSnippets(bucket.d)) {
        if (seenBuiltin.has(b.id) || hiddenSet.has(b.id)) continue;
        seenBuiltin.add(b.id);
        const ov = overrideMap.get(b.id);
        if (ov) {
          builtins.push({
            key: ov.id,
            builtinId: b.id,
            title: ov.title,
            description: ov.description,
            dialect: ov.dialect,
            tags: ov.tags,
            body: ov.body,
            kind: 'builtin-modified',
            overrideRec: ov,
          });
        } else {
          builtins.push({
            key: `builtin:${b.id}`,
            builtinId: b.id,
            title: b.title,
            description: b.description,
            dialect: bucket.storedDialect,
            tags: '',
            body: b.body,
            kind: 'builtin',
          });
        }
      }
    }

    const customItems = pureCustom.map((s) => ({
      key: s.id,
      builtinId: '',
      title: s.title,
      description: s.description,
      dialect: s.dialect,
      tags: s.tags,
      body: s.body,
      kind: 'custom' as const,
      overrideRec: s,
    }));

    const all = [...customItems, ...builtins];
    const q = search.trim().toLowerCase();
    return all.filter((item) => {
      if (snipScope === 'custom' && item.kind === 'builtin') return false;
      if (snipScope === 'dialect' && !dialectMatches(item.dialect, dialect)) return false;
      if (!q) return true;
      return (
        item.title.toLowerCase().includes(q) ||
        item.description.toLowerCase().includes(q) ||
        item.tags.toLowerCase().includes(q) ||
        item.body.toLowerCase().includes(q)
      );
    });
  }, [customSnippets, hiddenBuiltins, search, snipScope, dialect, locale]);

  const totalSnippetsCount = useMemo(() => {
    const hiddenSet = new Set(hiddenBuiltins);
    const pureCustomCount = customSnippets.filter((s) => !s.id.startsWith('builtin:')).length;
    const seen = new Set<string>();
    for (const d of ['mysql', 'mongodb', 'redis'] as const) {
      for (const b of getSnippets(d)) {
        if (!hiddenSet.has(b.id)) seen.add(b.id);
      }
    }
    return pureCustomCount + seen.size;
  }, [customSnippets, hiddenBuiltins]);

  return (
    <>
      <div className="side-head">
        <span className="side-title">{t('query.sqlLibraryTitle')}</span>
        <div style={{ display: 'flex', alignItems: 'center', gap: 4 }}>
          <button type="button" className="btn sm ghost" onClick={onOpenLocalFile} title={t('query.openLocalSqlMenu')}>
            <Icon name="file" size={13} />
            {t('query.openSqlFileBtn')}
          </button>
          <button
            type="button"
            className="btn sm primary"
            disabled={tab === 'saved' && !canSaveCurrentTab}
            title={tab === 'saved' && !canSaveCurrentTab ? t('query.saveCurrentTabDisabledTip') : undefined}
            onClick={() => (tab === 'saved' ? onSaveCurrentTab() : onNewSnippet())}
          >
            <Icon name="plus" size={13} />
            {tab === 'saved' ? t('query.saveCurrentTabBtn') : t('query.newSnippetBtn')}
          </button>
        </div>
      </div>

      <div className="lib-seg" role="tablist" aria-label={t('query.sqlLibraryTitle')}>
        <button
          type="button"
          role="tab"
          aria-selected={tab === 'saved'}
          className={`lib-seg-btn ${tab === 'saved' ? 'active' : ''}`}
          onClick={() => pickTab('saved')}
        >
          <span>{t('query.tabSavedQueries')}</span>
          <span className="lib-seg-count">{savedQueries.length}</span>
        </button>
        <button
          type="button"
          role="tab"
          aria-selected={tab === 'snippets'}
          className={`lib-seg-btn ${tab === 'snippets' ? 'active' : ''}`}
          onClick={() => pickTab('snippets')}
        >
          <span>{t('query.tabSnippets')}</span>
          <span className="lib-seg-count">{totalSnippetsCount}</span>
        </button>
      </div>

      <label className="side-filter">
        <Icon name="search" size={14} />
        <input
          aria-label={t('query.searchLibraryAria')}
          placeholder={t('query.searchLibraryPlaceholder')}
          value={search}
          onChange={(e) => setSearch(e.target.value)}
        />
        {search && (
          <button type="button" className="icon-btn sm" onClick={() => setSearch('')} aria-label="Clear">
            <Icon name="x" size={12} />
          </button>
        )}
      </label>

      {tab === 'saved' ? (
        <div className="lib-pills">
          <button type="button" className={`lib-pill ${savedScope === 'all' ? 'active' : ''}`} onClick={() => setSavedScope('all')}>
            {t('query.filterAll')}
          </button>
          <button type="button" className={`lib-pill ${savedScope === 'conn' ? 'active' : ''}`} onClick={() => setSavedScope('conn')}>
            {t('query.filterCurrentConn')}
          </button>
          <button type="button" className={`lib-pill ${savedScope === 'pinned' ? 'active' : ''}`} onClick={() => setSavedScope('pinned')}>
            {t('query.filterPinned')}
          </button>
        </div>
      ) : (
        <div className="lib-pills">
          <button type="button" className={`lib-pill ${snipScope === 'all' ? 'active' : ''}`} onClick={() => setSnipScope('all')}>
            {t('query.filterAll')}
          </button>
          <button type="button" className={`lib-pill ${snipScope === 'dialect' ? 'active' : ''}`} onClick={() => setSnipScope('dialect')}>
            {t('query.filterCurrentDialect')}
          </button>
          <button type="button" className={`lib-pill ${snipScope === 'custom' ? 'active' : ''}`} onClick={() => setSnipScope('custom')}>
            {t('query.filterCustom')}
          </button>
        </div>
      )}

      <div className="list" role="list">
        {tab === 'saved' ? (
          <>
            {filteredSaved.length === 0 && (
              <div className="empty-state" style={{ padding: '24px 12px' }}>
                <div className="big">{savedQueries.length === 0 ? t('query.savedEmptyTitle') : t('query.savedNoMatch')}</div>
                {savedQueries.length === 0 && (
                  <>
                    <div style={{ fontSize: 12, lineHeight: 1.5 }}>{t('query.savedEmptyDesc')}</div>
                    <button
                      type="button"
                      className="btn sm primary"
                      style={{ marginTop: 6 }}
                      disabled={!canSaveCurrentTab}
                      title={!canSaveCurrentTab ? t('query.saveCurrentTabDisabledTip') : undefined}
                      onClick={onSaveCurrentTab}
                    >
                      <Icon name="save" size={13} />
                      {t('query.saveCurrentTabBtn')}
                    </button>
                  </>
                )}
              </div>
            )}
            {filteredSaved.map((item) => {
              const isOpen = openSavedIds.has(item.id);
              return (
                <div
                  key={item.id}
                  role="listitem"
                  tabIndex={0}
                  className={`lib-item ${isOpen ? 'open' : ''}`}
                  onClick={() => onOpenSavedQuery(item)}
                  onKeyDown={(e) => {
                    if (e.key === 'Enter' || e.key === ' ') {
                      e.preventDefault();
                      onOpenSavedQuery(item);
                    }
                  }}
                >
                  <div className="lib-item-top">
                    {item.pinned && <Icon name="pin" size={12} style={{ color: 'var(--warn)', flex: 'none' }} />}
                    <span className="lib-item-title">{item.title}</span>
                    {isOpen && <span className="lib-badge accent">{t('query.badgeOpen')}</span>}
                    <div className="lib-item-actions" onClick={(e) => e.stopPropagation()}>
                      <button
                        type="button"
                        className="icon-btn sm"
                        title={t('query.actionInsert')}
                        aria-label={t('query.actionInsert')}
                        onClick={() => onInsertSql(item.sql)}
                      >
                        <Icon name="plus" size={12} />
                      </button>
                      <button
                        type="button"
                        className="icon-btn sm"
                        title={item.pinned ? t('query.actionUnpin') : t('query.actionPin')}
                        aria-label={item.pinned ? t('query.actionUnpin') : t('query.actionPin')}
                        onClick={() => onTogglePinSavedQuery(item)}
                      >
                        <Icon name="pin" size={12} style={{ color: item.pinned ? 'var(--warn)' : undefined }} />
                      </button>
                      <button
                        type="button"
                        className="icon-btn sm"
                        title={t('query.actionEdit')}
                        aria-label={t('query.actionEdit')}
                        onClick={() => onEditSavedQuery(item)}
                      >
                        <Icon name="pencil" size={12} />
                      </button>
                      <button
                        type="button"
                        className="icon-btn sm"
                        title={t('query.actionExportSql')}
                        aria-label={t('query.actionExportSql')}
                        onClick={() => onExportSavedQuerySql(item)}
                      >
                        <Icon name="download" size={12} />
                      </button>
                      <button
                        type="button"
                        className="icon-btn sm"
                        title={t('query.actionDelete')}
                        aria-label={t('query.actionDelete')}
                        onClick={() => onDeleteSavedQuery(item)}
                      >
                        <Icon name="trash" size={12} />
                      </button>
                    </div>
                  </div>
                  <div className="lib-item-sql">{item.sql.replace(/\s+/g, ' ').trim()}</div>
                  <div className="lib-item-meta">
                    <span className="lib-badge">{item.dialect.toUpperCase()}</span>
                    {item.connId ? (
                      <span>
                        {connNameOf(item.connId)}
                        {item.db ? ` / ${item.db}` : ''}
                      </span>
                    ) : (
                      <span>{t('query.badgeUniversal')}</span>
                    )}
                    {item.description && <span>· {item.description}</span>}
                  </div>
                </div>
              );
            })}
          </>
        ) : (
          <>
            {mergedSnippets.length === 0 && <div className="empty-state">{t('query.snippetsNoMatch')}</div>}
            {mergedSnippets.map((item) => (
              <div
                key={item.key}
                role="listitem"
                tabIndex={0}
                className="lib-item"
                title={item.body}
                onClick={() => onInsertSql(item.body)}
                onDoubleClick={() => onOpenSnippetInTab(item.title, item.body)}
                onKeyDown={(e) => {
                  if (e.key === 'Enter' || e.key === ' ') {
                    e.preventDefault();
                    onInsertSql(item.body);
                  }
                }}
              >
                <div className="lib-item-top">
                  <span className="lib-item-title">{item.title}</span>
                  {item.kind === 'custom' && <span className="lib-badge accent">{t('query.badgeCustom')}</span>}
                  {item.kind === 'builtin-modified' && <span className="lib-badge warn">{t('query.badgeModified')}</span>}
                  <div className="lib-item-actions" onClick={(e) => e.stopPropagation()}>
                    <button
                      type="button"
                      className="icon-btn sm"
                      title={t('query.actionOpenTab')}
                      aria-label={t('query.actionOpenTab')}
                      onClick={() => onOpenSnippetInTab(item.title, item.body)}
                    >
                      <Icon name="external" size={12} />
                    </button>
                    <button
                      type="button"
                      className="icon-btn sm"
                      title={t('query.actionEdit')}
                      aria-label={t('query.actionEdit')}
                      onClick={() =>
                        onEditSnippet({
                          id: item.kind === 'custom' ? item.overrideRec!.id : `builtin:${item.builtinId}`,
                          title: item.title,
                          description: item.description,
                          dialect: item.dialect,
                          tags: item.tags,
                          body: item.body,
                          isBuiltinOverride: item.kind !== 'custom',
                        })
                      }
                    >
                      <Icon name="pencil" size={12} />
                    </button>
                    {item.kind === 'builtin-modified' ? (
                      <button
                        type="button"
                        className="icon-btn sm"
                        title={t('query.actionResetBuiltin')}
                        aria-label={t('query.actionResetBuiltin')}
                        onClick={() => onDeleteCustomSnippet(item.overrideRec!, true)}
                      >
                        <Icon name="refresh" size={12} />
                      </button>
                    ) : item.kind === 'custom' ? (
                      <button
                        type="button"
                        className="icon-btn sm"
                        title={t('query.actionDelete')}
                        aria-label={t('query.actionDelete')}
                        onClick={() => onDeleteCustomSnippet(item.overrideRec!, false)}
                      >
                        <Icon name="trash" size={12} />
                      </button>
                    ) : (
                      <button
                        type="button"
                        className="icon-btn sm"
                        title={t('query.actionDelete')}
                        aria-label={t('query.actionDelete')}
                        onClick={() =>
                          onRequestHideBuiltin(item.builtinId, item.title, () =>
                            setHiddenBuiltins((prev) => Array.from(new Set([...prev, item.builtinId])))
                          )
                        }
                      >
                        <Icon name="trash" size={12} />
                      </button>
                    )}
                  </div>
                </div>
                {item.description && <div className="lib-item-meta">{item.description}</div>}
                <div className="lib-item-sql">{item.body.replace(/\s+/g, ' ').trim()}</div>
                <div className="lib-item-meta">
                  <span className="lib-badge">{item.dialect ? item.dialect.toUpperCase() : t('query.badgeUniversal')}</span>
                  {item.kind === 'builtin' && <span>{t('query.badgeBuiltin')}</span>}
                  {item.tags && <span>{item.tags}</span>}
                </div>
              </div>
            ))}
          </>
        )}
      </div>

      <div className="side-foot" style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 8 }}>
        <span>{tab === 'saved' ? t('query.librarySavedFooter') : t('query.librarySnippetsFooter')}</span>
        {tab === 'snippets' && hiddenBuiltins.length > 0 && (
          <button
            type="button"
            className="btn sm ghost"
            style={{ height: 20, fontSize: 11, padding: '0 6px' }}
            onClick={() => setHiddenBuiltins([])}
          >
            {t('query.restoreHiddenBuiltins', { count: hiddenBuiltins.length })}
          </button>
        )}
      </div>
    </>
  );
}
