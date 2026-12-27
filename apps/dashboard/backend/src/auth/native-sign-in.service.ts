import { BadRequestException, Injectable } from '@nestjs/common';
import { createHash, randomBytes, timingSafeEqual } from 'node:crypto';
import { AuthService, type SessionView } from './auth.service';

// H2: desktop sign-in to a remote server (RFC 8252, the Hermes broker model).
// The desktop makes a PKCE pair and a loopback redirect, opens
// /auth/native/authorize in the system browser, the person signs in on this
// server's own page, and the browser is sent back to the loopback with a
// one-time code that only the holder of the PKCE verifier can redeem.
// In memory and process-local: a restart only cancels sign-ins in progress.
const PENDING_TTL_MS = 10 * 60_000; // the whole interactive sign-in
const CODE_TTL_MS = 2 * 60_000; // loopback redirect + immediate token POST
// authorize is public and, behind a reverse proxy, every caller shares one
// address, so there is no per-address quota to lock others out with. When
// full, the oldest pending sign-in is dropped instead (its person restarts).
const MAX_PENDING = 64;
// Codes exist only after a correct password; the cap is a backstop.
const MAX_ISSUED = 64;
const CHALLENGE_PATTERN = /^[A-Za-z0-9_-]{43}$/;
const VERIFIER_PATTERN = /^[A-Za-z0-9._~-]{43,128}$/;
const MAX_STATE_LENGTH = 512;

interface Pending {
  challenge: string;
  redirectUri: string;
  state: string;
  expiresAt: number;
}

interface Issued {
  challenge: string;
  userId: string;
  // How the person proved who they are, for the audit log.
  method: string;
  expiresAt: number;
}

export function s256(verifier: string): string {
  return createHash('sha256').update(verifier).digest('base64url');
}

// RFC 8252 §7.3/§8.3: http on a loopback IP literal, any port, no userinfo,
// fragment or non-canonical spelling, so the browser and this parser agree on
// where the code goes.
export function loopbackRedirect(raw: unknown): string {
  const fail = () =>
    new BadRequestException(
      'redirect_uri must be http://127.0.0.1:<port>/… or http://[::1]:<port>/…',
    );
  if (typeof raw !== 'string' || !raw || raw.length > 512) throw fail();
  if (/[^\x21-\x7e]|\\|#/.test(raw)) throw fail();
  let url: URL;
  try {
    url = new URL(raw);
  } catch {
    throw fail();
  }
  if (url.protocol !== 'http:' || url.username || url.password) throw fail();
  if (url.hostname !== '127.0.0.1' && url.hostname !== '[::1]') throw fail();
  if (!url.port || url.search) throw fail();
  const canonical = `http://${url.hostname}:${url.port}${url.pathname}`;
  if (canonical !== raw && canonical !== `${raw}/`) throw fail();
  return canonical;
}

function dropOldest(map: Map<string, unknown>, limit: number) {
  for (const key of map.keys()) {
    if (map.size < limit) return;
    map.delete(key);
  }
}

@Injectable()
export class NativeSignInService {
  private readonly pending = new Map<string, Pending>();
  private readonly issued = new Map<string, Issued>();

  constructor(private readonly auth: AuthService) {}

  authorize(
    input: {
      code_challenge?: unknown;
      code_challenge_method?: unknown;
      redirect_uri?: unknown;
      state?: unknown;
    },
    now = Date.now(),
  ): string {
    if (input.code_challenge_method !== 'S256') {
      throw new BadRequestException('code_challenge_method must be S256');
    }
    if (
      typeof input.code_challenge !== 'string' ||
      !CHALLENGE_PATTERN.test(input.code_challenge)
    ) {
      throw new BadRequestException('code_challenge must be an S256 challenge');
    }
    const redirectUri = loopbackRedirect(input.redirect_uri);
    const state = input.state ?? '';
    if (typeof state !== 'string' || state.length > MAX_STATE_LENGTH) {
      throw new BadRequestException('state is too long');
    }
    this.sweep(now);
    // Map keeps insertion order: the first key is the oldest sign-in.
    dropOldest(this.pending, MAX_PENDING);
    const handle = randomBytes(32).toString('base64url');
    this.pending.set(handle, {
      challenge: input.code_challenge,
      redirectUri,
      state,
      expiresAt: now + PENDING_TTL_MS,
    });
    return handle;
  }

  // The sign-in page is only meaningful while its authorization is alive.
  isPending(handle: unknown, now = Date.now()): boolean {
    const entry = this.lookup(handle);
    return entry !== undefined && entry.expiresAt > now;
  }

  // Credentials are checked first (with AuthService's lockout and constant
  // cost), and the authorization is consumed only on success, so a typo does
  // not force the person to restart from the desktop.
  password(
    handle: unknown,
    body: { username?: unknown; password?: unknown },
    now = new Date(),
  ): string {
    if (!this.isPending(handle, now.getTime())) {
      throw new BadRequestException(
        'Bu giriş isteğinin süresi doldu; Amadeus’tan yeniden başlat',
      );
    }
    // Validates the shape and throws the generic 401 on a mismatch.
    const user = this.auth.verifyCredentials(
      {
        username: body?.username as string,
        password: body?.password as string,
      },
      now,
    );
    return this.complete(handle as string, user.id, now.getTime());
  }

  complete(
    handle: string,
    userId: string,
    now = Date.now(),
    method = 'browser',
  ): string {
    const entry = this.lookup(handle);
    this.pending.delete(handle);
    if (!entry || entry.expiresAt <= now) {
      throw new BadRequestException(
        'Bu giriş isteğinin süresi doldu; Amadeus’tan yeniden başlat',
      );
    }
    dropOldest(this.issued, MAX_ISSUED);
    const code = randomBytes(32).toString('base64url');
    this.issued.set(code, {
      challenge: entry.challenge,
      userId,
      method,
      expiresAt: now + CODE_TTL_MS,
    });
    const target = new URL(entry.redirectUri);
    target.searchParams.set('code', code);
    if (entry.state) target.searchParams.set('state', entry.state);
    return target.toString();
  }

  // Single use on every path: the code is removed before the verifier is
  // compared, so a wrong verifier cannot be retried.
  redeem(
    code: unknown,
    verifier: unknown,
    label: string | undefined,
    now = new Date(),
  ): SessionView {
    const invalid = () =>
      new BadRequestException('Geçersiz ya da süresi dolmuş giriş kodu');
    if (typeof code !== 'string' || typeof verifier !== 'string') {
      throw invalid();
    }
    const entry = this.issued.get(code);
    this.issued.delete(code);
    if (!entry || entry.expiresAt <= now.getTime()) throw invalid();
    if (!VERIFIER_PATTERN.test(verifier)) throw invalid();
    const expected = Buffer.from(entry.challenge);
    const actual = Buffer.from(s256(verifier));
    if (
      expected.length !== actual.length ||
      !timingSafeEqual(expected, actual)
    ) {
      throw invalid();
    }
    const session = this.auth.loginAsUser(
      entry.userId,
      label,
      now,
      entry.method,
    );
    if (!session) throw invalid();
    return session;
  }

  private lookup(handle: unknown): Pending | undefined {
    return typeof handle === 'string' ? this.pending.get(handle) : undefined;
  }

  private sweep(now: number) {
    for (const [key, entry] of this.pending) {
      if (entry.expiresAt <= now) this.pending.delete(key);
    }
    for (const [key, entry] of this.issued) {
      if (entry.expiresAt <= now) this.issued.delete(key);
    }
  }
}
