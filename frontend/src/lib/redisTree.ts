import type { GroupInfo } from '../demo/catalog';
import type { RedisSearchKeyItem } from '../types';

export function hasRedisGlobMeta(raw: string): boolean {
  const s = raw.trim();
  for (let i = 0; i < s.length; i++) {
    const ch = s[i];
    if (ch === '\\' && i + 1 < s.length) {
      i++;
      continue;
    }
    if (ch === '*' || ch === '?' || ch === '[') return true;
  }
  return false;
}

export function matchRedisFilter(candidate: string, rawFilter: string, caseInsensitive = true): boolean {
  const f = rawFilter.trim();
  if (!f) return true;
  if (!hasRedisGlobMeta(f)) {
    return caseInsensitive
      ? candidate.toLowerCase().includes(f.toLowerCase())
      : candidate.includes(f);
  }
  let reSrc = '^';
  for (let i = 0; i < f.length; i++) {
    const ch = f[i];
    if (ch === '\\' && i + 1 < f.length) {
      reSrc += f[i + 1].replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
      i++;
    } else if (ch === '*') {
      reSrc += '.*';
    } else if (ch === '?') {
      reSrc += '.';
    } else if (ch === '[') {
      const end = f.indexOf(']', i + 1);
      if (end > i) {
        let inner = f.slice(i + 1, end);
        if (inner.startsWith('!')) inner = '^' + inner.slice(1);
        reSrc += `[${inner}]`;
        i = end;
      } else {
        reSrc += '\\[';
      }
    } else {
      reSrc += ch.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
    }
  }
  reSrc += '$';
  try {
    return new RegExp(reSrc, caseInsensitive ? 'is' : 's').test(candidate);
  } catch {
    return caseInsensitive
      ? candidate.toLowerCase().includes(f.toLowerCase())
      : candidate.includes(f);
  }
}

export interface RedisTreeFolder {
  kind: 'folder';
  id: string;
  label: string;
  prefix: string;
  scanPattern: string;
  keyCount: number;
  children: RedisTreeNode[];
}

export interface RedisTreeLeaf {
  kind: 'leaf';
  id: string;
  label: string;
  group: GroupInfo;
  scanPattern: string;
  isSingleKey: boolean;
}

export type RedisTreeNode = RedisTreeFolder | RedisTreeLeaf;

/**
 * Splits a concrete Redis key on delimiter while keeping `{hashTag}` content intact.
 */
export function splitConcreteRedisKeySegments(key: string, delimiter = ':'): string[] {
  const s = key.trim();
  if (!s) return [];
  const raw: string[] = [];
  let braceDepth = 0;
  let cur = '';
  for (let i = 0; i < s.length; i++) {
    const ch = s[i];
    if (ch === '{') {
      braceDepth++;
      cur += ch;
    } else if (ch === '}') {
      braceDepth = Math.max(0, braceDepth - 1);
      cur += ch;
    } else if (ch === delimiter && braceDepth === 0) {
      if (cur.length > 0) {
        raw.push(cur);
        cur = '';
      }
    } else {
      cur += ch;
    }
  }
  if (cur.length > 0) raw.push(cur);
  return raw;
}

/**
 * Splits a Redis key or pattern by delimiter while keeping `{hashTag}` content intact.
 * Trailing `:*` segments stay attached to their predecessor so we avoid empty wrapper folders.
 */
export function splitRedisPatternSegments(pattern: string, delimiter = ':'): string[] {
  const raw = splitConcreteRedisKeySegments(pattern, delimiter);
  const firstWild = raw.findIndex((seg) => seg.includes('*'));
  if (firstWild === 0) {
    return [raw.join(delimiter)];
  }
  if (firstWild > 0) {
    if (firstWild === raw.length - 1 && raw[firstWild] === '*' && raw.length >= 2) {
      return [...raw.slice(0, -2), `${raw[raw.length - 2]}${delimiter}*`];
    }
    return [...raw.slice(0, firstWild), raw.slice(firstWild).join(delimiter)];
  }
  return raw;
}

export function redisPatternForGroup(g: GroupInfo): string {
  if (g.kind === 'single') {
    return g.templateName || g.key;
  }
  let pat = g.namePattern && g.namePattern.trim() ? g.namePattern : g.key.replace(/^@/, '');
  if (g.route?.params?.length) {
    for (const p of g.route.params) {
      pat = pat.replace(new RegExp(`\\{${p}\\}`, 'g'), '*');
    }
  } else if (g.key.startsWith('@')) {
    pat = pat.replace(/\{[A-Za-z_]\w*\}/g, '*');
  }
  if (!pat.includes('*')) {
    pat = `${pat.replace(/:+$/, '')}:*`;
  }
  return pat;
}

interface MutableFolder {
  segment: string;
  prefix: string;
  keyCount: number;
  subfolders: Map<string, MutableFolder>;
  leaves: RedisTreeLeaf[];
}

export function buildRedisPrefixTree(groups: GroupInfo[], delimiter = ':'): RedisTreeNode[] {
  const root: MutableFolder = {
    segment: '',
    prefix: '',
    keyCount: 0,
    subfolders: new Map(),
    leaves: [],
  };

  for (const g of groups) {
    const isSingleKey = g.kind === 'single' && g.count <= 1;
    const rawPattern = isSingleKey ? g.templateName || g.key : redisPatternForGroup(g);
    const segments = splitRedisPatternSegments(rawPattern, delimiter);
    if (segments.length <= 1) {
      root.leaves.push({
        kind: 'leaf',
        id: g.key,
        label: segments[0] ?? (g.displayName || g.key),
        group: g,
        scanPattern: rawPattern,
        isSingleKey,
      });
      root.keyCount += g.count;
      continue;
    }

    let cursor = root;
    cursor.keyCount += g.count;
    for (let i = 0; i < segments.length - 1; i++) {
      const seg = segments[i];
      const nextPrefix = cursor.prefix ? `${cursor.prefix}${delimiter}${seg}` : seg;
      let child = cursor.subfolders.get(seg);
      if (!child) {
        child = {
          segment: seg,
          prefix: nextPrefix,
          keyCount: 0,
          subfolders: new Map(),
          leaves: [],
        };
        cursor.subfolders.set(seg, child);
      }
      child.keyCount += g.count;
      cursor = child;
    }
    const leafLabel = segments[segments.length - 1];
    cursor.leaves.push({
      kind: 'leaf',
      id: g.key,
      label: leafLabel,
      group: g,
      scanPattern: rawPattern,
      isSingleKey,
    });
  }

  const freeze = (f: MutableFolder): RedisTreeNode[] => {
    const folders: RedisTreeFolder[] = Array.from(f.subfolders.values())
      .map((sf) => ({
        kind: 'folder' as const,
        id: sf.prefix,
        label: sf.segment,
        prefix: sf.prefix,
        scanPattern: `${sf.prefix}${delimiter}*`,
        keyCount: sf.keyCount,
        children: freeze(sf),
      }))
      .sort((a, b) => b.keyCount - a.keyCount || a.label.localeCompare(b.label));

    const leaves = [...f.leaves].sort((a, b) => b.group.count - a.group.count || a.label.localeCompare(b.label));
    return [...folders, ...leaves];
  };

  return freeze(root);
}

export interface RedisSearchTreeFolder {
  kind: 'folder';
  id: string;
  label: string;
  prefix: string;
  scanPattern: string;
  keyCount: number;
  children: RedisSearchTreeNode[];
}

export interface RedisSearchTreeLeaf {
  kind: 'leaf';
  id: string;
  label: string;
  item: RedisSearchKeyItem;
}

export type RedisSearchTreeNode = RedisSearchTreeFolder | RedisSearchTreeLeaf;

export function buildRedisSearchPrefixTree(items: RedisSearchKeyItem[], delimiter = ':'): RedisSearchTreeNode[] {
  interface MutableSearchFolder {
    segment: string;
    prefix: string;
    keyCount: number;
    subfolders: Map<string, MutableSearchFolder>;
    leaves: RedisSearchTreeLeaf[];
  }

  const root: MutableSearchFolder = {
    segment: '',
    prefix: '',
    keyCount: 0,
    subfolders: new Map(),
    leaves: [],
  };

  for (const item of items) {
    const segs = splitConcreteRedisKeySegments(item.key, delimiter);
    if (segs.length <= 1) {
      root.leaves.push({
        kind: 'leaf',
        id: item.key,
        label: item.key,
        item,
      });
      root.keyCount++;
      continue;
    }

    let cursor = root;
    cursor.keyCount++;
    for (let i = 0; i < segs.length - 1; i++) {
      const seg = segs[i];
      const nextPrefix = cursor.prefix ? `${cursor.prefix}${delimiter}${seg}` : seg;
      let child = cursor.subfolders.get(seg);
      if (!child) {
        child = {
          segment: seg,
          prefix: nextPrefix,
          keyCount: 0,
          subfolders: new Map(),
          leaves: [],
        };
        cursor.subfolders.set(seg, child);
      }
      child.keyCount++;
      cursor = child;
    }
    cursor.leaves.push({
      kind: 'leaf',
      id: item.key,
      label: segs[segs.length - 1],
      item,
    });
  }

  const freeze = (f: MutableSearchFolder): RedisSearchTreeNode[] => {
    const folders: RedisSearchTreeFolder[] = Array.from(f.subfolders.values())
      .map((sf) => ({
        kind: 'folder' as const,
        id: sf.prefix,
        label: sf.segment,
        prefix: sf.prefix,
        scanPattern: `${sf.prefix}${delimiter}*`,
        keyCount: sf.keyCount,
        children: freeze(sf),
      }))
      .sort((a, b) => b.keyCount - a.keyCount || a.label.localeCompare(b.label));

    const leaves = [...f.leaves].sort((a, b) => a.item.key.localeCompare(b.item.key));
    return [...folders, ...leaves];
  };

  return freeze(root);
}

/**
 * Formats a Redis key for compact tab display, keeping the distinguishing tail
 * segments visible while middle-eliding long namespace prefixes.
 */
export function formatRedisTabKey(key: string, maxLen = 28): string {
  const s = key.trim();
  if (s.length <= maxLen) return s;

  const segments = splitRedisPatternSegments(s, ':');
  if (segments.length <= 1) {
    const headLen = Math.max(6, Math.floor((maxLen - 1) * 0.5));
    const tailLen = Math.max(4, maxLen - headLen - 1);
    return `${s.slice(0, headLen)}…${s.slice(-tailLen)}`;
  }

  const maxTail = Math.floor(maxLen * 0.6);
  let tail = `:${segments[segments.length - 1]}`;
  if (segments.length >= 3) {
    const twoSegs = `:${segments[segments.length - 2]}:${segments[segments.length - 1]}`;
    if (twoSegs.length <= maxTail) {
      tail = twoSegs;
    }
  }
  if (tail.length > maxTail) {
    tail = `:${segments[segments.length - 1].slice(-Math.max(4, maxTail - 1))}`;
  }

  const headBudget = Math.max(5, maxLen - tail.length - 1);
  const head = s.slice(0, headBudget).replace(/[:_]+$/, '') || s.slice(0, headBudget);
  return `${head}…${tail}`;
}

/**
 * Splits a Redis key into an ellipsis-friendly namespace prefix and a preserved
 * trailing identifier (`:tail` or `:sub:tail`) so CSS middle-truncation keeps
 * the business ID readable.
 */
export function splitRedisKeyDisplay(key: string): { prefix: string; tail: string } {
  if (!key.includes(':')) {
    return { prefix: '', tail: key };
  }

  const colonIndices: number[] = [];
  let braceDepth = 0;
  for (let i = 0; i < key.length; i++) {
    const ch = key[i];
    if (ch === '{') braceDepth++;
    else if (ch === '}') braceDepth = Math.max(0, braceDepth - 1);
    else if (ch === ':' && braceDepth === 0) colonIndices.push(i);
  }

  if (colonIndices.length === 0) {
    return { prefix: '', tail: key };
  }

  let splitAt = colonIndices[colonIndices.length - 1];
  if (colonIndices.length >= 2) {
    const prevSplit = colonIndices[colonIndices.length - 2];
    const lastSegLen = key.length - splitAt - 1;
    const lastTwoLen = key.length - prevSplit;
    if (lastSegLen <= 8 && lastTwoLen <= 28) {
      splitAt = prevSplit;
    }
  }

  if (splitAt === 0) {
    return { prefix: '', tail: key };
  }
  return {
    prefix: key.slice(0, splitAt),
    tail: key.slice(splitAt),
  };
}
