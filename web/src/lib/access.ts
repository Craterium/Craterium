// Per-server permissions: a user's global role plus extra rights an admin
// grants on one server (internal/httpapi/access.go). Grants only add.

// types only: the tests run this file without the API client
import type { Role } from './api.ts';

export type Right =
  | 'view'
  | 'console'
  | 'chat'
  | 'power'
  | 'files.read'
  | 'files.write'
  | 'secrets'
  | 'config'
  | 'players'
  | 'plugins'
  | 'backups'
  | 'schedules'
  | 'settings'
  | 'resources'
  | 'sftp'
  | 'database';

export interface RightInfo {
  id: Right;
  label: string;
  hint: string;
}

/** every right, in the server's order */
export const RIGHTS: RightInfo[] = [
  { id: 'view', label: 'View', hint: 'See the server, its status and stats' },
  { id: 'console', label: 'Console', hint: 'Send console commands' },
  { id: 'chat', label: 'Chat', hint: 'Send in-game chat from the panel (everyone can read it)' },
  { id: 'power', label: 'Power', hint: 'Start, stop, restart and kill' },
  { id: 'files.read', label: 'Read files', hint: 'Browse and download single files. Secret files are hidden and passwords masked without Secrets.' },
  { id: 'files.write', label: 'Write files', hint: 'Edit, upload, rename and delete files (includes Secrets)' },
  { id: 'secrets', label: 'Secrets', hint: 'See keys, tokens and passwords in files; download folders and backups' },
  { id: 'config', label: 'Config', hint: 'Config editor and Code of Conduct' },
  { id: 'players', label: 'Players', hint: 'Whitelist, operators, bans, kicks' },
  { id: 'plugins', label: 'Plugins', hint: 'Install, update, toggle and remove plugins or mods' },
  { id: 'backups', label: 'Backups', hint: 'Take, download and restore backups' },
  { id: 'schedules', label: 'Schedules', hint: 'Create, change and run schedules' },
  { id: 'settings', label: 'Settings', hint: 'Name, hostname, category, autostart and sleep' },
  { id: 'resources', label: 'Resources', hint: 'Change RAM and the CPU limit' },
  { id: 'sftp', label: 'SFTP', hint: 'Turn on SFTP and manage its login' },
  { id: 'database', label: 'Database', hint: "The server's MariaDB database" },
];

export const rightLabel = (r: string) => RIGHTS.find((x) => x.id === r)?.label ?? r;

/** rights that run code as the panel's own user on a native server: admins only there */
export const CODE_RIGHTS: Right[] = ['files.write', 'plugins', 'sftp'];

const moderator: Right[] = ['view', 'console', 'chat', 'players'];
const operator: Right[] = [...moderator, 'power', 'config', 'backups', 'schedules', 'files.read'];
const manager: Right[] = [...operator, 'files.write', 'secrets', 'plugins', 'settings', 'sftp', 'database'];

/** rights an admin is warned about before granting them */
export const RIGHT_WARNINGS: Partial<Record<Right, string>> = {
  secrets:
    'Secrets shows passwords, tokens and keys in this server\'s files (database logins, bot tokens, the forwarding secret) and lets the user download folders and backups.',
  resources:
    'Resources lets the user change how much RAM and CPU this server takes from the node, up to what the node has. Too much starves the other servers on it.',
};

export const PRESETS: { name: string; rights: Right[] }[] = [
  { name: 'Moderator', rights: moderator },
  { name: 'Operator', rights: operator },
  { name: 'Manager', rights: manager },
];

/** the preset that matches rights exactly, or "" */
export function presetOf(rights: readonly string[]): string {
  const want = new Set(rights);
  const p = PRESETS.find((p) => p.rights.length === want.size && p.rights.every((r) => want.has(r)));
  return p?.name ?? '';
}

/** sorts rights in the server's order and drops unknown ones */
export function normalize(rights: readonly string[]): Right[] {
  return RIGHTS.map((r) => r.id).filter((r) => rights.includes(r));
}

/** whether a server (or a rights list) gives right r to the signed-in user */
export function has(on: { rights?: readonly string[] } | readonly string[] | null | undefined, r: Right): boolean {
  if (!on) return false;
  const list = Array.isArray(on) ? on : (on as { rights?: readonly string[] }).rights;
  return !!list?.includes(r);
}

export interface Grant {
  user_id: string;
  username: string;
  display_name: string;
  role: Role;
  /** sees only the servers assigned to them; a grant is that assignment */
  restricted: boolean;
  /** what was granted */
  rights: Right[];
  /** role plus grant on the server as it runs now */
  effective: Right[];
  updated_at: string;
}

export interface AccessList {
  grants: Grant[];
  /** what each global role gives on this server without grants */
  role_rights: Record<Role, Right[]>;
  /** rights that cannot be granted while the server runs natively */
  native_locked: Right[];
}

/** a user's grant on one server, as listed on the Users page */
export interface UserGrant {
  server_id: string;
  server_name: string;
  rights: Right[];
}

/** the admin API: GET /servers/{id}/access, PUT and DELETE /servers/{id}/access/{user} */
export const accessPath = (serverID: string, userID = '') => `/servers/${serverID}/access` + (userID ? `/${userID}` : '');
