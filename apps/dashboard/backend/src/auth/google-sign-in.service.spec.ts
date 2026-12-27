import {
  BadRequestException,
  ConflictException,
  ForbiddenException,
  UnauthorizedException,
} from '@nestjs/common';
import { generateKeyPairSync, sign, type KeyObject } from 'node:crypto';
import type { AuthenticatedRequest } from '../devices/auth-identity';
import { createDb, type DrizzleDb } from '../db/client';
import { userIdentities, users } from '../db/schema';
import { AuthService, NO_PASSWORD } from './auth.service';
import { GoogleSignInService } from './google-sign-in.service';
import { GoogleAuthController } from './provider-auth.controller';

const CLIENT = '123456789-abcdefgh12345678.apps.googleusercontent.com';
const t0 = Date.parse('2026-10-20T10:00:00.000Z');

function keyPair(kid: string) {
  const { privateKey, publicKey } = generateKeyPairSync('rsa', {
    modulusLength: 2048,
  });
  return {
    kid,
    privateKey,
    jwk: {
      ...publicKey.export({ format: 'jwk' }),
      kid,
      alg: 'RS256',
      use: 'sig',
    },
  };
}

function token(
  key: { kid: string; privateKey: KeyObject },
  claims: Record<string, unknown> = {},
  header: Record<string, unknown> = {},
) {
  const enc = (value: unknown) =>
    Buffer.from(JSON.stringify(value)).toString('base64url');
  const head = enc({ alg: 'RS256', kid: key.kid, typ: 'JWT', ...header });
  const body = enc({
    iss: 'https://accounts.google.com',
    aud: CLIENT,
    sub: '1098765432',
    iat: t0 / 1000 - 10,
    exp: t0 / 1000 + 3600,
    email: 'private@example.com',
    ...claims,
  });
  const signature = sign(
    'RSA-SHA256',
    Buffer.from(`${head}.${body}`),
    key.privateKey,
  ).toString('base64url');
  return `${head}.${body}.${signature}`;
}

describe('GoogleSignInService', () => {
  let db: DrizzleDb;
  let auth: AuthService;
  let service: GoogleSignInService;
  let certFetches: number;
  let published: object[];
  const google = keyPair('kid-1');
  const password = 'correct horse battery';

  beforeEach(() => {
    db = createDb(':memory:');
    auth = new AuthService(db);
    certFetches = 0;
    published = [google.jwk];
    service = new GoogleSignInService(db, auth, async (url) => {
      expect(url).toBe('https://www.googleapis.com/oauth2/v3/certs');
      certFetches += 1;
      return new Response(JSON.stringify({ keys: published }), {
        headers: { 'cache-control': 'public, max-age=600' },
      });
    });
  });
  afterEach(() => db.$client.close());

  it('refuses tokens until a client id is configured and validates the id shape', async () => {
    await expect(service.verify(token(google), t0)).rejects.toThrow(
      ConflictException,
    );
    expect(() => service.configure('not-a-client')).toThrow(
      BadRequestException,
    );
    service.configure(CLIENT);
    expect(service.clientId()).toBe(CLIENT);
    // Same client again is fine; a different one must not replace it.
    expect(service.configure(CLIENT)).toEqual({ configured: true });
    expect(() =>
      service.configure(
        '999999999-zzzzzzzz12345678.apps.googleusercontent.com',
      ),
    ).toThrow(ConflictException);
    expect(service.clientId()).toBe(CLIENT);
    await expect(service.verify(token(google), t0)).resolves.toEqual({
      subject: '1098765432',
      handle: null,
    });
  });

  it.each([
    [
      'another audience',
      { aud: '999999999-zzzzzzzz12345678.apps.googleusercontent.com' },
      {},
    ],
    ['another issuer', { iss: 'https://evil.example' }, {}],
    ['an expired token', { exp: t0 / 1000 - 120 }, {}],
    ['a token issued in the future', { iat: t0 / 1000 + 600 }, {}],
    ['a non-numeric subject', { sub: 'abc' }, {}],
    ['alg none', {}, { alg: 'none' }],
    ['an unknown key', {}, { kid: 'kid-unknown' }],
  ])('rejects %s', async (_case, claims, header) => {
    service.configure(CLIENT);
    await expect(
      service.verify(token(google, claims, header), t0),
    ).rejects.toThrow(UnauthorizedException);
  });

  it('rejects a token signed by a key Google did not publish and tampered payloads', async () => {
    service.configure(CLIENT);
    const forger = keyPair('kid-1');
    await expect(service.verify(token(forger), t0)).rejects.toThrow(
      UnauthorizedException,
    );
    const [head, , signature] = token(google).split('.');
    const body = Buffer.from(
      JSON.stringify({
        iss: 'https://accounts.google.com',
        aud: CLIENT,
        sub: '1',
        exp: t0 / 1000 + 60,
      }),
    ).toString('base64url');
    await expect(
      service.verify(`${head}.${body}.${signature}`, t0),
    ).rejects.toThrow(UnauthorizedException);
    await expect(service.verify('a.b', t0)).rejects.toThrow(
      UnauthorizedException,
    );
    await expect(service.verify(42, t0)).rejects.toThrow(UnauthorizedException);
  });

  it('caches keys, picks up a rotated key, and does not refetch per forged kid', async () => {
    service.configure(CLIENT);
    await service.verify(token(google), t0);
    await service.verify(token(google), t0 + 1000);
    expect(certFetches).toBe(1);
    for (let i = 0; i < 5; i++) {
      await expect(
        service.verify(token(google, {}, { kid: `forged-${i}` }), t0 + 2000),
      ).rejects.toThrow(UnauthorizedException);
    }
    expect(certFetches).toBe(1);
    const rotated = keyPair('kid-2');
    published = [google.jwk, rotated.jwk];
    await expect(service.verify(token(rotated), t0 + 61_000)).resolves.toEqual(
      expect.objectContaining({ subject: '1098765432' }),
    );
    expect(certFetches).toBe(2);
  });

  it('stops trusting expired keys after a grace period when Google is unreachable', async () => {
    service.configure(CLIENT);
    // A long-lived token, so only the key age can make it fail below.
    const longLived = token(google, { exp: t0 / 1000 + 86_400 });
    await service.verify(longLived, t0);
    published = 'offline' as unknown as object[];
    // Cache TTL 600 s; within the 1 h grace the old key still works.
    await expect(
      service.verify(longLived, t0 + 1_800_000),
    ).resolves.toBeDefined();
    await expect(
      service.verify(longLived, t0 + 600_000 + 3_600_000 + 1),
    ).rejects.toThrow(UnauthorizedException);
  });

  it('concurrent verifications on a cold cache share one key download', async () => {
    service.configure(CLIENT);
    const results = await Promise.all([
      service.verify(token(google), t0),
      service.verify(token(google), t0),
    ]);
    expect(results.map((r) => r.subject)).toEqual(['1098765432', '1098765432']);
    expect(certFetches).toBe(1);
  });

  it('first run: login reports verified, setup creates a passwordless user without storing the email', async () => {
    service.configure(CLIENT);
    await expect(
      service.login(token(google), 'Amadeus desktop', t0),
    ).resolves.toEqual({
      status: 'verified',
      suggested_username: 'amadeus',
    });
    expect(db.select().from(users).all()).toEqual([]);
    const session = await service.setup(
      token(google),
      'Ada',
      'Amadeus desktop',
      t0,
    );
    expect(session.user.username).toBe('ada');
    expect(db.select().from(users).get()!.password_hash).toBe(NO_PASSWORD);
    const rows = db.select().from(userIdentities).all();
    expect(rows).toEqual([
      expect.objectContaining({
        provider: 'google',
        subject: '1098765432',
        handle: null,
      }),
    ]);
    expect(JSON.stringify(rows)).not.toContain('private@example.com');
    await expect(
      service.setup(token(google), 'other', undefined, t0),
    ).rejects.toThrow(ConflictException);
  });

  it('signs in only a linked account; linking is per user and unlinking keeps a way in', async () => {
    service.configure(CLIENT);
    const owner = auth.setup({ username: 'owner', password }, new Date(t0));
    await expect(service.login(token(google), undefined, t0)).resolves.toEqual({
      status: 'not_linked',
    });
    await expect(
      service.link(owner.user.id, token(google), t0),
    ).resolves.toEqual({ status: 'linked' });
    const result = await service.login(token(google), undefined, t0);
    expect(result.status).toBe('signed_in');
    if (result.status !== 'signed_in') throw new Error('unreachable');
    expect(
      auth.authenticateSessionToken(result.session.token, new Date(t0))?.id,
    ).toBe(owner.user.id);

    db.insert(users)
      .values({
        id: 'other',
        username: 'other',
        password_hash: NO_PASSWORD,
        created_at: new Date(t0),
        updated_at: new Date(t0),
      })
      .run();
    await expect(service.link('other', token(google), t0)).resolves.toEqual({
      status: 'linked_elsewhere',
    });

    service.unlink(owner.user.id);
    expect(auth.account(owner.user.id).providers).toEqual([]);
    await expect(service.login(token(google), undefined, t0)).resolves.toEqual({
      status: 'not_linked',
    });
  });
});

describe('Google routes', () => {
  const google = {
    configure: jest.fn(),
    clientId: jest.fn(),
    login: jest.fn(),
    setup: jest.fn(),
    link: jest.fn(),
    unlink: jest.fn(),
  };
  const auth = { setupRequired: jest.fn(() => true), account: jest.fn() };
  const controller = new GoogleAuthController(
    google as unknown as GoogleSignInService,
    auth as unknown as AuthService,
  );
  const req = (
    remoteAddress: string,
    identity?: AuthenticatedRequest['amadeusIdentity'],
    headers: Record<string, string> = {},
  ) =>
    ({
      socket: { remoteAddress },
      headers,
      amadeusIdentity: identity,
    }) as unknown as AuthenticatedRequest;
  const user = { kind: 'user' as const, id: 'u1', name: 'owner' };
  beforeEach(() => jest.clearAllMocks());

  it('status reveals only whether Google is configured', () => {
    google.clientId.mockReturnValue(CLIENT);
    expect(controller.status()).toEqual({ configured: true });
  });

  it('first-run config and setup are loopback-only; config afterwards needs a user session', () => {
    expect(() =>
      controller.setupConfig({ client_id: CLIENT }, req('192.0.2.1')),
    ).toThrow(ForbiddenException);
    expect(() =>
      controller.setup(
        { id_token: 't' },
        req('127.0.0.1', undefined, { 'x-forwarded-for': '1.1.1.1' }),
      ),
    ).toThrow(ForbiddenException);
    controller.setupConfig({ client_id: CLIENT }, req('127.0.0.1'));
    expect(google.configure).toHaveBeenCalledWith(CLIENT);
    auth.setupRequired.mockReturnValue(false);
    expect(() =>
      controller.setupConfig({ client_id: CLIENT }, req('127.0.0.1')),
    ).toThrow(ConflictException);
    expect(() =>
      controller.config({ client_id: CLIENT }, req('127.0.0.1')),
    ).toThrow(ForbiddenException);
    controller.config({ client_id: CLIENT }, req('192.0.2.1', user));
    expect(google.configure).toHaveBeenCalledTimes(2);
  });

  it('link and unlink need a user session', () => {
    expect(() =>
      controller.link(
        { id_token: 't' },
        req('127.0.0.1', { kind: 'device', id: 'd', name: 'd' }),
      ),
    ).toThrow(ForbiddenException);
    controller.link({ id_token: 't' }, req('127.0.0.1', user));
    expect(google.link).toHaveBeenCalledWith('u1', 't');
    expect(() => controller.unlink(req('127.0.0.1'))).toThrow(
      ForbiddenException,
    );
  });
});
