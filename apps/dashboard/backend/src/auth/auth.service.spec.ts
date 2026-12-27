import {
  BadRequestException,
  ConflictException,
  NotFoundException,
  UnauthorizedException,
} from '@nestjs/common';
import { createDb, type DrizzleDb } from '../db/client';
import { users } from '../db/schema';
import { AuthService, hashPassword, verifyPassword } from './auth.service';

describe('AuthService', () => {
  let db: DrizzleDb;
  let service: AuthService;
  const t0 = new Date('2026-09-17T10:00:00.000Z');
  const creds = {
    username: 'Ada',
    password: 'correct horse battery',
    label: 'Electron',
  };

  beforeEach(() => {
    db = createDb(':memory:');
    service = new AuthService(db);
  });

  afterEach(() => db.$client.close());

  it('local recovery replaces the password and revokes every session of only that user', () => {
    const first = service.setup(creds, t0);
    const second = service.login(creds, t0);
    db.insert(users)
      .values({
        id: 'other-user',
        username: 'other',
        password_hash: db.select().from(users).get()!.password_hash,
        created_at: t0,
        updated_at: t0,
      })
      .run();
    const other = service.login(
      { username: 'other', password: creds.password },
      t0,
    );
    service.resetPassword(' ADA ', 'replacement password', t0);
    expect(service.authenticateSessionToken(first.token, t0)).toBeUndefined();
    expect(service.authenticateSessionToken(second.token, t0)).toBeUndefined();
    expect(service.authenticateSessionToken(other.token, t0)?.id).toBe(
      'other-user',
    );
    expect(() => service.login(creds, t0)).toThrow(UnauthorizedException);
    expect(
      service.login({ username: 'ada', password: 'replacement password' }, t0)
        .user.id,
    ).toBe(first.user.id);
  });

  it('refuses invalid recovery passwords and unknown users without changing credentials or sessions', () => {
    const session = service.setup(creds, t0);
    expect(() => service.resetPassword('ada', 'short', t0)).toThrow(
      BadRequestException,
    );
    expect(() => service.resetPassword('ada', 'x'.repeat(257), t0)).toThrow(
      BadRequestException,
    );
    expect(() =>
      service.resetPassword('unknown', 'replacement password', t0),
    ).toThrow(NotFoundException);
    expect(service.authenticateSessionToken(session.token, t0)?.kind).toBe(
      'user',
    );
    expect(service.login(creds, t0).user.id).toBe(session.user.id);
  });

  it('hashes with scrypt and verifies only the right password', () => {
    const encoded = hashPassword('secret-password-1');
    expect(encoded.startsWith('scrypt$65536$8$1$')).toBe(true);
    expect(verifyPassword('secret-password-1', encoded)).toBe(true);
    expect(verifyPassword('secret-password-2', encoded)).toBe(false);
    expect(verifyPassword('x', 'garbage')).toBe(false);
    expect(hashPassword('same')).not.toBe(hashPassword('same')); // fresh salt
  });

  it('setup is open only until the first user exists and lower-cases the username', () => {
    expect(service.setupRequired()).toBe(true);
    const session = service.setup(creds, t0);
    expect(session.user.username).toBe('ada');
    expect(session.token).toMatch(/^amu_[a-f0-9]{16}_[A-Za-z0-9_-]{43}$/);
    expect(session.expires_at.getTime() - t0.getTime()).toBe(24 * 60 * 60_000);
    expect(session.refresh_expires_at.getTime() - t0.getTime()).toBe(
      30 * 24 * 60 * 60_000,
    );
    expect(session.refresh_token).toMatch(
      /^amr_[a-f0-9]{16}_[A-Za-z0-9_-]{43}$/,
    );
    expect(service.setupRequired()).toBe(false);
    expect(() => service.setup(creds, t0)).toThrow(ConflictException);
  });

  it('validates username and password on setup', () => {
    expect(() =>
      service.setup({ username: 'Bad Name', password: creds.password }, t0),
    ).toThrow(BadRequestException);
    expect(() =>
      service.setup({ username: 'ok', password: 'short' }, t0),
    ).toThrow(BadRequestException);
    expect(service.setupRequired()).toBe(true);
  });

  it('login issues a session for the right password and locks after repeated failures', () => {
    service.setup(creds, t0);
    const session = service.login(
      { username: 'ADA', password: creds.password },
      t0,
    );
    expect(session.user.username).toBe('ada');
    expect(() =>
      service.login({ username: 'ada', password: 'wrong-password-xx' }, t0),
    ).toThrow(UnauthorizedException);
    // Unknown user: same error, no enumeration.
    expect(() =>
      service.login({ username: 'nobody', password: creds.password }, t0),
    ).toThrow(UnauthorizedException);
    for (let i = 0; i < 9; i++) {
      expect(() =>
        service.login({ username: 'ada', password: 'wrong-password-xx' }, t0),
      ).toThrow(UnauthorizedException);
    }
    // 10th failure locked the name: even the right password is refused now.
    expect(() =>
      service.login({ username: 'ada', password: creds.password }, t0),
    ).toThrow(/Çok fazla/);
    const later = new Date(t0.getTime() + 16 * 60_000);
    expect(
      service.login({ username: 'ada', password: creds.password }, later)
        .token,
    ).toBeTruthy();
  });

  it('authenticates live session tokens and refuses revoked, expired or tampered ones', () => {
    service.setup(creds, t0);
    const session = service.login(
      { username: 'ada', password: creds.password },
      t0,
    );
    expect(service.authenticateSessionToken(session.token, t0)).toEqual({
      kind: 'user',
      id: session.user.id,
      name: 'ada',
    });
    const tampered =
      session.token.slice(0, -1) + (session.token.endsWith('a') ? 'b' : 'a');
    expect(service.authenticateSessionToken(tampered, t0)).toBeUndefined();
    expect(
      service.authenticateSessionToken(
        'amd_0000000000000000_' + 'x'.repeat(43),
        t0,
      ),
    ).toBeUndefined();
    const afterExpiry = new Date(session.expires_at.getTime() + 1000);
    expect(
      service.authenticateSessionToken(session.token, afterExpiry),
    ).toBeUndefined();
    service.logout(session.token, t0);
    expect(service.authenticateSessionToken(session.token, t0)).toBeUndefined();
  });

  describe('refresh', () => {
    const hour = 60 * 60_000;
    const day = 24 * hour;

    function signedIn() {
      service.setup(creds, t0);
      return service.login({ username: 'ada', password: creds.password }, t0);
    }

    it('swaps the pair on the same session and retires the old session token', () => {
      const first = signedIn();
      expect(first.expires_at.getTime() - t0.getTime()).toBe(day);
      const later = new Date(t0.getTime() + 2 * day);
      const next = service.refresh(first.refresh_token, later);
      expect(next.token).not.toBe(first.token);
      expect(next.refresh_token).not.toBe(first.refresh_token);
      expect(next.user).toEqual(first.user);
      expect(next.expires_at.getTime() - later.getTime()).toBe(day);
      expect(service.authenticateSessionToken(next.token, later)?.id).toBe(
        first.user.id,
      );
      expect(service.authenticateSessionToken(first.token, t0)).toBeUndefined();
      // The new refresh token works again, and the window slides.
      const again = service.refresh(
        next.refresh_token,
        new Date(later.getTime() + 20 * day),
      );
      expect(service.authenticateSessionToken(again.token, later)).toBeTruthy();
    });

    it('revokes the session when a replaced refresh token comes back after the retry window', () => {
      const first = signedIn();
      const next = service.refresh(first.refresh_token, t0);
      const late = new Date(t0.getTime() + 3 * 60_000);
      expect(() => service.refresh(first.refresh_token, late)).toThrow(
        UnauthorizedException,
      );
      expect(
        service.authenticateSessionToken(next.token, late),
      ).toBeUndefined();
      expect(() => service.refresh(next.refresh_token, late)).toThrow(
        UnauthorizedException,
      );
    });

    it('lets a client that never got the reply retry once, right after the swap', () => {
      const first = signedIn();
      const lost = service.refresh(first.refresh_token, t0);
      const soon = new Date(t0.getTime() + 30_000);
      const retried = service.refresh(first.refresh_token, soon);
      expect(retried.refresh_token).not.toBe(lost.refresh_token);
      expect(
        service.authenticateSessionToken(retried.token, soon),
      ).toBeTruthy();
      // The pair whose reply was lost is dead; the retried one carries on.
      expect(
        service.authenticateSessionToken(lost.token, soon),
      ).toBeUndefined();
      const onward = service.refresh(retried.refresh_token, soon);
      expect(service.authenticateSessionToken(onward.token, soon)).toBeTruthy();
      // The window is counted from the first swap and does not stretch.
      const after = new Date(t0.getTime() + 3 * 60_000);
      expect(() => service.refresh(first.refresh_token, after)).toThrow(
        UnauthorizedException,
      );
    });

    it('refuses expired, tampered, foreign and revoked refresh tokens alike', () => {
      const first = signedIn();
      const bad = [
        first.token,
        'amr_' + first.refresh_token.slice(4, 20) + '_' + 'x'.repeat(43),
        first.refresh_token.slice(0, -1) +
          (first.refresh_token.endsWith('a') ? 'b' : 'a'),
        'amr_0000000000000000_' + 'x'.repeat(43),
        '',
      ];
      for (const token of bad) {
        expect(() => service.refresh(token, t0)).toThrow(UnauthorizedException);
      }
      expect(() =>
        service.refresh(
          first.refresh_token,
          new Date(first.refresh_expires_at.getTime() + 1000),
        ),
      ).toThrow(UnauthorizedException);
      service.logout(first.token, t0);
      expect(() => service.refresh(first.refresh_token, t0)).toThrow(
        UnauthorizedException,
      );
    });

    it('leaves a session from before refresh tokens to run out', () => {
      const old = signedIn();
      db.$client
        .prepare(
          'UPDATE user_sessions SET refresh_hash = NULL, refresh_expires_at = NULL',
        )
        .run();
      expect(() => service.refresh(old.refresh_token, t0)).toThrow(
        UnauthorizedException,
      );
      expect(service.authenticateSessionToken(old.token, t0)).toBeTruthy();
    });
  });

  it('rejects non-string credentials with a 400 and keeps the failure map bounded', () => {
    service.setup(creds, t0);
    expect(() =>
      service.login(
        { username: { x: 1 } as unknown as string, password: 'p' },
        t0,
      ),
    ).toThrow(BadRequestException);
    expect(() =>
      service.setup({ username: 'ok', password: 123 as unknown as string }, t0),
    ).toThrow(ConflictException); // setup already done wins, but no crash
    for (let i = 0; i < 1200; i++) {
      expect(() =>
        service.login(
          { username: `ghost-${i}`, password: 'wrong-password-xx' },
          t0,
        ),
      ).toThrow(UnauthorizedException);
    }
    expect(
      (service as unknown as { failures: Map<string, unknown> }).failures.size,
    ).toBeLessThanOrEqual(1000);
  });

  it('eviction under pressure never unlocks an actively locked username', () => {
    service.setup(creds, t0);
    // Lock the victim first so it is the OLDEST entry in the map.
    for (let i = 0; i < 10; i++) {
      expect(() =>
        service.login({ username: 'ada', password: 'wrong-password-xx' }, t0),
      ).toThrow(UnauthorizedException);
    }
    for (let i = 0; i < 1500; i++) {
      expect(() =>
        service.login(
          { username: `flood-${i}`, password: 'wrong-password-xx' },
          t0,
        ),
      ).toThrow(UnauthorizedException);
    }
    // Still locked: even the right password is refused inside the window.
    expect(() =>
      service.login({ username: 'ada', password: creds.password }, t0),
    ).toThrow(/Çok fazla/);
    expect(
      (service as unknown as { failures: Map<string, unknown> }).failures.size,
    ).toBeLessThanOrEqual(1000);
  });
});
