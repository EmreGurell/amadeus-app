import type { ChatSession } from "@/lib/api";
import { newestActivityFirst } from "@/lib/chat-activity";

// Ayrı "Tüm sohbetler" sayfasının saf mantığı: bir projenin sohbetleri, en yeni önce, başlıkta anlık süzme.
export function projectChatsFor(sessions: readonly ChatSession[], projectId: number, query = ""): ChatSession[] {
  const needle = query.trim().toLocaleLowerCase("tr");
  return sessions
    .filter((session) => session.chat_project_id === projectId && !session.archived_at)
    .filter((session) => needle === "" || session.title.toLocaleLowerCase("tr").includes(needle))
    .sort(newestActivityFirst);
}
