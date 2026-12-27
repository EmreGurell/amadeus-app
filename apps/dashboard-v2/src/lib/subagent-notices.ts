import { useSyncExternalStore } from "react";
import type { ChatSubagent } from "@/hooks/use-subagents";
import { seenSubagentNotices, type SubagentNews } from "@amadeus/chat-core/subagent-delivery";

// Which of the sub-agents' notices the person has opened (H7.3e-1): ids only, kept over a restart.
const SEEN_STORAGE_KEY = "amadeus.subagent-notices-seen";

const seen = seenSubagentNotices((ids) => {
  try {
    window.localStorage.setItem(SEEN_STORAGE_KEY, JSON.stringify(ids));
  } catch {
    console.warn("Görülen yardımcı bot haberleri kaydedilemedi.");
  }
});

function readStored(): void {
  try {
    seen.load(window.localStorage.getItem(SEEN_STORAGE_KEY));
  } catch {
    // No storage: the list lasts as long as the window.
  }
}
readStored();

export function markSubagentNoticeSeen(id: string): void {
  // Another window may have added to it.
  readStored();
  seen.add(id);
}

export const useSeenSubagentNotices = (): readonly string[] => useSyncExternalStore(seen.subscribe, seen.ids);

export function subagentNews(subagents: readonly ChatSubagent[]): SubagentNews[] {
  return subagents.flatMap(({ agent_id, last_notice }) => last_notice ? [{ agentId: agent_id, notice: last_notice }] : []);
}
