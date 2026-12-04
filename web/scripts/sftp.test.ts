// Tests for src/lib/sftp.ts; run with npm test.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { sftpCommand, sftpURL, type ServerSftp } from '../src/lib/sftp.ts';

const base: ServerSftp = {
  available: true,
  can_manage: true,
  node_supported: true,
  enabled: true,
  username: 'survival.k3j9ab',
  has_password: true,
  host: 'panel.example.com',
  port: 2022,
  keys: [],
  authorized_keys: '',
  sessions: 0,
};

test('sftpCommand names the port unless it is 22', () => {
  assert.equal(sftpCommand(base), 'sftp -P 2022 survival.k3j9ab@panel.example.com');
  assert.equal(sftpCommand({ ...base, port: 22 }), 'sftp survival.k3j9ab@panel.example.com');
});

test('sftpURL brackets IPv6 hosts', () => {
  assert.equal(sftpURL(base), 'sftp://survival.k3j9ab@panel.example.com:2022');
  assert.equal(sftpURL({ ...base, host: '2001:db8::1' }), 'sftp://survival.k3j9ab@[2001:db8::1]:2022');
});
