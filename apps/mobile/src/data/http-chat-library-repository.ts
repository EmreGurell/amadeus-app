import { appFetch } from './app-fetch.ts';
import type { ChatProjectSummary, ChatSessionChange, ChatSessionRecord, MobileConnectionConfig, NewChatSessionInput } from '../domain/entities.ts';
import type { ChatLibraryRepository } from '../domain/repositories.ts';
import { toRecord, type SessionDto } from './chat-session-dto.ts';
import { authorizedDelete, authorizedGet, authorizedPatch, authorizedPost } from './http-client.ts';

// Wire shapes from apps/dashboard/backend's ChatController (GET/POST chat/sessions,
// GET chat-projects).
interface RepoProjectDto {
  id: number;
  repo_path?: string | null;
}
interface ProjectDto {
  id: number;
  name: string;
}

export function createHttpChatLibraryRepository(fetcher: typeof fetch = appFetch): ChatLibraryRepository {
  return {
    async sessions(config: MobileConnectionConfig): Promise<ChatSessionRecord[]> {
      const dtos = await authorizedGet<SessionDto[]>(config, '/chat/sessions', fetcher);
      return dtos.map(toRecord);
    },
    async createSession(config: MobileConnectionConfig, input: NewChatSessionInput): Promise<ChatSessionRecord> {
      // An agent target carries no model/account of its own (the backend rejects them together); an effort only for an
      // api-brand agent (the caller sets one only then).
      const dto = await authorizedPost<SessionDto>(config, '/chat/sessions', {
        agent_id: input.agentId, brand: input.brand, cli_session_id: input.cliSessionId, title: input.title,
        ...(input.model ? { model: input.model } : {}),
        ...(input.accountId ? { account_id: input.accountId } : {}),
        ...(input.effort ? { effort: input.effort } : {}),
        ...(input.approvalMode ? { approval_mode: input.approvalMode } : {}),
        ...(input.chatProjectId !== undefined ? { chat_project_id: input.chatProjectId } : {}),
        project_id: null, adhoc_workdir: null, parent_session_id: null,
      }, fetcher);
      return toRecord(dto);
    },
    async updateSession(config: MobileConnectionConfig, id: number, change: ChatSessionChange): Promise<void> {
      await authorizedPatch<unknown>(config, `/chat/sessions/${id}`, {
        ...(change.title !== undefined ? { title: change.title } : {}),
        ...(change.archived !== undefined ? { archived: change.archived } : {}),
        ...(change.chatProjectId !== undefined ? { chat_project_id: change.chatProjectId } : {}),
        ...(change.approvalMode !== undefined ? { approval_mode: change.approvalMode } : {}),
      }, fetcher);
    },
    async removeSession(config: MobileConnectionConfig, id: number): Promise<void> {
      await authorizedDelete<unknown>(config, `/chat/sessions/${id}`, fetcher);
    },
    async repoPath(config: MobileConnectionConfig, projectId: number): Promise<string | null> {
      const dtos = await authorizedGet<RepoProjectDto[]>(config, '/projects', fetcher);
      return dtos.find((dto) => dto.id === projectId)?.repo_path ?? null;
    },
    async projects(config: MobileConnectionConfig): Promise<ChatProjectSummary[]> {
      const dtos = await authorizedGet<ProjectDto[]>(config, '/chat-projects', fetcher);
      return dtos.map((dto) => ({ id: dto.id, name: dto.name }));
    },
  };
}
