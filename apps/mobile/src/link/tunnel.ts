import { concatBytes, utf8ToBytes } from '@noble/hashes/utils.js';
import { DATA_CHUNK, FRAME, WINDOW, creditBody, decodeFrame, encodeFrame, encodeHello, prologue, readCredit } from './frames.ts';
import { initiate, type NoiseSession } from './noise.ts';

// Requests to the owner's computer, through the server's relay (apps/dashboard/backend/src/phone-link). One socket, opened
// on the first request and kept; every request is a stream on it. The server sees ciphertext only.

export interface LinkSocket {
  binaryType: string;
  readonly readyState: number;
  onopen: (() => void) | null;
  onmessage: ((event: { data: unknown }) => void) | null;
  onerror: ((event: unknown) => void) | null;
  onclose: ((event: { code?: number }) => void) | null;
  send(data: Uint8Array): void;
  close(): void;
}

export interface TunnelOptions {
  relayUrl: string; // wss://server/link/phone/<hostId>
  serverToken: string;
  hostId: string;
  keyId: string;
  key: Uint8Array;
  openSocket: (url: string, headers: Record<string, string>) => LinkSocket;
  randomBytes: (length: number) => Uint8Array;
  connectMs?: number;
  // No first sign of an answer for this long: the line is dead (the phone changed networks, the computer fell asleep).
  answerMs?: number;
}

export class MacUnreachableError extends Error {
  constructor(message = 'Bilgisayarına ulaşılamıyor. Açık ve internete bağlı olmalı.') {
    super(message);
    this.name = 'MacUnreachableError';
  }
}

function abortError(): Error {
  const error = new Error('İptal edildi');
  error.name = 'AbortError';
  return error;
}

interface Reader {
  read(): Promise<{ done: boolean; value?: Uint8Array }>;
  cancel(): Promise<void>;
  releaseLock(): void;
}

// The part of a fetch Response the app's repositories use.
export class TunnelResponse {
  readonly status: number;
  readonly ok: boolean;
  readonly headers: { get(name: string): string | null };
  readonly body: { locked: boolean; getReader(): Reader };
  constructor(stream: Stream, status: number, headers: Record<string, string>) {
    this.status = status;
    this.ok = status >= 200 && status < 300;
    this.headers = { get: (name) => headers[name.toLowerCase()] ?? null };
    this.body = {
      locked: false,
      getReader: () => {
        if (this.body.locked) throw new TypeError('body is already being read');
        this.body.locked = true;
        return {
          read: () => stream.read(),
          cancel: async () => stream.cancel(),
          releaseLock: () => { this.body.locked = false; },
        };
      },
    };
  }

  async bytes(): Promise<Uint8Array> {
    const reader = this.body.getReader();
    const parts: Uint8Array[] = [];
    for (;;) {
      const { done, value } = await reader.read();
      if (done) return concatBytes(...parts);
      parts.push(value!);
    }
  }
  async arrayBuffer(): Promise<ArrayBuffer> { return (await this.bytes()).slice().buffer as ArrayBuffer; }
  async text(): Promise<string> { return new TextDecoder().decode(await this.bytes()); }
  async json(): Promise<unknown> { return JSON.parse(await this.text()) as unknown; }
}

class Stream {
  onHead: ((response: TunnelResponse) => void) | null = null;
  onFail: ((error: Error) => void) | null = null;
  credit = WINDOW;
  private chunks: Uint8Array[] = [];
  private owed = 0;
  private ended = false;
  private error: Error | null = null;
  private waiting: { done: (result: { done: boolean; value?: Uint8Array }) => void; fail: (error: Error) => void } | null = null;
  private roomWaiting: (() => void) | null = null;
  private readonly link: { give: (bytes: number) => void; reset: () => void };
  constructor(link: { give: (bytes: number) => void; reset: () => void }) { this.link = link; }

  get over(): boolean { return this.ended || this.error !== null; }

  push(chunk: Uint8Array) {
    if (this.over) return;
    if (this.waiting) {
      const { done } = this.waiting;
      this.waiting = null;
      this.taken(chunk.length);
      done({ done: false, value: chunk });
    } else this.chunks.push(chunk);
  }
  end() {
    this.ended = true;
    this.waiting?.done({ done: true });
    this.waiting = null;
    this.roomWaiting?.();
  }
  fail(error: Error) {
    if (this.over) return;
    this.error = error;
    this.chunks = [];
    this.onFail?.(error);
    this.waiting?.fail(error);
    this.waiting = null;
    this.roomWaiting?.();
  }
  addCredit(bytes: number) {
    this.credit += bytes;
    this.roomWaiting?.();
    this.roomWaiting = null;
  }
  async room(): Promise<void> {
    while (this.credit <= 0 && !this.over) await new Promise<void>((done) => { this.roomWaiting = done; });
  }
  // What was read is given back, so the computer sends on only as fast as the phone reads.
  private taken(bytes: number) {
    this.owed += bytes;
    if (this.owed >= WINDOW / 2 && !this.over) { this.link.give(this.owed); this.owed = 0; }
  }
  read(): Promise<{ done: boolean; value?: Uint8Array }> {
    const chunk = this.chunks.shift();
    if (chunk) { this.taken(chunk.length); return Promise.resolve({ done: false, value: chunk }); }
    if (this.error) return Promise.reject(this.error);
    if (this.ended) return Promise.resolve({ done: true });
    return new Promise((done, fail) => { this.waiting = { done, fail }; });
  }
  cancel() {
    if (this.over) return;
    this.chunks = [];
    this.link.reset();
    this.end();
  }
}

interface Line {
  socket: LinkSocket;
  session: NoiseSession;
  streams: Map<number, Stream>;
  nextStream: number;
  heard: number; // messages received on this line
}

export interface TunnelRequest {
  method?: string;
  headers?: Record<string, string>;
  body?: Uint8Array | null;
  signal?: AbortSignal | null;
}

export class Tunnel {
  private line: Line | null = null;
  private opening: Promise<Line> | null = null;
  private abortOpening: (() => void) | null = null;
  private readonly options: TunnelOptions;
  constructor(options: TunnelOptions) { this.options = options; }

  // Drops the connection; the next request opens a new one. Used when the app comes back to the front (iOS may have
  // killed the socket without a word) and when the pairing goes.
  close() {
    this.abortOpening?.();
    if (this.line) this.hangUp(this.line, new MacUnreachableError());
  }

  private hangUp(line: Line, error: Error) {
    if (this.line === line) this.line = null;
    line.socket.onclose = null;
    line.socket.onmessage = null;
    line.socket.onerror = () => {};
    try { line.socket.close(); } catch { /* already gone */ }
    for (const stream of [...line.streams.values()]) stream.fail(error);
    line.streams.clear();
  }

  private connect(): Promise<Line> {
    if (this.line?.socket.readyState === 1) return Promise.resolve(this.line);
    if (this.line) this.hangUp(this.line, new MacUnreachableError());
    this.opening ??= this.open().finally(() => { this.opening = null; this.abortOpening = null; });
    return this.opening;
  }

  private open(): Promise<Line> {
    const { relayUrl, serverToken, hostId, keyId, key, openSocket, randomBytes } = this.options;
    return new Promise((resolve, reject) => {
      const socket = openSocket(relayUrl, { Authorization: `Bearer ${serverToken}` });
      socket.binaryType = 'arraybuffer';
      const hand = initiate({ psk: key, prologue: prologue(hostId, keyId), ephemeral: randomBytes(32) });
      let settled = false;
      const fail = (error: Error) => {
        if (settled) return;
        settled = true;
        clearTimeout(timer);
        socket.onmessage = null; socket.onclose = null; socket.onerror = () => {};
        try { socket.close(); } catch { /* already gone */ }
        reject(error);
      };
      const timer = setTimeout(() => fail(new MacUnreachableError()), this.options.connectMs ?? 15_000);
      this.abortOpening = () => fail(new MacUnreachableError());
      socket.onopen = () => socket.send(encodeHello(keyId, hand.message));
      socket.onerror = () => fail(new MacUnreachableError());
      socket.onclose = (event) => fail(event.code === 1000
        ? new MacUnreachableError('Bilgisayarın bu telefonu tanımadı. Yeniden eşleştir.')
        : new MacUnreachableError());
      socket.onmessage = (event) => {
        if (settled) return;
        let session: NoiseSession;
        try { session = hand.finish(new Uint8Array(event.data as ArrayBuffer)).session; } catch {
          return fail(new MacUnreachableError('Bilgisayarın kimliği doğrulanamadı.'));
        }
        settled = true;
        clearTimeout(timer);
        const line: Line = { socket, session, streams: new Map(), nextStream: 1, heard: 0 };
        this.line = line;
        socket.onmessage = (next) => this.message(line, next.data);
        socket.onclose = () => this.hangUp(line, new MacUnreachableError());
        socket.onerror = () => this.hangUp(line, new MacUnreachableError());
        resolve(line);
      };
    });
  }

  private message(line: Line, data: unknown) {
    line.heard += 1;
    try {
      const { type, stream: id, body } = decodeFrame(line.session.receive.decrypt(new Uint8Array(data as ArrayBuffer)));
      const stream = line.streams.get(id);
      if (!stream) return;
      if (type === FRAME.response) {
        const head = JSON.parse(new TextDecoder().decode(body)) as { status: number; headers: Record<string, string> };
        stream.onHead?.(new TunnelResponse(stream, head.status, head.headers));
      } else if (type === FRAME.data) stream.push(body);
      else if (type === FRAME.end) { line.streams.delete(id); stream.end(); }
      else if (type === FRAME.reset) { line.streams.delete(id); stream.fail(new Error('Bağlantı kesildi')); }
      else if (type === FRAME.credit) stream.addCredit(readCredit(body));
    } catch {
      // After one broken message the two counters differ: nothing later can be read.
      this.hangUp(line, new MacUnreachableError());
    }
  }

  private send(line: Line, type: number, id: number, body?: Uint8Array) {
    if (this.line !== line || line.socket.readyState !== 1) return;
    line.socket.send(line.session.send.encrypt(encodeFrame(type, id, body)));
  }

  async request(path: string, init: TunnelRequest = {}): Promise<TunnelResponse> {
    const { signal } = init;
    if (signal?.aborted) throw abortError();
    const line = await this.connect();
    if (signal?.aborted) throw abortError();
    const id = line.nextStream++;
    const stream = new Stream({
      give: (bytes) => this.send(line, FRAME.credit, id, creditBody(bytes)),
      reset: () => { if (line.streams.delete(id)) this.send(line, FRAME.reset, id); },
    });
    line.streams.set(id, stream);
    const headers = { ...init.headers };
    if (init.body) headers['content-length'] = String(init.body.length);
    const answer = new Promise<TunnelResponse>((resolve, reject) => {
      const heard = line.heard;
      const timer = setTimeout(() => {
        // Nothing at all came in on the whole line, not only on this request: it is dead.
        if (line.heard === heard) this.hangUp(line, new MacUnreachableError());
      }, this.options.answerMs ?? 20_000);
      const onAbort = () => {
        clearTimeout(timer);
        if (line.streams.delete(id)) this.send(line, FRAME.reset, id);
        stream.fail(abortError());
      };
      signal?.addEventListener('abort', onAbort, { once: true });
      stream.onHead = (response) => { clearTimeout(timer); resolve(response); };
      stream.onFail = (error) => { clearTimeout(timer); reject(error); };
    });
    this.send(line, FRAME.request, id, utf8ToBytes(JSON.stringify({ method: init.method ?? 'GET', path, headers })));
    void this.upload(line, id, stream, init.body ?? null);
    return answer;
  }

  private async upload(line: Line, id: number, stream: Stream, body: Uint8Array | null) {
    for (let at = 0; body && at < body.length;) {
      await stream.room();
      if (stream.over) return;
      const size = Math.min(DATA_CHUNK, body.length - at, stream.credit);
      stream.credit -= size;
      this.send(line, FRAME.data, id, body.subarray(at, at + size));
      at += size;
    }
    this.send(line, FRAME.end, id);
  }
}
