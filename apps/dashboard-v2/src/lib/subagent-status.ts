import { agentFor } from "@/lib/brand-agent";
import { t } from "@amadeus/chat-core/i18n";

interface WaitingSubagent { agent_id: string; awaiting_approval: boolean }
interface NamedAgent { id: string; name: string }

// The status line under the chat names whoever is blocked on a permission
// prompt. It used to read "reviewer onay bekliyor" for every agent.
export function approvalWaitingLabel(working: WaitingSubagent[], agents: NamedAgent[]): string | null {
  const waiting = working.filter((subagent) => subagent.awaiting_approval);
  if (waiting.length === 0) return null;
  if (waiting.length > 1) return t("{waitingLength} yardımcı bot onay bekliyor", { waitingLength: waiting.length });
  const [subagent] = waiting;
  const name = agentFor(agents, subagent.agent_id).name;
  return t("{name} onay bekliyor", { name });
}
