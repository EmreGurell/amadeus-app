import {
  BadRequestException,
  ConflictException,
  Inject,
  Injectable,
  NotFoundException,
  Optional,
  UnauthorizedException,
} from '@nestjs/common';
import {
  createHash,
  randomBytes,
  scryptSync,
  timingSafeEqual,
} from 'node:crypto';
import { and, asc, eq, isNull } from 'drizzle-orm';
import { DB } from '../db/database.module';
import type { DrizzleDb } from '../db/client';
import {
  userIdentities,
  userSessions,
  users,
  type UserRow,
} from '../db/schema';
import type { RequestIdentity } from '../devices/auth-identity';
import { AuditService } from './audit.service';

// Amadeus#27 6a-3: the Amadeus user account. It exists so that reaching
// the centre - and above all minting a device enrollment code - needs
// something a person knows, not a token copied out of an env file.

const USER_ID_BYTES = 8;
const SESSION_ID_BYTES = 8;
const SESSION_SECRET_BYTES = 32;
// S2: a session token lasts a day; the refresh token behind it, thirty days
// from its last use. A client that keeps running never sees a login screen.
const SESSION_TTL_MS = 24 * 60 * 60_000;
const REFRESH_TTL_MS = 30 * 24 * 60 * 60_000;
// A refresh token seen again this soon after it was swapped is a client that
// never got the reply (a dropped connection), not a second holder.
const REFRESH_RETRY_GRACE_MS = 2 * 60_000;
const SESSION_TOUCH_INTERVAL_MS = 60_000;
const USERNAME_PATTERN = /^[a-z0-9][a-z0-9._-]{1,31}$/;
const MIN_PASSWORD_LENGTH = 12;
const MAX_PASSWORD_LENGTH = 256;
const MAX_LABEL_LENGTH = 120;
// scrypt cost: ~64 MiB, tens of ms on a laptop - a login, not a request.
const SCRYPT_N = 1 << 16;
const SCRYPT_R = 8;
const SCRYPT_P = 1;
const SCRYPT_KEYLEN = 32;
const SCRYPT_MAXMEM = 128 * 1024 * 1024;
// Failed logins are throttled per username in memory: after
// MAX_LOGIN_FAILURES the name is locked for LOCKOUT_MS. In-memory is enough
// for one process; a restart clearing it is acceptable (the hash itself is
// slow, this only blunts online guessing further).
const MAX_LOGIN_FAILURES = 10;
const LOCKOUT_MS = 15 * 60_000;
// The failure map is keyed by whatever username was tried, and /auth/login
// is internet-reachable: cap it, evicting expired entries first and the
// oldest otherwise, so a stream of random usernames cannot grow it forever.
const MAX_TRACKED_USERNAMES = 1000;
const INVALID_CREDENTIALS = 'Kullanıcı adı veya şifre hatalı';
// Accounts created through a sign-in provider have no password until one is
// set. verifyPassword never accepts this marker (it is not a scrypt record).
export const NO_PASSWORD = '!';

export interface AccountView {
  id: string;
  username: string;
  has_password: boolean;
  providers: { provider: string; handle: string | null }[];
}

export interface CredentialsInput {
  username: string;
  password: string;
  label?: string;
}

export interface SessionView {
  token: string;
  user: { id: string; username: string };
  expires_at: Date;
  refresh_token: string;
  refresh_expires_at: Date;
}

export function hashPassword(password: string, salt = randomBytes(16)): string {
  const hash = scryptSync(password, salt, SCRYPT_KEYLEN, {
    N: SCRYPT_N,
    r: SCRYPT_R,
    p: SCRYPT_P,
    maxmem: SCRYPT_MAXMEM,
  });
  return [
    'scrypt',
    SCRYPT_N,
    SCRYPT_R,
    SCRYPT_P,
    salt.toString('base64'),
    hash.toString('base64'),
  ].join('$');
}

// Shape check for an operator-supplied hash (AMADEUS_OWNER_PASSWORD_HASH):
// the record hashPassword writes, with parameters scrypt will accept.
export function isPasswordHash(encoded: string): boolean {
  const parts = encoded.split('$');
  if (parts.length !== 6 || parts[0] !== 'scrypt') return false;
  const [n, r, p] = parts.slice(1, 4).map(Number);
  const base64 = /^[A-Za-z0-9+/]+={0,2}$/;
  return (
    Number.isInteger(n) &&
    n >= 1 << 14 &&
    n <= 1 << 20 &&
    (n & (n - 1)) === 0 &&
    Number.isInteger(r) &&
    r >= 1 &&
    r <= 32 &&
    Number.isInteger(p) &&
    p >= 1 &&
    p <= 16 &&
    base64.test(parts[4]) &&
    Buffer.from(parts[4], 'base64').length >= 16 &&
    base64.test(parts[5]) &&
    Buffer.from(parts[5], 'base64').length >= 32 &&
    scryptRuns(n, r, p)
  );
}

// Node adds working memory on top of 128*N*r, so only running it tells whether
// verifyPassword will accept these parameters later.
function scryptRuns(N: number, r: number, p: number): boolean {
  try {
    scryptSync('', '', 1, { N, r, p, maxmem: SCRYPT_MAXMEM });
    return true;
  } catch {
    return false;
  }
}

export function verifyPassword(password: string, encoded: string): boolean {
  const parts = encoded.split('$');
  if (parts.length !== 6 || parts[0] !== 'scrypt') return false;
  const [, n, r, p, saltB64, hashB64] = parts;
  const salt = Buffer.from(saltB64, 'base64');
  const expected = Buffer.from(hashB64, 'base64');
  const actual = scryptSync(password, salt, expected.length, {
    N: Number(n),
    r: Number(r),
    p: Number(p),
    maxmem: SCRYPT_MAXMEM,
  });
  return actual.length === expected.length && timingSafeEqual(actual, expected);
}

function tokenHash(token: string): string {
  return createHash('sha256').update(token).digest('hex');
}

@Injectable()
export class AuthService {
  private readonly failures = new Map<
    string,
    { count: number; lockedUntil: number }
  >();

  // The audit log is optional so the CLIs and unit tests can build the
  // service from a database alone.
  constructor(
    @Inject(DB) private readonly db: DrizzleDb,
    @Optional() private readonly audit?: AuditService,
  ) {}

  // True until the first user exists; the setup endpoint is only open then.
  setupRequired(): boolean {
    return (
      this.db.select({ id: users.id }).from(users).limit(1).get() === undefined
    );
  }

  // First-run: creates the one user and logs it in. Refused once any user
  // exists - after that, users are only created by an existing one (not in
  // this slice; Amadeus is single-user today).
  setup(input: CredentialsInput, now = new Date()): SessionView {
    const user = this.createFirstAccount(input, 'password', now);
    return this.issueSession(user, input.label, now, 'password');
  }

  // The same first-run rule without a sign-in: the offline CLI creates the
  // account and nobody receives a session, so no login is logged either.
  createAccount(input: CredentialsInput, now = new Date()): void {
    this.createFirstAccount(input, 'cli', now);
  }

  private createFirstAccount(
    input: CredentialsInput,
    method: string,
    now: Date,
  ): UserRow {
    if (!this.setupRequired()) {
      throw new ConflictException('Kurulum zaten yapılmış; giriş yapın');
    }
    const raw = this.stringCredentials(input);
    const username = this.validUsername(raw.username);
    this.validPassword(raw.password);
    const user = this.insertUser(username, hashPassword(input.password), now);
    this.audit?.record(
      'account.created',
      { userId: user.id, detail: { method } },
      now,
    );
    return user;
  }

  // First-run through a sign-in provider: same single-user rule as setup(),
  // the account starts without a password and the identity is linked in the
  // same transaction so a half-created account cannot exist.
  setupWithIdentity(
    rawUsername: string,
    identity: {
      provider: string;
      subject: string;
      handle: string | null;
    } | null,
    label: string | undefined,
    now = new Date(),
  ): SessionView {
    const username = this.validUsername(
      typeof rawUsername === 'string' ? rawUsername : '',
    );
    const user = this.db.transaction((tx) => {
      if (tx.select({ id: users.id }).from(users).limit(1).get()) {
        throw new ConflictException('Kurulum zaten yapılmış; giriş yapın');
      }
      const id = randomBytes(USER_ID_BYTES).toString('hex');
      tx.insert(users)
        .values({
          id,
          username,
          password_hash: NO_PASSWORD,
          created_at: now,
          updated_at: now,
          last_login_at: now,
        })
        .run();
      if (identity) {
        tx.insert(userIdentities)
          .values({ ...identity, user_id: id, created_at: now })
          .run();
      }
      return { id, username } as UserRow;
    });
    const method = identity?.provider ?? 'local-owner';
    this.audit?.record(
      'account.created',
      { userId: user.id, detail: { method } },
      now,
    );
    return this.issueSession(user, label, now, method);
  }

  // Remote server first run (Hermes model): the operator declares the owner
  // in the environment before the server is exposed; there is no public setup
  // page. Only seeds the first account - once one exists this is a no-op and
  // the password is changed from Settings.
  bootstrapOwner(
    rawUsername: string,
    credential: { password: string } | { passwordHash: string },
    now = new Date(),
  ): 'created' | 'exists' {
    const username = this.validUsername(rawUsername);
    let passwordHash: string;
    if ('password' in credential) {
      this.validPassword(credential.password);
      passwordHash = hashPassword(credential.password);
    } else {
      if (!isPasswordHash(credential.passwordHash)) {
        throw new Error(
          'AMADEUS_OWNER_PASSWORD_HASH is not a scrypt hash; create one with: node dist/cli/hash-password',
        );
      }
      passwordHash = credential.passwordHash;
    }
    const result = this.db.transaction((tx) => {
      if (tx.select({ id: users.id }).from(users).limit(1).get()) {
        return 'exists' as const;
      }
      tx.insert(users)
        .values({
          id: randomBytes(USER_ID_BYTES).toString('hex'),
          username,
          password_hash: passwordHash,
          created_at: now,
          updated_at: now,
        })
        .run();
      return 'created' as const;
    });
    if (result === 'created')
      this.audit?.record('account.created', { detail: { method: 'env' } }, now);
    return result;
  }

  // Local owner account (desktop on this Mac, no login screen): passwordless,
  // same single-user rule as setup().
  setupWithoutPassword(
    username: string,
    label: string | undefined,
    now = new Date(),
  ): SessionView {
    return this.setupWithIdentity(username, null, label, now);
  }

  // Settings: rename the signed-in user. Sessions stay valid (keyed by id).
  rename(userId: string, raw: unknown, now = new Date()): AccountView {
    const username = this.validUsername(typeof raw === 'string' ? raw : '');
    const taken = this.db
      .select({ id: users.id })
      .from(users)
      .where(eq(users.username, username))
      .get();
    if (taken && taken.id !== userId) {
      throw new ConflictException('Bu kullanıcı adı kullanılıyor');
    }
    this.db
      .update(users)
      .set({ username, updated_at: now })
      .where(eq(users.id, userId))
      .run();
    this.audit?.record('account.renamed', { userId }, now);
    return this.account(userId);
  }

  // A provider already proved who this is; only the session is issued here.
  loginAsUser(
    userId: string,
    label: string | undefined,
    now = new Date(),
    method = 'provider',
  ): SessionView | undefined {
    const user = this.db.select().from(users).where(eq(users.id, userId)).get();
    if (!user) return undefined;
    this.db
      .update(users)
      .set({ last_login_at: now })
      .where(eq(users.id, user.id))
      .run();
    return this.issueSession(user, label, now, method);
  }

  // A sign-in through a provider that did not end in a session.
  noteLoginFailure(method: string): void {
    this.audit?.record('login.failed', { detail: { method } });
  }

  // A provider was linked to or unlinked from the account.
  noteProvider(
    userId: string,
    provider: string,
    change: 'linked' | 'unlinked',
  ): void {
    this.audit?.record(
      change === 'linked' ? 'provider.linked' : 'provider.unlinked',
      {
        userId,
        detail: { provider },
      },
    );
  }

  account(userId: string): AccountView {
    const user = this.db.select().from(users).where(eq(users.id, userId)).get();
    if (!user) throw new NotFoundException('Kullanıcı bulunamadı');
    const providers = this.db
      .select({
        provider: userIdentities.provider,
        handle: userIdentities.handle,
      })
      .from(userIdentities)
      .where(eq(userIdentities.user_id, userId))
      .all()
      .sort((a, b) => a.provider.localeCompare(b.provider));
    return {
      id: user.id,
      username: user.username,
      has_password: user.password_hash !== NO_PASSWORD,
      providers,
    };
  }

  // Settings: an account without a password may set one; an existing
  // password is only replaced by someone who knows it. Other sessions stay.
  setPassword(
    userId: string,
    input: { password?: unknown; current_password?: unknown },
    now = new Date(),
  ): void {
    const password = input?.password;
    if (typeof password !== 'string') {
      throw new BadRequestException('password must be a string');
    }
    this.validPassword(password);
    const user = this.db.select().from(users).where(eq(users.id, userId)).get();
    if (!user) throw new NotFoundException('Kullanıcı bulunamadı');
    if (user.password_hash !== NO_PASSWORD) {
      const current = input.current_password;
      if (
        typeof current !== 'string' ||
        !verifyPassword(current, user.password_hash)
      ) {
        throw new UnauthorizedException('Mevcut parola hatalı');
      }
    }
    this.db
      .update(users)
      .set({ password_hash: hashPassword(password), updated_at: now })
      .where(eq(users.id, userId))
      .run();
    this.audit?.record('password.changed', { userId }, now);
  }

  private insertUser(username: string, passwordHash: string, now: Date) {
    const id = randomBytes(USER_ID_BYTES).toString('hex');
    this.db
      .insert(users)
      .values({
        id,
        username,
        password_hash: passwordHash,
        created_at: now,
        updated_at: now,
        last_login_at: now,
      })
      .run();
    return { id, username } as UserRow;
  }

  login(input: CredentialsInput, now = new Date()): SessionView {
    const user = this.verifyCredentials(input, now);
    this.db
      .update(users)
      .set({ last_login_at: now })
      .where(eq(users.id, user.id))
      .run();
    return this.issueSession(user, input.label, now, 'password');
  }

  // The password check of login() without a session: the browser sign-in
  // page (H2) issues the session later, to whoever redeems the code.
  verifyCredentials(input: CredentialsInput, now = new Date()): UserRow {
    const { username, password } = this.stringCredentials(input);
    const state = this.failures.get(username);
    if (state && state.lockedUntil > now.getTime()) {
      this.audit?.record('login.blocked', {}, now);
      throw new UnauthorizedException(
        'Çok fazla başarısız deneme; 15 dakika sonra tekrar deneyin',
      );
    }
    const user = username
      ? this.db.select().from(users).where(eq(users.username, username)).get()
      : undefined;
    // Always run the hash so a missing username costs the same as a wrong
    // password (no user enumeration by timing).
    const ok = user
      ? verifyPassword(password, user.password_hash)
      : (verifyPassword(password, DUMMY_HASH), false);
    if (!ok) {
      const locked = this.recordFailure(username, now);
      this.audit?.record('login.failed', { userId: user?.id }, now);
      if (locked) this.audit?.record('login.locked', { userId: user?.id }, now);
      throw new UnauthorizedException(INVALID_CREDENTIALS);
    }
    this.failures.delete(username);
    return user!;
  }

  // The single-owner product selects the earliest account, with a stable tie-break.
  ownerId(): string | undefined {
    return this.db
      .select({ id: users.id })
      .from(users)
      .orderBy(asc(users.created_at), asc(users.id))
      .limit(1)
      .get()?.id;
  }

  authenticateOwnerSessionToken(
    token: string,
    now = new Date(),
  ): RequestIdentity | undefined {
    const identity = this.authenticateSessionToken(token, now);
    return identity && identity.id === this.ownerId() ? identity : undefined;
  }

  // Resolves a bearer to a user identity, or undefined when it is not a
  // (live) user session token. Cheap enough per request: one indexed read.
  authenticateSessionToken(
    token: string,
    now = new Date(),
  ): RequestIdentity | undefined {
    const parsed = parseSessionToken(token);
    if (!parsed) return undefined;
    const session = this.db
      .select()
      .from(userSessions)
      .where(eq(userSessions.id, parsed.id))
      .get();
    if (!session || session.revoked_at || session.expires_at <= now) {
      return undefined;
    }
    const given = Buffer.from(tokenHash(token), 'hex');
    const stored = Buffer.from(session.token_hash, 'hex');
    if (given.length !== stored.length || !timingSafeEqual(given, stored)) {
      return undefined;
    }
    const user = this.db
      .select()
      .from(users)
      .where(eq(users.id, session.user_id))
      .get();
    if (!user) return undefined;
    if (
      !session.last_seen_at ||
      now.getTime() - session.last_seen_at.getTime() > SESSION_TOUCH_INTERVAL_MS
    ) {
      this.db
        .update(userSessions)
        .set({ last_seen_at: now })
        .where(eq(userSessions.id, session.id))
        .run();
    }
    return { kind: 'user', id: user.id, name: user.username };
  }

  logout(token: string, now = new Date()): void {
    const parsed = parseSessionToken(token);
    if (!parsed) return;
    const { changes } = this.db
      .update(userSessions)
      .set({ revoked_at: now })
      .where(
        and(eq(userSessions.id, parsed.id), isNull(userSessions.revoked_at)),
      )
      .run();
    if (changes > 0)
      this.audit?.record('session.logout', { sessionId: parsed.id }, now);
  }

  // Local recovery CLI only. Never expose this operation through HTTP.
  resetPassword(username: string, password: string, now = new Date()): void {
    const normalized = this.validUsername(username);
    this.validPassword(password);
    const passwordHash = hashPassword(password);
    this.db.transaction((tx) => {
      const user = tx
        .select()
        .from(users)
        .where(eq(users.username, normalized))
        .get();
      if (!user) throw new NotFoundException('Kullanıcı bulunamadı');
      tx.update(users)
        .set({ password_hash: passwordHash, updated_at: now })
        .where(eq(users.id, user.id))
        .run();
      tx.update(userSessions)
        .set({ revoked_at: now })
        .where(
          and(
            eq(userSessions.user_id, user.id),
            isNull(userSessions.revoked_at),
          ),
        )
        .run();
    });
    this.failures.delete(normalized);
    this.audit?.record('password.reset', {}, now);
  }

  private issueSession(
    user: UserRow,
    label: string | undefined,
    now: Date,
    method: string,
  ): SessionView {
    const id = randomBytes(SESSION_ID_BYTES).toString('hex');
    const secret = randomBytes(SESSION_SECRET_BYTES).toString('base64url');
    const token = `amu_${id}_${secret}`;
    const refresh = newRefreshToken(id);
    const expires = new Date(now.getTime() + SESSION_TTL_MS);
    const refreshExpires = new Date(now.getTime() + REFRESH_TTL_MS);
    const cleanLabel =
      (label ?? '').trim().slice(0, MAX_LABEL_LENGTH) || 'unknown';
    this.db
      .insert(userSessions)
      .values({
        id,
        user_id: user.id,
        token_hash: tokenHash(token),
        label: cleanLabel,
        created_at: now,
        expires_at: expires,
        last_seen_at: now,
        refresh_hash: tokenHash(refresh),
        refresh_expires_at: refreshExpires,
      })
      .run();
    this.audit?.record(
      'login.succeeded',
      { userId: user.id, sessionId: id, detail: { method } },
      now,
    );
    return {
      token,
      user: { id: user.id, username: user.username },
      expires_at: expires,
      refresh_token: refresh,
      refresh_expires_at: refreshExpires,
    };
  }

  // Swaps a refresh token for a new session token and a new refresh token on
  // the same session row. Every failure answers alike, so a caller learns
  // nothing about why. Presenting the token that was just replaced means two
  // parties hold it: the session is revoked and both must sign in again.
  refresh(refreshToken: string, now = new Date()): SessionView {
    const fail = () => new UnauthorizedException('invalid refresh token');
    const parsed = parseToken(refreshToken, REFRESH_PREFIX);
    if (!parsed) throw fail();
    // Undefined means a replay: the revocation must commit, so it is not a throw.
    let replayed: string | undefined;
    const issued = this.db.transaction((tx): SessionView | undefined => {
      const session = tx
        .select()
        .from(userSessions)
        .where(eq(userSessions.id, parsed.id))
        .get();
      if (
        !session ||
        session.revoked_at ||
        !session.refresh_hash ||
        !session.refresh_expires_at
      ) {
        throw fail();
      }
      const given = tokenHash(refreshToken);
      const current = sameDigest(given, session.refresh_hash);
      const replaced = sameDigest(given, session.previous_refresh_hash);
      // The window is counted from the first swap, so repeating the retry
      // never stretches it.
      const retry =
        replaced &&
        !!session.refresh_rotated_at &&
        now.getTime() - session.refresh_rotated_at.getTime() <=
          REFRESH_RETRY_GRACE_MS;
      if (replaced && !retry) {
        tx.update(userSessions)
          .set({ revoked_at: now })
          .where(eq(userSessions.id, session.id))
          .run();
        replayed = session.id;
        return undefined;
      }
      if ((!current && !retry) || session.refresh_expires_at <= now) {
        throw fail();
      }
      const user = tx
        .select()
        .from(users)
        .where(eq(users.id, session.user_id))
        .get();
      if (!user) throw fail();
      const secret = randomBytes(SESSION_SECRET_BYTES).toString('base64url');
      const token = `amu_${session.id}_${secret}`;
      const nextRefresh = newRefreshToken(session.id);
      const expires = new Date(now.getTime() + SESSION_TTL_MS);
      const refreshExpires = new Date(now.getTime() + REFRESH_TTL_MS);
      tx.update(userSessions)
        .set({
          token_hash: tokenHash(token),
          expires_at: expires,
          last_seen_at: now,
          refresh_hash: tokenHash(nextRefresh),
          refresh_expires_at: refreshExpires,
          previous_refresh_hash: retry
            ? session.previous_refresh_hash
            : session.refresh_hash,
          refresh_rotated_at: retry ? session.refresh_rotated_at : now,
        })
        .where(eq(userSessions.id, session.id))
        .run();
      return {
        token,
        user: { id: user.id, username: user.username },
        expires_at: expires,
        refresh_token: nextRefresh,
        refresh_expires_at: refreshExpires,
      };
    });
    if (!issued) {
      if (replayed)
        this.audit?.record(
          'session.refresh_replayed',
          { sessionId: replayed },
          now,
        );
      throw fail();
    }
    return issued;
  }

  // Non-string JSON values would reach .trim()/scrypt and surface as a 500;
  // they are a 400 like any other malformed body.
  private stringCredentials(input: CredentialsInput): {
    username: string;
    password: string;
  } {
    const username = input?.username;
    const password = input?.password;
    if (typeof username !== 'string' || typeof password !== 'string') {
      throw new BadRequestException('username and password must be strings');
    }
    if (input.label !== undefined && typeof input.label !== 'string') {
      throw new BadRequestException('label must be a string');
    }
    return { username: username.trim().toLowerCase(), password };
  }

  // True when this failure started a lockout.
  private recordFailure(username: string, now: Date): boolean {
    if (
      !this.failures.has(username) &&
      this.failures.size >= MAX_TRACKED_USERNAMES
    ) {
      // Evict the oldest entry that is NOT an active lock. An active lock is
      // the one state that must survive: evicting it would let an attacker
      // reset a victim's lockout by flooding the map with other usernames
      // (Sonnet review). If every entry is an active lock, the newcomer is
      // simply not tracked - the newcomer goes un-throttled, no victim is
      // unlocked.
      let evicted = false;
      for (const [key, entry] of this.failures) {
        if (entry.lockedUntil <= now.getTime()) {
          this.failures.delete(key);
          evicted = true;
          break;
        }
      }
      if (!evicted) return false;
    }
    const state = this.failures.get(username) ?? { count: 0, lockedUntil: 0 };
    state.count += 1;
    if (state.count >= MAX_LOGIN_FAILURES) {
      state.lockedUntil = now.getTime() + LOCKOUT_MS;
      state.count = 0;
    }
    this.failures.set(username, state);
    return state.lockedUntil > now.getTime();
  }

  private validUsername(raw: string): string {
    const username = (raw ?? '').trim().toLowerCase();
    if (!USERNAME_PATTERN.test(username)) {
      throw new BadRequestException(
        'Kullanıcı adı 2-32 karakter: küçük harf, rakam, . _ -',
      );
    }
    return username;
  }

  private validPassword(password: string): void {
    if (
      typeof password !== 'string' ||
      password.length < MIN_PASSWORD_LENGTH ||
      password.length > MAX_PASSWORD_LENGTH
    ) {
      throw new BadRequestException(
        `Şifre en az ${MIN_PASSWORD_LENGTH} karakter olmalı`,
      );
    }
  }
}

// A real hash of a random password, verified against on unknown usernames so
// the response time does not reveal whether the name exists.
const DUMMY_HASH = hashPassword(randomBytes(16).toString('hex'));

const SESSION_PREFIX = 'amu_';
const REFRESH_PREFIX = 'amr_';

function newRefreshToken(sessionId: string): string {
  return `${REFRESH_PREFIX}${sessionId}_${randomBytes(SESSION_SECRET_BYTES).toString('base64url')}`;
}

function sameDigest(given: string, stored: string | null): boolean {
  if (!stored) return false;
  const a = Buffer.from(given, 'hex');
  const b = Buffer.from(stored, 'hex');
  return a.length === b.length && timingSafeEqual(a, b);
}

function parseSessionToken(token: string): { id: string } | undefined {
  return parseToken(token, SESSION_PREFIX);
}

function parseToken(token: string, prefix: string): { id: string } | undefined {
  if (!token.startsWith(prefix)) return undefined;
  const separator = token.indexOf('_', prefix.length);
  if (separator < 0) return undefined;
  const id = token.slice(prefix.length, separator);
  const secret = token.slice(separator + 1);
  if (!/^[a-f0-9]{16}$/.test(id) || !/^[A-Za-z0-9_-]{43}$/.test(secret)) {
    return undefined;
  }
  return { id };
}
