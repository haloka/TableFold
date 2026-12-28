import { useMemo } from 'react';
import { Icon } from './Icon';
import type { LockGraph, LockTreeNode } from '../api/client';
import { useI18n } from '../i18n';

interface LockTopologyGraphProps {
  graph: LockGraph;
  selectedPid: number | null;
  onSelectPid: (pid: number | null) => void;
  onKillRoot: (pid: number) => void;
}

interface PlacedNode {
  id: string;
  pid: number | null;
  kind: 'root' | 'mid' | 'leaf' | 'cluster';
  depth: number;
  x: number;
  y: number;
  w: number;
  h: number;
  title: string;
  subtitle: string;
  sqlSnippet: string;
  badge: string;
  metric: string;
  lockObject?: string;
  lockLabel?: string;
  parentId: string | null;
  memberPids: number[];
}

interface PlacedEdge {
  id: string;
  from: PlacedNode;
  to: PlacedNode;
  label: string;
  tone: 'danger' | 'warn' | 'muted';
}

const NODE_W = 248;
const NODE_H = 92;
const COL_GAP = 76;
const ROW_GAP = 14;
const PAD_X = 18;
const PAD_Y = 18;
const MAX_VISIBLE_LEAVES_PER_PARENT = 3;

export function LockTopologyGraph({
  graph,
  selectedPid,
  onSelectPid,
  onKillRoot,
}: LockTopologyGraphProps) {
  const { locale, t } = useI18n();

  const layout = useMemo(() => {
    const nodes: PlacedNode[] = [];
    const edges: PlacedEdge[] = [];
    const byId = new Map<string, PlacedNode>();

    interface TreeItem {
      id: string;
      pid: number | null;
      kind: 'root' | 'mid' | 'leaf' | 'cluster';
      depth: number;
      title: string;
      subtitle: string;
      sqlSnippet: string;
      badge: string;
      metric: string;
      lockObject?: string;
      edgeLabel: string;
      memberPids: number[];
      children: TreeItem[];
    }

    const buildItem = (node: LockTreeNode, depth: number): TreeItem => {
      const rawChildren = node.children ?? [];
      const hasNestedChildren = rawChildren.some((c) => (c.children?.length ?? 0) > 0);
      const childItems: TreeItem[] = [];

      if (hasNestedChildren || rawChildren.length <= MAX_VISIBLE_LEAVES_PER_PARENT) {
        for (const ch of rawChildren) {
          childItems.push(buildItem(ch, depth + 1));
        }
      } else {
        const visible = rawChildren.slice(0, MAX_VISIBLE_LEAVES_PER_PARENT - 1);
        const folded = rawChildren.slice(MAX_VISIBLE_LEAVES_PER_PARENT - 1);
        for (const ch of visible) {
          childItems.push(buildItem(ch, depth + 1));
        }
        const maxFoldWait = Math.max(...folded.map((f) => f.waitSec ?? f.session.durationSec ?? 0));
        const firstPid = folded[0]?.session.id;
        const lastPid = folded[folded.length - 1]?.session.id;
        childItems.push({
          id: `cluster:${node.session.id}:${firstPid}`,
          pid: firstPid ?? null,
          kind: 'cluster',
          depth: depth + 1,
          title: t('monitor.topoClusterTitle', { count: folded.length.toLocaleString(locale) }),
          subtitle: firstPid && lastPid ? `PID #${firstPid}..#${lastPid} · ${folded[0].session.user}` : '',
          sqlSnippet: folded[0]?.session.sql || '',
          badge: folded[0]?.lockKind || 'WAIT',
          metric: t('monitor.waitSecSummary', { sec: maxFoldWait.toFixed(1) }),
          lockObject: folded[0]?.lockObject,
          edgeLabel: folded[0]?.lockKind ? `${folded[0].lockKind} ×${folded.length}` : `×${folded.length}`,
          memberPids: folded.map((f) => f.session.id),
          children: [],
        });
      }

      const isRoot = Boolean(node.isRoot) || depth === 0;
      const isMid = !isRoot && childItems.length > 0;
      const secVal = isRoot
        ? Math.round(node.session.txAgeSec ?? node.session.durationSec)
        : Number((node.waitSec ?? node.session.durationSec).toFixed(1));

      return {
        id: `pid:${node.session.id}`,
        pid: node.session.id,
        kind: isRoot ? 'root' : isMid ? 'mid' : 'leaf',
        depth,
        title: `PID #${node.session.id}`,
        subtitle: `${node.session.user}@${node.session.host}`,
        sqlSnippet: node.session.sql || node.session.state || node.session.command,
        badge: isRoot
          ? t('monitor.rootBlockerBadge')
          : `${node.lockKind || 'WAIT'}${node.blockedCount > 0 ? ` · ×${node.blockedCount}` : ''}`,
        metric: isRoot
          ? t('monitor.topoRootMetric', { count: node.blockedCount, sec: secVal })
          : t('monitor.waitSecSummary', { sec: secVal.toFixed(1) }),
        lockObject: node.lockObject,
        edgeLabel: node.lockKind ? `${node.lockKind} · ${secVal}s` : `${secVal}s`,
        memberPids: [node.session.id],
        children: childItems,
      };
    };

    const roots = graph.roots.map((r) => buildItem(r, 0));

    // Measure subtree leaf slots so parent nodes vertically center cleanly against their children
    const leafSpan = (it: TreeItem): number =>
      it.children.length === 0 ? 1 : it.children.reduce((acc, c) => acc + leafSpan(c), 0);

    let maxDepth = 0;
    const place = (it: TreeItem, startSlot: number, parentId: string | null) => {
      if (it.depth > maxDepth) maxDepth = it.depth;
      const span = leafSpan(it);
      const centerSlot = startSlot + (span - 1) / 2;
      const x = PAD_X + it.depth * (NODE_W + COL_GAP);
      const y = PAD_Y + centerSlot * (NODE_H + ROW_GAP);

      const placed: PlacedNode = {
        id: it.id,
        pid: it.pid,
        kind: it.kind,
        depth: it.depth,
        x,
        y,
        w: NODE_W,
        h: NODE_H,
        title: it.title,
        subtitle: it.subtitle,
        sqlSnippet: it.sqlSnippet,
        badge: it.badge,
        metric: it.metric,
        lockObject: it.lockObject,
        lockLabel: it.edgeLabel,
        parentId,
        memberPids: it.memberPids,
      };
      nodes.push(placed);
      byId.set(placed.id, placed);

      if (parentId) {
        const parent = byId.get(parentId);
        if (parent) {
          edges.push({
            id: `${parentId}->${placed.id}`,
            from: parent,
            to: placed,
            label: it.edgeLabel,
            tone: parent.kind === 'root' ? 'danger' : 'warn',
          });
        }
      }

      let cursor = startSlot;
      for (const ch of it.children) {
        const chSpan = leafSpan(ch);
        place(ch, cursor, placed.id);
        cursor += chSpan;
      }
    };

    let rootSlot = 0;
    for (const r of roots) {
      const span = leafSpan(r);
      place(r, rootSlot, null);
      rootSlot += span;
    }

    const totalSlots = Math.max(1, rootSlot);
    const width = PAD_X * 2 + (maxDepth + 1) * NODE_W + maxDepth * COL_GAP;
    const height = PAD_Y * 2 + totalSlots * NODE_H + Math.max(0, totalSlots - 1) * ROW_GAP;

    return { nodes, edges, width, height };
  }, [graph.roots, locale, t]);

  const primaryRoot = useMemo(() => {
    if (!graph.roots.length) return null;
    return [...graph.roots].sort((a, b) => b.blockedCount - a.blockedCount || b.maxWaitSec - a.maxWaitSec)[0];
  }, [graph.roots]);

  const maxWaitSec = useMemo(() => {
    let maxW = 0;
    const visit = (n: LockTreeNode) => {
      maxW = Math.max(maxW, n.waitSec ?? 0, n.maxWaitSec ?? 0);
      for (const c of n.children ?? []) visit(c);
    };
    for (const r of graph.roots) visit(r);
    return maxW;
  }, [graph.roots]);

  const primaryLockObject = useMemo(() => {
    for (const r of graph.roots) {
      for (const c of r.children ?? []) {
        if (c.lockObject) return c.lockObject;
      }
    }
    return '—';
  }, [graph.roots]);

  return (
    <div className="lock-topo-shell">
      <div className="lock-topo-kpis">
        <div className="lock-topo-kpi danger">
          <span className="lock-topo-kpi-label">{t('monitor.topoKpiRoots')}</span>
          <strong className="mono">{graph.totalRoots.toLocaleString(locale)}</strong>
        </div>
        <div className="lock-topo-kpi warn">
          <span className="lock-topo-kpi-label">{t('monitor.topoKpiWaiters')}</span>
          <strong className="mono">{graph.totalWaiters.toLocaleString(locale)}</strong>
        </div>
        <div className="lock-topo-kpi">
          <span className="lock-topo-kpi-label">{t('monitor.topoKpiMaxWait')}</span>
          <strong className="mono">{maxWaitSec.toFixed(1)}s</strong>
        </div>
        <div className="lock-topo-kpi">
          <span className="lock-topo-kpi-label">{t('monitor.topoKpiTargetObj')}</span>
          <strong className="mono" title={primaryLockObject}>
            {primaryLockObject}
          </strong>
        </div>
      </div>

      <div className="lock-topo-bar">
        <div className="lock-topo-legend">
          <span className="lock-legend-item">
            <i className="dot danger" />
            {t('monitor.topoLegendRoot')}
          </span>
          <span className="lock-legend-item">
            <i className="dot warn" />
            {t('monitor.topoLegendMid')}
          </span>
          <span className="lock-legend-item">
            <i className="dot neutral" />
            {t('monitor.topoLegendWaiter')}
          </span>
          {selectedPid !== null && (
            <button
              type="button"
              className="btn sm ghost"
              onClick={() => onSelectPid(null)}
            >
              {t('monitor.topoClearFocusBtn', { pid: selectedPid })}
            </button>
          )}
        </div>
        {primaryRoot && (
          <button
            type="button"
            className="btn sm danger"
            onClick={() => onKillRoot(primaryRoot.session.id)}
          >
            <Icon name="shield" size={12} />
            {t('monitor.topoKillPrimaryRootBtn', { pid: primaryRoot.session.id })}
          </button>
        )}
      </div>

      <div className="lock-topo-viewport" role="region" aria-label={t('monitor.topoCanvasAria')}>
        <div
          className="lock-topo-stage"
          style={{ width: layout.width, height: layout.height }}
        >
          <svg
            className="lock-topo-svg"
            width={layout.width}
            height={layout.height}
            viewBox={`0 0 ${layout.width} ${layout.height}`}
            aria-hidden="true"
          >
            <defs>
              <marker id="tf-arrow-danger" viewBox="0 0 10 10" refX="8" refY="5" markerWidth="6" markerHeight="6" orient="auto-start-reverse">
                <path d="M 0 1 L 10 5 L 0 9 z" fill="var(--danger)" />
              </marker>
              <marker id="tf-arrow-warn" viewBox="0 0 10 10" refX="8" refY="5" markerWidth="6" markerHeight="6" orient="auto-start-reverse">
                <path d="M 0 1 L 10 5 L 0 9 z" fill="var(--warn-solid)" />
              </marker>
            </defs>
            {layout.edges.map((e) => {
              const x1 = e.from.x + e.from.w;
              const y1 = e.from.y + e.from.h / 2;
              const x2 = e.to.x - 4;
              const y2 = e.to.y + e.to.h / 2;
              const cx = (x1 + x2) / 2;
              const d = `M ${x1} ${y1} C ${cx} ${y1}, ${cx} ${y2}, ${x2} ${y2}`;
              const active =
                selectedPid !== null &&
                (e.from.memberPids.includes(selectedPid) || e.to.memberPids.includes(selectedPid));
              const stroke = e.tone === 'danger' ? 'var(--danger)' : 'var(--warn-solid)';
              const marker = e.tone === 'danger' ? 'url(#tf-arrow-danger)' : 'url(#tf-arrow-warn)';
              return (
                <path
                  key={e.id}
                  d={d}
                  fill="none"
                  stroke={stroke}
                  strokeWidth={active ? 2.6 : 1.8}
                  strokeOpacity={selectedPid !== null && !active ? 0.35 : 0.9}
                  markerEnd={marker}
                />
              );
            })}
          </svg>

          {layout.nodes.map((n) => {
            const isSelected = selectedPid !== null && n.memberPids.includes(selectedPid);
            const isDimmed = selectedPid !== null && !isSelected;
            return (
              <button
                key={n.id}
                type="button"
                className={`lock-topo-node kind-${n.kind}${isSelected ? ' selected' : ''}${isDimmed ? ' dimmed' : ''}`}
                style={{ left: n.x, top: n.y, width: n.w, height: n.h }}
                onClick={() => {
                  if (n.pid !== null) {
                    onSelectPid(isSelected ? null : n.pid);
                  }
                }}
                title={`${n.title} · ${n.subtitle}\n${n.sqlSnippet}`}
              >
                <div className="lock-topo-node-top">
                  <span className={`lock-topo-badge kind-${n.kind}`}>{n.badge}</span>
                  <span className="lock-topo-metric mono">{n.metric}</span>
                </div>
                <div className="lock-topo-node-main">
                  <span className="mono lock-topo-pid">{n.title}</span>
                  <span className="lock-topo-user mono">{n.subtitle}</span>
                </div>
                <div className="lock-topo-sql mono">{n.sqlSnippet}</div>
              </button>
            );
          })}
        </div>
      </div>
    </div>
  );
}
