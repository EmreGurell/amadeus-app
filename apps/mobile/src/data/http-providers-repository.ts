import { appFetch } from './app-fetch.ts';
import type { MobileConnectionConfig } from '../domain/entities.ts';
import type { ProvidersRepository } from '../domain/repositories.ts';
import { authorizedGet } from './http-client.ts';

// Upper bounds for an answer that is read as untrusted input. The built-in catalog has a dozen rows and short ids.
export const MAX_PROVIDERS = 100;
const PROVIDER_ID = /^[a-z0-9][a-z0-9._-]{0,63}$/;

export class MalformedProvidersError extends Error {
  constructor(reason: string) {
    super(`Sağlayıcı kataloğu okunamadı: ${reason}`);
    this.name = 'MalformedProvidersError';
  }
}

// `{ providers: [{ id, kind, ... }] }` (backend accounts.service.ts providers()). A wrong overall shape or a list past
// the bound throws (the caller keeps its fallback); a single row with a wrong id or kind is skipped.
export function parseApiBrands(raw: unknown): string[] {
  if (typeof raw !== 'object' || raw === null || Array.isArray(raw)) throw new MalformedProvidersError('nesne değil');
  const providers = (raw as { providers?: unknown }).providers;
  if (!Array.isArray(providers)) throw new MalformedProvidersError('providers listesi yok');
  if (providers.length > MAX_PROVIDERS) throw new MalformedProvidersError('liste çok uzun');
  const ids: string[] = [];
  for (const row of providers) {
    if (typeof row !== 'object' || row === null) continue;
    const { id, kind } = row as { id?: unknown; kind?: unknown };
    if (kind !== 'api' || typeof id !== 'string' || !PROVIDER_ID.test(id) || ids.includes(id)) continue;
    ids.push(id);
  }
  return ids;
}

export function createHttpProvidersRepository(fetcher: typeof fetch = appFetch): ProvidersRepository {
  return {
    async apiBrands(config: MobileConnectionConfig): Promise<string[]> {
      return parseApiBrands(await authorizedGet<unknown>(config, '/accounts/providers', fetcher));
    },
  };
}
