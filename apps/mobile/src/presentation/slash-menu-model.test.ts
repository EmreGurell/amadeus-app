import assert from 'node:assert/strict';
import test from 'node:test';
import { MAX_CHAT_SKILLS, matchesSlashQuery, pickableSkills, slashMenuQuery } from './slash-menu-model.ts';

const skill = (id: string, name: string, description = '') => ({ id, name, description });

test('the menu opens only for a lone slash token', () => {
  assert.equal(slashMenuQuery('/'), '');
  assert.equal(slashMenuQuery('/re'), 're');
  assert.equal(slashMenuQuery('/re view'), null);
  assert.equal(slashMenuQuery('merhaba /re'), null);
  assert.equal(slashMenuQuery(''), null);
});
test('matching folds Turkish case and dotless i', () => {
  assert.equal(matchesSlashQuery(['İnceleme'], 'inc'), true);
  assert.equal(matchesSlashQuery(['ILIK'], 'ılık'), true);
  assert.equal(matchesSlashQuery(['plan'], 'xyz'), false);
  assert.equal(matchesSlashQuery(['plan'], ''), true);
});
test('chosen skills are hidden and three is the limit', () => {
  const all = [skill('a', 'özet'), skill('b', 'plan', 'adım adım'), skill('c', 'kod'), skill('d', 'test')];
  assert.deepEqual(pickableSkills(all, '', ['a']).map(s => s.id), ['b', 'c', 'd']);
  assert.deepEqual(pickableSkills(all, 'adım', []).map(s => s.id), ['b']);
  assert.equal(MAX_CHAT_SKILLS, 3);
  assert.deepEqual(pickableSkills(all, '', ['a', 'b', 'c']), []);
});
