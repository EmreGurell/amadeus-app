import {
  BadRequestException,
  ForbiddenException,
  UnauthorizedException,
} from '@nestjs/common';
import type { Request, Response } from 'express';
import { createDb, type DrizzleDb } from '../db/client';
import { AuthService } from './auth.service';
import { OAuthSignInService } from './oauth-sign-in.service';
import { NativeSignInController } from './native-sign-in.controller';
import {
  loopbackRedirect,
  NativeSignInService,
  s256,
} from './native-sign-in.service';

describe('NativeSignInService', () => {
  let db: DrizzleDb;
  let auth: AuthService;
  let native: NativeSignInService;
  const t0 = new Date('2026-10-21T10:00:00.000Z');
  const password = 'correct horse battery';
  const verifier = 'v'.repeat(64);
  const request = (overrides: Record<string, unknown> = {}) => ({
    code_challenge: s256(verifier),
    code_challenge_method: 'S256',
    redirect_uri: 'http://127.0.0.1:53111/cb',
    state: 'st',
    ...overrides,
  });

  beforeEach(() => {
    db = createDb(':memory:');
    auth = new AuthService(db);
    auth.setup({ username: 'owner', password }, t0);
    native = new NativeSignInService(auth);
  });
  afterEach(() => db.$client.close());

  const signIn = () => {
    const handle = native.authorize(request(), t0.getTime());
    const redirect = new URL(
      native.password(handle, { username: 'owner', password }, t0),
    );
    return { handle, redirect, code: redirect.searchParams.get('code')! };
  };

  it('signs in through the browser and hands the session to the verifier holder', () => {
    const { handle, redirect, code } = signIn();
    expect(redirect.origin + redirect.pathname).toBe(
      'http://127.0.0.1:53111/cb',
    );
    expect(redirect.searchParams.get('state')).toBe('st');
    expect(native.isPending(handle, t0.getTime())).toBe(false);
    const session = native.redeem(code, verifier, 'Amadeus desktop', t0);
    expect(auth.authenticateSessionToken(session.token, t0)?.name).toBe(
      'owner',
    );
  });

  it('keeps the authorization through a wrong password', () => {
    const handle = native.authorize(request(), t0.getTime());
    expect(() =>
      native.password(
        handle,
        { username: 'owner', password: 'wrong one here' },
        t0,
      ),
    ).toThrow(UnauthorizedException);
    expect(native.isPending(handle, t0.getTime())).toBe(true);
  });

  it('a code is single use, even when the verifier was wrong', () => {
    const { code } = signIn();
    expect(() => native.redeem(code, 'w'.repeat(64), undefined, t0)).toThrow(
      BadRequestException,
    );
    expect(() => native.redeem(code, verifier, undefined, t0)).toThrow(
      BadRequestException,
    );
  });

  it('codes and authorizations expire', () => {
    const { code } = signIn();
    expect(() =>
      native.redeem(
        code,
        verifier,
        undefined,
        new Date(t0.getTime() + 121_000),
      ),
    ).toThrow(BadRequestException);
    const handle = native.authorize(request(), t0.getTime());
    const late = new Date(t0.getTime() + 601_000);
    expect(native.isPending(handle, late.getTime())).toBe(false);
    expect(() =>
      native.password(handle, { username: 'owner', password }, late),
    ).toThrow(BadRequestException);
  });

  it('refuses a missing or unknown authorization', () => {
    expect(() =>
      native.password(undefined, { username: 'owner', password }, t0),
    ).toThrow(BadRequestException);
    expect(() => native.redeem('nope', verifier, undefined, t0)).toThrow(
      BadRequestException,
    );
  });

  it.each([
    { code_challenge_method: 'plain' },
    { code_challenge: 'short' },
    { redirect_uri: 'http://localhost:5/cb' },
    { state: 'x'.repeat(513) },
  ])('rejects a bad authorize request %p', (overrides) => {
    expect(() => native.authorize(request(overrides), t0.getTime())).toThrow(
      BadRequestException,
    );
  });

  it('drops the oldest pending sign-in when full instead of refusing new ones', () => {
    const first = native.authorize(request(), t0.getTime());
    for (let i = 0; i < 64; i += 1) native.authorize(request(), t0.getTime());
    expect(native.isPending(first, t0.getTime())).toBe(false);
    const latest = native.authorize(request(), t0.getTime());
    expect(native.isPending(latest, t0.getTime())).toBe(true);
  });

  it.each([
    ['http://127.0.0.1:5/cb', 'http://127.0.0.1:5/cb'],
    ['http://127.0.0.1:5', 'http://127.0.0.1:5/'],
    ['http://[::1]:5/', 'http://[::1]:5/'],
  ])('accepts loopback redirect %s', (raw, canonical) => {
    expect(loopbackRedirect(raw)).toBe(canonical);
  });

  it.each([
    'http://localhost:5/cb',
    'http://127.0.0.1/cb',
    'https://127.0.0.1:5/cb',
    'http://127.0.0.1:5/cb#x',
    'http://127.0.0.1:5/cb?x=1',
    'http://u@127.0.0.1:5/cb',
    'http://127.1:5/cb',
    'http://127.0.0.1:5/a/../cb',
    'http://127.0.0.1:5\\@evil.test/',
    'http://10.0.0.1:5/cb',
    42,
  ])('rejects redirect %p', (raw) => {
    expect(() => loopbackRedirect(raw)).toThrow(BadRequestException);
  });
});

describe('NativeSignInController', () => {
  const native = {
    password: jest.fn().mockReturnValue('http://127.0.0.1:5/cb?code=c'),
  };
  const controller = new NativeSignInController(
    native as unknown as NativeSignInService,
    { providers: () => [] } as unknown as OAuthSignInService,
  );
  const setHeader = jest.fn();
  const res = () => ({ setHeader }) as unknown as Response;
  const req = (headers: Record<string, string>) =>
    ({ headers, secure: false }) as unknown as Request;

  it('refuses a cross-origin password post and reads the cookie otherwise', () => {
    expect(() =>
      controller.password(
        {},
        req({ host: 'srv.test', origin: 'https://evil.test' }),
        res(),
      ),
    ).toThrow(ForbiddenException);
    setHeader.mockClear();
    const response = res();
    expect(
      controller.password(
        { username: 'owner' },
        req({
          host: 'srv.test',
          origin: 'http://srv.test',
          cookie: 'other=1; amadeus_native=h=1',
        }),
        response,
      ),
    ).toEqual({ redirect: 'http://127.0.0.1:5/cb?code=c' });
    expect(native.password).toHaveBeenCalledWith('h=1', { username: 'owner' });
    expect(setHeader).toHaveBeenCalledWith(
      'Set-Cookie',
      expect.stringContaining('amadeus_native=; Path=/auth/native; Max-Age=0'),
    );
  });

  it('over HTTPS sets and reads only the __Host- cookie', () => {
    setHeader.mockClear();
    native.password.mockClear();
    const https = (headers: Record<string, string>) =>
      ({
        headers: { ...headers, 'x-forwarded-proto': 'https' },
        secure: false,
      }) as unknown as Request;
    // The bare cookie is not the one this server set over HTTPS: ignored.
    controller.password(
      { username: 'owner' },
      https({
        host: 'srv.test',
        origin: 'https://srv.test',
        cookie: 'amadeus_native=planted',
      }),
      res(),
    );
    expect(native.password).toHaveBeenLastCalledWith(undefined, {
      username: 'owner',
    });
    controller.password(
      { username: 'owner' },
      https({
        host: 'srv.test',
        origin: 'https://srv.test',
        cookie: 'amadeus_native=planted; __Host-amadeus_native=h2',
      }),
      res(),
    );
    expect(native.password).toHaveBeenLastCalledWith('h2', {
      username: 'owner',
    });
    const header = String(setHeader.mock.calls.at(-1)?.[1]);
    expect(header).toBe(
      '__Host-amadeus_native=; Path=/; Max-Age=0; HttpOnly; SameSite=Strict; Secure',
    );
    expect(header).not.toContain('Domain');
  });
});
