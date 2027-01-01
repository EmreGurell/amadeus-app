import { concatBytes, utf8ToBytes } from '@noble/hashes/utils.js';

// What travels inside the encrypted channel; the same format as apps/dashboard/backend/src/phone-link/frames.ts.
export const FRAME = { request: 1, data: 2, end: 3, reset: 4, credit: 5, response: 6 } as const;
export const DATA_CHUNK = 16 * 1024;
export const WINDOW = 256 * 1024;
const HEADER_BYTES = 5;

const uint32 = (value: number): Uint8Array => {
  const out = new Uint8Array(4);
  new DataView(out.buffer).setUint32(0, value);
  return out;
};

export function encodeFrame(type: number, stream: number, body: Uint8Array = new Uint8Array(0)): Uint8Array {
  return concatBytes(Uint8Array.of(type), uint32(stream), body);
}

export const creditBody = uint32;

export function decodeFrame(frame: Uint8Array): { type: number; stream: number; body: Uint8Array } {
  if (frame.length < HEADER_BYTES) throw new Error('short frame');
  const view = new DataView(frame.buffer, frame.byteOffset, frame.byteLength);
  return { type: view.getUint8(0), stream: view.getUint32(1), body: frame.subarray(HEADER_BYTES) };
}

export function readCredit(body: Uint8Array): number {
  return new DataView(body.buffer, body.byteOffset, body.byteLength).getUint32(0);
}

export function encodeHello(keyId: string, handshake: Uint8Array): Uint8Array {
  const id = utf8ToBytes(keyId);
  return concatBytes(Uint8Array.of(id.length), id, handshake);
}

export function prologue(hostId: string, keyId: string): Uint8Array {
  return utf8ToBytes(`amadeus-link/1|${hostId}|${keyId}`);
}
