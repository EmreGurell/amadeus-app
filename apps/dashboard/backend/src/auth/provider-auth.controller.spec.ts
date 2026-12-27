import { BadRequestException, ForbiddenException } from '@nestjs/common';
import type { AuthenticatedRequest } from '../devices/auth-identity';
import { AuthController } from './auth.controller';
import type { AuthService } from './auth.service';
import type { GithubSignInService } from './github-sign-in.service';
import { ProviderAuthController } from './provider-auth.controller';

describe('provider sign-in routes', () => {
  const github = {
    start: jest.fn(),
    poll: jest.fn(),
    completeSetup: jest.fn(),
    unlink: jest.fn(),
  };
  const auth = {
    account: jest.fn(() => ({
      providers: [{ provider: 'github', handle: 'h' }],
    })),
  };
  const controller = new ProviderAuthController(
    github as unknown as GithubSignInService,
    auth as unknown as AuthService,
  );

  beforeEach(() => jest.clearAllMocks());

  function req(
    remoteAddress: string,
    identity?: AuthenticatedRequest['amadeusIdentity'],
    headers: Record<string, string> = {},
  ) {
    return {
      socket: { remoteAddress },
      headers,
      amadeusIdentity: identity,
    } as unknown as AuthenticatedRequest;
  }
  const user = { kind: 'user' as const, id: 'u1', name: 'owner' };
  const device = { kind: 'device' as const, id: 'd1', name: 'phone' };

  it('first-run start and username confirmation are loopback-only without proxy headers', () => {
    expect(() =>
      controller.start({ intent: 'setup' }, req('192.0.2.1')),
    ).toThrow(ForbiddenException);
    expect(() =>
      controller.start(
        { intent: 'setup' },
        req('127.0.0.1', undefined, { 'x-forwarded-for': '1.2.3.4' }),
      ),
    ).toThrow(ForbiddenException);
    expect(() =>
      controller.setup({ flow_id: 'f', username: 'x' }, req('192.0.2.1')),
    ).toThrow(ForbiddenException);
    expect(github.start).not.toHaveBeenCalled();
    expect(github.completeSetup).not.toHaveBeenCalled();

    controller.start({ intent: 'setup' }, req('127.0.0.1'));
    expect(github.start).toHaveBeenCalledWith('setup');
  });

  it('login start is public and rejects unknown intents', () => {
    controller.start({}, req('192.0.2.1'));
    expect(github.start).toHaveBeenCalledWith('login');
    expect(() =>
      controller.start({ intent: 'link' }, req('127.0.0.1')),
    ).toThrow(BadRequestException);
  });

  it('linking needs a user session, not a device token', () => {
    expect(() => controller.linkStart(req('127.0.0.1', device))).toThrow(
      ForbiddenException,
    );
    expect(() => controller.linkStart(req('127.0.0.1'))).toThrow(
      ForbiddenException,
    );
    controller.linkStart(req('127.0.0.1', user));
    expect(github.start).toHaveBeenCalledWith('link', 'u1');
    controller.linkPoll({ flow_id: 'f' }, req('127.0.0.1', user));
    expect(github.poll).toHaveBeenCalledWith('f', undefined, 'u1');
    expect(() => controller.unlink(req('127.0.0.1', device))).toThrow(
      ForbiddenException,
    );
  });

  it('/auth/me adds only the linked provider names for a user', () => {
    const me = new AuthController(auth as unknown as AuthService);
    expect(me.me(req('127.0.0.1', user))).toEqual({
      ...user,
      linked_providers: ['github'],
    });
    expect(me.me(req('127.0.0.1', device))).toEqual(device);
  });
});
