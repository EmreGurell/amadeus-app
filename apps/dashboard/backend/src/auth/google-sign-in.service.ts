import {
  BadRequestException,
  ConflictException,
  Inject,
  Injectable,
  Logger,
  Optional,
  UnauthorizedException,
} from '@nestjs/common';
import { createPublicKey, verify, type JsonWebKey } from 'node:crypto';
import { eq } from 'drizzle-orm';
import { DB } from '../db/database.module';
import type { DrizzleDb } from '../db/client';
import { authProviderSettings } from '../db/schema';
import { AuthService, type SessionView } from './auth.service';
import {
  linkIdentity,
  linkedUserId,
  suggestUsername,
  unlinkIdentity,
  type ProviderAccount,
} from './provider-identities';

// M10-112 phase C: "Sign in with Google". The desktop app runs the
// authorization-code + PKCE flow on a loopback redirect and hands the ID
// token here; the backend trusts nothing from the client except that token,
// which it verifies itself (Google signature, issuer, audience = the client
// id configured here, expiry). Identity = `sub`. No email is stored.

export const GOOGLE_PROVIDER = 'google';
export const GOOGLE_FETCH = 'GOOGLE_SIGN_IN_FETCH';
const CERTS_URL = 'https://www.googleapis.com/oauth2/v3/certs';
const ISSUERS = new Set(['accounts.google.com', 'https://accounts.google.com']);
const CLIENT_ID_PATTERN =
  /^[0-9]{6,}-[a-z0-9]{8,}\.apps\.googleusercontent\.com$/;
const DEFAULT_CERT_TTL_MS = 60 * 60_000;
const CLOCK_SKEW_S = 60;
// The login route is public: forged kids must not turn into a fetch each.
const MIN_REFRESH_INTERVAL_MS = 60_000;
// If Google cannot be reached, expired keys stay usable this long at most;
// after that verification fails closed instead of trusting retired keys.
const STALE_KEY_GRACE_MS = 60 * 60_000;
// Every verification waits on a refresh in flight; never let it hang.
const CERT_FETCH_TIMEOUT_MS = 5_000;
const MAX_TOKEN_LENGTH = 8192;
const INVALID = 'Google kimliği doğrulanamadı';

type FetchLike = (url: string, init?: RequestInit) => Promise<Response>;
type GoogleJwk = JsonWebKey & { kid?: string; alg?: string };

export type GoogleResult =
  | { status: 'signed_in'; session: SessionView }
  | { status: 'not_linked' }
  | { status: 'verified'; suggested_username: string }
  | { status: 'linked' | 'linked_elsewhere' };

@Injectable()
export class GoogleSignInService {
  private readonly logger = new Logger(GoogleSignInService.name);
  private readonly fetch: FetchLike;
  private certs: { keys: Map<string, GoogleJwk>; expiresAt: number } | null =
    null;
  private lastRefreshAt = -Infinity;
  // Concurrent verifications wait for the same download instead of reading
  // an empty cache while it is in flight.
  private refreshing: Promise<void> | null = null;

  constructor(
    @Inject(DB) private readonly db: DrizzleDb,
    private readonly auth: AuthService,
    @Optional() @Inject(GOOGLE_FETCH) fetchImpl?: FetchLike,
  ) {
    this.fetch = fetchImpl ?? ((url, init) => fetch(url, init));
  }

  clientId(): string | undefined {
    return this.db
      .select()
      .from(authProviderSettings)
      .where(eq(authProviderSettings.provider, GOOGLE_PROVIDER))
      .get()?.client_id;
  }

  configure(clientId: unknown, now = new Date()): { configured: true } {
    if (typeof clientId !== 'string' || !CLIENT_ID_PATTERN.test(clientId)) {
      throw new BadRequestException('Geçersiz Google istemci kimliği');
    }
    // Other Macs on this backend sign in with the client already trusted;
    // replacing it silently would lock passwordless Google accounts out.
    const current = this.clientId();
    if (current && current !== clientId) {
      throw new ConflictException(
        'Bu sunucuda farklı bir Google istemcisi ayarlı',
      );
    }
    this.db
      .insert(authProviderSettings)
      .values({
        provider: GOOGLE_PROVIDER,
        client_id: clientId,
        updated_at: now,
      })
      .onConflictDoUpdate({
        target: authProviderSettings.provider,
        set: { client_id: clientId, updated_at: now },
      })
      .run();
    this.logger.log('Google sign-in client configured');
    return { configured: true };
  }

  async login(
    idToken: unknown,
    label: string | undefined,
    now = Date.now(),
  ): Promise<GoogleResult> {
    const account = await this.verify(idToken, now);
    // First run: nothing to sign in to yet; the UI asks for a username.
    if (this.auth.setupRequired()) {
      return { status: 'verified', suggested_username: suggestUsername(null) };
    }
    const userId = linkedUserId(this.db, GOOGLE_PROVIDER, account.subject);
    const session = userId
      ? this.auth.loginAsUser(userId, label, new Date(now), 'google')
      : undefined;
    if (!session) return { status: 'not_linked' };
    this.logger.log(`signed in with Google (${session.user.id})`);
    return { status: 'signed_in', session };
  }

  async setup(
    idToken: unknown,
    username: unknown,
    label: string | undefined,
    now = Date.now(),
  ): Promise<SessionView> {
    const account = await this.verify(idToken, now);
    const session = this.auth.setupWithIdentity(
      typeof username === 'string' ? username : '',
      { provider: GOOGLE_PROVIDER, ...account },
      label,
      new Date(now),
    );
    this.logger.log(`first account created with Google (${session.user.id})`);
    return session;
  }

  async link(
    userId: string,
    idToken: unknown,
    now = Date.now(),
  ): Promise<GoogleResult> {
    const account = await this.verify(idToken, now);
    const status = linkIdentity(
      this.db,
      userId,
      GOOGLE_PROVIDER,
      account,
      new Date(now),
    );
    if (status === 'linked') {
      this.logger.log(`Google linked (${userId})`);
      this.auth.noteProvider(userId, GOOGLE_PROVIDER, 'linked');
    }
    return { status };
  }

  unlink(userId: string): void {
    if (unlinkIdentity(this.db, userId, GOOGLE_PROVIDER)) {
      this.logger.log(`Google unlinked (${userId})`);
      this.auth.noteProvider(userId, GOOGLE_PROVIDER, 'unlinked');
    }
  }

  // Verifies a Google ID token without trusting the caller: RS256 signature
  // against Google's published keys, issuer, audience, expiry.
  async verify(idToken: unknown, now = Date.now()): Promise<ProviderAccount> {
    const audience = this.clientId();
    if (!audience) {
      throw new ConflictException('Google girişi bu sunucuda ayarlanmamış');
    }
    if (typeof idToken !== 'string' || idToken.length > MAX_TOKEN_LENGTH) {
      throw new UnauthorizedException(INVALID);
    }
    const parts = idToken.split('.');
    if (parts.length !== 3) throw new UnauthorizedException(INVALID);
    const header = decodeJson(parts[0]) as { alg?: unknown; kid?: unknown };
    const payload = decodeJson(parts[1]) as {
      iss?: unknown;
      aud?: unknown;
      exp?: unknown;
      iat?: unknown;
      sub?: unknown;
    };
    if (!header || !payload || header.alg !== 'RS256') {
      throw new UnauthorizedException(INVALID);
    }
    const jwk =
      typeof header.kid === 'string'
        ? await this.key(header.kid, now)
        : undefined;
    if (!jwk) throw new UnauthorizedException(INVALID);
    let valid = false;
    try {
      valid = verify(
        'RSA-SHA256',
        Buffer.from(`${parts[0]}.${parts[1]}`),
        createPublicKey({ key: jwk, format: 'jwk' }),
        Buffer.from(parts[2], 'base64url'),
      );
    } catch {
      valid = false;
    }
    const nowS = now / 1000;
    if (
      !valid ||
      typeof payload.iss !== 'string' ||
      !ISSUERS.has(payload.iss) ||
      payload.aud !== audience ||
      typeof payload.exp !== 'number' ||
      payload.exp + CLOCK_SKEW_S < nowS ||
      (typeof payload.iat === 'number' && payload.iat - CLOCK_SKEW_S > nowS) ||
      typeof payload.sub !== 'string' ||
      !/^[0-9]{1,64}$/.test(payload.sub)
    ) {
      throw new UnauthorizedException(INVALID);
    }
    return { subject: payload.sub, handle: null };
  }

  // Google rotates its keys; an unknown kid refreshes the cache once.
  private async key(kid: string, now: number): Promise<GoogleJwk | undefined> {
    const stale = !this.certs || this.certs.expiresAt <= now;
    const unknown = !this.certs?.keys.has(kid);
    if (this.refreshing) {
      await this.refreshing;
    } else if (
      (stale || unknown) &&
      now - this.lastRefreshAt >= MIN_REFRESH_INTERVAL_MS
    ) {
      this.refreshing = this.refreshCerts(now).finally(() => {
        this.refreshing = null;
      });
      await this.refreshing;
    }
    if (!this.certs || this.certs.expiresAt + STALE_KEY_GRACE_MS <= now) {
      return undefined;
    }
    return this.certs.keys.get(kid);
  }

  private async refreshCerts(now: number): Promise<void> {
    this.lastRefreshAt = now;
    try {
      const res = await this.fetch(CERTS_URL, {
        signal: AbortSignal.timeout(CERT_FETCH_TIMEOUT_MS),
      });
      if (!res.ok) return;
      const body = (await res.json()) as { keys?: unknown };
      if (!Array.isArray(body.keys)) return;
      const keys = new Map<string, GoogleJwk>();
      for (const key of body.keys as GoogleJwk[]) {
        if (key?.kty === 'RSA' && typeof key.kid === 'string') {
          keys.set(key.kid, key);
        }
      }
      const maxAge = /max-age=(\d+)/.exec(
        res.headers.get('cache-control') ?? '',
      )?.[1];
      this.certs = {
        keys,
        expiresAt: now + (maxAge ? Number(maxAge) * 1000 : DEFAULT_CERT_TTL_MS),
      };
    } catch {
      // Keep the previous keys; verification fails closed without them.
    }
  }
}

function decodeJson(part: string): unknown {
  try {
    const value: unknown = JSON.parse(
      Buffer.from(part, 'base64url').toString('utf8'),
    );
    return value && typeof value === 'object' ? value : null;
  } catch {
    return null;
  }
}
