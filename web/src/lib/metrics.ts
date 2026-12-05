// Per-server metrics: GET /servers/{id}/metrics (see internal/httpapi/metrics.go).

import { get } from "./api.ts";

export type MetricsRange = "1h" | "24h" | "7d" | "30d" | "1y";
export const metricsRanges: MetricsRange[] = ["1h", "24h", "7d", "30d", "1y"];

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
  resolution: "raw" | "1m" | "1h";
  step: number; // seconds per point
  points: ServerMetric[];
  latest: ServerSample | null;
}

export const getServerMetrics = (id: string, range: MetricsRange) =>
  get<ServerMetrics>(`/servers/${id}/metrics?range=${range}`);

export const getLiveMetrics = (id: string) =>
  get<{ latest: ServerSample | null }>(`/servers/${id}/metrics?range=now`).then(
    (r) => r.latest,
  );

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

export const cpuText = (v: number) =>
  `${v < 10 ? v.toFixed(1) : v.toFixed(0)}%`;

// Live tick stats: GET /servers/{id}/tick (internal/tickwatch). The panel asks
// the server with a console command, at most every few seconds.
export interface TickLag {
  at: string;
  behind_ms: number;
  ticks: number;
}

export interface TickStats {
  kind: "paper" | "tick";
  tps?: { window: string; tps: number }[];
  mspt?: { window: string; avg: number; min: number; max: number }[];
  status?: "normal" | "lagging" | "frozen" | "sprinting" | "stepping";
  target_tps?: number;
  avg_ms?: number;
  p50_ms?: number;
  p95_ms?: number;
  p99_ms?: number;
}

export interface TickResult {
  supported: boolean; // false: proxies, Folia, Minecraft before 1.20.3
  running: boolean;
  tps: number;
  mspt: number;
  stats?: TickStats;
  at: string;
  error?: string;
  lag: TickLag[]; // the last hour, newest last
  lag_total: number;
}

export const getTick = (id: string) => get<TickResult>(`/servers/${id}/tick`);

// tickLevel colors TPS and MSPT: 20 TPS needs 50 ms per tick or less.
export function tickLevel(tps: number, mspt: number): "good" | "warn" | "bad" {
  if (tps < 15 || mspt > 50) return "bad";
  if (tps < 19 || mspt > 40) return "warn";
  return "good";
}
