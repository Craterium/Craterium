// Tests for src/lib/quota.ts; run with npm test.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { formatBytes, joinQuota, percent, splitQuota, usageLabel } from '../src/lib/quota.ts';

test('quota form round-trips MB and GB', () => {
  assert.deepEqual(splitQuota(0), { value: 0, unit: 'MB' });
  assert.deepEqual(splitQuota(10240), { value: 10, unit: 'GB' });
  assert.deepEqual(splitQuota(1500), { value: 1500, unit: 'MB' });
  assert.equal(joinQuota(10, 'GB'), 10240);
  assert.equal(joinQuota(1.5, 'GB'), 1536);
  assert.equal(joinQuota(0, 'GB'), 0);
  assert.equal(joinQuota(-1, 'MB'), null);
  assert.equal(joinQuota(Number.NaN, 'MB'), null);
  assert.equal(joinQuota(64 * 1024, 'GB'), 64 * 1024 * 1024); // 64 TB, the most
  assert.equal(joinQuota(70000, 'GB'), null);
  assert.equal(joinQuota(64 * 1024 * 1024 + 1, 'MB'), null);
});

test('percent and labels', () => {
  assert.equal(percent({ quota_bytes: 0, used_bytes: 5 }), null);
  assert.equal(percent({ quota_bytes: 100, used_bytes: -1 }), null);
  assert.equal(percent({ quota_bytes: 200, used_bytes: 50 }), 25);
  assert.equal(formatBytes(512), '512 B');
  assert.equal(formatBytes(1536), '1.5 KB');
  assert.equal(formatBytes(10 * 1024 ** 3), '10 GB');
  const base = { measured_at: null, state: 'ok' as const, warn_percent: 90 };
  assert.equal(usageLabel({ ...base, quota_bytes: 10 * 1024 ** 3, used_bytes: 3.2 * 1024 ** 3 }), '3.2 GB of 10 GB');
  assert.equal(usageLabel({ ...base, quota_bytes: 0, used_bytes: 1024 ** 2 }), '1.0 MB');
  assert.equal(usageLabel({ ...base, quota_bytes: 1024 ** 3, used_bytes: -1 }), '? of 1.0 GB');
  assert.equal(usageLabel({ ...base, quota_bytes: 0, used_bytes: -1 }), 'not measured yet');
});
