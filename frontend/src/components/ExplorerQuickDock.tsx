import { useMemo, useState } from 'react';
import { Icon } from './Icon';
import { getSnippets } from '../lib/templates';
import type { Dialect } from '../api/client';
import type { RecentTable } from './QuickOpen';
import { useI18n } from '../i18n';
import type { CustomSnippet, SavedQuery } from '../types';

interface ExplorerQuickDockProps {
  activeConnId: string;
  activeDb: string;
  dialect: Dialect;
  savedQueries: SavedQuery[];
  customSnippets: CustomSnippet[];
  recentTables: RecentTable[];
  onOpenSavedQuery: (q: SavedQuery) => void;
  onSelectRecentTable: (connId: string, db: string, groupKey: string) => void;
  onInsertSnippet: (sql: string) => void;
  onOpenFullLibrary: () => void;
}

export function ExplorerQuickDock({
  activeConnId,
  activeDb,
  dialect,
  savedQueries,
  customSnippets,
  recentTables,
  onOpenSavedQuery,
  onSelectRecentTable,
  onInsertSnippet,
  onOpenFullLibrary,
}: ExplorerQuickDockProps) {
  const { t } = useI18n();
  const [tab, setTab] = useState<'quick' | 'snippets'>('quick');
  const [collapsed, setCollapsed] = useState<boolean>(() => {
    try {
      return localStorage.getItem('tf.quickDockCollapsed') === '1';
    } catch {
      return false;
    }
  });

  const toggleCollapsed = () => {
    setCollapsed((v) => {
      const next = !v;
      try {
        localStorage.setItem('tf.quickDockCollapsed', next ? '1' : '0');
      } catch {
        // ignore
      }
      return next;
    });
  };

  const quickQueries = useMemo(() => {
    const sorted = [...savedQueries].sort((a, b) => {
      const aMatch = a.connId === activeConnId ? 1 : 0;
      const bMatch = b.connId === activeConnId ? 1 : 0;
      if (a.pinned !== b.pinned) return a.pinned ? -1 : 1;
      if (aMatch !== bMatch) return bMatch - aMatch;
      return String(b.updatedAt || '').localeCompare(String(a.updatedAt || ''));
    });
    return sorted.slice(0, 4);
  }, [savedQueries, activeConnId]);

  const quickTables = useMemo(() => {
    const sorted = [...recentTables].sort((a, b) => b.at - a.at);
    const seen = new Set<string>();
    const out: RecentTable[] = [];
    for (const r of sorted) {
      const name = r.physical || r.groupKey;
      if (seen.has(name)) continue;
      seen.add(name);
      out.push(r);
      if (out.length >= 4) break;
    }
    return out;
  }, [recentTables]);

  const quickSnippets = useMemo(() => {
    const builtins = getSnippets(dialect).map((b) => ({
      id: b.id,
      title: b.title,
      body: b.body,
      custom: false,
    }));
    const custom = customSnippets
      .filter((s) => !s.id.startsWith('builtin:') && (!s.dialect || s.dialect === dialect))
      .map((s) => ({
        id: s.id,
        title: s.title,
        body: s.body,
        custom: true,
      }));
    return [...custom, ...builtins].slice(0, 6);
  }, [dialect, customSnippets]);

  return (
    <section className={`quick-dock${collapsed ? ' collapsed' : ''}`} aria-label={t('explorer.quickDockAria')}>
      <div className="quick-dock-head">
        <div className="quick-dock-tabs" role="tablist">
          <button
            type="button"
            role="tab"
            aria-selected={tab === 'quick'}
            className={tab === 'quick' ? 'active' : ''}
            onClick={() => {
              setTab('quick');
              if (collapsed) toggleCollapsed();
            }}
          >
            <Icon name="pin" size={12} />
            <span>{t('explorer.quickDockTabQuick')}</span>
          </button>
          <button
            type="button"
            role="tab"
            aria-selected={tab === 'snippets'}
            className={tab === 'snippets' ? 'active' : ''}
            onClick={() => {
              setTab('snippets');
              if (collapsed) toggleCollapsed();
            }}
          >
            <Icon name="braces" size={12} />
            <span>{t('explorer.quickDockTabSnippets')}</span>
          </button>
        </div>
        <div className="quick-dock-tools">
          <button type="button" className="quick-dock-all" onClick={onOpenFullLibrary}>
            {t('explorer.quickDockAllLink')}
          </button>
          <button
            type="button"
            className="icon-btn sm"
            aria-label={collapsed ? t('explorer.quickDockExpandTitle') : t('explorer.quickDockCollapseTitle')}
            title={collapsed ? t('explorer.quickDockExpandTitle') : t('explorer.quickDockCollapseTitle')}
            onClick={toggleCollapsed}
          >
            <Icon name={collapsed ? 'chevronRight' : 'chevronDown'} size={12} />
          </button>
        </div>
      </div>

      {!collapsed && (
        <div className="quick-dock-list">
          {tab === 'quick' ? (
            <>
              {quickQueries.map((q) => (
                <button
                  key={q.id}
                  type="button"
                  className="quick-dock-item"
                  title={q.sql}
                  onClick={() => onOpenSavedQuery(q)}
                >
                  <Icon name="file" size={12} style={{ color: q.pinned ? 'var(--accent-text)' : 'var(--muted)' }} />
                  <span className="quick-dock-name">{q.title}</span>
                  <span className={`quick-dock-tag${q.pinned ? ' accent' : ''}`}>
                    {q.pinned ? t('explorer.quickDockPinnedTag') : t('explorer.quickDockSavedTag')}
                  </span>
                </button>
              ))}
              {quickTables.map((rt) => {
                const label = rt.physical || rt.groupKey;
                return (
                  <button
                    key={label}
                    type="button"
                    className="quick-dock-item"
                    title={`${label} (${activeDb})`}
                    onClick={() => onSelectRecentTable(activeConnId, activeDb, rt.groupKey)}
                  >
                    <Icon name={label.startsWith('@') ? 'layers' : 'table'} size={12} style={{ color: 'var(--muted)' }} />
                    <span className="quick-dock-name mono">{label}</span>
                    <span className="quick-dock-tag">{t('explorer.quickDockRecentTag')}</span>
                  </button>
                );
              })}
              {quickQueries.length === 0 && quickTables.length === 0 && (
                <div className="quick-dock-empty">{t('explorer.quickDockEmpty')}</div>
              )}
            </>
          ) : (
            quickSnippets.map((s) => (
              <button
                key={s.id}
                type="button"
                className="quick-dock-item"
                title={s.body}
                onClick={() => onInsertSnippet(s.body)}
              >
                <Icon name="braces" size={12} style={{ color: s.custom ? 'var(--accent-text)' : 'var(--muted)' }} />
                <span className="quick-dock-name">{s.title}</span>
              </button>
            ))
          )}
        </div>
      )}
    </section>
  );
}
