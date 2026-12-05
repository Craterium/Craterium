// Tests for src/lib/worlds.ts; run with npm test.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { describe, nameFromFile, nameProblem, removedPaths, resettable, type World } from '../src/lib/worlds.ts';

test('world names follow worlds.CheckName', () => {
  for (const ok of ['world', 'Survival_2', 'creative-1.21', '_tmp', 'w+e']) assert.equal(nameProblem(ok), '', ok);
  for (const bad of ['', '.hidden', 'a/b', '..', 'a..b', 'with space', 'plugins', 'MODS', 'x.jar', 'x.', 'server.properties', '.craterium', 'a'.repeat(65), 'ünïcode'])
    assert.notEqual(nameProblem(bad), '', bad);
});

test('a name is suggested from the uploaded file', () => {
  assert.equal(nameFromFile('My World.zip'), 'My_World');
  assert.equal(nameFromFile('survival-1.21.tar.gz'), 'survival-1.21');
  assert.equal(nameFromFile('..evil..tar'), 'evil');
  assert.equal(nameFromFile('plugins.zip'), 'uploaded_world');
  assert.equal(nameFromFile('ünï.zip'), '_n_');
  assert.equal(nameFromFile('...zip'), 'uploaded_world');
});

const world: World = {
  name: 'world',
  size: 10,
  mod_time: '',
  active: true,
  companions: ['world_nether', 'world_the_end'],
  in_use: true,
  dimensions: [
    { id: 'minecraft:overworld', label: 'Overworld', path: 'world', size: 5, shared: true },
    { id: 'minecraft:the_end', label: 'End', path: 'world/DIM1', size: 5 },
  ],
};

test('what a reset removes', () => {
  assert.deepEqual(removedPaths(world, '', false), ['world']);
  assert.deepEqual(removedPaths(world, '', true), ['world', 'world_nether', 'world_the_end']);
  assert.deepEqual(removedPaths(world, 'minecraft:the_end', true), ['world/DIM1']);
  assert.deepEqual(removedPaths(world, 'nope', false), []);
  assert.deepEqual(
    resettable(world).map((d) => d.id),
    ['minecraft:the_end'],
  );
});

test('level summary', () => {
  assert.equal(describe({ game_mode: 'survival', difficulty: 'hard', hardcore: true, generator: 'flat' }), 'Survival · Hard · Hardcore · Superflat');
  assert.equal(describe({ hardcore: false }), '');
  assert.equal(describe(undefined), '');
});
