import http from 'node:http';
import { Logger } from '@nestjs/common';
import WebSocket from 'ws';
import { linkMayCall } from './allowlist';
import {
  DATA_CHUNK,
  Frame,
  RelayOp,
  WINDOW,
  creditBody,
  decodeFrame,
  decodeHello,
  encodeFrame,
  prologue,
  type RequestHead,
  type ResponseHead,
} from './frames';
import { MAX_NOISE_MESSAGE, respond, type NoiseSession } from './noise';

// This computer's end of the phone link. It calls the relay on the owner's
// server and waits; each phone that arrives proves its key (noise.ts), and its
// requests are made here, on the loopback port, with the phone's own device
// token. So the backend's rules for a paired device apply as they do to any
// phone, and this file adds a shorter list on top (allowlist.ts).

export type Caller =
  | { kind: 'phone'; psk: Buffer; deviceId: string }
  | { kind: 'pairing'; psk: Buffer };

export interface HostOptions {
  relayUrl: string; // wss://server/link/host
  hostId: string;
  token: string;
  port: () => number;
  /** Who holds this key; read on every call, so a removed phone is out at once. */
  caller: (keyId: string) => Caller | undefined;
  /** The device a token belongs to on this backend. */
  deviceOfToken: (token: string) => string | undefined;
  /** A phone shows the one-time key: give it a key and a token of its own. */
  pair: (keyId: string, name: string, platform: string) => unknown;
  onState?: (state: LinkState) => void;
  retryMs?: number;
}

/** `outdated`: the server has no relay yet; it is asked again, so an updated one is found. */
export type LinkState = 'connecting' | 'online' | 'refused' | 'outdated';

const HELLO_MS = 10_000;
// The relay pings every 30 s; silence for longer means the line is dead (the
// computer slept, the network changed).
const SILENCE_MS = 75_000;
const MAX_RETRY_MS = 60_000;
const MAX_STREAMS = 32;
// More than a relay hands out; it must not be able to open lines without end.
const MAX_CHANNELS = 32;
const REQUEST_HEADERS = new Set([
  'accept',
  'authorization',
  'content-type',
  'content-length',
  'content-disposition',
  'x-filename',
  'idempotency-key',
  'last-event-id',
]);
const RESPONSE_HEADERS = new Set([
  'content-type',
  'content-length',
  'content-disposition',
  'etag',
  'retry-after',
  'x-amadeus-turn-id',
]);
export const PAIR_PATH = '/link/pair';
const MAX_PAIR_BODY = 2048;

interface Stream {
  request?: http.ClientRequest;
  response?: http.IncomingMessage;
  credit: number;
  owed: number; // request bytes taken but not yet given back as credit
  received: number; // request bytes on hand, at most WINDOW
  pairBody?: Buffer[];
}

class Channel {
  private session: NoiseSession | null = null;
  private caller: Caller | null = null;
  private keyId = '';
  private readonly streams = new Map<number, Stream>();
  private readonly helloTimer: NodeJS.Timeout;
  private closed = false;

  constructor(
    private readonly options: HostOptions,
    private readonly out: (data: Buffer) => void,
    private readonly hangUp: () => void,
  ) {
    this.helloTimer = setTimeout(() => this.fail(), HELLO_MS);
    this.helloTimer.unref();
  }

  get deviceId(): string | null {
    return this.caller?.kind === 'phone' ? this.caller.deviceId : null;
  }

  /** Any error ends the channel: after one, the two sides' counters differ. */
  private fail() {
    if (this.closed) return;
    this.dispose();
    this.hangUp();
  }

  dispose() {
    this.closed = true;
    clearTimeout(this.helloTimer);
    for (const stream of this.streams.values()) stream.request?.destroy();
    this.streams.clear();
  }

  receive(data: Buffer) {
    if (this.closed) return;
    try {
      if (!this.session) this.hello(data);
      else this.frame(this.session.receive.decrypt(data));
    } catch {
      // Says nothing to the other side: a wrong key and a broken message look alike.
      this.fail();
    }
  }

  private hello(data: Buffer) {
    const { keyId, handshake } = decodeHello(data);
    const caller = this.options.caller(keyId);
    if (!caller) throw new Error('unknown key');
    const { reply, session } = respond(
      { psk: caller.psk, prologue: prologue(this.options.hostId, keyId) },
      handshake,
    );
    clearTimeout(this.helloTimer);
    this.keyId = keyId;
    this.caller = caller;
    this.session = session;
    this.out(reply);
  }

  private send(type: number, stream: number, body?: Uint8Array) {
    if (this.closed || !this.session) return;
    this.out(this.session.send.encrypt(encodeFrame(type, stream, body)));
  }

  private respondJson(id: number, status: number, body: unknown) {
    const head: ResponseHead = {
      status,
      headers: { 'content-type': 'application/json' },
    };
    this.send(Frame.Response, id, Buffer.from(JSON.stringify(head)));
    const data = Buffer.from(JSON.stringify(body));
    for (let at = 0; at < data.length; at += DATA_CHUNK) {
      this.send(Frame.Data, id, data.subarray(at, at + DATA_CHUNK));
    }
    this.send(Frame.End, id);
    this.drop(id);
  }

  private drop(id: number) {
    const stream = this.streams.get(id);
    this.streams.delete(id);
    stream?.request?.destroy();
  }

  private frame(plain: Buffer) {
    const { type, stream: id, body } = decodeFrame(plain);
    if (type === Frame.Request) return this.open(id, body);
    const stream = this.streams.get(id);
    // A late frame of a stream that has ended already.
    if (!stream) return;
    switch (type) {
      case Frame.Data:
        return this.data(id, stream, body);
      case Frame.End:
        if (stream.pairBody) this.finishPairing(id, stream.pairBody);
        else stream.request?.end();
        return;
      case Frame.Credit:
        stream.credit += body.readUInt32BE(0);
        if (stream.credit > WINDOW) throw new Error('too much credit');
        this.pump(id, stream);
        return;
      case Frame.Reset:
        return this.drop(id);
      default:
        throw new Error('unknown frame');
    }
  }

  private data(id: number, stream: Stream, body: Buffer) {
    if (stream.pairBody) {
      stream.pairBody.push(Buffer.from(body));
      const size = stream.pairBody.reduce((sum, part) => sum + part.length, 0);
      if (size > MAX_PAIR_BODY) throw new Error('pairing body too large');
      return;
    }
    stream.received += body.length;
    if (stream.received > WINDOW) throw new Error('window exceeded');
    stream.request?.write(body, () => {
      stream.received -= body.length;
      stream.owed += body.length;
      if (stream.owed >= WINDOW / 2 && this.streams.get(id) === stream) {
        this.send(Frame.Credit, id, creditBody(stream.owed));
        stream.owed = 0;
      }
    });
  }

  private open(id: number, body: Buffer) {
    if (this.streams.has(id)) throw new Error('stream in use');
    const head = JSON.parse(body.toString('utf8')) as RequestHead;
    if (
      typeof head?.method !== 'string' ||
      typeof head.path !== 'string' ||
      typeof head.headers !== 'object' ||
      head.headers === null
    ) {
      throw new Error('bad request head');
    }
    const stream: Stream = { credit: WINDOW, owed: 0, received: 0 };
    this.streams.set(id, stream);
    if (this.streams.size > MAX_STREAMS) {
      return this.respondJson(id, 429, { message: 'Çok fazla istek' });
    }
    if (this.caller!.kind === 'pairing') {
      // The one-time key opens this one door and nothing else.
      if (head.method !== 'POST' || head.path !== PAIR_PATH) {
        return this.respondJson(id, 403, { message: 'Önce eşleştir' });
      }
      stream.pairBody = [];
      return;
    }
    const method = head.method.toUpperCase();
    if (!linkMayCall(method, head.path)) {
      return this.respondJson(id, 403, {
        message: 'Bu işlem telefondan yapılamaz',
      });
    }
    const headers: Record<string, string> = {};
    for (const [name, value] of Object.entries(head.headers)) {
      const key = name.toLowerCase();
      if (REQUEST_HEADERS.has(key) && typeof value === 'string') {
        headers[key] = value;
      }
    }
    // The token must be this phone's own: a key and a token that belong to two
    // devices would leave one of them working after the other is revoked.
    const token = /^Bearer (.+)$/.exec(headers.authorization ?? '')?.[1];
    if (
      !token ||
      this.options.deviceOfToken(token) !== this.caller!.deviceId ||
      !this.options.caller(this.keyId)
    ) {
      return this.respondJson(id, 401, { message: 'Eşleştirme geçersiz' });
    }
    this.forward(id, stream, method, head.path, headers);
  }

  private forward(
    id: number,
    stream: Stream,
    method: string,
    path: string,
    headers: Record<string, string>,
  ) {
    const request = http.request(
      { host: '127.0.0.1', port: this.options.port(), method, path, headers },
      (response) => {
        if (this.streams.get(id) !== stream) return response.destroy();
        stream.response = response;
        const kept: Record<string, string> = {};
        for (const [name, value] of Object.entries(response.headers)) {
          if (RESPONSE_HEADERS.has(name) && typeof value === 'string') {
            kept[name] = value;
          }
        }
        const head: ResponseHead = {
          status: response.statusCode ?? 502,
          headers: kept,
        };
        this.send(Frame.Response, id, Buffer.from(JSON.stringify(head)));
        response.on('readable', () => this.pump(id, stream));
        response.on('end', () => {
          if (this.streams.get(id) !== stream) return;
          this.send(Frame.End, id);
          this.drop(id);
        });
        response.on('error', () => this.reset(id, stream));
        response.on('aborted', () => this.reset(id, stream));
      },
    );
    stream.request = request;
    request.on('error', () => {
      if (this.streams.get(id) !== stream) return;
      if (stream.response) this.reset(id, stream);
      else {
        this.respondJson(id, 502, {
          message: 'Bilgisayardaki Amadeus yanıt vermedi',
        });
      }
    });
    request.flushHeaders();
  }

  private reset(id: number, stream: Stream) {
    if (this.streams.get(id) !== stream) return;
    this.send(Frame.Reset, id);
    this.drop(id);
  }

  /** Hands on what the answer has, as far as the phone has room for it. */
  private pump(id: number, stream: Stream) {
    const response = stream.response;
    if (!response || this.streams.get(id) !== stream) return;
    while (stream.credit > 0) {
      const ready = response.readableLength;
      if (ready === 0) {
        response.read(0);
        return;
      }
      const size = Math.min(ready, DATA_CHUNK, stream.credit);
      const chunk = response.read(size) as Buffer | null;
      if (!chunk) return;
      stream.credit -= chunk.length;
      this.send(Frame.Data, id, chunk);
    }
  }

  private finishPairing(id: number, parts: Buffer[]) {
    const body = JSON.parse(Buffer.concat(parts).toString('utf8')) as {
      name?: unknown;
      platform?: unknown;
    };
    let answer: unknown;
    try {
      answer = this.options.pair(
        this.keyId,
        typeof body?.name === 'string' ? body.name : '',
        typeof body?.platform === 'string' ? body.platform : '',
      );
    } catch (error) {
      return this.respondJson(id, 400, {
        message: error instanceof Error ? error.message : 'Eşleştirilemedi',
      });
    }
    this.respondJson(id, 200, answer);
  }
}

export class LinkHost {
  private readonly logger = new Logger('PhoneLink');
  private socket: WebSocket | null = null;
  private channels = new Map<number, Channel>();
  private timer: NodeJS.Timeout | null = null;
  private attempt = 0;
  private stopped = false;
  state: LinkState = 'connecting';

  constructor(private readonly options: HostOptions) {}

  start() {
    this.connect();
  }

  stop() {
    this.stopped = true;
    if (this.timer) clearTimeout(this.timer);
    this.dropChannels();
    this.socket?.terminate();
  }

  /** Cuts a phone off now, its running answers included. */
  disconnectDevice(deviceId: string) {
    for (const [number, channel] of this.channels) {
      if (channel.deviceId !== deviceId) continue;
      channel.dispose();
      this.channels.delete(number);
      this.outer(RelayOp.Close, number);
    }
  }

  private setState(state: LinkState) {
    if (this.state === state) return;
    this.state = state;
    this.options.onState?.(state);
  }

  private dropChannels() {
    for (const channel of this.channels.values()) channel.dispose();
    this.channels.clear();
  }

  private outer(op: number, channel: number, data: Buffer = Buffer.alloc(0)) {
    if (this.socket?.readyState !== WebSocket.OPEN) return;
    const head = Buffer.alloc(5);
    head.writeUInt8(op, 0);
    head.writeUInt32BE(channel, 1);
    this.socket.send(Buffer.concat([head, data]));
  }

  private connect() {
    if (this.stopped) return;
    const socket = new WebSocket(this.options.relayUrl, {
      headers: { authorization: `Bearer ${this.options.token}` },
      handshakeTimeout: 20_000,
      maxPayload: MAX_NOISE_MESSAGE + 5,
      perMessageDeflate: false,
      followRedirects: false,
    });
    this.socket = socket;
    let refused = false;
    let outdated = false;
    let silence: NodeJS.Timeout | undefined;
    const heard = () => {
      clearTimeout(silence);
      silence = setTimeout(() => socket.terminate(), SILENCE_MS);
      silence.unref();
    };
    socket.on('open', () => {
      this.attempt = 0;
      this.setState('online');
      heard();
    });
    socket.on('ping', heard);
    socket.on('message', (raw) => {
      heard();
      this.message(raw as Buffer);
    });
    socket.on('unexpected-response', (request, response) => {
      // The server no longer knows this computer.
      refused = response.statusCode === 401;
      // A server from before the relay answers as it does any path a device
      // may not ask for (403), or as one it does not have.
      outdated = response.statusCode === 403 || response.statusCode === 404;
      request.destroy();
      socket.terminate();
    });
    socket.on('error', () => socket.terminate());
    socket.on('close', (code) => {
      clearTimeout(silence);
      if (this.socket !== socket) return;
      this.dropChannels();
      if (this.stopped) return;
      this.setState(
        refused || code === 4401
          ? 'refused'
          : outdated
            ? 'outdated'
            : 'connecting',
      );
      const base = this.options.retryMs ?? 1000;
      const wait = Math.min(base * 2 ** this.attempt, MAX_RETRY_MS);
      this.attempt = Math.min(this.attempt + 1, 10);
      this.timer = setTimeout(
        () => this.connect(),
        wait / 2 + Math.random() * (wait / 2),
      );
    });
  }

  private message(data: Buffer) {
    if (data.length < 5) return;
    const op = data.readUInt8(0);
    const number = data.readUInt32BE(1);
    if (op === RelayOp.Open) {
      this.channels.get(number)?.dispose();
      this.channels.delete(number);
      if (this.channels.size >= MAX_CHANNELS) {
        this.outer(RelayOp.Close, number);
        return;
      }
      const channel: Channel = new Channel(
        this.options,
        (out) => this.outer(RelayOp.Data, number, out),
        () => {
          if (this.channels.get(number) !== channel) return;
          this.channels.delete(number);
          this.logger.warn('a caller was cut off: wrong key or broken message');
          this.outer(RelayOp.Close, number);
        },
      );
      this.channels.set(number, channel);
      return;
    }
    const channel = this.channels.get(number);
    if (op === RelayOp.Data) channel?.receive(data.subarray(5));
    else if (op === RelayOp.Close) {
      channel?.dispose();
      this.channels.delete(number);
    }
  }
}
