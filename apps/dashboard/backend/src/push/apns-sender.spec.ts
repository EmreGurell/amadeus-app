import { Logger } from '@nestjs/common';
import { EventEmitter } from 'node:events';
import {
  generateKeyPairSync,
  verify,
  type KeyObject,
} from 'node:crypto';
import { chmodSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import {
  ApnsSender,
  createPushSender,
  loadApnsConfig,
  type ApnsConfig,
  type Http2Like,
} from './apns-sender';
import type { PushNotification, PushTarget } from './push.types';

const TOKEN = 'ab'.repeat(32);
const NOTIFICATION: PushNotification = {
  title: 'Onay bekleniyor',
  body: 'Bir sohbette yanıtını bekleyen bir istek var',
  data: { kind: 'approval_request', href: '/sohbet/7' },
};
const TARGET: PushTarget = {
  id: 'dev-1',
  platform: 'ios',
  provider: 'apns',
  environment: 'production',
  token: TOKEN,
};

const keys = generateKeyPairSync('ec', { namedCurve: 'prime256v1' });
const PEM = keys.privateKey
  .export({ type: 'pkcs8', format: 'pem' })
  .toString();

interface Reply {
  status?: number;
  body?: unknown;
  // Never answers: only the sender's timeout ends the request.
  hang?: boolean;
  // The request itself fails (stream error).
  error?: boolean;
}

class FakeRequest extends EventEmitter {
  written = '';
  closed = false;
  constructor(
    readonly headers: Record<string, string>,
    reply: Reply,
  ) {
    super();
    this.reply = reply;
  }
  private reply: Reply;
  setEncoding() {}
  end(body: string) {
    this.written = body;
    const reply = this.reply;
    if (reply.hang) return;
    setImmediate(() => {
      if (reply.error) {
        this.emit('error', new Error(`boom ${TOKEN} ${PEM}`));
        return;
      }
      this.emit('response', { ':status': reply.status ?? 200 });
      if (reply.body !== undefined) this.emit('data', JSON.stringify(reply.body));
      this.emit('end');
    });
  }
  close() {
    this.closed = true;
    this.emit('close');
  }
}

class FakeSession extends EventEmitter {
  requests: FakeRequest[] = [];
  closed = false;
  constructor(
    readonly authority: string,
    private readonly replies: Reply[],
  ) {
    super();
  }
  request(headers: Record<string, string>) {
    const req = new FakeRequest(headers, this.replies.shift() ?? {});
    this.requests.push(req);
    return req;
  }
  close() {
    this.closed = true;
    this.emit('close');
  }
  destroy() {
    this.closed = true;
  }
  unref() {}
  setTimeout() {}
  get destroyed() {
    return this.closed;
  }
}

function setup(over: Partial<ApnsConfig> = {}, replies: Reply[] = []) {
  const sessions: FakeSession[] = [];
  const connect = jest.fn((authority: string) => {
    const session = new FakeSession(authority, replies);
    sessions.push(session);
    return session as unknown as Http2Like;
  });
  let now = Date.parse('2026-12-13T10:00:00Z');
  let mono = 5_000;
  const config: ApnsConfig = {
    keyPem: PEM,
    keyId: 'KEY1234567',
    teamId: 'TEAM123456',
    topic: 'app.amadeus.mobile',
    ...over,
  };
  const sender = new ApnsSender(config, {
    connect,
    now: () => now,
    monotonic: () => mono,
    requestTimeoutMs: 40,
  });
  return {
    sender,
    sessions,
    connect,
    config,
    advance: (ms: number) => {
      now += ms;
      mono += ms;
    },
    // The wall clock jumps (NTP, manual change) while real time does not.
    skewWall: (ms: number) => {
      now += ms;
    },
  };
}

function decodeJwt(header: string) {
  const jwt = header.replace(/^bearer /, '');
  const [h, c, s] = jwt.split('.');
  return {
    header: JSON.parse(Buffer.from(h, 'base64url').toString()),
    claims: JSON.parse(Buffer.from(c, 'base64url').toString()),
    valid: (pub: KeyObject) =>
      verify(
        'sha256',
        Buffer.from(`${h}.${c}`),
        { key: pub, dsaEncoding: 'ieee-p1363' },
        Buffer.from(s, 'base64url'),
      ),
    jwt,
  };
}

describe('ApnsSender.probe', () => {
  it.each([
    [403, 'InvalidProviderToken', 'failed', true],
    [403, 'MissingProviderToken', 'failed', true],
    [403, 'ExpiredProviderToken', 'failed', false],
    [400, 'BadDeviceToken', 'invalid_token', false],
    [500, 'InternalServerError', 'failed', false],
    [200, undefined, 'sent', false],
  ])('%s %s -> %s, key rejected %s', async (status, reason, result, keyRejected) => {
    const { sender } = setup({}, [{ status, body: reason ? { reason } : undefined }]);
    expect(await sender.probe(TARGET, NOTIFICATION)).toEqual({ result, keyRejected });
  });
});

describe('ApnsSender', () => {
  it('sends with the APNs headers and a fixed alert payload', async () => {
    const { sender, sessions } = setup();
    const result = await sender.send(TARGET, NOTIFICATION, {
      collapseId: 'ap-0123456789abcdef',
    });
    expect(result).toBe('sent');
    expect(sessions[0].authority).toBe('https://api.push.apple.com');
    const req = sessions[0].requests[0];
    expect(req.headers[':method']).toBe('POST');
    expect(req.headers[':path']).toBe(`/3/device/${TOKEN}`);
    expect(req.headers['apns-topic']).toBe('app.amadeus.mobile');
    expect(req.headers['apns-push-type']).toBe('alert');
    expect(req.headers['apns-priority']).toBe('10');
    expect(req.headers['apns-collapse-id']).toBe('ap-0123456789abcdef');
    expect(JSON.parse(req.written)).toEqual({
      aps: {
        alert: { title: NOTIFICATION.title, body: NOTIFICATION.body },
        sound: 'default',
      },
      kind: 'approval_request',
      href: '/sohbet/7',
    });
  });

  it('signs an ES256 provider token that verifies with the public key', async () => {
    const { sender, sessions } = setup();
    await sender.send(TARGET, NOTIFICATION);
    const jwt = decodeJwt(sessions[0].requests[0].headers.authorization);
    expect(jwt.header).toEqual({ alg: 'ES256', kid: 'KEY1234567' });
    expect(jwt.claims).toEqual({
      iss: 'TEAM123456',
      iat: Math.floor(Date.parse('2026-12-13T10:00:00Z') / 1000),
    });
    expect(jwt.valid(keys.publicKey)).toBe(true);
    // Raw r||s, not DER.
    expect(Buffer.from(jwt.jwt.split('.')[2], 'base64url')).toHaveLength(64);
  });

  it('reuses the provider token and the connection, and renews the token after 50 minutes', async () => {
    const { sender, sessions, connect, advance } = setup();
    await sender.send(TARGET, NOTIFICATION);
    advance(49 * 60_000);
    await sender.send(TARGET, NOTIFICATION);
    const [a, b] = sessions[0].requests.map((r) => r.headers.authorization);
    expect(a).toBe(b);
    expect(connect).toHaveBeenCalledTimes(1);
    advance(2 * 60_000);
    await sender.send(TARGET, NOTIFICATION);
    const c = sessions[0].requests[2].headers.authorization;
    expect(c).not.toBe(a);
    expect(decodeJwt(c).claims.iat).toBeGreaterThan(decodeJwt(a).claims.iat);
  });

  it('ages the provider token on the monotonic clock: a wall clock set back does not keep it alive', async () => {
    const { sender, sessions, advance, skewWall } = setup();
    await sender.send(TARGET, NOTIFICATION);
    advance(51 * 60_000);
    skewWall(-2 * 60 * 60_000); // wall now looks 1h09m BEFORE the token's iat
    await sender.send(TARGET, NOTIFICATION);
    const [a, b] = sessions[0].requests.map((r) => r.headers.authorization);
    expect(b).not.toBe(a);
    // iat still comes from the wall clock.
    expect(decodeJwt(b).claims.iat).toBe(
      Math.floor((Date.parse('2026-12-13T10:00:00Z') + 51 * 60_000 - 2 * 3_600_000) / 1000),
    );
  });

  it('a wall clock set forward does not renew a young token', async () => {
    const { sender, sessions, advance, skewWall } = setup();
    await sender.send(TARGET, NOTIFICATION);
    advance(60_000);
    skewWall(3_600_000);
    await sender.send(TARGET, NOTIFICATION);
    const [a, b] = sessions[0].requests.map((r) => r.headers.authorization);
    expect(b).toBe(a);
  });

  it('uses the sandbox host for a sandbox device and AMADEUS_APNS_ENV as an override', async () => {
    const a = setup();
    await a.sender.send({ ...TARGET, environment: 'sandbox' }, NOTIFICATION);
    expect(a.sessions[0].authority).toBe('https://api.sandbox.push.apple.com');
    const b = setup({ environment: 'sandbox' });
    await b.sender.send(TARGET, NOTIFICATION);
    expect(b.sessions[0].authority).toBe('https://api.sandbox.push.apple.com');
  });

  it.each([
    [200, undefined, 'sent'],
    [410, { reason: 'Unregistered' }, 'invalid_token'],
    [410, undefined, 'invalid_token'],
    [400, { reason: 'BadDeviceToken' }, 'invalid_token'],
    [400, { reason: 'DeviceTokenNotForTopic' }, 'invalid_token'],
    [400, { reason: 'PayloadEmpty' }, 'failed'],
    [403, { reason: 'ExpiredProviderToken' }, 'failed'],
    [429, { reason: 'TooManyRequests' }, 'failed'],
    [500, { reason: 'InternalServerError' }, 'failed'],
    [503, undefined, 'failed'],
  ] as const)('maps status %s %j to %s', async (status, body, expected) => {
    const { sender } = setup({}, [{ status, body }]);
    expect(await sender.send(TARGET, NOTIFICATION)).toBe(expected);
  });

  it('a request that never answers times out as failed and does not wedge the next one', async () => {
    const { sender, sessions } = setup({}, [{ hang: true }, { status: 200 }]);
    expect(await sender.send(TARGET, NOTIFICATION)).toBe('failed');
    expect(sessions[0].requests[0].closed).toBe(true);
    expect(await sender.send(TARGET, NOTIFICATION)).toBe('sent');
  });

  it('rebuilds the connection after an error or GOAWAY', async () => {
    const { sender, sessions, connect } = setup();
    await sender.send(TARGET, NOTIFICATION);
    sessions[0].emit('goaway');
    await sender.send(TARGET, NOTIFICATION);
    expect(connect).toHaveBeenCalledTimes(2);
    sessions[1].emit('error', new Error('socket reset'));
    await sender.send(TARGET, NOTIFICATION);
    expect(connect).toHaveBeenCalledTimes(3);
  });

  it('a connection that cannot be opened is failed, not thrown', async () => {
    const sender = new ApnsSender(
      {
        keyPem: PEM,
        keyId: 'KEY1234567',
        teamId: 'TEAM123456',
        topic: 'app.amadeus.mobile',
      },
      {
        connect: () => {
          throw new Error(`connect ${TOKEN}`);
        },
        now: Date.now,
        requestTimeoutMs: 40,
      },
    );
    expect(await sender.send(TARGET, NOTIFICATION)).toBe('failed');
  });

  it('never lets the key or the device token into a result, log or error text', async () => {
    const lines: string[] = [];
    const spies = (['log', 'warn', 'error', 'debug', 'verbose'] as const).map(
      (m) =>
        jest
          .spyOn(Logger.prototype, m)
          .mockImplementation((...a: unknown[]) => void lines.push(a.join(' '))),
    );
    const { sender } = setup({}, [{ error: true }, { status: 400, body: { reason: 'BadDeviceToken' } }]);
    await sender.send(TARGET, NOTIFICATION);
    await sender.send(TARGET, NOTIFICATION);
    spies.forEach((s) => s.mockRestore());
    const all = lines.join('\n');
    expect(all).not.toContain(TOKEN);
    expect(all).not.toContain('PRIVATE KEY');
    expect(all).not.toContain(PEM.split('\n')[1]);
  });
});

describe('loadApnsConfig', () => {
  let dir: string;
  let keyPath: string;
  beforeEach(() => {
    dir = mkdtempSync(join(tmpdir(), 'apns-'));
    keyPath = join(dir, 'AuthKey.p8');
    writeFileSync(keyPath, PEM, { mode: 0o600 });
    chmodSync(keyPath, 0o600);
  });
  afterEach(() => rmSync(dir, { recursive: true, force: true }));

  const full = () => ({
    AMADEUS_APNS_KEY_PATH: keyPath,
    AMADEUS_APNS_KEY_ID: 'KEY1234567',
    AMADEUS_APNS_TEAM_ID: 'TEAM123456',
  });

  it('nothing set: off and silent', () => {
    expect(loadApnsConfig({})).toEqual({ kind: 'off' });
  });

  it('full env: ok with the default topic and production', () => {
    const result = loadApnsConfig(full());
    expect(result.kind).toBe('ok');
    if (result.kind !== 'ok') return;
    expect(result.config.topic).toBe('app.amadeus.mobile');
    expect(result.config.environment).toBeUndefined();
    expect(result.warnings).toEqual([]);
  });

  it('partial env: invalid, names the missing fields, no values', () => {
    const result = loadApnsConfig({ AMADEUS_APNS_KEY_PATH: keyPath });
    expect(result.kind).toBe('invalid');
    if (result.kind !== 'invalid') return;
    expect(result.warning).toContain('AMADEUS_APNS_KEY_ID');
    expect(result.warning).toContain('AMADEUS_APNS_TEAM_ID');
    expect(result.warning).not.toContain(keyPath);
    expect(result.warning).not.toContain('\n');
  });

  it('unreadable or non-key file: invalid, without the path or content', () => {
    writeFileSync(keyPath, 'not a key SECRETBODY');
    const bad = loadApnsConfig(full());
    expect(bad.kind).toBe('invalid');
    expect(JSON.stringify(bad)).not.toContain('SECRETBODY');
    expect(JSON.stringify(bad)).not.toContain(dir);
    const missing = loadApnsConfig({ ...full(), AMADEUS_APNS_KEY_PATH: join(dir, 'yok.p8') });
    expect(missing.kind).toBe('invalid');
    expect(JSON.stringify(missing)).not.toContain(dir);
  });

  it('a non-EC key is rejected', () => {
    const rsa = generateKeyPairSync('rsa', { modulusLength: 2048 });
    writeFileSync(keyPath, rsa.privateKey.export({ type: 'pkcs8', format: 'pem' }));
    expect(loadApnsConfig(full()).kind).toBe('invalid');
  });

  it('loose file permissions only warn', () => {
    chmodSync(keyPath, 0o644);
    const result = loadApnsConfig(full());
    expect(result.kind).toBe('ok');
    if (result.kind !== 'ok') return;
    expect(result.warnings).toHaveLength(1);
    expect(result.warnings[0]).not.toContain(keyPath);
  });

  it('env and topic are validated', () => {
    expect(loadApnsConfig({ ...full(), AMADEUS_APNS_ENV: 'beta' }).kind).toBe('invalid');
    const ok = loadApnsConfig({ ...full(), AMADEUS_APNS_ENV: 'sandbox', AMADEUS_APNS_TOPIC: 'com.example.app' });
    expect(ok.kind === 'ok' && ok.config.environment).toBe('sandbox');
    expect(ok.kind === 'ok' && ok.config.topic).toBe('com.example.app');
  });
});

describe('createPushSender', () => {
  it('returns an unconfigured sender when the env is off or invalid, with one warning line for invalid', () => {
    const warn = jest.fn();
    expect(createPushSender({}, { warn }).configured).toBe(false);
    expect(warn).not.toHaveBeenCalled();
    expect(createPushSender({ AMADEUS_APNS_KEY_ID: 'X' }, { warn }).configured).toBe(false);
    expect(warn).toHaveBeenCalledTimes(1);
  });
});
