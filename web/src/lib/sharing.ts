// Shared servers (docs/decisions.md, "Shared servers"): this panel shares a
// server with another one by a code, or shows a server another panel shares.

// types only: the tests run this file without the API client
import type { Right } from './access.ts';
import type { SharedStatus } from './api.ts';

/** a share of one of this panel's servers (GET /servers/{id}/shares) */
export interface Share {
  id: string;
  server_id: string;
  label: string;
  rights: Right[];
  code_expires_at: string | null;
  /** the credential's first characters, once claimed */
  credential_prefix: string;
  expires_at: string | null;
  paused: boolean;
  /** what the other panel said about itself when it claimed the code */
  remote_name: string;
  remote_url: string;
  /** the other panel's user who used it last */
  remote_user: string;
  claimed_at: string | null;
  last_used_at: string | null;
  created_at: string;
  status: ShareStatus;
}

export type ShareStatus = 'waiting' | 'code_expired' | 'active' | 'paused' | 'expired';

export interface ShareList {
  shares: Share[];
  /** rights a share can carry in this version */
  sharable: Right[];
  /** where other panels reach this one; it is part of the code */
  public_url: string;
}

/** a server another panel shares with this one (GET /shared-servers) */
export interface RemoteServer {
  id: string;
  owner_url: string;
  owner_name: string;
  owner_version: string;
  name: string;
  category: string;
  rights: Right[];
  status: SharedStatus;
  message: string;
  allow_private: boolean;
  credential_hint: string;
  last_ok_at: string | null;
  created_at: string;
}

/** the rights a new share starts with */
export const DEFAULT_SHARE_RIGHTS: Right[] = ['view', 'console', 'power'];

/** rights that need a second look before they leave this panel */
export const SHARE_WARNINGS: Partial<Record<Right, string>> = {
  'files.write': "The other panel's users can change any file, including plugins. On this panel that is close to full control of the server.",
  secrets: 'Passwords, tokens and keys in the server files become readable on the other panel.',
  plugins: 'The other panel can install and remove plugins or mods: code that runs on this machine.',
};

export const CODE_HOURS = [
  { hours: 1, label: '1 hour' },
  { hours: 24, label: '24 hours' },
  { hours: 72, label: '3 days' },
  { hours: 168, label: '7 days' },
];

export const SHARE_DAYS = [
  { days: 0, label: 'Never, until revoked' },
  { days: 1, label: 'After 1 day' },
  { days: 7, label: 'After 7 days' },
  { days: 30, label: 'After 30 days' },
  { days: 90, label: 'After 90 days' },
  { days: 365, label: 'After a year' },
];

export const shareStatusLabel: Record<ShareStatus, string> = {
  waiting: 'Code not used yet',
  code_expired: 'Code expired',
  active: 'Active',
  paused: 'Paused',
  expired: 'Ended',
};

export const sharedStatusLabel: Record<SharedStatus, string> = {
  ok: 'Connected',
  unreachable: "Can't reach the owner",
  revoked: 'No longer shared',
  paused: 'Paused by the owner',
  expired: 'Share ended',
  version: 'Versions do not match',
};

/** whether a pasted text looks like a share code (the panel checks it properly) */
export function looksLikeCode(s: string): boolean {
  return /^crt-share:[A-Za-z0-9_-]+\.[a-z2-7]{16}\.[0-9A-Za-z]{43}$/.test(s.replace(/\s+/g, ''));
}

/** tabs that work on a server another panel shares (the rest stay with the owner) */
export const SHARED_TABS = ['console', 'chat', 'players', 'files', 'config', 'plugins', 'coc', 'stats', 'settings'] as const;
