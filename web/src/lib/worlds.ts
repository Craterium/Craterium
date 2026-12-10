// The Worlds tab (internal/httpapi/worlds.go, internal/worlds). Types and
// helpers without the API client, so the tests can run this file alone.
import type { Progress } from './progress.ts';

export interface WorldLevel {
  level_name?: string;
  version?: string;
  data_version?: number;
  /** text: a 64-bit seed does not fit in a JavaScript number */
  seed?: string;
  game_mode?: string;
  difficulty?: string;
  hardcore: boolean;
  generator?: string;
  last_played?: string;
  brands?: string[];
  modded?: boolean;
}

export interface WorldDim {
  id: string;
  label: string;
  path: string;
  size: number;
  /** a pre-26.1 overworld: its files sit at the top of the world folder */
  shared?: boolean;
}

export interface World {
  name: string;
  size: number;
  mod_time: string;
  active: boolean;
  /** set on Bukkit's <name>_nether and <name>_the_end */
  parent?: string;
  role?: 'nether' | 'end';
  companions: string[];
  in_use: boolean;
  level?: WorldLevel;
  level_error?: string;
  dimensions: WorldDim[];
}

export interface WorldOperation {
  kind: string;
  step: string;
  started_at: string;
  /** how far the step is (pkg/progress), where it can be measured */
  progress?: Progress | null;
}

export interface WorldsView {
  level_name: string;
  level_seed: string;
  active_missing: boolean;
  sizes: boolean;
  worlds: World[];
  running: boolean;
  stopped: boolean;
  can_modify: boolean;
  can_download: boolean;
  can_backup: boolean;
  backups: boolean;
  operation?: WorldOperation;
  max_upload: number;
}

/** must match worlds.CheckName in Go (the server checks again) */
const NAME_RE = /^[A-Za-z0-9_][A-Za-z0-9_.+-]{0,63}$/;
const RESERVED = [
  'plugins', 'mods', 'config', 'libraries', 'versions', 'logs', 'cache', 'crash-reports',
  'defaultconfigs', 'kubejs', 'packs', 'resourcepacks', 'datapacks', 'bundler', 'codeofconduct', 'debug',
  'world-container', 'bin', 'lib', 'jre', 'java',
];
const BAD_ENDINGS = ['.jar', '.zip', '.gz', '.zst', '.tar', '.properties', '.yml', '.yaml', '.json', '.toml', '.txt'];

/** why a world folder name is refused, or '' */
export function nameProblem(name: string): string {
  if (!name) return 'Enter a name.';
  if (!NAME_RE.test(name) || name.endsWith('.') || name.includes('..')) return 'Use 1 to 64 letters, digits, _ - . or +, starting with a letter, digit or _.';
  const lower = name.toLowerCase();
  if (RESERVED.includes(lower) || lower.startsWith('.craterium')) return 'That name is reserved for the server’s own files.';
  const end = BAD_ENDINGS.find((e) => lower.endsWith(e));
  if (end) return `A world folder cannot end in ${end}.`;
  return '';
}

/** a folder name suggested from an uploaded file's name */
export function nameFromFile(file: string): string {
  let n = file.replace(/\.(zip|tar\.gz|tgz|tar\.zst|tzst|tar)$/i, '');
  n = n.replace(/[^A-Za-z0-9_.+-]+/g, '_').replace(/\.{2,}/g, '.').replace(/^[^A-Za-z0-9_]+/, '').replace(/\.+$/, '');
  n = n.slice(0, 64).replace(/\.+$/, '');
  return nameProblem(n) ? 'uploaded_world' : n;
}

/** the folders a reset or delete removes, as the server decides them */
export function removedPaths(w: World, dimension: string, companions: boolean): string[] {
  if (dimension) {
    const d = w.dimensions.find((x) => x.id === dimension);
    return d ? [d.path] : [];
  }
  return companions ? [w.name, ...w.companions] : [w.name];
}

const GAME_MODES: Record<string, string> = { survival: 'Survival', creative: 'Creative', adventure: 'Adventure', spectator: 'Spectator' };
const GENERATORS: Record<string, string> = { flat: 'Superflat', amplified: 'Amplified', large_biomes: 'Large biomes', single_biome: 'Single biome' };

/** "Survival · Hard · Hardcore · Superflat" */
export function describe(l: WorldLevel | undefined): string {
  if (!l) return '';
  const parts: string[] = [];
  if (l.game_mode) parts.push(GAME_MODES[l.game_mode] ?? l.game_mode);
  if (l.difficulty) parts.push(l.difficulty[0].toUpperCase() + l.difficulty.slice(1));
  if (l.hardcore) parts.push('Hardcore');
  if (l.generator) parts.push(GENERATORS[l.generator] ?? l.generator);
  return parts.join(' · ');
}

/** dimensions that can be reset on their own (not a shared overworld) */
export function resettable(w: World): WorldDim[] {
  return w.dimensions.filter((d) => !d.shared);
}
