import { useEffect, useMemo, useState } from 'react';
import { useI18n } from '../i18n';
import {
  isSafeMongoExprFragment,
  parseSimpleFindMql,
  tryBuildFindMql,
  type ParsedFindQuery,
} from '../lib/mongoHelpers';
import { Icon } from './Icon';

export { isSafeMongoExprFragment, parseSimpleFindMql, tryBuildFindMql, type ParsedFindQuery };

export interface MongoFilterBarProps {
  sql: string;
  onApplySql: (nextSql: string) => void;
  onRunSql?: (nextSql: string) => void;
  collapsed?: boolean;
  onToggleCollapse?: () => void;
}

export function MongoFilterBar({
  sql,
  onApplySql,
  onRunSql,
  collapsed = false,
  onToggleCollapse,
}: MongoFilterBarProps) {
  const { t } = useI18n();
  const parsed = useMemo(() => parseSimpleFindMql(sql), [sql]);

  const [filterVal, setFilterVal] = useState(parsed?.filter ?? '{}');
  const [projectVal, setProjectVal] = useState(parsed?.project ?? '');
  const [sortVal, setSortVal] = useState(parsed?.sort ?? '');
  const [limitVal, setLimitVal] = useState(parsed?.limit ?? '');

  useEffect(() => {
    if (!parsed) return;
    setFilterVal(parsed.filter);
    setProjectVal(parsed.project);
    setSortVal(parsed.sort);
    setLimitVal(parsed.limit);
  }, [parsed]);

  const built = useMemo(
    () => (parsed ? tryBuildFindMql(parsed, filterVal, projectVal, sortVal, limitVal) : null),
    [parsed, filterVal, projectVal, sortVal, limitVal]
  );

  const filterValid = isSafeMongoExprFragment(filterVal, true);
  const projectValid = isSafeMongoExprFragment(projectVal, true);
  const sortValid = isSafeMongoExprFragment(sortVal, true);
  const limitValid = !limitVal.trim() || /^\d+$/.test(limitVal.trim());

  const commit = (runAfter: boolean) => {
    if (!built || !built.ok) return;
    onApplySql(built.sql);
    if (runAfter && onRunSql) {
      onRunSql(built.sql);
    }
  };

  const resetFields = () => {
    if (!parsed) return;
    setFilterVal('{}');
    setProjectVal('');
    setSortVal('');
    setLimitVal('');
    const next = tryBuildFindMql(parsed, '{}', '', '', '');
    if (next.ok) onApplySql(next.sql);
  };

  if (!parsed) {
    return (
      <div
        className="toolbar"
        style={{
          borderTop: 'none',
          paddingTop: 4,
          paddingBottom: 4,
          gap: 8,
          background: 'var(--panel)',
        }}
      >
        <Icon name="filter" size={12} />
        <span className="muted" style={{ fontSize: 11.5 }}>{t('mongo.fbPausedNotice')}</span>
      </div>
    );
  }

  return (
    <div
      className="toolbar"
      style={{
        borderTop: 'none',
        paddingTop: 5,
        paddingBottom: 5,
        gap: 8,
        flexWrap: 'wrap',
        background: 'var(--panel)',
      }}
    >
      {onToggleCollapse && (
        <button
          type="button"
          className="icon-btn sm"
          title={t('mongo.fbCollapseTitle')}
          onClick={onToggleCollapse}
        >
          <Icon name={collapsed ? 'chevronRight' : 'chevronDown'} size={12} />
        </button>
      )}
      {collapsed ? (
        <span className="muted mono" style={{ fontSize: 11.5 }}>
          {t('mongo.fbFilterLabel')}: {filterVal}
          {sortVal ? ` · ${t('mongo.fbSortLabel')}: ${sortVal}` : ''}
          {limitVal ? ` · ${t('mongo.fbLimitLabel')}: ${limitVal}` : ''}
        </span>
      ) : (
        <>
          <label style={{ display: 'inline-flex', alignItems: 'center', gap: 5, fontSize: 11.5 }}>
            <span className="muted">{t('mongo.fbFilterLabel')}</span>
            <input
              className="field mono"
              style={{
                width: 220,
                height: 24,
                fontSize: 11.5,
                padding: '2px 6px',
                borderColor: filterValid ? undefined : 'var(--danger)',
              }}
              value={filterVal}
              placeholder='{ status: "paid" }'
              onChange={(e) => setFilterVal(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === 'Enter') {
                  e.preventDefault();
                  commit(true);
                }
              }}
            />
          </label>
          <label style={{ display: 'inline-flex', alignItems: 'center', gap: 5, fontSize: 11.5 }}>
            <span className="muted">{t('mongo.fbProjectLabel')}</span>
            <input
              className="field mono"
              style={{
                width: 145,
                height: 24,
                fontSize: 11.5,
                padding: '2px 6px',
                borderColor: projectValid ? undefined : 'var(--danger)',
              }}
              value={projectVal}
              placeholder="{ name: 1 }"
              onChange={(e) => setProjectVal(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === 'Enter') {
                  e.preventDefault();
                  commit(true);
                }
              }}
            />
          </label>
          <label style={{ display: 'inline-flex', alignItems: 'center', gap: 5, fontSize: 11.5 }}>
            <span className="muted">{t('mongo.fbSortLabel')}</span>
            <input
              className="field mono"
              style={{
                width: 135,
                height: 24,
                fontSize: 11.5,
                padding: '2px 6px',
                borderColor: sortValid ? undefined : 'var(--danger)',
              }}
              value={sortVal}
              placeholder="{ _id: -1 }"
              onChange={(e) => setSortVal(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === 'Enter') {
                  e.preventDefault();
                  commit(true);
                }
              }}
            />
          </label>
          <label style={{ display: 'inline-flex', alignItems: 'center', gap: 5, fontSize: 11.5 }}>
            <span className="muted">{t('mongo.fbLimitLabel')}</span>
            <input
              className="field mono"
              style={{
                width: 64,
                height: 24,
                fontSize: 11.5,
                padding: '2px 6px',
                borderColor: limitValid ? undefined : 'var(--danger)',
              }}
              value={limitVal}
              placeholder="50"
              onChange={(e) => setLimitVal(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === 'Enter') {
                  e.preventDefault();
                  commit(true);
                }
              }}
            />
          </label>
          <button type="button" className="btn sm primary" disabled={!built?.ok} onClick={() => commit(false)}>
            {t('mongo.fbApplyBtn')}
          </button>
          <button type="button" className="btn sm ghost" onClick={resetFields}>
            {t('mongo.fbResetBtn')}
          </button>
        </>
      )}
    </div>
  );
}
