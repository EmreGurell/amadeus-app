import type { Agent, ChatSessionRecord } from '../domain/entities.ts';
import type { ChatTurnRequest } from '../domain/chat-transport.ts';
import { isNativeBrand } from './native-brands.ts';

type TurnDefaults = Omit<ChatTurnRequest, 'prompt' | 'cli_session_id' | 'session_id'>;

// A new chat talks to an agent: the gateway resolves brand, model and account from it. A native agent's chosen effort
// goes as `effort` beside `agent_id`, the field the desktop sends (use-chat-session.ts agentStreamFields).
// Last line of defence: a bridge (not native) agent never carries an effort, whatever the target held (the gateway answers
// 400 "effort cannot be used with agent_id").
export function requestForAgent(agent: Agent, effort?: string): TurnDefaults {
  const sent = agentEffort(agent, effort);
  return { agent_id: agent.id, wait_for_account: true, approval_mode: 'ask', ...(sent ? { effort: sent } : {}) };
}

// The effort an agent's turn and stored row may carry: only a native agent's.
export function agentEffort(agent: Agent, effort: string | undefined): string | undefined {
  return effort && isNativeBrand(agent.brand) ? effort : undefined;
}

// Whether a stored chat's request depends on the agent as it is now: an agent chat with a stored effort resends it only
// while that agent is still native and its model still offers the level. Its session (built once, with this request)
// waits, bounded once, for the agent list, the server's native brand list and the agent's model list
// (useStoredAgentCheck) rather than deciding from the stored row. No other chat waits.
export function recordNeedsBrandKind(record: ChatSessionRecord): boolean {
  return Boolean(record.agentId && record.effort);
}

// What a stored agent chat's effort is decided against.
// - unknown: the agent list could not be read (or the wait ran out first): the stored brand and the native brand list
//   as it is decide, the behaviour before the agent was looked up.
// - missing: the list was read and the agent is not in it (deleted): no effort.
// - found: the agent as it is now; `efforts` is its model's levels as read now, null when they could not be read.
export type StoredAgentCheck =
  | { kind: 'unknown' }
  | { kind: 'missing' }
  | { kind: 'found'; agent: Agent; efforts: readonly string[] | null };

const UNKNOWN: StoredAgentCheck = { kind: 'unknown' };

// The effort a stored agent chat sends. A current agent that is not native (turned into a Claude / Codex bridge under
// the same id) sends none (the gateway answers 400); a native one sends it unless its model's list was read and lacks
// the level (desktop model-picker.tsx usableAgentEffort; the gateway would refuse "Bu model bu efor düzeyini almıyor").
export function storedAgentEffort(record: ChatSessionRecord, check: StoredAgentCheck): string | undefined {
  if (!record.agentId || !record.effort) return undefined;
  if (check.kind === 'missing') return undefined;
  if (check.kind === 'unknown') return isNativeBrand(record.brand) ? record.effort : undefined;
  const effort = agentEffort(check.agent, record.effort);
  return effort && (check.efforts === null || check.efforts.includes(effort)) ? effort : undefined;
}

// What is known so far while a stored agent chat waits for its check (useStoredAgentCheck).
export interface StoredAgentProgress {
  agentsStatus: 'loading' | 'ready' | 'error';
  // The stored agent in the read list; null when it is not in it; undefined until the list is in.
  agent: Agent | null | undefined;
  brandsSettled: boolean;
  // The agent's model levels: undefined until read, null when the read failed.
  levels: readonly string[] | null | undefined;
  timedOut: boolean;
}

// The check once it can be made, or null to keep waiting. After the one wait runs out, whatever is known decides: an
// agent list not in yet counts as unknown; a found agent whose levels are not in yet counts as found with no levels
// (the effort goes, the gateway checks it), decided by the brand list as it is then.
export function resolveStoredAgentCheck(progress: StoredAgentProgress, native: (brand: string) => boolean = isNativeBrand): StoredAgentCheck | null {
  const { agentsStatus, agent, brandsSettled, levels, timedOut } = progress;
  if (agentsStatus === 'error') return UNKNOWN;
  if (agentsStatus === 'loading' || agent === undefined) return timedOut ? UNKNOWN : null;
  if (agent === null) return { kind: 'missing' };
  if (!brandsSettled) return timedOut ? { kind: 'found', agent, efforts: null } : null;
  if (!native(agent.brand)) return { kind: 'found', agent, efforts: [] };
  if (levels !== undefined) return { kind: 'found', agent, efforts: levels };
  return timedOut ? { kind: 'found', agent, efforts: null } : null;
}

// A stored chat resumes the target it was created with (an agent, or a brand with its model, account and effort).
// `repoPath` is the checkout folder of the chat's repository project (see ChatLibraryRepository.repoPath). `agentCheck`
// is what an agent chat's stored effort is checked against (StoredAgentCheck); a brand chat ignores it.
export function requestForRecord(record: ChatSessionRecord, repoPath: string | null = null, agentCheck: StoredAgentCheck = UNKNOWN): TurnDefaults {
  const workdir = record.adhocWorkdir ?? repoPath;
  // chat_project_id is what makes the gateway load the project's instructions and sources again.
  const base: TurnDefaults = {
    wait_for_account: true, approval_mode: 'ask',
    ...(workdir ? { workdir } : {}),
    ...(record.chatProjectId !== null ? { chat_project_id: record.chatProjectId } : {}),
  };
  // A native agent's chat keeps its effort on every turn (the gateway keeps none), as the desktop does; a Claude / Codex
  // agent's request stays agent_id alone.
  if (record.agentId) {
    const effort = storedAgentEffort(record, agentCheck);
    return { ...base, agent_id: record.agentId, ...(effort ? { effort } : {}) };
  }
  return {
    ...base, brand: record.brand,
    ...(record.model ? { model: record.model } : {}),
    ...(record.accountId ? { account_id: record.accountId } : {}),
    ...(record.effort ? { effort: record.effort } : {}),
    ...(record.fast ? { fast: true } : {}),
  };
}

// A new chat started inside a chat project: its turns carry the project (so the gateway loads its instructions and
// sources) and, for a repository-bound project, that checkout as the workdir, the same one a reopened chat resumes in.
export function withChatProject(defaults: TurnDefaults, project: { id: number; repoPath: string | null }): TurnDefaults {
  return { ...defaults, chat_project_id: project.id, ...(project.repoPath ? { workdir: project.repoPath } : {}) };
}
