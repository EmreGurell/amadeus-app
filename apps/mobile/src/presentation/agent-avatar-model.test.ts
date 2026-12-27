import assert from 'node:assert/strict';
import test from 'node:test';
import type { Agent } from '../domain/entities.ts';
import { agentAvatarUrl, avatarFor, chatRowAvatar } from './agent-avatar-model.ts';

const config = { baseUrl: 'https://amadeus.example.com', deviceToken: 'amd_device_secret' };
const agents: Agent[] = [
  { id: 'coder', name: 'Coder', brand: 'claude', task: 'code', avatarRev: '0123456789abcdef' },
  { id: 'qa', name: 'QA', brand: 'codex', task: 'review', avatarRev: null },
  // A registered agent whose id looks like a brand participant keeps its own identity.
  { id: 'brand:codex', name: 'Kayıtlı Codex', brand: 'codex', task: 'code' },
];

test('a registered agent with a rendered avatar gets the rev-pinned PNG with the device bearer header', () => {
  const avatar = avatarFor({ agents, config, agentId: 'coder' });
  assert.deepEqual(avatar, {
    kind: 'image', name: 'Coder', rev: '0123456789abcdef',
    uri: 'https://amadeus.example.com/agents/coder/avatar?rev=0123456789abcdef',
    headers: { Authorization: 'Bearer amd_device_secret' },
  });
});

test('a registered agent without an avatar gets its initial, even when its id is a brand id', () => {
  assert.deepEqual(avatarFor({ agents, config, agentId: 'qa' }), { kind: 'initial', name: 'QA' });
  assert.deepEqual(avatarFor({ agents, config, agentId: 'brand:codex' }), { kind: 'initial', name: 'Kayıtlı Codex' });
});

test('unregistered brand participants get the provider logo', () => {
  assert.deepEqual(avatarFor({ agents, config, agentId: 'brand:claude' }), { kind: 'logo', name: 'Claude', brand: 'claude' });
  assert.deepEqual(avatarFor({ agents: [], config, agentId: 'brand:codex' }), { kind: 'logo', name: 'Codex', brand: 'codex' });
});

test('any other unknown id falls back to its initial, named by the id like nameOf', () => {
  assert.deepEqual(avatarFor({ agents, config, agentId: 'ghost' }), { kind: 'initial', name: 'ghost' });
  assert.deepEqual(avatarFor({ agents, config, agentId: 'toString' }), { kind: 'initial', name: 'toString' });
  assert.deepEqual(avatarFor({ agents, config, agentId: 'brand:ollama' }), { kind: 'initial', name: 'brand:ollama' });
});

test('the avatar URL escapes the id and the rev', () => {
  assert.equal(agentAvatarUrl('http://h', 'a/b c', 'r&1'), 'http://h/agents/a%2Fb%20c/avatar?rev=r%261');
});

test('chat rows use only a rendered avatar and keep the provider logo otherwise', () => {
  const avatarOf = (agentId: string) => avatarFor({ agents, config, agentId });
  assert.equal(chatRowAvatar('coder', avatarOf)?.kind, 'image');
  assert.equal(chatRowAvatar('qa', avatarOf), null);
  assert.equal(chatRowAvatar('brand:claude', avatarOf), null);
  assert.equal(chatRowAvatar(null, avatarOf), null);
  assert.equal(chatRowAvatar('coder', undefined), null);
});

// H6.3b: a project search's worker (explore-<10 hex>) has no agent record: "Arama" with a neutral icon.
test('an unregistered explore- id is the search worker; a registered one keeps its own identity', () => {
  assert.deepEqual(avatarFor({ agents, config, agentId: 'explore-0123456789' }), { kind: 'search', name: 'Arama' });
  assert.deepEqual(avatarFor({ agents: [{ id: 'explore-0123456789', name: 'Gezgin', brand: 'claude', task: 'x' }], config,
    agentId: 'explore-0123456789' }), { kind: 'initial', name: 'Gezgin' });
  assert.deepEqual(avatarFor({ agents, config, agentId: 'explore-nope' }), { kind: 'initial', name: 'explore-nope' });
  // Not a chat row's logo.
  assert.equal(chatRowAvatar('explore-0123456789', (agentId) => avatarFor({ agents, config, agentId })), null);
});
