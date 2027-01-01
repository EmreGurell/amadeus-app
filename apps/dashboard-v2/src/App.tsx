import { ReviewPage } from "@/components/app/review/review-page";
import { AnimatePresence, motion } from "motion/react";
import { useGatewayAgents } from "@/hooks/use-gateway-agents";
import { useReducedAppMotion } from "@/hooks/use-reduced-app-motion";
import { acknowledgeReturnedChatWindowSeed, claimReturnedChatWindowSeed, focusChatWindowScope, onChatWindowTransition, prepareChatWindowDetach, readChatWindowSnapshot, requestChatWindowDetach, rollbackChatWindowDetach, type ChatWindowTransition } from "@/lib/chat-window-client";
import { completeComposerTransferSeed, relinquishComposerTransferAttachments, restoreComposerTransferSeed, type ComposerTransferSeed } from "@/lib/composer-transfer";
import { isWorkspaceTabDrag, readWorkspaceTabDrag } from "@/lib/workspace-tab-drag";
import { getAttachmentsScope, releaseAttachmentsScope, releaseAllAttachmentsScopes } from "@/hooks/use-attachments";
import { useProjectRunController } from "@/components/app/project-run-controller";
import { getManagedChatTurn } from "@/lib/chat-turn-manager";
import { WorkspaceTabs } from "@/components/app/workspace-tabs";
import { chatWorkspaceKey, isUnusedDraft, openWorkspaceTab, clearWorkspaceDraft, clearAllWorkspaceDrafts, moveWorkspaceDraft, type ChatRoute } from "@/lib/chat-workspace";
import { useDeepLinks } from "@/hooks/use-deep-links";
import { useCallback, useEffect, useMemo, useReducer, useRef, useState, useSyncExternalStore, type CSSProperties } from "react";
import { invoke } from "@tauri-apps/api/core";
import { PanelRight, Terminal } from "@/components/icons";
import { INITIAL_ROUTE_HISTORY, historyMoveRoute, routeHistoryReducer, type Route } from "@/app-route-history";
import { useDesktopAuth } from "@/components/app/auth-boundary";
import { createWorkspaceLayout, selectedWorkspaceRoute, workspaceLayoutReducer } from "@/lib/workspace-layout";
import { WorkspacePane } from "@/components/app/workspace-columns";
import { WorkspaceColumns } from "@/components/app/workspace-columns";
import { AppSidebar, sidebarReposForSessions } from "@/components/app/app-sidebar";
import { useConfirm } from "@/components/app/confirm-dialog";
import { subscribeToChatChanges } from "@/components/app/chat-change-stream";
import { useAutomationNotices } from "@/hooks/use-automation-notices";
import { ATTACHMENT_RELEASE_INTERVAL_MS, newChatRoute, releaseDueChatAttachments, requestChatDeletion,
  shouldNavigateAfterChatDeletion } from "@/components/app/chat-deletion";
import { CHAT_TURN_RUNNING_ELSEWHERE, chatHasRunningTurn } from "@/lib/chat-running-turn";
import { ChatScreen, type ProjectChatHandoff } from "@/components/app/chat-screen";
import { SearchDialog, type SearchActionTarget } from "@/components/app/search-dialog";
import { ClaudeImportDialog } from "@/components/app/claude-import-dialog";
import { claudeImportAvailable } from "@/lib/claude-import";
import { notesAvailable } from "@/lib/notes";
import { useGatewayMeta } from "@/lib/gateway-compat";
import { LOCAL_ENV } from "@/lib/connection-client";
import { AttentionDialog } from "@/components/app/attention-dialog";
import { OnboardingTour } from "@/components/app/onboarding-tour";
import { ShortcutHelpDialog } from "@/components/app/shortcut-help-dialog";
import { useShortcutHandlers, useShortcutOverrides } from "@/hooks/use-shortcuts";
import { bindingLabel, effectiveBinding } from "@/lib/shortcuts";
import { ProjectChatsPage } from "@/components/app/project-chats-page";
import { AddRepoPage, ChatProjectPage, CreateChatProjectDialog, useChatProjects } from "@/components/app/chat-projects";
import { GroupChatScreen } from "@/components/app/group-chat-screen";
import { GroupNewScreen } from "@/components/app/group-new-screen";
import { groupNoticeForRoute, type GroupNotice } from "@/components/app/group-notice";
import { runGroupDeleteFlow } from "@/components/app/group-delete-flow";
import { runAfterDirtyEditorApproval, type EditorLeaveApprovalToken } from "@/components/app/app-dirty-guard";
import type { GroupNewOutcome } from "@/components/app/group-new-flow";
import { clearMessageQueue } from "@/components/app/message-queue";
import { deleteAttachment } from "@/lib/attachment-api";
import { deleteUnboundOrQueueAttachments } from "@/lib/chat-attachment-cleanup";
import { CustomizePage } from "@/components/app/customize/customize-page";
import { agentLeaveAction, routeKeepingDraft, isSameAgentEditorRoute } from "@/lib/agent-editor-route";
import { seedBotChatDraft } from "@/lib/bot-chat";
import { NotesPage } from "@/components/app/notes/notes-page";
import { AutomationsPage } from "@/components/app/automations/automations-page";
import { SidebarToggleIcon } from "@/components/app/icons";
import {
  APP_TITLEBAR_CONTROL_INSET,
  APP_TITLEBAR_HEIGHT_PX,
} from "@/components/app/app-titlebar-layout";
import { SettingsDialog, type SettingsSection } from "@/components/app/settings-dialog";
import type { ChatForkSeed } from "@/hooks/use-chat-session";
import { useSidebarData } from "@/hooks/use-sidebar-data";
import { useServers } from "@/lib/connection-client";
import { chatIsDeleted, knownSessionIdsAfterRefresh } from "@/lib/chat-session-reconcile";
import { encodeSessionId } from "@/lib/session-ref";
import { apiJson, apiStream, archiveChatSession, updateChatSessionChatProject, withLinkedFolder, type ChatSession } from "@/lib/api";
import { getStreamingChatSessionIds, markChatResultDelivered, subscribeToChatSessionRuntime } from "@/lib/chat-session-runtime";
import { isChatOpen } from "@/lib/automation-notices";
import { watchFinishedChats } from "@/lib/finish-chime";
import { askForNotifications, onNotificationOpensChat } from "@/lib/notification-access";
import { clearSessionStorageArtifacts } from "@/lib/chat-session-storage";
import { type ChatProjectDraft, type ChatProjectDraftAction, chatProjectDraftReducer, chatProjectIdForDraft, projectIdForDraft } from "@/lib/chat-project-draft";
import { quickChatSubmissionForDraft, runQuickChatHandoff, type QuickChatSubmission } from "@/lib/quick-chat-flow";
import { listenForQuickChatEvents, runQuickChatSettingsHandoff } from "@/lib/quick-chat-events";
import { readQuickChatEnabled } from "@/lib/quick-chat-preferences.mjs";
import { UsageLimitResumeNotice } from "@/components/app/usage-limit-resume-notice";
import { forgetChatResumes } from "@/lib/usage-limit-resume";
import { cancelServerResumesForChat } from "@/lib/chat-resume-server";
import { t } from "@amadeus/chat-core/i18n";

const RIGHT_PANEL_STORAGE_KEY = "amadeus.v2.rightPanel";
type QuickChatHandoffDraft = Omit<QuickChatSubmission, "id"> & Partial<Pick<ProjectChatHandoff, "chatProjectId" | "projectId" | "attachments" | "skillIds">>;
type AppQuickChatSubmission = QuickChatSubmission & Partial<Pick<ProjectChatHandoff, "chatProjectId" | "projectId" | "attachments" | "skillIds">>;

function isSameAutomationEditorRoute(current: Route, next: Route): boolean {
  return current.page === "automations" && current.automationId !== undefined
    && next.page === "automations" && current.automationId === next.automationId;
}

function readRightPanelPreference(): boolean {
  try {
    return localStorage.getItem(RIGHT_PANEL_STORAGE_KEY) !== "closed";
  } catch {
    return true;
  }
}

function EmptyPage() {
  return <main className="min-h-0 flex-1" />;
}

function RestoreSidebarButton({ onClick }: { onClick: () => void }) {
  return (
    <button
      aria-label={t("Kenar çubuğunu aç")}
      className="absolute z-10 flex size-8 -translate-y-1/2 items-center justify-center text-muted-foreground hover:text-foreground"
      onClick={onClick}
      style={{ left: APP_TITLEBAR_CONTROL_INSET, top: APP_TITLEBAR_HEIGHT_PX / 2 }}
      type="button"
    >
      <SidebarToggleIcon size={16} />
    </button>
  );
}

function App() {
  const reducedMotion = useReducedAppMotion();
  const viewer = useDesktopAuth()?.user;
  const userName = viewer?.name ?? t("Sen");
  const workspaceLifetime = useRef(0);
  useEffect(() => {
    const lifetime = ++workspaceLifetime.current;
    return () => {
      // StrictMode replays setup before this microtask. AuthBoundary keys the
      // entire App by the retained account, so only a real departure releases it.
      queueMicrotask(() => {
        if (workspaceLifetime.current !== lifetime) return;
        releaseAllAttachmentsScopes();
        clearAllWorkspaceDrafts();
      });
    };
  }, []);
  const [history, dispatch] = useReducer(routeHistoryReducer, INITIAL_ROUTE_HISTORY);
  const [chatProjectDrafts, dispatchChatProjectDraft] = useReducer((state: Record<number, ChatProjectDraft | null>, action: ChatProjectDraftAction) => {
    if (action.type === "routeChanged") return state;
    return { ...state, [action.draftId]: chatProjectDraftReducer(state[action.draftId] ?? null, action) };
  }, {});
  const nextDraftId = useRef(0);
  const [sidebarOpen, setSidebarOpen] = useState(true);
  const [rightPanelOpen, setRightPanelOpen] = useState(readRightPanelPreference);
  const [terminalOpen, setTerminalOpen] = useState(false);
  const [terminalWorkdir, setTerminalWorkdir] = useState<{ routeKey: string; cwd: string | null } | null>(null);
  const runner = useProjectRunController({ onRevealTerminal: () => setTerminalOpen(true) });
  const toggleTerminal = useCallback(() => setTerminalOpen((open) => !open), []);
  const [settingsOpen, setSettingsOpen] = useState(false);
  const [searchOpen, setSearchOpen] = useState(false);
  const [shortcutHelpOpen, setShortcutHelpOpen] = useState(false);
  const [attentionOpen, setAttentionOpen] = useState(false);
  const [createProjectOpen, setCreateProjectOpen] = useState(false);
  const [claudeImportOpen, setClaudeImportOpen] = useState(false);
  // The app's own (local) gateway: the terminal's files are on this Mac.
  const claudeImportOffered = claudeImportAvailable(useGatewayMeta());
  const [settingsSection, setSettingsSection] = useState<SettingsSection>("general");
  const [agentEditorDirty, setAgentEditorDirty] = useState(false);
  const [automationEditorDirty, setAutomationEditorDirty] = useState(false);
  const [noteDirty, setNoteDirty] = useState(false);
  const [workspaceDragging, setWorkspaceDragging] = useState(false);
  const [quickChatSubmission, setQuickChatSubmission] = useState<AppQuickChatSubmission | null>(null);
  const [chatNotice, setChatNotice] = useState<string | null>(null);
  // A project source to open once the project page is shown (a context chunk's chip in a chat); cleared when handled.
  const [projectSourceRequest, setProjectSourceRequest] = useState<{ projectId: number; sourceId: number } | null>(null);
  const [groupNotice, setGroupNotice] = useState<GroupNotice | null>(null);
  const [groupMessageRecovery, setGroupMessageRecovery] = useState<{ groupId: string; draft: string; dispatchTo: string[]; error: string } | null>(null);
  const confirm = useConfirm();
  const autoSentForkDrafts = useRef(new Set<number>());
  const quickChatDraftCounter = useRef(0);
  const { repos, projects, sessions, rooms, serverNames, unreachable, homeDir, status, reload, reloadSessions, unreachableTargets } = useSidebarData();
  const { chatProjects, reloadChatProjects, removeMissingChatProject } = useChatProjects();
  const { agents: sidebarAgents } = useGatewayAgents();
  const sidebarRepos = useMemo(() => sidebarReposForSessions(repos, sessions), [repos, sessions]);
  const route = history.routes[history.index];
  const chatProjectDraft = route.page === "chat" ? chatProjectDrafts[route.draftId ?? 0] ?? null : null;
  const [workspace, dispatchWorkspace] = useReducer(workspaceLayoutReducer, undefined,
    () => createWorkspaceLayout({ page: "chat", sessionId: null, draftId: 0 }));
  const workspaceTabs = workspace.groups.flatMap((group) => group.tabs);
  const workspaceFrameKeys = useRef(new Map<string, string>());
  const [transferStates, setTransferStates] = useState<Record<string, "queued" | "frozen" | "failed">>({});
  const [pendingReturnedScopes, setPendingReturnedScopes] = useState<Record<string, number>>({});
  const transferSeeds = useRef(new Map<string, { transferId: string; seed: ComposerTransferSeed }>());
  const nativeTransition = useRef<(event: ChatWindowTransition) => void>(() => {});
  useEffect(() => {
    let live = true; let unlisten: (() => void) | undefined;
    void onChatWindowTransition((event) => nativeTransition.current(event)).then((release) => { if (live) unlisten = release; else release(); });
    return () => { live = false; unlisten?.(); };
  }, []);
  const workspaceRef = useRef(workspace);
  workspaceRef.current = workspace;
  const sweepDrafts = useRef(false);
  useEffect(() => {
    if (route.page === "chat") {
      openWorkspaceTab([], route);
      const key = chatWorkspaceKey(route), layout = workspaceRef.current;
      sweepDrafts.current ||= !layout.externalTabs[key] && !layout.groups.some((group) => group.tabs.some((tab) => chatWorkspaceKey(tab) === key));
      dispatchWorkspace({ type: "open", route });
    }
  }, [route]);
  // A chat opened in a new tab takes the place of the new-chat tabs nobody used, the one the app starts with first of all.
  // After the layout changed: a tab that left the screen has written its draft by then; one with no draft written is kept.
  useEffect(() => {
    if (!sweepDrafts.current) return;
    sweepDrafts.current = false;
    for (const group of workspace.groups) for (const tab of group.tabs) {
      const key = chatWorkspaceKey(tab);
      if (tab.sessionId !== null || key === group.selectedKey || tab.fork || workspace.pendingDetach[key] || transferStates[key]
        || quickChatSubmission?.id === tab.draftId || getManagedChatTurn(key) || !isUnusedDraft(key)
        || getAttachmentsScope(key).getSnapshot().items.length) continue;
      dispatchWorkspace({ type: "close", key });
      clearWorkspaceDraft(key);
      releaseAttachmentsScope(key);
    }
  }, [workspace]); // eslint-disable-line react-hooks/exhaustive-deps
  useEffect(() => {
    for (const tab of workspaceRef.current.groups.flatMap((group) => group.tabs)) {
      if (tab.sessionId !== null && history.deletedSessionIds.has(tab.sessionId)) {
        dispatchWorkspace({ type: "close", key: chatWorkspaceKey(tab) });
      }
    }
  }, [history.deletedSessionIds]);
  const activeQuickChatSubmission = route.page === "chat"
    ? quickChatSubmissionForDraft(quickChatSubmission, route.draftId) : null;
  const activeProjectId = route.page === "project" || route.page === "project-chats" ? route.projectId
    : route.page === "chat"
      ? route.sessionId === null
        ? activeQuickChatSubmission?.chatProjectId ?? chatProjectIdForDraft(chatProjectDraft, route.draftId) ?? null
        : sessions.find((session) => session.id === route.sessionId)?.chat_project_id ?? null
      : null;
  const terminalRouteKey = route.page === "chat" ? `chat:${route.sessionId ?? `draft:${route.draftId ?? 0}`}`
    : route.page === "project" || route.page === "project-chats" ? `${route.page}:${route.projectId}` : route.page;
  const onTerminalWorkdirChange = useCallback((cwd: string | null) => {
    setTerminalWorkdir({ routeKey: terminalRouteKey, cwd });
  }, [terminalRouteKey]);
  const projectTerminalCwd = chatProjects.find((project) => project.id === activeProjectId)?.repo?.repo_path;
  const terminalCwd = (terminalWorkdir?.routeKey === terminalRouteKey ? terminalWorkdir.cwd : null)
    ?? projectTerminalCwd ?? homeDir;
  const routeRef = useRef(route);
  routeRef.current = route;
  const historyRef = useRef(history);
  historyRef.current = history;
  const activeQuickChatRouteIdRef = useRef<number | null>(null);
  useEffect(() => {
    if (!quickChatSubmission) {
      activeQuickChatRouteIdRef.current = null;
      return;
    }
    const isSubmissionDraft = route.page === "chat" && route.draftId === quickChatSubmission.id;
    if (isSubmissionDraft) {
      activeQuickChatRouteIdRef.current = quickChatSubmission.id;
      return;
    }
    if (activeQuickChatRouteIdRef.current !== quickChatSubmission.id) return;
    activeQuickChatRouteIdRef.current = null;
    const submissionId = quickChatSubmission.id;
    setQuickChatSubmission((current) => current?.id === submissionId ? null : current);
  }, [quickChatSubmission, route]);
  useEffect(() => {
    dispatchChatProjectDraft({ type: "routeChanged", route });
  }, [route]);
  const localDeleteIds = useRef(new Set<number>());
  const observedDeleteIds = useRef(new Set<number>());
  const completedLocalDeleteIds = useRef(new Set<number>());
  const chatTranscriptAttachmentIds = useRef(new Map<number, ReadonlySet<string>>());
  const streamingSessionIds = useSyncExternalStore(
    subscribeToChatSessionRuntime,
    getStreamingChatSessionIds,
    getStreamingChatSessionIds,
  );
  useEffect(() => watchFinishedChats(), []);
  const fullPageAgentEditor = route.page === "customize" && route.tab === "agents" && Boolean(route.editor);
  const fullPageAutomationEditor = route.page === "automations" && route.automationId !== undefined;
  const approveEditorLeave = useCallback((nextRoute: Route | null, action: () => void, options: {
    clearDirty?: boolean;
    approvalToken?: EditorLeaveApprovalToken;
  } = {}) => {
    const currentIsAgentEditor = route.page === "customize" && route.tab === "agents" && Boolean(route.editor);
    const leavesAgentEditor = currentIsAgentEditor && (nextRoute === null || !isSameAgentEditorRoute(route, nextRoute));
    const currentIsAutomationEditor = route.page === "automations" && route.automationId !== undefined;
    const leavesAutomationEditor = currentIsAutomationEditor && (nextRoute === null || !isSameAutomationEditorRoute(route, nextRoute));
    const leavesNote = route.page === "notes" && !(nextRoute?.page === "notes" && nextRoute.path === route.path);
    const dirtyEditorWillBeLeft = (leavesNote && noteDirty) || (leavesAgentEditor && agentEditorDirty) || (leavesAutomationEditor && automationEditorDirty);
    return runAfterDirtyEditorApproval(dirtyEditorWillBeLeft, () => confirm({
      title: t("Değişiklikler kaybolacak"),
      description: t("Kaydedilmemiş değişiklikler kaybolacak. Devam edilsin mi?"),
      confirmLabel: t("Devam et"),
    }), () => {
      if (options.clearDirty !== false) {
        if (leavesAgentEditor && agentEditorDirty) setAgentEditorDirty(false);
        if (leavesAutomationEditor && automationEditorDirty) setAutomationEditorDirty(false);
        if (leavesNote && noteDirty) setNoteDirty(false);
      }
      action();
    }, options.approvalToken);
  }, [agentEditorDirty, automationEditorDirty, confirm, noteDirty, route]);
  const approveEditorLeaveRef = useRef(approveEditorLeave);
  approveEditorLeaveRef.current = approveEditorLeave;
  const navigationGeneration = useRef(0);
  const navigateTo = useCallback((nextRoute: Route, approvalToken?: EditorLeaveApprovalToken) => {
    const generation = ++navigationGeneration.current;
    const enter = () => approveEditorLeave(nextRoute, () => {
      if (navigationGeneration.current !== generation) return;
      setChatNotice(null);
      dispatch({ type: "navigate", route: nextRoute });
    }, { approvalToken });
    if (nextRoute.page === "chat" && "__TAURI_INTERNALS__" in window) {
      return focusChatWindowScope(chatWorkspaceKey(nextRoute)).then((elsewhere) =>
        elsewhere || navigationGeneration.current !== generation ? false : enter()
      ).catch(() => { setChatNotice(t("Sohbet penceresi doğrulanamadı.")); return false; });
    }
    return enter();
  }, [approveEditorLeave]);
  const handleNavigate = useCallback((nextRoute: Route) => {
    const route = nextRoute.page === "chat" && nextRoute.sessionId === null
      ? { ...nextRoute, draftId: ++nextDraftId.current } : nextRoute;
    return navigateTo(route);
  }, [navigateTo]);
  // A click on a system notification opens its chat, also one in a window of its own.
  const openChatRef = useRef(handleNavigate);
  openChatRef.current = handleNavigate;
  useEffect(() => {
    askForNotifications();
    return onNotificationOpensChat((sessionId) => { void openChatRef.current({ page: "chat", sessionId }); });
  }, []);
  const openProjectSource = useCallback((projectId: number, sourceId: number) => {
    setProjectSourceRequest({ projectId, sourceId });
    void handleNavigate({ page: "project", projectId });
  }, [handleNavigate]);
  const navigateHistory = useCallback((type: "back" | "forward") => {
    const nextRoute = historyMoveRoute(history, type);
    if (!nextRoute) return;
    const generation = ++navigationGeneration.current;
    const enter = () => approveEditorLeave(nextRoute, () => {
      if (navigationGeneration.current === generation) dispatch({ type });
    });
    if (nextRoute.page === "chat" && "__TAURI_INTERNALS__" in window) {
      void focusChatWindowScope(chatWorkspaceKey(nextRoute)).then((elsewhere) => {
        if (!elsewhere && navigationGeneration.current === generation) enter();
      });
    } else enter();
  }, [approveEditorLeave, history.index, history.routes]);
  const onSessionCreated = useCallback((row: ChatSession, source?: { sessionId: number | null; draftId: number }) => {
    const currentRoute = routeRef.current;
    const origin: ChatRoute | null = source ? { page: "chat", ...source }
      : currentRoute.page === "chat" ? currentRoute : null;
    if (origin) {
      if (origin.sessionId === null) dispatchChatProjectDraft({ type: "sessionCreated", draftId: origin.draftId ?? 0 });
      const originKey = chatWorkspaceKey(origin);
      const sessionKey = `session:${row.id}`;
      workspaceFrameKeys.current.set(sessionKey, workspaceFrameKeys.current.get(originKey) ?? originKey);
      moveWorkspaceDraft(originKey, sessionKey);
      setTransferStates((states) => {
        const from = chatWorkspaceKey(origin), to = `session:${row.id}`;
        if (!states[from]) return states;
        const next = { ...states, [to]: states[from] }; delete next[from]; return next;
      });
      if (origin.sessionId === null) dispatchWorkspace({ type: "promoteDraft", draftId: origin.draftId ?? 0, sessionId: row.id });
      if (origin.sessionId === null) dispatch({ type: "promoteDraft", draftId: origin.draftId ?? 0, sessionId: row.id });
    }
    if (!origin || (currentRoute.page === "chat" && chatWorkspaceKey(currentRoute) === chatWorkspaceKey(origin))) {
      dispatch({ type: "replace", route: { page: "chat", sessionId: row.id } });
    }
  }, []);
  const updateChatTranscriptAttachmentIds = useCallback((sessionId: number, ids: ReadonlySet<string>) => {
    chatTranscriptAttachmentIds.current.set(sessionId, ids);
  }, []);
  const clearSessionArtifacts = useCallback((sessionId: number) => {
    clearSessionStorageArtifacts(sessionId);
    clearWorkspaceDraft(`session:${sessionId}`);
    forgetChatResumes(`session:${sessionId}`);
    releaseAttachmentsScope(`session:${sessionId}`, chatTranscriptAttachmentIds.current.get(sessionId));
    const referencedIds = chatTranscriptAttachmentIds.current.get(sessionId) ?? new Set<string>();
    chatTranscriptAttachmentIds.current.delete(sessionId);
    for (const message of clearMessageQueue(sessionId)) {
      void deleteUnboundOrQueueAttachments((message.attachments ?? []).map(({ id }) => id), referencedIds, {
        deleteUnbound: deleteAttachment,
        queueRelease: (ids) => apiJson("backend", "POST", "/chat/attachments/release-queue", { ids }),
        onError: (id, error) => console.warn(`Silinen sohbetin sıralı eki temizlenemedi (${id}):`, error),
      });
    }
  }, []);
  const navigateToNewChat = useCallback(() => {
    return navigateTo(newChatRoute(++nextDraftId.current));
  }, [navigateTo]);
  const openBotChat = useCallback((agentId: string, text?: string, env?: string) => {
    const draftId = ++nextDraftId.current;
    seedBotChatDraft(draftId, agentId, text, env);
    return navigateTo(newChatRoute(draftId));
  }, [navigateTo]);
  const acceptQuickChatSubmission = useCallback((payload: QuickChatHandoffDraft, requestedDraftId?: number,
    restoreQuickChat = true): boolean => {
    const draftId = requestedDraftId ?? ++nextDraftId.current;
    if (requestedDraftId !== undefined) nextDraftId.current = Math.max(nextDraftId.current, requestedDraftId);
    const restoreQuickChatDraft = () => {
      if (!restoreQuickChat) return;
      void invoke("quick_chat_hide", { restore: payload }).catch(() => {
        console.warn("Hızlı sohbet taslağı geri yüklenemedi.");
      });
    };
    return runQuickChatHandoff(payload, draftId,
      (nextRoute, action) => {
        const approval = approveEditorLeaveRef.current(nextRoute, action);
        if (typeof approval === "boolean") return approval;
        void approval.then((accepted) => {
          if (!accepted) restoreQuickChatDraft();
        });
        return true;
      }, (handoff) => {
        quickChatDraftCounter.current = handoff.submission.id;
        setChatNotice(null);
        setGroupNotice(null);
        setQuickChatSubmission({ ...handoff.submission,
          ...(payload.chatProjectId !== undefined ? { chatProjectId: payload.chatProjectId } : {}),
          ...(payload.projectId !== undefined ? { projectId: payload.projectId } : {}),
          ...(payload.attachments?.length ? { attachments: payload.attachments } : {}),
          ...(payload.skillIds?.length ? { skillIds: payload.skillIds } : {}) });
        dispatchChatProjectDraft({ type: "handoffAccepted", draftId: handoff.submission.id,
          chatProjectId: payload.chatProjectId, projectId: payload.projectId });
        dispatch({ type: "navigate", route: handoff.route });
        if (restoreQuickChat) void invoke("quick_chat_hide", { restore: null }).catch(() => {
          console.warn("Hızlı sohbet taslağı temizlenemedi.");
        });
      }, restoreQuickChatDraft);
  }, []);
  const acceptQuickChatSubmissionRef = useRef(acceptQuickChatSubmission);
  acceptQuickChatSubmissionRef.current = acceptQuickChatSubmission;
  const refreshChatSessions = useCallback(() => {
    void reloadSessions().then((refreshedSessions) => {
      // A chat on a server that did not answer is unknown, not deleted: its routes stay.
      const down = unreachableTargets();
      const refreshedIds = refreshedSessions?.map((session) => session.id) ?? null;
      dispatch({ type: "sessionsRefreshed", sessionIds: knownSessionIdsAfterRefresh(refreshedIds, historyRef.current.routes, down) });
      if (!refreshedIds) return;
      const current = routeRef.current;
      if (current.page !== "chat" || current.sessionId === null || !chatIsDeleted(current.sessionId, refreshedIds, down)) return;
      setChatNotice(t("Bu sohbet silindi"));
      navigateToNewChat();
    });
  }, [navigateToNewChat, reloadSessions, unreachableTargets]);
  const updateChatSessionProject = useCallback(async (sessionId: number, chatProjectId: number | null) => {
    try {
      await updateChatSessionChatProject(sessionId, chatProjectId);
      refreshChatSessions();
    } catch {
      setChatNotice(t("Sohbetin proje bağlantısı güncellenemedi."));
    }
  }, [refreshChatSessions]);
  const archiveThread = useCallback(async (sessionId: number, archived: boolean) => {
    try {
      await archiveChatSession(sessionId, archived);
      refreshChatSessions();
    } catch (error) {
      setChatNotice((error as { status?: number }).status === 501 ? t("Bu sunucunun sürümünde arşiv yok; sunucu güncellenince çalışır.") : archived ? t("Sohbet arşivlenemedi.") : t("Sohbet arşivden çıkarılamadı."));
    }
  }, [refreshChatSessions]);
  const handleChatDeletedElsewhere = useCallback((sessionId: number) => {
    clearSessionArtifacts(sessionId);
    if (localDeleteIds.current.has(sessionId)) {
      observedDeleteIds.current.add(sessionId);
      void reload();
      return;
    }
    if (completedLocalDeleteIds.current.has(sessionId)) return;
    dispatch({ type: "chatDeleted", sessionId });
    void reload();
    const current = routeRef.current;
    if (!shouldNavigateAfterChatDeletion(current.page === "chat" ? current.sessionId : null, sessionId)) return;
    setChatNotice(t("Bu sohbet silindi"));
    navigateToNewChat();
  }, [clearSessionArtifacts, reload, navigateToNewChat]);
  const deleteThread = useCallback(async (sessionId: number) => {
    if (streamingSessionIds.has(sessionId)) throw new Error(t("Yanıt bitince silebilirsin"));
    if (await chatHasRunningTurn(sessionId)) throw new Error(CHAT_TURN_RUNNING_ELSEWHERE);
    // A server that owns automatic resume would otherwise still send the continue message to the deleted chat's
    // session. Best effort: a failure is logged and the delete goes on.
    await cancelServerResumesForChat(sessionId);
    localDeleteIds.current.add(sessionId);
    try {
      let deletedRemotelyDuringRequest = false;
      try {
        await requestChatDeletion(sessionId, (path) => apiJson("backend", "DELETE", path));
      } catch (error) {
        if (!observedDeleteIds.current.has(sessionId)) throw error;
        deletedRemotelyDuringRequest = true;
      }
      completedLocalDeleteIds.current.add(sessionId);
      const current = routeRef.current;
      const shouldNavigate = shouldNavigateAfterChatDeletion(current.page === "chat" ? current.sessionId : null, sessionId);
      dispatch({ type: "chatDeleted", sessionId });
      clearSessionArtifacts(sessionId);
      if (shouldNavigate) {
        setChatNotice(deletedRemotelyDuringRequest ? t("Bu sohbet silindi") : null);
        navigateToNewChat();
      }
      await reload();
    } finally {
      localDeleteIds.current.delete(sessionId);
      observedDeleteIds.current.delete(sessionId);
    }
  }, [clearSessionArtifacts, reload, navigateToNewChat, streamingSessionIds]);
  const deleteGroup = useCallback(async (groupId: string, isOpen: boolean) => {
    const roomPath = `/v1/rooms/${encodeURIComponent(groupId)}`;
    await runGroupDeleteFlow({
      isOpen,
      closeRoom: () => apiJson("gateway", "POST", `${roomPath}/close`),
      deleteRoom: () => apiJson("gateway", "DELETE", roomPath),
      refreshRooms: reload,
    });
    const current = routeRef.current;
    const replacementRoute = current.page === "group-chat" && current.groupId === groupId
      ? newChatRoute(++nextDraftId.current) : undefined;
    dispatch({ type: "groupDeleted", groupId, ...(replacementRoute ? { replacementRoute } : {}) });
  }, [reload]);
  const onGroupCreated = useCallback((outcome: GroupNewOutcome) => {
    const { group, inviteFailures, firstMessageFailure } = outcome;
    setGroupNotice(inviteFailures.length > 0 ? {
      groupId: group.id,
      message: t("Grup başladı; {inviteFailuresLength} işlem tamamlanamadı. {inviteFailures}", { inviteFailuresLength: inviteFailures.length, inviteFailures: inviteFailures.join(" · ") }),
    } : null);
    setGroupMessageRecovery(firstMessageFailure
      ? { groupId: group.id, ...firstMessageFailure } : null);
    dispatch({ type: "replace", route: { page: "group-chat", groupId: group.id } });
    void reload();
  }, [reload]);
  useEffect(() => {
    setGroupNotice((notice) => groupNoticeForRoute(notice, route));
  }, [route]);
  useEffect(() => {
    const groupIds = rooms.map((group) => group.id);
    const current = routeRef.current;
    const replacementRoute = current.page === "group-chat" && !groupIds.includes(current.groupId)
      ? newChatRoute(++nextDraftId.current) : undefined;
    dispatch({ type: "groupsRefreshed", groupIds, ...(replacementRoute ? { replacementRoute } : {}) });
  }, [rooms]);
  const onGroupMessageDraftSent = useCallback((groupId: string) => {
    setGroupMessageRecovery((current) => current?.groupId === groupId ? null : current);
  }, []);
  useEffect(() => {
    const onFocus = () => { void reload(); };
    window.addEventListener("focus", onFocus);
    return () => window.removeEventListener("focus", onFocus);
  }, [reload]);
  useEffect(() => {
    let active = true;
    let running = false;
    const run = async () => {
      if (running) return;
      running = true;
      try {
        await releaseDueChatAttachments({
          getDue: () => apiJson("backend", "GET", "/chat/attachments/release-due"),
          release: (ids) => apiJson("gateway", "POST", "/v1/attachments/release", { ids }),
          acknowledge: (ids) => apiJson("backend", "POST", "/chat/attachments/release-ack", { ids }),
        });
      } catch (error) {
        if (active) console.warn("Ek bırakma kuyruğu işlenemedi:", error);
      } finally {
        running = false;
      }
    };
    void run();
    const timer = window.setInterval(() => { void run(); }, ATTACHMENT_RELEASE_INTERVAL_MS);
    return () => {
      active = false;
      window.clearInterval(timer);
    };
  }, []);
  const noteChatTouched = useAutomationNotices(sessions);
  // A result an automation wrote to a chat (H7.2f): unread unless it is open, and an open one reads it in.
  const noteChatDelivered = useCallback((sessionId: number, at?: string) => {
    markChatResultDelivered(sessionId, isChatOpen(sessionId));
    noteChatTouched(sessionId, { kind: "updated", delivered: true, ...(at ? { at } : {}) });
  }, [noteChatTouched]);
  useEffect(() => subscribeToChatChanges(apiStream, refreshChatSessions, handleChatDeletedElsewhere, noteChatTouched, noteChatDelivered),
    [handleChatDeletedElsewhere, noteChatDelivered, noteChatTouched, refreshChatSessions]);
  // A chat started or deleted elsewhere (a phone paired with a server) shows up without a refocus.
  const { list: serverList } = useServers();
  const signedInServers = serverList?.servers.filter((server) => server.signed_in).map((server) => server.id).join(",") ?? "";
  useEffect(() => {
    const stops = signedInServers.split(",").filter(Boolean).map((serverId) => subscribeToChatChanges(
      (service, method, path, body, onLine) => apiStream(service, method, path, body, onLine, undefined, serverId),
      refreshChatSessions,
      (remoteId) => handleChatDeletedElsewhere(encodeSessionId(serverId, remoteId)),
      // A server's backend may be older and never say `delivered`; its plain changes still read an open chat.
      (remoteId, touch) => noteChatTouched(encodeSessionId(serverId, remoteId), { ...touch, delivered: true }),
      (remoteId, at) => noteChatDelivered(encodeSessionId(serverId, remoteId), at)));
    return () => { for (const stop of stops) stop(); };
  }, [handleChatDeletedElsewhere, noteChatDelivered, noteChatTouched, refreshChatSessions, signedInServers]);
  const openSettings = useCallback((section?: SettingsSection) => {
    if (section) setSettingsSection(section);
    setSettingsOpen(true);
  }, []);
  const notesOffered = notesAvailable(useGatewayMeta());
  useShortcutHandlers({
    search: () => setSearchOpen(true),
    "new-chat": () => { handleNavigate({ page: "chat", sessionId: null }); },
    settings: () => openSettings(),
    "toggle-sidebar": () => setSidebarOpen((open) => !open),
    "toggle-terminal": toggleTerminal,
    "shortcut-help": () => setShortcutHelpOpen(true),
    attention: () => setAttentionOpen(true),
    "new-group": () => { void navigateTo({ page: "group-new" }); },
    bots: () => { handleNavigate({ page: "customize", tab: "agents" }); },
    automations: () => { handleNavigate({ page: "automations" }); },
    customize: () => { handleNavigate({ page: "customize", tab: "store" }); },
    ...(notesOffered ? { notes: () => { handleNavigate({ page: "notes" }); } } : {}),
  });
  useDeepLinks(handleNavigate, confirm);
  const terminalBinding = effectiveBinding("toggle-terminal", useShortcutOverrides());
  const navigateFromSearch = useCallback((nextRoute: Route) => {
    const result = handleNavigate(nextRoute);
    if (typeof result === "boolean") return result;
    void result.then((accepted) => {
      if (accepted) setSearchOpen(false);
    });
    return false;
  }, [handleNavigate]);
  const onSelectSearchAction = useCallback((target: SearchActionTarget) => {
    if (target.kind === "new-project") {
      setCreateProjectOpen(true);
      return true;
    }
    if (target.kind === "claude-import") {
      setClaudeImportOpen(true);
      return true;
    }
    if (target.kind === "settings") {
      openSettings(target.section);
      return true;
    }
    if (target.kind === "shortcut") {
      if (target.id === "shortcut-help") setShortcutHelpOpen(true);
      else if (target.id === "attention") setAttentionOpen(true);
      else if (target.id === "toggle-sidebar") setSidebarOpen((open) => !open);
      else toggleTerminal();
      return true;
    }
    return navigateFromSearch(target.route);
  }, [navigateFromSearch, openSettings, toggleTerminal]);
  const onProjectDeleted = useCallback(() => {
    void reloadChatProjects();
    handleNavigate({ page: "chat", sessionId: null });
  }, [handleNavigate, reloadChatProjects]);
  useEffect(() => {
    let active = true;
    let unlisten: (() => void) | undefined;
    void listenForQuickChatEvents(acceptQuickChatSubmissionRef, () => {
      if (!active) return;
      void runQuickChatSettingsHandoff(() => invoke("quick_chat_hide", { restore: null }), () => {
        if (!active) return;
        setSettingsSection("accounts");
        setSettingsOpen(true);
      }).catch(() => {
        if (active) console.warn("Hesap ayarları açılamadı.");
      });
    }).then(async (stop) => {
      unlisten = stop;
      if (!active) {
        stop();
        return;
      }
      await invoke("quick_chat_set_enabled", { enabled: readQuickChatEnabled() });
    }).catch(() => {
      if (active) console.warn("Quick Chat kısayolu başlatılamadı.");
    });
    return () => {
      active = false;
      unlisten?.();
    };
  }, []);
  const toggleRightPanel = useCallback(() => {
    setRightPanelOpen((open) => {
      const next = !open;
      try {
        localStorage.setItem(RIGHT_PANEL_STORAGE_KEY, next ? "open" : "closed");
      } catch {
        // Keep the preference for this window when storage is unavailable.
      }
      return next;
    });
  }, []);
  const openRightPanel = useCallback(() => {
    setRightPanelOpen(true);
    try {
      localStorage.setItem(RIGHT_PANEL_STORAGE_KEY, "open");
    } catch {
      // Keep the panel open for this window when storage is unavailable.
    }
  }, []);
  const openCustomize = useCallback(() => {
    navigateTo({ page: "customize", tab: "store" });
  }, [navigateTo]);
  const onForkEdit = useCallback((parentSessionId: number, items: ChatForkSeed["items"], prompt: string,
    attachments: NonNullable<ChatForkSeed["attachments"]>, skillIds: string[]) => {
    dispatch({ type: "navigate", route: { page: "chat", sessionId: null,
      draftId: ++nextDraftId.current,
      fork: { parentSessionId, items, prompt, attachments, skillIds, autoSend: true } } });
  }, []);
  // Branch here: the same conversation up to and including this turn, nothing sent yet.
  const onForkBranch = useCallback((parentSessionId: number, items: ChatForkSeed["items"]) => {
    dispatch({ type: "navigate", route: { page: "chat", sessionId: null,
      draftId: ++nextDraftId.current,
      fork: { parentSessionId, items, prompt: "", autoSend: false } } });
  }, []);
  const onResultContinue = useCallback((parentSessionId: number, result: string) => {
    const limit = 12_000;
    const text = result.length > limit ? t("{result}\n… (sonuç kısaltıldı)", { result: result.slice(0, limit) }) : result;
    dispatch({ type: "navigate", route: { page: "chat", sessionId: null, draftId: ++nextDraftId.current,
      fork: { parentSessionId, items: [], prompt: t("Kabul edilen görev sonucu:\n{text}\n\n", { text }), autoSend: false, resultDraft: true } } });
  }, []);
  const onForkAutoSendStarted = useCallback((draftId: number) => {
    if (autoSentForkDrafts.current.has(draftId)) return false;
    autoSentForkDrafts.current.add(draftId);
    dispatch({ type: "consumeForkAutoSend", draftId });
    return true;
  }, []);

  const closeWorkspaceTab = (closed: ChatRoute) => {
    const key = chatWorkspaceKey(closed);
    // Closing a pending source would delete attachments before the child ACK.
    if (transferStates[key] || workspace.pendingDetach[key]) return;
    const next = workspaceLayoutReducer(workspace, { type: "close", key });
    dispatchWorkspace({ type: "close", key });
    clearWorkspaceDraft(key);
    releaseAttachmentsScope(key, closed.sessionId === null ? undefined : chatTranscriptAttachmentIds.current.get(closed.sessionId));
    if (route.page === "chat" && chatWorkspaceKey(route) === key) {
      const selected = selectedWorkspaceRoute(next);
      if (selected) void navigateTo(selected); else void navigateToNewChat();
    }
  };
  const splitWorkspaceTab = (tab: ChatRoute) => {
    const owner = workspace.groups.find((group) => group.tabs.some((item) => chatWorkspaceKey(item) === chatWorkspaceKey(tab)));
    if (!owner || workspace.groups.length >= 2) return;
    if (owner.tabs.length < 2) dispatchWorkspace({ type: "open", groupId: owner.id, route: newChatRoute(++nextDraftId.current) });
    dispatchWorkspace({ type: "split", key: chatWorkspaceKey(tab), newGroupId: `pane-${crypto.randomUUID()}` });
    void navigateTo(tab);
  };
  const moveWorkspaceTab = (key: string, groupId: string, index: number) => {
    const tab = workspaceTabs.find((item) => chatWorkspaceKey(item) === key);
    if (!tab) return;
    dispatchWorkspace({ type: "move", key, groupId, index });
    void navigateTo(tab);
  };
  const clearTransferState = (key: string) => setTransferStates((states) => { const next = { ...states }; delete next[key]; return next; });
  const freezeForDetach = async (key: string) => {
    if (transferSeeds.current.has(key)) return;
    const local = workspaceRef.current.groups.flatMap((group) => group.tabs).find((tab) => chatWorkspaceKey(tab) === key);
    if (!local) return;
    const transferId = crypto.randomUUID();
    dispatchWorkspace({ type: "prepareDetach", key, transferId });
    setTransferStates((states) => ({ ...states, [key]: "frozen" }));
    try {
      const seed = readChatWindowSnapshot(key);
      transferSeeds.current.set(key, { transferId, seed });
      await prepareChatWindowDetach(seed, transferId);
    } catch (error) {
      const rolledBack = await rollbackChatWindowDetach(key).catch(() => false);
      if (rolledBack) {
        transferSeeds.current.delete(key);
        dispatchWorkspace({ type: "rollbackDetach", key, transferId });
        clearTransferState(key);
      } else void focusChatWindowScope(key).catch(() => {});
      setChatNotice(error instanceof Error ? error.message : t("Sohbet ayrı pencereye taşınamadı."));
    }
  };
  const requestWorkspaceDetach = async (tab: ChatRoute) => {
    if (!("__TAURI_INTERNALS__" in window)) { setChatNotice(t("Ayrı pencere masaüstü uygulamasında kullanılabilir.")); return; }
    if (tab.fork && tab.sessionId === null) { setChatNotice(t("Dallanmış taslağı ilk mesajı kaydedildikten sonra ayrı pencereye taşıyabilirsin.")); return; }
    const key = chatWorkspaceKey(tab);
    if (transferStates[key] || workspace.pendingDetach[key]) return;
    setTransferStates((states) => ({ ...states, [key]: "queued" }));
    try {
      const transition = await requestChatWindowDetach(key);
      if (transition.kind === "freezeSnapshot") await freezeForDetach(key);
      else if (transition.kind !== "queued") clearTransferState(key);
    } catch (error) {
      clearTransferState(key);
      setChatNotice(error instanceof Error ? error.message : t("Sohbet ayrı pencereye taşınamadı."));
    }
  };
  const restoreReturnedWorkspaceSeed = async (key: string, epoch: number) => {
    try {
      const value = await claimReturnedChatWindowSeed(key, epoch);
      if (!value) return;
      const seed = restoreComposerTransferSeed(value);
      await acknowledgeReturnedChatWindowSeed(key, epoch);
      setPendingReturnedScopes((states) => { const next = { ...states }; delete next[key]; return next; });
      const external = workspaceRef.current.externalTabs[key];
      if (external) dispatchWorkspace({ type: "reattach", key, windowId: external.windowId });
      else dispatchWorkspace({ type: "open", route: seed.route });
      void approveEditorLeaveRef.current(seed.route, () => dispatch({ type: "navigate", route: seed.route }));
    } catch {
      setPendingReturnedScopes((states) => ({ ...states, [key]: epoch }));
      setChatNotice(t("Sohbet taslağı korunuyor. Açık taslaktaki ekleri düzenledikten sonra geri almayı tekrar deneyebilirsin."));
    }
  };
  nativeTransition.current = (event) => {
    if (event.kind === "promoted" && event.from?.startsWith("draft:") && event.to?.startsWith("session:")) {
      // The main sender publishes its managed row after the native IPC resolves.
      // Its onSessionCreated callback owns local promotion; only children need
      // this broadcast to update the main window's external-tab bookkeeping.
      if (event.child === "main") return;
      const draftId = Number(event.from.slice(6)), sessionId = Number(event.to.slice(8));
      if (Number.isSafeInteger(draftId) && Number.isSafeInteger(sessionId) && sessionId > 0) {
        workspaceFrameKeys.current.set(event.to!, workspaceFrameKeys.current.get(event.from!) ?? event.from!);
        dispatchWorkspace({ type: "promoteDraft", draftId, sessionId });
        dispatch({ type: "promoteDraft", draftId, sessionId });
        setTransferStates((states) => {
          if (!states[event.from!]) return states;
          const next = { ...states, [event.to!]: states[event.from!] }; delete next[event.from!]; return next;
        });
      }
      return;
    }
    const key = event.scopeKey;
    if (!key) return;
    if (event.kind === "freezeSnapshot") { void freezeForDetach(key); return; }
    if (event.kind === "rolledBack") {
      const pending = transferSeeds.current.get(key);
      if (pending) dispatchWorkspace({ type: "rollbackDetach", key, transferId: pending.transferId });
      transferSeeds.current.delete(key); clearTransferState(key); return;
    }
    if (event.kind === "committed" && event.child && event.transferId) {
      const pending = transferSeeds.current.get(key);
      if (!pending || pending.transferId !== event.transferId) return;
      let recovered: ChatRoute | undefined;
      try { completeComposerTransferSeed(pending.seed); }
      catch {
        let latest: ComposerTransferSeed | undefined;
        try { latest = readChatWindowSnapshot(key); } catch { /* Source state remains retained for recovery. */ }
        // Native ownership is already the child's. Never delete its uploaded
        // objects or roll ownership back, even if source completion is stale.
        relinquishComposerTransferAttachments(pending.seed);
        if (latest) {
          const carried = new Set(pending.seed.attachments.map((item) => item.id));
          const extra = latest.attachments.filter((item) => !carried.has(item.id));
          if (extra.length || JSON.stringify(latest.composer) !== JSON.stringify(pending.seed.composer)) {
            recovered = newChatRoute(++nextDraftId.current);
            const recoveryKey = chatWorkspaceKey(recovered);
            restoreComposerTransferSeed({ ...latest, scopeKey: recoveryKey, route: recovered, scopeRevision: 0, attachments: extra });
            relinquishComposerTransferAttachments(latest);
            clearWorkspaceDraft(key);
            dispatchWorkspace({ type: "open", route: recovered });
          }
        }
        setChatNotice(t("Sohbet yeni pencerede açıldı; aktarım sırasında kalan taslak ayrıca korunuyor."));
      }
      const action = { type: "commitDetach" as const, key, transferId: pending.transferId, windowId: event.child };
      const next = workspaceLayoutReducer(workspaceRef.current, action);
      dispatchWorkspace(action); transferSeeds.current.delete(key); clearTransferState(key);
      if (recovered) void navigateTo(recovered);
      else if (routeRef.current.page === "chat" && chatWorkspaceKey(routeRef.current) === key) {
        const selected = selectedWorkspaceRoute(next);
        if (selected) void navigateTo(selected); else void navigateToNewChat();
      }
      return;
    }
    if (event.kind === "returnedToMain" && event.epoch !== undefined) void restoreReturnedWorkspaceSeed(key, event.epoch);
  };
  const workspaceTabBar = <div className="workspace-tab-groups" style={{ gridTemplateColumns: `repeat(${workspace.groups.length}, minmax(0, 1fr))` }}>
    {workspace.groups.map((group) => <WorkspaceTabs key={group.id} groupId={group.id} tabs={group.tabs}
      active={group.selectedKey} focused={group.id === workspace.activeGroupId}
      sessions={sessions} streaming={streamingSessionIds}
      onSelect={(selected) => { dispatchWorkspace({ type: "activate", groupId: group.id, key: chatWorkspaceKey(selected) }); void navigateTo(selected); }}
      onNew={() => { dispatchWorkspace({ type: "activate", groupId: group.id }); void navigateToNewChat(); }}
      onDragStateChange={setWorkspaceDragging} onDetach={(tab) => { void requestWorkspaceDetach(tab); }}
      onJoin={workspace.groups.length > 1 ? () => {
        const other = workspace.groups.find((item) => item.id !== group.id)!;
        group.tabs.forEach((tab, index) => dispatchWorkspace({ type: "move", key: chatWorkspaceKey(tab), groupId: other.id, index: other.tabs.length + index }));
        if (route.page === "chat") dispatchWorkspace({ type: "activate", groupId: other.id, key: chatWorkspaceKey(route) });
      } : undefined}
      onClose={closeWorkspaceTab} onSplit={workspace.groups.length < 2 ? splitWorkspaceTab : undefined}
      onMove={(key, index) => moveWorkspaceTab(key, group.id, index)}
      onReorder={(key, index) => dispatchWorkspace({ type: "reorder", groupId: group.id, key, index })}
    />)}
  </div>;


  return (
    <div className="dark flex h-screen min-h-0 min-w-[900px] flex-col text-foreground">
      <div className="flex min-h-0 flex-1">
      <AnimatePresence initial={false}>
      {sidebarOpen && (
        <motion.div key="app-sidebar" className="h-full shrink-0 overflow-hidden"
          initial={reducedMotion ? false : { width: 0, opacity: 0 }} animate={{ width: 304, opacity: 1 }}
          exit={{ width: 0, opacity: 0 }} transition={{ duration: reducedMotion ? 0 : .17, ease: "easeInOut" }}>
        <AppSidebar
          agents={sidebarAgents}
          serverNames={serverNames}
          unreachable={unreachable}
          activeThreadId={route.page === "chat" ? route.sessionId : null}
          activeGroupId={route.page === "group-chat" ? route.groupId : null}
          activeProjectId={activeProjectId}
          activePage={route.page}
          botsActive={route.page === "customize" && route.tab === "agents"}
          canGoBack={history.index > 0}
          canGoForward={history.index < history.routes.length - 1}
          onBack={() => navigateHistory("back")}
          onArchiveThread={archiveThread}
          onDeleteThread={deleteThread}
          onDeleteGroup={deleteGroup}
          onChatProjectChange={updateChatSessionProject}
          onForward={() => navigateHistory("forward")}
          onNewGroup={() => navigateTo({ page: "group-new" })}
          onRunProject={(project) => { runner.requestRun(project); }}
          onConfigureProjectRun={(project) => { runner.requestConfigure(project); }}
          onNewProject={() => setCreateProjectOpen(true)}
          onNavigate={handleNavigate}
          onOpenSearch={() => setSearchOpen(true)}
          onOpenSettings={openSettings}
          onToggle={() => setSidebarOpen(false)}
          reload={reload}
          repos={sidebarRepos}
          chatProjects={chatProjects}
          sessions={sessions}
          rooms={rooms}
          viewerKey={viewer?.id ?? "local"}
          status={status}
          streamingSessionIds={streamingSessionIds}
        />
        </motion.div>
      )}
      </AnimatePresence>
      <div className="relative flex min-h-0 min-w-0 flex-1 flex-col bg-[var(--chat-page)]">
        <WorkspaceColumns projectRunRequest={runner.projectRunRequest} onProjectRunStateChange={runner.onProjectRunStateChange} browserActive={route.page === "chat"} cwd={terminalCwd} viewerKey={viewer?.id ?? "local"} open={terminalOpen} onOpenChange={setTerminalOpen}
          titleBarHeight={APP_TITLEBAR_HEIGHT_PX}
          titleBar={<>
          {!sidebarOpen && <RestoreSidebarButton onClick={() => setSidebarOpen(true)} />}
          <div data-tauri-drag-region="" className="workspace-titlebar" style={{ "--workspace-leading-inset": sidebarOpen ? "7px" : `calc(${APP_TITLEBAR_CONTROL_INSET} + 34px)` } as CSSProperties}>
            {workspaceTabBar}
          </div>
          </>}
          titleBarControls={<>
          <button type="button" aria-pressed={terminalOpen} aria-label={terminalOpen ? t("Terminali gizle") : t("Terminali göster")}
            title={terminalBinding ? t("Terminal ({bindingLabel})", { bindingLabel: bindingLabel(terminalBinding) }) : t("Terminal")} onClick={toggleTerminal}
            style={{ WebkitAppRegion: "no-drag" } as CSSProperties}
            className={`flex size-7 items-center justify-center rounded-sm hover:bg-accent hover:text-foreground ${terminalOpen ? "bg-accent text-foreground" : "text-muted-foreground"}`}>
            <Terminal aria-hidden="true" size={14} strokeWidth={1.5} />
          </button>
          {route.page === "chat" && <button type="button" aria-pressed={rightPanelOpen}
            aria-label={rightPanelOpen ? t("Sağ paneli gizle") : t("Sağ paneli göster")} onClick={toggleRightPanel}
            style={{ WebkitAppRegion: "no-drag" } as CSSProperties}
            className="flex size-7 items-center justify-center rounded-sm text-muted-foreground hover:bg-accent hover:text-foreground">
            <PanelRight aria-hidden="true" size={16} strokeWidth={1.5} />
          </button>}
          </>}>

        <UsageLimitResumeNotice sessions={sessions} onOpen={(sessionId) => { void navigateTo({ page: "chat", sessionId }); }} />
        {(chatNotice || Object.keys(pendingReturnedScopes).length > 0) &&<div className="mx-6 mt-1 mb-2 flex shrink-0 items-center rounded-md border border-[var(--customize-border)] bg-[var(--surface-raised)] px-3 py-2 text-[12px] text-muted-foreground" role="status">
          {chatNotice ?? t("Ayrı pencereden dönen bir sohbet taslağı geri alınmayı bekliyor.")}
          {Object.entries(pendingReturnedScopes).map(([key, epoch]) => <button key={key} type="button" className="ml-3 underline underline-offset-2"
            onClick={() => { void restoreReturnedWorkspaceSeed(key, epoch); }}>{t("Geri almayı tekrar dene")}</button>)}
        </div>}
        {route.page === "chat" ? (
          <div className="workspace-chat-grid" style={{ gridTemplateColumns: `repeat(${workspace.groups.length}, minmax(0, 1fr))` }}>
            {workspace.groups.map((group, column) => {
              const paneRoute = selectedWorkspaceRoute(workspace, group.id);
              if (!paneRoute) return null;
              const focused = chatWorkspaceKey(paneRoute) === chatWorkspaceKey(route);
              const paneSubmission = quickChatSubmissionForDraft(quickChatSubmission, paneRoute.draftId);
              return <section key={workspaceFrameKeys.current.get(chatWorkspaceKey(paneRoute)) ?? chatWorkspaceKey(paneRoute)} className="workspace-chat-frame" data-pane-focused={focused}
                style={{ gridColumn: column + 1 }} aria-label={t("Sohbet paneli {column}", { column: column + 1 })}
                onDragOver={(event) => { if (isWorkspaceTabDrag(event.dataTransfer)) { event.preventDefault(); event.dataTransfer.dropEffect = "move"; } }}
                onDrop={(event) => {
                  const payload = readWorkspaceTabDrag(event.dataTransfer); if (!payload) return;
                  event.preventDefault(); setWorkspaceDragging(false);
                  const bounds = event.currentTarget.getBoundingClientRect();
                  const tab = workspaceTabs.find((item) => chatWorkspaceKey(item) === payload.key);
                  if (workspace.groups.length === 1 && event.clientX > bounds.right - bounds.width / 4 && tab) splitWorkspaceTab(tab);
                  else moveWorkspaceTab(payload.key, group.id, group.tabs.length);
                }}
                onPointerDownCapture={() => { if (!focused) void navigateTo(paneRoute); }}
                onFocusCapture={() => { if (!focused) void navigateTo(paneRoute); }}>
                {workspaceDragging && workspace.groups.length === 1 && <div className="workspace-split-hint" aria-hidden="true" />}
                {transferStates[chatWorkspaceKey(paneRoute)] && <div className="workspace-transfer-notice" role="status">
                  {transferStates[chatWorkspaceKey(paneRoute)] === "queued" ? t("Tur tamamlanınca ayrı pencereye taşınacak.") : t("Sohbet ayrı pencereye taşınıyor…")}
                  <button type="button" onClick={() => { const key = chatWorkspaceKey(paneRoute); void rollbackChatWindowDetach(key).then((rolledBack) => {
                    if (!rolledBack) { void focusChatWindowScope(key); return; }
                    const pending = transferSeeds.current.get(key);
                    if (pending) dispatchWorkspace({ type: "rollbackDetach", key, transferId: pending.transferId });
                    transferSeeds.current.delete(key); clearTransferState(key);
                  }).catch(() => setChatNotice(t("Pencere devri doğrulanamadı; kaynak taslak korunuyor."))); }}>{t("İptal")}</button>
                </div>}
                <WorkspacePane focused={focused}>
          <ChatScreen sessionId={paneRoute.sessionId} draftId={paneRoute.draftId ?? 0}
              transferFrozen={transferStates[chatWorkspaceKey(paneRoute)] === "frozen" || transferStates[chatWorkspaceKey(paneRoute)] === "failed"}
              paneFocused={focused} onWorkdirChange={focused ? onTerminalWorkdirChange : undefined}
              chatProjectId={paneSubmission?.chatProjectId
                ?? chatProjectIdForDraft(chatProjectDrafts[paneRoute.draftId ?? 0] ?? null, paneRoute.draftId)} fork={paneRoute.fork}
              initialProjectId={paneSubmission?.projectId !== undefined
                ? paneSubmission.projectId : projectIdForDraft(chatProjectDrafts[paneRoute.draftId ?? 0] ?? null, paneRoute.draftId)}
              quickChatSubmission={paneSubmission}
              chatProjects={chatProjects} onChatProjectChange={(sessionId, draftId, id) => {
                if (sessionId !== null) { void updateChatSessionProject(sessionId, id); return; }
                dispatchChatProjectDraft({ type: "projectChanged", draftId, chatProjectId: id });
              }} onNewChat={navigateToNewChat}
              onQuickChatSubmissionConsumed={(submissionId) => {
                if (quickChatDraftCounter.current !== submissionId) return;
                dispatchChatProjectDraft({ type: "submissionConsumed", draftId: submissionId });
                setQuickChatSubmission((current) => current?.id === submissionId ? null : current);
              }}
              sessions={sessions} projects={projects} onSessionCreated={onSessionCreated}
              onTranscriptAttachmentIdsChanged={updateChatTranscriptAttachmentIds}
              onSessionsChanged={reload} onForkEdit={onForkEdit} onForkBranch={onForkBranch} onResultContinue={onResultContinue}
              onOpenReview={navigateTo}
              onForkAutoSendStarted={onForkAutoSendStarted} openSettings={openSettings}
              rightPanelOpen={rightPanelOpen} onOpenRightPanel={openRightPanel}
              onOpenCustomize={openCustomize} onOpenProjectSource={openProjectSource} />
                </WorkspacePane>
              </section>;
            })}
          </div>
        ) : route.page === "group-chat" ? (
          <GroupChatScreen key={route.groupId} groupId={route.groupId} initialNotice={groupNoticeForRoute(groupNotice, route)?.message ?? null}
            initialDraft={groupMessageRecovery?.groupId === route.groupId ? groupMessageRecovery.draft : null}
            initialDraftDispatchTo={groupMessageRecovery?.groupId === route.groupId ? groupMessageRecovery.dispatchTo : null}
            initialDraftError={groupMessageRecovery?.groupId === route.groupId ? groupMessageRecovery.error : null}
            onDraftSent={onGroupMessageDraftSent} onDeleteGroup={deleteGroup}
            onRoomsChanged={() => { void reload(); }} projects={projects} homeDir={homeDir} userName={userName} />
        ) : route.page === "group-new" ? (
          <GroupNewScreen onCreated={onGroupCreated} projects={projects} />
        ) : route.page === "project" ? (
          <ChatProjectPage key={route.projectId} onOpenSession={(sessionId) => handleNavigate({ page: "chat", sessionId })}
            agents={sidebarAgents} streamingSessionIds={streamingSessionIds}
            onShowAllSessions={() => handleNavigate({ page: "project-chats", projectId: route.projectId })}
            onProjectChanged={() => { void reload(); void reloadChatProjects(); }} onProjectDeleted={onProjectDeleted}
            onProjectMissing={removeMissingChatProject} projectId={route.projectId} repositories={projects}
            chatProjects={chatProjects} homeDir={homeDir}
            openSourceId={projectSourceRequest?.projectId === route.projectId ? projectSourceRequest.sourceId : null}
            onOpenSourceHandled={() => setProjectSourceRequest(null)}>
            {(project) => <ChatScreen key={`project-composer:${route.projectId}`} sessionId={null} draftId={-route.projectId}
              onWorkdirChange={onTerminalWorkdirChange}
              chatProjectId={route.projectId} initialProjectId={project.repo?.id} projectComposerOnly
              composerPlaceholder={t("{projectName} içinde yeni sohbet", { projectName: project.name })}
              onNewChat={navigateToNewChat}
              onProjectChatStart={(submission, draftId) => acceptQuickChatSubmission(submission, draftId, false)}
              sessions={sessions} projects={withLinkedFolder(projects, project.repo)} onSessionCreated={onSessionCreated}
              onTranscriptAttachmentIdsChanged={updateChatTranscriptAttachmentIds}
              onSessionsChanged={reload} onForkEdit={onForkEdit} onForkBranch={onForkBranch} onResultContinue={onResultContinue}
              onForkAutoSendStarted={onForkAutoSendStarted} openSettings={openSettings}
              rightPanelOpen={rightPanelOpen} onOpenRightPanel={openRightPanel}
              onOpenCustomize={openCustomize} />}
          </ChatProjectPage>
        ) : route.page === "project-chats" ? (
          <ProjectChatsPage key={route.projectId} activeThreadId={null} agents={sidebarAgents}
            onOpenProject={(projectId) => handleNavigate({ page: "project", projectId })}
            onOpenSession={(sessionId) => handleNavigate({ page: "chat", sessionId })}
            onProjectMissing={removeMissingChatProject} project={chatProjects.find((item) => item.id === route.projectId) ?? null}
            projectId={route.projectId} sessions={sessions} streamingSessionIds={streamingSessionIds} />
        ) : route.page === "add-repo" ? (
          <AddRepoPage homeDir={homeDir} onCancel={() => navigateHistory("back")} onCreated={(project) => {
            // Navigate only after the repo list includes the new repo, so the
            // project composer has its workdir before the first message.
            void Promise.allSettled([reload(), reloadChatProjects()]).then(() => {
              handleNavigate({ page: "project", projectId: project.id });
            });
          }} />
        ) : route.page === "customize" ? (
          <CustomizePage
            key={route.tab === "agents" ? "bots" : "customize"}
            sidebarCollapsed={!sidebarOpen && fullPageAgentEditor}
            editor={route.editor}
            onAgentRoute={(editor) => {
              const kept = routeKeepingDraft(route, editor);
              if (kept) dispatch({ type: "replace", route: kept });
              navigateTo({ page: "customize", tab: "agents", editor });
            }}
            onAgentLeave={(leave) => dispatch(agentLeaveAction(route.editor, leave, history.routes[history.index - 1]))}
            onTalk={(agentId, text, env) => { void openBotChat(agentId, text, env); }}
            onAgentDirtyChange={setAgentEditorDirty}
            onTabChange={(tab) => { if (route.tab !== tab || route.editor) navigateTo({ page: "customize", tab }); }}
            tab={route.tab}
          />
        ) : route.page === "review" ? (
          <ReviewPage route={route} onNavigate={navigateTo} />
        ) : route.page === "notes" ? (
          <NotesPage onDirtyChange={setNoteDirty} onNavigate={(next, approved) => navigateTo(next, { current: approved === true })} route={route} />
        ) : route.page === "automations" ? (
          <AutomationsPage
            sidebarCollapsed={!sidebarOpen && fullPageAutomationEditor}
            onCreated={(id) => dispatch({ type: "replace", route: { page: "automations", automationId: id } })}
            onDirtyChange={setAutomationEditorDirty}
            onOpenResult={(env, id) => { void reloadSessions(); void navigateTo({ page: "chat", sessionId: encodeSessionId(env, id) }); }}
            onOpenTask={(env, taskId) => navigateTo({ page: "review", env, taskId })}
            onNavigate={navigateTo}
            openAccountSettings={() => openSettings("accounts")}
            projects={projects}
            route={route}
          />
        ) : (
          <EmptyPage />
        )}
        </WorkspaceColumns>
      </div>
      </div>
      <SearchDialog
        onOpenChange={setSearchOpen}
        onSelectAction={onSelectSearchAction}
        onSelectSession={(sessionId) => navigateFromSearch({ page: "chat", sessionId })}
        open={searchOpen}
        sessions={sessions}
        claudeImport={claudeImportOffered}
      />
      {claudeImportOpen && claudeImportOffered && <ClaudeImportDialog homeDir={homeDir} projects={projects} onClose={() => setClaudeImportOpen(false)}
        onOpenChat={(sessionId) => { void reloadSessions(); void navigateTo({ page: "chat", sessionId: encodeSessionId(LOCAL_ENV, sessionId) }); }} />}
      <AttentionDialog activeSessionId={route.page === "chat" ? route.sessionId : null}
        onNavigate={(nextRoute) => {
          const result = handleNavigate(nextRoute);
          if (typeof result === "boolean") { if (result) setAttentionOpen(false); return; }
          void result.then((accepted) => { if (accepted) setAttentionOpen(false); });
        }}
        onOpenChange={setAttentionOpen} open={attentionOpen} sessions={sessions} streamingSessionIds={streamingSessionIds} />
      <OnboardingTour notes={notesOffered} onOpen={(next) => { setSettingsOpen(false); void navigateTo(next); }} />
        <ShortcutHelpDialog onEdit={() => { setShortcutHelpOpen(false); openSettings("shortcuts"); }}
        onOpenChange={setShortcutHelpOpen} open={shortcutHelpOpen} />
      <CreateChatProjectDialog open={createProjectOpen} onOpenChange={setCreateProjectOpen} onCreated={(project) => {
        void reloadChatProjects();
        handleNavigate({ page: "project", projectId: project.id });
      }} />
      {runner.dialog}
      <SettingsDialog
        onOpenChange={setSettingsOpen}
        onSectionChange={setSettingsSection}
        open={settingsOpen}
        section={settingsSection}
      />
    </div>
  );
}

export default App;
