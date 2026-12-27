import { ForbiddenException, UnauthorizedException } from '@nestjs/common';
import { createDb, type DrizzleDb } from '../db/client';
import { authEvents } from '../db/schema';
import { AuditController } from './audit.controller';
import {
  AuditService,
  MAX_AUTH_EVENTS,
  auditContextMiddleware,
  maskPeer,
} from './audit.service';
import { AuthService } from './auth.service';

describe('maskPeer', () => {
  it('keeps no host part of an address', () => {
    expect(maskPeer('127.0.0.1')).toBe('loopback');
    expect(maskPeer('::1')).toBe('loopback');
    expect(maskPeer('::ffff:127.0.0.1')).toBe('loopback');
    expect(maskPeer('203.0.113.77')).toBe('203.0.113.0/24');
    expect(maskPeer('::ffff:198.51.100.9')).toBe('198.51.100.0/24');
    expect(maskPeer('2001:db8:abcd:12:1:2:3:4')).toBe('2001:db8:abcd::/48');
    expect(maskPeer('2001:db8::1')).toBe('2001:db8:0::/48');
    expect(maskPeer(undefined)).toBe('unknown');
    expect(maskPeer('not an address')).toBe('unknown');
  });
});

describe('sign-in audit log', () => {
  let db: DrizzleDb;
  let audit: AuditService;
  let auth: AuthService;
  const t0 = new Date('2026-10-26T10:00:00.000Z');
  const creds = {
    username: 'owner',
    password: 'correct horse battery',
    label: 'Test',
  };
  const kinds = () =>
    audit
      .list(200)
      .events.map((event) => event.kind)
      .reverse();

  beforeEach(() => {
    db = createDb(':memory:');
    audit = new AuditService(db);
    auth = new AuthService(db, audit);
  });
  afterEach(() => db.$client.close());

  it('records setup, login, failures, lockout, refresh replay and logout', () => {
    const first = auth.setup(creds, t0);
    expect(kinds()).toEqual(['account.created', 'login.succeeded']);

    auth.login(creds, t0);
    for (let i = 0; i < 10; i++) {
      expect(() =>
        auth.login({ ...creds, password: 'wrong password!!' }, t0),
      ).toThrow(UnauthorizedException);
    }
    expect(() => auth.login(creds, t0)).toThrow(UnauthorizedException);
    expect(kinds().slice(2)).toEqual([
      'login.succeeded',
      ...Array<string>(10).fill('login.failed'),
      'login.locked',
      'login.blocked',
    ]);

    const refreshed = auth.refresh(first.refresh_token, t0);
    const later = new Date(t0.getTime() + 10 * 60_000);
    expect(() => auth.refresh(first.refresh_token, later)).toThrow(
      UnauthorizedException,
    );
    expect(kinds()).toContain('session.refresh_replayed');
    auth.logout(refreshed.token, later);
    // The session is already revoked by the replay: logging out again records nothing.
    expect(kinds().filter((kind) => kind === 'session.logout')).toHaveLength(0);
  });

  it('records a logout, a rename, a password change and a provider change with the user', () => {
    const session = auth.setup(creds, t0);
    auth.logout(session.token, t0);
    const again = auth.login(creds, t0);
    auth.rename(again.user.id, 'newname', t0);
    auth.setPassword(
      again.user.id,
      { password: 'another long password', current_password: creds.password },
      t0,
    );
    auth.noteProvider(again.user.id, 'github', 'linked');
    auth.noteProvider(again.user.id, 'github', 'unlinked');
    const events = audit.list(200).events.reverse();
    expect(events.map((event) => event.kind)).toEqual([
      'account.created',
      'login.succeeded',
      'session.logout',
      'login.succeeded',
      'account.renamed',
      'password.changed',
      'provider.linked',
      'provider.unlinked',
    ]);
    expect(events[2].session_id).toBe(events[1].session_id);
    expect(events[3].detail).toEqual({ method: 'password' });
    expect(events[6]).toMatchObject({
      user_id: again.user.id,
      detail: { provider: 'github' },
    });
  });

  it('never stores a password, a token or the attempted username', () => {
    const session = auth.setup(creds, t0);
    expect(() =>
      auth.login(
        { username: 'ghost-user', password: 'guess guess guess', label: 'x' },
        t0,
      ),
    ).toThrow();
    const dump = JSON.stringify(db.select().from(authEvents).all());
    for (const secret of [
      creds.password,
      'guess guess guess',
      'ghost-user',
      session.token,
      session.refresh_token,
    ]) {
      expect(dump).not.toContain(secret);
    }
    const failed = audit
      .list(10)
      .events.find((event) => event.kind === 'login.failed');
    expect(failed).toMatchObject({ user_id: null });
  });

  it('takes the source from the request and masks it', () => {
    const run = (
      address: string,
      agent: string | undefined,
      next: () => void,
    ) =>
      auditContextMiddleware()(
        {
          socket: { remoteAddress: address },
          headers: agent ? { 'user-agent': agent } : {},
        } as never,
        {} as never,
        next,
      );
    run('203.0.113.77', 'Mozilla/5.0 ' + 'x'.repeat(300), () =>
      audit.record('login.failed', {}, t0),
    );
    run('127.0.0.1', undefined, () => audit.record('login.failed', {}, t0));
    audit.record('password.reset', {}, t0);
    const [cli, loopback, remote] = audit.list(10).events;
    expect(remote.source).toBe('203.0.113.0/24');
    expect(remote.user_agent).toHaveLength(120);
    expect(loopback).toMatchObject({ source: 'loopback', user_agent: null });
    expect(cli).toMatchObject({ source: 'local', kind: 'password.reset' });
  });

  it('pages newest first and keeps only the newest rows', () => {
    for (let i = 0; i < 205; i++)
      audit.record('login.failed', { detail: { n: String(i) } }, t0);
    const first = audit.list(50);
    expect(first.events).toHaveLength(50);
    expect(first.events[0].detail).toEqual({ n: '204' });
    const second = audit.list(50, first.next_before!);
    expect(second.events[0].id).toBe(first.events[49].id - 1);
    expect(audit.list(500).events).toHaveLength(200);
    // Past MAX_AUTH_EVENTS the oldest rows go, one for one, even when the
    // service is rebuilt between inserts (a restart).
    for (let i = 0; i < MAX_AUTH_EVENTS + 50; i++)
      new AuditService(db).record('login.failed', {}, t0);
    expect(db.select().from(authEvents).all()).toHaveLength(MAX_AUTH_EVENTS);
  });

  it('does not fail the sign-in when the log cannot be written', () => {
    db.$client.exec('DROP TABLE auth_events');
    expect(() => auth.setup(creds, t0)).not.toThrow();
  });

  it('is readable by a user session only', () => {
    auth.setup(creds, t0);
    const controller = new AuditController(audit);
    const as = (kind: string) =>
      ({ amadeusIdentity: { kind, id: 'x', name: 'x' } }) as never;
    expect(controller.list({}, as('user')).events.length).toBeGreaterThan(0);
    for (const kind of ['device', 'reviewer', 'legacy']) {
      expect(() => controller.list({}, as(kind))).toThrow(ForbiddenException);
    }
    expect(() => controller.list({ limit: '0' }, as('user'))).toThrow();
    expect(() => controller.list({ before: 'abc' }, as('user'))).toThrow();
  });
});
