// RAM planning: what other servers on a node take, and an estimate from a few
// questions (or from what an installed server has).

/** Java needs memory beyond the heap; mirrors serverrt.containerMemoryMB. */
export function overheadMB(heap: number): number {
  return Math.max(512, Math.floor(heap / 4));
}

/** The largest heap whose heap + overhead fits in mb. */
export function heapFitting(mb: number): number {
  if (mb <= 512) return 0;
  // overhead is 512 MB up to a 2 GB heap, a quarter above
  const heap = mb - 512 <= 2048 ? mb - 512 : Math.floor((mb * 4) / 5);
  return Math.max(0, Math.floor(heap / 256) * 256);
}

/** Left for the operating system and the panel. */
export const SYSTEM_RESERVE_MB = 1024;

export interface Neighbor {
  id: string;
  name: string;
  /** heap */
  memory_mb: number;
  running: boolean;
}

export interface Segment {
  id: string;
  label: string;
  /** footprint: heap plus Java's overhead */
  mb: number;
  running: boolean;
  color: string;
}

const palette = ['#5b8def', '#e0823d', '#9b6ee0', '#3fb6a8', '#d65a8f', '#b8a33b', '#6aa84f', '#c06060'];

/** Segments of the node's memory that are taken: the system, then running servers, then stopped ones. */
export function segments(neighbors: Neighbor[]): Segment[] {
  const sorted = [...neighbors].sort((a, b) => Number(b.running) - Number(a.running) || b.memory_mb - a.memory_mb);
  const out: Segment[] = [{ id: '', label: 'System and panel', mb: SYSTEM_RESERVE_MB, running: true, color: 'var(--crt-text-3, #777)' }];
  sorted.forEach((n, i) =>
    out.push({ id: n.id, label: n.name, mb: n.memory_mb + overheadMB(n.memory_mb), running: n.running, color: palette[i % palette.length] }),
  );
  return out;
}

export type Fit = 'ok' | 'stopped' | 'over';

/**
 * Whether a heap fits: 'ok' next to everything, 'stopped' only while some
 * stopped servers stay off, 'over' beyond what running servers leave.
 */
export function fit(heap: number, nodeMB: number, segs: Segment[]): Fit {
  const need = heap + overheadMB(heap);
  const all = segs.reduce((a, s) => a + s.mb, 0);
  const running = segs.filter((s) => s.running).reduce((a, s) => a + s.mb, 0);
  if (need <= nodeMB - all) return 'ok';
  if (need <= nodeMB - running) return 'stopped';
  return 'over';
}

// ---- the questionnaire ----

export type Players = 'few' | 'small' | 'medium' | 'large' | 'huge';
export type Content = 'none' | 'some' | 'many' | 'modsLight' | 'modsMedium' | 'modsHeavy';
export type Distance = 'low' | 'default' | 'high' | 'extreme';

export interface Answers {
  players: Players;
  content: Content;
  distance: Distance;
  /** a web map (Dynmap, BlueMap, squaremap, Pl3xMap) renders the world */
  map: boolean;
  /** proxies (Velocity, BungeeCord) need far less */
  proxy: boolean;
}

export const playerChoices: { id: Players; label: string; mb: number }[] = [
  { id: 'few', label: '1 to 5', mb: 0 },
  { id: 'small', label: '6 to 15', mb: 1024 },
  { id: 'medium', label: '16 to 40', mb: 2048 },
  { id: 'large', label: '41 to 100', mb: 4096 },
  { id: 'huge', label: 'More than 100', mb: 8192 },
];

export const contentChoices: { id: Content; label: string; mb: number; modded: boolean }[] = [
  { id: 'none', label: 'Nothing, plain game', mb: 0, modded: false },
  { id: 'some', label: 'A few plugins (under 15)', mb: 0, modded: false },
  { id: 'many', label: 'Many plugins (15 or more)', mb: 1024, modded: false },
  { id: 'modsLight', label: 'A few mods (under 50)', mb: 1024, modded: true },
  { id: 'modsMedium', label: 'A modpack (50 to 150 mods)', mb: 2048, modded: true },
  { id: 'modsHeavy', label: 'A large modpack (more than 150 mods)', mb: 4096, modded: true },
];

export const distanceChoices: { id: Distance; label: string; mb: number }[] = [
  { id: 'low', label: 'Short (up to 8 chunks)', mb: -512 },
  { id: 'default', label: 'Default (10 chunks)', mb: 0 },
  { id: 'high', label: 'Far (12 to 16)', mb: 1024 },
  { id: 'extreme', label: 'Very far (more than 16)', mb: 2048 },
];

export interface Estimate {
  mb: number;
  lines: { label: string; mb: number }[];
}

/** An estimate in steps of 512 MB, with what makes it up. */
export function estimate(a: Answers): Estimate {
  if (a.proxy) {
    const mb = a.players === 'huge' ? 2048 : a.players === 'large' ? 1536 : 1024;
    return { mb, lines: [{ label: 'Proxy', mb }] };
  }
  const content = contentChoices.find((c) => c.id === a.content)!;
  const lines = [{ label: content.modded ? 'Modded server' : 'Server', mb: content.modded ? 4096 : 2048 }];
  const add = (label: string, mb: number) => mb && lines.push({ label, mb });
  add(`Players: ${playerChoices.find((p) => p.id === a.players)!.label}`, playerChoices.find((p) => p.id === a.players)!.mb);
  add(content.label, content.mb);
  add(`View distance: ${distanceChoices.find((d) => d.id === a.distance)!.label.toLowerCase()}`, distanceChoices.find((d) => d.id === a.distance)!.mb);
  if (a.map) add('Web map', 1024);
  const total = lines.reduce((s, l) => s + l.mb, 0);
  return { mb: Math.max(1024, Math.ceil(total / 512) * 512), lines };
}

const mapRe = /^(dynmap|bluemap|squaremap|pl3xmap)/i;

/** What an installed server shows: jar names in plugins/ and mods/, and server.properties. */
export interface Found {
  plugins: string[];
  mods: string[];
  properties: string;
}

/** Answers guessed from an installed server; undefined where it does not tell. */
export function detect(f: Found): Partial<Answers> & { notes: string[] } {
  const notes: string[] = [];
  const out: Partial<Answers> & { notes: string[] } = { notes };
  const jars = (l: string[]) => l.filter((n) => /\.jar$/i.test(n));
  const plugins = jars(f.plugins);
  const mods = jars(f.mods);
  if (mods.length) {
    out.content = mods.length > 150 ? 'modsHeavy' : mods.length >= 50 ? 'modsMedium' : 'modsLight';
    notes.push(`${mods.length} mods in mods/`);
  } else if (plugins.length) {
    out.content = plugins.length >= 15 ? 'many' : 'some';
    notes.push(`${plugins.length} plugins in plugins/`);
  } else if (f.plugins.length || f.mods.length || f.properties) {
    out.content = 'none';
  }
  const maps = [...plugins, ...mods].filter((n) => mapRe.test(n));
  if (maps.length) {
    out.map = true;
    notes.push(`Web map: ${maps[0].replace(/\.jar$/i, '')}`);
  } else if (plugins.length || mods.length) {
    out.map = false;
  }
  const prop = (k: string) => {
    const m = f.properties.match(new RegExp(`^\\s*${k}\\s*[=:]\\s*(\\d+)`, 'm'));
    return m ? Number(m[1]) : undefined;
  };
  const vd = prop('view-distance');
  if (vd !== undefined) {
    out.distance = vd <= 8 ? 'low' : vd <= 10 ? 'default' : vd <= 16 ? 'high' : 'extreme';
    notes.push(`view-distance=${vd}`);
  }
  const mp = prop('max-players');
  if (mp !== undefined) {
    out.players = mp <= 5 ? 'few' : mp <= 15 ? 'small' : mp <= 40 ? 'medium' : mp <= 100 ? 'large' : 'huge';
    notes.push(`max-players=${mp} (a limit, not how many really play: adjust if needed)`);
  }
  return out;
}
