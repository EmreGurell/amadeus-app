// Read-only views of a chat's sub-agents and of group-chat rooms. Wire shapes come from the gateway
// (GET /v1/chat/subagents, harness events, GET /v1/rooms[/{id}/messages]); the data layer maps them here.
import type { BoardTask, SubagentNotice } from '@amadeus/chat-core';
import type { MobileConnectionConfig } from './entities.ts';

export type SubagentState = 'working' | 'done' | 'failed' | 'left';

export interface Subagent {
  agentId: string;
  sessionId: string;
  task: string;
  state: SubagentState;
  awaitingApproval: boolean;
  activeTurnId: string | null;
  queuedTurnId: string | null;
  joinedAt: string;
  leftAt: string | null;
  turnStartedAt: string | null;
  lastActivityAt: string | null;
  lastMessage: string;
  // The last thing it handed to the person (H7.3e-1): that there is one and of which kind, never what it says.
  lastNotice?: SubagentNotice;
}

export interface SubagentsSnapshot {
  roomId: string | null;
  subagents: Subagent[];
  // The chat's shared task board (H6.2d); absent when it has no task.
  tasks?: BoardTask[];
}

// A harness event of one sub-agent session, as much of it as the read-only transcript needs.
export interface SubagentEvent {
  seq: number;
  type: string;
  turnId?: string;
  itemId?: string;
  payload: Record<string, unknown>;
}

export interface SubagentsRepository {
  list(config: MobileConnectionConfig, cliSessionId: string, signal?: AbortSignal): Promise<SubagentsSnapshot>;
  // Events of a sub-agent's session after `afterSeq`, oldest first.
  events(config: MobileConnectionConfig, sessionId: string, afterSeq: number, limit: number, signal?: AbortSignal): Promise<SubagentEvent[]>;
  // Stops one sub-agent of a room: its running turn and what is queued for it. The gateway's room-scoped route;
  // an agent with nothing running is a 200, not an error.
  stop(config: MobileConnectionConfig, roomId: string, agentId: string): Promise<void>;
}

export type RoomKind = 'group' | 'subagent';
export type RoomStatus = 'open' | 'closed' | (string & {});

export interface RoomParticipant {
  agentId: string;
  running: boolean;
  left: boolean;
}

export interface RoomSummary {
  id: string;
  kind: RoomKind | (string & {});
  title: string;
  status: RoomStatus;
  createdAt: string;
  participants: RoomParticipant[];
  lastMessageBy: string | null;
  lastMessage: string | null;
  lastMessageAt: string | null;
}

export type RoomMessageType = 'message' | 'invite' | 'leave' | 'room_closed' | 'system' | (string & {});

export interface RoomMessage {
  seq: number;
  agentId: string;
  type: RoomMessageType;
  content: string;
  mentions: string[];
  createdAt: string;
}

export interface RoomsRepository {
  // Where the data comes from, so the screen can say so when it is not the live gateway.
  readonly source: 'live' | 'fixture';
  list(config: MobileConnectionConfig, signal?: AbortSignal): Promise<RoomSummary[]>;
  messages(config: MobileConnectionConfig, roomId: string, signal?: AbortSignal): Promise<RoomMessage[]>;
}
