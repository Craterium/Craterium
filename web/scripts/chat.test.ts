// Tests for src/lib/chat.ts; run with npm test.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { append, hasChat, isSystem, type ChatMessage } from '../src/lib/chat.ts';

const msg = (text: string): ChatMessage => ({ kind: 'chat', name: 'Steve', text });

test('append keeps the newest messages', () => {
  let l: ChatMessage[] = [];
  for (let i = 0; i < 5; i++) l = append(l, msg(String(i)), 3);
  assert.deepEqual(
    l.map((m) => m.text),
    ['2', '3', '4'],
  );
});

test('system rows', () => {
  assert.equal(isSystem({ kind: 'join', name: 'Steve', text: 'Steve joined the game' }), true);
  assert.equal(isSystem({ kind: 'death', name: 'Steve', text: 'Steve drowned' }), true);
  assert.equal(isSystem(msg('hi')), false);
  assert.equal(isSystem({ kind: 'panel', name: 'Alice', text: 'hi' }), false);
});

test('proxies have no chat tab', () => {
  assert.equal(hasChat({ kind: 'server' }), true);
  assert.equal(hasChat({ kind: 'proxy' }), false);
});
