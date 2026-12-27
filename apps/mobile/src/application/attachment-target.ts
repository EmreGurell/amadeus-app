import type { Agent, AttachmentTarget, ChatSessionRecord } from '../domain/entities.ts';
import type { ChatTarget } from './chat-target.ts';

// Whose attachment capabilities to ask: a stored chat's own target, or the new chat's current pick. A stored chat's
// agent, when the agent list has it, adds its current model as agentModel (only the answer's key, never sent), so a
// model changed while the chat is open asks again.
export function attachmentTargetFor(record: ChatSessionRecord | null, target: ChatTarget | null, agents: readonly Agent[] = []): AttachmentTarget {
  if (record) {
    if (record.agentId) {
      const agent = agents.find((candidate) => candidate.id === record.agentId);
      return agentTarget(record.agentId, agent?.model);
    }
    return { brand: record.brand, ...(record.model ? { model: record.model } : {}), ...(record.accountId ? { accountId: record.accountId } : {}) };
  }
  if (!target) return {};
  if (target.kind === 'agent') return agentTarget(target.agent.id, target.agent.model);
  return { brand: target.brand, ...(target.model ? { model: target.model } : {}), ...(target.accountId ? { accountId: target.accountId } : {}) };
}

function agentTarget(agentId: string, model: string | null | undefined): AttachmentTarget {
  return model ? { agentId, agentModel: model } : { agentId };
}
