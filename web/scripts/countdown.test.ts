// Tests for src/lib/countdown.ts; run with npm test.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { canWarn, clockLeft, confirmLabel, countdownLabel, defaultWarn, leftNow, loadWarn, saveWarn, warnLabel, type Countdown } from '../src/lib/countdown.ts';

test('labels', () => {
  assert.equal(warnLabel(0), 'Now');
  assert.equal(warnLabel(60), '1 min');
  assert.equal(warnLabel(900), '15 min');
  assert.equal(warnLabel(90), '90 s');
  assert.equal(confirmLabel('restart', 0), 'Restart now');
  assert.equal(confirmLabel('stop', 300), 'Stop in 5 min');
  assert.equal(clockLeft(245), '4:05');
  assert.equal(clockLeft(9), '0:09');
  assert.equal(clockLeft(900), '15:00');
  assert.equal(clockLeft(-3), '0:00');
});

test('chip', () => {
  const c: Countdown = { action: 'restart', source: 'panel', by: 'Alice', seconds: 300, left: 245, at: '' };
  assert.equal(countdownLabel(c, 245), 'Restarts in 4:05');
  assert.equal(countdownLabel({ ...c, action: 'stop' }, 9), 'Stops in 0:09');
  assert.equal(countdownLabel({ ...c, source: 'schedule' }, 30), 'Scheduled restart in 0:30');
  assert.equal(countdownLabel(c, 0), 'Restarting now');
  assert.equal(countdownLabel({ ...c, action: 'stop' }, 0), 'Stopping now');
  // the browser counts down from when it read the server, not by its own clock against "at"
  assert.equal(leftNow(c, 1000, 1000), 245);
  assert.equal(leftNow(c, 1000, 6999), 240);
  assert.equal(leftNow(c, 1000, 1000 + 400_000), 0);
});

test('who can warn', () => {
  assert.equal(canWarn({ kind: 'server', state: 'running', countdown: null }), true);
  assert.equal(canWarn({ kind: 'proxy', state: 'running', countdown: null }), false);
  assert.equal(canWarn({ kind: 'server', state: 'stopped', countdown: null }), false);
  // an older panel that shares the server sends no countdown field
  assert.equal(canWarn({ kind: 'server', state: 'running' }), false);
});

test('remembered choice', () => {
  assert.equal(defaultWarn(0, 900), 0);
  assert.equal(defaultWarn(-1, 900), 900);
  assert.equal(defaultWarn(3, 60), 60);
  // no localStorage under node: the default, and saving does not throw
  assert.equal(loadWarn(), 300);
  saveWarn(60);
  const store = new Map<string, string>();
  (globalThis as any).localStorage = { getItem: (k: string) => store.get(k) ?? null, setItem: (k: string, v: string) => store.set(k, v) };
  try {
    saveWarn(900);
    assert.equal(loadWarn(), 900);
    store.set('crt.power.warn', '42');
    assert.equal(loadWarn(), 300);
    store.set('crt.power.warn', '0');
    assert.equal(loadWarn(), 0);
  } finally {
    delete (globalThis as any).localStorage;
  }
});
