import { appFetch } from './app-fetch.ts';
import { parseApprovalMode } from '../domain/approval-mode.ts';
import type { Agent, MobileConnectionConfig } from '../domain/entities.ts';
import type { AgentsRepository } from '../domain/repositories.ts';
import { authorizedGet } from './http-client.ts';

// Wire shape from apps/dashboard/backend's AgentView (agents.service.ts) -
// already flat and camelCase, so no field mapping needed, just a typed
// boundary between "what the backend happens to return" and the domain type.
interface AgentDto {
  id: string;
  name: string;
  brand: string;
  task: string;
  engine?: string | null;
  skill_ids?: string[];
  avatar_rev?: string | null;
  model?: string | null;
  account_id?: string | null;
  approval_mode?: string | null;
}

export function createHttpAgentsRepository(fetcher: typeof fetch = appFetch): AgentsRepository {
  return {
    async list(config: MobileConnectionConfig): Promise<Agent[]> {
      const dtos = await authorizedGet<AgentDto[]>(config, '/agents', fetcher);
      return dtos.map((dto) => ({
        id: dto.id, name: dto.name, brand: dto.brand, task: dto.task,
        engine: dto.engine ?? null, skillIds: dto.skill_ids ?? [], avatarRev: dto.avatar_rev ?? null, model: dto.model ?? null,
        accountId: dto.account_id ?? null, approvalMode: parseApprovalMode(dto.approval_mode),
      }));
    },
  };
}
