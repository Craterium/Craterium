// Tests for src/lib/profile.ts; run with npm test.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { actionsFor, duration, profileHref, sessionLength, validQuery, type ProfileServer } from '../src/lib/profile.ts';

test('duration', () => {
  assert.equal(duration(10), 'under a minute');
  assert.equal(duration(45 * 60), '45 min');
  assert.equal(duration(2 * 3600), '2 h');
  assert.equal(duration(2 * 3600 + 5 * 60), '2 h 5 min');
  assert.equal(duration(50 * 3600), '2 d 2 h');
  assert.equal(duration(72 * 3600), '3 d');
  assert.equal(sessionLength('2026-12-01T10:00:00Z', '2026-12-01T11:30:00Z'), '1 h 30 min');
  assert.equal(sessionLength('2026-12-01T11:00:00Z', '2026-12-01T10:00:00Z'), 'under a minute');
});

test('queries and links', () => {
  assert.equal(validQuery('Steve'), true);
  assert.equal(validQuery(' .Builder '), true);
  assert.equal(validQuery('8667ba71-b85a-4004-af54-457a9734eed7'), true);
  assert.equal(validQuery('8667ba71b85a4004af54457a9734eed7'), true);
  assert.equal(validQuery('no spaces'), false);
  assert.equal(validQuery('a'.repeat(18)), false);
  assert.equal(profileHref('.Builder'), '/players/.Builder');
  assert.equal(profileHref('a/b'), '/players/a%2Fb');
});

const base: ProfileServer = {
  server_id: 's',
  server_name: 'S',
  kind: 'server',
  state: 'running',
  supported: true,
  apply: 'console',
  name: 'Steve',
  whitelisted: true,
  in_name_cache: false,
  sessions: 0,
  played_seconds: 0,
  can_manage: true,
};

test('actions', () => {
  assert.deepEqual(actionsFor({ ...base, can_manage: false }), { whitelist: false, op: false, ban: false, kick: false, why: '' });
  // kick only while online on a running server
  assert.equal(actionsFor(base).kick, false);
  assert.equal(actionsFor({ ...base, online_since: '2026-12-01T10:00:00Z' }).kick, true);
  assert.equal(actionsFor({ ...base, apply: 'file', online_since: '2026-12-01T10:00:00Z' }).kick, false);
  // busy server: nothing, with the reason
  const busy = actionsFor({ ...base, apply: '', apply_note: 'The server is starting.' });
  assert.equal(busy.whitelist || busy.op || busy.ban, false);
  assert.equal(busy.why, 'The server is starting.');
  // Bedrock names: whitelist only
  const bed = actionsFor({ ...base, name: '.Builder' });
  assert.deepEqual([bed.whitelist, bed.op, bed.ban], [true, false, false]);
  // a proxy has no lists
  assert.equal(actionsFor({ ...base, supported: false }).whitelist, false);
});
