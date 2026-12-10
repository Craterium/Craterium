// Panel sounds: a short cue when a server you can see starts, stops, crashes
// or finishes installing. On by default; each browser can turn them off or
// change the volume (Account, Sounds). Kept per device like the theme.
//
// Pages that already poll the server list feed it through observe(); on
// other pages a slow poll of /servers keeps it current while sounds are on.
// The first look at a server only records its state, so opening the panel
// never plays anything. Several tabs share one record of what was played,
// so a crash plays once, not once per tab.
import { get } from './api.ts';
import type { Server } from './api.ts';
import {
  DEDUPE_MS,
  FRESH_MS,
  KEY,
  PLAYED,
  POLL_MS,
  defaultPrefs,
  loadPrefs,
  savePrefs,
  soundFile,
  transition,
  type InstallSound,
  type Seen,
  type SoundEvent,
  type SoundPrefs,
} from './soundlogic.ts';

export { SOUND_EVENTS, type SoundEvent } from './soundlogic.ts';

class Sounds {
  prefs = $state<SoundPrefs>(defaultPrefs());
  #seen = new Map<string, Seen>();
  #lastObserved = 0;
  #timer: ReturnType<typeof setInterval> | undefined;
  #users = 0;
  #audio = new Map<string, HTMLAudioElement>();

  constructor() {
    if (typeof window === 'undefined') return;
    this.prefs = loadPrefs();
    // another tab changed the settings
    window.addEventListener('storage', (e) => {
      if (e.key === KEY) this.prefs = loadPrefs();
    });
  }

  set(p: Partial<SoundPrefs>) {
    this.prefs = { ...this.prefs, ...p };
    savePrefs(this.prefs);
    this.#schedule();
  }

  setEvent(e: SoundEvent, on: boolean) {
    this.set({ events: { ...this.prefs.events, [e]: on } });
  }

  /** Called by the layout once; polls only while sounds are on. Returns its cleanup. */
  attach(): () => void {
    this.#users++;
    this.#schedule();
    return () => {
      if (--this.#users === 0) this.#stop();
    };
  }

  /**
   * Pages that load servers pass them here. complete: the whole list the
   * user can see (it makes the background poll skip a round), not one server.
   */
  observe(servers: Server[], complete = true) {
    if (complete) this.#lastObserved = Date.now();
    const ids = new Set<string>();
    for (const s of servers) {
      ids.add(s.id);
      const next: Seen = { state: s.state, install: s.install_state };
      const prev = this.#seen.get(s.id);
      this.#seen.set(s.id, next);
      if (!prev) continue;
      const ev = transition(prev, next);
      if (!ev) continue;
      // a sleeping server stops when idle and starts when someone joins: no sound for that unless asked
      if (s.sleep && (ev === 'started' || ev === 'stopped') && !this.prefs.sleepers) continue;
      this.#play(ev, s.id);
    }
  }

  /** Plays one sound now, ignoring the event switches (the Test buttons). */
  preview(e: SoundEvent, install: InstallSound = this.prefs.install) {
    this.#start(soundFile(e, install));
  }

  #schedule() {
    const want = this.#users > 0 && this.prefs.enabled;
    if (want && !this.#timer) {
      this.#timer = setInterval(() => this.#poll(), POLL_MS);
      this.#poll();
    } else if (!want) {
      this.#stop();
    }
  }

  #stop() {
    clearInterval(this.#timer);
    this.#timer = undefined;
  }

  async #poll() {
    if (Date.now() - this.#lastObserved < FRESH_MS) return;
    try {
      this.observe(await get<Server[]>('/servers'));
    } catch {
      // signed out or offline: the layout handles that
    }
  }

  #play(e: SoundEvent, serverID: string) {
    if (!this.prefs.enabled || !this.prefs.events[e]) return;
    if (!claim(`${serverID}:${e}`)) return;
    this.#start(soundFile(e, this.prefs.install));
  }

  #start(src: string) {
    let a = this.#audio.get(src);
    if (!a) {
      a = new Audio(src);
      a.preload = 'auto';
      this.#audio.set(src, a);
    }
    a.volume = this.prefs.volume;
    a.currentTime = 0;
    // browsers refuse sound before the first click on the page: nothing to do about it
    a.play().catch(() => {});
  }
}

/** True if this tab may play the event: no tab played it within DEDUPE_MS. */
function claim(key: string): boolean {
  const now = Date.now();
  try {
    const played: Record<string, number> = JSON.parse(localStorage.getItem(PLAYED) ?? '{}');
    if (now - (played[key] ?? 0) < DEDUPE_MS) return false;
    for (const k of Object.keys(played)) if (now - played[k] > DEDUPE_MS) delete played[k];
    played[key] = now;
    localStorage.setItem(PLAYED, JSON.stringify(played));
  } catch {
    // no storage: play it, a repeat in another tab is the lesser harm
  }
  return true;
}

export const sounds = new Sounds();
