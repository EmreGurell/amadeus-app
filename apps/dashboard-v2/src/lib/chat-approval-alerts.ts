import { t } from "@amadeus/chat-core/i18n";
import { oneLine } from "@amadeus/chat-core/plain-text";
import { subscribeToWaitingTurns } from "@/lib/chat-turn-manager";
import { notifyAgentNotice } from "@/lib/desktop-bridge";
import { getNotificationPreferences } from "@/lib/notification-preferences";
import { windowFocused } from "@/lib/window-focus";

const MAX_TITLE_CHARACTERS = 80;
const MAX_TOOL_CHARACTERS = 80;

// The system notification of a chat that stops until the person answers: a permission, or a question of the model. What
// a sub-agent waits for has its own (use-subagent-approval-alerts.ts). Only the tool's name is said, never what it would
// do. One that came while the person was looking is not announced later; two windows showing one is the main process's
// part (notify_agent_notice).
export function watchWaitingChats(): () => void {
  let seen = new Set<string>();
  return subscribeToWaitingTurns((turns) => {
    for (const { approvalId, tool: name, question, chat } of turns) {
      if (seen.has(approvalId) || windowFocused() || !getNotificationPreferences().subagentApproval) continue;
      const tool = oneLine(name.split("__").at(-1), MAX_TOOL_CHARACTERS);
      const message = question ? t("Bot sana bir soru sordu")
        : tool ? t("Bot izin bekliyor: {tool}", { tool }) : t("Bot izin bekliyor");
      void notifyAgentNotice(approvalId, oneLine(chat?.title, MAX_TITLE_CHARACTERS) || "Amadeus", message, chat?.id)
        .catch(() => console.warn("İzin bildirimi gösterilemedi."));
    }
    seen = new Set(turns.map(({ approvalId }) => approvalId));
  });
}
