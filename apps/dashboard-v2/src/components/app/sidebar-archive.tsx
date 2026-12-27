import { useState } from "react";
import { ArchiveRestore, ChevronLeft, Trash2 } from "@/components/icons";
import type { RepoThread } from "@/components/app/app-sidebar";
import { SidebarChatLeading } from "@/components/app/sidebar-chat-brand";
import { activityAt, newestActivityFirst } from "@/lib/chat-activity";
import type { ChatSession } from "@/lib/api";
import type { Route } from "@/app-route-history";
import { t } from "@amadeus/chat-core/i18n";

const ACTION = "flex size-[22px] items-center justify-center rounded-sm text-muted-foreground hover:text-foreground focus-visible:ring-1 focus-visible:ring-ring focus-visible:outline-none disabled:opacity-40";

// The chats put away, in place of the sidebar's lists until it is closed.
export function SidebarArchive({ sessions, activeThreadId, onArchive, onClose, onNavigate, onRequestDelete }: {
  sessions: ChatSession[];
  activeThreadId: number | null;
  onArchive: (sessionId: number, archived: boolean) => Promise<void>;
  onClose: () => void;
  onNavigate: (route: Route) => void;
  onRequestDelete: (thread: RepoThread) => void;
}) {
  const [busy, setBusy] = useState<number | null>(null);
  const restore = async (id: number) => {
    setBusy(id);
    try { await onArchive(id, false); } finally { setBusy(null); }
  };
  const branchParents = new Set(sessions.map((session) => session.parent_session_id));
  const archived = sessions.filter((session) => session.archived_at).sort(newestActivityFirst);
  return <section aria-label={t("Arşiv")} className="mt-4 px-3">
    <button aria-label={t("Arşivi kapat")} className="flex h-8 items-center gap-1.5 rounded-md px-1 text-[13px] font-medium text-muted-foreground hover:text-foreground" onClick={onClose} type="button">
      <ChevronLeft size={14} />{t("Arşiv")}
    </button>
    {archived.length === 0 && <p className="mt-2 px-2 text-[13px] leading-[18px] text-text-dim">{t("Arşiv boş. Bir sohbetin menüsünden “Arşivle” dediğinde burada durur.")}</p>}
    <div className="mt-1 flex flex-col gap-0.5">
      {archived.map((session) => <div className="group relative h-[30px]" key={session.id}>
        <button aria-label={session.title} data-active={session.id === activeThreadId} onClick={() => onNavigate({ page: "chat", sessionId: session.id })} type="button"
          className="sidebar-row-glow flex h-full w-full min-w-0 items-center gap-2 rounded-sm pr-[60px] pl-2 text-left text-[var(--sidebar-thread-rest)] focus-visible:outline-none data-[active=true]:text-foreground">
          <SidebarChatLeading agentId={session.agent_id} brand={session.brand} />
          <span className="sidebar-row-title min-w-0 flex-1 truncate text-[14px] leading-[18px]">{session.title}</span>
        </button>
        <div className="absolute top-1 right-1 flex gap-0.5">
          <button aria-label={t("Arşivden çıkar: {sessionTitle}", { sessionTitle: session.title })} className={ACTION} disabled={busy === session.id} onClick={() => void restore(session.id)} title={t("Arşivden çıkar")} type="button"><ArchiveRestore size={14} /></button>
          <button aria-label={t("Sil: {sessionTitle}", { sessionTitle: session.title })} className={ACTION} onClick={() => onRequestDelete({ id: session.id, title: session.title, updatedAt: activityAt(session), hasBranches: branchParents.has(session.id) })} title={t("Sil")} type="button"><Trash2 size={14} /></button>
        </div>
      </div>)}
    </div>
  </section>;
}
