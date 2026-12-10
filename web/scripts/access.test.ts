// Tests for src/lib/access.ts; run with npm test.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { CODE_RIGHTS, PRESETS, RIGHTS, has, normalize, presetOf } from '../src/lib/access.ts';

test('the rights list matches the server (internal/store/access.go)', () => {
  assert.deepEqual(
    RIGHTS.map((r) => r.id),
    ['view', 'console', 'chat', 'power', 'files.read', 'files.write', 'secrets', 'config', 'players', 'plugins', 'backups', 'schedules', 'settings', 'resources', 'sftp', 'database'],
  );
  assert.deepEqual(CODE_RIGHTS, ['files.write', 'plugins', 'sftp']);
});

test('presets build on each other', () => {
  const [mod, op, man] = PRESETS;
  assert.deepEqual(normalize(mod.rights), ['view', 'console', 'chat', 'players']);
  assert.deepEqual(normalize(op.rights), ['view', 'console', 'chat', 'power', 'files.read', 'config', 'players', 'backups', 'schedules']);
  // everything but resources, which takes RAM and CPU from the node
  assert.deepEqual(normalize(man.rights), normalize(RIGHTS.map((r) => r.id).filter((r) => r !== 'resources')));
  assert.equal(presetOf(['players', 'chat', 'console', 'view']), 'Moderator');
  assert.equal(presetOf(['players', 'console', 'view']), '');
  assert.equal(presetOf(['console', 'view']), '');
});

test('normalize sorts, dedupes and drops unknown ids', () => {
  assert.deepEqual(normalize(['power', 'fly', 'console', 'power']), ['console', 'power']);
});

test('has reads a server or a list', () => {
  assert.equal(has({ rights: ['console'] }, 'console'), true);
  assert.equal(has({ rights: ['console'] }, 'power'), false);
  assert.equal(has(['power'], 'power'), true);
  assert.equal(has(null, 'view'), false);
  assert.equal(has({}, 'view'), false);
});
