// Helpers for the config form (ConfigTab and its controls).

import type { ConfigField } from './files.ts';

const unitMs: Record<string, number> = { ticks: 50, ms: 1, s: 1000, min: 60_000 };

/** humanDuration turns a value in the field's unit into "1 h 30 min" (two largest parts). */
export function humanDuration(value: number, unit: string): string {
  const factor = unitMs[unit];
  if (!factor || !Number.isFinite(value)) return '';
  let ms = Math.round(value * factor);
  if (ms === 0) return '0 s';
  const parts: string[] = [];
  for (const [name, size] of [
    ['d', 86_400_000],
    ['h', 3_600_000],
    ['min', 60_000],
    ['s', 1000],
    ['ms', 1],
  ] as const) {
    const n = Math.floor(ms / size);
    if (n > 0) parts.push(`${n} ${name}`);
    ms -= n * size;
  }
  return parts.slice(0, 2).join(' ');
}

/** optionFor finds the named special value of a number field (e.g. 0 = "Never"). */
export function optionFor(f: ConfigField, v: unknown) {
  if (f.type !== 'int' && f.type !== 'float') return undefined;
  return f.options?.find((o) => Number(o.value) === Number(v) && v !== '' && v !== null);
}

/** fieldError mirrors the server-side checks so mistakes show before saving. */
export function fieldError(f: ConfigField, v: unknown): string {
  if (f.type !== 'int' && f.type !== 'float') return '';
  if (v === '' || v === null || v === undefined) return 'Enter a number.';
  const n = Number(v);
  if (!Number.isFinite(n)) return 'Enter a number.';
  if (f.type === 'int' && !Number.isInteger(n)) return 'Must be a whole number.';
  if (f.min !== undefined && n < f.min) return `Must be at least ${f.min.toLocaleString()}.`;
  if (f.max !== undefined && n > f.max) return `Must be at most ${f.max.toLocaleString()}.`;
  return '';
}

/** randomSeed is a random signed 64-bit number, like the game picks. */
export function randomSeed(): string {
  const b = new BigUint64Array(1);
  crypto.getRandomValues(b);
  return BigInt.asIntN(64, b[0]).toString();
}

/** matches reports whether a field fits the search box (label, key or help text). */
export function matches(f: ConfigField, query: string): boolean {
  const q = query.trim().toLowerCase();
  if (!q) return true;
  return [f.label, f.key, f.help ?? ''].some((s) => s.toLowerCase().includes(q));
}

/** sameValue compares form values; numbers typed as text count as numbers. */
export function sameValue(a: unknown, b: unknown): boolean {
  if (a === b) return true;
  if (typeof a === 'number' || typeof b === 'number') return a !== '' && b !== '' && a !== null && b !== null && Number(a) === Number(b);
  return false;
}
