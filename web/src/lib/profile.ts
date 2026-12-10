// The player profile (internal/playerprofile in Go): one player across the
// servers the user can see.

// No runtime imports from api.ts: the unit tests load this file in Node.
import type { ServerState } from './api.ts';
import type { Op, PlayerBan } from './players.ts';

export interface ProfileServer {
  server_id: string;
  server_name: string;
  kind: string;
  state: ServerState;
  /** the server has lists (not a proxy, installed) */
  supported: boolean;
  /** how a change applies now: console command, file edit, or not now ('') */
  apply: 'console' | 'file' | '';
  apply_note?: string;
  /** how this server knows the player (for the players API) */
  name: string;
  whitelisted: boolean;
  op?: Op;
  ban?: PlayerBan;
  in_name_cache: boolean;
  online_since?: string;
  first_seen?: string;
  last_seen?: string;
  sessions: number;
  played_seconds: number;
  last_left?: string;
  can_manage: boolean;
  error?: string;
}

export interface ProfileSession {
  server_id: string;
  server_name: string;
  name: string;
  start: string;
  end: string;
}

export interface PlayerProfile {
  query: string;
  found: boolean;
  name: string;
  uuid: string;
  names: string[];
  uuids: string[];
  edition: 'java' | 'bedrock';
  from_mojang?: boolean;
  mojang_error?: string;
  online: { server_id: string; server_name: string; since: string }[];
  proxy_online: boolean;
  servers: ProfileServer[];
  sessions: ProfileSession[];
  unreadable: { server_id: string; server_name: string; error: string }[];
  skins: boolean;
}

/** The API path of a profile. */
export function profileAPI(q: string): string {
  return '/players/profile?q=' + encodeURIComponent(q.trim());
}

/** Where a player's profile lives. */
export function profileHref(nameOrUUID: string): string {
  return '/players/' + encodeURIComponent(nameOrUUID.trim());
}

/** Same rule as the Go side (privacy): a name (Floodgate's "." allowed) or a UUID. */
export function validQuery(q: string): boolean {
  q = q.trim();
  return /^[.A-Za-z0-9_]{1,17}$/.test(q) || /^[0-9a-f]{8}-?[0-9a-f]{4}-?[0-9a-f]{4}-?[0-9a-f]{4}-?[0-9a-f]{12}$/i.test(q);
}

/** A duration in seconds as "2 h 5 min", "45 min", "under a minute". */
export function duration(seconds: number): string {
  if (seconds < 60) return 'under a minute';
  const m = Math.floor(seconds / 60);
  if (m < 60) return `${m} min`;
  const h = Math.floor(m / 60);
  if (h < 48) return m % 60 ? `${h} h ${m % 60} min` : `${h} h`;
  const d = Math.floor(h / 24);
  return h % 24 ? `${d} d ${h % 24} h` : `${d} d`;
}

/** The length of a session between two ISO times. */
export function sessionLength(start: string, end: string): string {
  return duration(Math.max(0, (new Date(end).getTime() - new Date(start).getTime()) / 1000));
}

/** Java names can be opped, banned and kicked; Bedrock names (Floodgate's prefix) only whitelisted. */
export const javaName = (n: string) => /^[A-Za-z0-9_]{3,16}$/.test(n);

/** What the profile can do on one server, from what it says. */
export function actionsFor(s: ProfileServer): { whitelist: boolean; op: boolean; ban: boolean; kick: boolean; why: string } {
  const none = { whitelist: false, op: false, ban: false, kick: false };
  if (!s.can_manage || !s.supported) return { ...none, why: '' };
  if (s.error && !s.apply) return { ...none, why: 'The lists could not be read.' };
  if (!s.apply) return { ...none, why: s.apply_note || 'Wait until the server is running or stopped.' };
  const java = javaName(s.name);
  return {
    whitelist: !!s.name,
    op: java,
    ban: java,
    kick: java && s.apply === 'console' && !!s.online_since,
    why: java ? '' : 'Bedrock players can only be whitelisted here.',
  };
}
