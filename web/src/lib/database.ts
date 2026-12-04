// A server's own MariaDB (GET/PUT/DELETE /servers/{id}/database) and the
// panel's phpMyAdmin (GET/PUT /settings/phpmyadmin). See docs/decisions.md,
// "Databases".

export interface DatabaseStatus {
  exists: boolean;
  /** missing, created, running, restarting, exited, ... */
  state: string;
  /** starting, healthy, unhealthy, "" */
  health: string;
  image?: string;
  digest?: string;
  started_at?: string;
  oom_killed?: boolean;
  host_port?: number;
}

export interface DatabaseConnection {
  host: string;
  port: number;
  database: string;
  user: string;
  password: string;
  jdbc_url: string;
  /** docker: the server's container by alias; native: the node's 127.0.0.1; panel-network: a panel container on a bridge */
  via: 'docker' | 'native' | 'panel-network';
  host_port: number;
}

export interface ServerDatabase {
  supported: boolean;
  reason?: string;
  agent_too_old?: boolean;
  offline?: boolean;
  exists: boolean;
  enabled: boolean;
  memory_mb: number;
  backup: boolean;
  image: string;
  image_digest?: string;
  created_at?: string;
  status?: DatabaseStatus;
  status_error?: string;
  /** the database right: credentials, logs, restart, phpMyAdmin */
  can_view: boolean;
  /** the settings right: on/off, memory, backups, delete data */
  can_manage: boolean;
  /** only with can_view */
  connection?: DatabaseConnection;
  phpmyadmin: { enabled: boolean; available: boolean; reason?: string };
}

export interface PhpMyAdminSettings {
  enabled: boolean;
  /** 0 = the panel's port + 1 */
  port: number;
  /** "" = the panel's URL with the port */
  public_url: string;
}

export interface PhpMyAdminStatus {
  enabled: boolean;
  running: boolean;
  health?: string;
  error?: string;
  url?: string;
  listen?: string;
  image: string;
  digest?: string;
  docker: boolean;
}

export interface PhpMyAdminView extends PhpMyAdminSettings {
  effective_port: number;
  status: PhpMyAdminStatus;
}

export interface PhpMyAdminToken {
  url: string;
  token: string;
  expires_at: string;
}

export type DbState = 'running' | 'starting' | 'stopped' | 'error';

/** the status glyph and word for a database */
export function dbState(d: ServerDatabase): { state: DbState; label: string } {
  if (!d.enabled) return { state: 'stopped', label: d.exists ? 'Off (data kept)' : 'Off' };
  const st = d.status;
  if (!st) return { state: 'error', label: d.offline ? 'Node offline' : 'Unknown' };
  if (st.state === 'missing') return { state: 'stopped', label: 'Not created' };
  if (st.state !== 'running') return { state: 'error', label: st.oom_killed ? 'Out of memory' : st.state };
  if (st.health === 'healthy') return { state: 'running', label: 'Running' };
  if (st.health === 'unhealthy') return { state: 'error', label: 'Unhealthy' };
  return { state: 'starting', label: 'Starting' };
}

/** where the connection works from, in words */
export function viaText(c: DatabaseConnection): string {
  switch (c.via) {
    case 'docker':
      return 'From the server’s container (its own network, by the name "database").';
    case 'panel-network':
      return 'From the panel’s container network (the panel runs in Docker on a bridge network).';
    default:
      return 'On the node’s 127.0.0.1 only: the server and tools on that machine reach it, nothing else.';
  }
}

/**
 * Opens phpMyAdmin in a new tab. The tab is opened at once (inside the click,
 * so no popup blocker stops it), then sent to the gate with the one-time token
 * in the fragment: it never reaches a server log or the history, and the
 * gate's page posts it. The new tab loses its handle on the panel's window.
 */
export async function openSignon(getToken: () => Promise<PhpMyAdminToken>) {
  const w = window.open('', '_blank');
  try {
    const t = await getToken();
    if (!w) throw new Error('The browser blocked the new tab. Allow pop-ups for the panel and try again.');
    w.opener = null;
    w.location.href = `${t.url}#${encodeURIComponent(t.token)}`;
  } catch (e) {
    w?.close();
    throw e;
  }
}
