// Changing a server's software or Minecraft version (internal/httpapi/migrate.go).

/** A step of the job, shaped like the install's steps (InstallProgress). */
export interface MigrateStep {
  id: string;
  label: string;
  status: 'pending' | 'active' | 'done' | 'failed' | 'skipped';
  detail?: string;
  progress: number;
}

export interface MigrateSide {
  software: string;
  name: string;
  kind: string;
  version: string;
  build: string;
  stable: boolean;
}

export type Level = 'info' | 'warning' | 'danger';

export interface Consequence {
  level: Level;
  code: string;
  title: string;
  detail: string;
}

export type AddonStatus = 'available' | 'current' | 'not_available' | 'unknown' | 'not_loaded';

export interface AddonCheck {
  file: string;
  enabled: boolean;
  source?: string;
  project_id?: string;
  title?: string;
  url?: string;
  version?: string;
  status: AddonStatus;
  target_id?: string;
  target_version?: string;
  note?: string;
}

export interface MigratePlan {
  from: MigrateSide;
  to: MigrateSide;
  consequences: Consequence[];
  direction: 'same' | 'upgrade' | 'downgrade' | 'unknown';
  downgrade: boolean;
  risky: boolean;
  blockers: string[];
  addons_carry: boolean;
  java: { from: number; to: number; changes: boolean; detail: string; problem?: string };
  addons: { label: string; dir: string; items: AddonCheck[]; checked: boolean; truncated: boolean; lookup_error?: string } | null;
  backup: { available: boolean; problem?: string };
  running: boolean;
  eula_required: boolean;
  unverified: boolean;
  node_name: string;
}

export interface PluginResult {
  file: string;
  title?: string;
  from?: string;
  to?: string;
  status: 'updated' | 'kept' | 'failed' | 'skipped';
  detail?: string;
}

export interface Migration {
  id: string;
  status: 'running' | 'done' | 'failed';
  from_software: string;
  from_version: string;
  from_build: string;
  to_software: string;
  to_version: string;
  to_build: string;
  backup_id: string;
  error: string;
  created_at: string;
  finished_at: string | null;
}

export interface MigrationView {
  migration: Migration | null;
  report?: { steps: MigrateStep[]; plugins: PluginResult[]; backup_note?: string; warnings: string[] };
  running: boolean;
}

export const statusLabel: Record<AddonStatus, string> = {
  available: 'Update available',
  current: 'Already supported',
  not_available: 'No version',
  unknown: 'Unknown',
  not_loaded: 'Not loaded',
};

/** The tone of an addon status: good, warn or bad. */
export function statusTone(s: AddonStatus): 'good' | 'warn' | 'bad' {
  if (s === 'available' || s === 'current') return 'good';
  if (s === 'unknown') return 'warn';
  return 'bad';
}

const order: Record<Level, number> = { danger: 0, warning: 1, info: 2 };

/** Consequences, most serious first (stable within a level). */
export function sortConsequences(list: Consequence[]): Consequence[] {
  return [...list].sort((a, b) => order[a.level] - order[b.level]);
}

export interface Confirmations {
  eula: boolean;
  downgrade: boolean;
  risks: boolean;
  unverified: boolean;
}

/** Why the change cannot be applied yet, or '' when it can. Mirrors the checks of POST /migrate. */
export function blockedBy(p: MigratePlan, c: Confirmations): string {
  if (p.blockers.length) return p.blockers[0];
  if (p.eula_required && !c.eula) return 'Accept the Minecraft EULA.';
  if (p.downgrade && !c.downgrade) return 'Confirm the downgrade.';
  if (p.risky && !c.risks) return 'Confirm the consequences.';
  if (p.unverified && !c.unverified) return 'Confirm the unverified download.';
  return '';
}

/** How many plugins or mods an update would replace. */
export function updatable(p: MigratePlan): number {
  return p.addons?.checked ? p.addons.items.filter((i) => i.status === 'available' && i.enabled).length : 0;
}

/** "Paper 1.21.4 (build 232)" */
export function sideLabel(s: { name?: string; software: string; version: string; build?: string }): string {
  const b = s.build && s.build !== 'latest' ? ` (build ${s.build})` : '';
  return `${s.name || s.software} ${s.version}${b}`;
}
