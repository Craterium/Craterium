// Per-server metrics: GET /servers/{id}/metrics (see internal/httpapi/metrics.go).

import { get } from './api.ts';

export type MetricsRange = '1h' | '24h' | '7d' | '30d' | '1y';
export const metricsRanges: MetricsRange[] = ['1h', '24h', '7d', '30d', '1y'];

// One raw sample: the live values. null = not measured (an agent too old to
// report usage, or the proxy is off so players are not counted).
export interface ServerSample {
  t: number;
  cpu: number | null; // percent of one core (250 = two and a half cores)
  mem_used: number | null; // bytes
  mem_limit: number | null; // bytes: the container limit, or the heap (-Xmx) for native servers
  players: number | null;
}

// A chart point: averages over the bucket, with peaks.
export interface ServerMetric {
  t: number;
  cpu: number | null;
  cpu_max: number | null;
  mem_used: number | null;
  mem_max: number | null;
  mem_limit: number | null;
  players: number | null;
  players_max: number | null;
}

export interface ServerMetrics {
  range: MetricsRange;
  resolution: 'raw' | '1m' | '1h';
  step: number; // seconds per point
  points: ServerMetric[];
  latest: ServerSample | null;
}

export const getServerMetrics = (id: string, range: MetricsRange) =>
  get<ServerMetrics>(`/servers/${id}/metrics?range=${range}`);

export const getLiveMetrics = (id: string) =>
  get<{ latest: ServerSample | null }>(`/servers/${id}/metrics?range=now`).then((r) => r.latest);

// withGaps inserts an empty point wherever the server was not running, so the
// charts break there instead of drawing a line across the gap.
export function withGaps(points: ServerMetric[], step: number): ServerMetric[] {
  const out: ServerMetric[] = [];
  for (const p of points) {
    const prev = out.at(-1);
    if (prev && p.t - prev.t > step * 2.5) {
      out.push({
        t: prev.t + step,
        cpu: null,
        cpu_max: null,
        mem_used: null,
        mem_max: null,
        mem_limit: null,
        players: null,
        players_max: null,
      });
    }
    out.push(p);
  }
  return out;
}

export const cpuText = (v: number) => `${v < 10 ? v.toFixed(1) : v.toFixed(0)}%`;
