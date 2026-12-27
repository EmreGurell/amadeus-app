import {
  Inject,
  Injectable,
  Logger,
  NotFoundException,
  Optional,
} from '@nestjs/common';
import { createHash, randomBytes, timingSafeEqual } from 'node:crypto';
import { DB } from '../db/database.module';
import type { DrizzleDb } from '../db/client';
import { AuthService } from './auth.service';
import { NativeSignInService } from './native-sign-in.service';
import {
  loadOAuthSetup,
  type OAuthProvider,
  type OAuthProviderId,
  type OAuthSetup,
} from './oauth-config';
import { linkedUserId } from './provider-identities';

// S4: server-side OAuth (authorization code + PKCE) for the browser sign-in
// page. The browser is only redirected: to the provider, then back to this
// server's /auth/callback, where the code is exchanged with the server's own
// client secret. The result is the same as a correct password: the pending
// desktop sign-in is completed for the linked local user. A provider account
// that is not linked to anyone signs nobody in, and nothing is created here
// (linking is done from Settings while signed in). Tokens are never stored.
export const OAUTH_SETUP = 'OAUTH_SETUP';
export const OAUTH_FETCH = 'OAUTH_FETCH';

const FLOW_TTL_MS = 10 * 60_000;
const MAX_FLOWS = 64;
const MAX_CODE_LENGTH = 2048;
const MAX_STATE_LENGTH = 128;
const EXCHANGE_TIMEOUT_MS = 10_000;
const CLOCK_SKEW_S = 60;
const ISSUERS = new Set(['accounts.google.com', 'https://accounts.google.com']);

type FetchLike = (url: string, init?: RequestInit) => Promise<Response>;

interface Flow {
  provider: OAuthProviderId;
  handle: string; // the pending desktop sign-in
  verifier: string;
  nonce: string;
  expiresAt: number;
}

export type OAuthFailure = 'denied' | 'not_linked' | 'expired' | 'failed';

export class OAuthSignInError extends Error {
  constructor(readonly reason: OAuthFailure) {
    super(reason);
  }
}

@Injectable()
export class OAuthSignInService {
  private readonly logger = new Logger(OAuthSignInService.name);
  private readonly flows = new Map<string, Flow>();
  private readonly setup: OAuthSetup;
  private readonly fetch: FetchLike;

  constructor(
    @Inject(DB) private readonly db: DrizzleDb,
    private readonly auth: AuthService,
    private readonly native: NativeSignInService,
    @Optional() @Inject(OAUTH_SETUP) setup?: OAuthSetup,
    @Optional() @Inject(OAUTH_FETCH) fetchImpl?: FetchLike,
  ) {
    this.setup = setup ?? loadOAuthSetup(process.env);
    this.fetch = fetchImpl ?? ((url, init) => fetch(url, init));
    for (const warning of this.setup.warnings) this.logger.warn(warning);
    if (this.setup.providers.length > 0) {
      this.logger.log(
        `browser sign-in providers: ${this.setup.providers.map((p) => p.id).join(', ')}`,
      );
    }
  }

  // What the sign-in page offers.
  providers(): { id: OAuthProviderId; label: string }[] {
    return this.setup.providers.map(({ id, label }) => ({ id, label }));
  }

  // The provider's authorization URL for the browser to follow, and the state
  // that the browser's cookie must carry back.
  start(
    providerId: string,
    handle: unknown,
    now = Date.now(),
  ): { url: string; state: string } {
    const provider = this.provider(providerId);
    if (!provider || !this.setup.redirectUri) {
      throw new NotFoundException();
    }
    if (typeof handle !== 'string' || !this.native.isPending(handle, now)) {
      throw new OAuthSignInError('expired');
    }
    this.sweep(now);
    // The oldest flow gives way when full (its person starts again).
    for (const key of this.flows.keys()) {
      if (this.flows.size < MAX_FLOWS) break;
      this.flows.delete(key);
    }
    const state = randomBytes(32).toString('base64url');
    const verifier = randomBytes(48).toString('base64url');
    const nonce = randomBytes(16).toString('base64url');
    this.flows.set(state, {
      provider: provider.id,
      handle,
      verifier,
      nonce,
      expiresAt: now + FLOW_TTL_MS,
    });
    const url = new URL(provider.authorizeUrl);
    url.searchParams.set('response_type', 'code');
    url.searchParams.set('client_id', provider.clientId);
    url.searchParams.set('redirect_uri', this.setup.redirectUri);
    url.searchParams.set('state', state);
    url.searchParams.set(
      'code_challenge',
      createHash('sha256').update(verifier).digest('base64url'),
    );
    url.searchParams.set('code_challenge_method', 'S256');
    if (provider.scope) url.searchParams.set('scope', provider.scope);
    if (provider.id === 'google') {
      url.searchParams.set('nonce', nonce);
      url.searchParams.set('prompt', 'select_account');
    }
    return { url: url.toString(), state };
  }

  // Where the browser goes next: the desktop's loopback with a one-time code.
  async callback(
    query: { code?: unknown; state?: unknown; error?: unknown },
    cookieState: string | undefined,
    now = Date.now(),
  ): Promise<string> {
    const state = query.state;
    if (
      typeof state !== 'string' ||
      !state ||
      state.length > MAX_STATE_LENGTH
    ) {
      throw new OAuthSignInError('failed');
    }
    // The flow is spent on first sight, whatever happens next.
    const flow = this.flows.get(state);
    this.flows.delete(state);
    if (!flow || flow.expiresAt <= now) throw new OAuthSignInError('expired');
    // The browser that started the flow is the one that comes back.
    if (!sameValue(cookieState, state)) {
      this.auth.noteLoginFailure(flow.provider);
      throw new OAuthSignInError('failed');
    }
    if (query.error !== undefined) throw new OAuthSignInError('denied');
    const code = query.code;
    if (typeof code !== 'string' || !code || code.length > MAX_CODE_LENGTH) {
      throw new OAuthSignInError('failed');
    }
    const provider = this.provider(flow.provider);
    if (!provider || !this.setup.redirectUri) {
      throw new OAuthSignInError('failed');
    }
    let subject: string;
    try {
      subject = await this.identify(provider, code, flow, now);
    } catch {
      this.auth.noteLoginFailure(flow.provider);
      throw new OAuthSignInError('failed');
    }
    const userId = this.auth.setupRequired()
      ? undefined
      : linkedUserId(this.db, flow.provider, subject);
    if (!userId) {
      this.auth.noteLoginFailure(flow.provider);
      throw new OAuthSignInError('not_linked');
    }
    try {
      return this.native.complete(flow.handle, userId, now, flow.provider);
    } catch {
      throw new OAuthSignInError('expired');
    }
  }

  private provider(id: string): OAuthProvider | undefined {
    return this.setup.providers.find((entry) => entry.id === id);
  }

  // The provider's stable id of the person; throws when it cannot be proven.
  private async identify(
    provider: OAuthProvider,
    code: string,
    flow: Flow,
    now: number,
  ): Promise<string> {
    const response = await this.fetch(provider.tokenUrl, {
      method: 'POST',
      headers: {
        'content-type': 'application/x-www-form-urlencoded',
        accept: 'application/json',
      },
      body: new URLSearchParams({
        grant_type: 'authorization_code',
        code,
        redirect_uri: this.setup.redirectUri!,
        client_id: provider.clientId,
        client_secret: provider.clientSecret,
        code_verifier: flow.verifier,
      }).toString(),
      signal: AbortSignal.timeout(EXCHANGE_TIMEOUT_MS),
    });
    if (!response.ok) throw new Error('token exchange refused');
    const body = (await response.json()) as Record<string, unknown>;
    if (provider.id === 'google') {
      return googleSubject(body.id_token, provider.clientId, flow.nonce, now);
    }
    const token = body.access_token;
    if (typeof token !== 'string' || !token) throw new Error('no token');
    const user = await this.fetch('https://api.github.com/user', {
      headers: {
        authorization: `Bearer ${token}`,
        accept: 'application/vnd.github+json',
        'user-agent': 'amadeus-server',
      },
      signal: AbortSignal.timeout(EXCHANGE_TIMEOUT_MS),
    });
    if (!user.ok) throw new Error('profile refused');
    const id = ((await user.json()) as { id?: unknown }).id;
    if (typeof id !== 'number' || !Number.isSafeInteger(id) || id <= 0) {
      throw new Error('no account id');
    }
    return String(id);
  }

  private sweep(now: number): void {
    for (const [key, flow] of this.flows) {
      if (flow.expiresAt <= now) this.flows.delete(key);
    }
  }
}

// The ID token came straight from Google's token endpoint over TLS in answer
// to this server's own authenticated request, so its claims are read without
// a signature check (OpenID Connect Core 3.1.3.7); issuer, audience, nonce
// and expiry are still checked.
function googleSubject(
  idToken: unknown,
  clientId: string,
  nonce: string,
  now: number,
): string {
  if (typeof idToken !== 'string') throw new Error('no id_token');
  const parts = idToken.split('.');
  if (parts.length !== 3) throw new Error('malformed id_token');
  const claims = JSON.parse(
    Buffer.from(parts[1], 'base64url').toString('utf8'),
  ) as Record<string, unknown>;
  const audience = Array.isArray(claims.aud) ? claims.aud : [claims.aud];
  if (
    typeof claims.iss !== 'string' ||
    !ISSUERS.has(claims.iss) ||
    !audience.includes(clientId) ||
    claims.nonce !== nonce ||
    typeof claims.exp !== 'number' ||
    claims.exp * 1000 <= now - CLOCK_SKEW_S * 1000 ||
    typeof claims.sub !== 'string' ||
    !claims.sub ||
    claims.sub.length > 255
  ) {
    throw new Error('id_token rejected');
  }
  return claims.sub;
}

function sameValue(given: string | undefined, expected: string): boolean {
  if (given === undefined) return false;
  const a = Buffer.from(given);
  const b = Buffer.from(expected);
  return a.length === b.length && timingSafeEqual(a, b);
}
