// Types and helpers for the network page (GET /network), the dashboard's
// events (GET /events) and player counts.

import type { ServerState, WakeMode } from './api.ts';

export interface RouteServer {
  id: string;
  name: string;
  kind: string;
  node_id: string;
  node_name: string;
  state: ServerState;
  installed: boolean;
  sleep: boolean;
  wake_mode: WakeMode;
  /** -1 when the proxy is off */
  players: number;
  /** -1 when unknown */
  max_players: number;
}

export type DnsStatus = 'ok' | 'partial' | 'other' | 'unknown' | 'unresolved';

export interface DnsCheck {
  status: DnsStatus;
  ips: string[];
  error?: string;
}

export interface NetworkRoute {
  /** "" is the default server's catch-all: players who connect by IP or an unknown name */
  hostname: string;
  /** what players type; "" when not known */
  address: string;
  default: boolean;
  server: RouteServer;
  /** null for the catch-all route */
  dns: DnsCheck | null;
}

export interface PanelAddrs {
  /** host of the panel's public URL; "" for localhost */
  public_host: string;
  public_host_ips: string[];
  local_ips: string[];
  /** at least one public address is known, so "points elsewhere" is meaningful */
  known: boolean;
}

export interface NetworkView {
  proxy_enabled: boolean;
  listen: string;
  port: number;
  /** total over every server; -1 when the proxy is off */
  players: number;
  panel: PanelAddrs;
  routes: NetworkRoute[];
  unrouted: RouteServer[];
}

export interface PanelEvent {
  at: string;
  action: string;
  /** "" = the panel itself (a player woke it, idle stop, schedules) */
  user_name: string;
  server_id: string;
  /** "" when the server was deleted */
  server_name: string;
  detail: string;
}

/** "3/20", "3" when the limit is unknown, "" when the proxy is off. */
export function playerCount(players: number, max: number): string {
  if (players < 0) return '';
  return max >= 0 ? `${players}/${max}` : String(players);
}

type StatusState = 'running' | 'starting' | 'stopped' | 'error' | 'info';

/** State shown for a route or server: a stopped server that sleeps is "sleeping". */
export function routeState(state: ServerState, sleep: boolean, installed = true): { status: StatusState; label: string } {
  if (!installed && state === 'stopped') return { status: 'info', label: 'Not installed' };
  switch (state) {
    case 'running':
      return { status: 'running', label: 'Running' };
    case 'starting':
      return { status: 'starting', label: 'Starting' };
    case 'stopping':
      return { status: 'starting', label: 'Stopping' };
    case 'installing':
      return { status: 'starting', label: 'Installing' };
    case 'crashed':
      return { status: 'error', label: 'Crashed' };
    case 'install_failed':
      return { status: 'error', label: 'Install failed' };
    case 'unknown':
      return { status: 'info', label: 'Node offline' };
    default:
      return sleep ? { status: 'info', label: 'Sleeping' } : { status: 'stopped', label: 'Stopped' };
  }
}

export const wakeLabel: Record<WakeMode, string> = {
  limbo: 'Limbo',
  hold: 'Hold',
  kick: 'Kick',
};

export const dnsInfo: Record<DnsStatus, { status: StatusState; label: string }> = {
  ok: { status: 'running', label: 'Points here' },
  partial: { status: 'starting', label: 'Partly here' },
  other: { status: 'error', label: 'Points elsewhere' },
  unknown: { status: 'info', label: 'Cannot tell' },
  unresolved: { status: 'error', label: 'No record' },
};

const eventText: Record<string, string> = {
  'server.created': 'created',
  'server.deleted': 'deleted',
  'server.reinstall': 'reinstalled',
  'server.start': 'started',
  'server.stop': 'stopped',
  'server.restart': 'restarted',
  'server.kill': 'killed',
  'server.wake': 'woke up',
  'server.sleep': 'went to sleep',
  'backup.created': 'backup taken',
  'backup.restore': 'backup restored',
  'schedule.run': 'schedule run',
};

export function eventLabel(action: string): string {
  return eventText[action] ?? action;
}

const eventIcons: Record<string, string> = {
  'server.created': 'plus',
  'server.deleted': 'trash',
  'server.reinstall': 'refresh',
  'server.start': 'play',
  'server.stop': 'stop',
  'server.restart': 'restart',
  'server.kill': 'close',
  'server.wake': 'bolt',
  'server.sleep': 'moon',
  'backup.created': 'backup',
  'backup.restore': 'restore',
  'schedule.run': 'calendar',
};

export function eventIcon(action: string): string {
  return eventIcons[action] ?? 'info';
}
