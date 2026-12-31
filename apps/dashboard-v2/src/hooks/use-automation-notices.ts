import { useEffect, useState } from "react";
import { alertAutomationNotices } from "@/lib/agent-notice-alerts";
import { apiJson, type ChatSession } from "@/lib/api";
import { automationNoticeWatch, isChatOpen, publishResultChat, type ChatTouch } from "@/lib/automation-notices";
import type { WireItem } from "@/lib/transcript";

// The system notification of an automation's notice (H7.3e-3). Takes the chat list; returns what to call with each
// change event of a chat.
export function useAutomationNotices(sessions: readonly ChatSession[]): (sessionId: number, touch: ChatTouch) => void {
  const [watch] = useState(() => automationNoticeWatch({
    read: (sessionId) => apiJson<WireItem[]>("backend", "GET", `/chat/sessions/${sessionId}/messages`),
    onRead: publishResultChat,
    isOpen: isChatOpen,
    onNews: (chat, noticeIds) => alertAutomationNotices(noticeIds, chat.title, chat.id),
  }));
  useEffect(() => { watch.list(sessions); }, [watch, sessions]);
  return watch.touch;
}
