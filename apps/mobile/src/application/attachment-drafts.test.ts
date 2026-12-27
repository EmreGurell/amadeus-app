import assert from 'node:assert/strict';
import test from 'node:test';
import type { AttachmentMetadata } from '@amadeus/chat-core';
import type { AttachmentCapabilities, PickedFile } from '../domain/entities.ts';
import type { AttachmentsRepository } from '../domain/repositories.ts';
import { createAttachmentDrafts } from './attachment-drafts.ts';

const config = { baseUrl: 'https://example.test', deviceToken: 't', sessionId: 's' };
const file = (name: string, patch: Partial<PickedFile> = {}): PickedFile => ({ uri: `file:///${name}`, name, mimeType: 'text/plain', size: 5, ...patch });
const all: AttachmentCapabilities = { image: true, pdf: true, text: true, reason: null };

function setup(options: { caps?: AttachmentCapabilities; uploadFails?: Set<string>; gate?: Promise<void> } = {}) {
  const discarded: string[][] = [];
  let capabilityCalls = 0;
  let next = 0;
  const repository: AttachmentsRepository = {
    async capabilities() { capabilityCalls += 1; return options.caps ?? all; },
    async upload(_config, picked) {
      await options.gate;
      if (options.uploadFails?.has(picked.name)) throw new Error('413 çok büyük');
      return { id: `id-${++next}`, name: picked.name, kind: 'text', mime: picked.mimeType, size: picked.size ?? 0 } as AttachmentMetadata;
    },
    async discard(_config, ids) { discarded.push(ids); },
  };
  const drafts = createAttachmentDrafts({ repository, getConfig: () => config });
  return { drafts, discarded, capabilityCalls: () => capabilityCalls };
}

test('picked files are uploaded and become ready, in order', async () => {
  const { drafts } = setup();
  await drafts.add([file('a.txt'), file('b.txt')], { agentId: 'a1' });
  assert.deepEqual(drafts.getItems().map((item) => [item.name, item.status, item.meta?.id]), [['a.txt', 'ready', 'id-1'], ['b.txt', 'ready', 'id-2']]);
});

test('a file the target cannot take stays as an error and is not uploaded; capabilities are asked once per target', async () => {
  const { drafts, capabilityCalls } = setup({ caps: { ...all, pdf: false, reason: 'PDF yok' } });
  await drafts.add([file('a.pdf', { mimeType: 'application/pdf' }), file('b.txt')], { agentId: 'a1' });
  await drafts.add([file('c.txt')], { agentId: 'a1' });
  assert.deepEqual(drafts.getItems().map((item) => [item.name, item.status, item.error]), [['a.pdf', 'error', 'PDF yok'], ['b.txt', 'ready', undefined], ['c.txt', 'ready', undefined]]);
  assert.equal(capabilityCalls(), 1);
});

test('an upload failure is shown on its item and the others still go through', async () => {
  const { drafts } = setup({ uploadFails: new Set(['big.txt']) });
  await drafts.add([file('big.txt'), file('ok.txt')], { agentId: 'a1' });
  assert.deepEqual(drafts.getItems().map((item) => [item.status, item.error]), [['error', '413 çok büyük'], ['ready', undefined]]);
});

test('removing a ready file deletes it; removing an error item releases nothing', async () => {
  const { drafts, discarded } = setup({ uploadFails: new Set(['bad.txt']) });
  await drafts.add([file('a.txt'), file('bad.txt')], { agentId: 'a1' });
  const [ready, bad] = drafts.getItems();
  drafts.remove(bad!.key);
  drafts.remove(ready!.key);
  assert.deepEqual(discarded, [['id-1']]);
  assert.deepEqual(drafts.getItems(), []);
});

test('a file removed while it uploads is discarded as soon as it lands', async () => {
  let open!: () => void;
  const gate = new Promise<void>((resolve) => { open = resolve; });
  const { drafts, discarded } = setup({ gate });
  const adding = drafts.add([file('a.txt')], { agentId: 'a1' });
  await new Promise((resolve) => setTimeout(resolve, 5));
  drafts.remove(drafts.getItems()[0]!.key);
  open();
  await adding;
  assert.deepEqual(discarded, [['id-1']]);
  assert.deepEqual(drafts.getItems(), []);
});

test('take hands over the ready files and leaves uploads and errors alone', async () => {
  const { drafts, discarded } = setup({ uploadFails: new Set(['bad.txt']) });
  await drafts.add([file('a.txt'), file('bad.txt')], { agentId: 'a1' });
  assert.deepEqual(drafts.take().map((meta) => meta.id), ['id-1']);
  assert.deepEqual(drafts.getItems().map((item) => item.name), []);
  assert.deepEqual(discarded, []);
});

test('the per-message count includes files already on the message', async () => {
  const { drafts } = setup();
  await drafts.add(Array.from({ length: 10 }, (_, index) => file(`f${index}.txt`)), { agentId: 'a1' });
  await drafts.add([file('extra.txt')], { agentId: 'a1' });
  const last = drafts.getItems().at(-1);
  assert.equal(last?.status, 'error');
  assert.match(last?.error ?? '', /en çok 10/);
});

test('uploads run a few at a time, not all at once', async () => {
  let running = 0;
  let peak = 0;
  const repository: AttachmentsRepository = {
    async capabilities() { return all; },
    async upload(_config, picked) {
      running += 1; peak = Math.max(peak, running);
      await new Promise((resolve) => setTimeout(resolve, 5));
      running -= 1;
      return { id: picked.name, name: picked.name, kind: 'text', mime: 'text/plain', size: 1 };
    },
    async discard() {},
  };
  const drafts = createAttachmentDrafts({ repository, getConfig: () => config });
  await drafts.add(Array.from({ length: 10 }, (_, index) => file(`f${index}.txt`)), { agentId: 'a1' });
  assert.equal(drafts.getItems().every((item) => item.status === 'ready'), true);
  assert.ok(peak <= 3, `peak ${peak}`);
});

test('revalidate marks uploaded files the new target cannot take', async () => {
  let caps = all;
  const repository: AttachmentsRepository = {
    async capabilities() { return caps; },
    async upload(_config, picked) { return { id: picked.name, name: picked.name, kind: picked.mimeType === 'application/pdf' ? 'pdf' : 'text', mime: picked.mimeType, size: 1 }; },
    async discard() {},
  };
  const drafts = createAttachmentDrafts({ repository, getConfig: () => config });
  await drafts.add([file('a.pdf', { mimeType: 'application/pdf' }), file('b.txt')], { brand: 'claude' });
  caps = { ...all, pdf: false, reason: 'Codex PDF okuyamaz' };
  await drafts.revalidate({ brand: 'codex' });
  assert.deepEqual(drafts.getItems().map((item) => [item.name, item.status, item.error]), [['a.pdf', 'error', 'Codex PDF okuyamaz'], ['b.txt', 'ready', undefined]]);
});

test('a file that finishes uploading after the target changed is checked against the new target', async () => {
  let open!: () => void;
  const gate = new Promise<void>((resolve) => { open = resolve; });
  let caps = all;
  const repository: AttachmentsRepository = {
    async capabilities() { return caps; },
    async upload(_config, picked) { await gate; return { id: 'id-1', name: picked.name, kind: 'pdf', mime: 'application/pdf', size: 1 }; },
    async discard() {},
  };
  const drafts = createAttachmentDrafts({ repository, getConfig: () => config });
  const adding = drafts.add([file('a.pdf', { mimeType: 'application/pdf' })], { brand: 'claude' });
  await new Promise((resolve) => setTimeout(resolve, 5));
  caps = { ...all, pdf: false, reason: 'Codex PDF okuyamaz' };
  await drafts.revalidate({ brand: 'codex' });
  open();
  await adding;
  assert.deepEqual(drafts.getItems().map((item) => [item.status, item.error]), [['error', 'Codex PDF okuyamaz']]);
});

test('dispose deletes every file never sent, including one still uploading', async () => {
  let open!: () => void;
  const gate = new Promise<void>((resolve) => { open = resolve; });
  const { drafts, discarded } = setup({ gate: undefined });
  await drafts.add([file('a.txt')], { agentId: 'a1' });
  const slow = setup({ gate });
  const adding = slow.drafts.add([file('b.txt')], { agentId: 'a1' });
  await new Promise((resolve) => setTimeout(resolve, 5));
  drafts.dispose();
  slow.drafts.dispose();
  open();
  await adding;
  assert.deepEqual(discarded, [['id-1']]);
  assert.deepEqual(slow.discarded, [['id-1']]);
  assert.deepEqual([drafts.getItems(), slow.drafts.getItems()], [[], []]);
});

test('a file marked as an error by one target is ready again when a suitable target returns', async () => {
  let caps = all;
  const repository: AttachmentsRepository = {
    async capabilities() { return caps; },
    async upload(_config, picked) { return { id: 'id-1', name: picked.name, kind: 'pdf', mime: 'application/pdf', size: 1 }; },
    async discard() {},
  };
  const drafts = createAttachmentDrafts({ repository, getConfig: () => config });
  await drafts.add([file('a.pdf', { mimeType: 'application/pdf' })], { brand: 'claude' });
  caps = { ...all, pdf: false, reason: 'Codex PDF okuyamaz' };
  await drafts.revalidate({ brand: 'codex' });
  assert.equal(drafts.getItems()[0]?.status, 'error');
  caps = all;
  await drafts.revalidate({ brand: 'claude' });
  assert.deepEqual(drafts.getItems().map((item) => [item.status, item.error]), [['ready', undefined]]);
});

test('coming back to a target re-applies the per-message limit to the files already uploaded', async () => {
  let caps = all;
  let next = 0;
  const repository: AttachmentsRepository = {
    async capabilities() { return caps; },
    async upload(_config, picked) { return { id: `id-${++next}`, name: picked.name, kind: picked.mimeType === 'application/pdf' ? 'pdf' : 'text', mime: picked.mimeType, size: 1 }; },
    async discard() {},
  };
  const drafts = createAttachmentDrafts({ repository, getConfig: () => config });
  await drafts.add([file('a.pdf', { mimeType: 'application/pdf' })], { brand: 'claude' });
  caps = { ...all, pdf: false, reason: 'Codex PDF okuyamaz' };
  await drafts.revalidate({ brand: 'codex' });
  await drafts.add(Array.from({ length: 10 }, (_, index) => file(`t${index}.txt`)), { brand: 'codex' });
  caps = all;
  await drafts.revalidate({ brand: 'claude' });
  const statuses = drafts.getItems().map((item) => item.status);
  assert.equal(statuses.filter((status) => status === 'ready').length, 10);
  assert.equal(drafts.getItems().at(-1)?.status, 'error');
  assert.match(drafts.getItems().at(-1)?.error ?? '', /en çok 10/);
});

for (const staleFailure of [false, true]) {
  test(`a pending Codex capability ${staleFailure ? 'failure' : 'answer'} cannot reject a PDF after switching to Claude`, async () => {
    let answer!: (caps: AttachmentCapabilities) => void;
    let fail!: (error: Error) => void;
    const pending = new Promise<AttachmentCapabilities>((resolve, reject) => { answer = resolve; fail = reject; });
    const uploaded: string[] = [];
    const asked: string[] = [];
    const repository: AttachmentsRepository = {
      capabilities(_config, target) {
        asked.push(target.brand!);
        return target.brand === 'codex' ? pending : Promise.resolve(all);
      },
      async upload(_config, picked) {
        uploaded.push(picked.name);
        return { id: 'pdf-1', name: picked.name, kind: 'pdf', mime: picked.mimeType, size: 1 };
      },
      async discard() {},
    };
    const drafts = createAttachmentDrafts({ repository, getConfig: () => config });
    const adding = drafts.add([file('a.pdf', { mimeType: 'application/pdf' })], { brand: 'codex' });
    await drafts.revalidate({ brand: 'claude' });
    if (staleFailure) fail(new Error('old lookup failed'));
    else answer({ ...all, pdf: false, reason: 'Codex PDF okuyamaz' });
    await adding;
    assert.deepEqual(asked, ['codex', 'claude']);
    assert.deepEqual(uploaded, ['a.pdf']);
    assert.deepEqual(drafts.getItems().map((item) => [item.status, item.error]), [['ready', undefined]]);
    assert.deepEqual(drafts.take().map((meta) => meta.id), ['pdf-1']);
  });
}

test('successive file selections share the draft upload concurrency limit', async () => {
  let open!: () => void;
  const gate = new Promise<void>((resolve) => { open = resolve; });
  let running = 0;
  let peak = 0;
  let uploaded = 0;
  const repository: AttachmentsRepository = {
    async capabilities() { return all; },
    async upload(_config, picked) {
      running += 1;
      peak = Math.max(peak, running);
      await gate;
      running -= 1;
      uploaded += 1;
      return { id: picked.name, name: picked.name, kind: 'text', mime: picked.mimeType, size: 1 };
    },
    async discard() {},
  };
  const drafts = createAttachmentDrafts({ repository, getConfig: () => config });
  const target = { brand: 'claude' };
  const batches = Array.from({ length: 3 }, (_, batch) => drafts.add(
    Array.from({ length: 3 }, (_, index) => file(`${batch}-${index}.txt`)), target,
  ));
  await new Promise<void>((resolve) => setImmediate(resolve));
  assert.equal(running, 3);
  open();
  await Promise.all(batches);
  assert.equal(peak, 3);
  assert.equal(uploaded, 9);
  assert.equal(drafts.getItems().filter((item) => item.status === 'ready').length, 9);
});
