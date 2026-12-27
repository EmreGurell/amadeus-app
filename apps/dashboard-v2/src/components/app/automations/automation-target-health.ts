import type { AutomationTarget } from "./automation-types";
import { t } from "@amadeus/chat-core/i18n";

export interface AutomationTargetAgent {
  id: string;
  name: string;
  disabled: boolean;
}

export function automationAgentTargetStatus(
  target: AutomationTarget | null,
  agents: readonly AutomationTargetAgent[],
): { kind: "missing" | "disabled"; label: string; message: string } | null {
  if (target?.kind !== "agent") return null;
  const agent = agents.find((row) => row.id === target.agentId);
  if (!agent) {
    return {
      kind: "missing",
      label: t("{agentId} (bulunamadı)", { agentId: target.agentId }),
      message: t("Bot bulunamadı: {agentId} — başka bir bot seç", { agentId: target.agentId }),
    };
  }
  if (agent.disabled) {
    return {
      kind: "disabled",
      label: t("{agentName} (devre dışı)", { agentName: agent.name }),
      message: t("Bot devre dışı: {agentName} — başka bir bot seç", { agentName: agent.name }),
    };
  }
  return null;
}
