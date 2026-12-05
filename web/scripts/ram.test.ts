// Tests for src/lib/ram.ts; run with npm test.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { detect, estimate, fit, heapFitting, overheadMB, segments } from '../src/lib/ram.ts';

test('overhead mirrors serverrt.containerMemoryMB and heapFitting inverts it', () => {
  assert.equal(overheadMB(1024), 512);
  assert.equal(overheadMB(8192), 2048);
  for (const mb of [1024, 2560, 4096, 10240, 30000]) {
    const h = heapFitting(mb);
    assert.ok(h + overheadMB(h) <= mb, `${mb}: ${h}`);
    assert.ok(h + 256 + overheadMB(h + 256) > mb - 256, `${mb}: ${h} leaves too much`);
  }
});

test('fit tells free, only-while-stopped and over apart', () => {
  // 16 GB node: 1 GB system, a running 4 GB server (5 GB), a stopped 4 GB server (5 GB)
  const segs = segments([
    { id: 'a', name: 'A', memory_mb: 4096, running: true },
    { id: 'b', name: 'B', memory_mb: 4096, running: false },
  ]);
  assert.equal(segs[0].label, 'System and panel');
  assert.equal(fit(2048, 16384, segs), 'ok'); // 2.5 GB of 5 free
  assert.equal(fit(6144, 16384, segs), 'stopped'); // 7.5 GB: fits only while B is off
  assert.equal(fit(12288, 16384, segs), 'over');
});

test('estimate adds up and rounds to 512 MB', () => {
  assert.equal(estimate({ players: 'few', content: 'none', distance: 'default', map: false, proxy: false }).mb, 2048);
  assert.equal(estimate({ players: 'medium', content: 'many', distance: 'high', map: true, proxy: false }).mb, 2048 + 2048 + 1024 + 1024 + 1024);
  assert.equal(estimate({ players: 'small', content: 'modsHeavy', distance: 'default', map: false, proxy: false }).mb, 4096 + 1024 + 4096);
  assert.equal(estimate({ players: 'few', content: 'none', distance: 'low', map: false, proxy: false }).mb, 1536);
  assert.equal(estimate({ players: 'huge', content: 'none', distance: 'default', map: false, proxy: true }).mb, 2048);
});

test('detect reads plugins, mods and server.properties', () => {
  const d = detect({
    plugins: ['EssentialsX-2.20.jar', 'dynmap-3.7.jar', 'config.yml', ...Array.from({ length: 14 }, (_, i) => `p${i}.jar`)],
    mods: [],
    properties: 'motd=hi\nview-distance=12\nmax-players=30\n',
  });
  assert.equal(d.content, 'many');
  assert.equal(d.map, true);
  assert.equal(d.distance, 'high');
  assert.equal(d.players, 'medium');
  const m = detect({ plugins: [], mods: Array.from({ length: 200 }, (_, i) => `m${i}.jar`), properties: '' });
  assert.equal(m.content, 'modsHeavy');
  assert.equal(m.players, undefined);
});
