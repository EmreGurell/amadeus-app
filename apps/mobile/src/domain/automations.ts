// The owner's automations as the phone shows them: read, switch on or off, run now. What one does is written on the
// desktop. Wire shapes: apps/dashboard/backend/src/rules.
import type { MobileConnectionConfig } from './entities.ts';

export type AutomationTrigger =
  | { type: 'interval'; everyMinutes: number }
  | { type: 'daily'; at: string }
  | { type: 'weekly'; days: string[]; at: string }
  | { type: 'once'; at: string }
  | { type: 'status' }
  | { type: 'event'; name: string };

export interface Automation {
  id: number;
  name: string;
  enabled: boolean;
  // An agent's own automation closes by itself after a while.
  expired: boolean;
  trigger: AutomationTrigger;
  prompt: string;
  agentId: string | null;
  brand: string | null;
  nextRunAt: string | null;
  lastRunAt: string | null;
}

export interface AutomationRun {
  id: number;
  firedAt: string;
  taskId: number | null;
  outcome: string;
  taskStatus: string | null;
  taskError: string | null;
  detail: Record<string, unknown> | null;
}

export interface AutomationsRepository {
  list(config: MobileConnectionConfig, signal?: AbortSignal): Promise<Automation[]>;
  get(config: MobileConnectionConfig, id: number, signal?: AbortSignal): Promise<Automation>;
  runs(config: MobileConnectionConfig, id: number, signal?: AbortSignal): Promise<AutomationRun[]>;
  setEnabled(config: MobileConnectionConfig, id: number, enabled: boolean): Promise<void>;
  // The same key never starts a second run, so a press whose answer got lost can be repeated.
  runNow(config: MobileConnectionConfig, id: number, key: string): Promise<void>;
}
