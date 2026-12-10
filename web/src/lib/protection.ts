// Bot protection of the built-in proxy (internal/gameproxy/guard.go):
// rate limits on logins and pings, and "under attack" mode, which lets only
// players seen before log in.

export interface Limit {
  /** at once; 0 = off */
  burst: number;
  per_minute: number;
}

export type ServerOverride = 'always' | 'never';

export interface ProtectionConfig {
  logins: Limit;
  server_logins: Limit;
  address_logins: Limit;
  subnet_logins: Limit;
  pings: Limit;
  address_pings: Limit;
  names_per_address: number;
  auto: boolean;
  auto_threshold: number;
  auto_seconds: number;
  quiet_minutes: number;
  allow_whitelisted: boolean;
  servers: Record<string, ServerOverride>;
}

export interface ProtectionState {
  on: boolean;
  auto: boolean;
  since?: string;
  reason: string;
  by?: string;
}

export interface ProtectionView {
  state: ProtectionState;
  /** refused in the last hour, by reason */
  refused: Record<string, number>;
  /** logins that passed the rate limits in the last hour */
  logins: number;
  suspicious: number;
  threshold: number;
  window: number;
  config: ProtectionConfig;
  can_switch: boolean;
}

/** reasons in display order, with what the panel calls them */
export const REASONS: { id: string; label: string }[] = [
  { id: 'unknown', label: 'Unknown players' },
  { id: 'rate_network', label: 'Too many logins (network)' },
  { id: 'rate_server', label: 'Too many logins (one server)' },
  { id: 'rate_address', label: 'Too many logins (one address)' },
  { id: 'rate_subnet', label: 'Too many logins (one network block)' },
  { id: 'names', label: 'Too many names from one address' },
  { id: 'pings', label: 'Server list pings dropped' },
];

export type LimitKey = 'logins' | 'server_logins' | 'address_logins' | 'subnet_logins' | 'pings' | 'address_pings';

/** the limit rows of the settings form */
export const LIMIT_ROWS: { key: LimitKey; label: string; hint: string }[] = [
  { key: 'logins', label: 'Logins, whole network', hint: 'All servers together.' },
  { key: 'server_logins', label: 'Logins, each server', hint: 'A restart where everyone rejoins must fit in "at once".' },
  { key: 'address_logins', label: 'Logins, each address', hint: 'One IPv4 address or IPv6 /64. Not for local or private addresses (tunnels, LAN).' },
  { key: 'subnet_logins', label: 'Logins, each network block', hint: 'One IPv4 /24 or IPv6 /48.' },
  { key: 'pings', label: 'Server list pings, whole network', hint: 'Over the limit, pings get no answer.' },
  { key: 'address_pings', label: 'Server list pings, each address', hint: '' },
];

/** total refusals in the last hour, pings left out (they are not logins) */
export function refusedLogins(v: Pick<ProtectionView, 'refused'>): number {
  return Object.entries(v.refused).reduce((n, [k, x]) => (k === 'pings' ? n : n + x), 0);
}

/** the mode a server is in for a given global state */
export function serverMode(cfg: Pick<ProtectionConfig, 'servers'>, on: boolean, id: string): 'known' | 'open' {
  const o = cfg.servers[id];
  if (o === 'always') return 'known';
  if (o === 'never') return 'open';
  return on ? 'known' : 'open';
}

/** checks the form before it is sent; returns an error text or '' */
export function validateConfig(c: ProtectionConfig): string {
  for (const r of LIMIT_ROWS) {
    const l = c[r.key];
    if (!Number.isInteger(l.burst) || !Number.isInteger(l.per_minute) || l.burst < 0 || l.per_minute < 0) {
      return `${r.label}: use whole numbers, 0 or more.`;
    }
    if (l.burst > 0 && l.per_minute === 0) return `${r.label}: set a rate per minute, or 0 at once to turn the limit off.`;
  }
  if (c.auto_threshold < 1) return 'The automatic threshold must be at least 1.';
  if (c.auto_seconds < 5 || c.auto_seconds > 300) return 'The automatic window is 5 to 300 seconds.';
  if (c.quiet_minutes < 1 || c.quiet_minutes > 1440) return 'The quiet period is 1 to 1440 minutes.';
  return '';
}
