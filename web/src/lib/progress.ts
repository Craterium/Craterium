// Progress of long jobs (pkg/progress in Go): bytes or entries done of a
// total, with a smoothed rate. The panel sends it on backup tasks, install
// steps, Geyser's download and GET /servers/{id}/progress; older agents send
// none, and the UI then shows an indeterminate state.

import { bytes } from './format.ts';

export interface Progress {
  label?: string;
  done: number;
  /** 0 = unknown */
  total: number;
  unit: 'bytes' | 'entries' | string;
  /** units per second, 0 or missing = not known yet */
  rate?: number;
}

/** done/total between 0 and 1, or -1 when the total is unknown */
export function fraction(p: Progress | null | undefined): number {
  if (!p || !(p.total > 0)) return -1;
  return Math.min(1, Math.max(0, p.done / p.total));
}

/** "42%", or "" when unknown */
export function percentText(p: Progress | null | undefined): string {
  const f = fraction(p);
  return f < 0 ? '' : `${Math.floor(f * 100)}%`;
}

/** a size in the binary units the rest of the panel uses */
export function size(n: number): string {
  return n > 0 ? bytes(n) : '0 B';
}

/** "120 MB of 1.2 GB", "1,204 of 5,000 files", "120 MB" when the total is unknown */
export function amountText(p: Progress | null | undefined): string {
  if (!p) return '';
  if (p.unit === 'bytes') return p.total > 0 ? `${size(p.done)} of ${size(p.total)}` : size(p.done);
  if (p.unit !== 'entries') return '';
  const n = (v: number) => v.toLocaleString('en-US');
  return p.total > 0 ? `${n(p.done)} of ${n(p.total)} files` : `${n(p.done)} files`;
}

/** seconds left, or -1 when it cannot be told */
export function etaSeconds(p: Progress | null | undefined): number {
  if (!p || !(p.total > 0) || !(p.rate && p.rate > 0) || p.done >= p.total) return -1;
  return (p.total - p.done) / p.rate;
}

/** "about 3 min left", "under 10 s left", "" when unknown */
export function etaText(p: Progress | null | undefined): string {
  const s = etaSeconds(p);
  if (s < 0) return '';
  if (s < 10) return 'a few seconds left';
  if (s < 60) return `about ${Math.ceil(s / 10) * 10} s left`;
  if (s < 3600) return `about ${Math.round(s / 60)} min left`;
  const h = Math.floor(s / 3600);
  const m = Math.round((s % 3600) / 60);
  return m ? `about ${h} h ${m} min left` : `about ${h} h left`;
}

/** "120 MB of 1.2 GB · about 3 min left" */
export function detailText(p: Progress | null | undefined): string {
  return [amountText(p), etaText(p)].filter(Boolean).join(' · ');
}

/** an install step (serverrt.InstallStep) as a Progress, or null without a measured job */
export function stepProgress(s: { progress: number; done?: number; total?: number; unit?: string; rate?: number; label?: string } | null | undefined): Progress | null {
  if (!s) return null;
  if (s.unit) return { label: s.label, done: s.done ?? 0, total: s.total ?? 0, unit: s.unit, rate: s.rate };
  if (s.progress >= 0) return { label: s.label, done: Math.round(s.progress * 1000), total: 1000, unit: 'parts' };
  return null;
}
