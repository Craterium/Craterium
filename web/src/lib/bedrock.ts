// Types and helpers for Bedrock players: the panel's Geyser (Settings,
// GET/PUT /settings/geyser), the public endpoint (GET /bedrock) and Floodgate
// per server (GET/PUT /servers/{id}/bedrock).
import type { Progress } from './progress.ts';

export type GeyserTransport = 'both' | 'nethernet';

export interface GeyserSettings {
  enabled: boolean;
  /** what Bedrock players type: RakNet on UDP, NetherNet signaling on TCP */
  port: number;
  transport: GeyserTransport;
  /** NetherNet media port (UDP); 0 = automatic */
  webrtc_port: number;
  motd: string;
  memory_mb: number;
}

export type GeyserState = 'disabled' | 'stopped' | 'starting' | 'running' | 'stopping' | 'crashed' | 'downloading' | 'blocked' | 'unknown';

/** A port Geyser needs that something else on the host has. */
export interface GeyserConflict {
  port: number;
  protocol: 'tcp' | 'udp';
  holder: { kind: 'server' | 'container' | 'process' | 'unknown'; server_id?: string; name?: string; pid?: number; idle?: boolean };
  server_name?: string;
  text: string;
  fix?: string;
}

/** A server with its own Geyser plugin or mod (GET /settings/geyser/plugins). */
export interface GeyserPlugin {
  server_id: string;
  server_name: string;
  file: string;
  port: number;
  conflict: boolean;
}

export interface GeyserStatus extends GeyserSettings {
  state: GeyserState;
  error?: string;
  /** native, docker:host, docker:container:<id> */
  runtime?: string;
  version?: string;
  latest?: string;
  update_available: boolean;
  started_at?: string;
  restarts: number;
  next_restart?: string;
  proxy_port: number;
  media_port: number;
  proxy_off?: boolean;
  /** the jar download while state is downloading */
  progress?: Progress | null;
  /** set while state is blocked */
  conflicts?: GeyserConflict[];
  suggested_port?: number;
}

export interface BedrockInfo {
  available: boolean;
  enabled: boolean;
  state: GeyserState;
  port: number;
  media_port: number;
  transport: GeyserTransport;
  host?: string;
}

export interface FloodgatePlan {
  supported: boolean;
  reason?: string;
  label?: string;
  source?: 'geysermc' | 'modrinth';
  dir?: string;
  note?: string;
}

export interface ServerBedrock {
  enabled: boolean;
  floodgate_plan: FloodgatePlan;
  geyser_enabled: boolean;
  geyser_running: boolean;
  bedrock_port: number;
  address?: string;
  jar?: string;
  jar_disabled?: boolean;
  latest?: string;
  update_available: boolean;
  key_ok: boolean;
  restart_needed: boolean;
  fabric_api?: boolean;
  error?: string;
}

export const DEFAULT_BEDROCK_PORT = 19132;

/** Whether a server from GET /servers or /network takes Bedrock players (its "bedrock" field). */
export function acceptsBedrock(s: object): boolean {
  return (s as { bedrock?: boolean }).bedrock === true;
}

/** What a Bedrock player enters: the server's hostname, and the port when it is not the default. */
export function bedrockAddress(hostname: string, port: number): { host: string; port: number; showPort: boolean } {
  return { host: hostname, port, showPort: port !== DEFAULT_BEDROCK_PORT };
}

/** The ports to open in a firewall for the settings, e.g. "TCP+UDP 19132, UDP 19133". */
export function firewallPorts(s: Pick<GeyserSettings, 'port' | 'transport' | 'webrtc_port'>): string {
  const media = mediaPort(s);
  return media === s.port ? `TCP+UDP ${s.port}` : `TCP+UDP ${s.port}, UDP ${media}`;
}

/** NetherNet's media port as Geyser will use it (see internal/geyser.Settings.MediaPort). */
export function mediaPort(s: Pick<GeyserSettings, 'port' | 'transport' | 'webrtc_port'>): number {
  if (s.webrtc_port > 0) return s.webrtc_port;
  return s.transport === 'nethernet' ? s.port : s.port + 1;
}

/** A label for how Geyser runs. */
export function runtimeLabel(rt?: string): string {
  if (!rt) return '';
  if (rt === 'native') return 'Native Java';
  if (rt === 'docker:host') return 'Docker, host network';
  if (rt.startsWith('docker:container:')) return "Docker, the panel's network";
  return rt;
}

/** The state shown on the card, as a Status component state. */
export function statusState(s: GeyserState): 'running' | 'starting' | 'stopped' | 'error' {
  switch (s) {
    case 'running':
      return 'running';
    case 'starting':
    case 'downloading':
      return 'starting';
    case 'stopping':
      return 'starting';
    case 'crashed':
    case 'blocked':
      return 'error';
    default:
      return 'stopped';
  }
}
