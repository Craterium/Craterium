// Copies, test copy refreshes and moves of servers (internal/httpapi/transfer.go).

import type { InstallStep } from './components/InstallProgress.svelte';
import type { Progress } from './progress.ts';

export type TransferKind = 'clone' | 'refresh' | 'move';

export interface TransferStep {
  id: string;
  label: string;
  status: 'pending' | 'active' | 'done' | 'failed' | 'skipped';
  detail?: string;
  progress?: Progress | null;
}

export interface TransferRecord {
  id: string;
  server_id: string;
  kind: TransferKind;
  source_id: string;
  from_node: string;
  to_node: string;
  status: 'running' | 'done' | 'failed';
  error: string;
  created_at: string;
  finished_at: string | null;
}

/** GET /servers/{id}/transfer: the running or last job of a server */
export interface TransferView {
  transfer: TransferRecord | null;
  running: boolean;
  options?: Record<string, unknown>;
  report?: { steps: TransferStep[]; warnings: string[] | null; result?: string };
  /** POST /clone only: the new server */
  server?: { id: string; name: string };
}

/** the answer to a dry run: what would happen */
export interface TransferPlan {
  node_name: string;
  port: number;
  port_note?: string;
  warnings: string[] | null;
}

/** the job's steps in the shape InstallProgress draws */
export function installSteps(steps: TransferStep[] | null | undefined): InstallStep[] {
  return (steps ?? []).map((s) => ({
    id: s.id,
    label: s.label,
    status: s.status,
    detail: s.detail,
    progress: -1,
    ...(s.progress ? { done: s.progress.done, total: s.progress.total, unit: s.progress.unit, rate: s.progress.rate } : {}),
  }));
}

/** the step that runs now, for a one-line status */
export function activeStep(v: TransferView | null | undefined): TransferStep | null {
  return v?.report?.steps?.find((s) => s.status === 'active') ?? null;
}

export const kindLabel: Record<TransferKind, string> = {
  clone: 'Copying',
  refresh: 'Refreshing',
  move: 'Moving',
};

/** "Copying", "Refresh failed" …: a short headline for a job */
export function headline(v: TransferView | null | undefined): string {
  const t = v?.transfer;
  if (!t) return '';
  const done: Record<TransferKind, string> = { clone: 'Copy', refresh: 'Refresh', move: 'Move' };
  if (v.running) return kindLabel[t.kind];
  return t.status === 'failed' ? `${done[t.kind]} failed` : `${done[t.kind]} finished`;
}

/** what a refresh with this scope takes from the main server */
export function scopeText(scope: 'all' | 'configs'): string {
  return scope === 'all'
    ? 'Everything: worlds, plugins, mods and configs. The test copy keeps its port and stays without RCON.'
    : 'Plugins, mods and config files. The test copy keeps its world, its port, its RCON settings and its message of the day.';
}

/** what anonymising does not reach (docs/decisions.md) */
export const notAnonymised = [
  'Plugin databases (SQLite, MySQL) and other plugin data that holds names or UUIDs inside files',
  'Names inside player data files and the world: signs, books, named items, maps',
  'Chat history kept by plugins',
];
