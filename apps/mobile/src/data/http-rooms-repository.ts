import { appFetch } from './app-fetch.ts';
import type { MobileConnectionConfig } from '../domain/entities.ts';
import type { RoomMessage, RoomsRepository, RoomSummary } from '../domain/subagents.ts';
import { authorizedGet } from './http-client.ts';

// GET /v1/rooms and /v1/rooms/{id}/messages; a server older than the phone's permission for them answers 403.
const PAGE = 500;
interface RoomParticipantDto { agent_id: string; running?: boolean; left_at?: string | null }
interface RoomDto {
  id: string;
  kind?: string;
  title?: string;
  status?: string;
  created_at?: string;
  participants?: RoomParticipantDto[] | null;
  last_message_by?: string;
  last_message?: string;
  last_message_at?: string;
}
interface RoomMessageDto {
  seq: number;
  agent_id: string;
  type?: string;
  content?: string;
  mentions?: string[] | null;
  created_at?: string;
}

export function mapRoom(dto: RoomDto): RoomSummary {
  return {
    id: dto.id,
    kind: dto.kind ?? 'group',
    title: dto.title ?? '',
    status: dto.status ?? 'open',
    createdAt: dto.created_at ?? '',
    participants: (dto.participants ?? []).map((p) => ({ agentId: p.agent_id, running: p.running === true, left: Boolean(p.left_at) })),
    lastMessageBy: dto.last_message_by || null,
    lastMessage: dto.last_message || null,
    lastMessageAt: dto.last_message_at || null,
  };
}

export function mapRoomMessage(dto: RoomMessageDto): RoomMessage {
  return {
    seq: dto.seq, agentId: dto.agent_id, type: dto.type ?? 'message', content: dto.content ?? '',
    mentions: dto.mentions ?? [], createdAt: dto.created_at ?? '',
  };
}

export function createHttpRoomsRepository(fetcher: typeof fetch = appFetch, basePath = '/gateway/v1'): RoomsRepository {
  return {
    async list(config: MobileConnectionConfig, signal?: AbortSignal): Promise<RoomSummary[]> {
      return (await authorizedGet<RoomDto[]>(config, `${basePath}/rooms`, fetcher, signal)).map(mapRoom);
    },
    async messages(config: MobileConnectionConfig, roomId: string, signal?: AbortSignal): Promise<RoomMessage[]> {
      // Oldest first, a page at a time, up to the newest.
      const all: RoomMessageDto[] = [];
      for (;;) {
        const after = all.length > 0 ? `&after_seq=${all.at(-1)!.seq}` : '';
        const page = (await authorizedGet<{ messages?: RoomMessageDto[] | null }>(config,
          `${basePath}/rooms/${encodeURIComponent(roomId)}/messages?limit=${PAGE}${after}`, fetcher, signal)).messages ?? [];
        all.push(...page);
        if (page.length < PAGE) return all.map(mapRoomMessage);
      }
    },
  };
}
