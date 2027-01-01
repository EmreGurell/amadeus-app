import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';
import { initiate } from './noise.ts';

const hex = (text: string) => new Uint8Array(Buffer.from(text, 'hex'));
const text = (bytes: Uint8Array) => Buffer.from(bytes).toString('hex');
const vector = JSON.parse(readFileSync(fileURLToPath(new URL('./noise-vector.json', import.meta.url).href), 'utf8')) as {
  init_prologue: string; init_psks: string[]; init_ephemeral: string; handshake_hash: string;
  messages: { payload: string; ciphertext: string }[];
};
const begin = () => initiate({ psk: hex(vector.init_psks[0]!), prologue: hex(vector.init_prologue), ephemeral: hex(vector.init_ephemeral) },
  hex(vector.messages[0]!.payload));

test('matches the published vector byte for byte, both ways', () => {
  const hand = begin();
  assert.equal(text(hand.message), vector.messages[0]!.ciphertext);
  const { payload, session } = hand.finish(hex(vector.messages[1]!.ciphertext));
  assert.equal(text(payload), vector.messages[1]!.payload);
  assert.equal(text(session.handshakeHash), vector.handshake_hash);
  vector.messages.slice(2).forEach((message, index) => {
    if (index % 2 === 0) assert.equal(text(session.send.encrypt(hex(message.payload))), message.ciphertext);
    else assert.equal(text(session.receive.decrypt(hex(message.ciphertext))), message.payload);
  });
});

test('refuses an answer from someone without the key, and a low-order one', () => {
  const changed = hex(vector.messages[1]!.ciphertext);
  changed[40]! ^= 1;
  assert.throws(() => begin().finish(changed));
  const zero = hex(vector.messages[1]!.ciphertext);
  zero.fill(0, 0, 32);
  assert.throws(() => begin().finish(zero));
});
