import assert from 'node:assert/strict';
import test from 'node:test';
import type { AttachmentTarget, ChatSessionRecord } from '../domain/entities.ts';
import type { AttachmentsRepository } from '../domain/repositories.ts';
import { createAttachmentDrafts } from './attachment-drafts.ts';
import { attachmentTargetFor } from './attachment-target.ts';

const record = (patch: Partial<ChatSessionRecord>) => ({ agentId: null, brand: 'claude', model: null, accountId: null, ...patch }) as ChatSessionRecord;

test('a stored chat is asked by its agent, or by brand with model and account', () => {
  assert.deepEqual(attachmentTargetFor(record({ agentId: 'a1' }), null), { agentId: 'a1' });
  assert.deepEqual(attachmentTargetFor(record({ model: 'm1', accountId: 'c1' }), null), { brand: 'claude', model: 'm1', accountId: 'c1' });
  assert.deepEqual(attachmentTargetFor(record({}), null), { brand: 'claude' });
});

test('a new chat is asked by its current pick', () => {
  assert.deepEqual(attachmentTargetFor(null, { kind: 'agent', agent: { id: 'a2', name: 'A', brand: 'codex', task: '' } }), { agentId: 'a2' });
  assert.deepEqual(attachmentTargetFor(null, { kind: 'brand', brand: 'codex', model: 'mini', accountId: 'c2' }), { brand: 'codex', model: 'mini', accountId: 'c2' });
  assert.deepEqual(attachmentTargetFor(null, null), {});
});

test('an agent pick carries its own model, so a changed model is another answer (H3.6b)', () => {
  const agent = { id: 'a3', name: 'A', brand: 'openrouter', task: '', model: 'vendor/goren' };
  assert.deepEqual(attachmentTargetFor(null, { kind: 'agent', agent }), { agentId: 'a3', agentModel: 'vendor/goren' });
  assert.notEqual(JSON.stringify(attachmentTargetFor(null, { kind: 'agent', agent: { ...agent, model: 'vendor/m' } })),
    JSON.stringify(attachmentTargetFor(null, { kind: 'agent', agent })));
});

test('a stored chat of a listed agent keys its answer by the agent\'s current model; a changed model asks again (H3.6b)', async () => {
  const agent = { id: 'a1', name: 'A', brand: 'openrouter', task: '', model: 'vendor/goren' };
  const stored = record({ agentId: 'a1', brand: 'openrouter' });
  assert.deepEqual(attachmentTargetFor(stored, null, [agent]), { agentId: 'a1', agentModel: 'vendor/goren' });
  // An agent the list does not have (yet) is asked by its id alone, as before.
  assert.deepEqual(attachmentTargetFor(stored, null, []), { agentId: 'a1' });
  assert.deepEqual(attachmentTargetFor(stored, null, [{ ...agent, id: 'a9' }]), { agentId: 'a1' });

  const asked: AttachmentTarget[] = [];
  const repository: AttachmentsRepository = {
    async capabilities(_config, target) { asked.push(target); return { image: true, pdf: false, text: true, reason: null }; },
    async upload(_config, picked) { return { id: 'id-1', name: picked.name, kind: 'image', mime: picked.mimeType, size: 1 }; },
    async discard() {},
  };
  const drafts = createAttachmentDrafts({ repository, getConfig: () => ({ baseUrl: 'https://example.test', deviceToken: 't', sessionId: 's' }) });
  await drafts.add([{ uri: 'file:///a.png', name: 'a.png', mimeType: 'image/png', size: 1 }], attachmentTargetFor(stored, null, [agent]));
  await drafts.revalidate(attachmentTargetFor(stored, null, [agent]));
  assert.equal(asked.length, 1);
  await drafts.revalidate(attachmentTargetFor(stored, null, [{ ...agent, model: 'vendor/m' }]));
  assert.equal(asked.length, 2);
  assert.equal(asked[1]?.agentModel, 'vendor/m');
});
