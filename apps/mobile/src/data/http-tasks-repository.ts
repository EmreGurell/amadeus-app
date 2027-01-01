import { appFetch } from './app-fetch.ts';
import type { MobileConnectionConfig, ReviewTaskInput, Task } from '../domain/entities.ts';
import type { TasksRepository } from '../domain/repositories.ts';
import { authorizedGet, authorizedPost } from './http-client.ts';

// Wire shape from apps/dashboard/backend's TaskRow (db/schema.ts) - snake_case
// columns. Mapping to the domain's camelCase Task happens only here.
interface TaskDto {
  id: number;
  prompt: string;
  status: string;
  mode: string;
  requested_agent_id: string | null;
  assigned_agent_id: string | null;
  updated_at: string;
  output: string | null;
  error_message: string | null;
  completed_at: string | null;
}

function mapTask(dto: TaskDto): Task {
  return {
    id: dto.id,
    prompt: dto.prompt,
    status: dto.status,
    mode: dto.mode,
    requestedAgentId: dto.requested_agent_id,
    assignedAgentId: dto.assigned_agent_id,
    updatedAt: dto.updated_at,
    output: dto.output,
    errorMessage: dto.error_message,
    completedAt: dto.completed_at,
  };
}

export function createHttpTasksRepository(fetcher: typeof fetch = appFetch): TasksRepository {
  return {
    async list(config: MobileConnectionConfig): Promise<Task[]> {
      const dtos = await authorizedGet<TaskDto[]>(config, '/tasks', fetcher);
      return dtos.map(mapTask);
    },
    async get(config: MobileConnectionConfig, id: number): Promise<Task> {
      const dto = await authorizedGet<TaskDto>(config, `/tasks/${id}`, fetcher);
      return mapTask(dto);
    },
    async review(config: MobileConnectionConfig, id: number, input: ReviewTaskInput): Promise<Task> {
      const dto = await authorizedPost<TaskDto>(config, `/tasks/${id}/review`, {
        accepted: input.accepted,
        evidence: input.evidence,
        expected_updated_at: input.expectedUpdatedAt,
      }, fetcher);
      return mapTask(dto);
    },
  };
}
