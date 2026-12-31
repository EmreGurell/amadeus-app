import { useEffect, useState } from "react";
import type { ChatSubagentsResponse } from "@/hooks/use-subagents";
import { alertSubagentNotice } from "@/lib/agent-notice-alerts";
import type { Agent } from "@/lib/api";
import { agentFor } from "@/lib/brand-agent";
import { subagentNews } from "@/lib/subagent-notices";
import { subagentNoticeWatch } from "@amadeus/chat-core/subagent-delivery";

// The system notification of what a sub-agent hands to the person (H7.3e-1), driven by the list the chat polls. What
// the first read of a chat holds is history.
export function useSubagentNoticeAlerts({ data, lastSuccessAt, agents, chatTitle, chat }: {
  data: ChatSubagentsResponse; lastSuccessAt: number | null; agents: Agent[]; chatTitle?: string | null; chat?: number;
}): void {
  const [watch] = useState(subagentNoticeWatch);
  useEffect(() => {
    // Nothing read yet under this session id (useSubagents): another chat, or this one under its new id.
    if (lastSuccessAt === null) return watch.restart();
    for (const { agentId, notice } of watch.take(data.room?.id ?? null, subagentNews(data.subagents))) {
      alertSubagentNotice(notice, agentFor(agents, agentId).name, chatTitle, chat);
    }
    // Once per list read: names and the title are only looked up, and the list is the same until the next read.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [watch, lastSuccessAt, data]);
}
