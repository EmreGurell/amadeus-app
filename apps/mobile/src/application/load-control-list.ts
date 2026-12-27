import type { Agent, MobileConnectionConfig, Task } from '../domain/entities.ts';
import type { AgentsRepository, TasksRepository } from '../domain/repositories.ts';

export interface ControlList {
  agents: Agent[];
  tasks: Task[];
}

export interface LoadControlListUseCase {
  (config: MobileConnectionConfig): Promise<ControlList>;
}

export function createLoadControlListUseCase(
  agentsRepo: AgentsRepository,
  tasksRepo: TasksRepository,
): LoadControlListUseCase {
  return async (config) => {
    const [agents, tasks] = await Promise.all([agentsRepo.list(config), tasksRepo.list(config)]);
    return { agents, tasks };
  };
}
