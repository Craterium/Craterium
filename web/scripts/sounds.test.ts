// Tests for src/lib/soundlogic.ts; run with npm test.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { transition, soundFile } from '../src/lib/soundlogic.ts';

const s = (state: string, install = 'installed') => ({ state, install }) as never;

test('state changes map to sounds', () => {
  assert.equal(transition(s('starting'), s('running')), 'started');
  assert.equal(transition(s('stopped'), s('running')), 'started');
  assert.equal(transition(s('stopping'), s('stopped')), 'stopped');
  assert.equal(transition(s('running'), s('crashed')), 'crashed');
  assert.equal(transition(s('running'), s('running')), null);
  assert.equal(transition(s('stopped'), s('starting')), null);
});

test('node coming back is not an event', () => {
  assert.equal(transition(s('unknown'), s('running')), null);
  assert.equal(transition(s('running'), s('unknown')), null);
});

test('end of an install plays installed, not stopped', () => {
  assert.equal(transition(s('installing', 'installing'), s('stopped', 'installed')), 'installed');
  assert.equal(transition(s('installing', 'installing'), s('install_failed', 'failed')), null);
});

test('files', () => {
  assert.equal(soundFile('crashed', 'short'), '/sounds/crashed.mp3');
  assert.equal(soundFile('installed', 'melody'), '/sounds/installed-melody.mp3');
  assert.equal(soundFile('installed', 'short'), '/sounds/installed.mp3');
});
