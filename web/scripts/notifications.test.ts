// Tests for src/lib/notifications.ts; run with npm test.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { blankInput, channelHealth, cleanInput, groupEvents, ruleSummary, severityState, toInput, type Channel, type EventInfo } from '../src/lib/notifications.ts';

const ev = (type: string, group: string, def: boolean): EventInfo => ({ type, label: type, group, severity: 'error', default: def, server: true, admin_only: false });
const events = [ev('server.crashed', 'Servers', true), ev('server.started', 'Servers', false), ev('node.offline', 'Nodes', true)];

const channel = (over: Partial<Channel> = {}): Channel => ({
  id: 'c1',
  name: 'Discord',
  type: 'discord',
  enabled: true,
  events: ['server.crashed'],
  servers: [],
  allow_private: false,
  config: { username: '' },
  secrets: { url: { set: true, hint: 'https://discord.com/…' } },
  last_attempt_at: null,
  last_success_at: null,
  last_error: '',
  last_error_at: null,
  sent: 0,
  failed: 0,
  queued: 0,
  ...over,
});

test('channelHealth follows the newest outcome', () => {
  assert.equal(channelHealth(channel()).label, 'Not used yet');
  assert.equal(channelHealth(channel({ enabled: false })).state, 'stopped');
  assert.equal(channelHealth(channel({ queued: 2 })).label, 'Sending 2');
  assert.equal(channelHealth(channel({ queued: 2, last_error_at: '2026-12-01T11:00:00Z' })).label, 'Failing, 2 waiting');
  assert.equal(channelHealth(channel({ last_success_at: '2026-12-01T10:00:00Z' })).state, 'running');
  assert.equal(channelHealth(channel({ last_success_at: '2026-12-01T10:00:00Z', last_error_at: '2026-12-01T11:00:00Z' })).state, 'error');
  assert.equal(channelHealth(channel({ last_success_at: '2026-12-01T12:00:00Z', last_error_at: '2026-12-01T11:00:00Z' })).state, 'running');
});

test('ruleSummary names the servers', () => {
  assert.equal(ruleSummary({ events: ['a', 'b'], servers: [] }), '2 events · all servers');
  assert.equal(ruleSummary({ events: ['a'], servers: ['s1'] }, { s1: 'Survival' }), '1 event · Survival');
  assert.equal(ruleSummary({ events: [], servers: ['s1', 's2'] }), '0 events · 2 servers');
});

test('groups keep the catalog order', () => {
  assert.deepEqual(
    groupEvents(events).map((g) => [g.group, g.events.length]),
    [
      ['Servers', 2],
      ['Nodes', 1],
    ],
  );
});

test('a new channel starts with the default events', () => {
  const i = blankInput('ntfy', events);
  assert.deepEqual(i.events, ['server.crashed', 'node.offline']);
  assert.equal(i.config.server, 'https://ntfy.sh');
  assert.equal(i.type, 'ntfy');
});

test('an edit sends no secret it did not type, and strings for config', () => {
  const i = toInput(channel());
  assert.deepEqual(i.secrets, {});
  i.secrets.url = '  ';
  (i.config as Record<string, unknown>).port = 587;
  const out = cleanInput(i);
  assert.deepEqual(out.secrets, {});
  assert.equal(out.config.port, '587');
  i.secrets.url = ' https://discord.com/api/webhooks/1/x ';
  assert.equal(cleanInput(i).secrets.url, 'https://discord.com/api/webhooks/1/x');
});

test('severity glyphs', () => {
  assert.equal(severityState('warning'), 'starting');
  assert.equal(severityState('success'), 'running');
});
