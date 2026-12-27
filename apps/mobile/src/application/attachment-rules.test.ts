import assert from 'node:assert/strict';
import test from 'node:test';
import type { AttachmentCapabilities, PickedFile } from '../domain/entities.ts';
import { attachmentProblem, guessKind, MAX_ATTACHMENT_BYTES } from './attachment-rules.ts';

const file = (patch: Partial<PickedFile> = {}): PickedFile => ({ uri: 'file:///a', name: 'a.txt', mimeType: 'text/plain', size: 10, ...patch });
const caps = (patch: Partial<AttachmentCapabilities> = {}): AttachmentCapabilities => ({ image: true, pdf: true, text: true, reason: null, ...patch });

test('guessKind follows the mime type, with .pdf as a fallback and text for the rest', () => {
  assert.equal(guessKind({ mimeType: 'IMAGE/PNG', name: 'x' }), 'image');
  assert.equal(guessKind({ mimeType: 'application/pdf', name: 'x' }), 'pdf');
  assert.equal(guessKind({ mimeType: 'application/octet-stream', name: 'Rapor.PDF' }), 'pdf');
  assert.equal(guessKind({ mimeType: 'application/json', name: 'x.json' }), 'text');
});

test('attachmentProblem rejects by count, size and unsupported kind, and passes the rest', () => {
  assert.equal(attachmentProblem(file(), caps(), 0), null);
  assert.match(attachmentProblem(file(), caps(), 10) ?? '', /en çok 10/);
  assert.match(attachmentProblem(file({ size: MAX_ATTACHMENT_BYTES + 1 }), caps(), 0) ?? '', /20 MB/);
  assert.equal(attachmentProblem(file({ size: null }), caps(), 0), null);
  assert.match(attachmentProblem(file({ mimeType: 'application/pdf', name: 'a.pdf' }), caps({ pdf: false }), 0) ?? '', /PDF/);
  assert.equal(attachmentProblem(file({ mimeType: 'application/pdf', name: 'a.pdf' }), caps({ pdf: false, reason: 'Codex PDF okuyamaz' }), 0), 'Codex PDF okuyamaz');
});

// H3.6a: a native agent's chat (an OpenAI compatible provider) takes text only; its image and PDF come back with the
// gateway's reason, its text file goes through.
test('attachmentProblem follows a text-only target kind by kind', () => {
  const native = caps({ image: false, pdf: false, reason: 'Bu ajanın sohbetinde görsel ve PDF ekleri henüz desteklenmiyor' });
  assert.equal(attachmentProblem(file(), native, 0), null);
  assert.equal(attachmentProblem(file({ mimeType: 'image/png', name: 'a.png' }), native, 0), native.reason);
  assert.equal(attachmentProblem(file({ mimeType: 'application/pdf', name: 'a.pdf' }), native, 0), native.reason);
});
