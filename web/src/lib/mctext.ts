// Minecraft legacy formatting codes (§a, §l, ...), for previews.

export const mcColors: Record<string, string> = {
  '0': '#000000',
  '1': '#0000AA',
  '2': '#00AA00',
  '3': '#00AAAA',
  '4': '#AA0000',
  '5': '#AA00AA',
  '6': '#FFAA00',
  '7': '#AAAAAA',
  '8': '#555555',
  '9': '#5555FF',
  a: '#55FF55',
  b: '#55FFFF',
  c: '#FF5555',
  d: '#FF55FF',
  e: '#FFFF55',
  f: '#FFFFFF',
};

export interface Segment {
  text: string;
  color?: string;
  bold?: boolean;
  italic?: boolean;
  underline?: boolean;
  strike?: boolean;
  obfuscated?: boolean;
}

// parseCodes splits text at § codes. A color code resets the formatting, as in game.
export function parseCodes(s: string, base = '#AAAAAA'): Segment[] {
  const out: Segment[] = [];
  let cur: Segment = { text: '', color: base };
  const flush = () => {
    if (cur.text) out.push(cur);
    cur = { ...cur, text: '' };
  };
  for (let i = 0; i < s.length; i++) {
    const c = s[i];
    const code = s[i + 1]?.toLowerCase();
    if (c === '§' && code !== undefined && /[0-9a-fk-or]/.test(code)) {
      flush();
      if (code in mcColors) cur = { text: '', color: mcColors[code] };
      else if (code === 'r') cur = { text: '', color: base };
      else if (code === 'l') cur.bold = true;
      else if (code === 'o') cur.italic = true;
      else if (code === 'n') cur.underline = true;
      else if (code === 'm') cur.strike = true;
      else if (code === 'k') cur.obfuscated = true;
      i++;
      continue;
    }
    cur.text += c;
  }
  flush();
  return out;
}

// ampToSection turns "&a" style codes, which people type, into the "§a" codes
// server.properties needs (vanilla and Paper do not translate &).
export const ampToSection = (s: string) => s.replace(/&([0-9a-fk-orA-FK-OR])/g, '§$1');

// sectionToAmp is the reverse, for editing.
export const sectionToAmp = (s: string) => s.replace(/§([0-9a-fk-orA-FK-OR])/g, '&$1');
