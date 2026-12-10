// Restart after a crash and crash analysis (internal/crashwatch, pkg/crashinfo).

export interface AutoRestart {
  /** scheduled: at is when; waiting: for a backup, restore or the node (reason); gave_up: at is when */
  state: 'scheduled' | 'waiting' | 'gave_up';
  at: string;
  attempt: number;
  max: number;
  /** crashes counted within the window */
  crashes: number;
  reason?: string;
}

export interface CrashBrief {
  at: string;
  title: string;
}

export interface CrashMatch {
  rule: string;
  title: string;
  explanation: string;
  fix: string;
  /** the line of the report or log that matched */
  line: string;
  /** happens again on every start */
  permanent?: boolean;
  /** the server usually keeps running with it */
  minor?: boolean;
}

export interface Culprit {
  kind: 'plugin' | 'mod' | 'package';
  name: string;
  id?: string;
  via: string;
}

export interface CrashAnalysis {
  kind: 'crash_report' | 'jvm_error' | 'log';
  time?: string;
  description?: string;
  exception?: string;
  minecraft_version?: string;
  java_version?: string;
  culprit?: Culprit;
  matches: CrashMatch[];
  crashed: boolean;
  /** when the panel saw the crash */
  at: string;
  /** the report in the server folder; absent when it comes from the console */
  file?: string;
  file_time?: string;
  note?: string;
}

export interface CrashView {
  analysis: CrashAnalysis | null;
  restart: AutoRestart | null;
}

/** limits of the per-server settings (crashwatch.MaxRestarts, MaxWindowMinutes) */
export const maxRestarts = 10;
export const maxWindowMinutes = 1440;

/** "10 s", "1 min", "1 min 30 s" */
export function duration(seconds: number): string {
  const s = Math.max(0, Math.ceil(seconds));
  if (s < 60) return `${s} s`;
  const m = Math.floor(s / 60);
  const r = s % 60;
  return r ? `${m} min ${r} s` : `${m} min`;
}

/** "14:05" in the viewer's time zone */
export function clock(iso: string): string {
  return new Date(iso).toLocaleTimeString(undefined, { hour: '2-digit', minute: '2-digit' });
}

/** the header chip of a pending or abandoned restart */
export function restartLabel(r: AutoRestart, now = Date.now()): string {
  switch (r.state) {
    case 'scheduled': {
      const left = (new Date(r.at).getTime() - now) / 1000;
      return left > 0 ? `Restarting in ${duration(left)} (${r.attempt} of ${r.max})` : `Restarting now (${r.attempt} of ${r.max})`;
    }
    case 'waiting':
      return `Restart waiting (${r.attempt} of ${r.max})`;
    case 'gave_up':
      return r.crashes > r.max ? `Gave up after ${r.crashes} crashes` : 'Not restarted';
  }
}

export function culpritLabel(c: Culprit): string {
  switch (c.kind) {
    case 'plugin':
      return `Plugin ${c.name}`;
    case 'mod':
      return c.id && c.id !== c.name ? `Mod ${c.name} (${c.id})` : `Mod ${c.name}`;
    default:
      return `Code in ${c.name}`;
  }
}

export function sourceLabel(a: CrashAnalysis): string {
  if (!a.file) return 'the console';
  return a.kind === 'jvm_error' ? 'the JVM error log' : 'the crash report';
}

/** an error message for the settings form, or '' */
export function crashSettingsError(max: number, windowMinutes: number): string {
  if (!Number.isInteger(max) || max < 1 || max > maxRestarts) return `Restarts must be 1 to ${maxRestarts}.`;
  if (!Number.isInteger(windowMinutes) || windowMinutes < 1 || windowMinutes > maxWindowMinutes) return 'The window must be 1 minute to 24 hours.';
  return '';
}
