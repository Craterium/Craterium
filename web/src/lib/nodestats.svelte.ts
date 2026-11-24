// Loads node metrics for charts and keeps them fresh.

import { get, type NodeMetric } from './api.ts';

export type Range = '15m' | '1h' | '6h' | '24h';

export class NodeStats {
  points = $state<NodeMetric[]>([]);
  error = $state('');
  range = $state<Range>('1h');
  #timer: ReturnType<typeof setInterval> | undefined;

  constructor(private nodeID: string) {}

  async load() {
    try {
      const res = await get<{ points: NodeMetric[] }>(`/nodes/${this.nodeID}/metrics?range=${this.range}`);
      this.points = res.points;
      this.error = '';
    } catch (e) {
      this.error = e instanceof Error ? e.message : String(e);
    }
  }

  start() {
    this.load();
    this.#timer = setInterval(() => this.load(), 10_000);
    return () => clearInterval(this.#timer);
  }

  get times() {
    return this.points.map((p) => p.t);
  }
  get cpu() {
    return this.points.map((p) => p.cpu);
  }
  get mem() {
    return this.points.map((p) => p.mem_used);
  }
  get latest(): NodeMetric | undefined {
    return this.points.at(-1);
  }
}
