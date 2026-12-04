// Tests for the dashboard's event paging helpers in src/lib/network.ts; run with npm test.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { eventsQuery, mergeEvents, playerCount, type PanelEvent } from '../src/lib/network.ts';

const ev = (cursor: string): PanelEvent => ({ at: '', action: 'server.start', user_name: '', server_id: 's', server_name: 'S', detail: '', cursor });

test('eventsQuery sets only the filters that are given', () => {
  assert.equal(eventsQuery({}), '/events?limit=12');
  assert.equal(eventsQuery({ server: 'abc', type: 'power', before: '17.3', limit: 25 }), '/events?limit=25&server=abc&type=power&before=17.3');
});

test('mergeEvents puts new events in front and keeps older pages', () => {
  const have = [ev('5.5'), ev('4.4'), ev('3.3'), ev('2.2')];
  const merged = mergeEvents([ev('6.6'), ev('5.5'), ev('4.4')], have);
  assert.deepEqual(
    merged.map((e) => e.cursor),
    ['6.6', '5.5', '4.4', '3.3', '2.2'],
  );
  assert.equal(mergeEvents([ev('5.5')], have), have, 'nothing new: same list');
});

test('playerCount shows max players when known', () => {
  assert.equal(playerCount(3, 20), '3/20');
  assert.equal(playerCount(3, -1), '3');
  assert.equal(playerCount(-1, 20), '');
});
