import type { Agent, BrandAccount, ModelCatalog } from '../domain/entities.ts';
import type { ChatTurnRequest } from '../domain/chat-transport.ts';
import type { ChatPersistTarget } from './chat-persister.ts';
import { agentEffort, requestForAgent } from './chat-request.ts';

// What a new chat talks to: a configured agent, or a provider brand with an
// optional model and reasoning effort. Mirrors the desktop picker's ChatTarget
// (no "fast" here, the phone does not offer it).
export type BrandChatTarget = { kind: 'brand'; brand: string; accountId?: string; model?: string; effort?: string };
// effort: only a native ("api") agent's, one of its model's own levels (native-agent-effort.ts); never set for a
// Claude / Codex agent.
export type AgentChatTarget = { kind: 'agent'; agent: Agent; effort?: string };
export type ChatTarget = AgentChatTarget | BrandChatTarget;

// Brands with a model catalog and effort levels; Ollama chats are not offered on the phone.
export const SELECTABLE_BRANDS = ['claude', 'codex'] as const;

const CLAUDE_EFFORTS = ['low', 'medium', 'high', 'xhigh', 'max'];
const CODEX_DEFAULT_EFFORTS = ['low', 'medium', 'high', 'xhigh'];
// Maps, not object literals: a level or brand read from a server ("constructor", "__proto__", "toString") must not find
// an inherited value; an unknown one is shown capitalised.
const EFFORT_TITLES: ReadonlyMap<string, string> = new Map([
  ['low', 'Low'], ['minimal', 'Minimal'], ['medium', 'Medium'], ['high', 'High'], ['xhigh', 'XHigh'], ['max', 'Max'], ['ultra', 'Ultra'],
]);
const BRAND_TITLES: ReadonlyMap<string, string> = new Map([['claude', 'Claude'], ['codex', 'Codex']]);

const capitalised = (value: string): string => value.charAt(0).toLocaleUpperCase('en-US') + value.slice(1);

export function effortTitle(effort: string): string {
  return EFFORT_TITLES.get(effort) ?? capitalised(effort);
}

export function brandTitle(brand: string): string {
  return BRAND_TITLES.get(brand) ?? capitalised(brand);
}

// The effort levels a brand target can use. With a model chosen, that model's own list (Claude falls back to
// its fixed set); with none, only levels every model shares, because the CLI picks its default model itself.
export function effortsFor(target: BrandChatTarget, catalog: ModelCatalog | null): string[] {
  if (!(SELECTABLE_BRANDS as readonly string[]).includes(target.brand)) return [];
  const models = catalog?.models ?? [];
  if (target.model) {
    const own = models.find((entry) => entry.id === target.model)?.efforts ?? [];
    return own.length > 0 ? own : target.brand === 'claude' ? CLAUDE_EFFORTS : [];
  }
  if (!catalog) return target.brand === 'claude' ? CLAUDE_EFFORTS : CODEX_DEFAULT_EFFORTS;
  const first = models[0]?.efforts ?? [];
  return first.filter((effort) => models.every((entry) => entry.efforts.includes(effort)));
}

// A chosen effort the new model does not offer is dropped rather than sent.
export function withModel(target: BrandChatTarget, model: string | undefined, accountId: string | undefined, catalog: ModelCatalog | null): BrandChatTarget {
  const next: BrandChatTarget = { kind: 'brand', brand: target.brand, ...(model && accountId ? { model, accountId } : {}) };
  const effort = target.effort && effortsFor(next, catalog).includes(target.effort) ? target.effort : undefined;
  return effort ? { ...next, effort } : next;
}

export function firstActiveAccount(accounts: BrandAccount[], brand: string): BrandAccount | undefined {
  return accounts.find((account) => account.brand === brand && account.active);
}

// Same agent as far as its effort goes: same id AND the same brand, pinned account and model (an agent edited, or
// another server's agent with the same id, is not).
function sameAgentRuntime(a: Agent, b: Agent): boolean {
  return a.id === b.id && a.brand === b.brand && (a.accountId ?? '') === (b.accountId ?? '') && (a.model ?? '') === (b.model ?? '');
}

// Picking an agent again keeps the effort it was given (desktop ModelPicker rows) only when it is the same agent and
// `efforts` (its model's levels as loaded now; null when not loaded) still offers that level. Anything else starts
// without one.
export function pickAgent(agent: Agent, current: ChatTarget | null, efforts: readonly string[] | null = null): AgentChatTarget {
  const effort = current?.kind === 'agent' && current.effort && sameAgentRuntime(current.agent, agent) && efforts?.includes(current.effort)
    ? current.effort : undefined;
  return { kind: 'agent', agent, ...(effort ? { effort } : {}) };
}

// "Claude · Opus 4 · High": the chip under the chat title; an agent shows its name and a native agent's effort.
export function targetLabel(target: ChatTarget, catalog: ModelCatalog | null): string {
  if (target.kind === 'agent') {
    const effort = agentEffort(target.agent, target.effort);
    return [target.agent.name, effort ? effortTitle(effort) : null].filter(Boolean).join(' · ');
  }
  const model = target.model ? catalog?.models.find((entry) => entry.id === target.model)?.label ?? target.model : null;
  return [brandTitle(target.brand), model, target.effort ? effortTitle(target.effort) : null].filter(Boolean).join(' · ');
}

/** The two words the message box shows: who or which model answers, and how hard it thinks. */
export function targetWords(target: ChatTarget, catalog: ModelCatalog | null): { name: string; effort?: string } {
  const effort = target.kind === 'agent' ? agentEffort(target.agent, target.effort) : target.effort;
  const model = target.kind === 'brand' && target.model ? catalog?.models.find((entry) => entry.id === target.model)?.label ?? target.model : null;
  return { name: target.kind === 'agent' ? target.agent.name : model ?? brandTitle(target.brand), ...(effort ? { effort: effortTitle(effort) } : {}) };
}

type TurnDefaults = Omit<ChatTurnRequest, 'prompt' | 'cli_session_id' | 'session_id'>;

export function requestForTarget(target: ChatTarget): TurnDefaults {
  if (target.kind === 'agent') return requestForAgent(target.agent, target.effort);
  return {
    wait_for_account: true, approval_mode: 'ask', brand: target.brand,
    ...(target.model ? { model: target.model } : {}),
    ...(target.model && target.accountId ? { account_id: target.accountId } : {}),
    ...(target.effort ? { effort: target.effort } : {}),
  };
}

export function persistTargetFor(target: ChatTarget): ChatPersistTarget {
  // The backend keeps an agent chat's effort only for an api-brand agent (chat.service.ts agentTakesEffort), as here.
  if (target.kind === 'agent') {
    const effort = agentEffort(target.agent, target.effort);
    return { agentId: target.agent.id, brand: target.agent.brand, ...(effort ? { effort } : {}) };
  }
  return {
    agentId: null, brand: target.brand,
    ...(target.model ? { model: target.model } : {}),
    ...(target.model && target.accountId ? { accountId: target.accountId } : {}),
    ...(target.effort ? { effort: target.effort } : {}),
  };
}
