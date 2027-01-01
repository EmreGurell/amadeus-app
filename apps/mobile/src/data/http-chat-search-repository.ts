import { appFetch } from './app-fetch.ts';
import type { ChatSearchHit, MobileConnectionConfig } from '../domain/entities.ts';
import type { ChatSearchRepository } from '../domain/repositories.ts';
import { authorizedGet } from './http-client.ts';

interface HitDto {
  id: number;
  title: string;
  brand: string;
  created_at: string;
  match: {
    kind: 'title' | 'message'; role: 'user' | 'assistant' | null; snippet: string; match_start: number; match_length: number;
  };
}

const SEARCH_LIMIT = 30;

// Backend GET chat/sessions/search: titles and message text, newest matches first.
export function createHttpChatSearchRepository(fetcher: typeof fetch = appFetch): ChatSearchRepository {
  return {
    async search(config: MobileConnectionConfig, query: string, signal?: AbortSignal): Promise<ChatSearchHit[]> {
      const dtos = await authorizedGet<HitDto[]>(
        config, `/chat/sessions/search?q=${encodeURIComponent(query)}&limit=${SEARCH_LIMIT}`, fetcher, signal);
      return dtos.map((dto) => ({
        id: dto.id, title: dto.title, brand: dto.brand, createdAt: dto.created_at,
        match: { kind: dto.match.kind, role: dto.match.role, snippet: dto.match.snippet,
          matchStart: dto.match.match_start, matchLength: dto.match.match_length },
      }));
    },
  };
}
