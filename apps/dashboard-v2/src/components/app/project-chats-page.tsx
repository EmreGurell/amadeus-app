import { useEffect, useState } from "react";
import { MessageSquare, Search } from "@/components/icons";
import { EMPTY_PRIMARY, EmptyState } from "@/components/app/empty-state";
import { ChatProjectMark } from "@/components/app/chat-projects";
import { ProjectPhoto } from "@/components/app/project-photo";
import { ChatListRow, ChatListRowsProvider } from "@/components/app/chat-list-row";
import { Input } from "@/components/ui/input";
import { ApiError, getChatProject, type Agent, type ChatProject, type ChatSession } from "@/lib/api";
import { projectChatsFor } from "@/lib/project-chats";
import { t } from "@amadeus/chat-core/i18n";

export function ProjectChatsPage({ agents, activeThreadId = null, onOpenProject, onOpenSession, onProjectMissing, project: listedProject, projectId, sessions, streamingSessionIds }: {
  agents?: readonly Agent[];
  activeThreadId?: number | null;
  onOpenProject: (projectId: number) => void;
  onOpenSession: (sessionId: number) => void;
  onProjectMissing?: (projectId: number) => void;
  // null: proje listesinde yok (silinmiş ya da henüz yüklenmemiş); sunucudan doğrulanır.
  project: ChatProject | null;
  projectId: number;
  sessions: readonly ChatSession[];
  streamingSessionIds: ReadonlySet<number>;
}) {
  const [query, setQuery] = useState("");
  const [failed, setFailed] = useState(false);
  const [attempt, setAttempt] = useState(0);
  const [fetched, setFetched] = useState<{ projectId: number; project: ChatProject | null } | null>(null);
  useEffect(() => {
    if (listedProject) return;
    let active = true;
    setFailed(false);
    void getChatProject(projectId).then((row) => { if (active) setFetched({ projectId, project: row }); })
      .catch((reason: unknown) => {
        if (!active) return;
        if (reason instanceof ApiError && reason.status === 404) { setFetched({ projectId, project: null }); onProjectMissing?.(projectId); }
        else setFailed(true);
      });
    return () => { active = false; };
  }, [attempt, listedProject, projectId, onProjectMissing]);
  const project = listedProject ?? (fetched?.projectId === projectId ? fetched.project : null);
  if (!project) {
    const notFound = fetched?.projectId === projectId;
    if (failed && !notFound) return <main className="min-h-0 flex-1 overflow-y-auto"><div className="mx-auto mt-16 flex max-w-[640px] flex-wrap items-center gap-3 px-6 text-[14px] text-foreground" role="alert">
      <p>{t("Proje açılamadı.")}</p>
      <button className="h-8 rounded-lg border border-[var(--customize-border)] px-3 text-[13px] font-medium hover:bg-[var(--settings-selected)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring" onClick={() => setAttempt((count) => count + 1)} type="button">{t("Yeniden dene")}</button>
    </div></main>;
    return <main className="min-h-0 flex-1 overflow-y-auto"><p className="mx-auto mt-16 max-w-[640px] px-6 text-[14px] text-text-dim" role="status">{notFound ? t("Bu proje bulunamadı.") : t("Proje yükleniyor…")}</p></main>;
  }
  const total = projectChatsFor(sessions, project.id).length;
  const rows = projectChatsFor(sessions, project.id, query);
  const now = new Date();
  return <ChatListRowsProvider agents={agents}>
    <main className="min-h-0 flex-1 overflow-y-auto" data-testid="project-chats-page">
      <div className="mx-auto w-full max-w-[840px] px-6 pt-12 pb-16">
        <div className="flex min-w-0 items-center gap-4">
          <button aria-label={t("Proje sayfası: {projectName}", { projectName: project.name })} className="shrink-0 rounded-xl focus-visible:outline-none focus-visible:ring-1 focus-visible:ring-ring"
            onClick={() => onOpenProject(project.id)} type="button">
            <ProjectPhoto projectId={project.id} size={48} fallback={<ChatProjectMark color={project.color} icon={project.icon} size={40} />} />
          </button>
          <div className="min-w-0 flex-1">
            <h1 className="truncate text-[24px] leading-8 font-semibold tracking-[-0.03em]">{project.name}</h1>
            <p className="text-[13px] leading-5 text-text-dim">{t("{total} sohbet", { total })}</p>
          </div>
        </div>
        <div className="relative mt-8">
          <Search aria-hidden="true" className="pointer-events-none absolute top-1/2 left-3.5 -translate-y-1/2 text-text-dim" size={16} />
          <Input aria-label={t("Sohbetlerde ara")} className="h-10 rounded-xl pl-10 text-[14px]" onChange={(event) => setQuery(event.target.value)}
            placeholder={t("Sohbetlerde ara")} type="search" value={query} />
        </div>
        {total === 0 ? <div className="mt-10" role="status"><EmptyState icon={MessageSquare} title={t("Henüz sohbet yok")}
            action={<button className={EMPTY_PRIMARY} onClick={() => onOpenProject(project.id)} type="button">{t("Proje sayfasına git")}</button>}>
            {t("Bu projede başlattığın sohbetler burada listelenir. Yeni sohbeti proje sayfasından başlatabilirsin.")}
          </EmptyState></div>
          : rows.length === 0 ? <p className="mt-10 text-center text-[14px] text-text-dim" role="status">{t("Eşleşen sohbet yok")}</p>
          : <ul aria-label={t("Proje sohbetleri")} className="mt-5 flex flex-col gap-1">
            {rows.map((session) => <li key={session.id}>
              <ChatListRow active={session.id === activeThreadId} now={now} onOpen={onOpenSession} session={session}
                streaming={streamingSessionIds.has(session.id)} />
            </li>)}
          </ul>}
      </div>
    </main>
  </ChatListRowsProvider>;
}
