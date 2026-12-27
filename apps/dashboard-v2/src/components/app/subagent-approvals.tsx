import { AgentAvatar } from "@/components/app/agent-avatar";
import { ApprovalCard } from "@/components/app/message-parts";
import { useApprovalDecisions } from "@/hooks/use-approval-decisions";
import { useSubagentEvents } from "@/hooks/use-subagent-events";
import type { ChatSubagent } from "@/hooks/use-subagents";
import type { Agent } from "@/lib/api";
import { agentFor } from "@/lib/brand-agent";
import { t } from "@amadeus/chat-core/i18n";

// Permission requests of sub-agents, answerable from the main chat so the user
// does not have to open each sub-agent to unblock it. Each waiting sub-agent
// reads its own event stream for the approval details.
export function SubagentApprovals({ subagents, agents }: { subagents: ChatSubagent[]; agents: Agent[] }) {
  const waiting = subagents.filter((subagent) => subagent.awaiting_approval);
  if (waiting.length === 0) return null;
  return <div className="space-y-3">
    {waiting.map((subagent) => <SubagentApprovalGroup key={subagent.session_id} subagent={subagent}
      agent={agentFor(agents, subagent.agent_id)} />)}
  </div>;
}

function SubagentApprovalGroup({ subagent, agent }: { subagent: ChatSubagent; agent: Agent }) {
  const events = useSubagentEvents(subagent.session_id, true);
  const approvals = useApprovalDecisions(events.refresh);
  const pending = events.items.filter((item) => item.kind === "approval" && item.approvalId
    && !item.decision && !approvals.decisions[item.approvalId]);
  if (pending.length === 0) return null;
  return <section className="min-w-0 space-y-2">
    <div className="flex min-h-5 items-center gap-2 text-[12px] text-muted-foreground">
      <AgentAvatar agent={agent} size={16} />
      <span className="truncate"><span className="font-medium text-foreground">{agent.name}</span>{" "}{t("izin istiyor")}</span>
    </div>
    {pending.map((item) => <div key={item.id} data-subagent-approval-id={item.approvalId}><ApprovalCard
      item={approvals.errors[item.approvalId!] ? { ...item, approvalError: approvals.errors[item.approvalId!] } : item}
      pending={approvals.pending.includes(item.approvalId!)}
      decide={(id, decision) => { void approvals.decide(id, decision); }} /></div>)}
  </section>;
}
