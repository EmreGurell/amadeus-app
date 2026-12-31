import { useEffect, useMemo, useState } from "react";
import { useSubagentApprovalAlerts } from "@/hooks/use-subagent-approval-alerts";
import type { ChatSubagent } from "@/hooks/use-subagents";
import type { Agent } from "@/lib/api";
import { AgentAvatar } from "@/components/app/agent-avatar";
import { agentFor, rawBrandForAgent } from "@/lib/brand-agent";
import { formatElapsed } from "@/lib/elapsed";
import { APPROVAL_ERROR_AFTER_MS, approvalAge, pendingSubagentApprovals,
  type PendingSubagentApproval } from "@/lib/subagent-approval-status";
import { t } from "@amadeus/chat-core/i18n";

const ELAPSED_REFRESH_MS = 15_000;

export function SubagentApprovalStrip({ subagents, agents, chat, onView }: {
  subagents: ChatSubagent[]; agents: Agent[]; chat?: number; onView: (approval: PendingSubagentApproval) => void;
}) {
  const pending = useMemo(() => pendingSubagentApprovals(subagents, agents), [subagents, agents]);
  const [now, setNow] = useState(Date.now);
  useEffect(() => {
    if (pending.length === 0) return;
    setNow(Date.now());
    const timer = window.setInterval(() => setNow(Date.now()), ELAPSED_REFRESH_MS);
    return () => window.clearInterval(timer);
  }, [pending.length]);
  useSubagentApprovalAlerts(pending, now, chat);
  if (pending.length === 0) return null;
  const oldest = pending[0];
  const overdue = approvalAge(oldest, now) > APPROVAL_ERROR_AFTER_MS;
  const multiple = pending.length > 1;
  const names = [...new Set(pending.map((approval) => approval.agentName))].join(", ");
  const elapsed = formatElapsed(oldest.createdAt, now, true);
  const brandAgents = [...new Set(pending.map((approval) => approval.agentId))]
    .map((id) => agentFor(agents, id)).filter((agent) => rawBrandForAgent(agent));
  return <div role="status" aria-label={t("Bekleyen yardımcı bot izinleri")} data-overdue={overdue}
    className={`mb-2 flex min-w-0 items-center gap-2 rounded-[3px] border px-2 py-1 text-[12px] ${overdue
      ? "border-error/30 bg-error/5 text-error" : "border-warning/30 bg-warning/5 text-warning"}`}>
    <span aria-hidden="true" className={`size-1.5 shrink-0 rounded-full ${overdue ? "bg-error" : "bg-warning"}`} />
    {brandAgents.map((agent) => <AgentAvatar key={agent.id} agent={agent} size={16} />)}
    <span className="shrink-0">{multiple ? t("{pendingLength} izin bekliyor", { pendingLength: pending.length }) : t("{agentName} izin bekliyor", { agentName: oldest.agentName })}</span>
    <span className="min-w-0 flex-1 truncate text-text-dim" title={multiple ? names : oldest.summary}>
      {multiple ? t("{names} · en eski {elapsed}", { names, elapsed }) : <span className="font-mono">{oldest.tool}{oldest.summary ? ` · ${oldest.summary}` : ""}</span>}
    </span>
    {!multiple && <span className="shrink-0 font-mono text-text-dim">{elapsed}</span>}
    <button className="shrink-0 text-foreground hover:underline" onClick={() => onView(oldest)} type="button">{t("Görüntüle")}</button>
  </div>;
}
