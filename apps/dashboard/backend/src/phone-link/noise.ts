import {
  createCipheriv,
  createDecipheriv,
  createHash,
  createHmac,
  createPrivateKey,
  createPublicKey,
  diffieHellman,
  randomBytes,
} from 'node:crypto';

// The encrypted channel between the owner's phone and this computer, over a
// relay that is not trusted (another person administers that server). It is the
// Noise protocol's NNpsk0 pattern exactly as published
// (https://noiseprotocol.org/noise.html, revision 34) on Node's own X25519,
// ChaCha20-Poly1305 and SHA-256: the 32-byte key both sides got at pairing
// proves who is there, and a fresh key pair per connection means a key stolen
// later does not open what was sent before. The phone has its own
// implementation (apps/mobile/src/link/noise.ts) on other libraries; both are
// tested against published vectors, and against each other.
const PROTOCOL = 'Noise_NNpsk0_25519_ChaChaPoly_SHA256';
const KEY_BYTES = 32;
const TAG_BYTES = 16;
/** Noise's own limit for one message, tag included. */
export const MAX_NOISE_MESSAGE = 65_535;

const EMPTY = Buffer.alloc(0);
const PKCS8_X25519 = Buffer.from('302e020100300506032b656e04220420', 'hex');
const SPKI_X25519 = Buffer.from('302a300506032b656e032100', 'hex');

const sha256 = (...parts: Uint8Array[]) => {
  const hash = createHash('sha256');
  for (const part of parts) hash.update(part);
  return hash.digest();
};

function hkdf(key: Buffer, input: Buffer, outputs: 2 | 3): Buffer[] {
  const temp = createHmac('sha256', key).update(input).digest();
  const out: Buffer[] = [];
  let previous = EMPTY;
  for (let i = 1; i <= outputs; i += 1) {
    previous = createHmac('sha256', temp)
      .update(previous)
      .update(Buffer.from([i]))
      .digest();
    out.push(previous);
  }
  return out;
}

function keyPair(secret: Buffer) {
  const privateKey = createPrivateKey({
    key: Buffer.concat([PKCS8_X25519, secret]),
    format: 'der',
    type: 'pkcs8',
  });
  const publicKey = createPublicKey(privateKey)
    .export({ format: 'der', type: 'spki' })
    .subarray(SPKI_X25519.length);
  return { privateKey, publicKey: Buffer.from(publicKey) };
}

function sharedSecret(
  pair: ReturnType<typeof keyPair>,
  remote: Buffer,
): Buffer {
  // Node refuses the all-zero result of a low-order public key.
  return diffieHellman({
    privateKey: pair.privateKey,
    publicKey: createPublicKey({
      key: Buffer.concat([SPKI_X25519, remote]),
      format: 'der',
      type: 'spki',
    }),
  });
}

/** One direction's key and message counter. A counter is never used twice. */
export class CipherState {
  private nonce = 0;
  private readonly key: Buffer;
  // Spelled out (no parameter property): the phone's tests load this file with types stripped only.
  constructor(key: Buffer) {
    this.key = key;
  }

  private nextNonce(): Buffer {
    if (!Number.isSafeInteger(this.nonce + 1)) throw new Error('nonce spent');
    const nonce = Buffer.alloc(12);
    nonce.writeBigUInt64LE(BigInt(this.nonce), 4);
    this.nonce += 1;
    return nonce;
  }

  encrypt(plaintext: Uint8Array, ad: Uint8Array = EMPTY): Buffer {
    const cipher = createCipheriv(
      'chacha20-poly1305',
      this.key,
      this.nextNonce(),
      { authTagLength: TAG_BYTES },
    );
    cipher.setAAD(ad, { plaintextLength: plaintext.length });
    return Buffer.concat([
      cipher.update(plaintext),
      cipher.final(),
      cipher.getAuthTag(),
    ]);
  }

  /** Throws when the message is not exactly the next one the other side sent. */
  decrypt(message: Uint8Array, ad: Uint8Array = EMPTY): Buffer {
    if (message.length < TAG_BYTES) throw new Error('short message');
    const body = message.subarray(0, message.length - TAG_BYTES);
    const decipher = createDecipheriv(
      'chacha20-poly1305',
      this.key,
      this.nextNonce(),
      { authTagLength: TAG_BYTES },
    );
    decipher.setAAD(ad, { plaintextLength: body.length });
    decipher.setAuthTag(message.subarray(message.length - TAG_BYTES));
    return Buffer.concat([decipher.update(body), decipher.final()]);
  }
}

class SymmetricState {
  private chain: Buffer;
  hash: Buffer;
  private cipher: CipherState | null = null;

  constructor(prologue: Uint8Array) {
    this.hash = sha256(Buffer.from(PROTOCOL));
    this.chain = this.hash;
    this.mixHash(prologue);
  }
  mixHash(data: Uint8Array) {
    this.hash = sha256(this.hash, data);
  }
  mixKey(input: Buffer) {
    const [chain, key] = hkdf(this.chain, input, 2);
    this.chain = chain;
    this.cipher = new CipherState(key);
  }
  mixKeyAndHash(input: Buffer) {
    const [chain, hash, key] = hkdf(this.chain, input, 3);
    this.chain = chain;
    this.mixHash(hash);
    this.cipher = new CipherState(key);
  }
  encryptAndHash(plaintext: Uint8Array): Buffer {
    const out = this.cipher!.encrypt(plaintext, this.hash);
    this.mixHash(out);
    return out;
  }
  decryptAndHash(message: Uint8Array): Buffer {
    const out = this.cipher!.decrypt(message, this.hash);
    this.mixHash(message);
    return out;
  }
  split(): [CipherState, CipherState] {
    const [first, second] = hkdf(this.chain, EMPTY, 2);
    return [new CipherState(first), new CipherState(second)];
  }
}

export interface NoiseSession {
  send: CipherState;
  receive: CipherState;
  handshakeHash: Buffer;
}

interface HandshakeInput {
  psk: Uint8Array;
  prologue: Uint8Array;
  /** Tests only: a fixed ephemeral secret. */
  ephemeral?: Uint8Array;
}

function start({ psk, prologue, ephemeral }: HandshakeInput) {
  if (psk.length !== KEY_BYTES) throw new Error('bad key length');
  return {
    state: new SymmetricState(prologue),
    psk: Buffer.from(psk),
    pair: keyPair(Buffer.from(ephemeral ?? randomBytes(KEY_BYTES))),
  };
}

/** The side that answers: this computer. Throws when the caller lacks the key. */
export function respond(
  input: HandshakeInput,
  message: Uint8Array,
  payload: Uint8Array = EMPTY,
): { reply: Buffer; payload: Buffer; session: NoiseSession } {
  const { state, psk, pair } = start(input);
  if (message.length < KEY_BYTES + TAG_BYTES) throw new Error('short message');
  const remote = Buffer.from(message.subarray(0, KEY_BYTES));
  state.mixKeyAndHash(psk);
  state.mixHash(remote);
  state.mixKey(remote);
  const received = state.decryptAndHash(message.subarray(KEY_BYTES));
  state.mixHash(pair.publicKey);
  state.mixKey(pair.publicKey);
  state.mixKey(sharedSecret(pair, remote));
  const reply = Buffer.concat([pair.publicKey, state.encryptAndHash(payload)]);
  const [fromCaller, toCaller] = state.split();
  return {
    reply,
    payload: received,
    session: { send: toCaller, receive: fromCaller, handshakeHash: state.hash },
  };
}

/** The side that calls. Used by the tests; the phone has its own. */
export function initiate(input: HandshakeInput, payload: Uint8Array = EMPTY) {
  const { state, psk, pair } = start(input);
  state.mixKeyAndHash(psk);
  state.mixHash(pair.publicKey);
  state.mixKey(pair.publicKey);
  const message = Buffer.concat([
    pair.publicKey,
    state.encryptAndHash(payload),
  ]);
  return {
    message,
    finish(reply: Uint8Array): { payload: Buffer; session: NoiseSession } {
      if (reply.length < KEY_BYTES + TAG_BYTES)
        throw new Error('short message');
      const remote = Buffer.from(reply.subarray(0, KEY_BYTES));
      state.mixHash(remote);
      state.mixKey(remote);
      state.mixKey(sharedSecret(pair, remote));
      const received = state.decryptAndHash(reply.subarray(KEY_BYTES));
      const [toHost, fromHost] = state.split();
      return {
        payload: received,
        session: { send: toHost, receive: fromHost, handshakeHash: state.hash },
      };
    },
  };
}
