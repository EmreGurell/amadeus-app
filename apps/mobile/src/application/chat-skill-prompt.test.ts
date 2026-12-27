import assert from 'node:assert/strict';
import test from 'node:test';
import {
  foldTr, MAX_CHAT_SKILLS, parseLeadingSkills, prepareChatPrompt, resolveChatSkillSelection, serializeLeadingSkills,
} from './chat-skills.ts';

// Cases ported from apps/dashboard-v2/tests/chat-skills.test.ts.
const skill = (id: string, name = id) => ({ id, name });

test('folds Turkish dotted and dotless I', () => {
  assert.equal(foldTr('İSTANBUL IŞIK ı'), 'istanbul işik i');
});

test('parses only known leading skills and keeps unknown or excess tokens', () => {
  const known = [skill('one'), skill('two'), skill('three'), skill('four')];
  assert.deepEqual(parseLeadingSkills('/one /two write it', known), { skills: known.slice(0, 2), rest: 'write it' });
  assert.deepEqual(parseLeadingSkills('/unknown /one text', known), { skills: [], rest: '/unknown /one text' });
  assert.deepEqual(parseLeadingSkills('/one /two /three /four text', known), { skills: known.slice(0, 3), rest: '/four text' });
  assert.deepEqual(parseLeadingSkills('text /one', known), { skills: [], rest: 'text /one' });
  assert.equal(parseLeadingSkills('/one', known).rest, '');
});

test('keeps selection order and makes serialization idempotent', () => {
  const [one, two] = [skill('one'), skill('two')];
  assert.deepEqual(parseLeadingSkills('/two /one write this', [one, two]), { skills: [two, one], rest: 'write this' });
  assert.equal(serializeLeadingSkills([two, one], 'write this'), '/two /one write this');
  assert.equal(serializeLeadingSkills([two, one], '/two /one write this'), '/two /one write this');
  assert.equal(serializeLeadingSkills([two, one], '/one /two /two write this'), '/two /one write this');
  assert.equal(MAX_CHAT_SKILLS, 3);
  assert.equal(serializeLeadingSkills([skill('one'), skill('two'), skill('three'), skill('four')], 'x'), '/one /two /three x');
});

test('resolves selection in id order and reports ids missing from the catalog', () => {
  assert.deepEqual(resolveChatSkillSelection([skill('one'), skill('two')], ['two', 'missing', 'one', 'two']),
    { skills: [skill('two'), skill('one')], skillIds: ['two', 'one'], missingIds: ['missing'] });
});

test('prepares a send: valid skills in selection order, ids and text agree', () => {
  const [one, two] = [skill('one'), skill('two')];
  assert.deepEqual(prepareChatPrompt([one, two], ['two', 'deleted', 'one'], '/two /one Keep this'),
    { skills: [two, one], skillIds: ['two', 'one'], missingIds: ['deleted'], text: '/two /one Keep this' });
  assert.equal(prepareChatPrompt([one], ['one'], 'Keep this').text, '/one Keep this');
});

test('typed leading skills join the chips and ineligible ones stay plain text', () => {
  const [one, two] = [skill('one'), skill('two')];
  assert.deepEqual(prepareChatPrompt([one, two], [], '/two hello').skillIds, ['two']);
  const typedIneligible = prepareChatPrompt([one], [], '/two hello');
  assert.deepEqual(typedIneligible.skillIds, []);
  assert.equal(typedIneligible.text, '/two hello');
});

test('keeps selections untouched until the catalog is loaded, then drops only selected stale prefixes', () => {
  const [one, two] = [skill('one'), skill('two')];
  assert.deepEqual(prepareChatPrompt([], ['one'], '/one Keep this', { catalogLoaded: false }),
    { skills: [], skillIds: ['one'], missingIds: [], text: '/one Keep this' });
  assert.deepEqual(prepareChatPrompt([two], ['one', 'two'], '/one /two Keep this', { knownSkills: [one] }),
    { skills: [two], skillIds: ['two'], missingIds: ['one'], text: '/two Keep this' });
  assert.equal(prepareChatPrompt([two], ['two'], '/ad /two Keep this').text, '/two /ad Keep this');
});

test('does not rewrite the user text when no skill is selected, and keeps whitespace after an unselected token', () => {
  const text = '/tmp/example\n    açıklama\n\n  devam';
  assert.equal(serializeLeadingSkills([], text), text);
  assert.equal(serializeLeadingSkills([skill('s1', 'alpha')], '/tmp/example\n    açıklama'), '/alpha /tmp/example\n    açıklama');
});

test('skill names with spaces use a hyphenated token', () => {
  const spaced = skill('u1', 'daily planning');
  assert.equal(serializeLeadingSkills([spaced], 'görev'), '/daily-planning görev');
  assert.equal(serializeLeadingSkills([spaced], '/daily-planning görev'), '/daily-planning görev');
  assert.equal(parseLeadingSkills('/daily-planning görev', [spaced]).rest, 'görev');
});
