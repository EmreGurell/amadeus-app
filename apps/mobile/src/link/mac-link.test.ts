import assert from 'node:assert/strict';
import { randomBytes } from 'node:crypto';
import { test } from 'node:test';
import { fromBase64Url, macLinkFromAnswer, parseMacInvite, toBase64 } from './mac-link.ts';

const key = randomBytes(32).toString('base64url');
const good = { v: '1', s: 'https://server.example/', h: 'ab12cd34ab12cd34', i: 'k1', k: key, n: 'Mac' };

test('reads a pairing link, and refuses anything else', () => {
  assert.deepEqual(parseMacInvite(good), { serverUrl: 'https://server.example', hostId: good.h, keyId: 'k1', key, name: 'Mac' });
  for (const wrong of [{ v: '2' }, { h: '../x' }, { i: 'a/b' }, { k: key.slice(1) }, { s: '' }, { h: ['a', 'b'] }]) {
    assert.equal(parseMacInvite({ ...good, ...wrong }), null);
  }
});

test('keeps only a complete answer from the computer', () => {
  const from = { serverUrl: 'https://server.example', hostId: good.h };
  const answer = { key_id: 'k2', key, token: 'amd_x', device_id: 'd1', name: 'Mac' };
  assert.equal(macLinkFromAnswer(from, answer)?.keyId, 'k2');
  for (const missing of ['key_id', 'key', 'token', 'device_id']) assert.equal(macLinkFromAnswer(from, { ...answer, [missing]: undefined }), null);
  assert.equal(macLinkFromAnswer(from, null), null);
});

test('base64 both ways, every length', () => {
  for (let length = 0; length < 40; length += 1) {
    const bytes = randomBytes(length);
    assert.deepEqual(Buffer.from(fromBase64Url(bytes.toString('base64url'))), bytes);
    assert.equal(toBase64(new Uint8Array(bytes)), bytes.toString('base64'));
  }
});
