import {
  ConflictException,
  ForbiddenException,
  UnauthorizedException,
} from '@nestjs/common';
import {
  mkdtempSync,
  readFileSync,
  rmSync,
  statSync,
  writeFileSync,
} from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import type { AuthenticatedRequest } from '../devices/auth-identity';
import { createDb, type DrizzleDb } from '../db/client';
import { users } from '../db/schema';
import { AuthService, NO_PASSWORD } from './auth.service';
import { LocalOwnerService } from './local-owner.service';
import { LocalOwnerController } from './provider-auth.controller';

describe('LocalOwnerService', () => {
  let db: DrizzleDb;
  let auth: AuthService;
  let dir: string;
  let keyPath: string;
  let service: LocalOwnerService;
  const t0 = new Date('2026-10-20T10:00:00.000Z');

  beforeEach(() => {
    db = createDb(':memory:');
    auth = new AuthService(db);
    dir = mkdtempSync(join(tmpdir(), 'amadeus-owner-'));
    keyPath = join(dir, 'secrets', 'local-owner.key');
    service = new LocalOwnerService(db, auth, keyPath);
  });
  afterEach(() => {
    db.$client.close();
    rmSync(dir, { recursive: true, force: true });
  });

  const key = () => readFileSync(keyPath, 'utf8').trim();

  it('creates a private key file once and keeps it across restarts', () => {
    service.ownerKey();
    expect(key()).toMatch(/^[A-Za-z0-9_-]{43}$/);
    expect(statSync(keyPath).mode & 0o777).toBe(0o600);
    expect(statSync(join(dir, 'secrets')).mode & 0o777).toBe(0o700);
    const first = key();
    new LocalOwnerService(db, auth, keyPath).ownerKey();
    expect(key()).toBe(first);
  });

  it('tightens loose permissions and replaces a malformed key', () => {
    service.ownerKey();
    const valid = key();
    const { chmodSync } =
      jest.requireActual<typeof import('node:fs')>('node:fs');
    chmodSync(keyPath, 0o644);
    new LocalOwnerService(db, auth, keyPath).ownerKey();
    expect(statSync(keyPath).mode & 0o777).toBe(0o600);
    expect(key()).toBe(valid);
    writeFileSync(keyPath, 'short');
    new LocalOwnerService(db, auth, keyPath).ownerKey();
    expect(key()).not.toBe('short');
  });

  it('first run creates a passwordless owner and signs in; later runs reuse it', () => {
    service.ownerKey();
    const first = service.session(key(), 'Amadeus desktop', t0);
    const rows = db.select().from(users).all();
    expect(rows).toHaveLength(1);
    expect(rows[0].password_hash).toBe(NO_PASSWORD);
    expect(rows[0].username).toBe('amadeus');
    expect(auth.authenticateSessionToken(first.token, t0)?.id).toBe(
      first.user.id,
    );
    const second = service.session(key(), undefined, t0);
    expect(second.user.id).toBe(first.user.id);
    expect(db.select().from(users).all()).toHaveLength(1);
  });

  it('signs in as the oldest account when one already exists', () => {
    const existing = auth.setup(
      { username: 'owner', password: 'correct horse battery' },
      t0,
    );
    service.ownerKey();
    expect(service.session(key(), undefined, t0).user).toEqual(existing.user);
  });

  it.each([undefined, '', 'x'.repeat(43), 42])(
    'rejects a wrong key %p',
    (presented) => {
      service.ownerKey();
      expect(() => service.session(presented, undefined, t0)).toThrow(
        UnauthorizedException,
      );
      expect(db.select().from(users).all()).toEqual([]);
    },
  );

  it('the route answers only direct loopback requests', () => {
    const owner = { session: jest.fn() };
    const controller = new LocalOwnerController(
      owner as unknown as LocalOwnerService,
    );
    const req = (remoteAddress: string, headers: Record<string, string> = {}) =>
      ({
        socket: { remoteAddress },
        headers,
      }) as unknown as AuthenticatedRequest;
    expect(() => controller.session({ key: 'k' }, req('192.0.2.1'))).toThrow(
      ForbiddenException,
    );
    expect(() =>
      controller.session(
        { key: 'k' },
        req('127.0.0.1', { 'x-forwarded-for': '1.1.1.1' }),
      ),
    ).toThrow(ForbiddenException);
    controller.session({ key: 'k', label: 'Amadeus desktop' }, req('::1'));
    expect(owner.session).toHaveBeenCalledWith('k', 'Amadeus desktop');
  });

  it('rename keeps the account and refuses a taken name', () => {
    const first = auth.setup(
      { username: 'owner', password: 'correct horse battery' },
      t0,
    );
    expect(auth.rename(first.user.id, ' Ada ').username).toBe('ada');
    expect(auth.authenticateSessionToken(first.token, t0)?.name).toBe('ada');
    db.insert(users)
      .values({
        id: 'other',
        username: 'other',
        password_hash: NO_PASSWORD,
        created_at: t0,
        updated_at: t0,
      })
      .run();
    expect(() => auth.rename(first.user.id, 'other')).toThrow(
      ConflictException,
    );
  });
});
