import { appFetch } from './app-fetch.ts';
import type { MobileConnectionConfig } from '../domain/entities.ts';
import type { RoomMessage, RoomsRepository, RoomSummary } from '../domain/subagents.ts';
import { authorizedGet } from './http-client.ts';

// GET /v1/rooms and /v1/rooms/{id}/messages. NOT wired in the container yet: the backend's device allowlist
// (gateway-proxy.ts DEVICE_ALLOWLIST) does not let a paired device call them, so the app uses the fixture
// repository until that allowlist grows two read-only entries. The mapping below is ready for that day.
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
    source: 'live',
    async list(config: MobileConnectionConfig, signal?: AbortSignal): Promise<RoomSummary[]> {
      return (await authorizedGet<RoomDto[]>(config, `${basePath}/rooms`, fetcher, signal)).map(mapRoom);
    },
    async messages(config: MobileConnectionConfig, roomId: string, signal?: AbortSignal): Promise<RoomMessage[]> {
      const dto = await authorizedGet<{ messages?: RoomMessageDto[] }>(config, `${basePath}/rooms/${encodeURIComponent(roomId)}/messages?limit=500`, fetcher, signal);
      return (dto.messages ?? []).map(mapRoomMessage);
    },
  };
}
