import {
  Inject,
  Injectable,
  Logger,
  NotFoundException,
  Optional,
  ServiceUnavailableException,
} from '@nestjs/common';
import { randomBytes } from 'node:crypto';
import { DB } from '../db/database.module';
import type { DrizzleDb } from '../db/client';
import { githubClientId } from '../github-auth/github-auth.service';
import { AuthService, type SessionView } from './auth.service';
import {
  linkIdentity,
  linkedUserId,
  suggestUsername,
  unlinkIdentity,
} from './provider-identities';

export { suggestUsername };

// M10-112 phase B: "Sign in with GitHub" through the device flow. This is a
// separate flow from the repo connection in github-auth/: it asks for no
// scope, reads only the numeric account id, and never stores the GitHub
// token. The id is linked to a local user (user_identities); the password
// stays the recovery path.

export const GITHUB_PROVIDER = 'github';
const DEVICE_CODE_URL = 'https://github.com/login/device/code';
const ACCESS_TOKEN_URL = 'https://github.com/login/oauth/access_token';
const USER_URL = 'https://api.github.com/user';
// /auth/providers/github/start is public: bound the number of live flows so
// a stream of starts cannot grow memory or burn the app's GitHub quota.
const MAX_FLOWS = 20;
// After approval, a first-run flow waits for the user to confirm a username.
const VERIFIED_TTL_MS = 10 * 60_000;
const MAX_HANDLE_LENGTH = 64;
// GitHub calls run inside user requests; a stalled one must not hang them.
const GITHUB_TIMEOUT_MS = 10_000;

type Intent = 'login' | 'setup' | 'link';
type FetchLike = (url: string, init: RequestInit) => Promise<Response>;
export const GITHUB_FETCH = 'GITHUB_SIGN_IN_FETCH';

interface Flow {
  id: string;
  intent: Intent;
  userId?: string;
  deviceCode: string;
  intervalSec: number;
  expiresAt: number;
  nextPollAt: number;
  verified?: { subject: string; handle: string | null };
}

export interface StartedFlow {
  flow_id: string;
  user_code: string;
  verification_uri: string;
  expires_in: number;
  interval: number;
}

export type PollResult =
  | { status: 'pending' | 'expired' | 'denied' | 'error' }
  // The GitHub account is not linked to any local user.
  | { status: 'not_linked' }
  | { status: 'signed_in'; session: SessionView }
  | { status: 'verified'; suggested_username: string }
  | { status: 'linked' }
  // The GitHub account already belongs to another local user.
  | { status: 'linked_elsewhere' };

@Injectable()
export class GithubSignInService {
  private readonly logger = new Logger(GithubSignInService.name);
  private readonly flows = new Map<string, Flow>();
  // Starts waiting on GitHub count against MAX_FLOWS too, so concurrent
  // requests cannot all pass the check before any flow is stored.
  private startsInFlight = 0;
  private readonly fetch: FetchLike;

  constructor(
    @Inject(DB) private readonly db: DrizzleDb,
    private readonly auth: AuthService,
    @Optional() @Inject(GITHUB_FETCH) fetchImpl?: FetchLike,
  ) {
    this.fetch = fetchImpl ?? ((url, init) => fetch(url, init));
  }

  async start(
    intent: Intent,
    userId?: string,
    now = Date.now(),
  ): Promise<StartedFlow> {
    githubClientId();
    this.prune(now);
    if (this.flows.size + this.startsInFlight >= MAX_FLOWS) {
      throw new ServiceUnavailableException(
        'Çok fazla açık GitHub girişi var; biraz sonra tekrar deneyin',
      );
    }
    this.startsInFlight += 1;
    try {
      return await this.requestDeviceCode(intent, userId, now);
    } finally {
      this.startsInFlight -= 1;
    }
  }

  private async requestDeviceCode(
    intent: Intent,
    userId: string | undefined,
    now: number,
  ): Promise<StartedFlow> {
    let res: Response;
    try {
      res = await this.fetch(DEVICE_CODE_URL, {
        method: 'POST',
        signal: AbortSignal.timeout(GITHUB_TIMEOUT_MS),
        headers: {
          Accept: 'application/json',
          'Content-Type': 'application/x-www-form-urlencoded',
        },
        // No scope: the public profile is enough to read the account id.
        body: new URLSearchParams({ client_id: githubClientId(), scope: '' }),
      });
    } catch {
      throw new ServiceUnavailableException('GitHub girişi başlatılamadı');
    }
    const body = (res.ok ? await res.json().catch(() => null) : null) as {
      device_code?: unknown;
      user_code?: unknown;
      verification_uri?: unknown;
      expires_in?: unknown;
      interval?: unknown;
    } | null;
    if (
      !body ||
      typeof body.device_code !== 'string' ||
      typeof body.user_code !== 'string' ||
      typeof body.verification_uri !== 'string' ||
      !body.verification_uri.startsWith('https://github.com/') ||
      typeof body.expires_in !== 'number' ||
      typeof body.interval !== 'number'
    ) {
      throw new ServiceUnavailableException('GitHub girişi başlatılamadı');
    }
    const flow: Flow = {
      id: randomBytes(16).toString('hex'),
      intent,
      userId,
      deviceCode: body.device_code,
      intervalSec: Math.max(1, body.interval),
      expiresAt: now + body.expires_in * 1000,
      nextPollAt: 0,
    };
    this.flows.set(flow.id, flow);
    return {
      flow_id: flow.id,
      user_code: body.user_code,
      verification_uri: body.verification_uri,
      expires_in: body.expires_in,
      interval: flow.intervalSec,
    };
  }

  // Public poll for login/setup flows. Link flows only answer to their owner.
  async poll(
    flowId: unknown,
    label: string | undefined,
    owner?: string,
    now = Date.now(),
  ): Promise<PollResult> {
    this.prune(now);
    const flow =
      typeof flowId === 'string' ? this.flows.get(flowId) : undefined;
    if (!flow || (flow.intent === 'link') !== (owner !== undefined)) {
      throw new NotFoundException('GitHub girişi bulunamadı');
    }
    if (flow.intent === 'link' && flow.userId !== owner) {
      throw new NotFoundException('GitHub girişi bulunamadı');
    }
    if (flow.verified) {
      return {
        status: 'verified',
        suggested_username: suggestUsername(flow.verified.handle),
      };
    }
    if (now > flow.expiresAt) {
      this.flows.delete(flow.id);
      return { status: 'expired' };
    }
    if (now < flow.nextPollAt) return { status: 'pending' };
    flow.nextPollAt = now + flow.intervalSec * 1000;

    const token = await this.exchange(flow, now);
    if (typeof token !== 'string') return token;
    const account = await this.githubAccount(token);
    // cancel() may have run while GitHub answered: change nothing for it.
    if (this.flows.get(flow.id) !== flow) return { status: 'expired' };
    if (!account) {
      this.flows.delete(flow.id);
      return { status: 'error' };
    }
    return this.finish(flow, account, label, now);
  }

  // First run after a verified setup flow: the user confirmed the username.
  completeSetup(
    flowId: unknown,
    username: unknown,
    label: string | undefined,
    now = Date.now(),
  ): SessionView {
    this.prune(now);
    const flow =
      typeof flowId === 'string' ? this.flows.get(flowId) : undefined;
    if (!flow || flow.intent !== 'setup' || !flow.verified) {
      throw new NotFoundException('GitHub girişi bulunamadı');
    }
    const session = this.auth.setupWithIdentity(
      typeof username === 'string' ? username : '',
      { provider: GITHUB_PROVIDER, ...flow.verified },
      label,
      new Date(now),
    );
    this.flows.delete(flow.id);
    this.logger.log(`first account created with GitHub (${session.user.id})`);
    return session;
  }

  // The UI abandoned the flow: free its slot now instead of at expiry.
  cancel(flowId: unknown): void {
    if (typeof flowId === 'string') this.flows.delete(flowId);
  }

  unlink(userId: string): void {
    if (unlinkIdentity(this.db, userId, GITHUB_PROVIDER)) {
      this.logger.log(`GitHub unlinked (${userId})`);
      this.auth.noteProvider(userId, GITHUB_PROVIDER, 'unlinked');
    }
  }

  private async exchange(
    flow: Flow,
    now: number,
  ): Promise<string | { status: 'pending' | 'expired' | 'denied' | 'error' }> {
    type TokenReply = { access_token?: unknown; error?: unknown } | null;
    let body: TokenReply = null;
    try {
      const res = await this.fetch(ACCESS_TOKEN_URL, {
        method: 'POST',
        signal: AbortSignal.timeout(GITHUB_TIMEOUT_MS),
        headers: {
          Accept: 'application/json',
          'Content-Type': 'application/x-www-form-urlencoded',
        },
        body: new URLSearchParams({
          client_id: githubClientId(),
          device_code: flow.deviceCode,
          grant_type: 'urn:ietf:params:oauth:grant-type:device_code',
        }),
      });
      body = (await res.json().catch(() => null)) as TokenReply;
    } catch {
      // Network trouble is transient; the next poll tries again.
      return { status: 'pending' };
    }
    if (typeof body?.access_token === 'string' && body.access_token) {
      return body.access_token;
    }
    switch (body?.error) {
      case 'authorization_pending':
        return { status: 'pending' };
      case 'slow_down':
        flow.intervalSec += 5;
        flow.nextPollAt = now + flow.intervalSec * 1000;
        return { status: 'pending' };
      case 'expired_token':
        this.flows.delete(flow.id);
        return { status: 'expired' };
      case 'access_denied':
        this.flows.delete(flow.id);
        return { status: 'denied' };
      default:
        this.flows.delete(flow.id);
        this.logger.warn('GitHub sign-in failed with an unexpected reply');
        return { status: 'error' };
    }
  }

  private async githubAccount(
    token: string,
  ): Promise<{ subject: string; handle: string | null } | undefined> {
    try {
      const res = await this.fetch(USER_URL, {
        method: 'GET',
        signal: AbortSignal.timeout(GITHUB_TIMEOUT_MS),
        headers: {
          Accept: 'application/vnd.github+json',
          Authorization: `Bearer ${token}`,
          'User-Agent': 'Amadeus',
          'X-GitHub-Api-Version': '2022-11-28',
        },
      });
      if (!res.ok) return undefined;
      const body = (await res.json()) as { id?: unknown; login?: unknown };
      if (!Number.isSafeInteger(body.id) || (body.id as number) <= 0) {
        return undefined;
      }
      const handle =
        typeof body.login === 'string' && body.login
          ? body.login.slice(0, MAX_HANDLE_LENGTH)
          : null;
      return { subject: String(body.id), handle };
    } catch {
      return undefined;
    }
  }

  private finish(
    flow: Flow,
    account: { subject: string; handle: string | null },
    label: string | undefined,
    now: number,
  ): PollResult {
    if (flow.intent === 'link') {
      this.flows.delete(flow.id);
      const status = linkIdentity(
        this.db,
        flow.userId!,
        GITHUB_PROVIDER,
        account,
        new Date(now),
      );
      if (status === 'linked') {
        this.logger.log(`GitHub linked (${flow.userId})`);
        this.auth.noteProvider(flow.userId!, GITHUB_PROVIDER, 'linked');
      }
      return { status };
    }

    if (flow.intent === 'setup' && this.auth.setupRequired()) {
      flow.verified = account;
      // The device code is spent; keep the flow only for the username step.
      flow.expiresAt = now + VERIFIED_TTL_MS;
      return {
        status: 'verified',
        suggested_username: suggestUsername(account.handle),
      };
    }

    this.flows.delete(flow.id);
    const userId = linkedUserId(this.db, GITHUB_PROVIDER, account.subject);
    const session = userId
      ? this.auth.loginAsUser(userId, label, new Date(now), 'github')
      : undefined;
    if (!session) return { status: 'not_linked' };
    this.logger.log(`signed in with GitHub (${session.user.id})`);
    return { status: 'signed_in', session };
  }

  private prune(now: number): void {
    for (const [id, flow] of this.flows) {
      if (flow.expiresAt < now) this.flows.delete(id);
    }
  }
}
