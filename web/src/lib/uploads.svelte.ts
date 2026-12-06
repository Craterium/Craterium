// The Files tab's upload queue, one per server. It lives outside the
// component, so uploads keep going (and stay visible) when the user switches
// tabs or folders; the server page shows a badge on the Files tab meanwhile.

import { message } from './api.ts';
import { files } from './files.ts';

export type UploadState = 'queued' | 'uploading' | 'done' | 'failed' | 'cancelled';

export interface UploadItem {
  id: number;
  path: string;
  size: number;
  loaded: number;
  state: UploadState;
  error?: string;
}

/** files uploaded at the same time; each goes up in parallel parts itself (upload.ts) */
const PARALLEL = 2;

let nextID = 0;

export class UploadQueue {
  items = $state<UploadItem[]>([]);
  /** bytes per second over the last few seconds, 0 when idle */
  rate = $state(0);

  #serverID: string;
  #blobs = new Map<number, File>();
  #ctrls = new Map<number, AbortController>();
  #pumping = false;
  #samples: { t: number; bytes: number }[] = [];
  #timer: ReturnType<typeof setInterval> | undefined;
  #listeners = new Set<() => void>();

  constructor(serverID: string) {
    this.#serverID = serverID;
  }

  get active() {
    return this.items.filter((u) => u.state === 'queued' || u.state === 'uploading').length;
  }
  get failed() {
    return this.items.filter((u) => u.state === 'failed').length;
  }
  get done() {
    return this.items.filter((u) => u.state === 'done').length;
  }
  /** bytes of the files that are still meant to go up (not cancelled or failed) */
  get totalBytes() {
    return this.items.reduce((n, u) => (u.state === 'cancelled' || u.state === 'failed' ? n : n + u.size), 0);
  }
  get loadedBytes() {
    return this.items.reduce((n, u) => (u.state === 'cancelled' || u.state === 'failed' ? n : n + u.loaded), 0);
  }
  /** seconds left at the current rate, or null when unknown */
  get eta(): number | null {
    if (!this.active || this.rate <= 0) return null;
    return (this.totalBytes - this.loadedBytes) / this.rate;
  }

  /** onSettled runs whenever a batch of uploads ends (to refresh a listing) */
  onSettled(f: () => void) {
    this.#listeners.add(f);
    return () => this.#listeners.delete(f);
  }

  add(list: { file: File; path: string }[]) {
    for (const { file, path } of list) {
      const id = nextID++;
      this.items.push({ id, path, size: file.size, loaded: 0, state: 'queued' });
      this.#blobs.set(id, file);
    }
    this.#pump();
  }

  cancel(id: number) {
    const u = this.items.find((x) => x.id === id);
    if (!u) return;
    if (u.state === 'queued') {
      u.state = 'cancelled';
      this.#blobs.delete(id);
    } else if (u.state === 'uploading') {
      this.#ctrls.get(id)?.abort();
    }
  }

  cancelAll() {
    for (const u of this.items) this.cancel(u.id);
  }

  /** retry puts failed uploads back in the queue (their files are still in memory) */
  retry(id?: number) {
    for (const u of this.items) {
      if ((id === undefined || u.id === id) && u.state === 'failed' && this.#blobs.has(u.id)) {
        u.state = 'queued';
        u.loaded = 0;
        u.error = undefined;
      }
    }
    this.#pump();
  }

  /** clear drops finished, cancelled and failed uploads from the list */
  clear() {
    for (const u of this.items) if (u.state !== 'queued' && u.state !== 'uploading') this.#blobs.delete(u.id);
    this.items = this.items.filter((u) => u.state === 'queued' || u.state === 'uploading');
  }

  async #pump() {
    if (this.#pumping) return;
    this.#pumping = true;
    this.#start();
    const api = files(this.#serverID);
    try {
      const worker = async () => {
        for (;;) {
          const u = this.items.find((x) => x.state === 'queued');
          if (!u) return;
          u.state = 'uploading';
          const ctrl = new AbortController();
          this.#ctrls.set(u.id, ctrl);
          try {
            await api.upload(u.path, this.#blobs.get(u.id)!, (loaded) => (u.loaded = loaded), ctrl.signal);
            u.state = 'done';
            u.loaded = u.size;
            this.#blobs.delete(u.id);
          } catch (e) {
            if (ctrl.signal.aborted) {
              u.state = 'cancelled';
              this.#blobs.delete(u.id);
            } else {
              // kept in memory so "Retry" can send it again
              u.state = 'failed';
              u.error = message(e);
            }
          } finally {
            this.#ctrls.delete(u.id);
          }
        }
      };
      await Promise.all(Array.from({ length: PARALLEL }, worker));
    } finally {
      this.#pumping = false;
      this.#stop();
      for (const f of this.#listeners) f();
    }
  }

  // ---- speed and leaving the page ----

  #warn = (e: BeforeUnloadEvent) => {
    e.preventDefault();
  };

  #start() {
    this.#samples = [];
    window.addEventListener('beforeunload', this.#warn);
    this.#timer ??= setInterval(() => this.#sample(), 1000);
  }

  #stop() {
    window.removeEventListener('beforeunload', this.#warn);
    clearInterval(this.#timer);
    this.#timer = undefined;
    this.rate = 0;
  }

  #sample() {
    const now = performance.now();
    // done counts too: a file that finished in this second still moved bytes
    const bytes = this.items.reduce((n, u) => n + (u.state === 'uploading' || u.state === 'done' ? u.loaded : 0), 0);
    this.#samples.push({ t: now, bytes });
    while (this.#samples.length > 6) this.#samples.shift();
    const first = this.#samples[0];
    if (this.#samples.length > 1 && now > first.t) this.rate = Math.max(0, ((bytes - first.bytes) * 1000) / (now - first.t));
  }
}

const queues = new Map<string, UploadQueue>();

/** uploadQueue returns the server's queue, made on first use */
export function uploadQueue(serverID: string): UploadQueue {
  let q = queues.get(serverID);
  if (!q) {
    q = new UploadQueue(serverID);
    queues.set(serverID, q);
  }
  return q;
}

/** eta formats seconds left as "about 2 min" */
export function etaText(s: number | null): string {
  if (s == null || !isFinite(s)) return '';
  if (s < 5) return 'a few seconds left';
  if (s < 90) return `about ${Math.round(s / 5) * 5} s left`;
  if (s < 3600) return `about ${Math.round(s / 60)} min left`;
  return `about ${(s / 3600).toFixed(1)} h left`;
}
