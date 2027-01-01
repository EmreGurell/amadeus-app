import { appFetch } from './app-fetch.ts';
import type { MobileConnectionConfig, ProjectSource, ProjectSourceDetail, ProjectSourceKind, ProjectSourceStatus } from '../domain/entities.ts';
import type { ProjectSourcesRepository } from '../domain/repositories.ts';
import { authorizedDelete, authorizedGet, authorizedPost } from './http-client.ts';

// Wire shape of backend ProjectSourcesController (chat-projects/:id/sources).
interface SourceDto {
  id: number;
  project_id: number;
  kind: ProjectSourceKind;
  title: string;
  url?: string | null;
  vault_ref?: string | null;
  size_bytes: number;
  status: ProjectSourceStatus;
  error?: string | null;
  summary?: string | null;
  created_at: string;
  content?: string;
}

function toSource(dto: SourceDto): ProjectSource {
  return {
    id: dto.id, projectId: dto.project_id, kind: dto.kind, title: dto.title, url: dto.url ?? null,
    vaultRef: dto.vault_ref ?? null, sizeBytes: dto.size_bytes, status: dto.status, error: dto.error ?? null,
    summary: dto.summary ?? '', createdAt: dto.created_at,
  };
}

const toDetail = (dto: SourceDto): ProjectSourceDetail => ({ ...toSource(dto), content: dto.content ?? '' });

export function createHttpProjectSourcesRepository(fetcher: typeof fetch = appFetch): ProjectSourcesRepository {
  const base = (projectId: number) => `/chat-projects/${projectId}/sources`;
  return {
    async list(config: MobileConnectionConfig, projectId: number) {
      return (await authorizedGet<SourceDto[]>(config, base(projectId), fetcher)).map(toSource);
    },
    async get(config: MobileConnectionConfig, projectId: number, sourceId: number) {
      return toDetail(await authorizedGet<SourceDto>(config, `${base(projectId)}/${sourceId}`, fetcher));
    },
    async addText(config: MobileConnectionConfig, projectId: number, input: { title: string; text: string }) {
      return toDetail(await authorizedPost<SourceDto>(config, `${base(projectId)}/text`, input, fetcher));
    },
    async addUrl(config: MobileConnectionConfig, projectId: number, url: string) {
      return toDetail(await authorizedPost<SourceDto>(config, `${base(projectId)}/url`, { url }, fetcher));
    },
    async refresh(config: MobileConnectionConfig, projectId: number, sourceId: number) {
      return toDetail(await authorizedPost<SourceDto>(config, `${base(projectId)}/${sourceId}/refresh`, {}, fetcher));
    },
    async remove(config: MobileConnectionConfig, projectId: number, sourceId: number) {
      await authorizedDelete<unknown>(config, `${base(projectId)}/${sourceId}`, fetcher);
    },
  };
}
