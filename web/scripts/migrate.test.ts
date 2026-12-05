// Tests for src/lib/migrate.ts; run with npm test.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { blockedBy, sideLabel, sortConsequences, statusTone, updatable, type MigratePlan } from '../src/lib/migrate.ts';

function plan(over: Partial<MigratePlan> = {}): MigratePlan {
  return {
    from: { software: 'paper', name: 'Paper', kind: 'server', version: '1.21.4', build: '232', stable: true },
    to: { software: 'paper', name: 'Paper', kind: 'server', version: '1.21.10', build: '100', stable: true },
    consequences: [],
    direction: 'upgrade',
    downgrade: false,
    risky: false,
    blockers: [],
    addons_carry: true,
    java: { from: 21, to: 21, changes: false, detail: '' },
    addons: null,
    backup: { available: true },
    running: false,
    eula_required: true,
    unverified: false,
    node_name: 'local',
    ...over,
  };
}

const all = { eula: true, downgrade: true, risks: true, unverified: true };

test('blockedBy asks for each confirmation the plan needs', () => {
  assert.equal(blockedBy(plan(), all), '');
  assert.equal(blockedBy(plan(), { ...all, eula: false }), 'Accept the Minecraft EULA.');
  assert.equal(blockedBy(plan({ eula_required: false }), { ...all, eula: false }), '');
  assert.equal(blockedBy(plan({ downgrade: true }), { ...all, downgrade: false }), 'Confirm the downgrade.');
  assert.equal(blockedBy(plan({ risky: true }), { ...all, risks: false }), 'Confirm the consequences.');
  assert.equal(blockedBy(plan({ unverified: true }), { ...all, unverified: false }), 'Confirm the unverified download.');
  assert.equal(blockedBy(plan({ blockers: ['Busy.'] }), all), 'Busy.');
});

test('consequences sort by level, most serious first', () => {
  const c = sortConsequences([
    { level: 'info', code: 'a', title: '', detail: '' },
    { level: 'danger', code: 'b', title: '', detail: '' },
    { level: 'warning', code: 'c', title: '', detail: '' },
    { level: 'danger', code: 'd', title: '', detail: '' },
  ]);
  assert.deepEqual(
    c.map((x) => x.code),
    ['b', 'd', 'c', 'a'],
  );
});

test('updatable counts enabled jars with a version for the target', () => {
  const items = [
    { file: 'a.jar', enabled: true, status: 'available' as const },
    { file: 'b.jar', enabled: false, status: 'available' as const },
    { file: 'c.jar', enabled: true, status: 'current' as const },
  ];
  assert.equal(updatable(plan({ addons: { label: 'Plugins', dir: 'plugins', items, checked: true, truncated: false } })), 1);
  assert.equal(updatable(plan({ addons: { label: 'Plugins', dir: 'plugins', items, checked: false, truncated: false } })), 0);
  assert.equal(updatable(plan()), 0);
});

test('labels and tones', () => {
  assert.equal(sideLabel({ name: 'Paper', software: 'paper', version: '1.21.4', build: '232' }), 'Paper 1.21.4 (build 232)');
  assert.equal(sideLabel({ software: 'vanilla', version: '26.1', build: 'latest' }), 'vanilla 26.1');
  assert.equal(statusTone('available'), 'good');
  assert.equal(statusTone('unknown'), 'warn');
  assert.equal(statusTone('not_loaded'), 'bad');
});
