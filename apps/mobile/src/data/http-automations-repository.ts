import type { Automation, AutomationRun, AutomationsRepository, AutomationTrigger } from '../domain/automations.ts';
import { appFetch } from './app-fetch.ts';
import { authorizedGet, authorizedRequest } from './http-client.ts';

interface RuleDto {
  id: number; name: string; enabled: boolean; expired?: boolean; prompt: string;
  trigger_config: { type: string; every_minutes?: number; at?: string; days?: string[]; name?: string };
  target_agent_id: string | null; requested_agent_id?: string | null; target_brand: string | null;
  next_run_at: string | null; last_run_at: string | null;
}
interface RunDto {
  id: number; fired_at: string; task_id: number | null; outcome: string; detail: Record<string, unknown> | null;
  task_status?: string | null; task_error?: string | null;
}

function mapTrigger(dto: RuleDto['trigger_config']): AutomationTrigger {
  const at = dto.at ?? '';
  switch (dto.type) {
    case 'interval': return { type: 'interval', everyMinutes: dto.every_minutes ?? 0 };
    case 'daily': return { type: 'daily', at };
    case 'weekly': return { type: 'weekly', days: dto.days ?? [], at };
    case 'once': return { type: 'once', at };
    case 'status': return { type: 'status' };
    default: return { type: 'event', name: dto.name ?? dto.type };
  }
}

const mapRule = (dto: RuleDto): Automation => ({
  id: dto.id, name: dto.name, enabled: dto.enabled, expired: dto.expired === true, trigger: mapTrigger(dto.trigger_config), prompt: dto.prompt,
  agentId: dto.target_agent_id ?? dto.requested_agent_id ?? null, brand: dto.target_brand, nextRunAt: dto.next_run_at, lastRunAt: dto.last_run_at,
});

const mapRun = (dto: RunDto): AutomationRun => ({
  id: dto.id, firedAt: dto.fired_at, taskId: dto.task_id, outcome: dto.outcome, taskStatus: dto.task_status ?? null,
  taskError: dto.task_error ?? null, detail: dto.detail,
});

const RUNS_SHOWN = 20;

export function createHttpAutomationsRepository(fetcher: typeof fetch = appFetch): AutomationsRepository {
  return {
    async list(config, signal) { return (await authorizedGet<RuleDto[]>(config, '/rules', fetcher, signal)).map(mapRule); },
    async get(config, id, signal) { return mapRule(await authorizedGet<RuleDto>(config, `/rules/${id}`, fetcher, signal)); },
    async runs(config, id, signal) {
      return (await authorizedGet<{ items: RunDto[] }>(config, `/rules/${id}/runs?limit=${RUNS_SHOWN}`, fetcher, signal)).items.map(mapRun);
    },
    async setEnabled(config, id, enabled) {
      await authorizedRequest(config, `/rules/${id}/enabled`,
        { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ enabled }) }, fetcher);
    },
    async runNow(config, id, key) { await authorizedRequest(config, `/rules/${id}/run`, { method: 'POST', headers: { 'Idempotency-Key': key } }, fetcher); },
  };
}
