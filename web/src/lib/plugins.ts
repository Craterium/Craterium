// Plugin and mod installer: types of /api/v1/servers/{id}/addons and helpers.

export type Source = 'modrinth' | 'hangar';

export interface Platform {
  supported: boolean;
  reason?: string;
  kind: 'plugin' | 'mod' | '';
  dir: string;
  label: string;
  loaders: string[];
  hangar?: string;
  game_version?: string;
  sources: Source[];
}

export interface Category {
  id: string;
  name: string;
}

export interface AddonInfo {
  platform: Platform;
  categories: Partial<Record<Source, Category[]>>;
  can_write: boolean;
  native_locked: boolean;
  running: boolean;
}

export interface Hit {
  source: Source;
  id: string;
  slug: string;
  title: string;
  description: string;
  author: string;
  icon: string; // panel image proxy path, or ''
  downloads: number;
  updated: string;
  categories: string[];
  url: string;
}

export interface SearchResult {
  hits: Hit[];
  total: number;
}

/** A description, as a tree without HTML (see internal/addons/markdown.go). */
export interface Inline {
  t: 'text' | 'code' | 'link' | 'img' | 'br';
  text?: string;
  b?: boolean;
  i?: boolean;
  s?: boolean;
  href?: string;
  src?: string;
  in?: Inline[];
}

export interface Block {
  t: 'h' | 'p' | 'ul' | 'ol' | 'code' | 'quote' | 'hr' | 'table';
  level?: number;
  in?: Inline[];
  items?: { level: number; in: Inline[] }[];
  text?: string;
  blocks?: Block[];
  rows?: Inline[][][];
}

export interface Project extends Hit {
  body: Block[];
  links: { name: string; url: string }[];
  license: string;
}

export interface Version {
  source: Source;
  project_id: string;
  id: string;
  name: string;
  number: string;
  channel: string;
  published: string;
  downloads: number;
  game_versions: string[];
  loaders: string[];
  compatible: boolean;
  file: { name: string; size: number; external?: string } | null;
  deps: { source: Source; project_id?: string; name?: string; required: boolean }[];
}

export interface Installed {
  file: string;
  enabled: boolean;
  size: number;
  source?: Source;
  project_id?: string;
  title?: string;
  icon?: string;
  url?: string;
  version_id?: string;
  version?: string;
  tracked: boolean;
  update?: { version_id: string; version: string };
}

export interface InstalledList {
  dir: string;
  items: Installed[];
  truncated: boolean;
  lookup_error?: string;
}

/** A required dependency that is not installed yet. */
export interface Dependency {
  source: Source;
  project_id: string;
  title: string;
  icon: string;
  version_id?: string;
  version?: string;
  problem?: string;
  external?: string;
}

export interface InstallResult {
  file: string;
  already: boolean;
  replaced: string;
  restart_needed: boolean;
  deps: Dependency[];
}

const modded = /^(fabric|quilt|forge|neoforge)$/;

/** Tab label for a server's software: mod loaders load mods, everything else plugins. */
export function addonLabel(software: string): 'Plugins' | 'Mods' {
  return modded.test(software) ? 'Mods' : 'Plugins';
}

export const sourceName: Record<Source, string> = { modrinth: 'Modrinth', hangar: 'Hangar' };

/** 1234567 → 1.2M */
export function compact(n: number): string {
  return new Intl.NumberFormat(undefined, { notation: 'compact', maximumFractionDigits: 1 }).format(n);
}

/** Links from descriptions: only absolute http(s) and mailto (the panel already filters them). */
export function safeHref(href: string | undefined): string | undefined {
  return href && /^(https?:|mailto:)/i.test(href) ? href : undefined;
}

/** Proxied images only: same-origin panel paths. */
export function safeSrc(src: string | undefined): string | undefined {
  return src && src.startsWith('/api/v1/addons/image?') ? src : undefined;
}

/** A short summary of the Minecraft versions a version supports. */
export function versionsSummary(list: string[]): string {
  if (list.length === 0) return '–';
  if (list.length <= 3) return list.join(', ');
  return `${list[0]} … ${list[list.length - 1]}`;
}
