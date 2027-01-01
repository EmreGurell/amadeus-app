import { appFetch } from './app-fetch.ts';
import type { MobileConnectionConfig, VaultSearchHit, VaultSearchResult } from '../domain/entities.ts';
import type { VaultSearchRepository } from '../domain/repositories.ts';

interface ResultDto { path?: unknown; title?: unknown; snippet?: unknown }
interface BodyDto { mode?: unknown; results?: unknown }

const LIMIT = 10;

function toHit(row: ResultDto): VaultSearchHit | null {
  if (typeof row.path !== 'string' || row.path === '') return null;
  return {
    path: row.path,
    title: typeof row.title === 'string' && row.title !== '' ? row.title : row.path.split('/').pop()!.replace(/\.md$/i, ''),
    snippet: typeof row.snippet === 'string' ? row.snippet : '',
  };
}

// POST /gateway/v1/vault/search (see d7-vault-search-contract). Servers without it, or that do not let a paired
// phone call it, answer 403/404/405: that is remembered for the run so typing does not keep asking.
export function createHttpVaultSearchRepository(fetcher: typeof fetch = appFetch, basePath = '/gateway/v1'): VaultSearchRepository {
  const unsupported = new Set<string>();
  return {
    async search(config: MobileConnectionConfig, query: string, signal?: AbortSignal): Promise<VaultSearchResult | null> {
      const base = config.baseUrl.replace(/\/+$/, '');
      if (unsupported.has(base)) return null;
      const response = await fetcher(`${base}${basePath}/vault/search`, {
        method: 'POST', signal, body: JSON.stringify({ q: query, limit: LIMIT }),
        headers: { Authorization: `Bearer ${config.deviceToken}`, 'Content-Type': 'application/json' },
      });
      if (response.status === 403 || response.status === 404 || response.status === 405) { unsupported.add(base); return null; }
      // 503: vault not connected or index not ready yet; may be fine on the next query.
      if (response.status === 503) return null;
      if (!response.ok) throw new Error(`Sunucu yanıtı: ${response.status}`);
      const body = (await response.json()) as BodyDto;
      if (!Array.isArray(body.results)) return null;
      const hits = body.results.flatMap((row: ResultDto) => { const hit = toHit(row); return hit ? [hit] : []; });
      return { mode: body.mode === 'hybrid' ? 'hybrid' : 'keyword', hits };
    },
  };
}
