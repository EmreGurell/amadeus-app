import type { ChatSubagent } from "@/hooks/use-subagents";
import type { Agent } from "@/lib/api";
import { agentFor } from "@/lib/brand-agent";

export const APPROVAL_ERROR_AFTER_MS = 10 * 60_000;
export const APPROVAL_NOTIFICATION_AFTER_MS = 3 * 60_000;

export interface PendingSubagentApproval {
  id: string | null;
  agentId: string;
  agentName: string;
  tool: string;
  summary: string;
  createdAt?: string;
}

export function pendingSubagentApprovals(subagents: ChatSubagent[], agents: Agent[]): PendingSubagentApproval[] {
  const seen = new Set<string>();
  return subagents.filter((subagent) => subagent.awaiting_approval && subagent.state !== "left")
    .flatMap<PendingSubagentApproval>((subagent) => {
      const identity = { agentId: subagent.agent_id,
        agentName: agentFor(agents, subagent.agent_id).name };
      const approvals = subagent.approvals ?? [];
      if (approvals.length === 0) return [{ ...identity, id: null, tool: "", summary: "" }];
      return approvals.map((approval) => ({ ...identity, id: approval.id, tool: approval.tool,
        summary: [...approval.summary].slice(0, 80).join(""), createdAt: approval.created_at }));
    }).filter((approval) => {
      if (!approval.id) return true;
      if (seen.has(approval.id)) return false;
      seen.add(approval.id);
      return true;
    }).sort((left, right) => approvalTimestamp(left) - approvalTimestamp(right));
}

function approvalTimestamp(approval: PendingSubagentApproval): number {
  const time = approval.createdAt ? Date.parse(approval.createdAt) : Number.NaN;
  return Number.isFinite(time) ? time : Number.MAX_SAFE_INTEGER;
}

export function approvalAge(approval: PendingSubagentApproval, now: number): number {
  const timestamp = approvalTimestamp(approval);
  return Math.max(0, now - timestamp);
}

// Only identities cross the desktop boundary: a command or target can carry
// private content and must never become an OS notification.
export function approvalNotificationsDue(pending: PendingSubagentApproval[], notified: Set<string>, focused: boolean, now: number) {
  const seen = new Set(notified);
  const due: { id: string; agentName: string; toolName: string }[] = [];
  for (const approval of pending) {
    if (!approval.id || seen.has(approval.id) || (focused && approvalAge(approval, now) < APPROVAL_NOTIFICATION_AFTER_MS)) continue;
    seen.add(approval.id);
    due.push({ id: approval.id, agentName: approval.agentName, toolName: approval.tool });
  }
  return due;
}

export function revealSubagentApproval(approval: PendingSubagentApproval, root: HTMLElement | null,
  onOpenSubagents: (agentId?: string) => void): void {
  const card = approval.id ? [...(root?.querySelectorAll<HTMLElement>("[data-subagent-approval-id]") ?? [])]
    .find((element) => element.dataset.subagentApprovalId === approval.id) : undefined;
  if (card) card.scrollIntoView({ behavior: "smooth", block: "center" });
  else onOpenSubagents(approval.agentId);
}
