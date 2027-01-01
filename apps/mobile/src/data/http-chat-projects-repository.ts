import { appFetch } from './app-fetch.ts';
import type { ChatProject, ChatProjectInput, ChatProjectPatch, MobileConnectionConfig, ProjectSession } from '../domain/entities.ts';
import type { ChatProjectsRepository } from '../domain/repositories.ts';
import { toRecord, type SessionDto } from './chat-session-dto.ts';
import { authorizedDelete, authorizedGet, authorizedPatch, authorizedPost } from './http-client.ts';

// Wire shape of backend ChatController's chat-projects routes.
interface ProjectDto {
  id: number;
  name: string;
  icon: string;
  color: string;
  instructions?: string | null;
  repo?: { name?: string | null; repo_path?: string | null } | null;
  created_at: string;
  updated_at: string;
}

function toProject(dto: ProjectDto): ChatProject {
  return {
    id: dto.id, name: dto.name, icon: dto.icon, color: dto.color, instructions: dto.instructions ?? '',
    repoName: dto.repo?.name ?? null, repoPath: dto.repo?.repo_path ?? null, createdAt: dto.created_at, updatedAt: dto.updated_at,
  };
}

export function createHttpChatProjectsRepository(fetcher: typeof fetch = appFetch): ChatProjectsRepository {
  return {
    async list(config: MobileConnectionConfig) {
      return (await authorizedGet<ProjectDto[]>(config, '/chat-projects', fetcher)).map(toProject);
    },
    // The backend requires an icon and a color; the phone does not offer them, so a new project gets the plain folder.
    async create(config: MobileConnectionConfig, input: ChatProjectInput) {
      return toProject(await authorizedPost<ProjectDto>(config, '/chat-projects', {
        name: input.name, icon: 'folder', color: 'gray', ...(input.instructions !== undefined ? { instructions: input.instructions } : {}),
      }, fetcher));
    },
    async update(config: MobileConnectionConfig, projectId: number, patch: ChatProjectPatch) {
      return toProject(await authorizedPatch<ProjectDto>(config, `/chat-projects/${projectId}`, patch, fetcher));
    },
    async remove(config: MobileConnectionConfig, projectId: number) {
      await authorizedDelete<unknown>(config, `/chat-projects/${projectId}`, fetcher);
    },
    // Backend ChatController POST chat-projects/:id/activity (ed0406c4); open to a device token like the other chat-projects routes.
    async recordActivity(config: MobileConnectionConfig, projectId: number) {
      await authorizedPost<unknown>(config, `/chat-projects/${projectId}/activity`, {}, fetcher);
    },
    async sessions(config: MobileConnectionConfig, projectId: number): Promise<ProjectSession[]> {
      const dtos = await authorizedGet<Array<SessionDto & { last_message_preview?: string | null }>>(
        config, `/chat-projects/${projectId}/sessions`, fetcher);
      return dtos.map((dto) => ({ ...toRecord(dto), lastMessagePreview: dto.last_message_preview ?? null }));
    },
  };
}
