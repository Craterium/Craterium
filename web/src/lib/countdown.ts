// Warnings in game before a restart or stop (internal/countdown): the
// choices in the power dialog, the remembered choice and the header chip.

export interface Countdown {
  action: 'restart' | 'stop';
  /** panel: Restart or Stop with a warning; schedule: a scheduled restart */
  source: 'panel' | 'schedule';
  /** who started it, or the schedule's name */
  by?: string;
  /** the whole countdown in seconds */
  seconds: number;
  /** seconds left when the server was read */
  left: number;
  /** when it is due, by the panel's clock */
  at: string;
}

/** the warnings the power dialog offers, in seconds (0 = now) */
export const WARN_CHOICES = [0, 60, 300, 900] as const;

const KEY = 'crt.power.warn';
const FALLBACK = 300;

/** the last warning chosen in this browser (5 minutes before any) */
export function loadWarn(): number {
  try {
    const v = localStorage.getItem(KEY);
    const n = Number(v);
    if (v !== null && (WARN_CHOICES as readonly number[]).includes(n)) return n;
  } catch {
    // storage blocked: use the default
  }
  return FALLBACK;
}

export function saveWarn(n: number) {
  try {
    localStorage.setItem(KEY, String(n));
  } catch {
    // storage blocked: the choice is not remembered
  }
}

/** what the dialog starts with: now when nobody is online, else the last choice */
export function defaultWarn(players: number, stored: number): number {
  return players === 0 ? 0 : stored;
}

/** "Now", "1 min", "5 min", "90 s" */
export function warnLabel(sec: number): string {
  if (sec <= 0) return 'Now';
  if (sec % 60 === 0) return `${sec / 60} min`;
  return `${sec} s`;
}

interface Warnable {
  kind: string;
  state: string;
  countdown?: Countdown | null;
}

/**
 * whether Restart and Stop can warn players on this server: it runs, is not a
 * proxy (proxies have no chat of their own), and its panel knows warnings (an
 * older owner of a shared server sends no "countdown" field)
 */
export function canWarn(s: Warnable): boolean {
  return 'countdown' in s && s.kind !== 'proxy' && s.state === 'running';
}

/** seconds left now, counted down from when the server was read */
export function leftNow(c: Countdown, readAt: number, now: number): number {
  return Math.max(0, c.left - Math.floor((now - readAt) / 1000));
}

/** "4:05", "0:09", "15:00" */
export function clockLeft(sec: number): string {
  const s = Math.max(0, Math.round(sec));
  return `${Math.floor(s / 60)}:${String(s % 60).padStart(2, '0')}`;
}

/** the header chip: "Restarts in 4:05", "Scheduled restart in 0:30", "Stopping now" */
export function countdownLabel(c: Countdown, left: number): string {
  if (left <= 0) return c.action === 'stop' ? 'Stopping now' : 'Restarting now';
  if (c.source === 'schedule') return `Scheduled ${c.action} in ${clockLeft(left)}`;
  return `${c.action === 'stop' ? 'Stops' : 'Restarts'} in ${clockLeft(left)}`;
}

/** the confirm button: "Restart now", "Stop in 5 min" */
export function confirmLabel(action: 'restart' | 'stop', warn: number): string {
  const verb = action === 'stop' ? 'Stop' : 'Restart';
  return warn > 0 ? `${verb} in ${warnLabel(warn)}` : `${verb} now`;
}
