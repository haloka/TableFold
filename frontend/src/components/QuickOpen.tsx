import { useEffect, useMemo, useRef, useState, type KeyboardEvent as ReactKeyboardEvent, type ReactNode } from 'react';
import { Icon, type IconName } from './Icon';
import { type ColumnInfo, type GroupInfo, physicalNames } from '../demo/catalog';
import type { SearchCatalogResult } from '../api/client';
import { hasRedisGlobMeta } from '../lib/redisTree';
import { useI18n, type TranslateFn } from '../i18n';

export interface Command {
  id: string;
  label: string;
  kbd?: string;
  run: () => void;
}

export interface RecentTable {
  groupKey: string;
  physical: string | null;
  at: number;
}

export type TableAction = 'reveal' | 'select' | 'describe';

interface QuickOpenProps {
  initial: string;
  groups: GroupInfo[];
  recent: RecentTable[];
  commands: Command[];
  isRedis?: boolean;
  activeDb?: string;
  /** Optional SQLite FTS5 backend search for real 60,000+ table catalogs. */
  onSearchBackend?: (query: string, limit: number) => Promise<SearchCatalogResult>;
  onOpenExactRedisKey?: (key: string) => void;
  onScanRedisPattern?: (pattern: string) => void;
  onTable: (group: GroupInfo, physical: string | null, action: TableAction) => void;
  onColumn: (group: GroupInfo, column: ColumnInfo) => void;
  onClose: () => void;
}

type Scope = 'all' | 'groups' | 'physical' | 'columns' | 'recent' | 'commands';

type Item =
  | { kind: 'group'; key: string; group: GroupInfo; name: string }
  | { kind: 'physical'; key: string; group: GroupInfo; name: string }
  | { kind: 'column'; key: string; group: GroupInfo; column: ColumnInfo; name: string }
  | { kind: 'recent'; key: string; group: GroupInfo; physical: string | null; name: string; at: number }
  | { kind: 'redisLive'; mode: 'exact' | 'scan'; key: string; target: string; sub: string; name: string }
  | { kind: 'command'; key: string; cmd: Command; name: string };

interface Section {
  title: string;
  items: Item[];
  more: number;
}

const SCOPE_IDS: Scope[] = ['all', 'groups', 'physical', 'columns', 'recent', 'commands'];

function score(name: string, tokens: string[]): number | null {
  const n = name.toLowerCase();
  let s = 0;
  for (const t of tokens) {
    const i = n.indexOf(t);
    if (i < 0) return null;
    s += i;
  }
  return s + n.length / 100;
}

function highlight(name: string, tokens: string[]): ReactNode {
  if (tokens.length === 0) return name;
  const marks = new Array(name.length).fill(false);
  const lower = name.toLowerCase();
  for (const t of tokens) {
    const i = lower.indexOf(t);
    if (i >= 0) for (let k = i; k < i + t.length; k++) marks[k] = true;
  }
  const out: ReactNode[] = [];
  let buf = '';
  let on = marks[0];
  marks.forEach((m, i) => {
    if (m !== on) {
      out.push(on ? <mark key={i}>{buf}</mark> : buf);
      buf = '';
      on = m;
    }
    buf += name[i];
  });
  out.push(on ? <mark key="end">{buf}</mark> : buf);
  return out;
}

function ago(ts: number, t: TranslateFn): string {
  const m = Math.round((Date.now() - ts) / 60000);
  if (m < 1) return t('modals.qoJustNow');
  if (m < 60) return t('modals.qoMinsAgo', { m });
  const h = Math.round(m / 60);
  return h < 24 ? t('modals.qoHoursAgo', { h }) : t('modals.qoDaysAgo', { d: Math.round(h / 24) });
}

export function QuickOpen({
  initial,
  groups,
  recent,
  commands,
  isRedis,
  activeDb,
  onSearchBackend,
  onOpenExactRedisKey,
  onScanRedisPattern,
  onTable,
  onColumn,
  onClose,
}: QuickOpenProps) {
  const { locale, t } = useI18n();
  const [query, setQuery] = useState(initial);
  const [scope, setScope] = useState<Scope>(initial.startsWith('>') ? 'commands' : 'all');
  const [active, setActive] = useState(0);
  const [remotePhysical, setRemotePhysical] = useState<SearchCatalogResult | null>(null);
  const inputRef = useRef<HTMLInputElement | null>(null);
  const listRef = useRef<HTMLDivElement | null>(null);
  const elapsed = useRef(1);

  useEffect(() => inputRef.current?.focus(), []);

  const effectiveScope: Scope = query.startsWith('>') ? 'commands' : scope;
  const cleanQuery = (effectiveScope === 'commands' ? query.replace(/^>\s*/, '') : query).trim();
  const tokens = cleanQuery.toLowerCase().split(/\s+/).filter(Boolean);

  // Async SQLite FTS5 lookup for real 60,000+ physical shard catalogs.
  useEffect(() => {
    if (!onSearchBackend || effectiveScope === 'commands' || tokens.length === 0) {
      setRemotePhysical(null);
      return;
    }
    let live = true;
    const t = setTimeout(() => {
      onSearchBackend(cleanQuery, effectiveScope === 'physical' ? 120 : 12)
        .then((res) => {
          if (live) {
            elapsed.current = Math.max(1, res.durationMs);
            setRemotePhysical(res);
          }
        })
        .catch(() => {});
    }, 60);
    return () => {
      live = false;
      clearTimeout(t);
    };
  }, [onSearchBackend, cleanQuery, effectiveScope, tokens.length]);

  const sections = useMemo<Section[]>(() => {
    const t0 = performance.now();
    const result = build();
    if (!onSearchBackend) elapsed.current = Math.max(1, Math.round(performance.now() - t0));
    return result;
  }, [query, effectiveScope, groups, recent, commands, remotePhysical, onSearchBackend, isRedis, activeDb, onOpenExactRedisKey, onScanRedisPattern]);

  function build(): Section[] {
    const rank = <T extends Item>(items: T[]) =>
      items
        .map((it) => ({ it, s: score(it.name, tokens) }))
        .filter((x): x is { it: T; s: number } => x.s !== null)
        .sort((a, b) => a.s - b.s)
        .map((x) => x.it);
    const limit = (all: boolean, n: number) => (all ? n : 200);
    const all = effectiveScope === 'all';
    const out: Section[] = [];

    const scopes: { id: Scope; label: string }[] = [
      { id: 'all', label: t('modals.qoScopeAll') },
      { id: 'groups', label: t('modals.qoScopeGroups') },
      { id: 'physical', label: t('modals.qoScopePhysical') },
      { id: 'columns', label: t('modals.qoScopeColumns') },
      { id: 'recent', label: t('modals.qoScopeRecent') },
      { id: 'commands', label: t('modals.qoScopeCommands') },
    ];

    if (effectiveScope === 'commands') {
      const items = rank(commands.map((cmd) => ({ kind: 'command' as const, key: `cmd:${cmd.id}`, cmd, name: cmd.label })));
      return [{ title: t('modals.qoSecCommands'), items, more: 0 }];
    }
    if (all || effectiveScope === 'recent') {
      const items = rank(
        recent.flatMap((r) => {
          const g = groups.find((x) => x.key === r.groupKey);
          return g ? [{ kind: 'recent' as const, key: `r:${r.groupKey}:${r.physical}`, group: g, physical: r.physical, name: r.physical ?? g.key, at: r.at }] : [];
        })
      );
      if (items.length && (tokens.length === 0 || !all)) out.push({ title: t('modals.qoSecRecent'), items: items.slice(0, limit(all, 6)), more: 0 });
    }
    if (tokens.length === 0 && all) {
      out.push({ title: t('modals.qoSecGroups'), items: groups.slice(0, 60).map((g) => ({ kind: 'group', key: `g:${g.key}`, group: g, name: g.key })), more: Math.max(0, groups.length - 60) });
      return out;
    }
    if (all || effectiveScope === 'groups') {
      const items = rank(groups.map((g) => ({ kind: 'group' as const, key: `g:${g.key}`, group: g, name: g.key })));
      if (items.length) out.push({ title: t('modals.qoSecGroups'), items: items.slice(0, limit(all, 6)), more: Math.max(0, items.length - limit(all, 6)) });
    }
    if (all || effectiveScope === 'physical') {
      if (onSearchBackend && remotePhysical) {
        const items: Item[] = [];
        for (const h of remotePhysical.hits) {
          const g = groups.find((x) => x.key === h.groupKey);
          if (g) items.push({ kind: 'physical', key: `p:${h.tableName}`, group: g, name: h.tableName });
        }
        if (items.length) {
          const shown = items.slice(0, limit(all, 8));
          out.push({ title: t('modals.qoSecPhysical', { count: remotePhysical.total.toLocaleString(locale) }), items: shown, more: Math.max(0, remotePhysical.total - shown.length) });
        }
      } else if (!onSearchBackend) {
        const items = rank(groups.flatMap((g) => (g.count > 1 ? physicalNames(g).map((n) => ({ kind: 'physical' as const, key: `p:${n}`, group: g, name: n })) : [])));
        if (items.length) out.push({ title: t('modals.qoSecPhysical', { count: items.length.toLocaleString(locale) }), items: items.slice(0, limit(all, 5)), more: Math.max(0, items.length - limit(all, 5)) });
      }
    }
    if (all || effectiveScope === 'columns') {
      const items = rank(
        groups.flatMap((g) => g.columns.map((c) => ({ kind: 'column' as const, key: `c:${g.key}.${c.name}`, group: g, column: c, name: `${g.key}.${c.name}` })))
      );
      if (items.length) out.push({ title: t('modals.qoSecColumns'), items: items.slice(0, limit(all, 5)), more: Math.max(0, items.length - limit(all, 5)) });
    }
    if (isRedis && cleanQuery.length > 0 && (onOpenExactRedisKey || onScanRedisPattern)) {
      const dbLabel = activeDb || 'db0';
      const liveItems: Item[] = [];
      if (!hasRedisGlobMeta(cleanQuery) && onOpenExactRedisKey) {
        liveItems.push({
          kind: 'redisLive',
          mode: 'exact',
          key: `rl:exact:${cleanQuery}`,
          target: cleanQuery,
          sub: t('modals.qoRedisOpenExactSub'),
          name: t('modals.qoRedisOpenExact', { key: cleanQuery }),
        });
      }
      if (onScanRedisPattern) {
        const pat = hasRedisGlobMeta(cleanQuery) ? cleanQuery : `*${cleanQuery}*`;
        liveItems.push({
          kind: 'redisLive',
          mode: 'scan',
          key: `rl:scan:${pat}`,
          target: pat,
          sub: t('modals.qoRedisScanLiveSub'),
          name: t('modals.qoRedisScanLive', { pattern: pat, db: dbLabel }),
        });
      }
      if (liveItems.length) {
        out.push({ title: t('modals.qoSecRedisLive', { db: dbLabel }), items: liveItems, more: 0 });
      }
    }
    void scopes;
    return out;
  }

  const flat = sections.flatMap((s) => s.items);
  const current = flat[Math.min(active, flat.length - 1)];
  const total = groups.reduce((s, g) => s + g.count, 0);

  useEffect(() => setActive(0), [query, scope]);
  useEffect(() => {
    listRef.current?.querySelector('[aria-selected="true"]')?.scrollIntoView({ block: 'nearest' });
  }, [active]);

  const run = (it: Item | undefined, action: TableAction) => {
    if (!it) return;
    onClose();
    if (it.kind === 'command') it.cmd.run();
    else if (it.kind === 'redisLive') {
      if (it.mode === 'exact') onOpenExactRedisKey?.(it.target);
      else onScanRedisPattern?.(it.target);
    } else if (it.kind === 'column') onColumn(it.group, it.column);
    else if (it.kind === 'group') onTable(it.group, null, action);
    else if (it.kind === 'physical') onTable(it.group, it.name, action);
    else onTable(it.group, it.physical, action);
  };

  const onKeyDown = (e: ReactKeyboardEvent) => {
    if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
      e.preventDefault();
      setActive((a) => (flat.length ? (a + (e.key === 'ArrowDown' ? 1 : -1) + flat.length) % flat.length : 0));
    } else if (e.key === 'Enter') {
      e.preventDefault();
      run(current, e.ctrlKey || e.metaKey ? 'select' : e.altKey ? 'describe' : 'reveal');
    } else if (e.key === 'F1' && e.altKey) {
      e.preventDefault();
      run(current, 'describe');
    } else if (e.key === 'Tab') {
      e.preventDefault();
      const i = SCOPE_IDS.indexOf(effectiveScope);
      const next = SCOPE_IDS[(i + (e.shiftKey ? -1 : 1) + SCOPE_IDS.length) % SCOPE_IDS.length];
      if (query.startsWith('>') && next !== 'commands') setQuery(query.replace(/^>\s*/, ''));
      setScope(next);
    } else if (e.key === 'Escape') {
      e.preventDefault();
      onClose();
    }
  };

  const iconFor = (it: Item): IconName =>
    it.kind === 'command'
      ? 'braces'
      : it.kind === 'redisLive'
        ? it.mode === 'exact'
          ? 'key'
          : 'search'
        : it.kind === 'column'
          ? it.column.pk
            ? 'key'
            : 'column'
          : it.kind === 'recent'
            ? 'clock'
            : it.kind === 'physical'
              ? 'table'
              : it.group.kind === 'single'
                ? 'table'
                : 'layers';

  let index = -1;
  const previewGroup = current && current.kind !== 'command' && current.kind !== 'redisLive' ? current.group : undefined;

  const scopeTabs: { id: Scope; label: string }[] = [
    { id: 'all', label: t('modals.qoScopeAll') },
    { id: 'groups', label: t('modals.qoScopeGroups') },
    { id: 'physical', label: t('modals.qoScopePhysical') },
    { id: 'columns', label: t('modals.qoScopeColumns') },
    { id: 'recent', label: t('modals.qoScopeRecent') },
    { id: 'commands', label: t('modals.qoScopeCommands') },
  ];

  return (
    <div className="scrim" onMouseDown={(e) => e.target === e.currentTarget && onClose()}>
      <div className="dialog qo" role="dialog" aria-label={t('modals.qoDialogAria')} onKeyDown={onKeyDown}>
        <label className="qo-input">
          <Icon name="search" size={18} />
          <input
            ref={inputRef}
            aria-label={t('modals.qoInputAria')}
            placeholder={effectiveScope === 'commands' ? t('modals.qoPlaceholderCmd') : t('modals.qoPlaceholderAll')}
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            role="combobox"
            aria-expanded="true"
            aria-controls="qo-list"
            aria-activedescendant={current ? `qo-${current.key}` : undefined}
          />
          <span style={{ fontSize: 12 }}>
            {t('modals.qoResultsMeta', { count: flat.length, ms: elapsed.current })}
          </span>
        </label>
        <div className="qo-scopes" role="group" aria-label={t('modals.qoScopesAria')}>
          {scopeTabs.map((s) => (
            <button
              key={s.id}
              aria-pressed={effectiveScope === s.id}
              onMouseDown={(e) => e.preventDefault()}
              onClick={() => {
                if (s.id === 'commands' && !query.startsWith('>')) setQuery(`>${query}`);
                if (s.id !== 'commands' && query.startsWith('>')) setQuery(query.replace(/^>\s*/, ''));
                setScope(s.id);
                inputRef.current?.focus();
              }}
            >
              {s.label}
            </button>
          ))}
        </div>
        <div className="qo-body">
          <div className="qo-list" id="qo-list" role="listbox" ref={listRef}>
            {flat.length === 0 && <div className="empty-state">{t('modals.qoNoMatch')}</div>}
            {sections.map((sec) => (
              <div key={sec.title}>
                <div className="qo-section">{sec.title}</div>
                {sec.items.map((it) => {
                  index++;
                  const i = index;
                  return (
                    <div
                      key={it.key}
                      id={`qo-${it.key}`}
                      role="option"
                      aria-selected={i === active}
                      className={`qo-item ${i === active ? 'active' : ''}`}
                      onMouseMove={() => i !== active && setActive(i)}
                      onClick={() => run(it, 'reveal')}
                    >
                      <Icon
                        name={iconFor(it)}
                        size={16}
                        style={{ color: it.kind === 'group' && it.group.kind === 'rule' ? 'var(--accent-text)' : 'var(--muted)' }}
                      />
                      <span className={`name ${it.kind === 'command' ? '' : 'mono'}`}>{highlight(it.name, tokens)}</span>
                      {it.kind === 'group' && (
                        <span className="sub">
                          {it.group.kind === 'rule' ? t('modals.qoSubRule') : it.group.kind === 'auto' ? t('modals.qoSubAuto') : t('modals.qoSubTable')}
                          {it.group.count > 1 ? t('modals.qoCountShards', { count: it.group.count.toLocaleString(locale) }) : ''}
                        </span>
                      )}
                      {it.kind === 'physical' && <span className="sub">{it.group.key}</span>}
                      {it.kind === 'column' && <span className="sub">{it.column.type}</span>}
                      {it.kind === 'recent' && <span className="sub">{ago(it.at, t)}</span>}
                      {it.kind === 'redisLive' && <span className="sub">{it.sub}</span>}
                      {it.kind === 'command' && it.cmd.kbd && <kbd>{it.cmd.kbd}</kbd>}
                      {i === active && it.kind !== 'command' && it.kind !== 'column' && <kbd>Enter</kbd>}
                    </div>
                  );
                })}
                {sec.more > 0 && (
                  <div className="qo-more">
                    {t('modals.qoMoreHint', { count: sec.more.toLocaleString(locale) })}
                  </div>
                )}
              </div>
            ))}
          </div>
          {previewGroup && current && (
            <div className="qo-preview" aria-label={t('modals.qoPreviewAria')}>
              <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
                <span className="mono" style={{ fontSize: 14, fontWeight: 500 }}>
                  {current.kind === 'physical' ? current.name : current.kind === 'recent' && current.physical ? current.physical : previewGroup.key}
                </span>
                {previewGroup.kind === 'rule' && <span className="tag rule">{t('modals.qoTagRule')}</span>}
                {previewGroup.noPK && <span className="tag warn">{t('modals.qoTagNoPk')}</span>}
              </div>
              <dl>
                {previewGroup.count > 1 && (
                  <>
                    <dt>{t('modals.qoDtGroup')}</dt>
                    <dd className="mono">{previewGroup.key}</dd>
                    <dt>{t('modals.qoDtShardCount')}</dt>
                    <dd>{previewGroup.count.toLocaleString(locale)}</dd>
                    <dt>{t('modals.qoDtPattern')}</dt>
                    <dd className="mono" style={{ fontSize: 12 }}>
                      {previewGroup.namePattern}
                    </dd>
                  </>
                )}
                {previewGroup.route && (
                  <>
                    <dt>{t('modals.qoDtRouteParams')}</dt>
                    <dd>{previewGroup.route.params.join(' · ')}</dd>
                  </>
                )}
                <dt>{t('modals.qoDtPk')}</dt>
                <dd className="mono" style={{ fontSize: 12 }}>
                  {previewGroup.columns.filter((c) => c.pk).map((c) => `${c.name} ${c.type}`).join(', ') || t('modals.qoPkLazyOrNone')}
                </dd>
                <dt>{t('modals.qoDtSchema')}</dt>
                <dd>
                  {t('modals.qoSchemaSummary', { cols: previewGroup.columns.length, idxs: previewGroup.indexes.length })}
                </dd>
              </dl>
              {current.kind === 'column' ? (
                <button className="btn" onClick={() => run(current, 'reveal')}>
                  {t('modals.qoInsertColBtn')}
                  <kbd style={{ marginLeft: 'auto' }}>Enter</kbd>
                </button>
              ) : (
                <div style={{ display: 'flex', flexDirection: 'column', gap: 6 }}>
                  <div className="muted" style={{ fontSize: 11.5, fontWeight: 600 }}>
                    {t('modals.qoQuickActions')}
                  </div>
                  <button className="btn" style={{ justifyContent: 'space-between' }} onClick={() => run(current, 'reveal')}>
                    {t('modals.qoActReveal')}
                    <kbd>Enter</kbd>
                  </button>
                  <button className="btn" style={{ justifyContent: 'space-between' }} onClick={() => run(current, 'select')}>
                    {t('modals.qoActSelect')}
                    <kbd>Ctrl+Enter</kbd>
                  </button>
                  <button className="btn" style={{ justifyContent: 'space-between' }} onClick={() => run(current, 'describe')}>
                    {t('modals.qoActDescribe')}
                    <kbd>Alt+Enter</kbd>
                  </button>
                </div>
              )}
            </div>
          )}
        </div>
        <div className="qo-foot">
          <span>
            <kbd>↑</kbd> <kbd>↓</kbd> {t('modals.qoFootSelect')}
          </span>
          <span>
            <kbd>Enter</kbd> {t('modals.qoFootReveal')}
          </span>
          <span>
            <kbd>Ctrl+Enter</kbd> {t('modals.qoFootQuery')}
          </span>
          <span>
            <kbd>Tab</kbd> {t('modals.qoFootScope')}
          </span>
          <span>
            <kbd>&gt;</kbd> {t('modals.qoFootCmd')}
          </span>
          <span style={{ marginLeft: 'auto' }}>{t('modals.qoFootTotal', { total: total.toLocaleString(locale) })}</span>
        </div>
      </div>
    </div>
  );
}
