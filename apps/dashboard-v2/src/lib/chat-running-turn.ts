import { apiJson } from "@/lib/api";
import { journalConversationId } from "@/lib/chat-journal-ids";
import { bodylessTargetTail, targetOfSessionId } from "@/lib/session-ref";
import { t } from "@amadeus/chat-core/i18n";

interface ListedTurn { state?: unknown; conversation_id?: unknown }

export const CHAT_TURN_RUNNING_ELSEWHERE = t("Bu sohbette başka bir yerde yanıt sürüyor; bitince silebilirsin");

// Whether the chat's own gateway still has a turn running for it. This window only knows its own
// streams; another window or device may be writing the answer, and deleting under it loses that
// answer. A gateway that cannot be asked, or an older one that does not name conversations, says
// nothing, and then the delete goes ahead as before.
export async function chatHasRunningTurn(
  sessionId: number,
  listTurns: (target: string) => Promise<unknown> = (target) =>
    apiJson<unknown>("gateway", "GET", "/v1/chat/turns?active=1", ...bodylessTargetTail(target)),
): Promise<boolean> {
  try {
    const turns = await listTurns(targetOfSessionId(sessionId));
    if (!Array.isArray(turns)) return false;
    const conversation = journalConversationId(sessionId);
    return turns.some((turn: ListedTurn) => turn?.state === "running" && turn.conversation_id === conversation);
  } catch {
    return false;
  }
}
