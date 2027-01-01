import type { MobileConnectionConfig } from '../../domain/entities.ts';
import type { RoomMessage, RoomSummary } from '../../domain/subagents.ts';
import { container } from '../container.ts';
import { usePolled } from './use-polled.ts';

export function useRooms(config: MobileConnectionConfig) {
  const { data, ...rest } = usePolled<RoomSummary[]>((signal) => container.rooms.list(config, signal), [], [config.baseUrl, config.deviceToken]);
  return { rooms: data, ...rest };
}

export function useRoomMessages(config: MobileConnectionConfig, roomId: string) {
  const { data, ...rest } = usePolled<RoomMessage[]>((signal) => container.rooms.messages(config, roomId, signal), [], [config.baseUrl, config.deviceToken, roomId]);
  return { messages: data, ...rest };
}
