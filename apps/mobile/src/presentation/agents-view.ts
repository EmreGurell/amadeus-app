import { isPendingReview, type Agent, type Task } from '../domain/entities.ts';
import { resolveAgentLabel, taskStatusLabel } from './format.ts';

// The bots page (Penpot 6.1): who waits for the person first, then who works, then who is free, then what has ended.
export interface WorkRow { key: string; agentId: string | null; name: string; detail: string; task: Task }
export interface AgentsView { waiting: WorkRow[]; working: WorkRow[]; idle: Agent[]; ended: WorkRow[] }

const ENDED_SHOWN = 20;

export function agentsView(tasks: readonly Task[], agents: readonly Agent[]): AgentsView {
  const names = new Map(agents.map((agent) => [agent.id, agent.name]));
  const row = (task: Task, detail: string): WorkRow => ({ key: String(task.id), agentId: task.assignedAgentId ?? task.requestedAgentId, name: resolveAgentLabel(task, names), detail, task });
  const line = (task: Task) => task.prompt.replace(/\s+/g, ' ').trim();
  const waiting = tasks.filter(isPendingReview);
  const working = tasks.filter((task) => !isPendingReview(task) && (task.status === 'running' || task.status === 'pending'));
  const ended = tasks.filter((task) => !isPendingReview(task) && task.status !== 'running' && task.status !== 'pending');
  const busy = new Set([...waiting, ...working].map((task) => task.assignedAgentId ?? task.requestedAgentId));
  return {
    waiting: waiting.map((task) => row(task, `İnceleme bekliyor: ${line(task)}`)),
    working: working.map((task) => row(task, task.status === 'pending' ? `Sırada: ${line(task)}` : line(task))),
    idle: agents.filter((agent) => !busy.has(agent.id)),
    ended: ended.slice(0, ENDED_SHOWN).map((task) => row(task, `${taskStatusLabel(task.status)}: ${line(task)}`)),
  };
}
