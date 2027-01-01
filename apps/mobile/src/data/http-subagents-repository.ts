import { appFetch } from './app-fetch.ts';
import { parseBoardTasks, parseSubagentNotice } from '@amadeus/chat-core';
import type { MobileConnectionConfig } from '../domain/entities.ts';
import type { Subagent, SubagentEvent, SubagentsRepository, SubagentsSnapshot, SubagentState } from '../domain/subagents.ts';
import { authorizedGet, authorizedPost } from './http-client.ts';

// GET /gateway/v1/chat/subagents is on the device allowlist (gateway-proxy.ts); the sub-agents' own journals
// come through the backend's /harness/events, the route the replay connection already uses.
interface SubagentDto {
  agent_id: string;
  session_id: string;
  task?: string;
  state?: string;
  awaiting_approval?: boolean;
  active_turn_id?: string;
  queued_turn_id?: string;
  joined_at?: string;
  left_at?: string;
  turn_started_at?: string;
  last_activity_at?: string;
  last_message?: string;
  last_notice?: unknown;
}
interface SubagentsDto {
  room?: { id?: string } | null;
  subagents?: SubagentDto[] | null;
  tasks?: unknown;
}
interface EventDto {
  seq: number;
  type: string;
  turn_id?: string;
  item_id?: string;
  payload?: unknown;
}
interface EventsDto { events?: EventDto[] }

const STATES: readonly SubagentState[] = ['working', 'done', 'failed', 'left'];

export function mapSubagent(dto: SubagentDto): Subagent {
  const lastNotice = parseSubagentNotice(dto.last_notice);
  return {
    agentId: dto.agent_id,
    sessionId: dto.session_id,
    task: dto.task ?? '',
    state: STATES.find((state) => state === dto.state) ?? 'done',
    awaitingApproval: dto.awaiting_approval === true,
    activeTurnId: dto.active_turn_id || null,
    queuedTurnId: dto.queued_turn_id || null,
    joinedAt: dto.joined_at ?? '',
    leftAt: dto.left_at || null,
    turnStartedAt: dto.turn_started_at || null,
    lastActivityAt: dto.last_activity_at || null,
    lastMessage: dto.last_message ?? '',
    ...(lastNotice ? { lastNotice } : {}),
  };
}

export function createHttpSubagentsRepository(fetcher: typeof fetch = appFetch, basePath = '/gateway/v1'): SubagentsRepository {
  return {
    async list(config: MobileConnectionConfig, cliSessionId: string, signal?: AbortSignal): Promise<SubagentsSnapshot> {
      const dto = await authorizedGet<SubagentsDto>(config, `${basePath}/chat/subagents?cli_session_id=${encodeURIComponent(cliSessionId)}`, fetcher, signal);
      const tasks = parseBoardTasks(dto.tasks);
      return { roomId: dto.room?.id ?? null, subagents: (dto.subagents ?? []).map(mapSubagent), ...(tasks.length > 0 ? { tasks } : {}) };
    },
    async events(config: MobileConnectionConfig, sessionId: string, afterSeq: number, limit: number, signal?: AbortSignal): Promise<SubagentEvent[]> {
      const query = new URLSearchParams({ session_id: sessionId, after_seq: String(afterSeq), limit: String(limit) });
      const dto = await authorizedGet<EventsDto>(config, `/harness/events?${query}`, fetcher, signal);
      return (dto.events ?? []).map((event) => ({
        seq: event.seq, type: event.type,
        ...(event.turn_id ? { turnId: event.turn_id } : {}),
        ...(event.item_id ? { itemId: event.item_id } : {}),
        payload: event.payload !== null && typeof event.payload === 'object' && !Array.isArray(event.payload)
          ? event.payload as Record<string, unknown> : {},
      }));
    },
    async stop(config: MobileConnectionConfig, roomId: string, agentId: string): Promise<void> {
      await authorizedPost(config, `${basePath}/rooms/${encodeURIComponent(roomId)}/agents/${encodeURIComponent(agentId)}/interrupt`, {}, fetcher);
    },
  };
}
