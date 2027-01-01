// What travels inside the encrypted channel: HTTP requests and their answers,
// many at once, each on its own stream. apps/mobile/src/link/frames.ts is the
// same format.
//
//   [type u8][stream u32 BE][body]
export const Frame = {
  Request: 1, // JSON RequestHead
  Data: 2,
  End: 3,
  Reset: 4, // either side gives the stream up
  Credit: 5, // u32: bytes of Data the sender may send on top
  Response: 6, // JSON ResponseHead
} as const;

export interface RequestHead {
  method: string;
  path: string;
  headers: Record<string, string>;
}

export interface ResponseHead {
  status: number;
  headers: Record<string, string>;
}

const HEADER_BYTES = 5;
/** Data is cut into pieces of this size, so one big answer cannot hold up the rest. */
export const DATA_CHUNK = 16 * 1024;
/** How much Data may be on its way per stream before the reader asks for more. */
export const WINDOW = 256 * 1024;

export function encodeFrame(
  type: number,
  stream: number,
  body: Uint8Array = Buffer.alloc(0),
): Buffer {
  const head = Buffer.alloc(HEADER_BYTES);
  head.writeUInt8(type, 0);
  head.writeUInt32BE(stream, 1);
  return Buffer.concat([head, body]);
}

export function creditBody(bytes: number): Buffer {
  const body = Buffer.alloc(4);
  body.writeUInt32BE(bytes);
  return body;
}

export function decodeFrame(frame: Buffer): {
  type: number;
  stream: number;
  body: Buffer;
} {
  if (frame.length < HEADER_BYTES) throw new Error('short frame');
  return {
    type: frame.readUInt8(0),
    stream: frame.readUInt32BE(1),
    body: frame.subarray(HEADER_BYTES),
  };
}

// Between the relay and the computer: one socket carries every phone, each on a
// channel the relay numbers. The relay sees only this outer part.
//
//   [op u8][channel u32 BE][opaque bytes]
export const RelayOp = {
  Open: 1,
  Data: 2,
  Close: 3,
} as const;

/** The first thing a phone sends: which key it holds, then its handshake. */
export function decodeHello(message: Buffer): {
  keyId: string;
  handshake: Buffer;
} {
  const length = message.length > 0 ? message.readUInt8(0) : 0;
  if (length === 0 || message.length < 1 + length) throw new Error('bad hello');
  return {
    keyId: message.subarray(1, 1 + length).toString('latin1'),
    handshake: message.subarray(1 + length),
  };
}

export function encodeHello(keyId: string, handshake: Uint8Array): Buffer {
  const id = Buffer.from(keyId, 'latin1');
  return Buffer.concat([Buffer.from([id.length]), id, handshake]);
}

/** Ties the handshake to this computer and this key, so neither can be swapped. */
export function prologue(hostId: string, keyId: string): Buffer {
  return Buffer.from(`amadeus-link/1|${hostId}|${keyId}`, 'utf8');
}
