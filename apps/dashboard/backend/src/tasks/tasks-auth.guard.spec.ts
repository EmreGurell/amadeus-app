import {
  ExecutionContext,
  Logger,
  UnauthorizedException,
} from '@nestjs/common';
import { Reflector } from '@nestjs/core';
import { createDb, type DrizzleDb } from '../db/client';
import { users } from '../db/schema';
import { AuthService } from '../auth/auth.service';
import type { AuthenticatedRequest } from '../devices/auth-identity';
import { REVIEWER_ROUTE } from '../devices/auth-identity';
import { DevicesService } from '../devices/devices.service';
import { TasksAuthGuard } from './tasks-auth.guard';

describe('TasksAuthGuard', () => {
  const legacyToken = 'legacy-secret';
  let reflector: { getAllAndOverride: jest.Mock };
  let db: DrizzleDb;
  let devices: DevicesService;
  let auth: AuthService;
  let guard: TasksAuthGuard;

  beforeEach(() => {
    process.env.AMADEUS_TASKS_TOKEN = legacyToken;
    delete process.env.AMADEUS_LEGACY_TOKEN;
    delete process.env.AMADEUS_REVIEWER_TOKEN;
    reflector = { getAllAndOverride: jest.fn().mockReturnValue(false) };
    db = createDb(':memory:');
    devices = new DevicesService(db);
    auth = new AuthService(db);
    guard = new TasksAuthGuard(
      reflector as unknown as Reflector,
      devices,
      auth,
    );
  });

  afterEach(() => {
    delete process.env.AMADEUS_TASKS_TOKEN;
    delete process.env.AMADEUS_LEGACY_TOKEN;
    delete process.env.AMADEUS_REVIEWER_TOKEN;
    jest.restoreAllMocks();
  });

  function context(bearer?: string) {
    const request = {
      headers: bearer ? { authorization: `Bearer ${bearer}` } : {},
    } as AuthenticatedRequest;
    const execution = {
      switchToHttp: () => ({ getRequest: () => request }),
      getHandler: () => context,
      getClass: () => TasksAuthGuard,
    } as unknown as ExecutionContext;
    return { execution, request };
  }

  function enroll(
    platform: 'ios' | 'android' | 'desktop' | 'cli' | 'other' = 'ios',
  ) {
    const enrollment = devices.createEnrollment();
    return devices.enroll({
      code: enrollment.code,
      name: 'Test phone',
      platform,
    });
  }

  it('accepts and marks the legacy token while logging one warning', () => {
    const warning = jest.spyOn(Logger.prototype, 'warn').mockImplementation();
    const { execution, request } = context(legacyToken);

    expect(guard.canActivate(execution)).toBe(true);
    expect(request.amadeusIdentity).toEqual({
      kind: 'legacy',
      id: 'legacy',
      name: 'legacy',
    });
    expect(warning).toHaveBeenCalledTimes(1);
  });

  it('can explicitly disable only the legacy path', () => {
    process.env.AMADEUS_LEGACY_TOKEN = 'off';
    expect(() => guard.canActivate(context(legacyToken).execution)).toThrow(
      UnauthorizedException,
    );

    const enrolled = enroll();
    const { execution, request } = context(enrolled.token);
    expect(guard.canActivate(execution)).toBe(true);
    expect(request.amadeusIdentity).toMatchObject({
      kind: 'device',
      id: enrolled.device.id,
    });
  });

  it.each([undefined, ''])(
    'requires credentials when the service token is %p',
    (token) => {
      if (token === undefined) delete process.env.AMADEUS_TASKS_TOKEN;
      else process.env.AMADEUS_TASKS_TOKEN = token;
      for (const bearer of [undefined, '', 'unknown']) {
        const { execution, request } = context(bearer);
        expect(() => guard.canActivate(execution)).toThrow(
          UnauthorizedException,
        );
        expect(request.amadeusIdentity).toBeUndefined();
      }
      const enrolled = enroll();
      const live = context(enrolled.token);
      expect(guard.canActivate(live.execution)).toBe(true);
      expect(live.request.amadeusIdentity?.kind).toBe('device');
    },
  );

  it('allows only metadata-marked public routes without credentials', () => {
    delete process.env.AMADEUS_TASKS_TOKEN;
    reflector.getAllAndOverride.mockReturnValue(true);
    expect(guard.canActivate(context().execution)).toBe(true);

    reflector.getAllAndOverride.mockReturnValue(false);
    expect(() => guard.canActivate(context().execution)).toThrow(
      UnauthorizedException,
    );
  });

  it('rejects malformed, unknown, and revoked device tokens', () => {
    expect(() => guard.canActivate(context('amd_broken').execution)).toThrow(
      UnauthorizedException,
    );
    expect(() =>
      guard.canActivate(
        context(`amd_aaaaaaaaaaaaaaaa_${'A'.repeat(43)}`).execution,
      ),
    ).toThrow(UnauthorizedException);

    const enrolled = enroll();
    devices.revoke(enrolled.device.id);
    expect(() => guard.canActivate(context(enrolled.token).execution)).toThrow(
      UnauthorizedException,
    );
  });

  it('allows only the distinct reviewer token or an enrolled device on reviewer routes', () => {
    process.env.AMADEUS_REVIEWER_TOKEN = 'reviewer-secret';
    reflector.getAllAndOverride.mockImplementation(
      (key: string) => key === REVIEWER_ROUTE,
    );

    const { execution, request } = context('reviewer-secret');
    expect(guard.canActivate(execution)).toBe(true);
    expect(request.amadeusIdentity?.kind).toBe('reviewer');
    expect(() => guard.canActivate(context(legacyToken).execution)).toThrow(
      UnauthorizedException,
    );

    const enrolled = enroll();
    const deviceContext = context(enrolled.token);
    expect(guard.canActivate(deviceContext.execution)).toBe(true);
    expect(deviceContext.request.amadeusIdentity).toMatchObject({
      kind: 'device',
      id: enrolled.device.id,
    });

    process.env.AMADEUS_REVIEWER_TOKEN = legacyToken;
    expect(() => guard.canActivate(context(legacyToken).execution)).toThrow(
      UnauthorizedException,
    );
  });

  it.each(['ios', 'android', 'desktop', 'cli'] as const)(
    'accepts a human %s device for review',
    (platform) => {
      reflector.getAllAndOverride.mockImplementation(
        (key: string) => key === REVIEWER_ROUTE,
      );
      const enrolled = enroll(platform);
      expect(guard.canActivate(context(enrolled.token).execution)).toBe(true);
    },
  );

  it('rejects gateway devices for review but preserves ordinary device access', () => {
    const enrolled = enroll('other');
    reflector.getAllAndOverride.mockImplementation(
      (key: string) => key === REVIEWER_ROUTE,
    );
    expect(() => guard.canActivate(context(enrolled.token).execution)).toThrow(
      UnauthorizedException,
    );
    reflector.getAllAndOverride.mockReturnValue(false);
    expect(guard.canActivate(context(enrolled.token).execution)).toBe(true);
  });

  it('accepts only a live canonical owner session for review', () => {
    const created = new Date(Date.now() - 1000);
    const owner = auth.setupWithoutPassword('owner', undefined, created);
    db.insert(users)
      .values({
        id: 'zz-second',
        username: 'second',
        password_hash: '!',
        created_at: created,
        updated_at: created,
      })
      .run();
    // Force a tie whose lexicographic order selects the second fixture instead.
    // The helper and local owner flow both use this same canonical selection.
    const canonical = auth.ownerId()!;
    const nonOwner = canonical === owner.user.id ? 'zz-second' : owner.user.id;
    const ownerSession =
      canonical === owner.user.id
        ? owner
        : auth.loginAsUser(canonical, undefined)!;
    const secondSession = auth.loginAsUser(nonOwner, undefined)!;
    reflector.getAllAndOverride.mockImplementation(
      (key: string) => key === REVIEWER_ROUTE,
    );
    const live = context(ownerSession.token);
    expect(guard.canActivate(live.execution)).toBe(true);
    expect(live.request.amadeusIdentity).toMatchObject({
      kind: 'user',
      id: canonical,
    });
    expect(() =>
      guard.canActivate(context(secondSession.token).execution),
    ).toThrow(UnauthorizedException);
    const expired = auth.loginAsUser(
      canonical,
      undefined,
      new Date(Date.now() - 2 * 86400000),
    )!;
    expect(() => guard.canActivate(context(expired.token).execution)).toThrow(
      UnauthorizedException,
    );
    auth.logout(ownerSession.token);
    expect(() =>
      guard.canActivate(context(ownerSession.token).execution),
    ).toThrow(UnauthorizedException);
  });

  it('revokes reviewer access together with an enrolled device', () => {
    reflector.getAllAndOverride.mockImplementation(
      (key: string) => key === REVIEWER_ROUTE,
    );
    const enrolled = enroll();
    devices.revoke(enrolled.device.id);

    expect(() => guard.canActivate(context(enrolled.token).execution)).toThrow(
      UnauthorizedException,
    );
  });

  it('does not grant a reviewer token access to ordinary routes', () => {
    process.env.AMADEUS_REVIEWER_TOKEN = 'reviewer-secret';
    expect(() =>
      guard.canActivate(context('reviewer-secret').execution),
    ).toThrow(UnauthorizedException);
  });

  it('accepts a user session token as a user identity and rejects a revoked one', () => {
    delete process.env.AMADEUS_TASKS_TOKEN;
    const session = auth.setup({
      username: 'ada',
      password: 'correct horse battery',
      label: 'test',
    });
    const live = context(session.token);
    expect(guard.canActivate(live.execution)).toBe(true);
    expect(live.request.amadeusIdentity).toEqual({
      kind: 'user',
      id: session.user.id,
      name: 'ada',
    });
    auth.logout(session.token);
    expect(() => guard.canActivate(context(session.token).execution)).toThrow(
      UnauthorizedException,
    );
  });
});
