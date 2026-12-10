// Tests for src/lib/progress.ts; run with npm test.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { amountText, detailText, etaSeconds, etaText, fraction, percentText, stepProgress } from '../src/lib/progress.ts';

test('fraction and percent', () => {
  assert.equal(fraction(null), -1);
  assert.equal(fraction({ done: 5, total: 0, unit: 'bytes' }), -1);
  assert.equal(fraction({ done: 50, total: 200, unit: 'bytes' }), 0.25);
  assert.equal(fraction({ done: 300, total: 200, unit: 'bytes' }), 1);
  assert.equal(percentText({ done: 999, total: 1000, unit: 'bytes' }), '99%');
  assert.equal(percentText({ done: 1, total: 0, unit: 'bytes' }), '');
});

test('amounts', () => {
  assert.equal(amountText({ done: 5 * 1024 * 1024, total: 20 * 1024 * 1024, unit: 'bytes' }), '5.0 MB of 20 MB');
  assert.equal(amountText({ done: 1536, total: 0, unit: 'bytes' }), '1.5 KB');
  assert.equal(amountText({ done: 1204, total: 5000, unit: 'entries' }), '1,204 of 5,000 files');
  assert.equal(amountText({ done: 1, total: 2, unit: 'parts' }), '');
});

test('eta', () => {
  assert.equal(etaSeconds({ done: 0, total: 100, unit: 'bytes' }), -1);
  assert.equal(etaSeconds({ done: 50, total: 100, unit: 'bytes', rate: 10 }), 5);
  assert.equal(etaText({ done: 50, total: 100, unit: 'bytes', rate: 10 }), 'a few seconds left');
  assert.equal(etaText({ done: 0, total: 450, unit: 'bytes', rate: 10 }), 'about 50 s left');
  assert.equal(etaText({ done: 0, total: 1800, unit: 'bytes', rate: 10 }), 'about 3 min left');
  assert.equal(etaText({ done: 0, total: 3600 * 25, unit: 'bytes', rate: 10 }), 'about 2 h 30 min left');
  assert.equal(etaText({ done: 100, total: 100, unit: 'bytes', rate: 10 }), '');
  assert.equal(detailText({ done: 1024, total: 2048, unit: 'bytes', rate: 1024 }), '1.0 KB of 2.0 KB · a few seconds left');
});

test('install steps', () => {
  assert.equal(stepProgress(null), null);
  assert.equal(stepProgress({ progress: -1 }), null);
  assert.deepEqual(stepProgress({ progress: 0.5, done: 5, total: 10, unit: 'bytes', rate: 2 }), { label: undefined, done: 5, total: 10, unit: 'bytes', rate: 2 });
  // an older agent sends the fraction only
  assert.equal(fraction(stepProgress({ progress: 0.5 })), 0.5);
});
