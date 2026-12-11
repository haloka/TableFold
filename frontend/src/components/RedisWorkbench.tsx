import { useEffect, useMemo, useRef, useState } from 'react';
import { Icon } from './Icon';
import { ContextMenu, type MenuItem } from './ContextMenu';
import { formatBytes, type ConnectionInfo } from '../demo/catalog';
import { redisGenerateMutationBackend } from '../api/client';
import { unwrapCell } from '../lib/cell';
import { splitRedisKeyDisplay } from '../lib/redisTree';
import { crc16Slot, quoteRedisArg } from '../lib/sql';
import { useI18n } from '../i18n';
import type { RedisKeyMeta, ResultSet } from '../types';

export interface RedisMutationAction {
  title: string;
  statement: string;
  alwaysConfirm?: boolean;
  afterSuccess?: () => void;
}

export function formatRedisTTL(pttlMs: number, noExpiryLabel: string): string {
  if (pttlMs < 0) return noExpiryLabel;
  if (pttlMs < 1000) return `${pttlMs}ms`;
  const totalSec = Math.floor(pttlMs / 1000);
  if (totalSec < 60) return `${totalSec}s`;
  const days = Math.floor(totalSec / 86400);
  const hours = Math.floor((totalSec % 86400) / 3600);
  const mins = Math.floor((totalSec % 3600) / 60);
  const secs = totalSec % 60;
  if (days > 0) return `${days}d ${hours}h (${totalSec.toLocaleString()}s)`;
  if (hours > 0) return `${hours}h ${mins}m (${totalSec.toLocaleString()}s)`;
  return `${mins}m ${secs}s`;
}

function buildHexDump(text: string, maxBytes = 2048): string {
  const bytes = new TextEncoder().encode(text);
  const slice = bytes.slice(0, maxBytes);
  const lines: string[] = [];
  for (let i = 0; i < slice.length; i += 16) {
    const chunk = slice.slice(i, i + 16);
    const offset = i.toString(16).padStart(6, '0');
    const hex = Array.from(chunk, (b) => b.toString(16).padStart(2, '0')).join(' ').padEnd(47, ' ');
    const ascii = Array.from(chunk, (b) => (b >= 32 && b <= 126 ? String.fromCharCode(b) : '.')).join('');
    lines.push(`${offset}  ${hex}  |${ascii}|`);
  }
  if (bytes.length > maxBytes) {
    lines.push(`... (${bytes.length - maxBytes} more bytes truncated)`);
  }
  return lines.join('\n') || '(empty)';
}

function typeBadgeClass(tpe: string): string {
  const lower = tpe.toLowerCase();
  if (lower === 'hash') return 'redis-type-badge t-hash';
  if (lower === 'zset') return 'redis-type-badge t-zset';
  if (lower === 'list') return 'redis-type-badge t-list';
  if (lower === 'set') return 'redis-type-badge t-set';
  if (lower === 'stream') return 'redis-type-badge t-stream';
  return 'redis-type-badge';
}

export function detectRedisStringDefaultMode(rs: ResultSet): 'pretty' | 'raw' {
  const row = rs.rows[0];
  if (!row) return 'raw';
  const v = unwrapCell(row.value);
  const raw = v === null || v === undefined ? '' : String(v);
  try {
    const parsed = JSON.parse(raw);
    if (typeof parsed === 'object' && parsed !== null) return 'pretty';
  } catch {
    // plain text
  }
  return 'raw';
}

interface RedisKeyHeaderBarProps {
  meta: RedisKeyMeta;
  conn: ConnectionInfo;
  demoMode: boolean;
  hasScanBack?: boolean;
  showAddBar?: boolean;
  cmdDrawerOpen?: boolean;
  nativeCommand?: string;
  onBackToScan?: () => void;
  onRefreshKey: (nextKey?: string) => void;
  onToggleAddBar?: () => void;
  onToggleCmdDrawer?: () => void;
  onCopyCommand?: () => void;
  onSaveQuery?: () => void;
  onOpenSlotPlan?: () => void;
  onRunMutation: (action: RedisMutationAction) => void;
  onCopy: (text: string, what: string) => void;
}

export function RedisKeyHeaderBar({
  meta,
  conn,
  demoMode,
  hasScanBack,
  showAddBar,
  cmdDrawerOpen,
  nativeCommand,
  onBackToScan,
  onRefreshKey,
  onToggleAddBar,
  onToggleCmdDrawer,
  onCopyCommand,
  onSaveQuery,
  onOpenSlotPlan,
  onRunMutation,
  onCopy,
}: RedisKeyHeaderBarProps) {
  const { locale, t } = useI18n();
  const headerRef = useRef<HTMLDivElement | null>(null);
  const titleBtnRef = useRef<HTMLButtonElement | null>(null);
  const popoverRef = useRef<HTMLDivElement | null>(null);
  const moreBtnRef = useRef<HTMLButtonElement | null>(null);
  const [isCompactWidth, setIsCompactWidth] = useState(false);
  const [fullKeyOpen, setFullKeyOpen] = useState(false);
  const [moreMenu, setMoreMenu] = useState<{ anchor: HTMLElement; x: number; y: number } | null>(null);
  const [ttlOpen, setTtlOpen] = useState(false);
  const [ttlInput, setTtlInput] = useState(() => (meta.pttlMs > 0 ? String(Math.max(1, Math.round(meta.pttlMs / 1000))) : '3600'));
  const [renameOpen, setRenameOpen] = useState(false);
  const [renameTarget, setRenameTarget] = useState(meta.key);

  useEffect(() => {
    setTtlOpen(false);
    setRenameOpen(false);
    setFullKeyOpen(false);
    setMoreMenu(null);
    setRenameTarget(meta.key);
    setTtlInput(meta.pttlMs > 0 ? String(Math.max(1, Math.round(meta.pttlMs / 1000))) : '3600');
  }, [meta.key, meta.pttlMs]);

  useEffect(() => {
    const el = headerRef.current;
    if (!el || typeof ResizeObserver === 'undefined') return;
    const updateWidth = () => {
      const w = el.getBoundingClientRect().width;
      setIsCompactWidth(w > 0 && w < 760);
    };
    updateWidth();
    const ro = new ResizeObserver(updateWidth);
    ro.observe(el);
    return () => ro.disconnect();
  }, []);

  useEffect(() => {
    if (!fullKeyOpen) return;
    const onDown = (e: MouseEvent) => {
      const target = e.target as Node;
      if (titleBtnRef.current?.contains(target) || popoverRef.current?.contains(target)) {
        return;
      }
      setFullKeyOpen(false);
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setFullKeyOpen(false);
    };
    window.addEventListener('mousedown', onDown, true);
    window.addEventListener('keydown', onKey, true);
    return () => {
      window.removeEventListener('mousedown', onDown, true);
      window.removeEventListener('keydown', onKey, true);
    };
  }, [fullKeyOpen]);

  const isCollection = ['hash', 'list', 'set', 'zset', 'stream'].includes(meta.type.toLowerCase());
  const isStringLike = ['string', 'rejson-rl'].includes(meta.type.toLowerCase());
  const qKey = quoteRedisArg(meta.key);
  const { prefix, tail } = useMemo(() => splitRedisKeyDisplay(meta.key), [meta.key]);
  const cmdVerb = useMemo(() => (nativeCommand?.trim().split(/\s+/)[0] || '').toUpperCase(), [nativeCommand]);

  const lengthLabel = useMemo(() => {
    if (meta.length === undefined || meta.length <= 0) return null;
    if (isStringLike) {
      const formatted = meta.length < 1024 ? `${meta.length.toLocaleString(locale)} B` : formatBytes(meta.length);
      return t('results.redisMetaValSize', { size: formatted });
    }
    return t('results.redisMetaItems', { count: meta.length.toLocaleString(locale) });
  }, [meta.length, isStringLike, locale, t]);

  const memLabel = useMemo(() => {
    if (meta.memoryBytes === undefined || meta.memoryBytes <= 0) return null;
    const formatted = meta.memoryBytes < 1024 ? `${meta.memoryBytes} B` : formatBytes(meta.memoryBytes);
    return t('results.redisMetaMemSize', { size: formatted });
  }, [meta.memoryBytes, t]);

  const applyTtl = async (seconds: number | null) => {
    let stmt = seconds === null || seconds < 0 ? `PERSIST ${qKey}` : `EXPIRE ${qKey} ${Math.round(seconds)}`;
    if (!demoMode) {
      try {
        const res = await redisGenerateMutationBackend({
          key: meta.key,
          keyBase64: meta.keyBase64,
          redisType: meta.type,
          action: seconds === null || seconds < 0 ? 'persist' : 'ttl',
          newValue: '',
          ttlSeconds: seconds === null ? -1 : Math.round(seconds),
          serverVersion: conn.serverVersion,
        });
        stmt = res.statement;
      } catch {
        // fallback to local safe statement
      }
    }
    setTtlOpen(false);
    onRunMutation({
      title: t('results.redisConfirmTtlTitle'),
      statement: stmt,
      afterSuccess: () => onRefreshKey(),
    });
  };

  const applyRename = async () => {
    const nextKey = renameTarget.trim();
    if (!nextKey || nextKey === meta.key) return;
    let stmt = `RENAMENX ${qKey} ${quoteRedisArg(nextKey)}`;
    if (!demoMode) {
      try {
        const res = await redisGenerateMutationBackend({
          key: meta.key,
          keyBase64: meta.keyBase64,
          redisType: meta.type,
          action: 'rename',
          newValue: nextKey,
          serverVersion: conn.serverVersion,
        });
        stmt = res.statement;
      } catch {
        // fallback
      }
    }
    setRenameOpen(false);
    onRunMutation({
      title: t('results.redisConfirmRenameTitle'),
      statement: stmt,
      alwaysConfirm: true,
      afterSuccess: () => onRefreshKey(nextKey),
    });
  };

  const triggerUnlink = async () => {
    let stmt = `UNLINK ${qKey}`;
    if (!demoMode) {
      try {
        const res = await redisGenerateMutationBackend({
          key: meta.key,
          keyBase64: meta.keyBase64,
          redisType: meta.type,
          action: 'delete_key',
          newValue: '',
        });
        stmt = res.statement;
      } catch {
        // fallback
      }
    }
    onRunMutation({
      title: t('results.redisConfirmDeleteKeyTitle'),
      statement: stmt,
      alwaysConfirm: true,
      afterSuccess: () => {
        if (hasScanBack && onBackToScan) onBackToScan();
        else onRefreshKey();
      },
    });
  };

  const overflowItems: MenuItem[] = [];
  if (!conn.readOnly) {
    overflowItems.push({
      label: t('results.redisRenameBtn'),
      onSelect: () => setRenameOpen((v) => !v),
    });
  }
  if (onCopyCommand && nativeCommand) {
    overflowItems.push({
      label: t('results.redisOverflowCopyCmd'),
      onSelect: onCopyCommand,
    });
  }
  if (onSaveQuery) {
    overflowItems.push({
      label: t('results.redisOverflowSaveQuery'),
      onSelect: onSaveQuery,
    });
  }
  if (!conn.readOnly) {
    if (overflowItems.length > 0) overflowItems.push({ separator: true });
    overflowItems.push({
      label: t('results.redisOverflowDeleteKey'),
      danger: true,
      onSelect: () => void triggerUnlink(),
    });
  }

  return (
    <>
      <div ref={headerRef} className="redis-key-header">
        <div className="redis-key-line1">
          <div className="redis-key-identity">
            {hasScanBack && onBackToScan && (
              <button type="button" className="btn sm" style={{ flex: 'none' }} onClick={onBackToScan}>
                {t('results.redisBackToScan')}
              </button>
            )}
            <span className={typeBadgeClass(meta.type)}>{meta.type}</span>
            <button
              ref={titleBtnRef}
              type="button"
              className={`redis-key-title mono ${prefix ? '' : 'no-prefix'}`}
              title={`${meta.key} · ${t('results.redisClickFullKeyHint')}`}
              aria-expanded={fullKeyOpen}
              onClick={() => setFullKeyOpen((v) => !v)}
            >
              {prefix && <span className="redis-key-prefix">{prefix}</span>}
              <span className="redis-key-tail">{tail}</span>
            </button>
            <button
              type="button"
              className="icon-btn sm"
              style={{ flex: 'none' }}
              title={t('explorer.ctxCopyName')}
              onClick={() => onCopy(meta.key, t('app.copiedToast', { what: meta.key }))}
            >
              <Icon name="copy" size={12} />
            </button>
          </div>

          {fullKeyOpen && (
            <div ref={popoverRef} className="redis-fullkey-popover" role="dialog" aria-label={t('results.redisFullKeyTitle', { count: meta.key.length })}>
              <div className="redis-fullkey-head">
                <span>{t('results.redisFullKeyTitle', { count: meta.key.length })}</span>
                <button
                  type="button"
                  className="btn sm"
                  onClick={() => {
                    onCopy(meta.key, t('app.copiedToast', { what: meta.key }));
                    setFullKeyOpen(false);
                  }}
                >
                  <Icon name="copy" size={11} />
                  {t('results.redisCopyFullKeyBtn')}
                </button>
              </div>
              <code className="redis-fullkey-code mono">{meta.key}</code>
            </div>
          )}

          <div className="redis-key-actions">
            <button
              type="button"
              className="icon-btn sm"
              title={t('results.redisRefreshKeyBtn')}
              aria-label={t('results.redisRefreshKeyBtn')}
              onClick={() => onRefreshKey()}
            >
              <Icon name="refresh" size={13} />
            </button>
            {onToggleCmdDrawer && (
              <button
                type="button"
                className={`btn sm ${cmdDrawerOpen ? 'route' : ''}`}
                title={t('results.redisCmdToggleTitle')}
                aria-expanded={Boolean(cmdDrawerOpen)}
                onClick={onToggleCmdDrawer}
              >
                <Icon name="terminal" size={12} />
                {t('results.redisCmdToggleBtn')}
              </button>
            )}
            {isCollection && onToggleAddBar && !conn.readOnly && (
              <button type="button" className={`btn sm ${showAddBar ? 'route' : ''}`} onClick={onToggleAddBar}>
                {t('results.redisAddItemBtn')}
              </button>
            )}
            {!isCompactWidth && !conn.readOnly && (
              <>
                <button type="button" className={`btn sm ${renameOpen ? 'route' : ''}`} onClick={() => setRenameOpen((v) => !v)}>
                  <Icon name="pencil" size={11} />
                  {t('results.redisRenameBtn')}
                </button>
                <button type="button" className="btn sm danger" title={t('results.redisDeleteKeyBtn')} onClick={() => void triggerUnlink()}>
                  <Icon name="trash" size={11} />
                  {t('results.redisDeleteKeyShortBtn')}
                </button>
              </>
            )}
            {isCompactWidth && overflowItems.length > 0 && (
              <button
                ref={moreBtnRef}
                type="button"
                className={`icon-btn sm ${moreMenu ? 'active' : ''}`}
                aria-label={t('results.redisMoreActionsAria')}
                aria-expanded={Boolean(moreMenu)}
                onClick={() => {
                  if (moreMenu) {
                    setMoreMenu(null);
                    return;
                  }
                  const r = moreBtnRef.current?.getBoundingClientRect();
                  if (r && moreBtnRef.current) {
                    setMoreMenu({ anchor: moreBtnRef.current, x: r.right - 180, y: r.bottom + 4 });
                  }
                }}
              >
                <Icon name="moreHorizontal" size={14} />
              </button>
            )}
          </div>
        </div>

        <div className="redis-key-line2">
          <button
            type="button"
            className={`btn sm redis-ttl-pill ${meta.pttlMs >= 0 ? 'has-ttl' : ''} ${ttlOpen ? 'route' : ''}`}
            disabled={conn.readOnly}
            title={conn.readOnly ? t('results.readOnlyChip') : t('results.redisSetTtlTitle')}
            onClick={() => setTtlOpen((v) => !v)}
          >
            <Icon name="clock" size={11} />
            <span>
              {meta.pttlMs < 0
                ? t('results.redisNoExpiry')
                : t('results.redisTtlChip', { ttl: formatRedisTTL(meta.pttlMs, t('results.redisNoExpiry')) })}
            </span>
            {!conn.readOnly && <Icon name="pencil" size={10} />}
          </button>

          {meta.encoding && (
            <>
              <span className="redis-meta-sep" aria-hidden="true">·</span>
              <span className="redis-meta-item mono">enc: {meta.encoding}</span>
            </>
          )}
          {lengthLabel && (
            <>
              <span className="redis-meta-sep" aria-hidden="true">·</span>
              <span className="redis-meta-item mono">{lengthLabel}</span>
            </>
          )}
          {memLabel && (
            <>
              <span className="redis-meta-sep" aria-hidden="true">·</span>
              <span className="redis-meta-item mono">{memLabel}</span>
            </>
          )}
          <span className="redis-meta-sep" aria-hidden="true">·</span>
          {onOpenSlotPlan ? (
            <button
              type="button"
              className="redis-slot-link mono"
              title={t('results.redisSlotJumpTitle')}
              onClick={onOpenSlotPlan}
            >
              {t('query.redisSlotBadge', { slot: meta.slot })}
            </button>
          ) : (
            <span className="redis-meta-item mono">{t('query.redisSlotBadge', { slot: meta.slot })}</span>
          )}

          {cmdVerb && onCopyCommand && !cmdDrawerOpen && (
            <button
              type="button"
              className="btn sm ghost redis-copy-cli-quiet"
              title={nativeCommand}
              onClick={onCopyCommand}
            >
              <Icon name="copy" size={11} />
              {t('results.redisCopyCliShort', { verb: cmdVerb })}
            </button>
          )}
        </div>
      </div>

      {moreMenu && overflowItems.length > 0 && (
        <ContextMenu
          x={moreMenu.x}
          y={moreMenu.y}
          anchor={moreMenu.anchor}
          label={t('results.redisMoreActionsAria')}
          items={overflowItems}
          onClose={() => setMoreMenu(null)}
        />
      )}

      {ttlOpen && !conn.readOnly && (
        <div className="redis-quick-bar">
          <span style={{ color: 'var(--muted)', fontWeight: 600 }}>{t('results.redisSetTtlTitle')}:</span>
          {[
            { label: '60s', sec: 60 },
            { label: '5m', sec: 300 },
            { label: '1h', sec: 3600 },
            { label: '24h', sec: 86400 },
            { label: '7d', sec: 604800 },
          ].map((p) => (
            <button key={p.label} type="button" className="btn sm" onClick={() => void applyTtl(p.sec)}>
              {p.label}
            </button>
          ))}
          <button type="button" className="btn sm" onClick={() => void applyTtl(-1)}>
            {t('results.redisTtlPresetPersist')}
          </button>
          <input
            className="field mono"
            type="number"
            min={1}
            style={{ width: 96, height: 24, fontSize: 12 }}
            placeholder={t('results.redisTtlCustomPlaceholder')}
            value={ttlInput}
            onChange={(e) => setTtlInput(e.target.value)}
          />
          <button
            type="button"
            className="btn sm primary"
            onClick={() => {
              const sec = Number(ttlInput);
              if (Number.isFinite(sec) && sec > 0) void applyTtl(sec);
            }}
          >
            {t('results.redisTtlApplyBtn')}
          </button>
        </div>
      )}

      {renameOpen && !conn.readOnly && (
        <div className="redis-quick-bar">
          <span style={{ color: 'var(--muted)', fontWeight: 600 }}>{t('results.redisRenameBtn')}:</span>
          <input
            autoFocus
            className="field mono"
            style={{ flex: 1, minWidth: 200, height: 24, fontSize: 12 }}
            placeholder={t('results.redisRenamePlaceholder')}
            value={renameTarget}
            onChange={(e) => setRenameTarget(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === 'Enter') void applyRename();
              if (e.key === 'Escape') setRenameOpen(false);
            }}
          />
          <button type="button" className="btn sm primary" onClick={() => void applyRename()}>
            {t('results.redisRenameApply')}
          </button>
          <button type="button" className="btn sm ghost" onClick={() => setRenameOpen(false)}>
            {t('results.cancelBtn')}
          </button>
        </div>
      )}
    </>
  );
}

interface RedisStringValueEditorProps {
  rs: ResultSet;
  meta: RedisKeyMeta;
  conn: ConnectionInfo;
  demoMode: boolean;
  mode?: 'pretty' | 'raw' | 'hex' | null;
  hideModeSwitcher?: boolean;
  onChangeMode?: (m: 'pretty' | 'raw' | 'hex') => void;
  onRefreshKey: () => void;
  onRunMutation: (action: RedisMutationAction) => void;
  onSwitchToGrid: () => void;
}

export function RedisStringValueEditor({
  rs,
  meta,
  conn,
  demoMode,
  mode: controlledMode,
  hideModeSwitcher,
  onChangeMode,
  onRefreshKey,
  onRunMutation,
  onSwitchToGrid,
}: RedisStringValueEditorProps) {
  const { t } = useI18n();
  const initialRaw = useMemo(() => {
    const row = rs.rows[0];
    if (!row) return '';
    const v = unwrapCell(row.value);
    return v === null || v === undefined ? '' : String(v);
  }, [rs]);

  const initialPretty = useMemo(() => {
    try {
      const parsed = JSON.parse(initialRaw);
      if (typeof parsed === 'object' && parsed !== null) {
        return { isJson: true, formatted: JSON.stringify(parsed, null, 2) };
      }
    } catch {
      // plain text
    }
    return { isJson: false, formatted: initialRaw };
  }, [initialRaw]);

  const textForMode = (m: 'pretty' | 'raw' | 'hex') =>
    m === 'pretty' && initialPretty.isJson ? initialPretty.formatted : initialRaw;

  const [internalMode, setInternalMode] = useState<'pretty' | 'raw' | 'hex'>(() => (initialPretty.isJson ? 'pretty' : 'raw'));
  const mode = controlledMode ?? internalMode;
  const [draft, setDraft] = useState<string>(() => textForMode(controlledMode ?? (initialPretty.isJson ? 'pretty' : 'raw')));
  const [baseText, setBaseText] = useState<string>(() => textForMode(controlledMode ?? (initialPretty.isJson ? 'pretty' : 'raw')));

  const pickMode = (next: 'pretty' | 'raw' | 'hex') => {
    setInternalMode(next);
    onChangeMode?.(next);
    if (draft === baseText) {
      const nextText = textForMode(next);
      setDraft(nextText);
      setBaseText(nextText);
    }
  };

  useEffect(() => {
    const startVal = textForMode(controlledMode ?? (initialPretty.isJson ? 'pretty' : 'raw'));
    setInternalMode(initialPretty.isJson ? 'pretty' : 'raw');
    setDraft(startVal);
    setBaseText(startVal);
  }, [rs.id, initialRaw, initialPretty]);

  useEffect(() => {
    if (!controlledMode || controlledMode === 'hex') return;
    if (draft === baseText) {
      const nextText = textForMode(controlledMode);
      if (nextText !== baseText) {
        setDraft(nextText);
        setBaseText(nextText);
      }
    }
  }, [controlledMode]);

  const jsonCheck = useMemo(() => {
    const trimmed = draft.trim();
    if (!trimmed.startsWith('{') && !trimmed.startsWith('[')) return null;
    try {
      JSON.parse(trimmed);
      return true;
    } catch {
      return false;
    }
  }, [draft]);

  const isDirty = draft !== baseText;
  const qKey = quoteRedisArg(meta.key);
  const saveTargetValue = useMemo(() => {
    if (mode === 'pretty' && jsonCheck) {
      try {
        return JSON.stringify(JSON.parse(draft));
      } catch {
        return draft;
      }
    }
    return draft;
  }, [draft, mode, jsonCheck]);
  const effectivePayload = isDirty ? saveTargetValue : initialRaw;
  const byteLen = useMemo(() => new TextEncoder().encode(effectivePayload).length, [effectivePayload]);

  const saveValue = async () => {
    let stmt =
      meta.type.toLowerCase() === 'rejson-rl'
        ? `JSON.SET ${qKey} "$" ${quoteRedisArg(saveTargetValue)}`
        : `SET ${qKey} ${quoteRedisArg(saveTargetValue)} KEEPTTL`;
    if (!demoMode) {
      try {
        const res = await redisGenerateMutationBackend({
          key: meta.key,
          keyBase64: meta.keyBase64,
          redisType: meta.type,
          action: 'update',
          oldValue: initialRaw,
          newValue: saveTargetValue,
          jsonPath: meta.type.toLowerCase() === 'rejson-rl' ? String(unwrapCell(rs.rows[0]?.path) ?? '$') : undefined,
          pttlMs: meta.pttlMs,
          serverVersion: conn.serverVersion,
        });
        stmt = res.statement;
      } catch {
        // fallback
      }
    }
    onRunMutation({
      title: t('results.redisConfirmSaveTitle'),
      statement: stmt,
      afterSuccess: onRefreshKey,
    });
  };

  const showToolbar = !hideModeSwitcher || (mode !== 'hex' && jsonCheck !== null);

  return (
    <div className="redis-val-editor">
      {showToolbar && (
        <div className="redis-val-toolbar">
          {!hideModeSwitcher && (
            <div className="redis-seg" role="tablist">
              <button type="button" className={mode === 'pretty' ? 'active' : ''} onClick={() => pickMode('pretty')}>
                {t('results.redisViewJsonPretty')}
              </button>
              <button type="button" className={mode === 'raw' ? 'active' : ''} onClick={() => pickMode('raw')}>
                {t('results.redisViewRawText')}
              </button>
              <button type="button" className={mode === 'hex' ? 'active' : ''} onClick={() => pickMode('hex')}>
                {t('results.redisViewHex')}
              </button>
              <button type="button" onClick={onSwitchToGrid}>
                {t('results.redisViewGrid')}
              </button>
            </div>
          )}

          {jsonCheck === true && <span className="tag rule">{t('results.redisJsonValid')}</span>}
          {jsonCheck === false && <span className="tag warn">{t('results.redisJsonInvalid')}</span>}

          {mode !== 'hex' && !conn.readOnly && (
            <>
              <button
                type="button"
                className="btn sm"
                onClick={() => {
                  try {
                    setDraft(JSON.stringify(JSON.parse(draft), null, 2));
                  } catch {
                    // ignore invalid JSON
                  }
                }}
              >
                {t('results.redisFormatJsonBtn')}
              </button>
              <button
                type="button"
                className="btn sm"
                onClick={() => {
                  try {
                    setDraft(JSON.stringify(JSON.parse(draft)));
                  } catch {
                    // ignore invalid JSON
                  }
                }}
              >
                {t('results.redisMinifyJsonBtn')}
              </button>
            </>
          )}

          <span className="mono" style={{ marginLeft: 'auto', color: 'var(--muted)', fontSize: 11.5 }}>
            {byteLen.toLocaleString()} bytes
          </span>
        </div>
      )}

      {mode === 'hex' ? (
        <pre className="redis-hex-pre">{buildHexDump(effectivePayload)}</pre>
      ) : (
        <textarea
          className="redis-val-textarea"
          readOnly={conn.readOnly}
          spellCheck={false}
          value={draft}
          onChange={(e) => setDraft(e.target.value)}
        />
      )}

      {isDirty && !conn.readOnly && (
        <div className="pending-bar" style={{ gap: 8 }}>
          <span className="title">
            <Icon name="pencil" size={14} />
            {t('results.redisUnsavedChanges', { bytes: byteLen.toLocaleString() })}
          </span>
          <span className="mono" style={{ color: 'var(--muted)', fontSize: 11.5, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>
            {meta.type.toLowerCase() === 'rejson-rl' ? `JSON.SET ${qKey} "$" …` : `SET ${qKey} … KEEPTTL`}
          </span>
          <div className="actions">
            <button type="button" className="btn sm ghost" onClick={() => setDraft(baseText)}>
              {t('results.discardBtn')}
            </button>
            <button type="button" className="btn sm primary" onClick={() => void saveValue()}>
              {t('results.redisSaveValueBtn')}
            </button>
          </div>
        </div>
      )}
    </div>
  );
}

interface RedisCollectionAddBarProps {
  meta: RedisKeyMeta;
  conn: ConnectionInfo;
  demoMode: boolean;
  onDone: () => void;
  onCancel: () => void;
  onRunMutation: (action: RedisMutationAction) => void;
}

export function RedisCollectionAddBar({
  meta,
  conn,
  demoMode,
  onDone,
  onCancel,
  onRunMutation,
}: RedisCollectionAddBarProps) {
  const { t } = useI18n();
  const rtype = meta.type.toLowerCase();
  const [field, setField] = useState(rtype === 'list' ? 'tail' : rtype === 'stream' ? '*' : '');
  const [score, setScore] = useState('1');
  const [value, setValue] = useState(rtype === 'stream' ? '{"event":"created"}' : '');

  const qKey = quoteRedisArg(meta.key);
  const previewStmt = useMemo(() => {
    if (rtype === 'hash') return `HSET ${qKey} ${quoteRedisArg(field || 'field')} ${quoteRedisArg(value)}`;
    if (rtype === 'zset') return `ZADD ${qKey} ${Number(score) || 0} ${quoteRedisArg(value || 'member')}`;
    if (rtype === 'set') return `SADD ${qKey} ${quoteRedisArg(value || 'member')}`;
    if (rtype === 'list') return `${field === 'head' ? 'LPUSH' : 'RPUSH'} ${qKey} ${quoteRedisArg(value)}`;
    return `XADD ${qKey} ${field || '*'} ...`;
  }, [rtype, qKey, field, score, value]);

  const submit = async () => {
    if (!value.trim() && rtype !== 'hash') return;
    if (rtype === 'hash' && !field.trim()) return;
    let stmt = previewStmt;
    if (!demoMode) {
      try {
        const res = await redisGenerateMutationBackend({
          key: meta.key,
          keyBase64: meta.keyBase64,
          redisType: meta.type,
          action: 'add',
          field: rtype === 'hash' || rtype === 'list' || rtype === 'stream' ? field.trim() : undefined,
          newValue: value,
          score: rtype === 'zset' ? Number(score) || 0 : undefined,
          serverVersion: conn.serverVersion,
        });
        stmt = res.statement;
      } catch {
        // fallback
      }
    }
    onRunMutation({
      title: t('results.redisConfirmAddTitle', { type: meta.type.toUpperCase() }),
      statement: stmt,
      afterSuccess: onDone,
    });
  };

  return (
    <div className="redis-quick-bar" style={{ gap: 8 }}>
      {rtype === 'hash' && (
        <>
          <input
            autoFocus
            className="field mono"
            style={{ width: 160, height: 24, fontSize: 12 }}
            placeholder={t('results.redisAddFieldLabel')}
            value={field}
            onChange={(e) => setField(e.target.value)}
          />
          <input
            className="field mono"
            style={{ flex: 1, minWidth: 160, height: 24, fontSize: 12 }}
            placeholder={t('results.redisAddValueLabel')}
            value={value}
            onChange={(e) => setValue(e.target.value)}
            onKeyDown={(e) => e.key === 'Enter' && void submit()}
          />
        </>
      )}
      {rtype === 'zset' && (
        <>
          <input
            className="field mono"
            type="number"
            step="any"
            style={{ width: 100, height: 24, fontSize: 12 }}
            placeholder={t('results.redisAddScoreLabel')}
            value={score}
            onChange={(e) => setScore(e.target.value)}
          />
          <input
            autoFocus
            className="field mono"
            style={{ flex: 1, minWidth: 180, height: 24, fontSize: 12 }}
            placeholder={t('results.redisAddMemberLabel')}
            value={value}
            onChange={(e) => setValue(e.target.value)}
            onKeyDown={(e) => e.key === 'Enter' && void submit()}
          />
        </>
      )}
      {rtype === 'set' && (
        <input
          autoFocus
          className="field mono"
          style={{ flex: 1, minWidth: 200, height: 24, fontSize: 12 }}
          placeholder={t('results.redisAddMemberLabel')}
          value={value}
          onChange={(e) => setValue(e.target.value)}
          onKeyDown={(e) => e.key === 'Enter' && void submit()}
        />
      )}
      {rtype === 'list' && (
        <>
          <select className="select" style={{ height: 24, fontSize: 11.5 }} value={field} onChange={(e) => setField(e.target.value)}>
            <option value="tail">{t('results.redisAddPositionTail')}</option>
            <option value="head">{t('results.redisAddPositionHead')}</option>
          </select>
          <input
            autoFocus
            className="field mono"
            style={{ flex: 1, minWidth: 180, height: 24, fontSize: 12 }}
            placeholder={t('results.redisAddValueLabel')}
            value={value}
            onChange={(e) => setValue(e.target.value)}
            onKeyDown={(e) => e.key === 'Enter' && void submit()}
          />
        </>
      )}
      {rtype === 'stream' && (
        <>
          <input
            className="field mono"
            style={{ width: 110, height: 24, fontSize: 12 }}
            placeholder={t('results.redisAddStreamIdLabel')}
            value={field}
            onChange={(e) => setField(e.target.value)}
          />
          <input
            autoFocus
            className="field mono"
            style={{ flex: 1, minWidth: 200, height: 24, fontSize: 12 }}
            placeholder={t('results.redisAddStreamFieldsLabel')}
            value={value}
            onChange={(e) => setValue(e.target.value)}
            onKeyDown={(e) => e.key === 'Enter' && void submit()}
          />
        </>
      )}
      <button type="button" className="btn sm primary" onClick={() => void submit()}>
        {t('results.redisAddItemSubmit')}
      </button>
      <button type="button" className="btn sm ghost" onClick={onCancel}>
        {t('results.cancelBtn')}
      </button>
    </div>
  );
}

interface CreateRedisKeyModalProps {
  conn: ConnectionInfo;
  db: string;
  initialPrefix?: string;
  demoMode: boolean;
  onSubmit: (keyName: string, statement: string) => void;
  onClose: () => void;
}

type RedisDataType = 'string' | 'hash' | 'list' | 'set' | 'zset' | 'stream';

export function CreateRedisKeyModal({
  conn,
  db,
  initialPrefix,
  onSubmit,
  onClose,
}: CreateRedisKeyModalProps) {
  const { t } = useI18n();
  const [keyName, setKeyName] = useState(initialPrefix ?? '');
  const [rtype, setRtype] = useState<RedisDataType>('string');
  const [ttlStr, setTtlStr] = useState('');
  const [strVal, setStrVal] = useState('{\n  "enabled": true\n}');
  const [hashRows, setHashRows] = useState<{ field: string; value: string }[]>([{ field: 'field1', value: 'value1' }]);
  const [listItems, setListItems] = useState<string[]>(['item-1']);
  const [zsetItems, setZsetItems] = useState<{ score: string; member: string }[]>([{ score: '1', member: 'member-1' }]);
  const [streamFields, setStreamFields] = useState('{"event":"init","source":"tablefold"}');

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') onClose();
    };
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  }, [onClose]);

  const slot = useMemo(() => (keyName.trim() ? crc16Slot(keyName.trim()) : 0), [keyName]);

  const commandPreview = useMemo(() => {
    const k = keyName.trim() || 'new:key';
    const qk = quoteRedisArg(k);
    const ttlNum = Number(ttlStr);
    const hasTtl = ttlStr.trim() !== '' && Number.isFinite(ttlNum) && ttlNum > 0;
    const ttlLine = hasTtl ? `\nEXPIRE ${qk} ${Math.round(ttlNum)}` : '';

    if (rtype === 'string') {
      return `SET ${qk} ${quoteRedisArg(strVal)}${hasTtl ? ` EX ${Math.round(ttlNum)}` : ''}`;
    }
    if (rtype === 'hash') {
      const args = hashRows
        .filter((r) => r.field.trim())
        .flatMap((r) => [quoteRedisArg(r.field.trim()), quoteRedisArg(r.value)]);
      return `HSET ${qk} ${args.join(' ') || 'field1 value1'}${ttlLine}`;
    }
    if (rtype === 'list' || rtype === 'set') {
      const op = rtype === 'set' ? 'SADD' : 'RPUSH';
      const args = listItems.filter((x) => x.length > 0).map((x) => quoteRedisArg(x));
      return `${op} ${qk} ${args.join(' ') || 'item-1'}${ttlLine}`;
    }
    if (rtype === 'zset') {
      const args = zsetItems
        .filter((r) => r.member.trim())
        .flatMap((r) => [String(Number(r.score) || 0), quoteRedisArg(r.member.trim())]);
      return `ZADD ${qk} ${args.join(' ') || '1 member-1'}${ttlLine}`;
    }
    try {
      const obj = JSON.parse(streamFields) as Record<string, unknown>;
      const entries = Object.entries(obj).flatMap(([fk, fv]) => [quoteRedisArg(fk), quoteRedisArg(typeof fv === 'string' ? fv : JSON.stringify(fv))]);
      if (entries.length > 0) return `XADD ${qk} * ${entries.join(' ')}${ttlLine}`;
    } catch {
      // fallback
    }
    return `XADD ${qk} * payload ${quoteRedisArg(streamFields)}${ttlLine}`;
  }, [keyName, rtype, ttlStr, strVal, hashRows, listItems, zsetItems, streamFields]);

  const canCreate = !conn.readOnly && keyName.trim().length > 0;

  return (
    <div className="scrim" role="presentation" onClick={(e) => e.target === e.currentTarget && onClose()}>
      <div className="dialog" style={{ width: 'min(640px, calc(100vw - 32px))' }} role="dialog" aria-modal="true" aria-label={t('modals.rkTitle')}>
        <div className="dialog-head" style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', padding: '14px 18px', borderBottom: '1px solid var(--border)' }}>
          <div style={{ display: 'flex', alignItems: 'center', gap: 10 }}>
            <Icon name="key" size={16} style={{ color: 'var(--accent-text)' }} />
            <span style={{ fontWeight: 600, fontSize: 14 }}>{t('modals.rkTitle')}</span>
            <span className="chip">{conn.name} / {db || 'db0'}</span>
          </div>
          <button type="button" className="icon-btn sm" aria-label={t('modals.connCloseAria')} onClick={onClose}>
            <Icon name="x" size={15} />
          </button>
        </div>

        <div className="dialog-body" style={{ padding: 18, overflow: 'auto', display: 'flex', flexDirection: 'column', gap: 12 }}>
          {conn.readOnly && (
            <div className="tag warn" style={{ padding: '6px 10px' }}>
              {t('modals.rkReadOnlyWarn')}
            </div>
          )}

          <div>
            <div style={{ display: 'flex', justifyContent: 'space-between', marginBottom: 4, fontSize: 12 }}>
              <label style={{ fontWeight: 600 }}>{t('modals.rkKeyLabel')}</label>
              {keyName.trim() && <span className="chip">Slot #{slot}</span>}
            </div>
            <input
              autoFocus
              className="field mono"
              style={{ width: '100%' }}
              placeholder={t('modals.rkKeyPlaceholder')}
              value={keyName}
              onChange={(e) => setKeyName(e.target.value)}
            />
          </div>

          <div style={{ display: 'grid', gridTemplateColumns: '1fr 1fr', gap: 12 }}>
            <div>
              <label style={{ display: 'block', marginBottom: 4, fontSize: 12, fontWeight: 600 }}>{t('modals.rkTypeLabel')}</label>
              <div style={{ display: 'flex', flexWrap: 'wrap', gap: 4 }}>
                {(['string', 'hash', 'list', 'set', 'zset', 'stream'] as const).map((tp) => (
                  <button
                    key={tp}
                    type="button"
                    className={`btn sm ${rtype === tp ? 'primary' : ''}`}
                    onClick={() => setRtype(tp)}
                  >
                    {tp.toUpperCase()}
                  </button>
                ))}
              </div>
            </div>

            <div>
              <label style={{ display: 'block', marginBottom: 4, fontSize: 12, fontWeight: 600 }}>{t('modals.rkTtlLabel')}</label>
              <div style={{ display: 'flex', gap: 6, alignItems: 'center' }}>
                <input
                  className="field mono"
                  type="number"
                  min={1}
                  style={{ flex: 1 }}
                  placeholder={t('modals.rkTtlPlaceholder')}
                  value={ttlStr}
                  onChange={(e) => setTtlStr(e.target.value)}
                />
                {['', '60', '3600', '86400'].map((sec) => (
                  <button key={sec || 'none'} type="button" className="btn sm" onClick={() => setTtlStr(sec)}>
                    {sec === '' ? t('modals.rkTtlNoExpiry') : sec === '60' ? '60s' : sec === '3600' ? '1h' : '24h'}
                  </button>
                ))}
              </div>
            </div>
          </div>

          <div>
            <label style={{ display: 'block', marginBottom: 4, fontSize: 12, fontWeight: 600 }}>{t('modals.rkValueLabel')}</label>
            {rtype === 'string' && (
              <textarea
                className="field mono"
                rows={5}
                style={{ width: '100%', height: 'auto', minHeight: 96, padding: 8, fontSize: 12.5, lineHeight: 1.5 }}
                value={strVal}
                onChange={(e) => setStrVal(e.target.value)}
              />
            )}
            {rtype === 'hash' && (
              <div style={{ display: 'flex', flexDirection: 'column', gap: 6 }}>
                {hashRows.map((row, idx) => (
                  <div key={idx} style={{ display: 'flex', gap: 6 }}>
                    <input
                      className="field mono"
                      style={{ flex: 1 }}
                      placeholder={t('modals.rkFieldLabel')}
                      value={row.field}
                      onChange={(e) => setHashRows((prev) => prev.map((r, i) => (i === idx ? { ...r, field: e.target.value } : r)))}
                    />
                    <input
                      className="field mono"
                      style={{ flex: 2 }}
                      placeholder={t('modals.rkValueLabel')}
                      value={row.value}
                      onChange={(e) => setHashRows((prev) => prev.map((r, i) => (i === idx ? { ...r, value: e.target.value } : r)))}
                    />
                    {hashRows.length > 1 && (
                      <button type="button" className="btn sm ghost" onClick={() => setHashRows((prev) => prev.filter((_, i) => i !== idx))}>
                        ✕
                      </button>
                    )}
                  </div>
                ))}
                <button type="button" className="btn sm" style={{ alignSelf: 'flex-start' }} onClick={() => setHashRows((prev) => [...prev, { field: '', value: '' }])}>
                  {t('modals.rkAddEntryBtn')}
                </button>
              </div>
            )}
            {(rtype === 'list' || rtype === 'set') && (
              <div style={{ display: 'flex', flexDirection: 'column', gap: 6 }}>
                {listItems.map((val, idx) => (
                  <div key={idx} style={{ display: 'flex', gap: 6 }}>
                    <input
                      className="field mono"
                      style={{ flex: 1 }}
                      placeholder={rtype === 'set' ? t('modals.rkMemberLabel') : t('modals.rkValueLabel')}
                      value={val}
                      onChange={(e) => setListItems((prev) => prev.map((x, i) => (i === idx ? e.target.value : x)))}
                    />
                    {listItems.length > 1 && (
                      <button type="button" className="btn sm ghost" onClick={() => setListItems((prev) => prev.filter((_, i) => i !== idx))}>
                        ✕
                      </button>
                    )}
                  </div>
                ))}
                <button type="button" className="btn sm" style={{ alignSelf: 'flex-start' }} onClick={() => setListItems((prev) => [...prev, ''])}>
                  {t('modals.rkAddEntryBtn')}
                </button>
              </div>
            )}
            {rtype === 'zset' && (
              <div style={{ display: 'flex', flexDirection: 'column', gap: 6 }}>
                {zsetItems.map((row, idx) => (
                  <div key={idx} style={{ display: 'flex', gap: 6 }}>
                    <input
                      className="field mono"
                      type="number"
                      step="any"
                      style={{ width: 110 }}
                      placeholder={t('modals.rkScoreLabel')}
                      value={row.score}
                      onChange={(e) => setZsetItems((prev) => prev.map((r, i) => (i === idx ? { ...r, score: e.target.value } : r)))}
                    />
                    <input
                      className="field mono"
                      style={{ flex: 1 }}
                      placeholder={t('modals.rkMemberLabel')}
                      value={row.member}
                      onChange={(e) => setZsetItems((prev) => prev.map((r, i) => (i === idx ? { ...r, member: e.target.value } : r)))}
                    />
                    {zsetItems.length > 1 && (
                      <button type="button" className="btn sm ghost" onClick={() => setZsetItems((prev) => prev.filter((_, i) => i !== idx))}>
                        ✕
                      </button>
                    )}
                  </div>
                ))}
                <button type="button" className="btn sm" style={{ alignSelf: 'flex-start' }} onClick={() => setZsetItems((prev) => [...prev, { score: '1', member: '' }])}>
                  {t('modals.rkAddEntryBtn')}
                </button>
              </div>
            )}
            {rtype === 'stream' && (
              <textarea
                className="field mono"
                rows={4}
                style={{ width: '100%', height: 'auto', minHeight: 80, padding: 8, fontSize: 12.5, lineHeight: 1.5 }}
                placeholder={t('modals.rkStreamFieldsLabel')}
                value={streamFields}
                onChange={(e) => setStreamFields(e.target.value)}
              />
            )}
          </div>

          <div>
            <label style={{ display: 'block', marginBottom: 4, fontSize: 12, fontWeight: 600 }}>{t('modals.rkPreviewLabel')}</label>
            <pre className="pending-sql" style={{ margin: 0, maxHeight: 110, overflow: 'auto' }}>
              {commandPreview}
            </pre>
          </div>
        </div>

        <div className="dialog-foot" style={{ display: 'flex', justifyContent: 'flex-end', gap: 8, padding: '12px 18px', borderTop: '1px solid var(--border)' }}>
          <button type="button" className="btn" onClick={onClose}>
            {t('results.cancelBtn')}
          </button>
          <button
            type="button"
            className="btn primary"
            disabled={!canCreate}
            onClick={() => onSubmit(keyName.trim(), commandPreview)}
          >
            {t('modals.rkCreateBtn')}
          </button>
        </div>
      </div>
    </div>
  );
}
