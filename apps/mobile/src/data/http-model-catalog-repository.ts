import { appFetch } from './app-fetch.ts';
import type { BrandAccount, CatalogModel, MobileConnectionConfig, ModelCatalog } from '../domain/entities.ts';
import type { ModelCatalogRepository } from '../domain/repositories.ts';
import { authorizedGet } from './http-client.ts';

// Both answers are read as untrusted input. Bounds: a provider like OpenRouter lists a few hundred models; no model
// states more than a handful of effort levels. An effort level has the gateway's shape (modelcaps.EffortName: ASCII
// letters, digits, "-" and "_", at most 32).
export const MAX_ACCOUNTS = 500;
export const MAX_MODELS = 2000;
export const MAX_EFFORTS = 16;
const MAX_TEXT = 256;
const EFFORT_NAME = /^[A-Za-z0-9_-]{1,32}$/;

export class MalformedCatalogError extends Error {
  constructor(reason: string) {
    super(`Model listesi okunamadı: ${reason}`);
    this.name = 'MalformedCatalogError';
  }
}

const isObject = (value: unknown): value is Record<string, unknown> => typeof value === 'object' && value !== null && !Array.isArray(value);
const isText = (value: unknown): value is string => typeof value === 'string' && value.length > 0 && value.length <= MAX_TEXT;

// A model's levels: not a list, or a list past the bound, counts as none stated (no effort choice, nothing guessed);
// a single malformed level is skipped, a repeated one kept once.
export function parseEfforts(raw: unknown): string[] {
  if (!Array.isArray(raw) || raw.length > MAX_EFFORTS) return [];
  const efforts: string[] = [];
  for (const effort of raw) {
    if (typeof effort === 'string' && EFFORT_NAME.test(effort) && !efforts.includes(effort)) efforts.push(effort);
  }
  return efforts;
}

// `GET /v1/models` (gateway modelsResponse). The answer as a whole is refused (MalformedCatalogError, the callers'
// error path: no list, so no effort choice) when it is not an object, has no model list, lists past the bound, or names
// another account than the one asked for. A single model entry without a usable id is skipped; a missing label falls
// back to the id. `defaultEffort` is kept only with an effort's shape.
export function parseCatalog(raw: unknown, accountId: string): ModelCatalog {
  if (!isObject(raw)) throw new MalformedCatalogError('nesne değil');
  if (raw.account_id !== accountId) throw new MalformedCatalogError('başka bir hesabın listesi');
  const list = raw.models;
  if (!Array.isArray(list)) throw new MalformedCatalogError('models listesi yok');
  if (list.length > MAX_MODELS) throw new MalformedCatalogError('liste çok uzun');
  const models: CatalogModel[] = [];
  for (const entry of list) {
    if (!isObject(entry) || !isText(entry.id) || models.some((model) => model.id === entry.id)) continue;
    const efforts = parseEfforts(entry.reasoning_efforts);
    const fallback = entry.default_reasoning_effort;
    models.push({
      id: entry.id, label: isText(entry.label) ? entry.label : entry.id, efforts,
      ...(typeof fallback === 'string' && EFFORT_NAME.test(fallback) ? { defaultEffort: fallback } : {}),
    });
  }
  return { accountId, models };
}

// `GET /accounts` (backend), the checks every reader of that answer shares (the model picker here, the account screen in
// http-accounts-repository.ts). Not a list, or past the bound: refused. A row without a string id and brand is skipped.
export function accountRows(raw: unknown): Array<Record<string, unknown> & { id: string; brand: string }> {
  if (!Array.isArray(raw)) throw new MalformedCatalogError('hesap listesi değil');
  if (raw.length > MAX_ACCOUNTS) throw new MalformedCatalogError('hesap listesi çok uzun');
  return raw.filter((row): row is Record<string, unknown> & { id: string; brand: string } =>
    isObject(row) && isText(row.id) && isText(row.brand));
}

// One checked row: `active` counts only when it is true; `model` only when it is text.
export function brandAccountOf(row: Record<string, unknown> & { id: string; brand: string }): BrandAccount {
  return { id: row.id, brand: row.brand, active: row.active === true, ...(isText(row.model) ? { model: row.model } : {}) };
}

export function parseAccounts(raw: unknown): BrandAccount[] {
  return accountRows(raw).map(brandAccountOf);
}

// Accounts come from the backend (GET /accounts); the catalog of one account from
// the gateway through the device allowlist (GET /gateway/v1/models).
export function createHttpModelCatalogRepository(fetcher: typeof fetch = appFetch, gatewayPrefix = '/gateway/v1'): ModelCatalogRepository {
  return {
    async accounts(config: MobileConnectionConfig): Promise<BrandAccount[]> {
      return parseAccounts(await authorizedGet<unknown>(config, '/accounts', fetcher));
    },
    async models(config: MobileConnectionConfig, brand: string, accountId: string): Promise<ModelCatalog> {
      const params = new URLSearchParams({ brand, account_id: accountId });
      return parseCatalog(await authorizedGet<unknown>(config, `${gatewayPrefix}/models?${params.toString()}`, fetcher), accountId);
    },
  };
}
