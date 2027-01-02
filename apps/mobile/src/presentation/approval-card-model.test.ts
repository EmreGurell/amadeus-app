import assert from 'node:assert/strict';
import test from 'node:test';
import type { TranscriptItem } from '@amadeus/chat-core';
import { approvalCardModel } from './approval-card-model.ts';

const card = (extra: Partial<TranscriptItem>): TranscriptItem => ({ id: 'i', kind: 'approval', approvalId: 'ap1', ...extra });

test('a command approval shows the command as its target and the full input in the details', () => {
  const model = approvalCardModel(card({ risk: 'exec', tool: 'bash', input: { command: 'ls -la', description: 'listele' }, summary: 'Komut' }))!;
  assert.equal(model.title, 'Komut çalıştırmak için izin gerekiyor');
  assert.equal(model.target, 'ls -la');
  assert.equal(model.description, 'Komut');
  assert.match(model.details!, /"command": "ls -la"/);
  assert.equal(model.decisionText, null);
});
test('titles follow the risk; unknown risk is the generic title', () => {
  assert.equal(approvalCardModel(card({ risk: 'write', tool: 'edit' }))!.title, 'Dosya yazmak için izin gerekiyor');
  assert.equal(approvalCardModel(card({ tool: 'x' }))!.title, 'İzin gerekiyor');
});
test('a folder access approval names the folder and the access level', () => {
  const read = approvalCardModel(card({ tool: 'fs_access', signatures: ['fsroot:r:/work/a'] }))!;
  assert.equal(read.title, 'Klasör erişimi');
  assert.equal(read.target, '/work/a');
  assert.equal(read.description, 'okuma erişimi');
  const write = approvalCardModel(card({ tool: 'fs_access', signatures: ['fsroot:rw:/work/b'] }))!;
  assert.equal(write.description, 'okuma ve yazma erişimi');
  // Without a readable signature it falls back to the summary rather than showing nothing.
  assert.equal(approvalCardModel(card({ tool: 'fs_access', summary: '/tmp' }))!.target, '/tmp');
});
test('multi-line strings in the input read as lines, escaped quotes stay intact', () => {
  const model = approvalCardModel(card({ tool: 'write', input: { content: 'a\nb "c"' } }))!;
  assert.match(model.details!, /"content": "a\nb \\"c\\""/);
});
test('array input shows its first path with the kind', () => {
  assert.equal(approvalCardModel(card({ tool: 'patch', input: [{ path: 'a.ts', kind: 'update' }] }))!.target, 'a.ts · update');
});
test('decisions read as on the desktop; only allowing ones count as accepted', () => {
  const read = (decision: TranscriptItem['decision']) => approvalCardModel(card({ decision }))!;
  assert.equal(read('once').decisionText, 'izin verildi · bu seferlik');
  assert.equal(read('once').accepted, true);
  assert.equal(read('auto').decisionText, 'otomatik onaylandı');
  assert.equal(read('auto').accepted, true);
  assert.equal(read('deny').decisionText, 'reddedildi');
  assert.equal(read('deny').accepted, false);
  assert.equal(read('canceled').decisionText, 'iptal edildi');
  assert.equal(read('canceled').accepted, false);
});
test('a chain lists its parts and why it can only be approved once; the description does not repeat them', () => {
  const model = approvalCardModel(card({
    risk: 'exec', tool: 'Bash', input: { command: 'ls && rm -rf x' }, onceOnly: true,
    summary: 'ls && rm -rf x — ls: izinli · rm -rf x: yalnız bu sefer (silme komutu kalıcı izin almaz) · Her zaman sunulmuyor: rm -rf x: silme komutu kalıcı izin almaz',
    parts: [{ command: 'ls', status: 'allowed' }, { command: 'rm -rf x', status: 'once_only', reason: 'silme komutu kalıcı izin almaz' }],
    alwaysUnavailableReason: 'rm -rf x: silme komutu ‮kalıcı izin almaz',
  }))!;
  assert.deepEqual(model.parts, [
    { command: 'ls', status: 'allowed', label: 'İzinli', reason: null },
    { command: 'rm -rf x', status: 'once_only', label: 'Yalnız bu sefer', reason: 'silme komutu kalıcı izin almaz' },
  ]);
  assert.equal(model.alwaysUnavailableReason, 'rm -rf x: silme komutu ⟨U+202E⟩kalıcı izin almaz');
  // The reason differs from the summary's here, so the summary stays whole.
  assert.match(model.description!, /Her zaman sunulmuyor/);
  const exact = approvalCardModel(card({ tool: 'Bash', input: { command: 'ls && npm test' },
    summary: '[korumalı yol x: neden] ls && npm test — ls: izinli · npm test: onay gerekiyor',
    parts: [{ command: 'ls', status: 'allowed' }, { command: 'npm test', status: 'needs_approval' }] }))!;
  assert.equal(exact.description, '[korumalı yol x: neden] ls && npm test');
  assert.equal(exact.alwaysUnavailableReason, null);
});
test('a request without parts has an empty list and keeps its summary', () => {
  const model = approvalCardModel(card({ tool: 'Bash', input: { command: 'ls' }, summary: 'ls — ls: izinli' }))!;
  assert.deepEqual(model.parts, []);
  assert.equal(model.alwaysUnavailableReason, null);
  assert.equal(model.description, 'ls — ls: izinli');
});
test('only a once-only request carries the note; cards without an approval id are not cards', () => {
  assert.equal(approvalCardModel(card({ onceOnly: true }))!.onceOnlyNote, true);
  assert.equal(approvalCardModel(card({ onceOnly: false }))!.onceOnlyNote, false);
  assert.equal(approvalCardModel({ id: 'x', kind: 'approval' }), null);
  assert.equal(approvalCardModel({ id: 'x', kind: 'text', approvalId: 'a' }), null);
});

test('a lasting yes is offered only where the gateway allows one, and says what it covers', () => {
  const card = (extra: object) => approvalCardModel({ id: 'a', kind: 'approval', approvalId: 'ap', tool: 'Bash', input: { command: 'npm test' }, signatures: ['Bash:npm test'], ...extra } as never)!;
  assert.deepEqual(card({ onceOnly: false }).always, { note: 'Her zaman izin ver şunu kapsar: Bash:npm test' });
  assert.equal(card({ onceOnly: true }).always, null);
  assert.equal(card({}).always, null);
  assert.equal(card({ onceOnly: false, tool: 'ext_0123456789abcdef01234567_gmail_send_new' }).always, null);
});
