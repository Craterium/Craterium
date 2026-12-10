// The server list's search, filters, sorting and grouping. Pure functions, so
// they are tested without a browser; the view settings stay in this browser.

import type { Server } from './api.ts';
import { isUp } from './servers.ts';

export type StateFilter = 'all' | 'running' | 'stopped' | 'problem';
export type SortKey = 'name' | 'state' | 'players' | 'memory' | 'node' | 'newest';

export interface ListView {
  query: string;
  state: StateFilter;
  sort: SortKey;
  group: boolean;
  /** categories folded away ("" = no category) */
  collapsed: string[];
}

const KEY = 'crt.servers.view';
const defaults: ListView = { query: '', state: 'all', sort: 'name', group: true, collapsed: [] };

/** loadView returns the stored view; the search starts empty every time. */
export function loadView(): ListView {
  try {
    const v = JSON.parse(localStorage.getItem(KEY) ?? '{}');
    return {
      ...defaults,
      state: ['all', 'running', 'stopped', 'problem'].includes(v.state) ? v.state : 'all',
      sort: ['name', 'state', 'players', 'memory', 'node', 'newest'].includes(v.sort) ? v.sort : 'name',
      group: typeof v.group === 'boolean' ? v.group : true,
      collapsed: Array.isArray(v.collapsed) ? v.collapsed.filter((x: unknown) => typeof x === 'string').slice(0, 200) : [],
    };
  } catch {
    return { ...defaults };
  }
}

export function saveView(v: ListView) {
  try {
    localStorage.setItem(KEY, JSON.stringify({ state: v.state, sort: v.sort, group: v.group, collapsed: v.collapsed }));
  } catch {
    // private mode or storage full: the view just is not remembered
  }
}

function matchesState(s: Server, f: StateFilter): boolean {
  switch (f) {
    case 'running':
      return isUp(s.state);
    case 'stopped':
      return s.state === 'stopped';
    case 'problem':
      return s.state === 'crashed' || s.state === 'install_failed';
    default:
      return true;
  }
}

/**
 * filterServers keeps the servers that match every word of query (in name,
 * hostname, software, version, node or category) and the state filter.
 */
export function filterServers(list: Server[], query: string, state: StateFilter): Server[] {
  const words = query.toLowerCase().split(/\s+/).filter(Boolean);
  return list.filter((s) => {
    if (!matchesState(s, state)) return false;
    if (!words.length) return true;
    const hay = [s.name, s.hostname, s.address, s.software, s.mc_version, s.node_name, s.category].join(' ').toLowerCase();
    return words.every((w) => hay.includes(w));
  });
}

// running first, then starting or stopping, then problems, then stopped
const stateRank: Record<string, number> = {
  running: 0,
  starting: 1,
  stopping: 1,
  installing: 1,
  crashed: 2,
  install_failed: 2,
  stopped: 3,
};

const byName = (a: Server, b: Server) => a.name.localeCompare(b.name, undefined, { numeric: true, sensitivity: 'base' });

export function sortServers(list: Server[], key: SortKey): Server[] {
  const out = [...list];
  const cmp: Record<SortKey, (a: Server, b: Server) => number> = {
    name: byName,
    state: (a, b) => (stateRank[a.state] ?? 4) - (stateRank[b.state] ?? 4) || byName(a, b),
    players: (a, b) => Math.max(b.players, 0) - Math.max(a.players, 0) || byName(a, b),
    memory: (a, b) => b.memory_mb - a.memory_mb || byName(a, b),
    node: (a, b) => a.node_name.localeCompare(b.node_name) || byName(a, b),
    newest: (a, b) => b.created_at.localeCompare(a.created_at) || byName(a, b),
  };
  return out.sort(cmp[key]);
}

/** groupServers groups by category, alphabetically; servers without one come last. */
export function groupServers(list: Server[]): { name: string; servers: Server[] }[] {
  const m = new Map<string, Server[]>();
  for (const s of list) {
    const g = m.get(s.category) ?? [];
    g.push(s);
    m.set(s.category, g);
  }
  return [...m.entries()]
    .sort(([a], [b]) => (a === '' ? 1 : b === '' ? -1 : a.localeCompare(b, undefined, { sensitivity: 'base' })))
    .map(([name, servers]) => ({ name, servers }));
}
