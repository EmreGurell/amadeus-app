import { generateKeyPairSync } from 'node:crypto';
import {
  chmodSync,
  existsSync,
  mkdtempSync,
  readFileSync,
  statSync,
  symlinkSync,
  writeFileSync,
} from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { ApnsChannel, type ApnsLikeSender } from './apns-channel';
import type { PushTarget } from './push.types';

const PEM = generateKeyPairSync('ec', { namedCurve: 'prime256v1' })
  .privateKey.export({ type: 'pkcs8', format: 'pem' })
  .toString();
const RSA_PEM = generateKeyPairSync('rsa', { modulusLength: 2048 })
  .privateKey.export({ type: 'pkcs8', format: 'pem' })
  .toString();
const EC_PAIR = generateKeyPairSync('ec', { namedCurve: 'prime256v1' });
const SEC1_PEM = EC_PAIR.privateKey.export({ type: 'sec1', format: 'pem' }).toString();
const ENCRYPTED_PEM = EC_PAIR.privateKey
  .export({ type: 'pkcs8', format: 'pem', cipher: 'aes-256-cbc', passphrase: 'synthetic' })
  .toString();
const GOOD = { key_p8: PEM, key_id: 'ABC123DEFG', team_id: 'TEAM123456' };
const TOKEN = 'cd'.repeat(32);
const target = (id = 'd1', token = TOKEN): PushTarget => ({
  id,
  platform: 'ios',
  provider: 'apns',
  environment: 'sandbox',
  token,
});

type Outcome = { result: 'sent' | 'invalid_token' | 'failed'; keyRejected: boolean };

function setup(
  options: {
    env?: NodeJS.ProcessEnv;
    targets?: PushTarget[];
    outcomes?: Outcome[];
    now?: () => number;
  } = {},
) {
  const dir = mkdtempSync(join(tmpdir(), 'apns-channel-'));
  const targets = options.targets ?? [];
  const dropped: PushTarget[] = [];
  const sent: unknown[] = [];
  const outcomes = options.outcomes ?? [];
  const sender: ApnsLikeSender = {
    send: jest.fn(() => Promise.resolve('sent' as const)),
    probe: jest.fn((t, n) => {
      sent.push(n);
      return Promise.resolve(
        outcomes.shift() ?? { result: 'sent' as const, keyRejected: false },
      );
    }),
    close: jest.fn(),
  };
  const createSender = jest.fn(() => sender);
  const devices = {
    pushTargets: () => targets,
    isPushTargetCurrent: () => true,
    dropPushToken: (t: PushTarget) => dropped.push(t),
  };
  const channel = new ApnsChannel(devices as never, {
    dir,
    env: options.env ?? {},
    createSender,
    now: options.now,
  });
  return { channel, dir, sender, createSender, dropped, sent, targets };
}

describe('ApnsChannel: status and storage', () => {
  it('is not configured at first and reports the device count', () => {
    const { channel } = setup({ targets: [target()] });
    expect(channel.status()).toEqual({
      configured: false,
      source: null,
      devices: 1,
    });
    expect(channel.configured).toBe(false);
  });

  it('configure stores a 0600 file, opens the channel and never echoes the key', () => {
    const { channel, dir } = setup();
    const changed = jest.fn();
    channel.onChange(changed);
    const status = channel.configure(GOOD);
    expect(status).toEqual({ configured: true, source: 'settings', devices: 0 });
    expect(JSON.stringify(status)).not.toContain('PRIVATE');
    expect(statSync(join(dir, 'apns.json')).mode & 0o777).toBe(0o600);
    expect(channel.configured).toBe(true);
    expect(channel.fromSettings).toBe(true);
    expect(changed).toHaveBeenCalledTimes(1);
  });

  it('survives a restart (reads the file again)', () => {
    const { channel, dir } = setup();
    channel.configure(GOOD);
    const again = new ApnsChannel({ pushTargets: () => [] } as never, {
      dir,
      env: {},
      createSender: () => ({}) as ApnsLikeSender,
    });
    expect(again.status().configured).toBe(true);
  });

  it('clear removes the file and closes the old sender', () => {
    const { channel, dir, sender } = setup();
    channel.configure(GOOD);
    const changed = jest.fn();
    channel.onChange(changed);
    channel.clear();
    expect(existsSync(join(dir, 'apns.json'))).toBe(false);
    expect(channel.status().configured).toBe(false);
    expect(sender.close).toHaveBeenCalled();
    expect(changed).toHaveBeenCalled();
  });

  it.each([
    ['not an object', 'x'],
    ['missing key', { ...GOOD, key_p8: undefined }],
    ['garbage key', { ...GOOD, key_p8: 'not a key' }],
    ['rsa key', { ...GOOD, key_p8: RSA_PEM }],
    ['sec1 (EC PRIVATE KEY) key', { ...GOOD, key_p8: SEC1_PEM }],
    ['encrypted key', { ...GOOD, key_p8: ENCRYPTED_PEM }],
    ['short key id', { ...GOOD, key_id: 'ABC' }],
    ['symbol in team id', { ...GOOD, team_id: 'TEAM12345!' }],
  ])('rejects %s with a Turkish 400 and no file', (_name, body) => {
    const { channel, dir } = setup();
    let error: { status?: number; message?: string } = {};
    try {
      channel.configure(body);
    } catch (e) {
      error = e as typeof error;
    }
    expect(error.status).toBe(400);
    expect(error.message).toMatch(/[ğüşıöçĞÜŞİÖÇ]|geçersiz|biçim/i);
    expect(error.message).not.toContain('not a key');
    expect(existsSync(join(dir, 'apns.json'))).toBe(false);
  });

  it('tells a SEC1 or encrypted key to pick the .p8 file from Apple', () => {
    for (const key_p8 of [SEC1_PEM, ENCRYPTED_PEM]) {
      const { channel } = setup();
      expect(() => channel.configure({ ...GOOD, key_p8 })).toThrow(
        'Apple’dan indirdiğin .p8 dosyasını seç',
      );
    }
  });

  it('refuses a symlink target and does not follow it', () => {
    const { channel, dir } = setup();
    const outside = join(mkdtempSync(join(tmpdir(), 'apns-out-')), 'x');
    writeFileSync(outside, 'keep');
    symlinkSync(outside, join(dir, 'apns.json'));
    expect(() => channel.configure(GOOD)).toThrow();
    expect(readFileSync(outside, 'utf8')).toBe('keep');
  });

  it('a file open to others turns the channel off', () => {
    const { channel, dir } = setup();
    channel.configure(GOOD);
    chmodSync(join(dir, 'apns.json'), 0o644);
    const again = new ApnsChannel({ pushTargets: () => [] } as never, {
      dir,
      env: {},
      createSender: () => ({}) as ApnsLikeSender,
    });
    expect(again.status().configured).toBe(false);
  });
});

describe('ApnsChannel: environment wins', () => {
  const env = { AMADEUS_APNS_KEY_PATH: '/nonexistent/k.p8' };

  it('env present: source env, broken when the env setup is bad, PUT/DELETE 409', () => {
    const { channel } = setup({ env });
    const status = channel.status();
    expect(status).toMatchObject({ configured: true, source: 'env', broken: true });
    expect((status as { reason: string }).reason).toBeTruthy();
    expect(channel.configured).toBe(false);
    for (const call of [() => channel.configure(GOOD), () => channel.clear()]) {
      try {
        call();
        throw new Error('no throw');
      } catch (e) {
        expect((e as { status?: number }).status).toBe(409);
      }
    }
  });

  it('env from a good key file: source env and not auto-enabled', () => {
    const dir = mkdtempSync(join(tmpdir(), 'apns-env-'));
    const keyPath = join(dir, 'k.p8');
    writeFileSync(keyPath, PEM, { mode: 0o600 });
    const { channel } = setup({
      env: {
        AMADEUS_APNS_KEY_PATH: keyPath,
        AMADEUS_APNS_KEY_ID: 'ABC123DEFG',
        AMADEUS_APNS_TEAM_ID: 'TEAM123456',
      },
    });
    expect(channel.status()).toMatchObject({ configured: true, source: 'env' });
    expect(channel.configured).toBe(true);
    expect(channel.fromSettings).toBe(false);
  });
});

describe('ApnsChannel: test notification', () => {
  it('no key: Turkish reason, no sender call', async () => {
    const { channel } = setup({ targets: [target()] });
    expect(await channel.test()).toEqual({
      ok: false,
      reason: expect.stringContaining('yapılandırılmadı'),
    });
  });

  it('no phone: Turkish reason', async () => {
    const { channel } = setup();
    channel.configure(GOOD);
    const result = await channel.test();
    expect(result.ok).toBe(false);
    expect(result.reason).toContain('telefon');
  });

  it('sends the fixed text to every phone and counts them', async () => {
    const { channel, sent } = setup({
      targets: [target('a', 'aa'.repeat(32)), target('b', 'bb'.repeat(32))],
    });
    channel.configure(GOOD);
    expect(await channel.test()).toEqual({ ok: true, sent: 2 });
    expect(sent).toHaveLength(2);
    expect(JSON.stringify(sent)).toContain('Amadeus: deneme bildirimi');
  });

  it('key rejected / dead token / network each get their own sentence', async () => {
    const { channel, dropped } = setup({
      targets: [target()],
      outcomes: [
        { result: 'failed', keyRejected: true },
        { result: 'invalid_token', keyRejected: false },
        { result: 'failed', keyRejected: false },
      ],
    });
    channel.configure(GOOD);
    const reasons = [
      (await channel.test()).reason,
      (await channel.test()).reason,
      (await channel.test()).reason,
    ];
    expect(reasons[0]).toContain('anahtar');
    expect(reasons[1]).toContain('yeniden');
    expect(reasons[2]).toContain('ulaşılamadı');
    expect(new Set(reasons).size).toBe(3);
    expect(dropped).toHaveLength(1);
    for (const r of reasons) expect(r).not.toContain(TOKEN);
  });

  it('five an hour, the sixth is 429, then it frees up', async () => {
    let now = 1_000_000;
    const { channel } = setup({ targets: [target()], now: () => now });
    channel.configure(GOOD);
    for (let i = 0; i < 5; i += 1) await channel.test();
    await expect(channel.test()).rejects.toMatchObject({ status: 429 });
    now += 61 * 60_000;
    await expect(channel.test()).resolves.toMatchObject({ ok: true });
  });

  it('five key rejections in a row mark it broken; a success revives it', async () => {
    const rejected: Outcome = { result: 'failed', keyRejected: true };
    let now = 1_000_000;
    const { channel } = setup({
      targets: [target()],
      outcomes: [rejected, rejected, rejected, rejected, rejected],
      now: () => now,
    });
    channel.configure(GOOD);
    for (let i = 0; i < 5; i += 1) await channel.test();
    expect(channel.status()).toMatchObject({ broken: true });
    expect(channel.configured).toBe(false);
    now += 61 * 60_000; // the hourly test budget is not what is under test
    await channel.test(); // default outcome is sent
    expect(channel.status()).not.toHaveProperty('broken');
    expect(channel.configured).toBe(true);
  });
});
