// Tests for src/lib/activity.ts; run with npm test.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { actionLabel, activityPath } from '../src/lib/activity.ts';

test('labels known actions, prefixes and unknown ones', () => {
  assert.equal(actionLabel('server.start'), 'Started the server');
  assert.equal(actionLabel('server.players.ban.add'), 'Players: ban add');
  assert.equal(actionLabel('world.delete'), 'Worlds: delete');
  assert.equal(actionLabel('something.new'), 'something.new');
});

test('path carries group and cursor', () => {
  assert.equal(activityPath('abc'), '/servers/abc/activity');
  assert.equal(activityPath('abc', 'console', '12.3'), '/servers/abc/activity?group=console&before=12.3');
});
