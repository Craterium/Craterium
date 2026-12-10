// Panel sounds, the parts without Svelte state (tested in scripts/sounds.test.ts).
// The store that plays them is sounds.svelte.ts.
import type { Server, ServerState } from './api.ts';

export type SoundEvent = 'started' | 'stopped' | 'crashed' | 'installed';
export type InstallSound = 'short' | 'melody';

export interface SoundPrefs {
  enabled: boolean;
  /** 0 to 1 */
  volume: number;
  install: InstallSound;
  events: Record<SoundEvent, boolean>;
  /** start and stop sounds also for servers that sleep when idle (they start and stop on their own) */
  sleepers: boolean;
}

export const KEY = 'crt.sounds';
export const PLAYED = 'crt.sounds.played';
/** the same event on the same server is not played again within this time (other tabs, quick polls) */
export const DEDUPE_MS = 30_000;
export const POLL_MS = 8_000;
/** a page that observed the list this recently makes the background poll skip a round */
export const FRESH_MS = POLL_MS - 1_000;

export const SOUND_EVENTS: { id: SoundEvent; label: string }[] = [
  { id: 'started', label: 'A server started' },
  { id: 'stopped', label: 'A server stopped' },
  { id: 'crashed', label: 'A server crashed' },
  { id: 'installed', label: 'A server finished installing' },
];

export function defaultPrefs(): SoundPrefs {
  return { enabled: true, volume: 0.6, install: 'short', events: { started: true, stopped: true, crashed: true, installed: true }, sleepers: false };
}

export function loadPrefs(): SoundPrefs {
  const d = defaultPrefs();
  try {
    const v = JSON.parse(localStorage.getItem(KEY) ?? '{}');
    return {
      enabled: typeof v.enabled === 'boolean' ? v.enabled : d.enabled,
      volume: typeof v.volume === 'number' && v.volume >= 0 && v.volume <= 1 ? v.volume : d.volume,
      install: v.install === 'melody' ? 'melody' : 'short',
      sleepers: v.sleepers === true,
      events: Object.fromEntries(
        SOUND_EVENTS.map((e) => [e.id, typeof v.events?.[e.id] === 'boolean' ? v.events[e.id] : true]),
      ) as Record<SoundEvent, boolean>,
    };
  } catch {
    return d;
  }
}

export function savePrefs(p: SoundPrefs) {
  try {
    localStorage.setItem(KEY, JSON.stringify(p));
  } catch {
    // private mode or storage full: the choice lasts until reload
  }
}

/** The file for an event. Exported for tests. */
export function soundFile(e: SoundEvent, install: InstallSound): string {
  if (e === 'installed' && install === 'melody') return '/sounds/installed-melody.mp3';
  return `/sounds/${e}.mp3`;
}

export interface Seen {
  state: ServerState;
  install: Server['install_state'];
}

/**
 * The sound a change from one look to the next calls for, or null. Exported
 * for tests. A server that only went from unknown (node offline) back to a
 * state is not a change anyone did, so it stays quiet.
 */
export function transition(prev: Seen, next: Seen): SoundEvent | null {
  if (prev.install !== 'installed' && next.install === 'installed') return 'installed';
  if (prev.state === next.state || prev.state === 'unknown' || next.state === 'unknown') return null;
  switch (next.state) {
    case 'running':
      return 'started';
    case 'crashed':
      return 'crashed';
    case 'stopped':
      // installing -> stopped is the end of an install, covered above
      return prev.state === 'installing' || prev.state === 'install_failed' ? null : 'stopped';
    default:
      return null;
  }
}

