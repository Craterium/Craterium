// Disk quotas: the panel measures each server folder in the background and
// refuses its own writes beyond the quota (internal/quota).

export interface DiskStatus {
  /** 0 = unlimited */
  quota_bytes: number;
  /** -1 = unknown (not measured yet, or the node's agent cannot) */
  used_bytes: number;
  measured_at: string | null;
  state: 'unknown' | 'ok' | 'warning' | 'over';
  warn_percent: number;
  note?: string;
  over_since?: string;
  stop_at?: string;
}

export interface FSInfo {
  type: string;
  mount?: string;
  project_quota: boolean;
  capable: boolean;
}

export interface DiskView extends DiskStatus {
  stop_minutes: number;
  /** the local node's file system, admins only */
  fs?: FSInfo;
}

export type QuotaUnit = 'MB' | 'GB';

/** splits a quota in MB into what the form shows: whole GB when it is one */
export function splitQuota(mb: number): { value: number; unit: QuotaUnit } {
  if (mb > 0 && mb % 1024 === 0) return { value: mb / 1024, unit: 'GB' };
  return { value: mb, unit: 'MB' };
}

/** the form's value in MB; null when it is not a valid quota */
export function joinQuota(value: number, unit: QuotaUnit): number | null {
  if (!Number.isFinite(value) || value < 0) return null;
  const mb = Math.round(unit === 'GB' ? value * 1024 : value);
  return mb <= 64 * 1024 * 1024 ? mb : null;
}

/** share of the quota used, 0 to 100 (more when over); null without both numbers */
export function percent(d: Pick<DiskStatus, 'quota_bytes' | 'used_bytes'>): number | null {
  if (d.quota_bytes <= 0 || d.used_bytes < 0) return null;
  return (d.used_bytes / d.quota_bytes) * 100;
}

export function formatBytes(n: number): string {
  if (n < 1024) return `${n} B`;
  const units = ['KB', 'MB', 'GB', 'TB', 'PB'];
  let v = n / 1024;
  let i = 0;
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024;
    i++;
  }
  return `${v.toFixed(v < 10 ? 1 : 0)} ${units[i]}`;
}

/** one line for the details panel: "3.2 GB of 10 GB", "3.2 GB", "unknown" */
export function usageLabel(d: DiskStatus): string {
  if (d.used_bytes < 0) return d.quota_bytes > 0 ? `? of ${formatBytes(d.quota_bytes)}` : 'not measured yet';
  if (d.quota_bytes > 0) return `${formatBytes(d.used_bytes)} of ${formatBytes(d.quota_bytes)}`;
  return formatBytes(d.used_bytes);
}
