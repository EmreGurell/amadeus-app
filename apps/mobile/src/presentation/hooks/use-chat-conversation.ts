import { useFocusEffect } from 'expo-router';
import { useCallback, useRef, useSyncExternalStore } from 'react';
import { toWire, type TranscriptItem } from '@amadeus/chat-core';
import { activityForChat, chatActivity } from '../../application/chat-activity.ts';
import { createChatPersister, type ChatPersister } from '../../application/chat-persister.ts';
import { closePlanModeAfterApproval, movePlanModeToSession, planModeForTurn } from '../../application/chat-plan-mode.ts';
import { requestForRecord, withChatProject, type StoredAgentCheck } from '../../application/chat-request.ts';
import { persistTargetFor, requestForTarget, type ChatTarget } from '../../application/chat-target.ts';
import { notificationFor, notificationHref } from '../../application/notification-policy.ts';
import { conversationIdFor } from '../../application/recover-server-resume.ts';
import { createChatSession, type ChatSession } from '../../application/chat-session.ts';
import { appChatIdFor } from '../../domain/places.ts';
import type { ChatSessionRecord, MobileConnectionConfig } from '../../domain/entities.ts';
import { container, serverResumeCapability } from '../container.ts';
import { isExitPlanMode } from '../plan-approval-model.ts';
import { notifyInBackground } from '../notifications.ts';

// One live conversation: a ChatSession (streaming, queue, stop) wired to a
// persister (create row + append). Built once from its initial props, so mount
// it only after the stored chat / default agent are known; a different chat
// is a different mount.
export function useChatConversation({ config, record, workdir, history, target, chatProject, planScope, brand, agentChat = false, agentCheck }: {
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
  const configRef = useRef(config);
  configRef.current = config;
  const ref = useRef<ChatSession | null>(null);
  const persisterRef = useRef<ChatPersister | null>(null);
  if (!ref.current) {
    const getConfig = () => configRef.current;
    const persister = createChatPersister(
      { library: container.chatLibrary, messages: container.chatMessages, getConfig },
      {
        sessionId: record?.id ?? null, savedCount: toWire(history).length,
        target: record ? { agentId: record.agentId, brand: record.brand } : target ? { ...persistTargetFor(target), ...(chatProject ? { chatProjectId: chatProject.id } : {}) } : { agentId: null, brand: '' },
      },
    );
    persisterRef.current = persister;
    // The chat's id in this app: one on the computer may have the same number as one on the server.
    const appId = () => (persister.sessionId === null ? null : appChatIdFor(getConfig(), persister.sessionId));
    ref.current = createChatSession({
      transport: container.chatTransport, getConfig,
      // The gateway journals the turn under the chat's stored number (desktop journalConversationId), once it has one.
      conversationId: () => (persister.sessionId !== null ? conversationIdFor(persister.sessionId) : undefined),
      // A server that owns automatic resume is told, with every turn, that a limit on it may be resumed there. The
      // phone has no setting for it: on, like the desktop's default; each limit's card can turn its own off.
      autoResume: () => (serverResumeCapability.owns(configRef.current) ? true : undefined),
      planMode: () => planModeForTurn(planScope, brand, agentChat),
      onDecisionSent: ({ tool, decision }) => {
        if (isExitPlanMode(tool) && decision === 'once') closePlanModeAfterApproval(planScope, appId());
      },
      request: record ? requestForRecord(record, workdir, agentCheck) : target ? chatProject ? withChatProject(requestForTarget(target), chatProject) : requestForTarget(target) : undefined,
      initialItems: history, cliSessionId: record?.cliSessionId,
      onStateChange: (state) => chatActivity.set(appId(), activityForChat(state)),
      persist: (settled) => persister.save(settled).finally(() => {
        const saved = appId();
        if (!record && saved !== null) movePlanModeToSession(planScope, saved);
        // A new chat acquires its stored id after the first turn. A queued turn
        // may already be streaming by the time the save finishes.
        if (ref.current) chatActivity.set(saved, activityForChat(ref.current.getState()));
      }),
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
        // A stored chat opens on a tap (it is the screen already showing, so its running turn is left alone). A new
        // chat has no link: opening another route would end its turn, so the tap just brings the app back.
        void notifyInBackground(notification, record ? notificationHref(appChatIdFor(getConfig(), record.id)) : undefined).catch(() => {});
      },
      discardAttachments: (files) => {
        const current = getConfig();
        if (current) container.attachments.discard(current, files.map((file) => file.id)).catch(() => {});
      },
    });
  }
  const session = ref.current;
  const state = useSyncExternalStore(session.subscribe, session.getState);
  // Leaving the screen ends this chat's own turn (and stores what streamed so far) rather than leaking a connection;
  // a server's turn the chat was only watching is let go, still running on the server (ChatSession.detach). The
  // stack keeps a screen mounted behind the next one, so losing focus counts, not just unmounting. Only the
  // composer's Durdur calls session.stop().
  useFocusEffect(useCallback(() => () => session.detach(), [session]));
  return { session, state, persister: persisterRef.current! };
}
