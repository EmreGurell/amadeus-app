import { useFocusEffect } from 'expo-router';
import { useCallback, useEffect, useRef, useSyncExternalStore } from 'react';
import { toWire, type TranscriptItem } from '@amadeus/chat-core';
import { activityForChat, chatActivity } from '../../application/chat-activity.ts';
import { createChatPersister } from '../../application/chat-persister.ts';
import { closePlanModeAfterApproval, movePlanModeToSession, planModeForTurn } from '../../application/chat-plan-mode.ts';
import { requestForRecord, withChatProject, type StoredAgentCheck } from '../../application/chat-request.ts';
import { persistTargetFor, requestForTarget, type ChatTarget } from '../../application/chat-target.ts';
import { notificationFor, notificationHref } from '../../application/notification-policy.ts';
import { conversationIdFor } from '../../application/recover-server-resume.ts';
import { createChatSession } from '../../application/chat-session.ts';
import { createLiveChats, type LiveChat } from '../../application/live-chats.ts';
import { reloadWatched, watchTurn } from '../../application/watch-turn.ts';
import { recoverOpenTurn } from '../../application/recover-open-turn.ts';
import { appChatIdFor } from '../../domain/places.ts';
import type { ApprovalMode, ChatSessionRecord, MobileConnectionConfig } from '../../domain/entities.ts';
import { AppState } from 'react-native';
import { container, openTurns, serverResumeCapability, unread } from '../container.ts';
import { useAppActive, useScreenFocused } from './use-server-resume-card.ts';
import { isExitPlanMode } from '../plan-approval-model.ts';
import { notifyInBackground } from '../notifications.ts';

// One live conversation: a ChatSession (streaming, queue, stop) wired to a
// persister (create row + append). Built once from its initial props, so mount
// it only after the stored chat / default agent are known; a different chat
// is a different mount. A chat still at work is the exception: its session outlives the screen (liveChats), and the
// next screen that shows the chat goes on with it.
interface Host { config: MobileConnectionConfig; approvalMode: () => ApprovalMode; planScope: string }
// How soon a turn that begins elsewhere is noticed.
const LOOK_MS = 4_000;
export const liveChats = createLiveChats<Host>();

export function useChatConversation({ config, record, workdir, history, target, chatProject, planScope, brand, agentChat = false, agentCheck, approvalMode }: {
  // The mode on screen now; read when a turn starts and when the chat is first stored.
  approvalMode: () => ApprovalMode;
  // A stored agent chat's effort is checked against its agent as it is now (useStoredAgentCheck); absent: the stored brand decides.
  agentCheck?: StoredAgentCheck;
  // Where this chat's plan-mode choice lives (`session:<id>` or a draft's scope) and the brand that decides if it applies.
  planScope: string;
  brand: string;
  // Whether the chat is an agent's: a native brand offers plan mode only then (H3.6g).
  agentChat?: boolean;
  config: MobileConnectionConfig;
  record: ChatSessionRecord | null;
  workdir: string | null;
  history: TranscriptItem[];
  // A new chat's agent or brand choice (null for a stored chat, which resumes its own).
  target: ChatTarget | null;
  // A new chat started from a project: its turns and its stored row carry the project, and its repository folder.
  chatProject?: { id: number; repoPath: string | null };
}) {
  const ref = useRef<LiveChat<Host> | null>(null);
  ref.current ??= (record && liveChats.find(appChatIdFor(config, record.id))) || null;
  if (!ref.current) {
    const host = { config, approvalMode, planScope };
    let planMoved = false;
    const getConfig = () => live.host.config;
    const persister = createChatPersister(
      { library: container.chatLibrary, messages: container.chatMessages, getConfig },
      {
        approvalMode: () => live.host.approvalMode(), sessionId: record?.id ?? null, savedCount: toWire(history).length,
        target: record ? { agentId: record.agentId, brand: record.brand } : target ? { ...persistTargetFor(target), ...(chatProject ? { chatProjectId: chatProject.id } : {}) } : { agentId: null, brand: '' },
      },
    );
    // The chat's id in this app: one on the computer may have the same number as one on the server.
    const appId = () => (persister.sessionId === null ? null : appChatIdFor(getConfig(), persister.sessionId));
    const session = createChatSession({
      transport: container.chatTransport, getConfig,
      // The gateway journals the turn under the chat's stored number (desktop journalConversationId), once it has one.
      conversationId: () => (persister.sessionId !== null ? conversationIdFor(persister.sessionId) : undefined),
      // A server that owns automatic resume is told, with every turn, that a limit on it may be resumed there. The
      // phone has no setting for it: on, like the desktop's default; each limit's card can turn its own off.
      autoResume: () => (serverResumeCapability.owns(getConfig()) ? true : undefined),
      planMode: () => planModeForTurn(live.host.planScope, brand, agentChat),
      approvalMode: () => live.host.approvalMode(),
      onDecisionSent: ({ tool, decision }) => {
        if (isExitPlanMode(tool) && decision === 'once') closePlanModeAfterApproval(live.host.planScope, appId());
      },
      request: record ? requestForRecord(record, workdir, agentCheck) : target ? chatProject ? withChatProject(requestForTarget(target), chatProject) : requestForTarget(target) : undefined,
      initialItems: history, cliSessionId: record?.cliSessionId,
      onStateChange: (state) => {
        const id = appId();
        if (id !== null && state.streaming) liveChats.keep(id, live);
        chatActivity.set(id, activityForChat(state));
      },
      persist: async (settled) => {
        live.saving += 1;
        try { await persister.save(settled); }
        finally {
          live.saving -= 1;
          live.savedAt = Date.now();
          const saved = appId();
          if (saved !== null) {
            // Once: later the chat may be open under its own id, with a choice of its own.
            if (!record && !planMoved) { planMoved = true; movePlanModeToSession(planScope, saved); }
            // What a screen just showed was read here, unless the phone is in a pocket.
            if (live.watching > 0 && AppState.currentState !== 'background') unread.markSeen(saved);
            if (settled.openTurn) { void openTurns.put(saved, settled.openTurn); liveChats.keep(saved, live); }
            // A new chat acquires its stored id with its first save; a turn may be streaming by then.
            chatActivity.set(saved, activityForChat(live.session.getState()));
          }
        }
        // Everything up to here is stored; a turn that began meanwhile has its own mark (its save comes after this one).
        const saved = appId();
        if (saved !== null && !settled.openTurn) void openTurns.remove(saved);
      },
      // Desktop use-chat-session.ts:~580: the first accepted event of a turn counts as project activity (fire and forget).
      onTurnAccepted: () => {
        const projectId = record ? record.chatProjectId : chatProject?.id ?? null;
        const current = getConfig();
        if (projectId === null || !current) return;
        container.chatProjects.recordActivity(current, projectId).catch(() => {});
      },
      onEvent: (event) => {
        const notification = notificationFor(event);
        if (!notification) return;
        // A chat opens on a tap once it is stored; before that the tap just brings the app back.
        const id = appId();
        void notifyInBackground(notification, id !== null ? notificationHref(id) : undefined).catch(() => {});
      },
      onWatchedEnd: (turnId) => {
        const current = getConfig();
        if (current && persister.sessionId !== null) void reloadWatched({ config: current, sessionId: persister.sessionId, messages: container.chatMessages, session: live.session, persister }, turnId);
      },
      discardAttachments: (files) => {
        const current = getConfig();
        if (current) container.attachments.discard(current, files.map((file) => file.id)).catch(() => {});
      },
    });
    const live: LiveChat<Host> = { session, persister, host, watching: 0, saving: 0, savedAt: 0 };
    ref.current = live;
  }
  const live = ref.current;
  const { session, persister } = live;
  const state = useSyncExternalStore(session.subscribe, session.getState);
  // The screen in front is the one the conversation asks. Leaving it stops nothing: the chat's own turn goes on, its
  // answer is stored when it ends; a server's turn the chat was only watching is let go (ChatSession.detachWatched).
  // The stack keeps a screen mounted behind the next one, so focus counts. Only the composer's Durdur calls stop().
  const mine = useRef<Host>({ config, approvalMode, planScope });
  mine.current = { config, approvalMode, planScope };
  useFocusEffect(useCallback(() => {
    live.host = { get config() { return mine.current.config; }, approvalMode: () => mine.current.approvalMode(), planScope };
    live.watching += 1;
    return () => { live.watching -= 1; session.detachWatched(); };
  }, [live, session, planScope]));
  // While the chat is in front: a turn this phone started before the app was closed is followed again from its
  // beginning; one started elsewhere (the computer) is shown as it runs.
  const active = useAppActive();
  const focused = useScreenFocused();
  const looking = useRef(false);
  const here = useRef(false);
  const sessionId = persister.sessionId;
  useEffect(() => {
    if (sessionId === null || !active || !focused) return undefined;
    const look = () => {
      if (looking.current || session.getState().streaming) return;
      looking.current = true;
      const chat = { config, sessionId, messages: container.chatMessages, turns: container.serverResumes, session, persister };
      void (async () => {
        const id = appChatIdFor(config, sessionId);
        const turnId = await openTurns.get(id);
        if (!turnId) { await watchTurn(chat); return; }
        const outcome = await recoverOpenTurn({ ...chat, turnId });
        if (outcome === 'over') await openTurns.remove(id, turnId);
      })().catch(() => {}).finally(() => {
        looking.current = false;
        // The chat was left while the turn was being opened.
        if (!here.current) session.detachWatched();
      });
    };
    here.current = true;
    look();
    const timer = setInterval(look, LOOK_MS);
    return () => { here.current = false; clearInterval(timer); };
  }, [active, focused, sessionId]);
  return { session, state, persister };
}
