import { ForbiddenException, UnauthorizedException } from '@nestjs/common';
import type { IncomingHttpHeaders } from 'node:http';
import type { AuthenticatedRequest } from '../devices/auth-identity';
import { AuthController } from './auth.controller';
import { AuthService } from './auth.service';

describe('first-run setup peer restriction', () => {
  const body = { username: 'owner', password: 'test account password' };
  const auth = { setup: jest.fn(), setupRequired: jest.fn(() => true) };
  const controller = new AuthController(auth as unknown as AuthService);

  beforeEach(() => jest.clearAllMocks());

  function peer(remoteAddress?: string, headers: IncomingHttpHeaders = {}) {
    return {
      socket: { remoteAddress },
      ip: '127.0.0.1',
      headers,
    } as unknown as AuthenticatedRequest;
  }

  it.each(['127.0.0.1', '127.10.20.30', '::1', '::ffff:127.0.0.1'])(
    'allows a loopback socket %s',
    (address) => {
      controller.setup(body, peer(address));
      expect(auth.setup).toHaveBeenCalledWith(body);
    },
  );

  it.each([
    undefined,
    '',
    '192.0.2.1',
    '2001:db8::1',
    '::ffff:192.0.2.1',
    'localhost',
    '127.invalid',
  ])(
    'rejects non-loopback or missing socket %p despite spoofed proxy headers',
    (address) => {
      expect(() =>
        controller.setup(
          body,
          peer(address, {
            'x-forwarded-for': '127.0.0.1',
            'x-real-ip': '::1',
          }),
        ),
      ).toThrow(ForbiddenException);
      expect(auth.setup).not.toHaveBeenCalled();
      expect(controller.status()).toEqual({ setup_required: true });
    },
  );

  describe.each([
    'Forwarded',
    'X-Forwarded-For',
    'X-Forwarded-Host',
    'X-Forwarded-Proto',
    'X-Real-IP',
  ])('proxy header %s', (header) => {
    it.each([
      ['lowercase', header.toLowerCase(), '127.0.0.1'],
      ['uppercase', header.toUpperCase(), ''],
      ['mixed case', header, undefined],
    ])('rejects its presence (%s) even on loopback', (_case, name, value) => {
      const request = peer('127.0.0.1', { [name!]: value });
      expect(() => controller.setup(body, request)).toThrow(ForbiddenException);
      try {
        controller.setup(body, request);
      } catch (error) {
        expect((error as ForbiddenException).getStatus()).toBe(403);
        expect((error as Error).message).toContain('proxy');
        expect((error as Error).message).toContain('auth:create-account');
      }
      expect(auth.setup).not.toHaveBeenCalled();
      expect(controller.status()).toEqual({ setup_required: true });
    });
  });
});

describe('refresh', () => {
  const auth = { refresh: jest.fn(() => ({ token: 'amu_new' })) };
  const controller = new AuthController(auth as unknown as AuthService);

  beforeEach(() => jest.clearAllMocks());

  it('hands a string refresh token to the service', () => {
    expect(controller.refresh({ refresh_token: 'amr_x' })).toEqual({
      token: 'amu_new',
    });
    expect(auth.refresh).toHaveBeenCalledWith('amr_x');
  });

  it.each([undefined, null, {}, { refresh_token: 7 }, { refresh_token: null }])(
    'answers 401 without reaching the service for body %p',
    (body) => {
      expect(() =>
        controller.refresh(body as { refresh_token?: unknown }),
      ).toThrow(UnauthorizedException);
      expect(auth.refresh).not.toHaveBeenCalled();
    },
  );
});
