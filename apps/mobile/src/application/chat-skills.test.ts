import assert from 'node:assert/strict';
import test from 'node:test';
import type { PromptSkill } from '../domain/entities.ts';
import { availableChatSkills, chatSkillAgentMissingNotice, chatSkillCheck, chatSkillRemovalNotice, prepareChatPrompt, splitChosenSkills, type SkillTarget } from './chat-skills.ts';

// Cases ported from apps/dashboard-v2/tests/chat-skill-eligibility.test.ts.
const prompt: PromptSkill = { id: 'authored', name: 'plan', description: '', source: 'authored', content: 'Plan first', active: true, gatewaySynced: true };
const plugin: PromptSkill = { ...prompt, id: 'plugin', name: 'plugin', source: 'github', content: null };
const other: PromptSkill = { ...plugin, id: 'other', name: 'other' };
const agent = (brand: string, engine: string | null = null, skillIds = ['plugin']): SkillTarget => ({ kind: 'agent', agent: { brand, engine, skillIds } });
const ids = (skills: PromptSkill[]) => skills.map((skill) => skill.id);

test('authored one-off prompts stay for every target while inactive and unsynced skills are rejected', () => {
  const unavailable = [{ ...prompt, id: 'inactive', active: false }, { ...prompt, id: 'offline', gatewaySynced: false }];
  const targets: SkillTarget[] = [{ kind: 'brand', brand: 'claude' }, { kind: 'brand', brand: 'codex' }, { kind: 'brand', brand: 'ollama' }, agent('claude', 'native', [])];
  for (const target of targets) {
    assert.deepEqual(ids(availableChatSkills([prompt, plugin, ...unavailable], target)), ['authored']);
  }
});

test('source-only plugins are offered only to assigned CLI/bridge agents', () => {
  for (const target of [agent('claude', 'cli'), agent('codex', 'bridge'), agent('codex')]) {
    assert.deepEqual(ids(availableChatSkills([prompt, plugin, other], target)), ['authored', 'plugin']);
  }
  for (const target of [agent('codex', 'native'), agent('ollama', 'cli'), agent('claude', 'cli', [])]) {
    assert.deepEqual(ids(availableChatSkills([prompt, plugin], target)), ['authored']);
  }
});

test('no target means no skills, and a blank content counts as source-only', () => {
  assert.deepEqual(availableChatSkills([prompt, plugin], null), []);
  const blank = { ...plugin, id: 'blank', content: '  \n' };
  assert.deepEqual(ids(availableChatSkills([blank], agent('claude', 'cli', ['blank']))), ['blank']);
  assert.deepEqual(availableChatSkills([blank], { kind: 'brand', brand: 'claude' }), []);
});

test('chosen skills the target cannot use are split out', () => {
  const eligible = availableChatSkills([prompt, plugin], { kind: 'brand', brand: 'ollama' });
  const { kept, removed } = splitChosenSkills(eligible, [plugin, prompt]);
  assert.deepEqual(ids(kept), ['authored']);
  assert.deepEqual(ids(removed), ['plugin']);
  assert.equal(chatSkillRemovalNotice(['a', 'b']), `"a" skill'i bu hedefte kullanılamıyor, kaldırıldı. "b" skill'i bu hedefte kullanılamıyor, kaldırıldı.`);
});

test("a stored chat whose agent is gone drops its chosen skills; an unloaded or failed agent list keeps today's behaviour", () => {
  // Agent list loaded, the chat's agent not in it: skills are checked against no target and dropped.
  assert.equal(chatSkillCheck({ agentsReady: true, agentsFailed: false, agentId: 'gone', target: null }), 'agent-missing');
  const eligible = availableChatSkills([prompt, plugin], null);
  assert.deepEqual(eligible, []);
  const prepared = prepareChatPrompt(eligible, ['authored'], '/plan do it', { catalogLoaded: true, knownSkills: [prompt] });
  assert.deepEqual(prepared.skillIds, []);
  assert.deepEqual(prepared.missingIds, ['authored']);
  assert.equal(prepared.text, 'do it');
  assert.deepEqual(ids(splitChosenSkills(eligible, [prompt]).removed), ['authored']);
  assert.equal(chatSkillAgentMissingNotice(['plan', 'review']), `Bu sohbetin ajanı bulunamadı; "plan", "review" skill'i kaldırıldı.`);
  // Still loading, or the list failed: the target is unknown and the skills go out unchecked, as before.
  assert.equal(chatSkillCheck({ agentsReady: false, agentsFailed: false, agentId: 'gone', target: null }), 'pending');
  assert.equal(chatSkillCheck({ agentsReady: true, agentsFailed: true, agentId: 'gone', target: null }), 'pending');
  assert.deepEqual(prepareChatPrompt([], ['authored'], 'do it', { catalogLoaded: false }).skillIds, ['authored']);
  // A known target is checked once the list is in; a brand chat has no agent to miss.
  assert.equal(chatSkillCheck({ agentsReady: true, agentsFailed: false, agentId: 'a1', target: agent('claude') }), 'ready');
  assert.equal(chatSkillCheck({ agentsReady: false, agentsFailed: false, agentId: null, target: { kind: 'brand', brand: 'claude' } }), 'pending');
  assert.equal(chatSkillCheck({ agentsReady: true, agentsFailed: false, agentId: null, target: null }), 'pending');
});
