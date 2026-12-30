import {
  BadGatewayException,
  BadRequestException,
  Injectable,
  Logger,
  type OnModuleDestroy,
  type OnModuleInit,
} from '@nestjs/common';
import { randomBytes } from 'node:crypto';
import {
  authorizationUrl,
  discover,
  exchangeCode,
  newProof,
  OAuthError,
  refreshTokens,
  registerClient,
  secureUrl,
  type OAuthClient,
  type OAuthServer,
  type TokenSet,
} from './mcp-oauth-client';
import { SkillSecretsService } from './skill-secrets.service';
import { SkillsService, type SkillView } from './skills.service';

const FLOW_TTL_MS = 10 * 60_000;
const MAX_FLOWS = 20;
const TICK_MS = 60_000;
// A token is renewed this long before it ends, or at half of a shorter life,
// so that a turn starting now does not lose it halfway.
const RENEW_BEFORE_MS = 30 * 60_000;
// A service need not say how long its token lasts. One that can be renewed is
// then taken to last this long.
const UNSAID_LIFE_S = 60 * 60;

interface Flow {
  url: string;
  redirect_uri: string;
  verifier: string;
  server: OAuthServer;
  client: OAuthClient;
  created: number;
}

// What renewing needs; the access token itself is the connection's ordinary
// bearer_token. Kept beside it, readable by the owner alone.
interface SavedSignIn {
  token_endpoint: string;
  resource: string;
  client: OAuthClient;
  refresh_token: string | null;
  expires_at: number | null;
  renew_at: number | null;
}

export interface FinishSignInInput {
  flow_id: string;
  code: string;
  // A new connection's name and description, or the saved one to sign in to again.
  name?: string;
  description?: string;
  botless?: boolean; // a new one only
  skill_id?: string;
}

/** Signing in to an address-based MCP server in the browser, and keeping it signed in. */
@Injectable()
export class McpOAuthService implements OnModuleInit, OnModuleDestroy {
  private readonly logger = new Logger(McpOAuthService.name);
  private readonly flows = new Map<string, Flow>();
  private timer?: NodeJS.Timeout;
  private renewing?: Promise<void>;

  constructor(
    private readonly skills: SkillsService,
    private readonly secrets: SkillSecretsService,
  ) {}

  onModuleInit(): void {
    this.timer = setInterval(() => void this.renewDue(), TICK_MS);
    this.timer.unref();
    void this.renewDue();
  }

  onModuleDestroy(): void {
    clearInterval(this.timer);
  }

  // The desktop listens on redirect_uri, opens the address it gets back and
  // brings the code to finish().
  async start(input: { url: string; redirect_uri: string }): Promise<{ flow_id: string; state: string; authorization_url: string }> {
    const redirect = secureUrl(input?.redirect_uri);
    if (!redirect || redirect.protocol !== 'http:' || redirect.hostname !== '127.0.0.1') {
      throw new BadRequestException('redirect_uri geçersiz');
    }
    if (typeof input.url !== 'string') throw new BadRequestException('url geçersiz');
    const proof = newProof();
    const { server, client } = await this.asked(async () => {
      const found = await discover(input.url);
      return { server: found, client: await registerClient(found, input.redirect_uri) };
    });
    for (const [id, flow] of this.flows) if (Date.now() - flow.created > FLOW_TTL_MS) this.flows.delete(id);
    if (this.flows.size >= MAX_FLOWS) this.flows.delete(this.flows.keys().next().value!);
    const flowId = randomBytes(16).toString('hex');
    this.flows.set(flowId, {
      url: input.url,
      redirect_uri: input.redirect_uri,
      verifier: proof.verifier,
      server,
      client,
      created: Date.now(),
    });
    return { flow_id: flowId, state: proof.state, authorization_url: authorizationUrl(server, client, input.redirect_uri, proof) };
  }

  async finish(input: FinishSignInInput): Promise<SkillView> {
    const flow = this.flows.get(input?.flow_id);
    this.flows.delete(input?.flow_id);
    if (!flow || Date.now() - flow.created > FLOW_TTL_MS || typeof input.code !== 'string' || !input.code) {
      throw new BadRequestException('Girişin süresi doldu. Yeniden dene.');
    }
    // Before the code is spent: is there something to keep the sign-in in?
    if (input.skill_id !== undefined) this.skills.signInTarget(input.skill_id, flow.url);
    const tokens = await this.asked(() => exchangeCode(flow.server, flow.client, input.code, flow.verifier, flow.redirect_uri));
    const saved = JSON.stringify(this.saved(flow, tokens));
    if (input.skill_id !== undefined) return this.skills.signedIn(input.skill_id, flow.url, tokens.access_token, saved);
    return this.skills.create(
      {
        name: input.name ?? '',
        description: input.description ?? '',
        type: 'mcp',
        source: 'authored',
        tags: [],
        botless: input.botless === true,
        connection: { transport: 'http', url: flow.url, bearer_token_env: tokens.access_token },
      },
      { signIn: saved },
    );
  }

  // One round at a time: a refresh token may be good for one use only.
  renewDue(): Promise<void> {
    this.renewing ??= this.renewAll()
      .catch((error: unknown) => this.logger.warn(`Girişler yenilenemedi: ${String(error)}`))
      .finally(() => {
        this.renewing = undefined;
      });
    return this.renewing;
  }

  private async renewAll(): Promise<void> {
    for (const id of this.skills.signedInIds()) {
      try {
        await this.renew(id);
      } catch (error) {
        this.logger.warn(`${id}: giriş yenilenemedi: ${String(error)}`);
      }
    }
  }

  private async renew(id: string): Promise<void> {
    const raw = this.secrets.readSignIn(id);
    const saved = raw === null ? null : (JSON.parse(raw) as SavedSignIn);
    if (!saved) return this.skills.signInEnded(id, raw);
    if (saved.renew_at === null || Date.now() < saved.renew_at) return;
    if (!saved.refresh_token) {
      // Nothing to renew it with; it is good until its end.
      if (saved.expires_at !== null && Date.now() >= saved.expires_at) await this.skills.signInEnded(id, raw);
      return;
    }
    let tokens: TokenSet;
    try {
      tokens = await refreshTokens(saved.token_endpoint, saved.client, saved.refresh_token, saved.resource);
    } catch (error) {
      // Not reached or in trouble: the next round tries again.
      if (error instanceof OAuthError && error.rejected) await this.skills.signInEnded(id, raw);
      return;
    }
    const next: SavedSignIn = { ...saved, refresh_token: tokens.refresh_token ?? saved.refresh_token, ...lifetime(tokens, true) };
    await this.skills.signInRenewed(id, raw!, tokens.access_token, JSON.stringify(next));
  }

  private saved(flow: Flow, tokens: TokenSet): SavedSignIn {
    return {
      token_endpoint: flow.server.token_endpoint,
      resource: flow.server.resource,
      client: flow.client,
      refresh_token: tokens.refresh_token,
      ...lifetime(tokens, tokens.refresh_token !== null),
    };
  }

  private async asked<T>(work: () => Promise<T>): Promise<T> {
    try {
      return await work();
    } catch (error) {
      if (error instanceof OAuthError) throw new BadGatewayException(error.message);
      throw error;
    }
  }
}

function lifetime(tokens: TokenSet, renewable: boolean): { expires_at: number | null; renew_at: number | null } {
  const seconds = tokens.expires_in ?? (renewable ? UNSAID_LIFE_S : null);
  if (seconds === null) return { expires_at: null, renew_at: null };
  const life = seconds * 1000;
  const end = Date.now() + life;
  return { expires_at: end, renew_at: end - Math.min(RENEW_BEFORE_MS, life / 2) };
}
