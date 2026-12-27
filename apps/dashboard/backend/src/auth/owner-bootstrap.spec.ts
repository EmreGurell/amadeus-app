import { Logger } from '@nestjs/common';
import { createDb, type DrizzleDb } from '../db/client';
import { users } from '../db/schema';
import { hashFromInput } from '../cli/hash-password';
import { AuthService, hashPassword, isPasswordHash } from './auth.service';
import { bootstrapOwnerFromEnv } from './owner-bootstrap';

describe('bootstrapOwnerFromEnv', () => {
  let db: DrizzleDb;
  let auth: AuthService;
  let warn: jest.SpyInstance;
  const t0 = new Date('2026-10-20T10:00:00.000Z');
  const password = 'correct horse battery';

  beforeEach(() => {
    db = createDb(':memory:');
    auth = new AuthService(db);
    jest.spyOn(Logger, 'log').mockImplementation(() => {});
    warn = jest.spyOn(Logger, 'warn').mockImplementation(() => {});
  });
  afterEach(() => {
    db.$client.close();
    jest.restoreAllMocks();
  });

  it('does nothing when no owner is declared', () => {
    expect(bootstrapOwnerFromEnv(auth, {}, t0)).toBe('unset');
    expect(
      bootstrapOwnerFromEnv(auth, { AMADEUS_OWNER_USERNAME: ' ' }, t0),
    ).toBe('unset');
    expect(auth.setupRequired()).toBe(true);
  });

  it('creates the owner from a hash, who can then log in', () => {
    const env = {
      AMADEUS_OWNER_USERNAME: ' Owner ',
      AMADEUS_OWNER_PASSWORD_HASH: hashFromInput(`${password}\n`),
    };
    expect(bootstrapOwnerFromEnv(auth, env, t0)).toBe('created');
    expect(auth.login({ username: 'owner', password }, t0).user.username).toBe(
      'owner',
    );
    expect(warn).not.toHaveBeenCalled();
  });

  it('creates the owner from a plaintext password and warns about it', () => {
    expect(
      bootstrapOwnerFromEnv(
        auth,
        { AMADEUS_OWNER_USERNAME: 'owner', AMADEUS_OWNER_PASSWORD: password },
        t0,
      ),
    ).toBe('created');
    expect(auth.login({ username: 'owner', password }, t0).user.username).toBe(
      'owner',
    );
    expect(warn).toHaveBeenCalled();
  });

  it('never touches an existing account', () => {
    const existing = auth.setup({ username: 'first', password }, t0);
    expect(
      bootstrapOwnerFromEnv(
        auth,
        {
          AMADEUS_OWNER_USERNAME: 'second',
          AMADEUS_OWNER_PASSWORD: 'another long password',
        },
        t0,
      ),
    ).toBe('exists');
    const rows = db.select().from(users).all();
    expect(rows.map((row) => row.id)).toEqual([existing.user.id]);
  });

  it.each([
    [{ AMADEUS_OWNER_PASSWORD: password }, /without AMADEUS_OWNER_USERNAME/],
    [
      { AMADEUS_OWNER_USERNAME: 'owner', AMADEUS_OWNER_PASSWORD: '' },
      /exactly one/,
    ],
    [
      {
        AMADEUS_OWNER_USERNAME: 'owner',
        AMADEUS_OWNER_PASSWORD: password,
        AMADEUS_OWNER_PASSWORD_HASH: hashPassword(password),
      },
      /exactly one/,
    ],
    [
      { AMADEUS_OWNER_USERNAME: 'owner', AMADEUS_OWNER_PASSWORD: 'short' },
      /rejected/,
    ],
    [
      { AMADEUS_OWNER_USERNAME: 'Bad Name!', AMADEUS_OWNER_PASSWORD: password },
      /rejected/,
    ],
    [
      { AMADEUS_OWNER_USERNAME: 'owner', AMADEUS_OWNER_PASSWORD_HASH: '!' },
      /not a scrypt hash/,
    ],
    [
      {
        AMADEUS_OWNER_USERNAME: 'owner',
        AMADEUS_OWNER_PASSWORD_HASH: password,
      },
      /not a scrypt hash/,
    ],
  ])('fails the boot on a bad declaration %#', (env, message) => {
    expect(() => bootstrapOwnerFromEnv(auth, env, t0)).toThrow(message);
    expect(auth.setupRequired()).toBe(true);
  });

  it('accepts only well-formed scrypt hashes', () => {
    expect(isPasswordHash(hashPassword(password))).toBe(true);
    const [, , r, p, salt, hash] = hashPassword(password).split('$');
    expect(
      isPasswordHash(['scrypt', 1 << 30, r, p, salt, hash].join('$')),
    ).toBe(false);
    // Within 128*N*r of the limit, but scrypt's working memory pushes it over.
    expect(
      isPasswordHash(['scrypt', 1 << 17, r, p, salt, hash].join('$')),
    ).toBe(false);
    expect(isPasswordHash(['scrypt', 1000, r, p, salt, hash].join('$'))).toBe(
      false,
    );
    expect(isPasswordHash(['scrypt', 1 << 16, r, p, salt, ''].join('$'))).toBe(
      false,
    );
  });

  it('the hash CLI refuses a short password', () => {
    expect(() => hashFromInput('short\n')).toThrow(/12-256/);
  });
});
