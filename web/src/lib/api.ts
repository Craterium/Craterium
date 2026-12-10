// Thin fetch wrapper for the panel API (/api/v1). Errors are RFC 9457 problem documents.

export class ApiError extends Error {
  constructor(
    public status: number,
    message: string,
    /** machine-readable reason, e.g. "unverified_download"; "" when none */
    public code = '',
  ) {
    super(message);
  }
}

/** The Craterium API has no sha256 for the jar: the admin may confirm (see UnverifiedConfirm). */
export function isUnverified(e: unknown): boolean {
  return e instanceof ApiError && e.code === 'unverified_download';
}

export async function api<T = unknown>(method: string, path: string, body?: unknown): Promise<T> {
  const init: RequestInit = {
    method,
    credentials: 'same-origin',
    headers: { Accept: 'application/json' },
  };
  if (body !== undefined) {
    init.headers = { ...init.headers, 'Content-Type': 'application/json' };
    init.body = JSON.stringify(body);
  }
  let res: Response;
  try {
    res = await fetch('/api/v1' + path, init);
  } catch {
    throw new ApiError(0, 'The panel is not reachable. Is it running?');
  }
  if (res.status === 204) return undefined as T;
  const text = await res.text();
  let data: any = undefined;
  try {
    data = text ? JSON.parse(text) : undefined;
  } catch {
    // not JSON (e.g. a proxy error page)
  }
  if (!res.ok) {
    throw new ApiError(res.status, data?.detail ?? `Request failed (${res.status} ${res.statusText}).`, typeof data?.code === 'string' ? data.code : '');
  }
  return data as T;
}

export const get = <T>(path: string) => api<T>('GET', path);
export const post = <T>(path: string, body?: unknown) => api<T>('POST', path, body);
export const put = <T>(path: string, body?: unknown) => api<T>('PUT', path, body);
export const patch = <T>(path: string, body?: unknown) => api<T>('PATCH', path, body);
export const del = <T>(path: string) => api<T>('DELETE', path);

export function message(e: unknown): string {
  if (e instanceof Error) return e.message;
  return String(e);
}

// ---- types ----

import type { Right, UserGrant } from './access.ts';
import type { DiskStatus } from './quota.ts';
import type { Progress } from './progress.ts';
import type { AutoRestart, CrashBrief } from './crash.ts';
import type { Countdown } from './countdown.ts';

export interface Instance {
  name: string;
  version: string;
  setup_needed: boolean;
  onboarding_done: boolean;
  /** the saved panel URL; "" before onboarding */
  public_url: string;
  dev: boolean;
  /** the service "Share log" uploads to, e.g. mclo.gs; "" when off */
  log_share: string;
  license: string;
  source: string;
}

export type Role = 'admin' | 'operator' | 'viewer';

export interface User {
  id: string;
  username: string;
  display_name: string;
  role: Role;
  /** sees only the servers assigned to them (a grant on that server) */
  restricted: boolean;
  created_at: string;
  totp?: boolean;
  /** extra rights on single servers (GET /users only) */
  grants?: UserGrant[];
}

export interface Me {
  user: User;
  totp: boolean;
  passkeys: number;
  /** false for accounts made by single sign-on, which have no password */
  password?: boolean;
  /** shown after sign-in until dismissed (e.g. an admin reset the authenticator app) */
  notice?: string;
}

export interface AgentInfo {
  hostname?: string;
  os?: string;
  arch?: string;
  cpus?: number;
  memory_bytes?: number;
  disk_bytes?: number;
  docker?: { available: boolean; version?: string };
  java?: { path: string; version: string; major: number }[];
}

export interface Node {
  id: string;
  name: string;
  created_at: string;
  last_seen_at: string | null;
  agent_version: string;
  info: AgentInfo;
  online: boolean;
  connected_since: string | null;
  local: boolean;
}

export interface NodeMetric {
  t: number;
  cpu: number;
  mem_used: number;
  mem_total: number;
  disk_used: number;
  disk_total: number;
}

export interface ConnectInfo {
  panel_url: string;
  token: string;
  docker: string;
  binary: string;
}

export interface Software {
  id: string;
  name: string;
  category: string;
  lifecycle: { status: string };
  license: { family: string; name: string };
  method: string;
  downloads_available: boolean;
}

export type ServerState =
  | 'installing'
  | 'install_failed'
  | 'stopped'
  | 'starting'
  | 'running'
  | 'stopping'
  | 'crashed'
  /** the server's node is offline, so its state is not known */
  | 'unknown';

export interface ExtraPort {
  port: number;
  protocol: 'tcp' | 'udp';
  name?: string;
}

export interface Server {
  id: string;
  node_id: string;
  node_name: string;
  name: string;
  runtime: 'docker' | 'native';
  software: string;
  kind: string;
  mc_version: string;
  build: string;
  memory_mb: number;
  port: number;
  hostname: string;
  java_major: number;
  install_state: 'pending' | 'installing' | 'installed' | 'failed';
  install_error: string;
  state: ServerState;
  started_at: string | null;
  created_at: string;
  // sleep: the built-in proxy stops the server when idle and starts it when someone joins
  sleep: boolean;
  wake_mode: WakeMode;
  idle_minutes: number;
  offline_motd: string;
  limbo_op_logs: boolean;
  limbo_watermark: boolean;
  /** where players wait in the limbo: void, a small room, or the uploaded structure */
  limbo_world: LimboWorld;
  java_preset: '' | 'aikar' | 'zgc' | 'velocity';
  java_extra: string;
  /** started when the panel starts */
  autostart: boolean;
  /** groups the server in the server list; "" = none */
  category: string;
  /** the proxy sends players who connect by IP or an unknown name here */
  default_server: boolean;
  /** what players type in the client; "" without a hostname or with the proxy off */
  address: string;
  /** players connected through the built-in proxy; -1 when the proxy is off */
  players: number;
  /** max-players from the server's config file (next start); -1 when unknown */
  max_players: number;
  // Docker runtime
  /** cores, 0 = unlimited */
  cpu_limit: number;
  /** "" = Craterium's image for the server's Java */
  docker_image: string;
  /** writable root filesystem and default capabilities */
  docker_relaxed: boolean;
  /** Bedrock players may join through the panel's Geyser (Floodgate installed) */
  bedrock: boolean;
  /** ports opened besides the game port (a web map, voice chat); Docker publishes them */
  extra_ports: ExtraPort[];
  /** Docker: ports plugins open are forwarded from the host */
  plugin_ports: boolean;
  /** the signed-in user's rights on this server: role plus grants (access.ts) */
  rights: Right[];
  /** disk quota of the server folder in MB, 0 = unlimited (admins change it) */
  disk_quota_mb: number;
  /** minutes a running server may stay over the quota before it is stopped; 0 = never */
  disk_stop_minutes: number;
  /** the folder's usage as last measured (quota.ts) */
  disk: DiskStatus;
  /** start again after a crash, at most crash_max times within crash_window_minutes (crash.ts) */
  crash_restart: boolean;
  crash_max: number;
  crash_window_minutes: number;
  /** a pending or abandoned automatic restart; null when none */
  auto_restart: AutoRestart | null;
  /** the latest crash the panel analysed; null when none since it started */
  last_crash: CrashBrief | null;
  /**
   * a restart or stop that warns players first (countdown.ts); null when none.
   * Missing when the panel that runs the server does not know warnings.
   */
  countdown?: Countdown | null;
  /** set on a power answer that did something else than asked ("Nobody is online, so…") */
  notice?: string;
  /** set when another panel runs this server and shares it with this one (sharing.ts) */
  shared?: SharedInfo;
  /** the server this one is a test copy of ("" = none; transfer.ts) */
  copy_of: string;
  /** that server's name; "" when it was deleted */
  copy_of_name: string;
}

/** a server another panel shares with this one, as the server JSON carries it */
export interface SharedInfo {
  owner_name: string;
  owner_url: string;
  status: SharedStatus;
  /** what to tell the user when status is not "ok" */
  message: string;
  last_ok_at: string | null;
}

export type SharedStatus = 'ok' | 'unreachable' | 'revoked' | 'paused' | 'expired' | 'version';

export type WakeMode = 'limbo' | 'hold' | 'kick';
export type LimboWorld = 'void' | 'room' | 'custom';

/** a server's custom limbo structure (GET /servers/{id}/limbo-structure) */
export interface LimboStructure {
  size: [number, number, number];
  blocks: number;
  bytes: number;
  uploaded_at: string;
}

export interface IPBan {
  id: string;
  server_id: string;
  cidr: string;
  reason: string;
  expires_at: string | null;
  created_by: string;
  created_at: string;
}

export interface Version {
  id: string;
  type: string;
  stable: boolean;
  group: string;
}

export interface Passkey {
  id: string;
  name: string;
  created_at: string;
  last_used_at: string | null;
}

/** A personal API token (the secret is only in the answer to creating it). */
export interface ApiToken {
  id: string;
  user_id: string;
  name: string;
  /** the token's first characters, e.g. "crt_AbC123" */
  prefix: string;
  scope: 'read' | 'full';
  /** limited to these server ids; empty = every server */
  servers: string[];
  created_at: string;
  last_used_at: string | null;
  expires_at: string | null;
  expired: boolean;
  /** the owner (admin list only) */
  username?: string;
}

export interface ApiTest {
  ok: boolean;
  error?: string;
  version?: string;
  latency_ms?: number;
  software?: { id: string; name: string; category: string; downloadable: boolean }[];
}

// ---- backups and schedules ----

export type BackupKind = 'manual' | 'scheduled' | 'safety';

export interface Backup {
  id: string;
  server_id: string;
  schedule_id: string;
  kind: BackupKind;
  status: 'running' | 'done' | 'failed';
  /** where the archive is: the node disk and/or S3 */
  storage: ('local' | 's3')[];
  size: number;
  sha256: string;
  note: string;
  /** the uploaded file's name; '' = taken by the panel */
  upload_name: string;
  error: string;
  warnings: string[];
  created_by: string;
  created_at: string;
  finished_at: string | null;
}

/** the task running for a server: one at a time */
export interface BackupOperation {
  kind: 'backup' | 'upload' | 'restore' | 'restore_paths' | 'restart' | 'delete';
  backup_id?: string;
  step: string;
  started_at: string;
  /** how far the step is, where the node can measure it (older agents send none) */
  progress?: Progress | null;
}

export interface BackupList {
  backups: Backup[];
  operation: BackupOperation | null;
  /** paths left out of backups, one pattern per line */
  ignore: string;
  s3_enabled: boolean;
  /** 0 = no limit */
  max_per_server: number;
  safety_keep: number;
  /** the largest archive that can be uploaded, in bytes */
  max_upload: number;
  /** where an uploaded backup goes: the node's disk, S3 only (its agent cannot receive it), or nowhere */
  upload_to: 'node' | 's3' | '';
}

/** one file or folder inside a backup; a folder's size and items count everything below it */
export interface BackupFileEntry {
  name: string;
  path: string;
  type: 'dir' | 'file' | 'symlink';
  size: number;
  mod_time: string;
  items?: number;
  link?: string;
}

/** GET /servers/{id}/backups/{backup}/files: a folder or a search, or the file list still being read */
export type BackupFiles =
  | { state: 'indexing'; started_at: string; progress?: Progress | null }
  | {
      state: 'ready';
      path: string;
      entries: BackupFileEntry[];
      truncated: boolean;
      /** secret files left out (no Secrets right) */
      hidden: number;
      /** the whole backup */
      files: number;
      bytes: number;
      can_secrets: boolean;
      /** where a restore next to the live files goes */
      side_folder: string;
      /** world folders are only restored in place while the server is stopped */
      running: boolean;
    };

export interface BackupFilePreview {
  entry: BackupFileEntry;
  content: string;
  masked: boolean;
}

export type ScheduleKind = 'backup' | 'restart' | 'command';

export interface Schedule {
  id: string;
  server_id: string;
  name: string;
  kind: ScheduleKind;
  cron: string;
  /** command: console commands, one per line */
  payload: string;
  /** restart: in-game countdown */
  warn_seconds: number;
  /** backup: newest backups of this schedule to keep, 0 = all */
  keep: number;
  enabled: boolean;
  last_run: string | null;
  last_status: '' | 'ok' | 'failed' | 'skipped';
  last_error: string;
  next_run: string | null;
  created_at: string;
}

export interface CronPreview {
  ok: boolean;
  error?: string;
  next?: string[];
  timezone?: string;
}

export interface BackupSettings {
  max_per_server: number;
  /** IANA name; "" = the panel host's zone */
  timezone: string;
  host_timezone: string;
  s3: {
    enabled: boolean;
    endpoint: string;
    region: string;
    bucket: string;
    prefix: string;
    access_key: string;
    /** the secret is never sent back */
    secret_set: boolean;
    path_style: boolean;
    keep_local: boolean;
  };
}
