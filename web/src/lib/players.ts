// Types and helpers for the players tab (internal/players in Go).

import { post, put } from './api.ts';
import type { ServerState } from './api.ts';

export interface Player {
  name: string;
  uuid: string;
}

export interface Op extends Player {
  level: number;
  bypasses_player_limit: boolean;
}

export interface PlayerBan extends Player {
  reason: string;
  source: string;
  created: string | null;
  expires: string | null;
  /** the server's ban is permanent; the panel lifts it at `expires` */
  lifted_by_panel: boolean;
}

export interface ServerIPBan {
  ip: string;
  reason: string;
  source: string;
  created: string | null;
  expires: string | null;
  lifted_by_panel: boolean;
}

export interface PlayerProperties {
  whitelist: boolean;
  enforce_whitelist: boolean;
  online_mode: boolean;
  op_permission_level: number;
  max_players: number;
}

/** how the server identifies players */
export type UUIDMode = 'online' | 'offline' | 'proxy';

export interface PlayersOverview {
  /** false for Velocity: it has no whitelist, ops or bans files */
  supported: boolean;
  state: ServerState;
  /** how a change applies now: by console command, by editing the files, or not at all ('') */
  apply: 'console' | 'file' | '';
  apply_note?: string;
  uuid_mode: UUIDMode;
  properties: PlayerProperties;
  whitelist: Player[];
  ops: Op[];
  bans: PlayerBan[];
  /** null for viewers: they only see the count */
  ip_bans: ServerIPBan[] | null;
  ip_ban_count: number;
  problems: string[];
  /** the panel serves skin heads */
  skins: boolean;
  /** the online list comes from the built-in proxy */
  proxy_online: boolean;
}

export interface OnlinePlayer {
  name: string;
  uuid: string;
  since: string | null;
}

export interface OnlineList {
  source: 'proxy' | 'console' | 'none';
  players: OnlinePlayer[];
  max?: number;
  note?: string;
  at: string;
}

export type PlayerAction =
  | 'whitelist.add'
  | 'whitelist.remove'
  | 'whitelist.toggle'
  | 'op.add'
  | 'op.remove'
  | 'ban.add'
  | 'ban.remove'
  | 'ipban.add'
  | 'ipban.remove'
  | 'kick';

export interface PlayerChange {
  action: PlayerAction;
  name?: string;
  ip?: string;
  reason?: string;
  level?: number;
  bypasses_player_limit?: boolean;
  expires_at?: string | null;
  enabled?: boolean;
  enforce?: boolean;
}

export interface PlayerResult {
  via: 'console' | 'file';
  reply: string;
  name?: string;
  uuid?: string;
}

export function changePlayers(serverID: string, c: PlayerChange) {
  return post<{ result: PlayerResult; players: PlayersOverview }>(`/servers/${serverID}/players`, c);
}

export function setPlayerSkins(enabled: boolean) {
  return put<{ enabled: boolean }>('/settings/player-skins', { enabled });
}

/** Same rule as the Go side: 3 to 16 letters, digits or underscores. */
export const validName = (s: string) => /^[A-Za-z0-9_]{3,16}$/.test(s);

/** Mojang accounts have version 4 UUIDs; offline-mode UUIDs are version 3 and have no skin. */
export const hasSkin = (uuid: string) => /^[0-9a-f]{8}-?[0-9a-f]{4}-?4/i.test(uuid);

// ---- placeholder heads, drawn in the browser from the UUID (or name) ----

function hash(s: string): number {
  // FNV-1a
  let h = 0x811c9dc5;
  for (let i = 0; i < s.length; i++) {
    h ^= s.charCodeAt(i);
    h = Math.imul(h, 0x01000193);
  }
  return h >>> 0;
}

const skins = ['#f0c8a0', '#e0ac7e', '#c68b59', '#a0663c', '#7a4a2a', '#5a3620'];
const hairs = ['#2a1d12', '#4b3020', '#7a4f26', '#c8a050', '#e8d080', '#8a8a8a', '#a03a2a', '#3a4a6a', '#1c1c1c'];
const eyes = ['#3a5a9a', '#2f6a3a', '#5a3a20', '#4a4a4a', '#6a3a8a'];

/** An 8x8 face as rows of colors, the same for the same seed. */
export function placeholderFace(seed: string): string[][] {
  let h = hash(seed.toLowerCase());
  const pick = <T>(list: T[]) => {
    const v = list[h % list.length];
    h = Math.imul(h ^ (h >>> 15), 0x2c1b3c6d) >>> 0;
    return v;
  };
  const skin = pick(skins);
  const hair = pick(hairs);
  const eye = pick(eyes);
  const style = pick([0, 1, 2, 3]);
  const shade = shadeOf(skin);
  const rows: string[][] = [];
  for (let y = 0; y < 8; y++) {
    const row: string[] = [];
    for (let x = 0; x < 8; x++) {
      let c = skin;
      // hair: top rows, sides; style changes the fringe and length
      if (y === 0 || (y === 1 && style !== 3) || (y === 1 && (x < 2 || x > 5))) c = hair;
      if (y === 2 && (x === 0 || x === 7 || (style === 1 && x < 3) || (style === 2 && x > 4))) c = hair;
      if (style === 0 && y >= 2 && y <= 4 && (x === 0 || x === 7)) c = hair;
      // eyes
      if (y === 4 && (x === 1 || x === 5)) c = '#ffffff';
      if (y === 4 && (x === 2 || x === 6)) c = eye;
      // nose and mouth
      if (y === 5 && (x === 3 || x === 4)) c = shade;
      if (y === 6 && x >= 2 && x <= 5) c = style === 3 ? hair : shade;
      row.push(c);
    }
    rows.push(row);
  }
  return rows;
}

function shadeOf(hex: string): string {
  const n = parseInt(hex.slice(1), 16);
  const f = (v: number) => Math.max(0, Math.round(v * 0.72));
  return '#' + [f(n >> 16), f((n >> 8) & 255), f(n & 255)].map((v) => v.toString(16).padStart(2, '0')).join('');
}

// ---- ban durations ----

export const durations: { label: string; hours: number }[] = [
  { label: 'Permanent', hours: 0 },
  { label: '1 hour', hours: 1 },
  { label: '1 day', hours: 24 },
  { label: '7 days', hours: 24 * 7 },
  { label: '30 days', hours: 24 * 30 },
];

/** expires_at for a duration in hours, or a custom local date-time; null = permanent */
export function expiresAt(hours: number | 'custom', custom: string): string | null {
  if (hours === 'custom') return custom ? new Date(custom).toISOString() : null;
  if (!hours) return null;
  return new Date(Date.now() + hours * 3600_000).toISOString();
}

export const levelNames: Record<number, string> = {
  1: 'Bypass spawn protection',
  2: 'Cheat commands, command blocks',
  3: 'Multiplayer management (kick, ban, op)',
  4: 'Everything, including stop',
};
