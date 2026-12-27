import { NotFoundException } from '@nestjs/common';
import type { Request, Response as ExpressResponse } from 'express';
import { createDb, type DrizzleDb } from '../db/client';
import { AuditService } from './audit.service';
import { AuthService } from './auth.service';
import { loginPage } from './native-login-page';
import { NativeSignInService, s256 } from './native-sign-in.service';
import {
  loadOAuthSetup,
  publicRedirectUri,
  type OAuthSetup,
} from './oauth-config';
import { OAuthSignInController } from './oauth-sign-in.controller';
import { OAuthSignInError, OAuthSignInService } from './oauth-sign-in.service';
import { linkIdentity } from './provider-identities';

const REDIRECT = 'https://srv.test/auth/callback';
const GOOGLE_ID = '123456-abcdefgh.apps.googleusercontent.com';
const setup: OAuthSetup = {
  redirectUri: REDIRECT,
  warnings: [],
  providers: [
    {
      id: 'google',
      label: 'Google',
      clientId: GOOGLE_ID,
      clientSecret: 'g-secret',
      authorizeUrl: 'https://accounts.google.com/o/oauth2/v2/auth',
      tokenUrl: 'https://oauth2.googleapis.com/token',
      scope: 'openid',
    },
    {
      id: 'github',
      label: 'GitHub',
      clientId: 'gh-client',
      clientSecret: 'gh-secret',
      authorizeUrl: 'https://github.com/login/oauth/authorize',
      tokenUrl: 'https://github.com/login/oauth/access_token',
      scope: null,
    },
  ],
};

describe('OAuth configuration', () => {
  it.each([
    [
      'https://amadeus.example.com',
      'https://amadeus.example.com/auth/callback',
    ],
    [
      'https://amadeus.example.com/',
      'https://amadeus.example.com/auth/callback',
    ],
    ['http://localhost:3200', 'http://localhost:3200/auth/callback'],
    ['http://127.0.0.1:3200', 'http://127.0.0.1:3200/auth/callback'],
  ])('accepts %s', (raw, uri) => expect(publicRedirectUri(raw)).toBe(uri));

  it.each([
    undefined,
    '',
    'http://amadeus.example.com',
    'https://amadeus.example.com/sub',
    'https://amadeus.example.com/?x=1',
    'https://user@amadeus.example.com',
    'ftp://amadeus.example.com',
    'not a url',
  ])('rejects %p', (raw) => expect(publicRedirectUri(raw)).toBeNull());

  it('turns on only providers with an id, a secret and a public URL', () => {
    const env = {
      AMADEUS_PUBLIC_URL: 'https://amadeus.example.com',
      AMADEUS_OAUTH_GOOGLE_CLIENT_ID: GOOGLE_ID,
      AMADEUS_OAUTH_GOOGLE_CLIENT_SECRET: 's',
      AMADEUS_OAUTH_GITHUB_CLIENT_ID: 'only-id',
    } as NodeJS.ProcessEnv;
    const loaded = loadOAuthSetup(env);
    expect(loaded.providers.map((p) => p.id)).toEqual(['google']);
    expect(loaded.warnings.join(' ')).toContain(
      'AMADEUS_OAUTH_GITHUB_CLIENT_SECRET',
    );
    expect(
      loadOAuthSetup({ ...env, AMADEUS_PUBLIC_URL: undefined }).providers,
    ).toEqual([]);
    expect(
      loadOAuthSetup({ ...env, AMADEUS_PUBLIC_URL: 'http://bad.example' })
        .providers,
    ).toEqual([]);
    expect(loadOAuthSetup({} as NodeJS.ProcessEnv)).toEqual({
      redirectUri: null,
      providers: [],
      warnings: [],
    });
  });
});

describe('OAuthSignInService', () => {
  let db: DrizzleDb;
  let audit: AuditService;
  let auth: AuthService;
  let native: NativeSignInService;
  let oauth: OAuthSignInService;
  let calls: { url: string; body: string; headers: Record<string, string> }[];
  let respond: (url: string) => Response;
  let userId: string;
  const t0 = new Date('2026-10-26T10:00:00.000Z');
  const now = t0.getTime();
  const verifier = 'v'.repeat(64);
  const json = (value: unknown, status = 200) =>
    new Response(JSON.stringify(value), { status });
  const idToken = (claims: Record<string, unknown>) =>
    `h.${Buffer.from(JSON.stringify(claims)).toString('base64url')}.s`;

  beforeEach(() => {
    db = createDb(':memory:');
    audit = new AuditService(db);
    auth = new AuthService(db, audit);
    native = new NativeSignInService(auth);
    calls = [];
    respond = () => json({}, 400);
    oauth = new OAuthSignInService(
      db,
      auth,
      native,
      setup,
      async (url, init) => {
        calls.push({
          url,
          body: String(init?.body ?? ''),
          headers: (init?.headers ?? {}) as Record<string, string>,
        });
        return respond(url);
      },
    );
    userId = auth.setup(
      { username: 'owner', password: 'correct horse battery' },
      t0,
    ).user.id;
    linkIdentity(
      db,
      userId,
      'google',
      { subject: 'g-sub-1', handle: null },
      t0,
    );
    linkIdentity(
      db,
      userId,
      'github',
      { subject: '4242', handle: 'someone' },
      t0,
    );
  });
  afterEach(() => db.$client.close());

  const pending = () =>
    native.authorize(
      {
        code_challenge: s256(verifier),
        code_challenge_method: 'S256',
        redirect_uri: 'http://127.0.0.1:53111/cb',
        state: 'st',
      },
      now,
    );
  const begin = (provider = 'google') => {
    const handle = pending();
    const { url, state } = oauth.start(provider, handle, now);
    return { handle, state, url: new URL(url) };
  };
  const googleToken = (
    state: string,
    over: Record<string, unknown> = {},
    nonce?: string,
  ) => {
    const nonceValue =
      nonce ?? new URL(begin.last!.url).searchParams.get('nonce');
    return json({
      id_token: idToken({
        iss: 'https://accounts.google.com',
        aud: GOOGLE_ID,
        sub: 'g-sub-1',
        nonce: nonceValue,
        exp: now / 1000 + 600,
        ...over,
      }),
    });
  };
  // The nonce of the last started flow, for building matching tokens.
  begin.last = undefined as { url: URL } | undefined;
  const start = (provider = 'google') => {
    const flow = begin(provider);
    begin.last = { url: flow.url };
    return flow;
  };

  it('lists the enabled providers and sends the browser to the right place', () => {
    expect(oauth.providers()).toEqual([
      { id: 'google', label: 'Google' },
      { id: 'github', label: 'GitHub' },
    ]);
    const { url } = start('google');
    expect(url.origin + url.pathname).toBe(
      'https://accounts.google.com/o/oauth2/v2/auth',
    );
    expect(url.searchParams.get('client_id')).toBe(GOOGLE_ID);
    expect(url.searchParams.get('redirect_uri')).toBe(REDIRECT);
    expect(url.searchParams.get('response_type')).toBe('code');
    expect(url.searchParams.get('code_challenge_method')).toBe('S256');
    expect(url.searchParams.get('scope')).toBe('openid');
    expect(url.searchParams.get('nonce')).toBeTruthy();
    expect(url.toString()).not.toContain('g-secret');
    const github = start('github').url;
    expect(github.searchParams.get('scope')).toBeNull();
    expect(github.searchParams.get('nonce')).toBeNull();
  });

  it('starts only for a live desktop sign-in and a known provider', () => {
    expect(() => oauth.start('google', 'nope', now)).toThrow(OAuthSignInError);
    expect(() => oauth.start('google', undefined, now)).toThrow(
      OAuthSignInError,
    );
    expect(() => oauth.start('google', pending(), now + 11 * 60_000)).toThrow(
      OAuthSignInError,
    );
    expect(() => oauth.start('gitlab', pending(), now)).toThrow(
      NotFoundException,
    );
  });

  it('signs a linked Google account in: code exchange with PKCE, then the desktop code', async () => {
    const { handle, state, url } = start('google');
    respond = () => googleToken(state);
    const redirect = new URL(
      await oauth.callback({ code: 'auth-code', state }, state, now),
    );
    expect(redirect.origin + redirect.pathname).toBe(
      'http://127.0.0.1:53111/cb',
    );
    expect(redirect.searchParams.get('state')).toBe('st');
    const exchange = new URLSearchParams(calls[0].body);
    expect(calls[0].url).toBe('https://oauth2.googleapis.com/token');
    expect(exchange.get('code')).toBe('auth-code');
    expect(exchange.get('client_secret')).toBe('g-secret');
    expect(exchange.get('redirect_uri')).toBe(REDIRECT);
    expect(s256(exchange.get('code_verifier')!)).toBe(
      url.searchParams.get('code_challenge'),
    );
    expect(native.isPending(handle, now)).toBe(false);
    const session = native.redeem(
      redirect.searchParams.get('code'),
      verifier,
      'Desktop',
      t0,
    );
    expect(auth.authenticateSessionToken(session.token, t0)?.name).toBe(
      'owner',
    );
    expect(audit.list(5).events[0]).toMatchObject({
      kind: 'login.succeeded',
      detail: { method: 'google' },
    });
  });

  it('signs a linked GitHub account in by its numeric id', async () => {
    const { state } = start('github');
    respond = (url) =>
      url.includes('access_token')
        ? json({ access_token: 'gho_x' })
        : json({ id: 4242, login: 'someone' });
    const redirect = new URL(
      await oauth.callback({ code: 'c', state }, state, now),
    );
    expect(redirect.searchParams.get('code')).toBeTruthy();
    expect(calls[1].url).toBe('https://api.github.com/user');
    expect(calls[1].headers.authorization).toBe('Bearer gho_x');
    native.redeem(redirect.searchParams.get('code'), verifier, 'Desktop', t0);
    expect(audit.list(5).events[0].detail).toEqual({ method: 'github' });
  });

  const fails = async (promise: Promise<unknown>, reason: string) => {
    await expect(promise).rejects.toMatchObject({ reason });
  };

  it('refuses a callback whose cookie does not match, and spends the flow', async () => {
    const { state } = start('google');
    respond = () => googleToken(state);
    await fails(oauth.callback({ code: 'c', state }, undefined, now), 'failed');
    await fails(oauth.callback({ code: 'c', state }, state, now), 'expired');
    const second = start('google');
    await fails(
      oauth.callback({ code: 'c', state: second.state }, 'other-cookie', now),
      'failed',
    );
    expect(calls).toHaveLength(0);
  });

  it('refuses an unknown, replayed, malformed or expired state', async () => {
    await fails(
      oauth.callback({ code: 'c', state: 'unknown' }, 'unknown', now),
      'expired',
    );
    await fails(oauth.callback({ code: 'c' }, undefined, now), 'failed');
    await fails(
      oauth.callback({ code: 'c', state: 'x'.repeat(500) }, 'x', now),
      'failed',
    );
    const { state } = start('google');
    await fails(
      oauth.callback({ code: 'c', state }, state, now + 11 * 60_000),
      'expired',
    );
  });

  it('refuses a denied authorization and a code that is not a short string', async () => {
    let flow = start('google');
    await fails(
      oauth.callback(
        { error: 'access_denied', state: flow.state },
        flow.state,
        now,
      ),
      'denied',
    );
    flow = start('google');
    await fails(
      oauth.callback(
        { code: 'x'.repeat(3000), state: flow.state },
        flow.state,
        now,
      ),
      'failed',
    );
    flow = start('google');
    await fails(
      oauth.callback({ code: ['a'], state: flow.state }, flow.state, now),
      'failed',
    );
    expect(calls).toHaveLength(0);
  });

  it.each([
    ['wrong issuer', { iss: 'https://evil.example' }],
    ['wrong audience', { aud: 'someone-else' }],
    ['wrong nonce', { nonce: 'replayed' }],
    ['expired', { exp: 1 }],
    ['no subject', { sub: '' }],
  ])('rejects an ID token with %s', async (_name, over) => {
    const { state } = start('google');
    respond = () => googleToken(state, over);
    await fails(oauth.callback({ code: 'c', state }, state, now), 'failed');
    expect(audit.list(5).events[0]).toMatchObject({
      kind: 'login.failed',
      detail: { method: 'google' },
    });
  });

  it('fails closed when the provider refuses, answers nonsense or times out', async () => {
    for (const answer of [
      () => json({ error: 'invalid_grant' }, 400),
      () => json({}),
      () => new Response('<html>', { status: 200 }),
    ]) {
      const { state } = start('google');
      respond = answer;
      await fails(oauth.callback({ code: 'c', state }, state, now), 'failed');
    }
    const { state } = start('github');
    respond = (url) =>
      url.includes('access_token')
        ? json({ access_token: 't' })
        : json({ id: 'abc' });
    await fails(oauth.callback({ code: 'c', state }, state, now), 'failed');
  });

  it('signs nobody in for an account that is not linked, and creates nothing', async () => {
    const { state } = start('google');
    respond = () => googleToken(state, { sub: 'stranger' });
    await fails(oauth.callback({ code: 'c', state }, state, now), 'not_linked');
    expect(audit.list(5).events[0]).toMatchObject({
      kind: 'login.failed',
      detail: { method: 'google' },
    });
    expect(db.$client.prepare('select count(*) as n from users').get()).toEqual(
      { n: 1 },
    );
  });

  it('does not let the desktop code be taken twice or after the pending sign-in ended', async () => {
    const { handle, state } = start('google');
    respond = () => googleToken(state);
    native.password(
      handle,
      { username: 'owner', password: 'correct horse battery' },
      t0,
    );
    await fails(oauth.callback({ code: 'c', state }, state, now), 'expired');
  });
});

describe('OAuth sign-in pages', () => {
  const service = {
    start: jest.fn(),
    callback: jest.fn(),
  };
  const controller = new OAuthSignInController(
    service as unknown as OAuthSignInService,
  );
  const res = () => {
    const out = {
      headers: {} as Record<string, string>,
      setHeader: jest.fn((k: string, v: string) => ((out.headers[k] = v), out)),
      set: jest.fn(
        (h: Record<string, string>) => (Object.assign(out.headers, h), out),
      ),
      status: jest.fn(() => out),
      send: jest.fn(),
      redirect: jest.fn(),
    };
    return out;
  };
  const req = (headers: Record<string, string> = {}) =>
    ({ headers, secure: false }) as unknown as Request;

  beforeEach(() => jest.clearAllMocks());

  it('starts with a Lax state cookie scoped to the callback', () => {
    service.start.mockReturnValue({
      url: 'https://accounts.example/a',
      state: 'S',
    });
    const out = res();
    controller.start(
      'google',
      req({ cookie: 'amadeus_native=H' }),
      out as unknown as ExpressResponse,
    );
    expect(service.start).toHaveBeenCalledWith('google', 'H');
    expect(out.headers['Set-Cookie']).toBe(
      'amadeus_oauth=S; Path=/auth/callback; Max-Age=600; HttpOnly; SameSite=Lax',
    );
    expect(out.redirect).toHaveBeenCalledWith(
      302,
      'https://accounts.example/a',
    );
  });

  it('uses the __Host- form over HTTPS and clears it on the way back', async () => {
    service.start.mockReturnValue({
      url: 'https://accounts.example/a',
      state: 'S',
    });
    const secure = req({
      'x-forwarded-proto': 'https',
      cookie: '__Host-amadeus_native=H',
    });
    const out = res();
    controller.start('github', secure, out as unknown as ExpressResponse);
    expect(out.headers['Set-Cookie']).toBe(
      '__Host-amadeus_oauth=S; Path=/; Max-Age=600; HttpOnly; SameSite=Lax; Secure',
    );
    service.callback.mockResolvedValue('http://127.0.0.1:5/cb?code=c');
    const back = res();
    await controller.callback(
      { code: 'c', state: 'S' },
      req({
        'x-forwarded-proto': 'https',
        cookie: 'amadeus_oauth=planted; __Host-amadeus_oauth=S',
      }),
      back as unknown as ExpressResponse,
    );
    expect(service.callback).toHaveBeenCalledWith(
      { code: 'c', state: 'S' },
      'S',
    );
    expect(back.headers['Set-Cookie']).toBe(
      '__Host-amadeus_oauth=; Path=/; Max-Age=0; HttpOnly; SameSite=Lax; Secure',
    );
    expect(back.redirect).toHaveBeenCalledWith(
      302,
      'http://127.0.0.1:5/cb?code=c',
    );
    expect(back.headers['Referrer-Policy']).toBe('no-referrer');
  });

  it('answers a failed callback with a plain page, a strict CSP and no detail', async () => {
    service.callback.mockRejectedValue(new OAuthSignInError('not_linked'));
    const out = res();
    await controller.callback(
      { code: 'c', state: 'S' },
      req(),
      out as unknown as ExpressResponse,
    );
    expect(out.status).toHaveBeenCalledWith(403);
    expect(out.headers['Content-Security-Policy']).toContain(
      "default-src 'none'",
    );
    expect(out.headers['Content-Security-Policy']).not.toContain('google');
    const html = String(out.send.mock.calls[0][0]);
    expect(html).toContain('bağlı değil');
    expect(html).not.toContain('<script');
    service.callback.mockRejectedValue(
      new Error('provider said: secret detail'),
    );
    const other = res();
    await controller.callback(
      { code: 'c', state: 'S' },
      req(),
      other as unknown as ExpressResponse,
    );
    expect(String(other.send.mock.calls[0][0])).not.toContain('secret detail');
    service.callback.mockRejectedValue(new OAuthSignInError('expired'));
    const gone = res();
    await controller.callback({}, req(), gone as unknown as ExpressResponse);
    expect(gone.status).toHaveBeenCalledWith(410);
  });

  it('answers a start without a live sign-in with the expired page', () => {
    service.start.mockImplementation(() => {
      throw new OAuthSignInError('expired');
    });
    const out = res();
    controller.start('google', req(), out as unknown as ExpressResponse);
    expect(out.status).toHaveBeenCalledWith(410);
    expect(out.redirect).not.toHaveBeenCalled();
  });

  it('puts only plain links for the enabled providers on the sign-in page', () => {
    const none = loginPage('n');
    expect(none).not.toContain('oauth/');
    const html = loginPage('n', [
      { id: 'google', label: 'Google' },
      { id: 'github', label: '<b>GitHub</b>' },
    ]);
    expect(html).toContain('href="oauth/google/start"');
    expect(html).toContain('&#60;b&#62;GitHub&#60;/b&#62; ile giriş yap');
    expect(html).not.toContain('accounts.google.com');
    expect(html).not.toContain('apis.google.com');
  });
});
