// Notifications: the in-panel inbox (bell) and the channels admins set up
// (Settings, Notifications). Channel secrets are write-only: the API only
// says whether one is set.

export type Severity = 'info' | 'success' | 'warning' | 'error';

export interface InboxItem {
  id: string;
  type: string;
  severity: Severity;
  title: string;
  body: string;
  server_id?: string;
  node_id?: string;
  link?: string;
  count: number;
  created_at: string;
  read_at: string | null;
}

export interface InboxPage {
  items: InboxItem[];
  unread: number;
  more: boolean;
}

export type ChannelType = 'panel' | 'discord' | 'ntfy' | 'pushover' | 'webhook' | 'email';

export interface EventInfo {
  type: string;
  label: string;
  group: string;
  severity: Severity;
  default: boolean;
  server: boolean;
  admin_only: boolean;
}

export interface SecretState {
  set: boolean;
  hint?: string;
}

export interface Channel {
  id: string;
  name: string;
  type: ChannelType;
  enabled: boolean;
  events: string[];
  servers: string[];
  allow_private: boolean;
  config: Record<string, string>;
  secrets: Record<string, SecretState>;
  last_attempt_at: string | null;
  last_success_at: string | null;
  last_error: string;
  last_error_at: string | null;
  sent: number;
  failed: number;
  queued: number;
}

export interface ChannelList {
  channels: Channel[];
  events: EventInfo[];
}

export interface NotifySettings {
  coalesce_minutes: number;
  disk_percent: number;
  login_threshold: number;
}

export interface TestResult {
  ok: boolean;
  error?: string;
  channel?: Channel;
}

/** What an edit sends: secrets only when typed, cleared ones by name. */
export interface ChannelInput {
  type?: ChannelType;
  name: string;
  enabled: boolean;
  events: string[];
  servers: string[];
  allow_private: boolean;
  config: Record<string, string>;
  secrets: Record<string, string>;
  clear_secrets: string[];
}

export const channelTypes: { type: ChannelType; label: string; icon: string; blurb: string }[] = [
  { type: 'panel', label: 'In-panel', icon: 'bell', blurb: 'The bell in the panel, per user.' },
  { type: 'discord', label: 'Discord', icon: 'chat', blurb: 'A webhook into a Discord channel.' },
  { type: 'ntfy', label: 'ntfy', icon: 'phone', blurb: 'Push to phones through ntfy.sh or your own ntfy server.' },
  { type: 'pushover', label: 'Pushover', icon: 'phone', blurb: 'Push to phones through Pushover (hosted service).' },
  { type: 'webhook', label: 'Webhook', icon: 'link', blurb: 'JSON POST to any URL, optionally signed (HMAC-SHA256).' },
  { type: 'email', label: 'Email', icon: 'mail', blurb: 'Through your SMTP server.' },
];

export function typeInfo(t: ChannelType) {
  return channelTypes.find((c) => c.type === t) ?? channelTypes[0];
}

/** Status glyph state for a severity (Status.svelte). */
export function severityState(s: Severity): 'running' | 'starting' | 'error' | 'info' {
  return s === 'error' ? 'error' : s === 'warning' ? 'starting' : s === 'success' ? 'running' : 'info';
}

export type Health = { state: 'running' | 'error' | 'stopped' | 'starting'; label: string };

/** The delivery state of a channel for its list row. */
export function channelHealth(c: Channel): Health {
  if (!c.enabled) return { state: 'stopped', label: 'Off' };
  const ok = c.last_success_at ? Date.parse(c.last_success_at) : 0;
  const bad = c.last_error_at ? Date.parse(c.last_error_at) : 0;
  if (c.queued > 0) {
    if (bad && bad >= ok) return { state: 'error', label: c.queued === 1 ? 'Failing, retrying' : `Failing, ${c.queued} waiting` };
    return { state: 'starting', label: c.queued === 1 ? 'Sending' : `Sending ${c.queued}` };
  }
  if (bad && bad >= ok) return { state: 'error', label: 'Failing' };
  if (ok) return { state: 'running', label: 'Working' };
  return { state: 'stopped', label: 'Not used yet' };
}

/** "6 events · all servers" */
export function ruleSummary(c: Pick<Channel, 'events' | 'servers'>, serverNames: Record<string, string> = {}): string {
  const ev = c.events.length === 1 ? '1 event' : `${c.events.length} events`;
  if (c.servers.length === 0) return `${ev} · all servers`;
  if (c.servers.length === 1) return `${ev} · ${serverNames[c.servers[0]] ?? '1 server'}`;
  return `${ev} · ${c.servers.length} servers`;
}

/** Groups the catalog in its own order. */
export function groupEvents(events: EventInfo[]): { group: string; events: EventInfo[] }[] {
  const out: { group: string; events: EventInfo[] }[] = [];
  for (const e of events) {
    let g = out.find((x) => x.group === e.group);
    if (!g) out.push((g = { group: e.group, events: [] }));
    g.events.push(e);
  }
  return out;
}

/** The fields an edit sends for a channel as loaded, before the admin changes anything. */
export function toInput(c: Channel): ChannelInput {
  return {
    name: c.name,
    enabled: c.enabled,
    events: [...c.events],
    servers: [...c.servers],
    allow_private: c.allow_private,
    config: { ...c.config },
    secrets: {},
    clear_secrets: [],
  };
}

/** A new channel of a type, with the catalog's default events. */
export function blankInput(type: ChannelType, events: EventInfo[]): ChannelInput {
  const config: Record<string, string> = {
    panel: { audience: 'all' },
    discord: { username: '' },
    ntfy: { server: 'https://ntfy.sh' },
    pushover: { device: '' },
    webhook: {},
    email: { host: '', port: '', security: 'starttls', username: '', from: '', to: '' },
  }[type];
  return {
    type,
    name: typeInfo(type).label,
    enabled: true,
    events: events.filter((e) => e.default).map((e) => e.type),
    servers: [],
    allow_private: false,
    config: { ...config },
    secrets: {},
    clear_secrets: [],
  };
}

/** Drops secrets left empty, so the server keeps the stored ones. */
export function cleanInput(i: ChannelInput): ChannelInput {
  const secrets: Record<string, string> = {};
  for (const [k, v] of Object.entries(i.secrets)) if (v?.trim()) secrets[k] = v.trim();
  // number inputs (the SMTP port) bind numbers; the API takes strings
  const config: Record<string, string> = {};
  for (const [k, v] of Object.entries(i.config)) config[k] = v == null ? '' : String(v);
  return { ...i, config, secrets };
}
