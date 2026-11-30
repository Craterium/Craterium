// Shared helpers for server state and sizing.

import type { ServerState } from './api.ts';

type StatusState = 'running' | 'starting' | 'stopped' | 'error' | 'info';

export const stateInfo: Record<ServerState, { status: StatusState; label: string }> = {
  installing: { status: 'starting', label: 'Installing' },
  install_failed: { status: 'error', label: 'Install failed' },
  stopped: { status: 'stopped', label: 'Stopped' },
  starting: { status: 'starting', label: 'Starting' },
  running: { status: 'running', label: 'Running' },
  stopping: { status: 'starting', label: 'Stopping' },
  crashed: { status: 'error', label: 'Crashed' },
  unknown: { status: 'info', label: 'Node offline' },
};

export const isUp = (s: ServerState) => s === 'running' || s === 'starting' || s === 'stopping';

/** RAM guidance per kind of software, in MB. */
export function ramAdvice(kind: string, software: string): { min: number; rec: number; why: string } {
  if (kind === 'proxy') return { min: 512, rec: 1024, why: 'Proxies need little memory; 1 GB handles hundreds of players.' };
  if (kind === 'loader' || kind === 'hybrid' || /forge|fabric|quilt/.test(software))
    return { min: 4096, rec: 6144, why: 'Modded servers load a lot into memory. 6 GB fits most packs; large packs want 8 to 10 GB.' };
  return { min: 2048, rec: 4096, why: '4 GB is plenty for up to about 20 players on Paper or vanilla. Add more for big worlds or many plugins.' };
}

export function mb(n: number): string {
  return n >= 1024 ? `${(n / 1024).toFixed(n % 1024 === 0 ? 0 : 1)} GB` : `${n} MB`;
}
