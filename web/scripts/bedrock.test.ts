// Tests for src/lib/bedrock.ts; run with npm test.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { acceptsBedrock, firewallPorts, mediaPort, runtimeLabel, statusState } from '../src/lib/bedrock.ts';

test('mediaPort follows Geyser: port+1 with both transports, the same port for NetherNet only', () => {
  assert.equal(mediaPort({ port: 19132, transport: 'both', webrtc_port: 0 }), 19133);
  assert.equal(mediaPort({ port: 19132, transport: 'nethernet', webrtc_port: 0 }), 19132);
  assert.equal(mediaPort({ port: 19132, transport: 'both', webrtc_port: 20000 }), 20000);
});

test('firewallPorts names TCP and UDP for the Bedrock port', () => {
  assert.equal(firewallPorts({ port: 19132, transport: 'both', webrtc_port: 0 }), 'TCP+UDP 19132, UDP 19133');
  assert.equal(firewallPorts({ port: 19611, transport: 'nethernet', webrtc_port: 0 }), 'TCP+UDP 19611');
});

test('labels and states', () => {
  assert.equal(runtimeLabel('native'), 'Native Java');
  assert.equal(runtimeLabel('docker:container:abc'), "Docker, the panel's network");
  assert.equal(statusState('downloading'), 'starting');
  assert.equal(statusState('crashed'), 'error');
  assert.equal(statusState('disabled'), 'stopped');
  assert.equal(acceptsBedrock({ bedrock: true }), true);
  assert.equal(acceptsBedrock({}), false);
});
