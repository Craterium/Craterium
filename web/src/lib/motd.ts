// The MOTD model behind the rich editor and the server list preview.
//
// A MOTD is a list of characters, each with its own style. In server.properties
// it is stored with legacy § codes (the panel edits them as & codes). Java
// Edition applies the codes in order: a color code also resets bold, italic and
// the other formats, §r resets everything, and a newline keeps the style.
// Vanilla has no hex colors in server.properties, so neither does this model.
//
// Pure functions only, tested by web/scripts/motd.test.ts (node --experimental-strip-types).

export interface Style {
  /** color code 0-9 or a-f; '' is the default (gray in the server list) */
  c: string;
  b: boolean; // bold, &l
  i: boolean; // italic, &o
  u: boolean; // underline, &n
  s: boolean; // strikethrough, &m
  k: boolean; // obfuscated, &k
}

export interface Ch {
  /** one code point; '\n' separates the two lines */
  ch: string;
  st: Style;
}

export type Format = 'b' | 'i' | 'u' | 's' | 'k';

export const plain: Style = Object.freeze({ c: '', b: false, i: false, u: false, s: false, k: false });

/** the format codes in the order they are written */
export const formats: { key: Format; code: string; label: string }[] = [
  { key: 'b', code: 'l', label: 'Bold' },
  { key: 'i', code: 'o', label: 'Italic' },
  { key: 'u', code: 'n', label: 'Underline' },
  { key: 's', code: 'm', label: 'Strikethrough' },
  { key: 'k', code: 'k', label: 'Obfuscated' },
];

/** the 16 legacy colors with their in-game names */
export const colors: { code: string; name: string; hex: string }[] = [
  { code: '0', name: 'Black', hex: '#000000' },
  { code: '1', name: 'Dark Blue', hex: '#0000AA' },
  { code: '2', name: 'Dark Green', hex: '#00AA00' },
  { code: '3', name: 'Dark Aqua', hex: '#00AAAA' },
  { code: '4', name: 'Dark Red', hex: '#AA0000' },
  { code: '5', name: 'Dark Purple', hex: '#AA00AA' },
  { code: '6', name: 'Gold', hex: '#FFAA00' },
  { code: '7', name: 'Gray', hex: '#AAAAAA' },
  { code: '8', name: 'Dark Gray', hex: '#555555' },
  { code: '9', name: 'Blue', hex: '#5555FF' },
  { code: 'a', name: 'Green', hex: '#55FF55' },
  { code: 'b', name: 'Aqua', hex: '#55FFFF' },
  { code: 'c', name: 'Red', hex: '#FF5555' },
  { code: 'd', name: 'Light Purple', hex: '#FF55FF' },
  { code: 'e', name: 'Yellow', hex: '#FFFF55' },
  { code: 'f', name: 'White', hex: '#FFFFFF' },
];
const hexOf = Object.fromEntries(colors.map((c) => [c.code, c.hex]));
/** the CSS color of a style; the default MOTD color is gray */
export const colorOf = (st: Style) => hexOf[st.c] ?? '#AAAAAA';

export const sameStyle = (a: Style, b: Style) => a.c === b.c && a.b === b.b && a.i === b.i && a.u === b.u && a.s === b.s && a.k === b.k;

/** parse reads & or § codes (any case) into styled characters. */
export function parse(text: string): Ch[] {
  const out: Ch[] = [];
  let st: Style = { ...plain };
  const cps = Array.from(text.replace(/\r\n?/g, '\n'));
  for (let i = 0; i < cps.length; i++) {
    const c = cps[i];
    const code = cps[i + 1]?.toLowerCase();
    if ((c === '&' || c === '§') && code && /^[0-9a-fk-or]$/.test(code)) {
      i++;
      if (/[0-9a-f]/.test(code)) st = { ...plain, c: code };
      else if (code === 'r') st = { ...plain };
      else {
        const f = formats.find((x) => x.code === code)!;
        st = { ...st, [f.key]: true };
      }
      continue;
    }
    out.push({ ch: c, st });
  }
  return out;
}

// codesFor writes the shortest codes that turn style `from` into style `to`.
function codesFor(from: Style, to: Style): string {
  if (sameStyle(from, to)) return '';
  const lost = formats.some((f) => from[f.key] && !to[f.key]);
  if (!lost && from.c === to.c) {
    return formats.filter((f) => to[f.key] && !from[f.key]).map((f) => '&' + f.code).join('');
  }
  // a color code (or &r for the default color) resets every format: write
  // the formats again after it
  return (to.c ? '&' + to.c : '&r') + formats.filter((f) => to[f.key]).map((f) => '&' + f.code).join('');
}

/** serialize writes minimal & codes: no code that changes nothing on screen. */
export function serialize(doc: Ch[]): string {
  let out = '';
  let cur: Style = plain;
  for (const { ch, st } of doc) {
    if (ch === '\n') {
      out += '\n'; // the style carries over to the next line
      continue;
    }
    let want = st;
    // a plain space looks the same in any color and slant
    if (ch === ' ' && !st.u && !st.s && !st.k) want = { ...st, c: cur.c, i: cur.i };
    out += codesFor(cur, want) + ch;
    cur = want;
  }
  return out;
}

/** text without codes */
export const plainText = (doc: Ch[]) => doc.map((x) => x.ch).join('');

/** keepLines drops newlines after the first `max - 1`, joining the rest into the last line. */
export function keepLines(text: string, max = 2): string {
  const lines = text.replace(/\r\n?/g, '\n').split('\n');
  return lines.length <= max ? lines.join('\n') : lines.slice(0, max).join('\n');
}

// ---- width in the server list ----

/** the server list wraps MOTD text at this many GUI pixels and shows two lines:
 * row 305 - padding 4 - icon 32 - 2 (ServerSelectionList, 26.3 client) */
export const LIST_WIDTH = 267;

// advance widths (glyph plus 1 px spacing) of the default font's ASCII glyphs
// (checked against ascii.png of the 26.3 client)
// that are not 6 px wide
const narrow: Record<string, number> = {
  ' ': 4, '!': 2, '"': 4, "'": 2, '(': 4, ')': 4, '*': 4, ',': 2, '.': 2, ':': 2, ';': 2,
  '<': 5, '>': 5, '@': 7, I: 4, '[': 4, ']': 4, '`': 3, f: 5, i: 2, k: 5, l: 3, t: 4,
  '{': 4, '|': 2, '}': 4, '~': 7,
};

/** widthOf estimates a character's width in GUI pixels. Symbols outside Latin come from Unifont (about 9). */
export function widthOf(ch: string, bold = false): number {
  const cp = ch.codePointAt(0) ?? 32;
  let w = narrow[ch] ?? (cp < 0x250 ? 6 : 9);
  return w + (bold ? 1 : 0);
}

export interface Layout {
  /** visual lines as they wrap in the list; only the first two show */
  rows: number[][];
  /** indexes into the doc that the list does not show */
  hidden: Set<number>;
  /** width of each typed line in GUI pixels */
  widths: number[];
}

/** layout wraps like the client: at the last space that fits, else inside the word. */
export function layout(doc: Ch[], limit = LIST_WIDTH): Layout {
  const rows: number[][] = [];
  const widths: number[] = [];
  let logical: number[] = [];
  const lines: number[][] = [];
  doc.forEach((x, i) => {
    if (x.ch === '\n') {
      lines.push(logical);
      logical = [];
    } else logical.push(i);
  });
  lines.push(logical);
  const w = (i: number) => widthOf(doc[i].ch, doc[i].st.b);
  for (const ln of lines) {
    widths.push(ln.reduce((n, i) => n + w(i), 0));
    let row: number[] = [];
    let rw = 0;
    for (const i of ln) {
      const cw = w(i);
      if (rw + cw > limit && row.length) {
        if (doc[i].ch === ' ') {
          rows.push(row); // the space at the break is dropped
          row = [];
          rw = 0;
          continue;
        }
        const sp = row.findLastIndex((j) => doc[j].ch === ' ');
        if (sp >= 0) {
          rows.push(row.slice(0, sp));
          row = row.slice(sp + 1);
        } else {
          rows.push(row);
          row = [];
        }
        rw = row.reduce((n, j) => n + w(j), 0);
      }
      row.push(i);
      rw += cw;
    }
    rows.push(row);
  }
  const hidden = new Set(rows.slice(2).flat());
  return { rows, hidden, widths };
}

// ---- symbols ----

// All of these are in the Basic Multilingual Plane, which the default font
// covers: Unifont (the "unihex" provider) since 1.20, the unicode_page bitmaps before.
export const symbolGroups: { name: string; items: [string, string][] }[] = [
  {
    name: 'Stars and hearts',
    items: [['★', 'black star'], ['☆', 'white star'], ['✦', 'four pointed star'], ['✧', 'white four pointed star'], ['✪', 'circled star'], ['✯', 'pinwheel star'], ['✰', 'shadowed star'], ['❤', 'heavy heart'], ['♥', 'heart suit'], ['♡', 'white heart'], ['❥', 'rotated heart'], ['✿', 'flower'], ['❀', 'white flower'], ['❁', 'flower outlined'], ['✾', 'six petal flower'], ['❄', 'snowflake'], ['✺', 'sixteen point asterisk']],
  },
  {
    name: 'Arrows',
    items: [['➤', 'arrowhead right'], ['➜', 'heavy arrow right'], ['→', 'arrow right'], ['←', 'arrow left'], ['↑', 'arrow up'], ['↓', 'arrow down'], ['↔', 'arrow left right'], ['⇒', 'double arrow right'], ['⇐', 'double arrow left'], ['»', 'double angle right'], ['«', 'double angle left'], ['›', 'angle right'], ['‹', 'angle left'], ['▶', 'triangle right'], ['◀', 'triangle left'], ['▲', 'triangle up'], ['▼', 'triangle down'], ['➥', 'curved arrow']],
  },
  {
    name: 'Shapes and blocks',
    items: [['■', 'black square'], ['□', 'white square'], ['▪', 'small square'], ['▫', 'small white square'], ['●', 'black circle'], ['○', 'white circle'], ['◆', 'black diamond'], ['◇', 'white diamond'], ['♦', 'diamond suit'], ['◉', 'fisheye'], ['◎', 'bullseye'], ['█', 'full block'], ['▓', 'dark shade'], ['▒', 'medium shade'], ['░', 'light shade'], ['▌', 'left half block'], ['▐', 'right half block'], ['▀', 'upper half block'], ['▄', 'lower half block'], ['│', 'vertical line'], ['┃', 'heavy vertical line'], ['═', 'double horizontal line'], ['•', 'bullet'], ['·', 'middle dot']],
  },
  {
    name: 'Music and weather',
    items: [['♪', 'eighth note'], ['♫', 'beamed notes'], ['♩', 'quarter note'], ['♬', 'sixteenth notes'], ['☀', 'sun'], ['☁', 'cloud'], ['☂', 'umbrella'], ['☃', 'snowman'], ['⚡', 'lightning'], ['☄', 'comet'], ['☾', 'moon'], ['✈', 'airplane']],
  },
  {
    name: 'Checks and crosses',
    items: [['✔', 'check'], ['✓', 'light check'], ['✘', 'heavy cross'], ['✗', 'ballot x'], ['✖', 'multiplication x'], ['☐', 'ballot box'], ['☑', 'ballot box with check'], ['☒', 'ballot box with x'], ['⚠', 'warning'], ['⛔', 'no entry']],
  },
  {
    name: 'Misc',
    items: [['⚔', 'crossed swords'], ['☠', 'skull'], ['♣', 'club suit'], ['♠', 'spade suit'], ['⌚', 'watch'], ['⌛', 'hourglass'], ['☺', 'smiley'], ['☻', 'black smiley'], ['☮', 'peace'], ['☯', 'yin yang'], ['♛', 'crown'], ['♚', 'king'], ['⚑', 'flag'], ['⚒', 'hammer and pick'], ['⚓', 'anchor'], ['☕', 'coffee'], ['✉', 'envelope'], ['✎', 'pencil'], ['☎', 'telephone'], ['∞', 'infinity'], ['©', 'copyright'], ['®', 'registered'], ['™', 'trademark'], ['¦', 'broken bar'], ['❘', 'light vertical bar']],
  },
];
