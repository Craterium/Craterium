// Tests for src/lib/motd.ts. web/ has no test runner; run with
//   node --experimental-strip-types --test scripts/motd.test.ts
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { keepLines, layout, parse, plain, serialize, widthOf, type Ch, type Style } from '../src/lib/motd.ts';

const st = (s: Partial<Style>): Style => ({ ...plain, ...s });
const chars = (text: string, s: Partial<Style> = {}): Ch[] => Array.from(text).map((ch) => ({ ch, st: st(s) }));

test('parse applies codes like Java Edition', () => {
  const d = parse('&6&lGold §rplain &lB&aG');
  assert.deepEqual(d[0].st, st({ c: '6', b: true }));
  assert.deepEqual(d[5].st, st({})); // after &r
  assert.deepEqual(d[11].st, st({ b: true })); // B
  assert.deepEqual(d[12].st, st({ c: 'a' })); // a color resets bold
  assert.equal(d.map((x) => x.ch).join(''), 'Gold plain BG');
});

test('parse keeps the style across the newline and ignores unknown codes', () => {
  const d = parse('&cred\nstill &zred');
  assert.equal(d[3].ch, '\n');
  assert.equal(d[4].st.c, 'c');
  assert.equal(d.map((x) => x.ch).join(''), 'red\nstill &zred');
});

test('serialize writes minimal codes', () => {
  assert.equal(serialize(chars('hello')), 'hello');
  assert.equal(serialize([...chars('a', { c: 'a' }), ...chars('b', { c: 'a' })]), '&aab');
  // adding a format only adds its code
  assert.equal(serialize([...chars('x', { c: 'a' }), ...chars('y', { c: 'a', b: true })]), '&ax&ly');
  // removing a format needs the color again
  assert.equal(serialize([...chars('x', { c: 'a', b: true }), ...chars('y', { c: 'a' })]), '&a&lx&ay');
  // removing a format on the default color uses &r
  assert.equal(serialize([...chars('x', { b: true }), ...chars('y')]), '&lx&ry');
  // a color change re-emits the formats that stay on
  assert.equal(serialize([...chars('x', { c: 'a', b: true, u: true }), ...chars('y', { c: 'c', b: true, u: true })]), '&a&l&nx&c&l&ny');
  // plain spaces do not need their own color
  assert.equal(serialize([...chars('a ', { c: 'a' }), ...chars('b', { c: 'c' })]), '&aa &cb');
  assert.equal(serialize([...chars('a', { c: 'a' }), ...chars(' b', { c: 'c' })]), '&aa &cb');
  // but underlined spaces do
  assert.equal(serialize([...chars('a', { c: 'a', u: true }), ...chars(' ', { c: 'c', u: true })]), '&a&na&c&n ');
  // no trailing codes, style kept across lines
  assert.equal(serialize([...chars('a\nb', { c: 'e' })]), '&ea\nb');
});

test('round trip', () => {
  for (const s of ['&6&lCraterium &7Survival\n&aNow on 1.21 &8| &bjoin us', 'plain', '&k&lxx&r ok', '&nunder &mstrike', '★ &c❤']) {
    const once = serialize(parse(s));
    assert.equal(serialize(parse(once)), once, s);
    assert.deepEqual(parse(once).map((x) => [x.ch, x.st]), parse(s).map((x) => [x.ch, x.st]).map(([c, v], i, all) => {
      // spaces may take the neighbour's color; compare only what is visible
      const x = v as Style;
      return c === ' ' && !x.u && !x.s && !x.k ? [c, parse(once)[i].st] : [c, v];
    }), s);
  }
  assert.equal(serialize(parse('&a&b&cx')), '&cx'); // dead codes vanish
  assert.equal(serialize(parse('&l&r&ax')), '&ax');
});

test('keepLines keeps two lines', () => {
  assert.equal(keepLines('1\n2\n3\n4\n5'), '1\n2');
  assert.equal(keepLines('1\r\n2'), '1\n2');
  assert.equal(keepLines('one'), 'one');
});

test('layout wraps at spaces and hides the third row', () => {
  assert.equal(widthOf('a'), 6);
  assert.equal(widthOf('i'), 2);
  assert.equal(widthOf('a', true), 7);
  const short = layout(parse('hello\nworld'));
  assert.equal(short.rows.length, 2);
  assert.equal(short.hidden.size, 0);
  // 50 a's = 300 px: wraps inside the word
  const long = layout(parse('a'.repeat(50) + '\nsecond'));
  assert.equal(long.rows.length, 3);
  assert.equal(long.rows[0].length, 44); // 44 × 6 px = 264 of 267
  assert.equal(long.widths[0], 300);
  assert.equal(long.hidden.size, 6); // "second" is pushed out
  // words wrap at the last space
  const words = layout(parse('word '.repeat(12).trim()));
  assert.equal(words.rows.length, 2);
  assert.ok(words.rows[0].length < 60);
});
