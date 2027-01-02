import assert from 'node:assert/strict';
import test from 'node:test';
import type { BotDetail, BotForm } from '../domain/bot.ts';
import type { BotsRepository } from '../domain/repositories.ts';
import { saveBot } from './save-bot.ts';

const config = { baseUrl: 'https://example.test', deviceToken: 't', sessionId: 's' };
const form: BotForm = { name: ' Yeni bot ', task: 'İş', persona: 'Sen', brand: 'claude', model: null, approvalMode: 'ask' };
const skills = ['a', 'b', 'c'].map((id) => ({ id, name: id.toUpperCase(), description: '', kind: 'skill' as const, active: true }));

function fake(refuse: string[] = []) {
  const did: string[] = [];
  const bots = {
    create: async (_c: unknown, id: string, next: BotForm) => { did.push(`create ${id}`); return { id, ...next, skillIds: [] }; },
    update: async (_c: unknown, id: string, next: BotForm, brandChanged: boolean) => { did.push(`update ${id}${brandChanged ? ' brand' : ''}`); return { id, ...next, skillIds: ['a', 'b'] }; },
    setSkill: async (_c: unknown, _id: string, skill: string, on: boolean) => { if (refuse.includes(skill)) throw new Error('no'); did.push(`${on ? '+' : '-'}${skill}`); },
  } as unknown as BotsRepository;
  return { bots, did };
}

test('a new bot gets an id from its name and its skills; what failed is named and only that is left for the next try', async () => {
  const first = fake(['b']);
  const saved = await saveBot({ bots: first.bots, config, before: null, form, skillIds: ['a', 'b'], skills, taken: ['yeni-bot'] });
  assert.deepEqual(first.did, ['create yeni-bot-2', '+a']);
  assert.deepEqual([saved.failed, saved.bot.skillIds, saved.bot.name], [['B'], ['a'], 'Yeni bot']);
});

test('an edited bot keeps its id; only the changed skills are written, and another provider is said', async () => {
  const before: BotDetail = { id: 'eski', ...form, skillIds: ['a', 'b'] };
  const { bots, did } = fake();
  await saveBot({ bots, config, before, form: { ...form, brand: 'codex' }, skillIds: ['b', 'c'], skills, taken: [] });
  assert.deepEqual(did, ['update eski brand', '+c', '-a']);
});

test('nothing is sent without a name, a task and a manner', async () => {
  for (const [field, value] of [['name', ' '], ['task', ''], ['persona', ' '], ['name', '🙂']] as const) {
    const { bots, did } = fake();
    await assert.rejects(saveBot({ bots, config, before: null, form: { ...form, [field]: value }, skillIds: [], skills, taken: [] }));
    assert.deepEqual(did, []);
  }
});
