import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import { URL } from 'node:url';
import { BLANK_BOT_PERSONA, botIdFor, GMAIL_RULE_LINES, personaWithMailRules, type BotSkill } from './bot.ts';

test("the phone's words for a new bot are the desktop's", () => {
  const desktop = readFileSync(new URL('../../../dashboard-v2/src/lib/bot-templates.ts', import.meta.url), 'utf8').replaceAll('\\"', '"');
  for (const line of [BLANK_BOT_PERSONA, ...GMAIL_RULE_LINES]) assert.ok(desktop.includes(line), line);
});

test('an id comes from the name, without Turkish letters, and is never a taken one', () => {
  assert.equal(botIdFor('  İş Takipçisi ', []), 'is-takipcisi');
  assert.equal(botIdFor('Çevirmen', ['cevirmen', 'Cevirmen-2']), 'cevirmen-3');
  assert.equal(botIdFor('🙂', []), '');
});

test('a bot that reaches Gmail gets the mail rules once; an older form of them is completed', () => {
  const skills: BotSkill[] = [{ id: 'g', name: 'Gmail', description: '', kind: 'app', active: true }, { id: 'p', name: 'gmail yazımı', description: '', kind: 'skill', active: true }];
  assert.equal(personaWithMailRules('Sen', ['p'], skills), 'Sen');
  const ruled = personaWithMailRules('Sen', ['g'], skills);
  assert.equal(ruled, `Sen\n\n${GMAIL_RULE_LINES.join('\n')}`);
  assert.equal(personaWithMailRules(ruled, ['g'], skills), ruled);
  assert.equal(personaWithMailRules(`Sen\n\n${GMAIL_RULE_LINES.slice(0, -1).join('\n')}`, ['g'], skills), ruled);
});
