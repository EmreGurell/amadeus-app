import { appFetch } from './app-fetch.ts';
import type { HarnessEvent, MobileConnectionConfig, ReplayPage } from '../domain/entities.ts';
import type { HarnessEventsRepository } from '../domain/repositories.ts';
import { authorizedGet } from './http-client.ts';

// Wire shape from apps/dashboard/backend's HarnessController#events.
interface EventDto {
  seq: number;
  type: string;
  turn_id?: string;
  payload?: Record<string, unknown>;
}
interface ReplayPageDto {
  events: EventDto[];
  next_after_seq: number;
  has_more: boolean;
}

export function createHttpHarnessEventsRepository(fetcher: typeof fetch = appFetch): HarnessEventsRepository {
  return {
    async replay(config: MobileConnectionConfig, afterSeq: number, limit: number, signal?: AbortSignal): Promise<ReplayPage> {
      const query = new URLSearchParams({
        session_id: config.sessionId,
        after_seq: String(afterSeq),
        limit: String(limit),
      });
      const dto = await authorizedGet<ReplayPageDto>(config, `/harness/events?${query}`, fetcher, signal);
      const events: HarnessEvent[] = dto.events.map((event) => ({
        seq: event.seq, type: event.type, turnId: event.turn_id, payload: event.payload,
      }));
      return { events, nextAfterSeq: dto.next_after_seq, hasMore: dto.has_more };
    },
  };
}
