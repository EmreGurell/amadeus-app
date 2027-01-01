import assert from 'node:assert/strict';
import { randomBytes } from 'node:crypto';
import { test } from 'node:test';
import { routeFetch, setMacRequest } from '../data/app-fetch.ts';
import { MAC_ORIGIN } from '../domain/places.ts';
import { FRAME, WINDOW, creditBody, decodeFrame, encodeFrame, prologue, readCredit } from './frames.ts';
import { MacUnreachableError, Tunnel, type LinkSocket, type TunnelOptions } from './tunnel.ts';

// The computer's end is the real one (Node's crypto, the backend's file), so the two implementations meet here.
interface Cipher { encrypt(data: Uint8Array): Uint8Array; decrypt(data: Uint8Array): Uint8Array }
const backendNoise = new URL('../../../dashboard/backend/src/phone-link/noise.ts', import.meta.url).href;
const { respond } = await import(backendNoise) as {
  respond: (input: { psk: Uint8Array; prologue: Uint8Array }, message: Uint8Array) => { reply: Uint8Array; session: { send: Cipher; receive: Cipher } };
};

const key = new Uint8Array(randomBytes(32));
const HOST = 'ab12cd34ab12cd34';
type Frame = { type: number; stream: number; body: Uint8Array };

class Computer {
  sockets: FakeSocket[] = [];
  silent = false;
  psk: Uint8Array = key;
  onFrame: (frame: Frame, reply: (type: number, stream: number, body?: Uint8Array) => void) => void = () => {};
  open = (): LinkSocket => { const socket = new FakeSocket(this); this.sockets.push(socket); return socket; };
}
class FakeSocket implements LinkSocket {
  binaryType = ''; readyState = 0;
  onopen: LinkSocket['onopen'] = null; onmessage: LinkSocket['onmessage'] = null;
  onerror: LinkSocket['onerror'] = null; onclose: LinkSocket['onclose'] = null;
  session: { send: Cipher; receive: Cipher } | null = null;
  private readonly computer: Computer;
  constructor(computer: Computer) {
    this.computer = computer;
    queueMicrotask(() => { this.readyState = 1; this.onopen?.(); });
  }
  deliver(data: Uint8Array) { queueMicrotask(() => this.onmessage?.({ data: new Uint8Array(data).slice().buffer })); }
  send(data: Uint8Array) {
    if (this.computer.silent) return;
    if (!this.session) {
      const idEnd = 1 + data[0]!;
      const keyId = new TextDecoder().decode(data.slice(1, idEnd));
      let answer;
      try { answer = respond({ psk: this.computer.psk, prologue: prologue(HOST, keyId) }, data.slice(idEnd)); } catch {
        queueMicrotask(() => this.drop(1000));
        return;
      }
      this.session = answer.session;
      this.deliver(answer.reply);
      return;
    }
    const frame = decodeFrame(new Uint8Array(this.session.receive.decrypt(data)));
    this.computer.onFrame(frame, (type, stream, body) => this.deliver(this.session!.send.encrypt(encodeFrame(type, stream, body))));
  }
  close() { this.readyState = 3; }
  drop(code: number) { this.readyState = 3; this.onclose?.({ code }); }
}

const tunnelTo = (computer: Computer, more: Partial<TunnelOptions> = {}) => new Tunnel({
  relayUrl: 'wss://server/link/phone/x', serverToken: 'amd_s', hostId: HOST, keyId: 'k1', key,
  openSocket: computer.open, randomBytes: (length) => new Uint8Array(randomBytes(length)), ...more,
});
const json = (value: unknown) => new TextEncoder().encode(JSON.stringify(value));
const head = (status = 200) => json({ status, headers: { 'content-type': 'application/json' } });

test('a request and its answer, on one connection for many requests', async () => {
  const computer = new Computer();
  const asked: string[] = [];
  computer.onFrame = (frame, reply) => {
    if (frame.type !== FRAME.request) return;
    asked.push((JSON.parse(new TextDecoder().decode(frame.body)) as { path: string }).path);
    reply(FRAME.response, frame.stream, head());
    reply(FRAME.data, frame.stream, json({ at: frame.stream }));
    reply(FRAME.end, frame.stream);
  };
  const tunnel = tunnelTo(computer);
  const answers = await Promise.all(['/a', '/b', '/c'].map(async (path) => (await tunnel.request(path)).json()));
  assert.deepEqual(answers, [{ at: 1 }, { at: 2 }, { at: 3 }]);
  assert.deepEqual(asked, ['/a', '/b', '/c']);
  assert.equal(computer.sockets.length, 1);
});

test('a large body waits for the computer to take it, and arrives whole', async () => {
  const computer = new Computer();
  const body = new Uint8Array(randomBytes(WINDOW * 2 + 77));
  const parts: Uint8Array[] = [];
  let got = 0; let held = 0; let most = 0;
  computer.onFrame = (frame, reply) => {
    if (frame.type === FRAME.data) {
      parts.push(frame.body.slice()); got += frame.body.length; held += frame.body.length; most = Math.max(most, held);
      if (held >= WINDOW) { const given = held; held = 0; setTimeout(() => reply(FRAME.credit, frame.stream, creditBody(given)), 2); }
    } else if (frame.type === FRAME.end) { reply(FRAME.response, frame.stream, head(201)); reply(FRAME.end, frame.stream); }
  };
  const response = await tunnelTo(computer).request('/upload', { method: 'POST', body });
  assert.equal(response.status, 201);
  assert.equal(got, body.length);
  assert.ok(most <= WINDOW);
  assert.deepEqual(Buffer.concat(parts), Buffer.from(body));
});

test('room is given back only for what was read', async () => {
  const computer = new Computer();
  let credit = 0;
  computer.onFrame = (frame, reply) => {
    if (frame.type === FRAME.credit) credit += readCredit(frame.body);
    if (frame.type !== FRAME.request) return;
    reply(FRAME.response, frame.stream, head());
    for (let i = 0; i < 16; i += 1) reply(FRAME.data, frame.stream, new Uint8Array(WINDOW / 16));
  };
  const reader = (await tunnelTo(computer).request('/stream')).body.getReader();
  await new Promise((done) => setTimeout(done, 5));
  assert.equal(credit, 0);
  for (let i = 0; i < 8; i += 1) await reader.read();
  assert.equal(credit, WINDOW / 2);
});

test('stopping a request tells the computer, and leaves the others running', async () => {
  const computer = new Computer();
  const resets: number[] = [];
  let finish = () => {};
  computer.onFrame = (frame, reply) => {
    if (frame.type === FRAME.reset) resets.push(frame.stream);
    if (frame.type === FRAME.request && frame.stream === 2) finish = () => { reply(FRAME.response, 2, head()); reply(FRAME.end, 2); };
  };
  const tunnel = tunnelTo(computer);
  const stop = new AbortController();
  const first = tunnel.request('/one', { signal: stop.signal });
  const second = tunnel.request('/two');
  await new Promise((done) => setTimeout(done, 5));
  stop.abort();
  await assert.rejects(first, { name: 'AbortError' });
  finish();
  assert.equal((await second).status, 200);
  assert.deepEqual(resets, [1]);
});

test('a computer without the right key is not believed, and a lost line fails what runs and is opened again', async () => {
  const stranger = new Computer();
  stranger.psk = new Uint8Array(randomBytes(32));
  await assert.rejects(tunnelTo(stranger).request('/a'), MacUnreachableError);

  const computer = new Computer();
  const tunnel = tunnelTo(computer);
  const lost = tunnel.request('/a');
  await new Promise((done) => setTimeout(done, 5));
  computer.sockets[0]!.drop(4404);
  await assert.rejects(lost, MacUnreachableError);
  computer.onFrame = (frame, reply) => { if (frame.type === FRAME.request) { reply(FRAME.response, frame.stream, head()); reply(FRAME.end, frame.stream); } };
  assert.equal((await tunnel.request('/a')).status, 200);
  assert.equal(computer.sockets.length, 2);
});

test('a changed message ends the line; a silent line is given up', async () => {
  const computer = new Computer();
  const tunnel = tunnelTo(computer, { answerMs: 20, connectMs: 20 });
  const waiting = tunnel.request('/a');
  await new Promise((done) => setTimeout(done, 5));
  computer.sockets[0]!.deliver(new Uint8Array(40));
  await assert.rejects(waiting, MacUnreachableError);

  const quiet = tunnel.request('/b');
  await new Promise((done) => setTimeout(done, 5));
  computer.silent = true;
  await assert.rejects(quiet, MacUnreachableError);
  await assert.rejects(tunnel.request('/c'), MacUnreachableError);
});

test('only the computer\'s address goes into the tunnel, with its method, headers and body', async () => {
  const network: string[] = [];
  const route = routeFetch((async (url: string) => { network.push(url); return new Response('net'); }) as unknown as typeof fetch);
  const seen: unknown[] = [];
  await assert.rejects(route(`${MAC_ORIGIN}/agents`), MacUnreachableError);
  setMacRequest(async (path, init) => { seen.push([path, init.method, init.headers, init.body && new TextDecoder().decode(init.body)]); return null as never; });
  await route(`${MAC_ORIGIN}/chat?x=1`, { method: 'POST', headers: { a: 'b' }, body: 'şey' });
  await route('https://server.example/agents');
  await route(`${MAC_ORIGIN}.evil.example/agents`);
  setMacRequest(null);
  assert.deepEqual(seen, [['/chat?x=1', 'POST', { a: 'b' }, 'şey']]);
  assert.deepEqual(network, ['https://server.example/agents', `${MAC_ORIGIN}.evil.example/agents`]);
});
