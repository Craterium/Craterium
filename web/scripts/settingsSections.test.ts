// Tests for src/lib/settingsSections.ts; run with npm test.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { SETTINGS_SECTIONS, searchSections, sectionFromHash } from '../src/lib/settingsSections.ts';

const ids = (q: string) => searchSections(q).map((s) => s.id);

test('empty search lists everything in order', () => {
  assert.deepEqual(ids(''), SETTINGS_SECTIONS.map((s) => s.id));
  assert.deepEqual(ids('   '), SETTINGS_SECTIONS.map((s) => s.id));
});

test('finds sections by field names and keywords', () => {
  assert.equal(ids('s3')[0], 'backups');
  assert.equal(ids('time zone')[0], 'backups');
  assert.equal(ids('Discord')[0], 'notifications');
  assert.equal(ids('geyser')[0], 'bedrock');
  assert.equal(ids('gdpr')[0], 'privacy');
  assert.equal(ids('restart message')[0], 'warnings');
  assert.equal(ids('countdown')[0], 'warnings');
  assert.deepEqual(ids('nothing like this'), []);
});

test('every word must match; label hits rank first', () => {
  assert.deepEqual(ids('s3 discord'), []);
  // "retention" is in backups and privacy; privacy says it in its blurb, backups in its
  assert.ok(ids('retention').includes('backups') && ids('retention').includes('privacy'));
  assert.equal(ids('backups')[0], 'backups');
});

test('hash picks a section; unknown or page links fall back to the first', () => {
  assert.equal(sectionFromHash('#notifications'), 'notifications');
  assert.equal(sectionFromHash('#nope'), 'general');
  assert.equal(sectionFromHash('#users'), 'general');
  assert.equal(sectionFromHash(''), 'general');
});

test('ids are unique', () => {
  const all = SETTINGS_SECTIONS.map((s) => s.id);
  assert.equal(new Set(all).size, all.length);
});
