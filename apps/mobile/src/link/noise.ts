import { chacha20poly1305 } from '@noble/ciphers/chacha.js';
import { x25519 } from '@noble/curves/ed25519.js';
import { hmac } from '@noble/hashes/hmac.js';
import { sha256 } from '@noble/hashes/sha2.js';
import { concatBytes, utf8ToBytes } from '@noble/hashes/utils.js';

// The phone's side of the encrypted channel to the owner's computer: Noise NNpsk0 as published, on the audited noble
// libraries. The computer's side is apps/dashboard/backend/src/phone-link/noise.ts on Node's own crypto; the note there
// says what it protects. Both are tested against the same published vector.
const PROTOCOL = 'Noise_NNpsk0_25519_ChaChaPoly_SHA256';
const KEY_BYTES = 32;
const TAG_BYTES = 16;
const EMPTY = new Uint8Array(0);

function hkdf(key: Uint8Array, input: Uint8Array, outputs: 2 | 3): Uint8Array[] {
  const temp = hmac(sha256, key, input);
  const out: Uint8Array[] = [];
  let previous: Uint8Array = EMPTY;
  for (let i = 1; i <= outputs; i += 1) {
    previous = hmac(sha256, temp, concatBytes(previous, Uint8Array.of(i)));
    out.push(previous);
  }
  return out;
}

// One direction's key and message counter. A counter is never used twice.
export class CipherState {
  private counter = 0;
  private readonly key: Uint8Array;
  constructor(key: Uint8Array) { this.key = key; }

  private nonce(): Uint8Array {
    if (!Number.isSafeInteger(this.counter + 1)) throw new Error('nonce spent');
    const nonce = new Uint8Array(12);
    const view = new DataView(nonce.buffer);
    view.setUint32(4, this.counter >>> 0, true);
    view.setUint32(8, Math.floor(this.counter / 2 ** 32), true);
    this.counter += 1;
    return nonce;
  }

  encrypt(plaintext: Uint8Array, ad: Uint8Array = EMPTY): Uint8Array {
    return chacha20poly1305(this.key, this.nonce(), ad).encrypt(plaintext);
  }

  // Throws when the message is not exactly the next one the other side sent.
  decrypt(message: Uint8Array, ad: Uint8Array = EMPTY): Uint8Array {
    return chacha20poly1305(this.key, this.nonce(), ad).decrypt(message);
  }
}

export interface NoiseSession { send: CipherState; receive: CipherState; handshakeHash: Uint8Array }

// `ephemeral` must be 32 fresh random bytes for every call.
export function initiate(input: { psk: Uint8Array; prologue: Uint8Array; ephemeral: Uint8Array }, payload: Uint8Array = EMPTY) {
  if (input.psk.length !== KEY_BYTES || input.ephemeral.length !== KEY_BYTES) throw new Error('bad key length');
  let hash: Uint8Array = sha256(utf8ToBytes(PROTOCOL));
  let chain: Uint8Array = hash;
  let cipher: CipherState | null = null;
  const mixHash = (data: Uint8Array) => { hash = sha256(concatBytes(hash, data)); };
  const mixKey = (data: Uint8Array) => {
    const [next, key] = hkdf(chain, data, 2);
    chain = next!;
    cipher = new CipherState(key!);
  };
  mixHash(input.prologue);
  const [next, mixed, key] = hkdf(chain, input.psk, 3);
  chain = next!;
  mixHash(mixed!);
  cipher = new CipherState(key!);
  const publicKey = x25519.getPublicKey(input.ephemeral);
  mixHash(publicKey);
  mixKey(publicKey);
  const sealed = cipher.encrypt(payload, hash);
  mixHash(sealed);
  return {
    message: concatBytes(publicKey, sealed),
    finish(reply: Uint8Array): { payload: Uint8Array; session: NoiseSession } {
      if (reply.length < KEY_BYTES + TAG_BYTES) throw new Error('short message');
      const remote = reply.slice(0, KEY_BYTES);
      const body = reply.slice(KEY_BYTES);
      mixHash(remote);
      mixKey(remote);
      // Refuses a low-order key (an all-zero result) by itself.
      mixKey(x25519.getSharedSecret(input.ephemeral, remote));
      const received = cipher!.decrypt(body, hash);
      mixHash(body);
      const [toHost, fromHost] = hkdf(chain, EMPTY, 2);
      return {
        payload: received,
        session: { send: new CipherState(toHost!), receive: new CipherState(fromHost!), handshakeHash: hash },
      };
    },
  };
}
