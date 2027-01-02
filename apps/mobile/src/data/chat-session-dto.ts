import { parseApprovalMode } from '../domain/approval-mode.ts';
import type { ChatSessionRecord } from '../domain/entities.ts';

// Wire shape of a chat session row (backend ChatController), shared by every repository that returns one.
export interface SessionDto {
  id: number;
  title: string;
  created_at: string;
  last_activity_at?: string | null;
  chat_project_id?: number | null;
  parent_session_id: number | null;
  agent_id?: string | null;
  brand?: string;
  model?: string | null;
  account_id?: string | null;
  effort?: string | null;
  fast?: boolean | null;
  cli_session_id?: string;
  project_id?: number | null;
  adhoc_workdir?: string | null;
  archived_at?: string | null;
  approval_mode?: string | null;
}

export function toRecord(dto: SessionDto): ChatSessionRecord {
  return {
    id: dto.id, title: dto.title.replace(/\s+/gu, ' ').trim(), createdAt: dto.created_at, lastActivityAt: dto.last_activity_at ?? null,
    chatProjectId: dto.chat_project_id ?? null, parentSessionId: dto.parent_session_id ?? null,
    agentId: dto.agent_id ?? null, brand: dto.brand ?? '', model: dto.model ?? null,
    accountId: dto.account_id ?? null, effort: dto.effort ?? null, fast: dto.fast ?? false,
    cliSessionId: dto.cli_session_id ?? '', projectId: dto.project_id ?? null, adhocWorkdir: dto.adhoc_workdir ?? null,
    archivedAt: dto.archived_at ?? null, approvalMode: parseApprovalMode(dto.approval_mode),
  };
}
