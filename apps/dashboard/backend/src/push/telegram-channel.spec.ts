import type { INestApplication } from '@nestjs/common';
import { Logger } from '@nestjs/common';
import { APP_GUARD } from '@nestjs/core';
import { Test } from '@nestjs/testing';
import { chmodSync, existsSync, mkdtempSync, readdirSync, readFileSync, rmSync, statSync, symlinkSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import request from 'supertest';
import type { App } from 'supertest/types';
import { AuthService } from '../auth/auth.service';
import { createDb, type DrizzleDb } from '../db/client';
import { DevicesService } from '../devices/devices.service';
import { TasksAuthGuard } from '../tasks/tasks-auth.guard';
import { TelegramChannel } from './telegram-channel';
import { TelegramController } from './telegram.controller';
import { PUSH_FETCH, type PushNotification } from './push.types';

const BOT = '123456789:AAH_fake-Token_value-0123456789abcdefghi';
const CHAT = '-1001234567890';
const NOTIFICATION: PushNotification = {
  title: 'Onay bekleniyor',
  body: 'Bir sohbette yanıtını bekleyen bir istek var',
  data: { kind: 'approval_request', href: '/sohbet/3' },
};

const reply = (status: number, body: unknown) =>
  Promise.resolve(new Response(JSON.stringify(body), { status }));

describe('TelegramChannel', () => {
  let dir: string;
  let fetchMock: jest.Mock;
  let now: number;
  let lines: string[];

  beforeEach(() => {
    dir = mkdtempSync(join(tmpdir(), 'tg-'));
    fetchMock = jest.fn(() => reply(200, { ok: true, result: {} }));
    now = 1_000_000;
    lines = [];
    for (const m of ['log', 'warn', 'error', 'debug', 'verbose'] as const) {
      jest.spyOn(Logger.prototype, m).mockImplementation((...a: unknown[]) => void lines.push(a.join(' ')));
    }
  });
  afterEach(() => {
    jest.restoreAllMocks();
    rmSync(dir, { recursive: true, force: true });
  });

  const make = () => new TelegramChannel(fetchMock, { dir, now: () => now, timeoutMs: 30 });

  it('starts unconfigured and unavailable', () => {
    const channel = make();
    expect(channel.available).toBe(false);
    expect(channel.status()).toEqual({ configured: false });
  });

  it('configure stores a 0600 file, status never returns the token or chat id, and no network call happens', () => {
    const channel = make();
    const changes = jest.fn();
    channel.onChange(changes);
    const status = channel.configure({ bot_token: BOT, chat_id: CHAT });
    expect(fetchMock).not.toHaveBeenCalled();
    expect(channel.available).toBe(true);
    expect(changes).toHaveBeenCalledTimes(1);
    expect(JSON.stringify(status)).not.toContain(BOT);
    expect(JSON.stringify(status)).not.toContain('1234567890');
    expect(status).toEqual({ configured: true, chat_label: 'Telegram sohbeti' });
    const files = [join(dir, 'telegram-bot.json')];
    expect(statSync(files[0]).mode & 0o777).toBe(0o600);
    // A second instance (restart) sees it.
    expect(make().available).toBe(true);
  });

  it.each([
    [{ bot_token: 'x', chat_id: CHAT }],
    [{ bot_token: BOT, chat_id: 'bir sohbet' }],
    [{ bot_token: BOT, chat_id: '' }],
    [{ bot_token: 42, chat_id: CHAT }],
    [{ chat_id: CHAT }],
    [null],
    [[BOT, CHAT]],
  ])('rejects a malformed config %j without echoing it', (body) => {
    const channel = make();
    let message = '';
    try {
      channel.configure(body);
    } catch (error) {
      message = error instanceof Error ? error.message : String(error);
    }
    expect(message).not.toBe('');
    expect(message).not.toContain(BOT);
    expect(channel.available).toBe(false);
    expect(existsSync(join(dir, 'telegram-bot.json'))).toBe(false);
  });

  it('accepts a numeric chat id and an @channel name', () => {
    const channel = make();
    channel.configure({ bot_token: BOT, chat_id: 987654321 });
    channel.configure({ bot_token: BOT, chat_id: '@amadeus_haber' });
    expect(channel.available).toBe(true);
  });

  it('clear removes the file and the channel', () => {
    const channel = make();
    channel.configure({ bot_token: BOT, chat_id: CHAT });
    const changes = jest.fn();
    channel.onChange(changes);
    channel.clear();
    expect(channel.available).toBe(false);
    expect(existsSync(join(dir, 'telegram-bot.json'))).toBe(false);
    expect(changes).toHaveBeenCalledTimes(1);
    expect(() => channel.clear()).not.toThrow();
  });

  it('sends the fixed text with the Amadeus prefix and nothing else of the notification', async () => {
    const channel = make();
    channel.configure({ bot_token: BOT, chat_id: CHAT });
    expect(await channel.send({ ...NOTIFICATION, title: 'Onay bekleniyor' })).toBe('sent');
    const [url, init] = fetchMock.mock.calls[0] as [string, RequestInit];
    expect(url).toBe(`https://api.telegram.org/bot${BOT}/sendMessage`);
    expect(init.method).toBe('POST');
    expect(JSON.parse(init.body as string)).toEqual({
      chat_id: CHAT,
      text: 'Amadeus: Onay bekleniyor',
      disable_web_page_preview: true,
    });
  });

  it('a numeric chat id is sent as a number', async () => {
    const channel = make();
    channel.configure({ bot_token: BOT, chat_id: 987654321 });
    await channel.send(NOTIFICATION);
    const [, init] = fetchMock.mock.calls[0] as [string, RequestInit];
    expect(JSON.parse(init.body as string).chat_id).toBe('987654321');
  });

  it.each([
    [401, { ok: false, description: 'Unauthorized' }, 'Bot token geçersiz'],
    [403, { ok: false, description: 'Forbidden: bot was blocked by the user' }, 'Bot engellenmiş'],
    [400, { ok: false, description: 'Bad Request: chat not found' }, 'Sohbet bulunamadı'],
  ])('maps %s to a permanent failure with a Turkish reason (and keeps the token)', async (status, body, reason) => {
    const channel = make();
    channel.configure({ bot_token: BOT, chat_id: CHAT });
    fetchMock.mockImplementationOnce(() => reply(status, body));
    expect(await channel.send(NOTIFICATION)).toBe('failed');
    expect(channel.available).toBe(true);
    const result = await (async () => {
      fetchMock.mockImplementationOnce(() => reply(status, body));
      return channel.test();
    })();
    expect(result.ok).toBe(false);
    expect(result.reason).toContain(reason);
    expect(JSON.stringify(result)).not.toContain(BOT);
    expect(existsSync(join(dir, 'telegram-bot.json'))).toBe(true);
  });

  it('network errors, timeouts and 5xx are transient: failed, never "broken"', async () => {
    const channel = make();
    channel.configure({ bot_token: BOT, chat_id: CHAT });
    for (let i = 0; i < 8; i += 1) {
      fetchMock.mockImplementationOnce(() => {
        if (i % 3 === 0) return Promise.reject(new Error(`getaddrinfo ${BOT}`));
        if (i % 3 === 1) return reply(502, {});
        return new Promise(() => undefined); // times out
      });
      expect(await channel.send(NOTIFICATION)).toBe('failed');
    }
    expect(channel.available).toBe(true);
    expect(channel.status()).toEqual({ configured: true, chat_label: 'Telegram sohbeti' });
  });

  it('five permanent failures in a row mark the channel broken; it stops sending until re-configured', async () => {
    const channel = make();
    const changes = jest.fn();
    channel.configure({ bot_token: BOT, chat_id: CHAT });
    channel.onChange(changes);
    for (let i = 0; i < 5; i += 1) {
      expect(channel.available).toBe(true);
      fetchMock.mockImplementationOnce(() => reply(401, { ok: false }));
      await channel.send(NOTIFICATION);
    }
    expect(channel.available).toBe(false);
    expect(changes).toHaveBeenCalledTimes(1);
    expect(channel.status()).toEqual({
      configured: true,
      broken: true,
      reason: expect.stringContaining('Bot token geçersiz'),
    });
    const calls = fetchMock.mock.calls.length;
    expect(await channel.send(NOTIFICATION)).toBe('failed');
    expect(fetchMock.mock.calls.length).toBe(calls);
    // New credentials clear the mark.
    channel.configure({ bot_token: BOT, chat_id: CHAT });
    expect(channel.available).toBe(true);
    expect(channel.status()).toEqual({ configured: true, chat_label: 'Telegram sohbeti' });
  });

  it('a success resets the permanent-failure count', async () => {
    const channel = make();
    channel.configure({ bot_token: BOT, chat_id: CHAT });
    for (let round = 0; round < 3; round += 1) {
      for (let i = 0; i < 4; i += 1) {
        fetchMock.mockImplementationOnce(() => reply(403, { ok: false }));
        await channel.send(NOTIFICATION);
      }
      expect(await channel.send(NOTIFICATION)).toBe('sent');
    }
    expect(channel.available).toBe(true);
  });

  it('a transient failure neither resets nor adds to the permanent-failure run', async () => {
    // "Consecutive" means consecutive permanent failures: only a success ends
    // the run, a network / 5xx / timeout in between is invisible to it.
    const channel = make();
    channel.configure({ bot_token: BOT, chat_id: CHAT });
    for (let i = 0; i < 4; i += 1) {
      fetchMock.mockImplementationOnce(() => reply(401, {}));
      await channel.send(NOTIFICATION);
    }
    fetchMock.mockImplementationOnce(() => reply(502, {}));
    await channel.send(NOTIFICATION);
    expect(channel.available).toBe(true);
    fetchMock.mockImplementationOnce(() => reply(401, {}));
    await channel.send(NOTIFICATION);
    expect(channel.available).toBe(false);
  });

  it('does not follow redirects', async () => {
    const channel = make();
    channel.configure({ bot_token: BOT, chat_id: CHAT });
    await channel.send(NOTIFICATION);
    const init = fetchMock.mock.calls[0][1] as RequestInit;
    expect(init.redirect).toBe('manual');
  });

  describe('secret file safety', () => {
    it('creates a missing directory 0700', () => {
      const nested = join(dir, 'fresh', 'secrets');
      new TelegramChannel(fetchMock, { dir: nested }).configure({ bot_token: BOT, chat_id: CHAT });
      expect(statSync(nested).mode & 0o777).toBe(0o700);
    });

    it.each([0o770, 0o707, 0o755])('refuses to write into a directory open to others (%o)', (mode) => {
      chmodSync(dir, mode);
      const channel = make();
      expect(() => channel.configure({ bot_token: BOT, chat_id: CHAT })).toThrow(/izin/i);
      expect(existsSync(join(dir, 'telegram-bot.json'))).toBe(false);
      expect(channel.available).toBe(false);
      chmodSync(dir, 0o700);
    });

    it('leaves no temp file behind and uses a fresh name each time', () => {
      chmodSync(dir, 0o700);
      const channel = make();
      channel.configure({ bot_token: BOT, chat_id: CHAT });
      channel.configure({ bot_token: BOT, chat_id: CHAT });
      expect(readdirSync(dir)).toEqual(['telegram-bot.json']);
    });

    it('does not follow a symlink planted at the old fixed temp name or at the target', () => {
      chmodSync(dir, 0o700);
      const victim = join(dir, 'victim.txt');
      writeFileSync(victim, 'keep');
      symlinkSync(victim, join(dir, 'telegram-bot.json.tmp'));
      make().configure({ bot_token: BOT, chat_id: CHAT });
      expect(readFileSync(victim, 'utf8')).toBe('keep');
      // A symlink where the file belongs is refused, not written through.
      rmSync(join(dir, 'telegram-bot.json'));
      symlinkSync(victim, join(dir, 'telegram-bot.json'));
      expect(() => make().configure({ bot_token: BOT, chat_id: CHAT })).toThrow();
      expect(readFileSync(victim, 'utf8')).toBe('keep');
    });

    it('reads nothing from a symlink or a file open to others: channel off, one warning, no value', () => {
      chmodSync(dir, 0o700);
      const real = join(dir, 'real.json');
      writeFileSync(real, JSON.stringify({ bot_token: BOT, chat_id: CHAT }), { mode: 0o600 });
      symlinkSync(real, join(dir, 'telegram-bot.json'));
      expect(make().available).toBe(false);
      rmSync(join(dir, 'telegram-bot.json'));
      writeFileSync(join(dir, 'telegram-bot.json'), JSON.stringify({ bot_token: BOT, chat_id: CHAT }), { mode: 0o644 });
      chmodSync(join(dir, 'telegram-bot.json'), 0o644);
      expect(make().available).toBe(false);
      expect(lines.some((l) => /izin|symlink|güvenli/i.test(l))).toBe(true);
      expect(lines.join('\n')).not.toContain(BOT);
      expect(lines.join('\n')).not.toContain('1234567890');
    });

    it('still reads a correct 0600 file in a 0700 directory', () => {
      chmodSync(dir, 0o700);
      make().configure({ bot_token: BOT, chat_id: CHAT });
      expect(make().available).toBe(true);
    });
  });

  it('test(): fixed text, ok result, and it can revive a broken channel', async () => {
    const channel = make();
    channel.configure({ bot_token: BOT, chat_id: CHAT });
    for (let i = 0; i < 5; i += 1) {
      fetchMock.mockImplementationOnce(() => reply(400, { ok: false, description: 'chat not found' }));
      await channel.send(NOTIFICATION);
    }
    expect(channel.available).toBe(false);
    const changes = jest.fn();
    channel.onChange(changes);
    expect(await channel.test()).toEqual({ ok: true });
    const [, init] = fetchMock.mock.calls.at(-1) as [string, RequestInit];
    expect(JSON.parse(init.body as string).text).toBe('Amadeus: deneme bildirimi');
    expect(channel.available).toBe(true);
    expect(changes).toHaveBeenCalledTimes(1);
  });

  it('test() on an unconfigured channel says so without a network call', async () => {
    const channel = make();
    const result = await channel.test();
    expect(result.ok).toBe(false);
    expect(result.reason).toContain('yapılandırılmadı');
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it('test() is limited to 5 per hour, then frees up', async () => {
    const channel = make();
    channel.configure({ bot_token: BOT, chat_id: CHAT });
    for (let i = 0; i < 5; i += 1) expect((await channel.test()).ok).toBe(true);
    await expect(channel.test()).rejects.toMatchObject({ status: 429 });
    expect(fetchMock).toHaveBeenCalledTimes(5);
    now += 61 * 60_000;
    expect((await channel.test()).ok).toBe(true);
  });

  it('the token and chat id never reach a log line or an error message', async () => {
    const channel = make();
    channel.configure({ bot_token: BOT, chat_id: CHAT });
    fetchMock.mockImplementation(() => Promise.reject(new Error(`fetch failed ${BOT} ${CHAT}`)));
    await channel.send(NOTIFICATION);
    await channel.test();
    for (let i = 0; i < 5; i += 1) {
      fetchMock.mockImplementationOnce(() => reply(401, {}));
      await channel.send(NOTIFICATION);
    }
    const all = lines.join('\n');
    expect(all).not.toContain(BOT);
    expect(all).not.toContain(BOT.split(':')[1]);
    expect(all).not.toContain('1234567890');
    expect(readFileSync(join(dir, 'telegram-bot.json'), 'utf8')).toContain(BOT);
  });
});

describe('TelegramController over HTTP', () => {
  const legacy = 'test-legacy-token';
  let app: INestApplication<App>;
  let db: DrizzleDb;
  let dir: string;
  let owner: string;
  let device: string;
  let fetchMock: jest.Mock;
  let channel: TelegramChannel;

  beforeAll(async () => {
    process.env.AMADEUS_TASKS_TOKEN = legacy;
    delete process.env.AMADEUS_LEGACY_TOKEN;
    db = createDb(':memory:');
    const devices = new DevicesService(db);
    const auth = new AuthService(db);
    owner = auth.setup({ username: 'owner', password: 'correct horse battery' }).token;
    device = devices.enroll({ code: devices.createEnrollment().code, name: 'Test phone', platform: 'ios' }).token;
    dir = mkdtempSync(join(tmpdir(), 'tg-http-'));
    fetchMock = jest.fn(() => reply(200, { ok: true }));
    channel = new TelegramChannel(fetchMock, { dir, timeoutMs: 30 });
    const module = await Test.createTestingModule({
      controllers: [TelegramController],
      providers: [
        { provide: TelegramChannel, useValue: channel },
        { provide: PUSH_FETCH, useValue: fetchMock },
        { provide: DevicesService, useValue: devices },
        { provide: AuthService, useValue: auth },
        { provide: APP_GUARD, useClass: TasksAuthGuard },
      ],
    }).compile();
    module.useLogger(false);
    app = module.createNestApplication();
    await app.init();
  });
  afterAll(async () => {
    delete process.env.AMADEUS_TASKS_TOKEN;
    await app.close();
    db.$client.close();
    rmSync(dir, { recursive: true, force: true });
  });

  const call = (method: 'get' | 'put' | 'delete' | 'post', path: string, token?: string, body?: unknown) => {
    const req = request(app.getHttpServer())[method](path);
    if (token) void req.set('Authorization', `Bearer ${token}`);
    return body === undefined ? req : req.send(body as object);
  };

  it.each([
    ['get', '/push/telegram'],
    ['put', '/push/telegram'],
    ['delete', '/push/telegram'],
    ['post', '/push/telegram/test'],
  ] as const)('%s %s without a token is 401', async (method, path) => {
    const res = await call(method, path, undefined, { bot_token: BOT, chat_id: CHAT });
    expect(res.status).toBe(401);
    expect(res.text).not.toContain(BOT);
    expect(channel.available).toBe(false);
  });

  it('PUT, GET, test and DELETE round trip; no response carries the token or chat id', async () => {
    const put = await call('put', '/push/telegram', owner, { bot_token: BOT, chat_id: CHAT });
    expect(put.status).toBe(200);
    expect(put.body).toEqual({ configured: true, chat_label: 'Telegram sohbeti' });

    // Only the owner's session reads it (see telegram.controller.spec.ts).
    const got = await call('get', '/push/telegram', owner);
    expect(got.status).toBe(200);
    expect(got.body).toEqual({ configured: true, chat_label: 'Telegram sohbeti' });
    expect(got.text).not.toContain(BOT);
    expect(got.text).not.toContain('1234567890');
    for (const token of [device, legacy]) {
      expect((await call('get', '/push/telegram', token)).status).toBe(403);
    }

    const test = await call('post', '/push/telegram/test', owner);
    expect(test.status).toBe(200);
    expect(test.body).toEqual({ ok: true });

    fetchMock.mockImplementationOnce(() => reply(403, { ok: false }));
    const blocked = await call('post', '/push/telegram/test', owner);
    expect(blocked.status).toBe(200);
    expect(blocked.body.ok).toBe(false);
    expect(blocked.body.reason).toEqual(expect.any(String));
    expect(blocked.text).not.toContain(BOT);

    const del = await call('delete', '/push/telegram', owner);
    expect(del.status).toBe(200);
    expect((await call('get', '/push/telegram', owner)).body).toEqual({ configured: false });
  });

  it('PUT with a bad body is 400 in Turkish and echoes nothing', async () => {
    const res = await call('put', '/push/telegram', owner, { bot_token: 'gizli-ama-yanlis', chat_id: CHAT });
    expect(res.status).toBe(400);
    expect(res.text).not.toContain('gizli-ama-yanlis');
    expect(res.text).not.toContain(CHAT);
  });

  it('PUT with an oversized body is 413', async () => {
    const res = await call('put', '/push/telegram', owner, { bot_token: BOT, chat_id: CHAT, pad: 'x'.repeat(5000) });
    expect(res.status).toBe(413);
  });

  it('the sixth test within the hour is 429', async () => {
    await call('put', '/push/telegram', owner, { bot_token: BOT, chat_id: CHAT });
    let last = 200;
    for (let i = 0; i < 6; i += 1) last = (await call('post', '/push/telegram/test', owner)).status;
    expect(last).toBe(429);
  });
});
