import { SidebarAgentsContext, SidebarChatLeading } from "@/components/app/sidebar-chat-brand";
import { ProjectPhoto } from "@/components/app/project-photo";
import { motion } from "motion/react";
import { useReducedAppMotion } from "@/hooks/use-reduced-app-motion";
import { Play } from "@/components/icons";
import { countSessionActivity, describeSessionActivity, sessionActivity, type SessionActivityCounts } from "@/lib/sidebar-running";
import { chatDeepLink } from "@/lib/deep-link";
import { activityAt, newestActivityFirst } from "@/lib/chat-activity";
import { useEffect, useRef, useSyncExternalStore, useState, type ComponentType, type KeyboardEvent, type MouseEvent, type ReactNode } from "react";
import { Archive, Bot, Check, FolderMinus, Link2, MoreHorizontal, NotebookText, Trash2, UsersRound } from "@/components/icons";
import { useGatewayMeta } from "@/lib/gateway-compat";
import { notesAvailable } from "@/lib/notes";
import { getUnreadChatSessionIds, subscribeToUnreadChatSessions } from "@/lib/chat-session-runtime";
import { getChatTurnSidebarStatuses, subscribeToChatTurnSidebar } from "@/lib/chat-turn-manager";
import type { Route } from "@/app-route-history";
import type { SettingsSection } from "@/components/app/settings-dialog";
import { chatDeletionDisabled, chatDeletionErrorMessage, chatDeletionTarget, type ChatDeletionTarget } from "@/components/app/chat-deletion";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuSeparator, DropdownMenuSub,
  DropdownMenuSubContent, DropdownMenuSubTrigger, DropdownMenuTrigger } from "@/components/ui/dropdown-menu";
import { ConfirmDialog } from "@/components/app/confirm-dialog";
import { APP_TITLEBAR_CONTROL_INSET, APP_TITLEBAR_HEIGHT_PX } from "@/components/app/app-titlebar-layout";
import type { Agent, ChatProject, ChatSession, GroupRoom } from "@/lib/api";
import { LOCAL_ENV } from "@/lib/connection-client";
import { targetOfSessionId } from "@/lib/session-ref";
import { ChatProjectMark } from "@/components/app/chat-projects";
import { useShortcutOverrides } from "@/hooks/use-shortcuts";
import { ariaKeyShortcutsFor, shortcutHint, type ShortcutId } from "@/lib/shortcuts";
import { SidebarArchive } from "@/components/app/sidebar-archive";
import { SidebarFooter } from "@/components/app/sidebar-footer/sidebar-footer";
import {
  AddFolderIcon, AddIcon, AutomationsIcon, CustomizeIcon,
  ChevronDownIcon, FolderIcon, NavBackIcon, NavForwardIcon, NewChatIcon, NewProjectIcon,
  SearchIcon, SidebarToggleIcon,
} from "@/components/app/icons";
import { t } from "@amadeus/chat-core/i18n";

export interface RepoThread {
  agentId?: string | null;
  brand?: string | null;
  id: number;
  title: string;
  updatedAt: Date | string;
  hasBranches: boolean;
  chat_project_id?: number | null;
}

export interface RepoGroup {
  key: string;
  name: string;
  threads: RepoThread[];
  groupChats?: GroupRoom[];
}

export function sidebarReposForSessions(repos: RepoGroup[], sessions: ChatSession[]): RepoGroup[] {
  const sessionsById = new Map(sessions.map((session) => [session.id, session]));
  const chatProjectBySessionId = new Map(sessions.map((session) => [session.id, session.chat_project_id ?? null]));
  return repos.map((repo) => ({
    ...repo,
    threads: repo.threads
      .filter((thread) => (chatProjectBySessionId.get(thread.id) ?? null) === null && !sessionsById.get(thread.id)?.archived_at)
      .map((thread) => ({ ...thread, chat_project_id: null, ...(sessionsById.has(thread.id) ? { brand: sessionsById.get(thread.id)!.brand, agentId: sessionsById.get(thread.id)!.agent_id } : {}) })),
  }));
}

interface AppSidebarProps {
  agents?: Agent[];
  activeThreadId: number | null;
  activeGroupId: string | null;
  activePage: Route["page"];
  /** The bots page is open (it shares the "customize" route page). */
  botsActive?: boolean;
  activeProjectId: number | null;
  canGoBack: boolean;
  canGoForward: boolean;
  onBack: () => void;
  // Absent where chats cannot be put away.
  onArchiveThread?: (sessionId: number, archived: boolean) => Promise<void>;
  onDeleteThread: (sessionId: number) => Promise<void>;
  onDeleteGroup: (groupId: string, isOpen: boolean) => Promise<void>;
  onChatProjectChange?: (sessionId: number, chatProjectId: number | null) => Promise<void>;
  onForward: () => void;
  onNewGroup: () => void;
  onRunProject?: (project: ChatProject) => void;
  onConfigureProjectRun?: (project: ChatProject) => void;
  onNewProject: () => void;
  onNavigate: (route: Route) => void;
  onOpenSearch: () => void;
  onOpenSettings: (section?: SettingsSection) => void;
  onToggle: () => void;
  reload: () => Promise<void>;
  repos: RepoGroup[];
  chatProjects: ChatProject[];
  sessions: ChatSession[];
  // Saved servers by id, and the signed-in ones whose chats could not be read.
  serverNames?: Record<string, string>;
  unreachable?: { id: string; name: string }[];
  status: "loading" | "ready" | "error";
  streamingSessionIds: ReadonlySet<number>;
  rooms?: GroupRoom[];
  viewerKey?: string;
}

const MINUTE_MS = 60_000;
const HOUR_MS = 60 * MINUTE_MS;
const DAY_MS = 24 * HOUR_MS;
const MAX_PROJECT_SIDEBAR_SESSIONS = 3;
const PROJECT_PREVIEW_COLLAPSE_STORAGE_KEY = "amadeus.v2.sidebar.collapsedProjects";
const CONVERSATIONS_COLLAPSE_STORAGE_KEY = "amadeus.v2.sidebar.collapsedConversations";

export function formatRelativeTime(updatedAt: Date | string, now: Date): string {
  const updatedTime = new Date(updatedAt).getTime();
  const difference = Math.max(0, now.getTime() - updatedTime);
  if (!Number.isFinite(updatedTime) || difference < MINUTE_MS) return t("şimdi");
  if (difference < HOUR_MS) return t("{minutes}dk", { minutes: Math.floor(difference / MINUTE_MS) });
  if (difference < DAY_MS) return t("{hours}sa", { hours: Math.floor(difference / HOUR_MS) });
  return t("{days}g", { days: Math.floor(difference / DAY_MS) });
}

// Trailing marker is unread only; running / awaiting live in the leading slot (SidebarChatLeading) and the project badge.
export function ThreadActivityMarker({ unread }: { unread: boolean }) {
  return unread ? <span aria-label={t("Okunmamış yanıt")} title={t("Okunmamış yanıt")} role="img" className="size-[6px] shrink-0 rounded-full bg-[var(--tone-60a5fa)]" /> : null;
}

// Project header counter: spinner + number for working chats, a warning pill for chats waiting on approval.
export function ProjectActivityBadge({ counts, showSpinner = true }: { counts: SessionActivityCounts; showSpinner?: boolean }) {
  const label = describeSessionActivity(counts);
  if (!label) return null;
  return <span aria-label={label} className="flex shrink-0 items-center gap-1.5 text-[12px] leading-[14px] font-medium tabular-nums" data-project-activity="" role="img" title={label}>
    {counts.working > 0 && <span className="flex items-center gap-1 text-primary">
      {showSpinner && <svg aria-hidden="true" className="animate-spin motion-reduce:animate-none [html[data-reduced-motion=true]_&]:animate-none" fill="none" height="10" stroke="currentColor" strokeWidth="1.5" viewBox="0 0 12 12" width="10">
        <circle cx="6" cy="6" opacity="0.25" r="4.5" /><path d="M6 1.5a4.5 4.5 0 0 1 4.5 4.5" strokeLinecap="round" />
      </svg>}
      {counts.working}
    </span>}
    {counts.awaitingApproval > 0 && <span className="min-w-[16px] rounded-full bg-warning/15 px-1 text-center text-warning">{counts.awaitingApproval}</span>}
  </span>;
}

const PINNED_HEADING_HEIGHT = 20;
const PINNED_HEADING_FADE = 10;

// Rows that slide under a pinned heading are masked out (heading stays untouched and
// has no background), so the glass sidebar surface shows through with no band.
function updatePinnedFades(scroller: HTMLElement) {
  const limit = scroller.getBoundingClientRect().top + PINNED_HEADING_HEIGHT;
  for (const element of scroller.querySelectorAll<HTMLElement>(".sidebar-section-heading ~ *")) {
    const hidden = limit - element.getBoundingClientRect().top;
    const mask = hidden > 0 && element.offsetHeight > 0
      ? `linear-gradient(to bottom, transparent ${hidden}px, #000 ${hidden + PINNED_HEADING_FADE}px)` : "";
    if (element.style.maskImage !== mask) { element.style.maskImage = mask; element.style.webkitMaskImage = mask; }
  }
}

function SidebarScrollArea({ children }: { children: ReactNode }) {
  const scrollerRef = useRef<HTMLDivElement>(null);
  useEffect(() => {
    const scroller = scrollerRef.current;
    if (!scroller) return;
    let frame = 0;
    const schedule = () => { if (!frame) frame = requestAnimationFrame(() => { frame = 0; updatePinnedFades(scroller); }); };
    const observer = typeof ResizeObserver === "undefined" ? null : new ResizeObserver(schedule);
    observer?.observe(scroller);
    if (scroller.firstElementChild) observer?.observe(scroller.firstElementChild);
    scroller.addEventListener("scroll", schedule, { passive: true });
    schedule();
    return () => { scroller.removeEventListener("scroll", schedule); observer?.disconnect(); if (frame) cancelAnimationFrame(frame); };
  }, []);
  return <div className="sidebar-scroll-frame min-h-0 flex-1">
    <div className="sidebar-scroll overflow-x-hidden overflow-y-auto" ref={scrollerRef}>
      <div className="sidebar-scroll-content">{children}</div>
    </div>
  </div>;
}

function SidebarHeader({ canGoBack, canGoForward, onBack, onForward, onToggle }:
  Pick<AppSidebarProps, "canGoBack" | "canGoForward" | "onBack" | "onForward" | "onToggle">) {
  const controlClass = "flex size-8 items-center justify-center text-muted-foreground hover:text-foreground disabled:opacity-40 disabled:hover:text-muted-foreground";
  return (
    <div
      className="flex items-center justify-between pr-3"
      data-tauri-drag-region=""
      style={{ height: APP_TITLEBAR_HEIGHT_PX, paddingLeft: APP_TITLEBAR_CONTROL_INSET }}
    >
      <button aria-label={t("Kenar çubuğunu kapat")} className={controlClass} onClick={onToggle} type="button">
        <SidebarToggleIcon size={16} />
      </button>
      <div className="flex">
        <button aria-label={t("Geri git")} className={controlClass} disabled={!canGoBack} onClick={onBack} type="button">
          <NavBackIcon size={14} />
        </button>
        <button aria-label={t("İleri git")} className={controlClass} disabled={!canGoForward} onClick={onForward} type="button">
          <NavForwardIcon size={14} />
        </button>
      </div>
    </div>
  );
}

type NavIcon = ComponentType<{ className?: string; size?: number }>;
const NAV_ITEMS: { icon: NavIcon; label: string; shortcut: ShortcutId; route?: Route; action?: "search" | "new-group" }[] = [
  { icon: NewChatIcon, label: t("Yeni Sohbet"), shortcut: "new-chat", route: { page: "chat", sessionId: null } },
  { icon: UsersRound, label: t("Yeni Grup"), shortcut: "new-group", action: "new-group" },
  { icon: SearchIcon, label: t("Ara"), shortcut: "search", action: "search" },
  { icon: Bot, label: t("Botlar"), shortcut: "bots", route: { page: "customize", tab: "agents" } },
  { icon: AutomationsIcon, label: t("Otomasyonlar"), shortcut: "automations", route: { page: "automations" } },
  { icon: NotebookText, label: t("Notlar"), shortcut: "notes", route: { page: "notes" } },
  { icon: CustomizeIcon, label: t("Özelleştir"), shortcut: "customize", route: { page: "customize", tab: "store" } },
];

// Botlar and Customize share a page; the tab says which of the two is open.
function isActiveNavRoute(route: Route | undefined, activePage: Route["page"], botsActive: boolean): boolean {
  if (route === undefined || route.page === "chat" || route.page !== activePage) return false;
  return route.page !== "customize" || (route.tab === "agents") === botsActive;
}

function PrimaryNav({ activePage, botsActive = false, onNavigate, onNewGroup, onOpenSearch }: Pick<AppSidebarProps, "activePage" | "botsActive" | "onNavigate" | "onNewGroup" | "onOpenSearch">) {
  const shortcutOverrides = useShortcutOverrides();
  const notes = notesAvailable(useGatewayMeta());
  const items = NAV_ITEMS.filter((item) => item.route?.page !== "notes" || notes);
  return (
    <nav aria-label={t("Ana navigasyon")} className="shrink-0 px-3">
      {items.map(({ icon: Icon, label, shortcut, route, action }) => {
        const hint = shortcutHint(shortcut, shortcutOverrides);
        return <button
          key={label}
          aria-label={label}
          aria-keyshortcuts={ariaKeyShortcutsFor(shortcut, shortcutOverrides)}
          className="flex h-8 w-full items-center gap-2.5 rounded-md px-2 text-[14px] leading-5 font-normal text-[var(--sidebar-nav-rest)] hover:text-foreground data-[active=true]:bg-surface data-[active=true]:text-foreground"
          data-active={action === "new-group" ? activePage === "group-new" : isActiveNavRoute(route, activePage, botsActive)}
          onClick={() => action === "search" ? onOpenSearch() : action === "new-group" ? onNewGroup() : route && onNavigate(route)}
          type="button"
        >
          <Icon size={16} />
          <span className="min-w-0 flex-1 truncate text-left">{label}</span>
          {hint && <kbd aria-hidden="true" className="shrink-0 font-sans text-[12px] leading-4 text-text-dim">{hint}</kbd>}
        </button>;
      })}
    </nav>
  );
}

function SectionHeading({ actions, children }: { actions?: ReactNode; children: ReactNode }) {
  return (
    <div className="sidebar-section-heading sticky top-0 z-10 flex h-5 items-center justify-between pl-5 pr-[19px] text-[12px] leading-[16px] font-medium text-muted-foreground">
      <span>{children}</span>{actions}
    </div>
  );
}

function readConversationsCollapsed(): boolean {
  try { return localStorage.getItem(CONVERSATIONS_COLLAPSE_STORAGE_KEY) === "true"; }
  catch { return false; }
}

function readCollapsedProjects(): Record<number, boolean> {
  try {
    const value = localStorage.getItem(PROJECT_PREVIEW_COLLAPSE_STORAGE_KEY);
    if (!value) return {};
    const parsed: unknown = JSON.parse(value);
    return parsed && typeof parsed === "object" && !Array.isArray(parsed) ? parsed as Record<number, boolean> : {};
  } catch {
    return {};
  }
}

function ProjectActions({ onNavigate, onNewProject }: Pick<AppSidebarProps, "onNavigate" | "onNewProject">) {
  return <DropdownMenu>
    <DropdownMenuTrigger asChild>
      <button aria-label={t("Proje ekle")} className="flex size-5 items-center justify-end" type="button"><AddIcon size={14} /></button>
    </DropdownMenuTrigger>
    <DropdownMenuContent align="end" className="min-w-[152px] rounded-lg border border-[var(--customize-border)] bg-[var(--surface-raised)] p-1 text-[13px] shadow-xl">
      <DropdownMenuItem className="h-8 gap-2 rounded-md px-1.5" onSelect={onNewProject}>
        <NewProjectIcon size={16} />{t("Yeni proje")}
      </DropdownMenuItem>
      <DropdownMenuItem className="h-8 gap-2 rounded-md px-1.5" onSelect={() => onNavigate({ page: "add-repo" })}>
        <AddFolderIcon size={16} />{t("Klasör ekle")}
      </DropdownMenuItem>
    </DropdownMenuContent>
  </DropdownMenu>;
}

// The name to show on a chat that lives on a server; none for this Mac's chats.
function serverLabel(sessionId: number, names: Record<string, string>): string | undefined {
  const target = targetOfSessionId(sessionId);
  return target === LOCAL_ENV ? undefined : names[target] ?? t("Sunucu");
}

function ProjectsSection({ onArchiveThread, activePage, activeProjectId, activeThreadId, chatProjects, onChatProjectChange, onNavigate, onRunProject, onConfigureProjectRun,
  onNewProject, onRequestDelete, sessions, streamingSessionIds }: Pick<AppSidebarProps,
  "onArchiveThread" | "onRunProject" | "onConfigureProjectRun" | "activePage" | "activeProjectId" | "activeThreadId" | "chatProjects" | "onChatProjectChange" | "onNavigate" | "onNewProject" | "sessions" | "streamingSessionIds">
  & { onRequestDelete: (thread: RepoThread) => void }) {
  const reducedMotion = useReducedAppMotion();
  const branchParentIds = new Set(sessions.flatMap((session) => session.parent_session_id === null
    ? [] : [session.parent_session_id]));
  const [collapsedProjects, setCollapsedProjects] = useState<Record<number, boolean>>(readCollapsedProjects);
  const unread = useSyncExternalStore(subscribeToUnreadChatSessions, getUnreadChatSessionIds, getUnreadChatSessionIds);
  const turnStatuses = useSyncExternalStore(subscribeToChatTurnSidebar, getChatTurnSidebarStatuses, getChatTurnSidebarStatuses);
  const toggleCollapsed = (projectId: number) => {
    setCollapsedProjects((current) => {
      const next = { ...current, [projectId]: !current[projectId] };
      try { localStorage.setItem(PROJECT_PREVIEW_COLLAPSE_STORAGE_KEY, JSON.stringify(next)); }
      catch { console.warn("Proje sohbet görünümü tercihi kaydedilemedi."); }
      return next;
    });
  };
  return (
    <section className="mt-6">
      <SectionHeading actions={<ProjectActions onNavigate={onNavigate} onNewProject={onNewProject} />}>{t("Projeler")}</SectionHeading>
      <div className="mt-2 flex flex-col gap-3 px-3">
        {chatProjects.map((project) => {
          const active = activeProjectId === project.id;
          const projectSessions = sessions.filter((session) => session.chat_project_id === project.id && !session.archived_at)
            .sort(newestActivityFirst);
          const recentSessions = projectSessions.slice(0, MAX_PROJECT_SIDEBAR_SESSIONS);
          const expanded = collapsedProjects[project.id] !== true;
          const showAllVisible = expanded && projectSessions.length > MAX_PROJECT_SIDEBAR_SESSIONS;
          const showAllActive = showAllVisible && activePage === "project-chats" && active;
          const activity = countSessionActivity(projectSessions.map((session) => session.id), streamingSessionIds, turnStatuses);
          const hasUnread = projectSessions.some((session) => session.id !== activeThreadId && unread.has(session.id));
          return (
            <div key={project.id}>
              <div className="sidebar-row-glow sidebar-project-row group flex h-8 min-w-0 items-center rounded-md" data-active={active}>
                <button aria-current={active && !showAllActive ? "page" : undefined} className="flex h-8 min-w-0 flex-1 items-center gap-2.5 px-2 text-left text-[14px] leading-5 font-normal text-[var(--sidebar-nav-rest)] focus-visible:outline-none group-hover:text-foreground group-data-[active=true]:text-foreground" onClick={() => onNavigate({ page: "project", projectId: project.id })} type="button">
                  <ProjectPhoto projectId={project.id} size={16} className="rounded-[4px]" fallback={<ChatProjectMark color={project.color} icon={project.icon} size={16} />} />
                  <span className="sidebar-row-title min-w-0 flex-1 truncate">{project.name}</span>
                </button>
                {project.repo && onRunProject && <button type="button" aria-label={t("Çalıştır: {projectName}", { projectName: project.name })} title={t("Projeyi çalıştır")}
                  className="flex size-7 shrink-0 items-center justify-center rounded-md text-muted-foreground opacity-0 transition-opacity hover:text-foreground group-hover:opacity-100 focus-visible:opacity-100 focus-visible:outline-none motion-reduce:transition-none"
                  onClick={() => onRunProject(project)}><Play size={13} /></button>}
                {project.repo && onConfigureProjectRun && <DropdownMenu>
                  <DropdownMenuTrigger aria-label={t("Proje işlemleri: {projectName}", { projectName: project.name })} className="flex size-6 shrink-0 items-center justify-center rounded-md text-muted-foreground opacity-0 hover:text-foreground group-hover:opacity-100 focus-visible:opacity-100 data-[state=open]:opacity-100"><span aria-hidden="true">···</span></DropdownMenuTrigger>
                  <DropdownMenuContent align="start" side="right" className="text-[12px]">
                    <DropdownMenuItem onSelect={() => onConfigureProjectRun(project)}>{t("Çalıştırma komutunu düzenle")}</DropdownMenuItem>
                  </DropdownMenuContent>
                </DropdownMenu>}
                {/* Beside the chevron, and only while the chats are folded: open, each chat shows its own state. */}
                {!expanded && <ProjectActivityBadge counts={activity} />}
                {!expanded && <ThreadActivityMarker unread={hasUnread && activity.working === 0 && activity.awaitingApproval === 0} />}
                <button aria-controls={`project-sessions-${project.id}`} aria-expanded={expanded}
                  aria-label={`${expanded ? t("Sohbetleri gizle") : t("Sohbetleri göster")}: ${project.name}`}
                  className="flex size-7 shrink-0 items-center justify-center text-muted-foreground group-hover:text-foreground group-data-[active=true]:text-foreground focus-visible:outline-none"
                  onClick={() => toggleCollapsed(project.id)} type="button">
                  <ChevronDownIcon className={`transition-transform duration-150 ${expanded ? "rotate-0" : "-rotate-90"}`} size={14} />
                </button>
              </div>
              {expanded && projectSessions.length > 0 && <motion.div className="mt-0.5" id={`project-sessions-${project.id}`}
                initial={reducedMotion ? false : { opacity: 0, y: -2 }} animate={{ opacity: 1, y: 0 }}
                transition={{ duration: reducedMotion || recentSessions.length > 8 ? 0 : .12 }}>
                {recentSessions.map((session) => {
                  const thread: RepoThread = {
                    id: session.id,
                    brand: session.brand,
                    agentId: session.agent_id,
                    title: session.title,
                    updatedAt: activityAt(session),
                    hasBranches: branchParentIds.has(session.id),
                    chat_project_id: project.id,
                  };
                  return <ThreadRow active={session.id === activeThreadId} chatProjects={chatProjects} inProject
                    isStreaming={streamingSessionIds.has(session.id)} key={session.id}
                    onChatProjectChange={onChatProjectChange} onNavigate={onNavigate}
                    onArchiveThread={onArchiveThread} onRequestDelete={onRequestDelete} thread={thread} />;
                })}
                {showAllVisible && <button
                  aria-current={showAllActive ? "page" : undefined}
                  className={`flex h-[30px] w-full items-center rounded-sm pl-[34px] text-left text-[12px] leading-[14px] sidebar-row-glow focus-visible:outline-none ${showAllActive ? "text-foreground" : "text-text-dim"}`}
                  onClick={() => onNavigate({ page: "project-chats", projectId: project.id })}
                  type="button">
                  <span className="sidebar-row-title">{t("Tümünü göster ({projectSessionsLength})", { projectSessionsLength: projectSessions.length })}</span>
                </button>}
              </motion.div>}
            </div>
          );
        })}
      </div>
    </section>
  );
}

function ThreadRow({ onArchiveThread, active, inProject = false, isStreaming, chatProjects, onChatProjectChange, onNavigate, onRequestDelete, serverName, thread }: {
  active: boolean;
  inProject?: boolean;
  // Set on a chat that lives on a server: its name is shown, and the chat cannot join a project of this Mac.
  serverName?: string;
  isStreaming: boolean;
  chatProjects: ChatProject[];
  onChatProjectChange?: AppSidebarProps["onChatProjectChange"];
  onNavigate: AppSidebarProps["onNavigate"];
  onRequestDelete: (thread: RepoThread) => void;
  onArchiveThread?: AppSidebarProps["onArchiveThread"];
  thread: RepoThread;
}) {
  const [menuOpen, setMenuOpen] = useState(false);
  const unread = useSyncExternalStore(subscribeToUnreadChatSessions, getUnreadChatSessionIds, getUnreadChatSessionIds);
  const turnStatuses = useSyncExternalStore(subscribeToChatTurnSidebar, getChatTurnSidebarStatuses, getChatTurnSidebarStatuses);
  const turnStatus = turnStatuses.get(thread.id);
  const running = isStreaming || !!turnStatus;
  const isUnread = !running && !active && unread.has(thread.id);
  const openMenuFromKeyboard = (event: KeyboardEvent<HTMLButtonElement>) => {
    if (event.key !== "ContextMenu" && !(event.shiftKey && event.key === "F10")) return;
    event.preventDefault();
    setMenuOpen(true);
  };
  const openMenuFromContext = (event: MouseEvent<HTMLDivElement>) => {
    event.preventDefault();
    setMenuOpen(true);
  };

  return (
    <div className="group relative h-[30px] w-full min-w-0" data-menu-open={menuOpen} onContextMenu={openMenuFromContext}>
      <button
        aria-label={thread.title}
        className={`flex h-[30px] w-full min-w-0 items-center gap-2 overflow-hidden rounded-sm ${inProject ? "pl-[18px]" : "pl-2"} pr-[7px] text-left text-[var(--sidebar-thread-rest)] sidebar-row-glow focus-visible:outline-none data-[active=true]:text-foreground`}
        data-active={active}
        onClick={() => onNavigate({ page: "chat", sessionId: thread.id })}
        onKeyDown={openMenuFromKeyboard}
        type="button"
      >
        <SidebarChatLeading agentId={thread.agentId} brand={thread.brand} statusSlot status={sessionActivity(running, !!turnStatus?.awaitingApproval)} />
        <span className={`sidebar-row-title min-w-0 flex-1 truncate text-[14px] leading-[18px] ${isUnread ? "font-medium text-foreground" : active ? "font-normal text-foreground" : running ? "font-normal text-foreground/90" : "font-normal"}`}>{thread.title}</span>
        {serverName && <span data-thread-server="" className="max-w-[72px] shrink-0 truncate rounded-sm bg-[var(--customize-selected)] px-1.5 text-[11px] leading-[14px] text-text-dim" title={serverName}>{serverName}</span>}
        <span data-thread-trailing="" className="flex min-w-[22px] shrink-0 items-center justify-end group-hover:invisible group-focus-within:invisible group-data-[menu-open=true]:invisible">
          {isUnread ? <ThreadActivityMarker unread />
            : <span data-thread-time="" className="min-w-0 shrink-0 text-[12px] leading-[14px] text-text-dim">{formatRelativeTime(thread.updatedAt, new Date())}</span>}
        </span>
      </button>
      <DropdownMenu onOpenChange={setMenuOpen} open={menuOpen}>
        <DropdownMenuTrigger asChild>
          <button
            aria-label={t("{threadTitle} seçenekleri", { threadTitle: thread.title })}
            className="absolute top-1/2 right-[7px] flex size-[22px] -translate-y-1/2 items-center justify-center rounded-sm text-muted-foreground opacity-0 transition-opacity hover:text-foreground group-hover:opacity-100 group-focus-within:opacity-100 focus-visible:opacity-100 data-[state=open]:opacity-100"
            type="button"
          >
            <MoreHorizontal aria-hidden="true" size={14} strokeWidth={1.7} />
          </button>
        </DropdownMenuTrigger>
        <DropdownMenuContent align="start" className="min-w-[152px] rounded-lg border border-[var(--customize-border)] bg-[var(--surface-raised)] p-1 text-[13px] shadow-xl" side="right" sideOffset={0}>
          {!serverName && <DropdownMenuSub>
            <DropdownMenuSubTrigger className="h-8 gap-2 rounded-md px-1.5 text-[13px] text-muted-foreground focus:bg-[var(--customize-selected)] focus:text-foreground data-open:bg-[var(--customize-selected)] data-open:text-foreground [&>svg:last-child]:size-3 [&>svg:last-child]:text-text-dim">
              <FolderIcon className="shrink-0 text-muted-foreground" size={16} />
              <span className="whitespace-nowrap">{t("Projeye taşı")}</span>
            </DropdownMenuSubTrigger>
            <DropdownMenuSubContent className="min-w-[180px] rounded-lg border border-[var(--customize-border)] bg-[var(--surface-raised)] p-1 text-[13px] shadow-xl">
              {chatProjects.length === 0 ? <DropdownMenuItem className="h-8 gap-2 rounded-md px-1.5 text-[13px] text-text-dim" disabled>{t("Henüz proje yok")}</DropdownMenuItem>
                : chatProjects.map((project) => <DropdownMenuItem className="h-8 gap-2 rounded-md px-1.5 text-[13px] focus:bg-[var(--customize-selected)] focus:text-foreground"
                  disabled={thread.chat_project_id === project.id} key={project.id}
                  onSelect={() => { void onChatProjectChange?.(thread.id, project.id); }}>
                  <ProjectPhoto projectId={project.id} size={16} fallback={<ChatProjectMark color={project.color} icon={project.icon} size={14} />} />
                  <span className="min-w-0 flex-1 truncate">{project.name}</span>
                  {thread.chat_project_id === project.id && <Check aria-hidden="true" className="ml-auto text-muted-foreground" size={14} />}
                </DropdownMenuItem>)}
            </DropdownMenuSubContent>
          </DropdownMenuSub>}
          {thread.chat_project_id != null && <DropdownMenuItem className="h-8 gap-2 rounded-md px-1.5 text-[13px] text-muted-foreground focus:bg-[var(--customize-selected)] focus:text-foreground"
            onSelect={() => { void onChatProjectChange?.(thread.id, null); }}>
            <FolderMinus aria-hidden="true" className="text-muted-foreground" size={16} strokeWidth={1.7} />
            <span>{t("Projeden çıkar")}</span>
          </DropdownMenuItem>}
          <DropdownMenuItem className="h-8 gap-2 rounded-md px-1.5 text-[13px] text-muted-foreground focus:bg-[var(--customize-selected)] focus:text-foreground"
            onSelect={() => { const link = chatDeepLink(thread.id); if (link) void navigator.clipboard.writeText(link).catch(() => undefined); }}>
            <Link2 aria-hidden="true" size={16} strokeWidth={1.7} />
            <span>{t("Bağlantıyı kopyala")}</span>
          </DropdownMenuItem>
          {onArchiveThread && <DropdownMenuItem className="h-8 gap-2 rounded-md px-1.5 text-[13px] text-muted-foreground focus:bg-[var(--customize-selected)] focus:text-foreground"
            disabled={running} onSelect={() => { void onArchiveThread(thread.id, true); }}>
            <Archive aria-hidden="true" size={16} />
            <span>{t("Arşivle")}</span>
          </DropdownMenuItem>}
          <DropdownMenuSeparator className="my-1 bg-[var(--customize-selected)]" />
          <DropdownMenuItem
            aria-disabled={running}
            className={`h-8 gap-2 rounded-md px-1.5 text-[13px] text-[color:var(--error)] focus:bg-[var(--tone-2a1c1d)] focus:text-[color:var(--error)] ${running ? "cursor-not-allowed opacity-50" : ""}`}
            onSelect={(event) => {
              if (running) {
                event.preventDefault();
                return;
              }
              onRequestDelete(thread);
            }}
            title={running ? t("Yanıt bitince silebilirsin") : undefined}
          >
            <Trash2 aria-hidden="true" size={14} strokeWidth={1.7} />
            <span>{t("Sil")}</span>
          </DropdownMenuItem>
        </DropdownMenuContent>
      </DropdownMenu>
    </div>
  );
}

function GroupChatRow({ active, group, onDelete, onNavigate }: {
  active: boolean;
  group: GroupRoom;
  onDelete: (group: GroupRoom) => void;
  onNavigate: AppSidebarProps["onNavigate"];
}) {
  const [menuOpen, setMenuOpen] = useState(false);
  const openMenuFromKeyboard = (event: KeyboardEvent<HTMLButtonElement>) => {
    if (event.key !== "ContextMenu" && !(event.shiftKey && event.key === "F10")) return;
    event.preventDefault();
    setMenuOpen(true);
  };
  const openMenuFromContext = (event: MouseEvent<HTMLDivElement>) => {
    event.preventDefault();
    setMenuOpen(true);
  };
  const title = group.title?.trim() || t("Yeni grup sohbeti");
  return <div className="group relative h-[30px] w-full min-w-0" data-menu-open={menuOpen} onContextMenu={openMenuFromContext}>
    <button aria-label={title} className="flex h-full w-full min-w-0 items-center gap-2 overflow-hidden rounded-sm pl-2 pr-[7px] text-left text-[var(--sidebar-thread-rest)] sidebar-row-glow data-[active=true]:text-foreground"
      data-active={active} onClick={() => onNavigate({ page: "group-chat", groupId: group.id })}
      onKeyDown={openMenuFromKeyboard} type="button">
      {/* The same slots as a chat row, so names line up. */}
      <span aria-hidden="true" className="flex shrink-0 items-center gap-1"><span className="size-3" /><UsersRound size={16} /></span>
      <span className="sidebar-row-title min-w-0 flex-1 truncate text-left text-[14px] leading-[18px] font-normal">{title}</span>
      <span data-thread-trailing="" className="flex min-w-[22px] shrink-0 items-center justify-end group-hover:invisible group-focus-within:invisible group-data-[menu-open=true]:invisible">
        <span data-thread-time="" className="min-w-0 shrink-0 text-[12px] leading-[14px] text-text-dim">{formatRelativeTime(group.last_message_at ?? group.created_at, new Date())}</span>
      </span>
    </button>
    <DropdownMenu onOpenChange={setMenuOpen} open={menuOpen}>
      <DropdownMenuTrigger asChild><button aria-label={t("{title} seçenekleri", { title })} className="absolute top-1/2 right-[7px] flex size-[22px] -translate-y-1/2 items-center justify-center rounded-sm text-muted-foreground opacity-0 transition-opacity hover:text-foreground group-hover:opacity-100 group-focus-within:opacity-100 focus-visible:opacity-100 data-[state=open]:opacity-100" type="button">
        <MoreHorizontal aria-hidden="true" size={14} strokeWidth={1.7} />
      </button></DropdownMenuTrigger>
      <DropdownMenuContent align="start" className="min-w-[152px] rounded-sm border border-[var(--customize-border)] bg-[var(--surface-raised)] p-1 shadow-xl" side="right" sideOffset={0}>
        <DropdownMenuItem className="rounded-sm px-2.5 py-2 text-[12px] text-[color:var(--error)] focus:bg-[var(--tone-2a1c1d)] focus:text-[color:var(--error)]" onSelect={() => onDelete(group)}>
          <Trash2 aria-hidden="true" size={14} strokeWidth={1.7} /><span>{t("Sil")}</span>
        </DropdownMenuItem>
      </DropdownMenuContent>
    </DropdownMenu>
  </div>;
}

function ConversationsSection({ onArchiveThread, activeThreadId, activeGroupId, chatProjects, onChatProjectChange, onNavigate,
  onRequestDelete, onRequestDeleteGroup, reload, repos, serverNames = {}, status, streamingSessionIds, unreachable = [] }: Pick<AppSidebarProps,
  "onArchiveThread" | "activeThreadId" | "activeGroupId" | "chatProjects" | "onChatProjectChange" | "onNavigate" | "reload" | "repos" | "serverNames" | "status" | "streamingSessionIds" | "unreachable">
  & { onRequestDelete: (thread: RepoThread) => void; onRequestDeleteGroup: (group: GroupRoom) => void }) {
  const items = repos.flatMap((repo) => [
    ...repo.threads.map((thread) => ({ kind: "chat" as const, timestamp: String(thread.updatedAt), thread })),
    ...(repo.groupChats ?? []).map((group) => ({ kind: "group" as const, timestamp: group.last_message_at ?? group.created_at, group })),
  ]).sort((left, right) => right.timestamp.localeCompare(left.timestamp));
  const [collapsed, setCollapsed] = useState(readConversationsCollapsed);
  const expanded = !collapsed;
  const toggle = () => setCollapsed((current) => {
    const next = !current;
    try { localStorage.setItem(CONVERSATIONS_COLLAPSE_STORAGE_KEY, String(next)); }
    catch { console.warn("Sohbetler bölümü tercihi kaydedilemedi."); }
    return next;
  });
  return <section className="mt-6 min-w-0">
    <SectionHeading>
      <button aria-expanded={expanded}
        className="flex items-center gap-1 text-left hover:text-foreground focus-visible:outline-none"
        onClick={toggle} type="button">
        {t("Sohbetler")}
        <ChevronDownIcon className={`transition-transform duration-150 motion-reduce:transition-none ${expanded ? "rotate-0" : "-rotate-90"}`} size={12} />
      </button>
    </SectionHeading>
    {expanded && <>
    {status === "error" ? <div className="mt-3 flex items-center gap-2 px-5 text-[12px] leading-[15px] text-text-dim">
      <span>{t("Amadeus servisine ulaşılamadı")}</span>
      <button aria-label={t("Tekrar dene")} className="text-muted-foreground hover:text-foreground" onClick={() => void reload()} type="button">{t("Tekrar dene")}</button>
    </div> : status === "loading" ? null : items.length === 0 ? <p className="mt-3 px-5 text-[12px] leading-[15px] text-text-dim">{t("Henüz sohbet yok")}</p>
      : <div className="mt-2 flex flex-col gap-0.5 px-3">
        {items.map((item) => item.kind === "chat" ? <ThreadRow active={item.thread.id === activeThreadId} chatProjects={chatProjects}
          isStreaming={streamingSessionIds.has(item.thread.id)} key={`chat:${item.thread.id}`}
          onChatProjectChange={onChatProjectChange} onNavigate={onNavigate} onArchiveThread={onArchiveThread} onRequestDelete={onRequestDelete} thread={item.thread}
          serverName={serverLabel(item.thread.id, serverNames)} />
          : <GroupChatRow active={item.group.id === activeGroupId} group={item.group} key={`group:${item.group.id}`}
            onDelete={onRequestDeleteGroup} onNavigate={onNavigate} />)}
      </div>}
    {status === "ready" && unreachable.map((server) => <p className="mt-2 px-5 text-[12px] leading-[15px] text-text-dim" data-server-unreachable={server.id} key={server.id}
      role="status">{t("{serverName}: erişilemiyor", { serverName: server.name })}</p>)}
    </>}
  </section>;
}

export function AppSidebar(props: AppSidebarProps) {
  const [deleteTarget, setDeleteTarget] = useState<ChatDeletionTarget | null>(null);
  const [deleteGroupTarget, setDeleteGroupTarget] = useState<GroupRoom | null>(null);
  const [deleteError, setDeleteError] = useState<string | null>(null);
  const [deleting, setDeleting] = useState(false);
  const [deletingGroup, setDeletingGroup] = useState(false);
  const [archiveOpen, setArchiveOpen] = useState(false);
  const targetStreaming = deleteTarget !== null && props.streamingSessionIds.has(deleteTarget.id);

  const requestDelete = (thread: RepoThread) => {
    setDeleteError(null);
    setDeleteTarget(chatDeletionTarget(thread));
  };
  const confirmDelete = async () => {
    if (!deleteTarget || chatDeletionDisabled(targetStreaming, deleting)) return;
    setDeleting(true);
    setDeleteError(null);
    try {
      await props.onDeleteThread(deleteTarget.id);
      setDeleteTarget(null);
    } catch (error) {
      setDeleteError(chatDeletionErrorMessage(error));
    } finally {
      setDeleting(false);
    }
  };
  const confirmDeleteGroup = async () => {
    if (!deleteGroupTarget || deletingGroup) return;
    setDeletingGroup(true);
    setDeleteError(null);
    try {
      await props.onDeleteGroup(deleteGroupTarget.id, deleteGroupTarget.status === "open");
      setDeleteGroupTarget(null);
    } catch (error) {
      setDeleteError(error instanceof Error ? error.message : t("Grup sohbeti silinemedi"));
    } finally {
      setDeletingGroup(false);
    }
  };

  return (
    <SidebarAgentsContext.Provider value={props.agents}>
    <aside className="app-sidebar-glass flex h-full w-[304px] shrink-0 cursor-default select-none flex-col border-r border-sidebar-border bg-sidebar">
      <SidebarHeader canGoBack={props.canGoBack} canGoForward={props.canGoForward} onBack={props.onBack} onForward={props.onForward} onToggle={props.onToggle} />
      <PrimaryNav activePage={props.activePage} botsActive={props.botsActive} onNavigate={props.onNavigate} onNewGroup={props.onNewGroup} onOpenSearch={props.onOpenSearch} />
      <SidebarScrollArea>
        {archiveOpen && props.onArchiveThread ? <SidebarArchive activeThreadId={props.activeThreadId} onArchive={props.onArchiveThread}
          onClose={() => setArchiveOpen(false)} onNavigate={props.onNavigate} onRequestDelete={requestDelete} sessions={props.sessions} /> : <>
        <ProjectsSection onArchiveThread={props.onArchiveThread} activePage={props.activePage} activeProjectId={props.activeProjectId} activeThreadId={props.activeThreadId}
          chatProjects={props.chatProjects} onConfigureProjectRun={props.onConfigureProjectRun} onRunProject={props.onRunProject} onChatProjectChange={props.onChatProjectChange} onNavigate={props.onNavigate}
          onNewProject={props.onNewProject} onRequestDelete={requestDelete} sessions={props.sessions}
          streamingSessionIds={props.streamingSessionIds} />
        <ConversationsSection onArchiveThread={props.onArchiveThread} activeThreadId={props.activeThreadId} activeGroupId={props.activeGroupId}
          chatProjects={props.chatProjects} onChatProjectChange={props.onChatProjectChange} onNavigate={props.onNavigate}
          onRequestDelete={requestDelete} onRequestDeleteGroup={(group) => { setDeleteError(null); setDeleteGroupTarget(group); }}
          reload={props.reload} repos={props.repos} serverNames={props.serverNames} status={props.status}
          streamingSessionIds={props.streamingSessionIds} unreachable={props.unreachable} />
        </>}
      </SidebarScrollArea>
      <SidebarFooter archivedCount={props.sessions.filter((session) => session.archived_at).length} archiveOpen={archiveOpen}
        onOpenSettings={() => props.onOpenSettings()} onToggleArchive={() => setArchiveOpen((open) => !open)}
        rooms={props.rooms} sessions={props.sessions} viewerKey={props.viewerKey} />
      <ConfirmDialog
        busy={deleting}
        confirmDisabled={chatDeletionDisabled(targetStreaming, deleting)}
        description={deleteTarget && <>{t("\"{deleteTargetTitle}\" ve tüm mesajları silinir. Bu geri alınamaz.", { deleteTargetTitle: deleteTarget.title })}</>}
        error={deleteError}
        onCancel={() => { setDeleteTarget(null); setDeleteError(null); }}
        onConfirm={() => void confirmDelete()}
        onOpenChange={(open) => {
          if (open || deleting) return;
          setDeleteTarget(null);
          setDeleteError(null);
        }}
        open={deleteTarget !== null}
        title={t("Sohbeti sil")}
      >
        {deleteTarget?.hasBranches && <p className="mt-1.5 text-[12px] leading-[16px] text-text-dim">{t("Bu sohbetten dallanan sohbetler silinmez.")}</p>}
        {targetStreaming && <p className="mt-2 text-[12px] leading-[16px] text-text-dim">{t("Yanıt bitince silebilirsin")}</p>}
      </ConfirmDialog>
      <ConfirmDialog
        busy={deletingGroup}
        description={deleteGroupTarget && (deleteGroupTarget.status === "open"
          ? <>{t("Grup kapatılıp kalıcı olarak silinecek. Bu işlem geri alınamaz. Grup: \"{deleteGroupTargetTitle}\".", { deleteGroupTargetTitle: deleteGroupTarget.title || t("Yeni grup sohbeti") })}</>
          : <>{t("\"{deleteGroupTargetTitle}\" ve mesajları silinir. Açık bir grubu önce \"Odayı kapat\" ile kapatmalısın. Bu işlem geri alınamaz.", { deleteGroupTargetTitle: deleteGroupTarget.title || t("Yeni grup sohbeti") })}</>)}
        error={deleteError}
        onCancel={() => setDeleteGroupTarget(null)}
        onConfirm={() => void confirmDeleteGroup()}
        onOpenChange={(open) => {
          if (open || deletingGroup) return;
          setDeleteGroupTarget(null);
          setDeleteError(null);
        }}
        open={deleteGroupTarget !== null}
        title={t("Grup sohbetini sil")}
      />
    </aside>
    </SidebarAgentsContext.Provider>
  );
}
