import { appFetch } from './app-fetch.ts';
import type { MobileConnectionConfig, PromptSkill } from '../domain/entities.ts';
import type { SkillsRepository } from '../domain/repositories.ts';
import { authorizedGet } from './http-client.ts';

interface SkillDto {
  id: string; name: string; description?: string | null; type: string;
  source?: string; active?: boolean; gateway_synced?: boolean; content?: string | null;
}

// Backend GET /skills; only prompt skills can be attached to a chat message (the desktop menu does the same).
export function createHttpSkillsRepository(fetcher: typeof fetch = appFetch): SkillsRepository {
  return {
    async promptSkills(config: MobileConnectionConfig): Promise<PromptSkill[]> {
      const dtos = await authorizedGet<SkillDto[]>(config, '/skills', fetcher);
      return dtos.filter((dto) => dto.type === 'prompt')
        .map((dto) => ({
          id: dto.id, name: dto.name, description: dto.description ?? '',
          active: dto.active === true, gatewaySynced: dto.gateway_synced === true,
          source: dto.source ?? '', content: dto.content ?? null,
        }));
    },
  };
}
