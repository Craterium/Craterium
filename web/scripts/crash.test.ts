// Tests for src/lib/crash.ts; run with npm test.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { crashSettingsError, culpritLabel, duration, restartLabel, sourceLabel, type CrashAnalysis } from '../src/lib/crash.ts';

test('durations', () => {
  assert.equal(duration(9.2), '10 s');
  assert.equal(duration(0), '0 s');
  assert.equal(duration(-3), '0 s');
  assert.equal(duration(60), '1 min');
  assert.equal(duration(90), '1 min 30 s');
});

test('restart labels', () => {
  const now = Date.parse('2026-12-10T12:00:00Z');
  const at = (s: number) => new Date(now + s * 1000).toISOString();
  assert.equal(restartLabel({ state: 'scheduled', at: at(30), attempt: 2, max: 3, crashes: 2 }, now), 'Restarting in 30 s (2 of 3)');
  assert.equal(restartLabel({ state: 'scheduled', at: at(-1), attempt: 2, max: 3, crashes: 2 }, now), 'Restarting now (2 of 3)');
  assert.equal(restartLabel({ state: 'waiting', at: at(0), attempt: 1, max: 3, crashes: 1, reason: 'busy' }, now), 'Restart waiting (1 of 3)');
  assert.equal(restartLabel({ state: 'gave_up', at: at(0), attempt: 3, max: 3, crashes: 4 }, now), 'Gave up after 4 crashes');
  assert.equal(restartLabel({ state: 'gave_up', at: at(0), attempt: 0, max: 3, crashes: 1 }, now), 'Not restarted');
});

test('culprits and sources', () => {
  assert.equal(culpritLabel({ kind: 'plugin', name: 'EssentialsX', via: 'stack trace' }), 'Plugin EssentialsX');
  assert.equal(culpritLabel({ kind: 'mod', name: 'Better Spawns', id: 'betterspawns', via: 'x' }), 'Mod Better Spawns (betterspawns)');
  assert.equal(culpritLabel({ kind: 'mod', name: 'sodium', id: 'sodium', via: 'x' }), 'Mod sodium');
  assert.equal(culpritLabel({ kind: 'package', name: 'net.example.shops', via: 'x' }), 'Code in net.example.shops');
  const a: CrashAnalysis = { kind: 'log', matches: [], crashed: true, at: '' };
  assert.equal(sourceLabel(a), 'the console');
  assert.equal(sourceLabel({ ...a, kind: 'crash_report', file: 'crash-reports/x.txt' }), 'the crash report');
  assert.equal(sourceLabel({ ...a, kind: 'jvm_error', file: 'hs_err_pid1.log' }), 'the JVM error log');
});

test('settings validation', () => {
  assert.equal(crashSettingsError(3, 10), '');
  assert.match(crashSettingsError(0, 10), /1 to 10/);
  assert.match(crashSettingsError(11, 10), /1 to 10/);
  assert.match(crashSettingsError(2.5, 10), /1 to 10/);
  assert.match(crashSettingsError(3, 0), /24 hours/);
  assert.match(crashSettingsError(3, 1441), /24 hours/);
});
