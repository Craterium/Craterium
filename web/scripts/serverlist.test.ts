// Tests for src/lib/serverlist.ts; run with npm test.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { filterServers, groupServers, sortServers } from '../src/lib/serverlist.ts';
import type { Server } from '../src/lib/api.ts';

const srv = (o: Partial<Server>): Server =>
  ({
    id: o.name,
    name: 'x',
    hostname: '',
    address: '',
    software: 'paper',
    mc_version: '1.21.4',
    node_name: 'local',
    category: '',
    state: 'stopped',
    players: 0,
    memory_mb: 1024,
    created_at: '2026-01-01T00:00:00Z',
    ...o,
  }) as Server;

const list = [
  srv({ name: 'Survival 10', category: 'Main', state: 'running', players: 4, hostname: 'survival.example.net' }),
  srv({ name: 'Survival 2', category: 'Main', state: 'crashed', memory_mb: 4096 }),
  srv({ name: 'Lobby', category: 'hub', state: 'starting', node_name: 'node-b' }),
  srv({ name: 'Test', software: 'fabric', created_at: '2026-06-01T00:00:00Z' }),
];
const names = (l: Server[]) => l.map((s) => s.name);

test('search matches every word across fields', () => {
  assert.deepEqual(names(filterServers(list, 'survival example', 'all')), ['Survival 10']);
  assert.deepEqual(names(filterServers(list, 'FABRIC', 'all')), ['Test']);
  assert.deepEqual(names(filterServers(list, 'node-b', 'all')), ['Lobby']);
  assert.deepEqual(names(filterServers(list, 'main', 'all')), ['Survival 10', 'Survival 2']);
  assert.deepEqual(names(filterServers(list, '  ', 'all')).length, 4);
});

test('state filters', () => {
  assert.deepEqual(names(filterServers(list, '', 'running')), ['Survival 10', 'Lobby']);
  assert.deepEqual(names(filterServers(list, '', 'problem')), ['Survival 2']);
  assert.deepEqual(names(filterServers(list, '', 'stopped')), ['Test']);
});

test('sorting', () => {
  assert.deepEqual(names(sortServers(list, 'name')), ['Lobby', 'Survival 2', 'Survival 10', 'Test']);
  assert.deepEqual(names(sortServers(list, 'state')), ['Survival 10', 'Lobby', 'Survival 2', 'Test']);
  assert.deepEqual(names(sortServers(list, 'memory'))[0], 'Survival 2');
  assert.deepEqual(names(sortServers(list, 'players'))[0], 'Survival 10');
  assert.deepEqual(names(sortServers(list, 'newest'))[0], 'Test');
});

test('groups: by name, no category last', () => {
  assert.deepEqual(
    groupServers(list).map((g) => [g.name, g.servers.length]),
    [
      ['hub', 1],
      ['Main', 2],
      ['', 1],
    ],
  );
});
