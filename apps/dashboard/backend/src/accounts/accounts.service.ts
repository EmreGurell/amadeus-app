import {
  BadGatewayException,
  BadRequestException,
  ConflictException,
  Inject,
  Injectable,
  InternalServerErrorException,
  NotFoundException,
} from '@nestjs/common';
import { createHash, randomUUID } from 'crypto';
import { readFileSync } from 'fs';
import { join } from 'path';
import { eq } from 'drizzle-orm';
import { DB } from '../db/database.module';
import type { DrizzleDb } from '../db/client';
import { accounts, type AccountRow } from '../db/schema';
import { EventsService } from '../events/events.service';
import { gatewayAuthHeaders, gatewayUrl } from '../gateway-client';
import {
  isApiProvider,
  isComingSoon,
  isLocalProvider,
  lookupProvider,
  PROVIDERS,
  requiresLogin,
  type ProviderEntry,
} from '../providers/catalog';

// The three credential kinds an account can carry (Amadeus#20). Mirrors
// accounts.AuthMode in the gateway; the two must stay in step.
const VALID_AUTH_MODES = new Set(['subscription-cli', 'oauth-token', 'api-key']);

function decodeJwtPayload(token: string): Record<string, unknown> | null {
  try {
    const payload = token.split('.')[1];
    return JSON.parse(Buffer.from(payload, 'base64url').toString('utf8')) as Record<string, unknown>;
  } catch {
    return null;
  }
}

// Kullanıcı isteğiyle (2026-09-01): hesap listesinde "claude-1" gibi elle
// uydurulmuş id yerine gerçekten giriş yapılan hesabın e-postası görünsün -
// bu yüzden finalizeLogin artık job.account_id'yi (kullanıcının hiç
// görmediği, sadece login sırasında config dizinini adlandırmak için
// kullanılan bir placeholder - bkz. AccountsPage.tsx) DEĞİL, CLI'ın kendi
// login akışının configDir'e yazdığı gerçek kimlik bilgisi dosyasından
// okunan e-postayı id olarak kullanıyor. Best-effort: dosya/alan
// beklenenden farklıysa (CLI sürüm değişikliği vb.) sessizce null döner,
// finalizeLogin placeholder'a geri düşer - bir okuma hatası asla hesap
// oluşturmayı engellemiyor.
//
// claude: `.claude.json`'ın kökünde `oauthAccount.emailAddress` (gerçek bir
// `claude auth login` sonrası dosyada canlı doğrulandı, 2026-09-01).
// codex: `auth.json`'da düz bir e-posta alanı yok - tek kaynak
// `tokens.id_token` JWT'sinin `email` claim'i (gerçek bir `codex login`
// sonrası aynı şekilde doğrulandı).
function extractAccountEmail(brand: string, configDir: string): string | null {
  try {
    if (brand === 'claude') {
      const data = JSON.parse(readFileSync(join(configDir, '.claude.json'), 'utf8')) as {
        oauthAccount?: { emailAddress?: string };
      };
      return data.oauthAccount?.emailAddress ?? null;
    }
    if (brand === 'codex') {
      const data = JSON.parse(readFileSync(join(configDir, 'auth.json'), 'utf8')) as {
        tokens?: { id_token?: string };
      };
      const idToken = data.tokens?.id_token;
      if (!idToken) return null;
      const email = decodeJwtPayload(idToken)?.email;
      return typeof email === 'string' ? email : null;
    }
  } catch {
    return null;
  }
  return null;
}

export interface CreateAccountInput {
  id: string;
  brand: string;
  model?: string;
  auth?: string;
  secret_ref?: string | null;
  base_url?: string | null;
  // Write only, 'api' brands only: handed to the gateway, which keeps it in
  // its own secrets directory (the backend's is another directory). Never
  // stored here, logged or returned.
  api_key?: string;
}

export type UpdateAccountInput = Partial<Omit<CreateAccountInput, 'id'>> & {
  active?: boolean;
};

// AccountView is what the API always returns (list/get/create/update alike)
// - gateway_synced read from the persisted column so a row whose last push
// to the gateway failed keeps showing that on GET /accounts too, not just
// on the write response (same "senkron bekliyor" badge convention as
// AgentView, Amadeus#9). in_cooldown/cooldown_until are NOT DB columns -
// Amadeus#11's original AccountStatus contract lives on here, enriched at
// read time from the gateway's live GET /v1/accounts (router.AccountStatuses,
// in-memory rate-limit state) - RightSidebar's Hesap Havuzu panel
// (useAccountStatuses.ts) depends on exactly these two fields and must not
// regress when Amadeus#16 adds full CRUD to this same endpoint.
export interface AccountView {
  id: string;
  brand: string;
  config_env: string | null;
  config_path: string | null;
  command: string;
  active: boolean;
  model: string | null;
  local: boolean;
  auth: string;
  secret_ref: string | null;
  base_url: string | null;
  created_at: Date;
  updated_at: Date;
  gateway_synced: boolean;
  in_cooldown: boolean;
  cooldown_until: string | null;
}

// GatewayAccountStatus mirrors the gateway's accountStatusResponse
// (internal/httpapi, Amadeus#11) - just the live fields this service
// doesn't otherwise have (cooldown state lives only in the gateway's
// in-memory router, never persisted to the DB).
interface GatewayAccountStatus {
  id: string;
  in_cooldown: boolean;
  cooldown_until: string | null;
}

// LoginJobView mirrors the gateway's accountLoginJobResponse JSON shape
// (internal/httpapi, Amadeus#16) - passed straight through, not persisted
// (the gateway's accountauth.JobTable is the only source of truth for an
// in-flight login).
export interface LoginJobView {
  session_id: string;
  account_id: string;
  brand: string;
  config_dir: string;
  status: string;
  auth_url?: string;
  user_code?: string;
  needs_code?: boolean;
  error_message?: string;
  install_command?: string;
  outdated?: boolean;
  installing?: boolean;
}

function assertNonEmptyString(value: unknown, field: string): void {
  if (typeof value !== 'string' || value.trim().length === 0) {
    throw new BadRequestException(`${field} boş olamaz`);
  }
}

// A key that is there but blank is no key: the form sends what was typed.
function apiKeyOf(input: { api_key?: unknown }): string | undefined {
  if (input.api_key === undefined || input.api_key === null) return undefined;
  if (typeof input.api_key !== 'string') throw new BadRequestException('api_key metin olmalı');
  return input.api_key.trim() || undefined;
}

function apiAccountIsLocal(brand: string, keyed: boolean): boolean {
  return !keyed || lookupProvider(brand)?.on_device === true;
}

// What the gateway is asked to write for an 'api' account, as far as its answer
// has to say the same.
interface ApiAccountFields {
  brand: string;
  command: string;
  active: boolean;
  local: boolean;
  auth: string;
  secret_ref: string | null;
  base_url: string | null;
}

// accounts.SecretRefFor in the gateway: the ref of the key it keeps for account
// id. Both sides are held to internal/accounts/testdata/gateway_key_refs.json.
export function gatewayKeyRef(id: string): string {
  return `gateway-key:${createHash('sha256').update(id, 'utf8').digest('hex').slice(0, 32)}`;
}
// What accounts.validatePreset lets through: http(s), a host, no credentials,
// no query.
const API_BASE_URL = /^https?:\/\/[^/?#@\s\p{Cc}]+(\/[^?#\p{Cc}]*)?\??(#[^\p{Cc}]*)?$/iu;

// What the gateway decided itself, out of its 2xx answer to a write; null when
// that is not an answer to this write (accountResponse in internal/httpapi,
// which leaves out local: false and an empty secret_ref or base_url). The
// gateway reads the stored row back with the whole roster and one it finds
// invalid costs it all the others, so nothing else may be stored.
function keptByGateway(
  answer: unknown,
  id: string,
  sent: ApiAccountFields,
  newKey: boolean,
): { secret_ref: string | null; base_url: string | null } | null {
  if (typeof answer !== 'object' || answer === null) return null;
  const { secret_ref = '', base_url = '', local = false, ...got } = answer as Record<string, unknown>;
  if (got.id !== id || local !== sent.local) return null;
  for (const field of ['brand', 'command', 'active', 'auth'] as const) {
    if (got[field] !== sent[field]) return null;
  }

  if (typeof secret_ref !== 'string') return null;
  // A keyed account has a ref: that of the new key, which is this account's
  // own (any other names a key the gateway would never load for it), or the
  // one it had. A keyless one, on a local server, has none.
  if (secret_ref !== (newKey ? gatewayKeyRef(id) : (sent.secret_ref ?? ''))) return null;
  if ((sent.auth === 'api-key') !== (secret_ref !== '')) return null;

  if (typeof base_url !== 'string') return null;
  if (base_url !== '') return API_BASE_URL.test(base_url) ? { secret_ref: secret_ref || null, base_url } : null;
  // None is the brand's own. A URL that was sent does not turn into that, and
  // a brand without one needs the account's.
  if (/^https?:\/\//i.test(sent.base_url?.trim() ?? '') || !lookupProvider(sent.brand)?.base_url) return null;
  return { secret_ref: secret_ref || null, base_url: null };
}

function toView(row: AccountRow, status?: GatewayAccountStatus): AccountView {
  return {
    id: row.id,
    brand: row.brand,
    config_env: row.config_env,
    config_path: row.config_path,
    command: row.command,
    active: row.active,
    model: row.model,
    local: row.local,
    auth: row.auth,
    secret_ref: row.secret_ref,
    base_url: row.base_url,
    created_at: row.created_at,
    updated_at: row.updated_at,
    gateway_synced: row.gateway_synced,
    in_cooldown: status?.in_cooldown ?? false,
    cooldown_until: status?.cooldown_until ?? null,
  };
}

// What a paired phone gets for an account (H3.1d-3): an allowlist, so a field
// added to AccountView later stays off the phone until it is put here. Left
// out: secret_ref (names the key file), config_path / config_env / command
// (paths and names on the gateway host) and base_url (may carry an internal
// path or host).
//
// Endpoint contract (H3.1d-3 fix 1): the phone never learns where an account's
// own URL points, nor a local target.
// - endpoint_host: the host name of the brand's compiled catalog base_url, and
//   only when the account talks to that host (no URL of its own, or one with
//   the same host name) and that host is a public domain name. Otherwise null.
// - endpoint_custom: true when the account carries a URL of its own whose host
//   is not the catalog's (another host, an unparsable URL, or a brand with no
//   catalog URL); false otherwise. A catalog default that is local (LM Studio's
//   localhost) is endpoint_host null, endpoint_custom false: the row's `local`
//   says the rest.
export interface PhoneAccountView {
  id: string;
  brand: string;
  active: boolean;
  model: string | null;
  local: boolean;
  auth: string;
  endpoint_host: string | null;
  endpoint_custom: boolean;
  created_at: Date;
  updated_at: Date;
  gateway_synced: boolean;
  in_cooldown: boolean;
  cooldown_until: string | null;
}

function hostnameOf(url: string): string | null {
  try {
    return new URL(url).hostname.toLowerCase() || null;
  } catch {
    return null;
  }
}

// Suffixes that name a private network or a reserved, never public, zone.
const NON_PUBLIC_SUFFIXES = [
  'local', 'localhost', 'localdomain', 'internal', 'intranet', 'lan', 'home', 'corp', 'private', 'arpa', 'invalid', 'test',
  'example',
];

// A public domain name as URL.hostname writes it: at least two LDH labels and
// an alphabetic top label (so no IPv4 or IPv6 literal), not localhost, not a
// single label, not under an internal suffix.
export function isPublicHostname(host: string): boolean {
  if (host.length > 253) return false;
  const labels = host.toLowerCase().split('.');
  if (labels.length < 2) return false;
  if (!labels.every((label) => /^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$/.test(label))) return false;
  const top = labels[labels.length - 1];
  if (!/^[a-z]{2,63}$/.test(top)) return false;
  return !NON_PUBLIC_SUFFIXES.includes(top);
}

function phoneEndpoint(view: AccountView): { endpoint_host: string | null; endpoint_custom: boolean } {
  const catalogUrl = isApiProvider(view.brand) ? lookupProvider(view.brand)?.base_url : undefined;
  const catalogHost = catalogUrl ? hostnameOf(catalogUrl) : null;
  const own = view.base_url?.trim();
  if (own) {
    const ownHost = hostnameOf(own);
    if (!ownHost || !catalogHost || ownHost !== catalogHost) return { endpoint_host: null, endpoint_custom: true };
  }
  return { endpoint_host: catalogHost && isPublicHostname(catalogHost) ? catalogHost : null, endpoint_custom: false };
}

export function phoneAccountView(view: AccountView): PhoneAccountView {
  return {
    id: view.id,
    brand: view.brand,
    active: view.active,
    model: view.model,
    local: view.local,
    auth: view.auth,
    ...phoneEndpoint(view),
    created_at: view.created_at,
    updated_at: view.updated_at,
    gateway_synced: view.gateway_synced,
    in_cooldown: view.in_cooldown,
    cooldown_until: view.cooldown_until,
  };
}

export interface AccountsUsageView {
  date: string;
  accounts: AccountUsageRow[];
}

export interface ProviderUsageWindow {
  kind: 'five_hour' | 'weekly' | 'weekly_model' | 'primary' | 'secondary';
  percent_used: number;
  resets_at: string | null;
  window_minutes?: number;
  label?: string;
}

export interface AccountUsageRow {
  id: string;
  brand: string;
  active: boolean;
  in_cooldown: boolean;
  cooldown_until: string | null;
  cooldown_kind: string | null;
  attempt_count: number;
  input_tokens: number;
  output_tokens: number;
  cost_usd: number | null;
  cost_complete: boolean;
  last_attempt_at: string | null;
  provider_quota_known: boolean;
  windows: ProviderUsageWindow[];
  quota_state: 'ok' | 'auth_expired' | 'unavailable' | 'unsupported';
  quota_updated_at: string | null;
  quota_message?: string;
  stale: boolean;
}

function toUsageRow(raw: AccountUsageRow): AccountUsageRow {
  return {
    id: raw.id,
    brand: raw.brand,
    active: Boolean(raw.active),
    in_cooldown: Boolean(raw.in_cooldown),
    cooldown_until: raw.cooldown_until ?? null,
    cooldown_kind: raw.cooldown_kind ?? null,
    attempt_count: raw.attempt_count ?? 0,
    input_tokens: raw.input_tokens ?? 0,
    output_tokens: raw.output_tokens ?? 0,
    cost_usd: raw.cost_usd ?? null,
    cost_complete: Boolean(raw.cost_complete),
    last_attempt_at: raw.last_attempt_at ?? null,
    provider_quota_known: Boolean(raw.provider_quota_known),
    windows: raw.windows ?? [],
    quota_state: raw.quota_state ?? 'unavailable',
    quota_updated_at: raw.quota_updated_at ?? null,
    ...(raw.quota_message ? { quota_message: raw.quota_message } : {}),
    stale: raw.stale ?? true,
  };
}

@Injectable()
export class AccountsService {
  constructor(
    @Inject(DB) private readonly db: DrizzleDb,
    private readonly events: EventsService,
  ) {}

  // list/get enrich each DB row with the gateway's live cooldown state -
  // best-effort (fetchGatewayStatuses returns [] if the gateway is
  // unreachable, same "not configured/unreachable is not an error"
  // convention as everywhere else in this codebase), so accounts still list
  // from the DB even when the gateway is down, just without cooldown badges.
  async list(): Promise<AccountView[]> {
    const rows = this.db.select().from(accounts).all();
    const statuses = await this.fetchGatewayStatuses();
    const byId = new Map(statuses.map((s) => [s.id, s]));
    return rows.map((row) => toView(row, byId.get(row.id)));
  }

  // usage is a thin proxy to GET /v1/accounts/usage (Amadeus#27 1c). Unlike
  // list()'s cooldown enrichment, this payload is entirely gateway-owned
  // (receipts live on the gateway host). Failures surface rather than
  // returning an empty list that would look like "every account used $0".
  async usage(refresh = false): Promise<AccountsUsageView> {
    const query = refresh ? '?refresh=true' : '';
    const res = await fetch(`${gatewayUrl()}/v1/accounts/usage${query}`, { headers: gatewayAuthHeaders() });
    if (!res.ok) {
      throw new Error(`Gateway rejected accounts usage (${res.status})`);
    }
    const body = (await res.json()) as AccountsUsageView;
    return {
      date: body.date,
      accounts: (body.accounts ?? []).map(toUsageRow),
    };
  }

  // providers is the compiled-in catalog (Amadeus#27 1d). Served from disk,
  // not the gateway, so the Accounts page can still render brand cards when
  // the local gateway is down.
  providers(): { providers: ProviderEntry[] } {
    return { providers: PROVIDERS };
  }

  async get(id: string): Promise<AccountView> {
    const row = this.getRow(id);
    const statuses = await this.fetchGatewayStatuses();
    return toView(row, statuses.find((s) => s.id === id));
  }

  private async fetchGatewayStatuses(): Promise<GatewayAccountStatus[]> {
    try {
      const res = await fetch(`${gatewayUrl()}/v1/accounts`, { headers: gatewayAuthHeaders() });
      if (!res.ok) return [];
      return (await res.json()) as GatewayAccountStatus[];
    } catch {
      return [];
    }
  }

  private getRow(id: string): AccountRow {
    const row = this.db.select().from(accounts).where(eq(accounts.id, id)).get();
    if (!row) throw new NotFoundException(`Hesap bulunamadı: ${id}`);
    return row;
  }

  // create handles ONLY local brands (no login step, e.g. "ollama") -
  // cloud brands must go through startLogin/finalizeLogin instead. This is
  // the one gate that keeps a cloud account from ever existing without a
  // real, completed CLI login behind it.
  async create(input: CreateAccountInput): Promise<AccountView> {
    assertNonEmptyString(input.id, 'id');
    assertNonEmptyString(input.brand, 'brand');

    const auth = input.auth ?? 'subscription-cli';
    if (!VALID_AUTH_MODES.has(auth)) {
      throw new BadRequestException(
        `auth "${auth}" geçersiz - subscription-cli, oauth-token veya api-key olmalı`,
      );
    }

    const keyBased = auth === 'api-key' || auth === 'oauth-token';
    if (!lookupProvider(input.brand) || isComingSoon(input.brand)) {
      throw new BadRequestException(
        `${input.brand} henüz desteklenen bir sağlayıcı değil — katalogda yok veya yakında`,
      );
    }
    if (isApiProvider(input.brand)) return this.createApiAccount(input);
    // cloud_cli + subscription-cli must go through startLogin/finalizeLogin
    // (Amadeus#16). api-key / oauth-token skip CLI login (Amadeus#20).
    if (requiresLogin(input.brand) && !keyBased) {
      throw new BadRequestException(
        `${input.brand} bulut hesapları doğrudan eklenemez - önce POST /accounts/login ile gerçek girişi tamamla`,
      );
    }
    if (keyBased && lookupProvider(input.brand)?.single_login) {
      throw new BadRequestException(`${input.brand} anahtarla eklenemez, yalnız kendi girişiyle çalışır`);
    }
    if (keyBased) {
      assertNonEmptyString(input.secret_ref ?? '', 'secret_ref');
      if (/[/\\]/.test(input.secret_ref!) || input.secret_ref!.includes('..')) {
        // Mirrors the gateway's own validateSecretRef: a ref is a file name,
        // not a path, or a stored row becomes an arbitrary-file-read.
        throw new BadRequestException('secret_ref sadece dosya adı olabilir, yol değil');
      }
    }

    return this.insertAndSync({
      id: input.id,
      brand: input.brand,
      config_env: null,
      config_path: null,
      // A key-based account is never executed as a CLI, so there is no command
      // to store. The gateway's own validation agrees (command is only
      // required for subscription-cli).
      command: keyBased ? '' : input.brand,
      active: true,
      model: input.model ?? null,
      local: isLocalProvider(input.brand),
      auth,
      secret_ref: input.secret_ref ?? null,
      base_url: input.base_url ?? null,
    });
  }

  // An 'api' account is written to the gateway FIRST: only it can keep the key
  // and it alone knows the rules (base URL, key needed or not). Nothing it
  // refused may reach this table - the gateway reads the whole roster back
  // from here, and one invalid row costs it all the others.
  private async createApiAccount(input: CreateAccountInput): Promise<AccountView> {
    const apiKey = apiKeyOf(input);
    const keyed = apiKey !== undefined || input.auth === 'api-key';
    if (input.auth !== undefined && input.auth !== 'api-key') {
      throw new BadRequestException(`${input.brand} hesabının CLI girişi yok - API anahtarıyla eklenir`);
    }
    if (input.secret_ref) {
      // Naming a file would let a base_url of the caller's choice receive
      // whatever secret lies in it.
      throw new BadRequestException('secret_ref verilemez - anahtarı api_key ile gönderin');
    }
    if (this.db.select().from(accounts).where(eq(accounts.id, input.id)).get()) {
      throw new ConflictException(`Hesap zaten var: ${input.id}`);
    }
    const fields = {
      id: input.id,
      brand: input.brand,
      config_env: null,
      config_path: null,
      command: '',
      active: true,
      model: input.model || null,
      local: apiAccountIsLocal(input.brand, keyed),
      // subscription-cli is the zero value the gateway reads a keyless local
      // account by; no CLI is involved.
      auth: keyed ? 'api-key' : 'subscription-cli',
      secret_ref: null,
      base_url: input.base_url || null,
    };
    const changeId = randomUUID();
    const kept = await this.writeApiAccount('POST', input.id, changeId, fields, apiKey);
    const now = new Date();
    const row = await this.storeOrRevert(input.id, changeId, () =>
      this.db
        .insert(accounts)
        .values({ ...fields, ...kept, gateway_synced: true, created_at: now, updated_at: now })
        .returning()
        .get(),
    );
    this.events.record('accounts', row.id, 'created');
    return toView(row);
  }

  private async updateApiAccount(current: AccountRow, input: UpdateAccountInput): Promise<AccountView> {
    const apiKey = apiKeyOf(input);
    if (input.auth !== undefined && input.auth !== current.auth) {
      throw new BadRequestException(`${current.brand} hesabının girişi yalnız API anahtarı verilerek değişir`);
    }
    if (input.secret_ref !== undefined && input.secret_ref !== current.secret_ref) {
      throw new BadRequestException('secret_ref değiştirilemez - yeni anahtarı api_key ile gönderin');
    }
    const keyed = apiKey !== undefined || current.auth === 'api-key';
    const next = {
      brand: current.brand,
      config_env: current.config_env,
      config_path: current.config_path,
      command: current.command,
      active: input.active ?? current.active,
      model: input.model !== undefined ? input.model || null : current.model,
      local: apiAccountIsLocal(current.brand, keyed),
      auth: keyed ? 'api-key' : current.auth,
      secret_ref: current.secret_ref,
      base_url: input.base_url !== undefined ? input.base_url || null : current.base_url,
    };
    const changeId = randomUUID();
    const kept = await this.writeApiAccount('PUT', current.id, changeId, next, apiKey);
    const row = await this.storeOrRevert(current.id, changeId, () =>
      this.db
        .update(accounts)
        .set({ ...next, ...kept, gateway_synced: true, updated_at: new Date() })
        .where(eq(accounts.id, current.id))
        .returning()
        .get(),
    );
    this.events.record('accounts', current.id, 'updated');
    return toView(row);
  }

  // The gateway has the write already. When this side cannot store it, the
  // gateway takes it back: the key that was replaced never left it, so only it
  // can. Should that fail as well, the key stays bound to the address it was
  // typed for and the gateway refuses to send it to the one stored here.
  // Nothing of the database's error is passed on: it quotes the row.
  private async storeOrRevert(
    id: string,
    changeId: string,
    store: () => AccountRow | undefined,
  ): Promise<AccountRow> {
    try {
      const row = store();
      if (row) return row;
    } catch {
      // Answered below, like an update that found its row gone.
    }
    throw new InternalServerErrorException(
      (await this.revertApiAccount(id, changeId))
        ? 'Hesap kaydedilemedi, değişiklik geri alındı'
        : 'Hesap kaydedilemedi ve sohbet servisindeki değişiklik geri alınamadı - uygulamayı yeniden başlatıp hesabı API anahtarıyla yeniden kaydedin',
    );
  }

  private revertApiAccount(id: string, changeId: string): Promise<boolean> {
    return this.gatewayLoginFetch(`/v1/accounts/${encodeURIComponent(id)}`, {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json', ...gatewayAuthHeaders() },
      body: JSON.stringify({ revert: changeId }),
    }).then(
      (res) => res.ok,
      () => false,
    );
  }

  // Returns what the gateway decided itself: the file it keeps the key in and
  // the base URL as it stores it. Its refusal is the caller's, word for word.
  // An answer that got lost, or is none to this write, leaves open what it
  // wrote: it is told to take that back, as nothing is stored here either.
  private async writeApiAccount(
    method: 'POST' | 'PUT',
    id: string,
    changeId: string,
    fields: ApiAccountFields,
    apiKey: string | undefined,
  ): Promise<{ secret_ref: string | null; base_url: string | null }> {
    const path = method === 'POST' ? '/v1/accounts' : `/v1/accounts/${encodeURIComponent(id)}`;
    const sent = { ...fields, change_id: changeId, ...(apiKey === undefined ? {} : { api_key: apiKey }) };
    let res: Response;
    try {
      res = await this.gatewayLoginFetch(path, {
        method,
        headers: { 'Content-Type': 'application/json', ...gatewayAuthHeaders() },
        body: JSON.stringify(sent),
      });
    } catch (error) {
      await this.revertApiAccount(id, changeId);
      throw error;
    }
    const body: unknown = await res.json().catch(() => null);
    if (!res.ok) {
      const reason = (body as { error?: string } | null)?.error || `sohbet servisi hesabı kabul etmedi (${res.status})`;
      if (res.status === 404) throw new ConflictException('sohbet servisi bu hesabı tanımıyor - uygulamayı yeniden başlatıp tekrar deneyin');
      if (res.status === 409) throw new ConflictException(reason);
      if (res.status >= 500) throw new BadGatewayException(reason);
      throw new BadRequestException(reason);
    }
    const kept = keptByGateway(body, id, fields, apiKey !== undefined);
    if (!kept) {
      await this.revertApiAccount(id, changeId);
      throw new BadGatewayException('sohbet servisinin yanıtı eksik ya da geçersiz, hesap kaydedilmedi');
    }
    return kept;
  }

  async update(id: string, input: UpdateAccountInput): Promise<AccountView> {
    const current = this.getRow(id); // 404 if missing
    if (isApiProvider(current.brand) || (input.brand !== undefined && isApiProvider(input.brand))) {
      if (input.brand !== undefined && input.brand !== current.brand) {
        throw new BadRequestException('Hesabın markası değiştirilemez - yeni bir hesap ekleyin');
      }
      return this.updateApiAccount(current, input);
    }
    const patch: Partial<typeof accounts.$inferInsert> = { updated_at: new Date() };
    if (input.brand !== undefined) {
      assertNonEmptyString(input.brand, 'brand');
      if (!lookupProvider(input.brand) || isComingSoon(input.brand)) {
        throw new BadRequestException(
          `${input.brand} henüz desteklenen bir sağlayıcı değil — katalogda yok veya yakında`,
        );
      }
      patch.brand = input.brand;
    }
    if (input.model !== undefined) patch.model = input.model;
    if (input.active !== undefined) patch.active = input.active;
    // Only assigned when the caller actually sent them. An unconditional
    // assignment would erase a stored credential on any partial update -
    // the 2026-09-01 bug class, where a PUT silently dropped fields it was
    // not asked to change.
    if (input.auth !== undefined) {
      assertNonEmptyString(input.auth, 'auth');
      patch.auth = input.auth;
    }
    if (input.secret_ref !== undefined) patch.secret_ref = input.secret_ref;
    if (input.base_url !== undefined) patch.base_url = input.base_url;

    const row = this.db.update(accounts).set(patch).where(eq(accounts.id, id)).returning().get();
    const view = await this.syncAndPersist(row, 'PUT', `/v1/accounts/${encodeURIComponent(id)}`, {
      brand: row.brand,
      config_env: row.config_env,
      config_path: row.config_path,
      command: row.command,
      active: row.active,
      model: row.model,
      local: row.local,
      auth: row.auth,
      secret_ref: row.secret_ref,
      base_url: row.base_url,
    });
    this.events.record('accounts', id, 'updated');
    return view;
  }

  async remove(id: string): Promise<void> {
    const row = this.getRow(id); // 404 if missing
    if (isApiProvider(row.brand)) {
      // Gateway first: it keeps the key, and a row deleted while it is away
      // would leave the key behind with nothing left to delete it by.
      const res = await this.gatewayLoginFetch(`/v1/accounts/${encodeURIComponent(id)}`, {
        method: 'DELETE',
        headers: gatewayAuthHeaders(),
      });
      if (!res.ok && res.status !== 404) {
        throw new BadGatewayException(`sohbet servisi hesabı silmedi (${res.status})`);
      }
      this.db.delete(accounts).where(eq(accounts.id, id)).run();
      this.events.record('accounts', id, 'deleted');
      return;
    }
    this.db.delete(accounts).where(eq(accounts.id, id)).run();
    this.events.record('accounts', id, 'deleted');
    // 404 from the gateway here means it already doesn't have this id -
    // desired end state (gateway doesn't have it either).
    await this.pushToGateway('DELETE', `/v1/accounts/${encodeURIComponent(id)}`, undefined, [404]);
  }

  // startLogin/pollLogin/cancelLogin are thin proxies to the gateway's own
  // accountauth.JobTable (internal/httpapi, Amadeus#16) - no DB involvement,
  // the job lives only in the gateway's memory while it runs.
  // A gateway that is down is a 502 with a plain message, not the 500 an
  // unhandled "fetch failed" turns into.
  private async gatewayLoginFetch(
    path: string,
    init: RequestInit,
  ): Promise<Response> {
    try {
      return await fetch(`${gatewayUrl()}${path}`, init);
    } catch {
      throw new BadGatewayException('sohbet servisine ulaşılamıyor');
    }
  }

  async startLogin(accountId: string, brand: string, install = false): Promise<LoginJobView> {
    assertNonEmptyString(accountId, 'account_id');
    assertNonEmptyString(brand, 'brand');
    if (isApiProvider(brand)) {
      throw new BadRequestException(`${brand} hesabının CLI girişi yok - API anahtarıyla eklenir`);
    }
    const res = await this.gatewayLoginFetch('/v1/accounts/login', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', ...gatewayAuthHeaders() },
      body: JSON.stringify({ account_id: accountId, brand, ...(install && { install }) }),
    });
    if (!res.ok) {
      throw new BadRequestException(`Gateway login başlatamadı (${res.status}): ${await res.text()}`);
    }
    return (await res.json()) as LoginJobView;
  }

  async pollLogin(sessionId: string): Promise<LoginJobView> {
    const res = await this.gatewayLoginFetch(`/v1/accounts/login/${encodeURIComponent(sessionId)}`, {
      headers: gatewayAuthHeaders(),
    });
    if (res.status === 404) throw new NotFoundException(`Login oturumu bulunamadı: ${sessionId}`);
    if (!res.ok) {
      throw new BadRequestException(`Gateway login durumunu veremedi (${res.status}): ${await res.text()}`);
    }
    return (await res.json()) as LoginJobView;
  }

  // The code the sign-in page showed when the browser is not on the gateway's
  // machine. A credential: it is passed on, never stored, logged or echoed.
  async sendLoginCode(sessionId: string, code: unknown): Promise<LoginJobView> {
    assertNonEmptyString(code, 'code');
    const res = await this.gatewayLoginFetch(`/v1/accounts/login/${encodeURIComponent(sessionId)}/code`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', ...gatewayAuthHeaders() },
      body: JSON.stringify({ code: (code as string).trim() }),
    });
    if (res.status === 404) throw new NotFoundException(`Login oturumu bulunamadı: ${sessionId}`);
    if (res.status === 409) throw new ConflictException('Bu giriş artık kod beklemiyor. Yeniden giriş yap.');
    if (!res.ok) throw new BadRequestException('Bu bir giriş kodu değil. Sayfadaki kodun tamamını kopyala.');
    return (await res.json()) as LoginJobView;
  }

  async cancelLogin(sessionId: string): Promise<LoginJobView> {
    const res = await this.gatewayLoginFetch(`/v1/accounts/login/${encodeURIComponent(sessionId)}/cancel`, {
      method: 'POST',
      headers: gatewayAuthHeaders(),
    });
    if (res.status === 404) throw new NotFoundException(`Login oturumu bulunamadı: ${sessionId}`);
    if (!res.ok) {
      throw new BadRequestException(`Gateway login iptal edemedi (${res.status}): ${await res.text()}`);
    }
    return (await res.json()) as LoginJobView;
  }

  // finalizeLogin is the ONLY path a cloud account is ever created through -
  // called once the caller (frontend, polling pollLogin) observes
  // status "done". Idempotent: a second call after the account already
  // exists (e.g. a double-click, or a retried request) returns the existing
  // row rather than erroring - the desired end state (account exists,
  // matching the completed login) is already true either way.
  async finalizeLogin(sessionId: string): Promise<AccountView> {
    const job = await this.pollLogin(sessionId);
    if (job.status !== 'done') {
      throw new BadRequestException(`Login henüz tamamlanmadı (status: ${job.status})`);
    }

    // job.account_id is only ever the caller's throwaway placeholder
    // (AccountsPage.tsx never asks the user for a real id anymore) - the
    // Real email and brand together identify the account. The first brand
    // to claim the plain email id keeps it; other brands get a stable
    // brand-prefixed id so later logins resolve to the same row.
    if (lookupProvider(job.brand)?.single_login) {
      // Another login of such a brand is the same login: its account, and the
      // directory its conversations are in, stay.
      const row = this.db.select().from(accounts).where(eq(accounts.brand, job.brand)).get();
      if (row) return toView(row);
    }
    const email = extractAccountEmail(job.brand, job.config_dir);
    let id = email ?? job.account_id;
    let existing: AccountRow | undefined;

    if (email) {
      const emailRow = this.db.select().from(accounts).where(eq(accounts.id, email)).get();
      const brandSpecificId = job.brand + ':' + email;
      const brandSpecificRow = this.db
        .select()
        .from(accounts)
        .where(eq(accounts.id, brandSpecificId))
        .get();

      // Keep the original email id for its brand. If another brand owns it,
      // use a stable brand-prefixed id and reuse that row on later logins.
      existing =
        emailRow?.brand === job.brand
          ? emailRow
          : brandSpecificRow?.brand === job.brand
            ? brandSpecificRow
            : undefined;
      if (existing) id = existing.id;
      else if (emailRow) id = brandSpecificId;
    } else {
      const placeholderRow = this.db
        .select()
        .from(accounts)
        .where(eq(accounts.id, id))
        .get();
      if (placeholderRow?.brand === job.brand) existing = placeholderRow;
    }

    if (existing) {
      // Same email and brand, but a genuinely NEW login session (fresh placeholder,
      // fresh config_dir) - this is the real re-login case: the CLI's own
      // refresh token died (session expired) and the owner reconnected through
      // the same "+"/Bağla button. Without this branch the row would keep
      // pointing at the OLD config_dir's now-dead credentials forever,
      // even though a perfectly good fresh login just finished - a login
      // that "succeeds" but silently fixes nothing. config_path !== here
      // means it truly is a different session; an exact double-submit of
      // the SAME job (same config_dir) still short-circuits with no write.
      if (existing.config_path === job.config_dir) return toView(existing);
      const refreshed = this.db
        .update(accounts)
        .set({ config_path: job.config_dir, updated_at: new Date() })
        .where(eq(accounts.id, id))
        .returning()
        .get();
      const view = await this.syncAndPersist(refreshed, 'PUT', `/v1/accounts/${encodeURIComponent(id)}`, {
        brand: refreshed.brand,
        config_env: refreshed.config_env,
        config_path: refreshed.config_path,
        command: refreshed.command,
        active: refreshed.active,
        model: refreshed.model,
        local: refreshed.local,
      });
      this.events.record('accounts', id, 'updated');
      return view;
    }

    return this.insertAndSync({
      id,
      brand: job.brand,
      config_env: lookupProvider(job.brand)?.config_env ?? null,
      config_path: job.config_dir,
      command: lookupProvider(job.brand)?.command ?? job.brand,
      active: true,
      model: null,
      local: false,
    });
  }

  private async insertAndSync(
    fields: Omit<typeof accounts.$inferInsert, 'gateway_synced' | 'created_at' | 'updated_at'>,
  ): Promise<AccountView> {
    const existing = this.db.select().from(accounts).where(eq(accounts.id, fields.id)).get();
    if (existing) throw new ConflictException(`Hesap zaten var: ${fields.id}`);

    const now = new Date();
    const row = this.db
      .insert(accounts)
      .values({ ...fields, gateway_synced: false, created_at: now, updated_at: now })
      .returning()
      .get();

    // 409 from the gateway here means it already independently knows this
    // id (e.g. loaded from accounts.yaml at boot before this DB row
    // existed) - that's the desired end state (gateway has it), not a sync
    // failure.
    const view = await this.syncAndPersist(
      row,
      'POST',
      '/v1/accounts',
      {
        id: row.id,
        brand: row.brand,
        config_env: row.config_env,
        config_path: row.config_path,
        command: row.command,
        active: row.active,
        model: row.model,
        local: row.local,
        auth: row.auth,
        secret_ref: row.secret_ref,
        base_url: row.base_url,
      },
      [409],
    );
    this.events.record('accounts', view.id, 'created');
    return view;
  }

  private async syncAndPersist(
    row: AccountRow,
    method: string,
    path: string,
    body: unknown,
    extraOkStatuses: number[] = [],
  ): Promise<AccountView> {
    const synced = await this.pushToGateway(method, path, body, extraOkStatuses);
    const finalRow = this.db
      .update(accounts)
      .set({ gateway_synced: synced })
      .where(eq(accounts.id, row.id))
      .returning()
      .get();
    return toView(finalRow);
  }

  // pushToGateway is best-effort: the DB write has already committed by the
  // time this runs, so a failed sync never blocks the caller-visible write -
  // it only shows up as gateway_synced: false on the returned/persisted view.
  private async pushToGateway(
    method: string,
    path: string,
    body: unknown,
    extraOkStatuses: number[],
  ): Promise<boolean> {
    try {
      const res = await fetch(`${gatewayUrl()}${path}`, {
        method,
        headers: { 'Content-Type': 'application/json', ...gatewayAuthHeaders() },
        body: body === undefined ? undefined : JSON.stringify(body),
      });
      return res.ok || extraOkStatuses.includes(res.status);
    } catch {
      return false;
    }
  }
}
