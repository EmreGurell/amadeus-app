import http from 'node:http';
import type { AddressInfo } from 'node:net';
import WebSocket, { WebSocketServer } from 'ws';
import { createDb } from '../db/client';
import { DevicesService } from '../devices/devices.service';
import { linkMayCall } from './allowlist';
import {
  Frame,
  RelayOp,
  WINDOW,
  creditBody,
  decodeFrame,
  encodeFrame,
  encodeHello,
  prologue,
} from './frames';
import { LinkHost } from './host';
import { initiate, type NoiseSession } from './noise';
import { PhoneLinkService } from './phone-link.service';
import { attachRelay } from './relay';

const listen = async (server: http.Server) => {
  await new Promise<void>((done) => server.listen(0, '127.0.0.1', done));
  return (server.address() as AddressInfo).port;
};
const until = async (check: () => boolean) => {
  for (let i = 0; i < 400 && !check(); i += 1) {
    await new Promise((done) => setTimeout(done, 10));
  }
  expect(check()).toBe(true);
};

interface Answer {
  status: number;
  headers: Record<string, string>;
  body: Buffer;
}

// A phone, as the app's own client behaves.
class TestPhone {
  closeCode: number | null = null;
  readonly wire: Buffer[] = [];
  private session!: NoiseSession;
  private nextStream = 1;
  readonly frames: { type: number; stream: number; body: Buffer }[] = [];
  private constructor(readonly socket: WebSocket) {}

  static async connect(
    url: string,
    token: string,
    hostId: string,
    keyId: string,
    psk: Buffer,
    pingless = false,
  ) {
    const socket = new WebSocket(url + hostId, {
      headers: { authorization: `Bearer ${token}` },
      autoPong: !pingless,
    });
    const phone = new TestPhone(socket);
    socket.on('close', (code) => (phone.closeCode = code));
    await new Promise<void>((done, fail) => {
      socket.on('open', done);
      socket.on('error', fail);
    });
    const hand = initiate({ psk, prologue: prologue(hostId, keyId) });
    const reply = new Promise<Buffer | null>((done) => {
      socket.once('message', (data) => done(data as Buffer));
      socket.once('close', () => done(null));
    });
    socket.send(encodeHello(keyId, hand.message));
    const answer = await reply;
    if (!answer) return phone;
    phone.session = hand.finish(answer).session;
    socket.on('message', (data) => {
      phone.wire.push(data as Buffer);
      phone.frames.push(
        decodeFrame(phone.session.receive.decrypt(data as Buffer)),
      );
    });
    return phone;
  }

  send(type: number, stream: number, body?: Uint8Array) {
    this.socket.send(
      this.session.send.encrypt(encodeFrame(type, stream, body)),
    );
  }

  open(
    method: string,
    path: string,
    headers: Record<string, string> = {},
    body?: Buffer,
  ) {
    const stream = this.nextStream++;
    this.send(
      Frame.Request,
      stream,
      Buffer.from(JSON.stringify({ method, path, headers })),
    );
    if (body) this.send(Frame.Data, stream, body);
    this.send(Frame.End, stream);
    return stream;
  }

  bytes(stream: number) {
    return Buffer.concat(
      this.frames
        .filter((f) => f.stream === stream && f.type === Frame.Data)
        .map((f) => f.body),
    );
  }

  async call(
    method: string,
    path: string,
    headers: Record<string, string> = {},
    body?: Buffer,
  ): Promise<Answer> {
    const stream = this.open(method, path, headers, body);
    let given = 0;
    await until(() => {
      const have = this.bytes(stream).length;
      if (have - given >= WINDOW / 2) {
        this.send(Frame.Credit, stream, creditBody(have - given));
        given = have;
      }
      return this.frames.some(
        (f) =>
          f.stream === stream &&
          (f.type === Frame.End || f.type === Frame.Reset),
      );
    });
    const head = this.frames.find(
      (f) => f.stream === stream && f.type === Frame.Response,
    )!;
    return {
      ...(JSON.parse(head.body.toString()) as Omit<Answer, 'body'>),
      body: this.bytes(stream),
    };
  }
}

describe('phone link', () => {
  const serverDevices = new DevicesService(createDb(':memory:'));
  const macDevices = new DevicesService(createDb(':memory:'));
  let server: http.Server;
  let mac: http.Server;
  let relay: { close(): void };
  let link: PhoneLinkService;
  let origin = '';
  let phoneUrl = '';
  let phoneToken = '';
  const seen: {
    method?: string;
    url?: string;
    headers: http.IncomingHttpHeaders;
    body: string;
  }[] = [];
  let aborted = 0;
  const sockets: TestPhone[] = [];
  const oldPort = process.env.PORT;

  beforeAll(async () => {
    server = http.createServer((req, res) => {
      const parts: Buffer[] = [];
      req.on('data', (part: Buffer) => parts.push(part));
      req.on('end', () => {
        res.setHeader('content-type', 'application/json');
        try {
          if (req.url === '/devices/enroll') {
            res.end(
              JSON.stringify(
                serverDevices.enroll(
                  JSON.parse(Buffer.concat(parts).toString()),
                ),
              ),
            );
          } else if (req.method === 'DELETE') {
            res.end(
              JSON.stringify(serverDevices.revoke(req.url!.split('/').pop()!)),
            );
          } else throw new Error('no');
        } catch {
          res.statusCode = 401;
          res.end('{}');
        }
      });
    });
    const port = await listen(server);
    origin = `http://127.0.0.1:${port}`;
    phoneUrl = `ws://127.0.0.1:${port}/link/phone/`;
    relay = attachRelay(server, {
      pingMs: 50,
      hostAllowed: (host) => String(host).startsWith('127.0.0.1'),
      authenticate: (token) => {
        const device = serverDevices.authenticateDeviceToken(token);
        const platform = device && serverDevices.platformOf(device.id);
        return platform ? { id: device.id, platform } : undefined;
      },
    });
    phoneToken = serverDevices.enroll({
      code: serverDevices.createEnrollment().code,
      name: 'Telefon',
      platform: 'ios',
    }).token;

    mac = http.createServer((req, res) => {
      const parts: Buffer[] = [];
      req.on('data', (part: Buffer) => parts.push(part));
      req.on('end', () => {
        seen.push({
          method: req.method,
          url: req.url,
          headers: req.headers,
          body: Buffer.concat(parts).toString(),
        });
        if (req.url === '/gateway/v1/chat/stream') {
          res.writeHead(200, {
            'x-amadeus-turn-id': 't1',
            'content-type': 'application/x-ndjson',
          });
          res.write('{"a":1}\n');
          res.on('close', () => (aborted += res.writableFinished ? 0 : 1));
          return; // stays open, as a running turn does
        }
        if (req.url === '/agents/big/avatar')
          return res.end(Buffer.alloc(3 * 1024 * 1024, 5));
        res.setHeader('content-type', 'application/json');
        res.setHeader('set-cookie', 'a=b');
        res.end('[{"title":"gizli sohbet"}]');
      });
    });
    process.env.PORT = String(await listen(mac));
    link = new PhoneLinkService(
      (macDevices as unknown as { db: never }).db,
      macDevices,
    );
    link.onApplicationBootstrap();
  });

  afterAll(async () => {
    link.onApplicationShutdown();
    relay.close();
    for (const one of [server, mac]) {
      one.closeAllConnections();
      await new Promise((done) => one.close(done));
    }
    if (oldPort === undefined) delete process.env.PORT;
    else process.env.PORT = oldPort;
  });

  const connect = async (
    hostId: string,
    keyId: string,
    psk: Buffer,
    token = phoneToken,
  ) => {
    const phone = await TestPhone.connect(phoneUrl, token, hostId, keyId, psk);
    sockets.push(phone);
    return phone;
  };
  let hostId = '';
  let paired: { key_id: string; key: string; token: string; device_id: string };
  const asPhone = () =>
    connect(hostId, paired.key_id, Buffer.from(paired.key, 'base64url'));
  const auth = () => ({ Authorization: `Bearer ${paired.token}` });

  it('is off until the owner turns it on', () => {
    expect(link.status()).toMatchObject({
      enabled: false,
      state: null,
      phones: [],
    });
    expect(() => link.createPairing()).toThrow();
  });

  it('refuses a server without HTTPS and a wrong code', async () => {
    await expect(
      link.turnOn({ server_url: 'http://example.com', code: 'X' }),
    ).rejects.toThrow('HTTPS');
    await expect(
      link.turnOn({ server_url: origin, code: 'WRONG' }),
    ).rejects.toThrow();
    expect(link.enabled()).toBe(false);
  });

  it('comes online at the server', async () => {
    await link.turnOn({
      server_url: origin,
      code: serverDevices.createEnrollment().code,
    });
    await until(() => link.status().state === 'online');
  });

  it('pairs one phone per code; the one-time key opens nothing else', async () => {
    const url = new URL(link.createPairing().link);
    hostId = url.searchParams.get('h')!;
    const key = Buffer.from(url.searchParams.get('k')!, 'base64url');
    const phone = await connect(hostId, url.searchParams.get('i')!, key);
    expect((await phone.call('GET', '/chat/sessions')).status).toBe(403);
    expect(
      (
        await phone.call(
          'POST',
          '/link/pair',
          {},
          Buffer.from('{"name":"x","platform":"desktop"}'),
        )
      ).status,
    ).toBe(400);
    const answer = await phone.call(
      'POST',
      '/link/pair',
      {},
      Buffer.from('{"name":"iPhone","platform":"ios"}'),
    );
    expect(answer.status).toBe(200);
    paired = JSON.parse(answer.body.toString()) as typeof paired;
    expect(
      (
        await phone.call(
          'POST',
          '/link/pair',
          {},
          Buffer.from('{"name":"iki","platform":"ios"}'),
        )
      ).status,
    ).toBe(400);
    const again = await connect(hostId, url.searchParams.get('i')!, key);
    await until(() => again.closeCode !== null);
    expect(link.status().phones).toMatchObject([
      { name: 'iPhone', device_id: paired.device_id },
    ]);
  });

  it('carries a request, hides it from the relay, and drops what is not on the lists', async () => {
    const phone = await asPhone();
    const answer = await phone.call('GET', '/chat/sessions', {
      ...auth(),
      Cookie: 'x=y',
      'X-Amadeus-Device-Id': 'z',
    });
    expect(answer.status).toBe(200);
    expect(answer.body.toString()).toContain('gizli sohbet');
    expect(answer.headers).not.toHaveProperty('set-cookie');
    const request = seen.at(-1)!;
    expect(request.headers.cookie).toBeUndefined();
    expect(request.headers['x-amadeus-device-id']).toBeUndefined();
    expect(Buffer.concat(phone.wire).includes('gizli')).toBe(false);
    const count = seen.length;
    for (const [method, path] of [
      ['GET', '/auth/me'],
      ['POST', '/devices/enrollments'],
      ['PUT', '/phone-link'],
      ['DELETE', '/chat/sessions'],
    ]) {
      expect((await phone.call(method, path, auth())).status).toBe(403);
    }
    expect((await phone.call('GET', '/chat/sessions')).status).toBe(401);
    expect(seen.length).toBe(count);
  });

  it("refuses another device's token on this phone's key", async () => {
    const other = macDevices.enroll({
      code: macDevices.createEnrollment().code,
      name: 'b',
      platform: 'ios',
    });
    const phone = await asPhone();
    expect(
      (
        await phone.call('GET', '/chat/sessions', {
          Authorization: `Bearer ${other.token}`,
        })
      ).status,
    ).toBe(401);
  });

  it('streams a running answer and ends it when the phone gives up', async () => {
    const phone = await asPhone();
    const stream = phone.open(
      'POST',
      '/gateway/v1/chat/stream',
      auth(),
      Buffer.from('{"prompt":"merhaba"}'),
    );
    await until(() => phone.bytes(stream).length > 0);
    expect(seen.at(-1)!.body).toBe('{"prompt":"merhaba"}');
    const before = aborted;
    phone.send(Frame.Reset, stream);
    await until(() => aborted === before + 1);
  });

  it('sends no more than the phone has room for, and all of it in the end', async () => {
    const phone = await asPhone();
    const stream = phone.open('GET', '/agents/big/avatar', auth());
    await until(() => phone.bytes(stream).length === WINDOW);
    await new Promise((done) => setTimeout(done, 50));
    expect(phone.bytes(stream).length).toBe(WINDOW);
    expect(
      (await phone.call('GET', '/agents/big/avatar', auth())).body.length,
    ).toBe(3 * 1024 * 1024);
  });

  it('cuts off a caller without the key, or with a broken message', async () => {
    const stranger = await connect(hostId, paired.key_id, Buffer.alloc(32, 1));
    await until(() => stranger.closeCode !== null);
    const phone = await asPhone();
    phone.socket.send(Buffer.alloc(40, 1));
    await until(() => phone.closeCode !== null);
  });

  it('the relay lets only paired devices in, and only a computer be a host', async () => {
    await expect(
      connect(hostId, 'k', Buffer.alloc(32), 'amd_x_y'),
    ).rejects.toThrow('401');
    const asHost = new WebSocket(`${origin.replace('http', 'ws')}/link/host`, {
      headers: { authorization: `Bearer ${phoneToken}` },
    });
    await expect(
      new Promise((_, fail) => asHost.on('error', fail)),
    ).rejects.toThrow('403');
  });

  it('a phone revoked on the computer loses its open answer at once', async () => {
    const phone = await asPhone();
    const stream = phone.open(
      'POST',
      '/gateway/v1/chat/stream',
      auth(),
      Buffer.from('{}'),
    );
    await until(() => phone.bytes(stream).length > 0);
    const before = aborted;
    macDevices.revoke(paired.device_id);
    await until(() => phone.closeCode !== null && aborted === before + 1);
    expect(link.status().phones).toEqual([]);
  });

  it('one device cannot take every place, and only phones get one', async () => {
    const other = (platform: string) =>
      serverDevices.enroll({
        code: serverDevices.createEnrollment().code,
        name: 'x',
        platform,
      }).token;
    const open = async (token: string) => {
      const socket = new WebSocket(phoneUrl + hostId, {
        headers: { authorization: `Bearer ${token}` },
      });
      socket.on('error', () => undefined);
      await new Promise((done) => {
        socket.on('open', done);
        socket.on('close', done);
      });
      return socket;
    };
    expect((await open(other('cli'))).readyState).toBe(WebSocket.CLOSED);
    const greedy = other('ios');
    const lines: WebSocket[] = [];
    for (let i = 0; i < 20; i += 1) lines.push(await open(greedy));
    await until(
      () => lines.filter((l) => l.readyState === WebSocket.OPEN).length === 3,
    );
    expect(lines.at(-1)!.readyState).toBe(WebSocket.OPEN);
    const honest = await open(other('android'));
    await new Promise((done) => setTimeout(done, 30));
    expect(honest.readyState).toBe(WebSocket.OPEN);
    for (const line of [...lines, honest]) line.terminate();
  });

  it('turning it off leaves the server and closes the door', async () => {
    await link.turnOff();
    expect(link.status()).toMatchObject({ enabled: false, server_url: null });
    expect(
      serverDevices.list().find((d) => d.id === hostId)?.revoked_at,
    ).toBeTruthy();
    const late = await TestPhone.connect(
      phoneUrl,
      phoneToken,
      hostId,
      'k',
      Buffer.alloc(32),
    ).catch(() => null);
    await until(() => late === null || late.closeCode === 4404);
  });

  it('turned off while it is still turning on, it ends up off', async () => {
    const on = link.turnOn({
      server_url: origin,
      code: serverDevices.createEnrollment().code,
    });
    await Promise.all([on, link.turnOff()]);
    expect(link.status()).toMatchObject({ enabled: false, server_url: null });
    expect(
      serverDevices
        .list()
        .filter((d) => d.platform === 'desktop' && !d.revoked_at),
    ).toEqual([]);
  });
});

describe('a relay that does not behave', () => {
  it('cannot open lines without end', async () => {
    const server = http.createServer();
    const sockets = new WebSocketServer({ server });
    let closed = 0;
    sockets.on('connection', (socket) => {
      socket.on('message', (data: Buffer) => {
        if (data.readUInt8(0) === RelayOp.Close) closed += 1;
      });
      for (let i = 1; i <= 500; i += 1) {
        const open = Buffer.alloc(5);
        open.writeUInt8(RelayOp.Open, 0);
        open.writeUInt32BE(i, 1);
        socket.send(open);
      }
    });
    const host = new LinkHost({
      relayUrl: `ws://127.0.0.1:${await listen(server)}/link/host`,
      hostId: 'ab12cd34',
      token: 'amd_x',
      port: () => 1,
      caller: () => undefined,
      deviceOfToken: () => undefined,
      pair: () => ({}),
    });
    host.start();
    await until(() => closed === 500 - 32);
    host.stop();
    sockets.close();
    server.closeAllConnections();
    server.close();
  });
});

describe('a server the computer cannot use', () => {
  it.each([
    [401, 'refused'],
    [403, 'outdated'],
    [404, 'outdated'],
    [502, 'connecting'],
  ])('an answer of %i reads as %s', async (status, state) => {
    let asked = 0;
    const server = http.createServer((_req, res) => {
      asked += 1;
      res.writeHead(status).end();
    });
    const host = new LinkHost({
      relayUrl: `ws://127.0.0.1:${await listen(server)}/link/host`,
      hostId: 'ab12cd34',
      token: 'amd_x',
      port: () => 1,
      caller: () => undefined,
      deviceOfToken: () => undefined,
      pair: () => ({}),
      retryMs: 5,
    });
    host.start();
    await until(() => asked > 1);
    expect(host.state).toBe(state);
    host.stop();
    server.closeAllConnections();
    server.close();
  });
});

describe('what the link lets through', () => {
  it.each([
    ['GET', '/chat/sessions', true],
    ['GET', '/chat/sessions/search?q=a%20b&limit=5', true],
    ['PATCH', '/chat/sessions/4/messages', true],
    ['GET', '/gateway/v1/meta', true],
    ['PATCH', '/chat/sessions/4', true],
    ['DELETE', '/chat/sessions/4', true],
    ['DELETE', '/chat/sessions', false],
    ['DELETE', '/chat/sessions/4/messages', false],
    ['PUT', '/chat/sessions/4/messages', false],
    ['GET', '/rules', true],
    ['GET', '/rules/3', true],
    ['GET', '/rules/3/runs?limit=20', true],
    ['PUT', '/rules/3/enabled', true],
    ['POST', '/rules/3/run', true],
    ['POST', '/rules', false],
    ['PATCH', '/rules/3', false],
    ['POST', '/agents', true],
    ['PUT', '/agents/a', true],
    ['DELETE', '/agents/a', true],
    ['POST', '/agents/a/skills/b', true],
    ['DELETE', '/agents/a/skills/b', true],
    ['PUT', '/agents/a/avatar', false],
    ['POST', '/skills', false],
    ['DELETE', '/rules/3', false],
    ['POST', '/rules/draft-from-text', false],
    ['GET', '/devices', false],
    ['GET', '/chat/sessions/../../devices', false],
    ['GET', '/gateway/v1/%2e%2e/x', false],
    ['GET', '/gateway/v1/..%2fx', false],
    ['GET', '//evil/chat/sessions', false],
    ['GET', 'http://evil/', false],
    ['GET', '/chat/sessions HTTP/1.1', false],
  ])('%s %s -> %s', (method, path, allowed) => {
    expect(linkMayCall(method, path)).toBe(allowed);
  });
});
