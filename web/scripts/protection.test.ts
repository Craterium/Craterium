// Tests for src/lib/protection.ts; run with npm test.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { LIMIT_ROWS, REASONS, refusedLogins, serverMode, validateConfig, type ProtectionConfig } from '../src/lib/protection.ts';

// the defaults of internal/gameproxy/guard.go
const defaults = (): ProtectionConfig => ({
  logins: { burst: 200, per_minute: 1200 },
  server_logins: { burst: 100, per_minute: 600 },
  address_logins: { burst: 10, per_minute: 20 },
  subnet_logins: { burst: 50, per_minute: 120 },
  pings: { burst: 500, per_minute: 6000 },
  address_pings: { burst: 30, per_minute: 120 },
  names_per_address: 12,
  auto: true,
  auto_threshold: 40,
  auto_seconds: 30,
  quiet_minutes: 10,
  allow_whitelisted: true,
  servers: {},
});

test('reasons match the server (gameproxy.RefusedReasons)', () => {
  assert.deepEqual(REASONS.map((r) => r.id).sort(), ['names', 'pings', 'rate_address', 'rate_network', 'rate_server', 'rate_subnet', 'unknown']);
  assert.equal(LIMIT_ROWS.length, 6);
});

test('refused logins leave pings out', () => {
  assert.equal(refusedLogins({ refused: { unknown: 3, rate_server: 2, pings: 100 } }), 5);
});

test('per-server overrides win over the network mode', () => {
  const c = { servers: { a: 'always', b: 'never' } as ProtectionConfig['servers'] };
  assert.equal(serverMode(c, false, 'a'), 'known');
  assert.equal(serverMode(c, true, 'b'), 'open');
  assert.equal(serverMode(c, true, 'c'), 'known');
  assert.equal(serverMode(c, false, 'c'), 'open');
});

test('validateConfig', () => {
  assert.equal(validateConfig(defaults()), '');
  const off = defaults();
  off.subnet_logins = { burst: 0, per_minute: 0 };
  assert.equal(validateConfig(off), '');
  const noRate = defaults();
  noRate.address_logins = { burst: 5, per_minute: 0 };
  assert.match(validateConfig(noRate), /each address/);
  const frac = defaults();
  frac.logins = { burst: 1.5, per_minute: 10 };
  assert.match(validateConfig(frac), /whole numbers/);
  const quiet = defaults();
  quiet.quiet_minutes = 0;
  assert.match(validateConfig(quiet), /quiet/);
  const win = defaults();
  win.auto_seconds = 301;
  assert.match(validateConfig(win), /window/);
});
