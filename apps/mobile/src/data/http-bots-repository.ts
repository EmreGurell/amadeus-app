import { parseApprovalMode } from '../domain/approval-mode.ts';
import type { BotDetail, BotForm, BotSkill } from '../domain/bot.ts';
import type { MobileConnectionConfig } from '../domain/entities.ts';
import { NotAllowedError } from '../domain/errors.ts';
import type { BotsRepository } from '../domain/repositories.ts';
import { appFetch } from './app-fetch.ts';
import { authorizedDelete, authorizedGet, authorizedPost, authorizedPut, HttpStatusError } from './http-client.ts';

interface BotDto { id: string; name: string; task: string; persona: string; brand: string; model?: string | null; approval_mode?: string | null; skill_ids?: string[] }
interface SkillDto { id: string; name: string; description?: string | null; type: string; active?: boolean }

const at = (id: string) => `/agents/${encodeURIComponent(id)}`;
const detail = (dto: BotDto): BotDetail => ({
  id: dto.id, name: dto.name, task: dto.task, persona: dto.persona, brand: dto.brand, model: dto.model || null,
  approvalMode: parseApprovalMode(dto.approval_mode) ?? 'ask', skillIds: dto.skill_ids ?? [],
});
const body = (form: BotForm) => ({ name: form.name, task: form.task, persona: form.persona, brand: form.brand, model: form.model, approval_mode: form.approvalMode });

/** A computer whose Amadeus is from before the phone could do this refuses the address itself. */
async function allowed<T>(work: Promise<T>): Promise<T> {
  try { return await work; }
  catch (error) { throw error instanceof HttpStatusError && error.status === 403 ? new NotAllowedError() : error; }
}

// Backend /agents, its skills, and GET /skills.
export function createHttpBotsRepository(fetcher: typeof fetch = appFetch): BotsRepository {
  return {
    async get(config, id) {
      // The list, not the one bot: the link to a computer of any version lets it through.
      const dto = (await authorizedGet<BotDto[]>(config, '/agents', fetcher)).find((row) => row.id === id);
      if (!dto) throw new HttpStatusError(404, 'Bot bulunamadı');
      return detail(dto);
    },
    async create(config, id, form) { return detail(await allowed(authorizedPost<BotDto>(config, '/agents', { id, ...body(form) }, fetcher))); },
    async update(config, id, form, brandChanged) {
      // The way a bot is run and its extra arguments belong to the provider it had.
      return detail(await allowed(authorizedPut<BotDto>(config, at(id), { ...body(form), ...(brandChanged ? { account_id: null, engine: null, extra_args: [] } : {}) }, fetcher)));
    },
    async remove(config, id) { await allowed(authorizedDelete<unknown>(config, at(id), fetcher)); },
    async skills(config: MobileConnectionConfig): Promise<BotSkill[]> {
      const dtos = await authorizedGet<SkillDto[]>(config, '/skills', fetcher);
      return dtos.flatMap((dto) => (dto.type === 'mcp' || dto.type === 'prompt'
        ? [{ id: dto.id, name: dto.name, description: dto.description ?? '', kind: dto.type === 'mcp' ? 'app' as const : 'skill' as const, active: dto.active === true }] : []));
    },
    async setSkill(config, id, skillId, on) {
      const path = `${at(id)}/skills/${encodeURIComponent(skillId)}`;
      await allowed(on ? authorizedPost<unknown>(config, path, {}, fetcher) : authorizedDelete<unknown>(config, path, fetcher));
    },
  };
}
