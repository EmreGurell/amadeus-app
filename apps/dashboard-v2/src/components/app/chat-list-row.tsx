import { useContext, useSyncExternalStore, type ReactNode } from "react";
import { ThreadActivityMarker, formatRelativeTime } from "@/components/app/app-sidebar";
import { SidebarAgentsContext, SidebarChatLeading, chatBrandLabel, resolveSidebarChatAgent } from "@/components/app/sidebar-chat-brand";
import { sessionActivity } from "@/lib/sidebar-running";
import type { Agent, ChatSession } from "@/lib/api";
import { getUnreadChatSessionIds, subscribeToUnreadChatSessions } from "@/lib/chat-session-runtime";
import { getChatTurnSidebarStatuses, subscribeToChatTurnSidebar } from "@/lib/chat-turn-manager";

export function ChatListRowsProvider({ agents, children }: { agents?: readonly Agent[]; children: ReactNode }) {
  return <SidebarAgentsContext.Provider value={agents}>{children}</SidebarAgentsContext.Provider>;
}

// Ortak büyük sohbet satırı: "Tüm sohbetler" sayfası ve proje sayfası aynı görünümü kullanır.
// preview yalnız sunucu gerçekten verdiyse gösterilir; uydurma önizleme yok.
export function ChatListRow({ session, now, active = false, streaming = false, preview, onOpen }: {
  session: Pick<ChatSession, "id" | "title" | "agent_id" | "brand" | "created_at">;
  now: Date;
  active?: boolean;
  streaming?: boolean;
  preview?: string | null;
  onOpen: (sessionId: number) => void;
}) {
  const agents = useContext(SidebarAgentsContext);
  const unread = useSyncExternalStore(subscribeToUnreadChatSessions, getUnreadChatSessionIds, getUnreadChatSessionIds);
  const turnStatuses = useSyncExternalStore(subscribeToChatTurnSidebar, getChatTurnSidebarStatuses, getChatTurnSidebarStatuses);
  const turnStatus = turnStatuses.get(session.id);
  const running = streaming || !!turnStatus;
  const isUnread = !running && !active && unread.has(session.id);
  const source = resolveSidebarChatAgent(session.agent_id, agents)?.name ?? chatBrandLabel(session.brand);
  const meta = [source, formatRelativeTime(session.created_at, now)].filter(Boolean).join(" · ");
  return <button aria-label={session.title} data-active={active}
    className="chat-list-row flex min-h-14 w-full min-w-0 items-center gap-3.5 rounded-xl px-3 py-2 text-left transition-colors hover:bg-[var(--sidebar-hover)] focus-visible:bg-[var(--sidebar-hover)] focus-visible:outline-none focus-visible:ring-1 focus-visible:ring-ring data-[active=true]:bg-surface"
    onClick={() => onOpen(session.id)} type="button">
    <SidebarChatLeading agentId={session.agent_id} brand={session.brand} size={36} statusSlot status={sessionActivity(running, !!turnStatus?.awaitingApproval)} />
    <span className="flex min-w-0 flex-1 flex-col gap-0.5">
      <span className={`truncate text-[15px] leading-5 ${isUnread ? "font-semibold" : "font-medium"} text-foreground`}>{session.title}</span>
      <span className="truncate text-[12px] leading-4 text-text-dim">{meta}</span>
      {preview && <span className="truncate text-[12px] leading-4 text-muted-foreground">{preview}</span>}
    </span>
    <ThreadActivityMarker unread={isUnread} />
  </button>;
}
