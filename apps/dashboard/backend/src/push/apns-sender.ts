import { createPrivateKey, sign, type KeyObject } from 'node:crypto';
import { readFileSync, statSync } from 'node:fs';
import { connect as http2Connect, constants } from 'node:http2';
import { performance } from 'node:perf_hooks';
import {
  UnconfiguredPushSender,
  type PushNotification,
  type PushSendMeta,
  type PushSendResult,
  type PushSender,
  type PushTarget,
} from './push.types';

// H7.3b-1: direct APNs sender over node:http2 + an ES256 provider token from
// node:crypto, no dependency. Nothing here logs or returns the key, the
// provider token or a device token; every failure collapses to a result kind.

export interface ApnsConfig {
  // PKCS#8 PEM of the .p8 key. Secret: never logged, never in an error.
  keyPem: string;
  keyId: string;
  teamId: string;
  topic: string;
  // Set only when AMADEUS_APNS_ENV is given: it then wins over what the
  // device reported. Without it each device's own environment decides.
  environment?: 'production' | 'sandbox';
}

// The slice of ClientHttp2Session the sender uses; tests hand in a fake.
export interface Http2Like {
  request(headers: Record<string, string | number>): Http2StreamLike;
  close(): void;
  destroy(): void;
  unref(): void;
  setTimeout(ms: number, callback?: () => void): void;
  readonly destroyed: boolean;
  on(event: string, listener: (...args: unknown[]) => void): unknown;
}

export interface Http2StreamLike {
  setEncoding(encoding: string): void;
  end(body: string): void;
  close(code?: number): void;
  on(event: string, listener: (...args: unknown[]) => void): unknown;
}

export interface ApnsDeps {
  connect: (authority: string) => Http2Like;
  // Wall clock: only for the token's `iat` claim.
  now: () => number;
  // Monotonic clock: token age, immune to the wall clock being set back.
  monotonic: () => number;
  requestTimeoutMs: number;
  idleMs?: number;
}

const HOSTS = {
  production: 'https://api.push.apple.com',
  sandbox: 'https://api.sandbox.push.apple.com',
} as const;

// Apple asks for a provider token between 20 and 60 minutes old.
const TOKEN_TTL_MS = 50 * 60_000;
const MAX_BODY_CHARS = 4096;
export const DEFAULT_TOPIC = 'app.amadeus.mobile';

const b64url = (value: Buffer | string) =>
  Buffer.from(value).toString('base64url');

// `keyRejected`: Apple refused the provider token itself (wrong key, key id or
// team id), as opposed to a dead device token or a network problem.
export interface ApnsOutcome {
  result: PushSendResult;
  keyRejected: boolean;
}

export class ApnsSender implements PushSender {
  readonly configured = true;
  private readonly key: KeyObject;
  private readonly deps: ApnsDeps;
  private readonly sessions = new Map<string, Http2Like>();
  private jwt?: { value: string; issuedAtMono: number };

  constructor(
    private readonly config: ApnsConfig,
    deps?: Partial<ApnsDeps>,
  ) {
    this.key = createPrivateKey(config.keyPem);
    this.deps = {
      connect: (authority) => http2Connect(authority),
      now: Date.now,
      monotonic: () => performance.now(),
      requestTimeoutMs: 10_000,
      idleMs: 60_000,
      ...deps,
    };
  }

  async send(
    target: PushTarget,
    notification: PushNotification,
    meta?: PushSendMeta,
  ): Promise<PushSendResult> {
    return (await this.probe(target, notification, meta)).result;
  }

  async probe(
    target: PushTarget,
    notification: PushNotification,
    meta?: PushSendMeta,
  ): Promise<ApnsOutcome> {
    try {
      return await this.sendOnce(target, notification, meta);
    } catch {
      // Message text can carry the token or a path; only the kind survives.
      return { result: 'failed', keyRejected: false };
    }
  }

  onModuleDestroy(): void {
    this.close();
  }

  // Idle sessions close themselves; this is for module shutdown.
  close(): void {
    for (const session of this.sessions.values()) session.destroy();
    this.sessions.clear();
  }

  private providerToken(): string {
    const mono = this.deps.monotonic();
    const age = this.jwt ? mono - this.jwt.issuedAtMono : Infinity;
    // A negative age cannot happen on a monotonic clock; treat it as stale.
    if (this.jwt && age >= 0 && age < TOKEN_TTL_MS) return this.jwt.value;
    const now = this.deps.now();
    const header = b64url(
      JSON.stringify({ alg: 'ES256', kid: this.config.keyId }),
    );
    const claims = b64url(
      JSON.stringify({ iss: this.config.teamId, iat: Math.floor(now / 1000) }),
    );
    // ieee-p1363 is the raw r||s form JWT wants (Node defaults to DER).
    const signature = sign('sha256', Buffer.from(`${header}.${claims}`), {
      key: this.key,
      dsaEncoding: 'ieee-p1363',
    });
    const value = `${header}.${claims}.${b64url(signature)}`;
    this.jwt = { value, issuedAtMono: mono };
    return value;
  }

  private session(authority: string): Http2Like {
    const existing = this.sessions.get(authority);
    if (existing && !existing.destroyed) return existing;
    const session = this.deps.connect(authority);
    const drop = () => {
      if (this.sessions.get(authority) === session)
        this.sessions.delete(authority);
    };
    session.on('error', () => {
      drop();
      session.destroy();
    });
    session.on('goaway', () => {
      drop();
      session.close();
    });
    session.on('close', drop);
    session.unref();
    // Idle connections do not stay open for hours.
    session.setTimeout(this.deps.idleMs ?? 60_000, () => session.close());
    this.sessions.set(authority, session);
    return session;
  }

  private sendOnce(
    target: PushTarget,
    notification: PushNotification,
    meta?: PushSendMeta,
  ): Promise<ApnsOutcome> {
    const environment =
      this.config.environment ??
      (target.environment === 'sandbox' ? 'sandbox' : 'production');
    const session = this.session(HOSTS[environment]);
    const headers: Record<string, string | number> = {
      ':method': 'POST',
      ':path': `/3/device/${target.token}`,
      authorization: `bearer ${this.providerToken()}`,
      'apns-topic': this.config.topic,
      'apns-push-type': 'alert',
      'apns-priority': '10',
      'content-type': 'application/json',
    };
    if (meta?.collapseId) headers['apns-collapse-id'] = meta.collapseId;
    const payload = JSON.stringify({
      aps: {
        alert: { title: notification.title, body: notification.body },
        sound: 'default',
      },
      ...notification.data,
    });

    return new Promise<ApnsOutcome>((resolve) => {
      let status = 0;
      let text = '';
      let done = false;
      const request = session.request(headers);
      const finish = (outcome: ApnsOutcome) => {
        if (done) return;
        done = true;
        clearTimeout(timer);
        resolve(outcome);
      };
      const failed: ApnsOutcome = { result: 'failed', keyRejected: false };
      const timer = setTimeout(() => {
        finish(failed);
        request.close(constants.NGHTTP2_CANCEL);
      }, this.deps.requestTimeoutMs);
      timer.unref();
      request.setEncoding('utf8');
      request.on('response', (...args) => {
        const received = args[0] as Record<string, unknown>;
        status = Number(received[':status']);
      });
      request.on('data', (...args) => {
        if (text.length < MAX_BODY_CHARS) text += String(args[0]);
      });
      request.on('end', () => finish(this.classify(status, text)));
      request.on('error', () => finish(failed));
      request.on('close', () =>
        finish(status ? this.classify(status, text) : failed),
      );
      request.end(payload);
    });
  }

  private classify(status: number, text: string): ApnsOutcome {
    const outcome = (
      result: PushSendResult,
      keyRejected = false,
    ): ApnsOutcome => ({ result, keyRejected });
    if (status === 200) return outcome('sent');
    let reason = '';
    try {
      const parsed = JSON.parse(text) as { reason?: unknown };
      if (typeof parsed.reason === 'string') reason = parsed.reason;
    } catch {
      // Body is optional on errors.
    }
    if (status === 410 || reason === 'Unregistered')
      return outcome('invalid_token');
    if (
      status === 400 &&
      (reason === 'BadDeviceToken' || reason === 'DeviceTokenNotForTopic')
    ) {
      return outcome('invalid_token');
    }
    // A token Apple calls expired is renewed on the next send.
    if (reason === 'ExpiredProviderToken') this.jwt = undefined;
    return outcome(
      'failed',
      reason === 'InvalidProviderToken' || reason === 'MissingProviderToken',
    );
  }
}

export type ApnsConfigResult =
  | { kind: 'off' }
  | { kind: 'invalid'; warning: string }
  | { kind: 'ok'; config: ApnsConfig; warnings: string[] };

interface ApnsFs {
  readFileSync: (path: string) => string;
  statSync: (path: string) => { mode: number };
}

const REAL_FS: ApnsFs = {
  readFileSync: (path) => readFileSync(path, 'utf8'),
  statSync: (path) => statSync(path),
};

export const APPLE_ID = /^[A-Za-z0-9]{10}$/;
export const TOPIC = /^[A-Za-z0-9.-]{1,155}$/;

// A .p8 text Node can open as an EC P-256 private key in PKCS#8 form, the form Apple hands out. A SEC1 ("EC PRIVATE
// KEY") or an encrypted key is not a file Apple issued, so it is refused. No file, no network.
export function isApnsKeyPem(pem: string): boolean {
  if (!/^\s*-----BEGIN PRIVATE KEY-----/.test(pem)) return false;
  try {
    const key = createPrivateKey(pem);
    return (
      key.asymmetricKeyType === 'ec' &&
      key.asymmetricKeyDetails?.namedCurve === 'prime256v1'
    );
  } catch {
    return false;
  }
}

// One short Turkish line per problem: names the setting, never its value.
export function loadApnsConfig(
  env: NodeJS.ProcessEnv,
  fs: ApnsFs = REAL_FS,
): ApnsConfigResult {
  const keyPath = (env.AMADEUS_APNS_KEY_PATH ?? '').trim();
  const keyId = (env.AMADEUS_APNS_KEY_ID ?? '').trim();
  const teamId = (env.AMADEUS_APNS_TEAM_ID ?? '').trim();
  if (!keyPath && !keyId && !teamId) return { kind: 'off' };
  const invalid = (why: string): ApnsConfigResult => ({
    kind: 'invalid',
    warning: `APNs kanalı kapalı: ${why}`,
  });

  const missing = [
    ['AMADEUS_APNS_KEY_PATH', keyPath],
    ['AMADEUS_APNS_KEY_ID', keyId],
    ['AMADEUS_APNS_TEAM_ID', teamId],
  ]
    .filter(([, value]) => !value)
    .map(([name]) => name);
  if (missing.length > 0) return invalid(`eksik ayar: ${missing.join(', ')}.`);
  if (!APPLE_ID.test(keyId))
    return invalid('AMADEUS_APNS_KEY_ID biçimi geçersiz.');
  if (!APPLE_ID.test(teamId))
    return invalid('AMADEUS_APNS_TEAM_ID biçimi geçersiz.');
  const topic = (env.AMADEUS_APNS_TOPIC ?? '').trim() || DEFAULT_TOPIC;
  if (!TOPIC.test(topic)) return invalid('AMADEUS_APNS_TOPIC biçimi geçersiz.');
  const rawEnv = (env.AMADEUS_APNS_ENV ?? '').trim().toLowerCase();
  if (rawEnv && rawEnv !== 'production' && rawEnv !== 'sandbox') {
    return invalid('AMADEUS_APNS_ENV production ya da sandbox olmalı.');
  }

  const warnings: string[] = [];
  let keyPem: string;
  try {
    keyPem = fs.readFileSync(keyPath);
    const key = createPrivateKey(keyPem);
    if (
      key.asymmetricKeyType !== 'ec' ||
      key.asymmetricKeyDetails?.namedCurve !== 'prime256v1'
    ) {
      return invalid(
        'AMADEUS_APNS_KEY_PATH bir ES256 (.p8) anahtarı göstermiyor.',
      );
    }
  } catch {
    return invalid(
      'AMADEUS_APNS_KEY_PATH okunamadı ya da geçerli bir .p8 anahtarı değil.',
    );
  }
  try {
    if ((fs.statSync(keyPath).mode & 0o077) !== 0) {
      warnings.push(
        'APNs anahtar dosyasının izinleri geniş; yalnız sahibi okuyabilsin (chmod 600).',
      );
    }
  } catch {
    // Permission check is advisory.
  }
  return {
    kind: 'ok',
    warnings,
    config: {
      keyPem,
      keyId,
      teamId,
      topic,
      environment: rawEnv ? (rawEnv as 'production' | 'sandbox') : undefined,
    },
  };
}

export function createPushSender(
  env: NodeJS.ProcessEnv,
  logger: { warn: (message: string) => void },
  fs?: ApnsFs,
): PushSender {
  const loaded = loadApnsConfig(env, fs);
  if (loaded.kind === 'off') return new UnconfiguredPushSender();
  if (loaded.kind === 'invalid') {
    logger.warn(loaded.warning);
    return new UnconfiguredPushSender();
  }
  for (const warning of loaded.warnings) logger.warn(warning);
  return new ApnsSender(loaded.config);
}
