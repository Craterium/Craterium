// Tests for src/lib/sharing.ts; run with npm test.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { DEFAULT_SHARE_RIGHTS, CODE_HOURS, SHARE_DAYS, looksLikeCode } from '../src/lib/sharing.ts';

const secret = 'A'.repeat(43);

test('share codes are recognised, also when pasted across lines', () => {
  const url = Buffer.from('https://panel.example.com').toString('base64url');
  assert.ok(looksLikeCode(`crt-share:${url}.abcdefghij234567.${secret}`));
  assert.ok(looksLikeCode(`  crt-share:${url}.abcdefghij234567.\n${secret} `));
  assert.ok(!looksLikeCode(`crt-share:${url}.abcdefghij234567.${secret.slice(1)}`));
  assert.ok(!looksLikeCode('crt_AbCdEf'));
  assert.ok(!looksLikeCode(''));
});

test('the offered expiries match the server (share_owner.go)', () => {
  assert.deepEqual(
    CODE_HOURS.map((c) => c.hours),
    [1, 24, 72, 168],
  );
  assert.deepEqual(
    SHARE_DAYS.map((d) => d.days),
    [0, 1, 7, 30, 90, 365],
  );
  assert.deepEqual(DEFAULT_SHARE_RIGHTS, ['view', 'console', 'power']);
});
