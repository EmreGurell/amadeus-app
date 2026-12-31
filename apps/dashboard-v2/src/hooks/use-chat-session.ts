import { isBridgeCliBrand } from "@/lib/provider-brands";
import { withAutomationResults } from "@amadeus/chat-core/automation-results";
import { beginChatWindowTurnActivity, promoteChatWindowScope } from "@/lib/chat-window-client";
import { useCallback, useEffect, useRef, useState, useSyncExternalStore, type RefObject } from "react";
import { ApiError, apiJson, type ChatSession, type Project, type ApprovalMode } from "@/lib/api";
import { LOCAL_ENV } from "@/lib/connection-client";
import { listChatSessions } from "@/lib/chat-session-list";
import { journalConversationId } from "@/lib/chat-journal-ids";
import { importLegacyHistory } from "@/lib/chat-legacy-import";
import {
  JOURNAL_READ_TIMEOUT_MS, decideHistorySource, journalReadEnabled, journalShadowReadEnabled, shadowReadHistory,
  type HistoryDecision,
} from "@/lib/chat-journal-read";
import { useGatewayMeta } from "@/lib/gateway-compat";
import { serverOwnsResume } from "@/lib/chat-resume-server";
import { autoResumeKindOf, readAutoResumeEnabled } from "@/lib/usage-limit";
import { discardChatReservation, isReserving, reserveChatSession } from "@/lib/chat-session-reservation";
import { apiTargetOf, decodeSessionId, shellSession, targetOfSessionId, targetTail } from "@/lib/session-ref";
const decodedId = (id: number) => decodeSessionId(id).id;
import { rememberLoadedMessages } from "@/lib/chat-message-store";
import { pendingMessageWrites, savedTranscripts, registerPendingPersistence } from "@/lib/chat-turn-persistence";
import { rememberPendingTurn, forgetPendingTurn } from "@/lib/chat-turn-recovery";
import { checkpointTurn } from "@/lib/chat-turn-checkpoint";
import { markChatTurnRead } from "@/lib/chat-session-runtime";
import { createChatSessionStreamLifecycle } from "@/lib/chat-session-runtime";
import { getChatTurnRegistryVersion, subscribeToChatTurns, createManagedChatTurn, getManagedChatTurn, dispatchChatTurn, publishChatTurn, moveChatTurn, finishChatTurn, runManagedChatTurn, openTurnStream, compactionAfter, turnConflict, type ManagedChatTurn, type FirstTurn, type ChatSendResult } from "@/lib/chat-turn-manager";
import { carryDraftPlanMode, writePlanMode } from "@/hooks/use-chat-plan-mode";
import { isStreamEventAllowed } from "@/lib/chat-stream-events";
import { publishChatGoalEvent } from "@/lib/chat-goal";
import { publishChatNoticeHint } from "@/lib/chat-wakeup";
import { alertAgentNotice } from "@/lib/agent-notice-alerts";
import { freshAutomationResults, onResultChat, watchOpenChat } from "@/lib/automation-notices";
import { COMPACT_BUSY_REASON } from "@/lib/context-usage";
import { sessionTargetStorageKey } from "@/lib/chat-session-storage";
import { brandTarget, type ChatTarget, type BrandChatTarget } from "@/components/app/model-picker";
import { attachmentCapabilitiesPath, checkAttachment, fetchAttachmentCapabilities } from "@/lib/attachment-api";
import type { AttachmentCapabilities, AttachmentMetadata } from "@/lib/attachment-state.mjs";
import { checkContextAttachmentAvailability, contextAttachmentCandidates, contextPrompt, planContextAttachments } from "@/lib/chat-session-context.mjs";
import { chatForkRequest, gatewayKeepsChat, madeUpSessionId } from "@/lib/chat-fork";
import { describeError } from "@/lib/error-summary";
import { emptyTranscript, fromWire, planModeOfEvent, toWire, transcriptReducer,
  type ApprovalChoice, type ApprovalDecision, type StreamEvent, type TranscriptItem, type TranscriptState, type WireItem } from "@/lib/transcript";
import { t, tKey } from "@amadeus/chat-core/i18n";

export { MAX_CONTEXT_CHARS, contextPrompt } from "@/lib/chat-session-context.mjs";

const notifiedCreatedTurns = new WeakSet<ManagedChatTurn>();

export interface ChatForkSeed {
  parentSessionId: number;
  items: TranscriptItem[];
  prompt: string;
  attachments?: AttachmentMetadata[];
  skillIds?: string[];
  autoSend: boolean;
  resultDraft?: boolean;
}
export interface StoredSessionTarget { model?: string; accountId?: string; effort?: string; fast?: boolean }
const selectionKey = (sessionId: number | null, draftId: number) => sessionId === null
  ? `draft:${draftId}` : `session:${sessionId}`;
export function readStoredSessionTarget(sessionId: number): StoredSessionTarget {
  try {
    const raw = window.localStorage.getItem(sessionTargetStorageKey(sessionId));
    if (!raw) return {};
    const stored = JSON.parse(raw) as Record<string, unknown>;
    return {
      ...(typeof stored.model === "string" ? { model: stored.model } : {}),
      ...(typeof stored.accountId === "string" ? { accountId: stored.accountId } : {}),
      ...(typeof stored.effort === "string" ? { effort: stored.effort } : {}),
      ...(typeof stored.fast === "boolean" ? { fast: stored.fast } : {}),
    };
  } catch {
    return {};
  }
}

interface ChatPreflight {
  controller: AbortController;
  stoppedByUser: boolean;
}

function targetForSession(row: ChatSession): BrandChatTarget {
  const legacy = readStoredSessionTarget(row.id);
  return brandTarget(row.brand, {
    model: row.model || legacy.model,
    accountId: row.account_id || legacy.accountId,
    effort: row.effort || legacy.effort,
    fast: row.fast ?? legacy.fast ?? false,
  });
}

// Which of a native agent's saved efforts may go with its turn (H3.6d): the screen drops one its model no longer
// lists. Without a filter (a caller that knows no catalog) the saved one goes, for the gateway to check.
export type AgentEffortFilter = (agentId: string, effort: string | null | undefined) => string | undefined;
const keepAgentEffort: AgentEffortFilter = (_agentId, effort) => effort || undefined;

function agentStreamFields(agentId: string, effort: string | null | undefined, filter: AgentEffortFilter): Record<string, string> {
  const usable = filter(agentId, effort);
  return { agent_id: agentId, ...(usable ? { effort: usable } : {}) };
}

function streamTargetFields(row: ChatSession | null, target: ChatTarget | undefined,
  agentEffort: AgentEffortFilter = keepAgentEffort): Record<string, string | boolean> {
  if (row) {
    // The chat's effort goes with every turn (the gateway keeps none), as a brand chat's does.
    if (row.agent_id) return agentStreamFields(row.agent_id, row.effort, agentEffort);
    return streamBrandTargetFields(targetForSession(row));
  }
  if (target?.kind === "agent") return agentStreamFields(target.agent.id, target.effort, agentEffort);
  if (target?.kind === "brand") return streamBrandTargetFields(brandTarget(target.brand, target));
  return {};
}

function streamBrandTargetFields(target: BrandChatTarget): Record<string, string | boolean> {
  return { brand: target.brand,
    ...(target.brand !== "ollama" && target.model ? { model: target.model } : {}),
    ...(target.accountId ? { account_id: target.accountId } : {}),
    ...effortField(target.brand, target.effort),
    ...(target.fast ? { fast: true } : {}) };
}

function effortField(brand: string, effort: string | undefined): Record<string, string> {
  return isBridgeCliBrand(brand) && effort ? { effort } : {};
}

function sessionTargetFields(target: ChatTarget, agentEffort: AgentEffortFilter = keepAgentEffort): {
  agent_id: string | null; brand: string; model: string | null;
  account_id: string | null; effort: string | null; fast: boolean | null;
} {
  if (target.kind === "agent") return {
    agent_id: target.agent.id, brand: target.agent.brand,
    model: null, account_id: null, effort: agentEffort(target.agent.id, target.effort) ?? null, fast: null,
  };
  return {
    agent_id: null, brand: target.brand, model: target.model ?? null,
    account_id: target.accountId ?? null, effort: target.effort ?? null,
    fast: target.fast ?? false,
  };
}

// What a chat's backend row is made from, whether it is reserved before the first
// request or created after it.
function firstTurnSessionFields(firstTurn: FirstTurn, turnEnv: string, prompt: string, approvalMode: ApprovalMode | undefined,
  agentEffort: AgentEffortFilter = keepAgentEffort) {
  return {
    ...sessionTargetFields(firstTurn.target, agentEffort),
    approval_mode: approvalMode,
    ...(firstTurn.chatProjectId !== undefined ? { chat_project_id: firstTurn.chatProjectId } : {}),
    project_id: firstTurn.project?.id ?? null, adhoc_workdir: firstTurn.adhocWorkdir ?? null,
    title: firstTurn.prompt ?? prompt,
    parent_session_id: firstTurn.parentSessionId === undefined || firstTurn.parentSessionId === null
      ? null : (targetOfSessionId(firstTurn.parentSessionId) === turnEnv ? decodedId(firstTurn.parentSessionId) : null),
  };
}

function targetBrand(row: ChatSession | null, target: ChatTarget | undefined): string | undefined {
  if (row) return row.brand;
  if (target?.kind === "agent") return target.agent.brand;
  return target?.brand;
}

interface Options {
  approvalModeRef?: RefObject<ApprovalMode>;
  planModeRef?: RefObject<boolean>;
  // Whether the chat on screen has plan mode (chatPlanAvailable); a draft's Plan is carried only to such a chat.
  planAvailableRef?: RefObject<boolean>;
  sessionId: number | null;
  draftId: number;
  chatProjectId?: number | null;
  // Where a new chat starts; an existing chat's environment is its own.
  env?: string;
  sessions: ChatSession[];
  projects: Project[];
  fork?: ChatForkSeed;
  forkWorkdir?: string | null;
  onSessionCreated: (row: ChatSession) => void;
  // Workspace identity promotion also applies while the originating view is detached.
  onSessionPersisted?: (row: ChatSession) => void;
  onSessionsChanged: () => void;
  // A native agent's saved effort its model's current list does not have is left out (H3.6d).
  agentEffort?: AgentEffortFilter;
}

export interface ChatSendOptions {
  queuedContinuation?: boolean;
  kind?: "room_update";
  input?: unknown;
  // Highest sub-agent room message this turn hands over. The gateway records it
  // with the turn, so the same report is not delivered again if the ack is lost.
  roomDeliveredSeq?: number;
  attachments?: AttachmentMetadata[];
  skillIds?: string[];
  // A stable id for this message (a queued one keeps its queue id), so a retry is the same message to the gateway's journal.
  clientMessageId?: string;
  restoreAttachments?: () => boolean;
  onStarted?: () => void;
  onAccepted?: () => void;
  // Set by compact() only: the turn asks the provider to compact the chat's context. It sends no prompt,
  // attachments or skills and adds no user message; everything else (stream, stop, save) is a normal turn.
  action?: "compact";
}

export type { ChatSendResult } from "@/lib/chat-turn-manager";

// Shown when the gateway refuses a compaction because the chat still has a turn running.
export const COMPACT_BUSY_TEXT = COMPACT_BUSY_REASON;
// Shown when a compaction could not start or reach the provider for any other reason.
export const COMPACT_FAILED_TEXT = t("Sıkıştırılamadı, tekrar dene");

// Süre dolarsa ya da iş hata verirse null; geç biten sonuç sessizce atılır.
function withTimeout(work: Promise<HistoryDecision>, ms: number): Promise<HistoryDecision | null> {
  let timer: ReturnType<typeof setTimeout> | undefined;
  const expired = new Promise<null>((resolve) => { timer = setTimeout(() => resolve(null), ms); });
  return Promise.race([work.catch(() => null), expired]).finally(() => clearTimeout(timer));
}

export function useChatSession({ approvalModeRef, planModeRef, planAvailableRef, sessionId, draftId, chatProjectId, env = LOCAL_ENV, sessions, projects, fork, forkWorkdir,
  onSessionCreated, onSessionPersisted, onSessionsChanged, agentEffort }: Options) {
  const agentEffortRef = useRef<AgentEffortFilter>(keepAgentEffort);
  agentEffortRef.current = agentEffort ?? keepAgentEffort;
  const filterAgentEffort = useCallback<AgentEffortFilter>((agentId, effort) => agentEffortRef.current(agentId, effort), []);
  const registryVersion = useSyncExternalStore(subscribeToChatTurns, getChatTurnRegistryVersion, getChatTurnRegistryVersion);
  const [transcript, setTranscript] = useState<TranscriptState>(emptyTranscript);
  const [loading, setLoading] = useState(false);
  const [sending, setSending] = useState(false);
  const [stopping, setStopping] = useState(false);
  const [saving, setSaving] = useState(false);
  const [waiting, setWaiting] = useState(false);
  // When the shown turn began (epoch ms), for the waiting indicator's elapsed time; null without a turn.
  const [turnStartedAt, setTurnStartedAt] = useState<number | null>(null);
  const [compacting, setCompacting] = useState(false);
  const [compactStartIds, setCompactStartIds] = useState<ReadonlySet<string> | undefined>(undefined);
  const [targetLocked, setTargetLocked] = useState(false);
  const [gatewaySession, setGatewaySession] = useState<{ key: string; id: string } | null>(null);
  // How a branch's first turn got its context (H2.8c), from the gateway's session event: "session" on a real branch
  // of the parent's provider session, "rebuilt" on the rebuilt text (also when the gateway did not say).
  const [forkContext, setForkContext] = useState<{ key: string; mode: "session" | "rebuilt" } | null>(null);
  const [heartbeatSessionId, setHeartbeatSessionId] = useState<string | null>(null);
  const [persistError, setPersistError] = useState<string | null>(null);
  const [approvalPending, setApprovalPending] = useState<string[]>([]);
  const [reloadVersion, setReloadVersion] = useState(0);
  const transcriptRef = useRef(emptyTranscript);
  const preflightRef = useRef<ChatPreflight | null>(null);
  const attachedTurnRef = useRef<ManagedChatTurn | null>(null);
  const detachTurnRef = useRef<(() => void) | null>(null);
  const currentKeyRef = useRef<string | null>(null);
  const rowRef = useRef<ChatSession | null>(null);
  const sessionsRef = useRef(sessions);
  sessionsRef.current = sessions;
  const cliSessionIdRef = useRef<string | null>(null);
  const firstTurnRef = useRef<FirstTurn | null>(null);
  const retryMessageRef = useRef<{ conversation: string; prompt: string; id: string } | null>(null);
  const currentIdRef = useRef<number | null | undefined>(undefined);
  const currentDraftIdRef = useRef<number | undefined>(undefined);
  const generationRef = useRef(0);
  const loadFinishedRef = useRef(false);
  const historyLoadedRef = useRef(false);
  const sendingRef = useRef(false);
  // The rows of a chat a result was written to while a turn ran there; read again when the turn is over.
  const resultsWaitingRef = useRef<WireItem[] | null>(null);
  const gatewayMeta = useGatewayMeta();
  const gatewayMetaRef = useRef(gatewayMeta);
  gatewayMetaRef.current = gatewayMeta;
  const stoppingRef = useRef(false);
  const completedRef = useRef(false);
  const onCreatedRef = useRef(onSessionCreated);
  const onPersistedRef = useRef(onSessionPersisted);
  onPersistedRef.current = onSessionPersisted;
  const onChangedRef = useRef(onSessionsChanged);
  onCreatedRef.current = onSessionCreated;
  onChangedRef.current = onSessionsChanged;
  const sameConversationTransition = sessionId !== null && currentIdRef.current === null
    && rowRef.current?.id === sessionId;

  const dispatch = useCallback((action: Parameters<typeof transcriptReducer>[1]) => {
    transcriptRef.current = transcriptReducer(transcriptRef.current, action);
    setTranscript(transcriptRef.current);
  }, []);

  const attachTurn = useCallback((turn: ManagedChatTurn) => {
    detachTurnRef.current?.();
    attachedTurnRef.current = turn;
    const update = () => {
      const createdRow = currentIdRef.current === null && turn.row && turn.firstTurn
        && rowRef.current?.id !== turn.row.id ? turn.row : null;
      transcriptRef.current = turn.transcript;
      setTranscript(turn.transcript);
      rowRef.current = turn.row;
      firstTurnRef.current = turn.firstTurn ?? null;
      setTargetLocked(turn.targetLocked ?? false);
      cliSessionIdRef.current = turn.cliSessionId;
      completedRef.current = turn.completed;
      sendingRef.current = turn.sending;
      stoppingRef.current = turn.stopping;
      setSending(turn.sending);
      setStopping(turn.stopping);
      setSaving(turn.saving);
      setWaiting(turn.waiting);
      setTurnStartedAt(turn.startedAt);
      setCompacting(turn.compacting ?? false);
      setCompactStartIds(turn.compacting ? turn.compactStartIds : undefined);
      setPersistError(turn.persistError);
      setApprovalPending(turn.approvalPending);
      setHeartbeatSessionId(turn.heartbeatSessionId);
      setGatewaySession(turn.gatewaySessionId ? { key: currentKeyRef.current!, id: turn.gatewaySessionId } : null);
      if (turn.row) historyLoadedRef.current = true;
      if (createdRow && !notifiedCreatedTurns.has(turn)) {
        notifiedCreatedTurns.add(turn);
        onCreatedRef.current(createdRow);
      }
    };
    turn.listeners.add(update);
    if (turn.row) markChatTurnRead(turn.row.id);
    detachTurnRef.current = () => {
      turn.listeners.delete(update);
      attachedTurnRef.current = null;
    };
    update();
  }, []);

  const detachActive = useCallback(() => {
    generationRef.current += 1;
    preflightRef.current?.controller.abort();
    preflightRef.current = null;
    detachTurnRef.current?.();
    detachTurnRef.current = null;
    completedRef.current = false;
    sendingRef.current = false;
    stoppingRef.current = false;
    setSending(false);
    setStopping(false);
    setSaving(false);
    setWaiting(false);
    setTurnStartedAt(null);
    setCompacting(false);
    setCompactStartIds(undefined);
    setTargetLocked(false);
    setApprovalPending([]);
    setHeartbeatSessionId(null);
    firstTurnRef.current = null;
    cliSessionIdRef.current = null;
  }, []);

  useEffect(() => {
    const selectedRow = sessions.find((row) => row.id === sessionId) ?? null;
    const key = selectionKey(sessionId, draftId);
    const sameSelection = currentIdRef.current === sessionId && currentDraftIdRef.current === draftId;
    const recovered = getManagedChatTurn(key);
    if (recovered && attachedTurnRef.current !== recovered) {
      detachActive();
      currentIdRef.current = sessionId;
      currentDraftIdRef.current = draftId;
      currentKeyRef.current = key;
      attachTurn(recovered);
      loadFinishedRef.current = true;
      historyLoadedRef.current = recovered.row !== null;
      setLoading(false);
      return;
    }
    if (sessionId !== null) markChatTurnRead(sessionId);
    // A new row is selected while its first stream is still finishing; keep that stream intact.
    if (sameConversationTransition || (sessionId !== null && rowRef.current?.id === sessionId && sendingRef.current)) {
      currentIdRef.current = sessionId;
      currentDraftIdRef.current = draftId;
      currentKeyRef.current = key;
      return;
    }
    if (sameSelection && loadFinishedRef.current && (sessionId === null || rowRef.current?.id === sessionId)) {
      if (selectedRow) rowRef.current = selectedRow;
      return;
    }
    currentIdRef.current = sessionId;
    currentDraftIdRef.current = draftId;
    currentKeyRef.current = key;
    detachActive();
    const managed = getManagedChatTurn(key);
    if (managed) {
      attachTurn(managed);
      loadFinishedRef.current = true;
      historyLoadedRef.current = managed.row !== null;
      setLoading(false);
      return;
    }
    loadFinishedRef.current = false;
    historyLoadedRef.current = false;
    resultsWaitingRef.current = null;
    setPersistError(null);
    setLoading(sessionId !== null);
    dispatch({ type: "reset", items: sessionId === null ? fork?.items ?? [] : [] });
    rowRef.current = selectedRow;
    cliSessionIdRef.current = selectedRow?.cli_session_id ?? null;
    setTargetLocked(false);
    firstTurnRef.current = null;
    if (sessionId === null) { loadFinishedRef.current = true; return; }
    const generation = generationRef.current;
    const finishWithError = (message: string) => {
      if (generation !== generationRef.current) return;
      dispatch({ type: "reset", items: [{ id: crypto.randomUUID(), kind: "error", text: message }] });
      loadFinishedRef.current = true;
      setLoading(false);
    };
    // The error item is drawn as the transcript, so it carries only a safe summary of the caught failure.
    const failLoad = (error: unknown) => {
      console.warn("Sohbet geçmişi yüklenemedi:", error);
      finishWithError(describeError(error));
    };
    const loadMessages = (row: ChatSession) => {
      if (generation !== generationRef.current) return;
      rowRef.current = row;
      cliSessionIdRef.current = row.cli_session_id;
      void (async () => {
        await pendingMessageWrites.get(row.id);
        if (generation !== generationRef.current) return null;
        return apiJson<WireItem[]>("backend", "GET", `/chat/sessions/${row.id}/messages`);
      })()
        .then(async (items) => {
          if (items && generation === generationRef.current) {
            rememberLoadedMessages(savedTranscripts, row.id, items);
            if (row.cli_session_id?.startsWith("routine-result:")) {
              dispatch({ type: "reset", items: fromWire(items) });
              historyLoadedRef.current = true;
              return;
            }
            const isTurnActive = () => generation !== generationRef.current || sendingRef.current || getManagedChatTurn(key) != null;
            if (journalReadEnabled()) {
              // R2: çizim kararı importtan sonra verilir; zaman aşımı, hata ya da farklı defter backend geçmişini çizer.
              // Kayıt yolu backend öğeleriyle (yukarıda) kurulur; defterden çizilen öğeler backend kimliklerini taşır.
              const decision = await withTimeout(
                importLegacyHistory({ sessionId: row.id, items, meta: gatewayMetaRef.current, isTurnActive })
                  .then(() => decideHistorySource({ sessionId: row.id, items, meta: gatewayMetaRef.current, isTurnActive, enabled: true })),
                JOURNAL_READ_TIMEOUT_MS);
              if (generation !== generationRef.current) return;
              dispatch({ type: "reset", items: fromWire(decision?.items ?? items) });
              historyLoadedRef.current = true;
              return;
            }
            dispatch({ type: "reset", items: fromWire(items) });
            historyLoadedRef.current = true;
            // Arka planda, bloklamadan: eski geçmişi deftere bir kez aktarır (yalnız chat.journal varken).
            // Gölge okuma (varsayılan kapalı) importtan sonra çalışır; ekrana hiçbir şey çizmez, yalnız karşılaştırıp loglar.
            void importLegacyHistory({ sessionId: row.id, items, meta: gatewayMetaRef.current, isTurnActive })
              .then(() => shadowReadHistory({ sessionId: row.id, items, meta: gatewayMetaRef.current, isTurnActive,
                enabled: journalShadowReadEnabled() }));
          }
        })
        .catch(failLoad)
        .finally(() => {
          if (generation === generationRef.current) {
            loadFinishedRef.current = true;
            setLoading(false);
          }
        });
    };
    if (selectedRow) loadMessages(selectedRow);
    else void listChatSessions(targetOfSessionId(sessionId))
      .then((rows) => {
        const row = rows.find((candidate) => candidate.id === sessionId);
        if (row) loadMessages(row);
        else finishWithError(t("Bu sohbet bulunamadı."));
      })
      .catch(failLoad);
  }, [sessionId, draftId, sessions, fork, reloadVersion, registryVersion, sameConversationTransition, detachActive, attachTurn, dispatch]);

  // A notice or the result was added to the automation chat shown here (H7.3e-3). It is only ever added to, so an answer
  // shorter than what is shown is an older one.
  useEffect(() => onResultChat((changedId, items) => {
    if (changedId !== currentIdRef.current) return;
    // An ordinary chat the result was written to (H7.2d): only the new result rows are added, and not while a turn runs.
    if (rowRef.current && !rowRef.current.cli_session_id?.startsWith("routine-result:")) {
      if (!historyLoadedRef.current) return;
      const fresh = freshAutomationResults(items, transcriptRef.current.items);
      if (fresh.length === 0) return;
      if (sendingRef.current || (currentKeyRef.current !== null && getManagedChatTurn(currentKeyRef.current)?.sending)) { resultsWaitingRef.current = items; return; }
      dispatch({ type: "reset", items: [...transcriptRef.current.items, ...fresh] });
      return;
    }
    if (historyLoadedRef.current) {
      if (items.length > transcriptRef.current.items.length) dispatch({ type: "reset", items: fromWire(items) });
      return;
    }
    // Still loading, perhaps from before the addition, or the load failed: read again.
    loadFinishedRef.current = false;
    setReloadVersion((version) => version + 1);
  }), [dispatch]);

  // The chat is on screen: the change watch reads it when something is written to it.
  useEffect(() => (sessionId !== null ? watchOpenChat(sessionId) : undefined), [sessionId]);
  // A result that came while a turn ran is added once the turn is over.
  useEffect(() => {
    const waiting = resultsWaitingRef.current;
    if (sending || !waiting || !historyLoadedRef.current) return;
    resultsWaitingRef.current = null;
    const fresh = freshAutomationResults(waiting, transcriptRef.current.items);
    if (fresh.length > 0) dispatch({ type: "reset", items: [...transcriptRef.current.items, ...fresh] });
  }, [sending, dispatch]);

  useEffect(() => () => { detachActive(); }, [detachActive]);

  const retryLoad = useCallback(() => {
    if (sessionId === null || loading || sendingRef.current || historyLoadedRef.current) return;
    loadFinishedRef.current = false;
    setReloadVersion((version) => version + 1);
  }, [sessionId, loading]);

  const isQueueable = useCallback(() => sendingRef.current && !stoppingRef.current && !completedRef.current, []);
  // The running turn this chat shows, when a queued message could be handed to it (N41): not stopping, not done,
  // not a compaction, and the gateway has named it.
  const activeTurnInput = useCallback((): { turnId: string; target: string | undefined } | null => {
    const turn = attachedTurnRef.current;
    if (!turn || !isQueueable() || turn.compacting || turn.key !== currentKeyRef.current) return null;
    const turnId = turn.turnId ?? turn.stream?.checkpoint()?.id;
    return turnId ? { turnId, target: apiTargetOf(turn.env) } : null;
  }, [isQueueable]);

  const sendImpl = useCallback(async (rawPrompt: string, target: ChatTarget | null, project: Project | null,
    restorePrompt: () => boolean, options?: ChatSendOptions): Promise<ChatSendResult> => {
    const compact = options?.action === "compact";
    const prompt = compact ? "" : rawPrompt.trim();
    const failedBeforeSend = () => { restorePrompt(); return { ok: false }; };
    if ((!prompt && !compact) || sendingRef.current || getManagedChatTurn(selectionKey(sessionId, draftId))?.sending
      || isReserving(selectionKey(sessionId, draftId)) || loading) return failedBeforeSend();
    const row = rowRef.current;
    if (row?.cli_session_id?.startsWith("routine-result:")) return failedBeforeSend();
    let trackedSessionId = row?.id ?? null;
    if (currentKeyRef.current !== selectionKey(sessionId, draftId)
      || (sessionId !== null && (!historyLoadedRef.current || row?.id !== sessionId))) return failedBeforeSend();
    if (sessionId !== null && (!row || (!row.agent_id && !row.brand))) return failedBeforeSend();
    if (sessionId !== null && (!sessions.some((session) => session.id === sessionId)
      || (row && row.project_id !== null && !projects.some((project) => project.id === row.project_id))
      || row?.project_missing)) return failedBeforeSend();
    // Only a saved chat whose context the gateway keeps has one to compact.
    if (compact && (!row || !gatewayKeepsChat(cliSessionIdRef.current ?? row.cli_session_id))) return failedBeforeSend();
    if (!row) {
      if (!firstTurnRef.current) {
        if (!target) return failedBeforeSend();
        firstTurnRef.current = { prompt, target, project, env, approvalMode: approvalModeRef?.current,
          ...(chatProjectId !== undefined ? { chatProjectId } : {}),
          ...(fork ? { parentSessionId: fork.parentSessionId, adhocWorkdir: forkWorkdir } : {}) };
      }
    }
    const firstTurn = firstTurnRef.current;
    const previousItems = transcriptRef.current.items;
    const activeBrand = targetBrand(row, firstTurn?.target);
    const activeTarget = row
      ? row.agent_id ? undefined : targetForSession(row)
      : firstTurn?.target;
    // A chat runs where it was started, for good.
    const turnEnv = row ? targetOfSessionId(row.id) : firstTurn?.env ?? env;
    const turnApprovalMode = approvalModeRef?.current ?? row?.approval_mode ?? firstTurn?.approvalMode;
    // Fixed when the turn starts: the chat on screen can change before it ends.
    const turnPlanMode = !compact && planModeRef?.current === true;
    // The chat whose picker the turn's plan_mode event moves to Plan (a draft's moves to the chat it becomes).
    const planScope = row ? `session:${row.id}` : `draft:${draftId}`;
    // Whether the first turn's target has plan mode: a draft's Plan is carried to the chat it makes only then.
    const turnPlanAvailable = planAvailableRef?.current ?? true;
    const requestedFast = activeTarget?.kind === "brand" && activeTarget.fast === true;
    const isForkFirstTurn = !row && firstTurn?.parentSessionId !== undefined;
    const savedCliSessionId = cliSessionIdRef.current ?? row?.cli_session_id;
    const resumeCliSessionId = gatewayKeepsChat(savedCliSessionId) ? savedCliSessionId : null;
    const rebuildContext = !compact && ((activeBrand === "ollama" && !resumeCliSessionId) || isForkFirstTurn);
    const requestSessionId = crypto.randomUUID();
    const sendKey = selectionKey(sessionId, draftId);
    const notifyCreatedForSend = onPersistedRef.current;
    const sendGeneration = generationRef.current;
    const preflight: ChatPreflight | null = rebuildContext
      ? { controller: new AbortController(), stoppedByUser: false } : null;
    if (preflight) preflightRef.current = preflight;
    const clearPreflight = () => {
      if (preflight && preflightRef.current === preflight) preflightRef.current = null;
    };
    sendingRef.current = true;
    completedRef.current = false;
    setSending(true);
    setSaving(false);
    setWaiting(true);
    // The turn is registered only after the preflight below; the wait is counted from the send itself.
    const sendStartedAt = Date.now();
    setTurnStartedAt(sendStartedAt);
    setPersistError(null);
    let streamPrompt = prompt;
    let streamAttachmentIds = options?.attachments?.map((attachment) => attachment.id) ?? [];
    // A branch of a Claude or Codex chat (H2.8c), or of a native agent chat (H3.2b), also offers the gateway the
    // parent's real session; the rebuilt prompt below stays what a new session gets when the branch cannot be
    // opened. Same server only: the provider session lives where the parent ran.
    const forkParentRow = isForkFirstTurn && fork && !compact && targetOfSessionId(fork.parentSessionId) === turnEnv
      ? sessionsRef.current.find((session) => session.id === fork.parentSessionId) : undefined;
    const forkRequest = forkParentRow
      ? chatForkRequest(forkParentRow, previousItems, prompt, streamAttachmentIds) : null;
    try {
      if (rebuildContext) {
        const signal = preflight!.controller.signal;
        const currentAttachments = options?.attachments ?? [];
        const previousAttachments = contextAttachmentCandidates(previousItems, currentAttachments);
        // Any target's capabilities (H3.6a: a native agent's chat takes text only): an earlier attachment of a kind
        // the target closes is left out with a note rather than refused by the gateway.
        const capabilityPath = previousAttachments.some((attachment) => attachment.kind !== "text")
          ? attachmentCapabilitiesPath(activeTarget ?? firstTurn?.target, row?.agent_id) : null;
        let capabilities: AttachmentCapabilities | null = null;
        if (capabilityPath) {
          try {
            capabilities = await fetchAttachmentCapabilities(capabilityPath, { signal, target: apiTargetOf(turnEnv) });
          } catch (error) {
            if (signal.aborted) throw error;
            console.warn("Önceki ekler için model yetenekleri alınamadı:", error);
          }
        }
        const availability = await checkContextAttachmentAvailability(previousAttachments, currentAttachments, {
          checkAttachment: (id: string) => checkAttachment(id, apiTargetOf(turnEnv)),
          ollama: activeBrand === "ollama",
          capabilities,
          signal,
          onUnknown: (attachment, error) => console.warn(
            `Önceki sohbet eki durumu doğrulanamadı (${attachment.name}):`, error,
          ),
        });
        const plan = planContextAttachments(currentAttachments, previousAttachments, {
          availability, capabilities, ollama: activeBrand === "ollama",
        });
        streamAttachmentIds = plan.ids;
        streamPrompt = contextPrompt(prompt, previousItems, plan.notes);
      } else if (!compact) {
        // An automation's result was written to this chat with no turn, so the model has not seen it: it rides at the
        // head of this prompt, once. display_prompt below keeps the person's own message as the message.
        streamPrompt = withAutomationResults(prompt, previousItems);
      }
    } catch (error) {
      clearPreflight();
      if (preflight?.controller.signal.aborted) {
        if (!preflight.stoppedByUser || currentKeyRef.current !== sendKey) return { ok: false };
        sendingRef.current = false;
        stoppingRef.current = false;
        setSending(false);
        setStopping(false);
        setWaiting(false);
        if (!row) firstTurnRef.current = null;
        restorePrompt();
        return { ok: false, preflightCanceled: true };
      }
      if (sendGeneration !== generationRef.current || currentKeyRef.current !== sendKey) return { ok: false };
      sendingRef.current = false;
      setSending(false);
      setWaiting(false);
      restorePrompt();
      throw error;
    }
    clearPreflight();
    // A new chat's first request names its conversation by a backend row made just
    // before it. Without one (refused, failed, slow) the turn goes out as it always did.
    let reservation: ChatSession | null = null;
    if (!row && !resumeCliSessionId && firstTurn) {
      reservation = await reserveChatSession(sendKey, turnEnv,
        firstTurnSessionFields(firstTurn, turnEnv, prompt, firstTurn.approvalMode, filterAgentEffort));
    }
    const dropReservation = () => {
      if (!reservation) return;
      const dropped = reservation;
      reservation = null;
      void discardChatReservation(dropped);
    };
    if (sendGeneration !== generationRef.current || currentKeyRef.current !== sendKey) {
      dropReservation();
      return { ok: false };
    }
    const journalConversation = row ? journalConversationId(row.id)
      : reservation ? journalConversationId(reservation.id) : undefined;
    const retry = retryMessageRef.current;
    const clientMessageId = options?.clientMessageId
      ?? (!compact && retry?.conversation === journalConversation && retry?.prompt === prompt ? retry.id : crypto.randomUUID());
    // A compaction in between keeps a failed message's retry id for when it is sent again.
    if (!compact) retryMessageRef.current = null;
    if (!row && !resumeCliSessionId) setHeartbeatSessionId(requestSessionId);
    let historyLoaded = historyLoadedRef.current;
    // The saved row then carries the id the gateway journals the message under; an id already in the transcript (a retry that kept its partial turn) gets a fresh one.
    const optimisticUserId = journalConversation && !transcriptRef.current.items.some((item) => item.id === clientMessageId)
      ? clientMessageId : crypto.randomUUID();
    const turn = createManagedChatTurn(sendKey, transcriptRef.current, row, resumeCliSessionId ?? null,
      !row && !resumeCliSessionId ? requestSessionId : null, sendStartedAt);
    const turnDispatch = (action: Parameters<typeof transcriptReducer>[1]) => dispatchChatTurn(turn, action);
    const updateTurn = (fields: Partial<ManagedChatTurn>) => { Object.assign(turn, fields); publishChatTurn(turn); };
    const visible = () => attachedTurnRef.current === turn;
    turn.firstTurn = firstTurn;
    turn.env = turnEnv;
    turn.compacting = compact;
    if (compact) turn.compactPriorIds = turn.compactStartIds = new Set(turn.transcript.items.map((item) => item.id));
    attachTurn(turn);
    if (!compact) turnDispatch({ type: "user", id: optimisticUserId, text: prompt,
      kind: options?.kind, input: options?.input,
      attachments: options?.attachments?.length ? options.attachments : undefined });
    ++generationRef.current;
    let persistence = row ? registerPendingPersistence(row.id) : null;
    let doneCliId: string | null = null;
    let sawDone = false;
    let sawError = false;
    let sawCompact = false;
    let deliveryConfirmed = false;
    let persistenceFailed = false;
    let approvalSaveError: string | null = null;
    let stream: ReturnType<typeof openTurnStream>;
    let stoppedByUser = false;
    let stopWrite: Promise<void> | undefined;
    const sessionChatProjectId = row
      ? sessionsRef.current.find((session) => session.id === row.id)?.chat_project_id
      : firstTurn?.chatProjectId;
    let projectActivityRecorded = false;
    let acceptanceNotified = false;
    const notifyAccepted = () => {
      if (acceptanceNotified) return;
      acceptanceNotified = true;
      try { options?.onAccepted?.(); }
      catch (error) { console.warn("Teslim kabulü işlenemedi:", error); }
    };
    const handleLine = (line: string, id?: string) => {
      let event: StreamEvent;
      try { event = JSON.parse(line) as StreamEvent; }
      catch (error) { console.warn("Geçersiz akış satırı:", error); return; }
      // Match the gateway's deliveryRecorded boundary, including events the UI ignores.
      if (event.type !== "error" && event.type !== "waiting_account") {
        deliveryConfirmed = true;
        if (!projectActivityRecorded && options?.kind !== "room_update" && sessionChatProjectId != null) {
          projectActivityRecorded = true;
          void apiJson("backend", "POST", `/chat-projects/${sessionChatProjectId}/activity`, undefined,
            undefined, undefined, apiTargetOf(turnEnv)).catch((error) => {
            console.warn("Proje etkinliği güncellenemedi:", error);
          });
        }
      }
      if (!isStreamEventAllowed(event.type)) return;
      if (event.session_id) updateTurn({ gatewaySessionId: event.session_id });
      if (event.type === "session" && isForkFirstTurn && event.cli_session_id) {
        setForkContext({ key: sendKey, mode: forkRequest && event.fork_mode === "session" ? "session" : "rebuilt" });
      }
      if (event.cli_session_id) updateTurn({ cliSessionId: event.cli_session_id });
      // The gateway moved the chat into plan mode (the model entered it) or out of it (H5.1f): the picker follows.
      const eventPlanMode = planModeOfEvent(event);
      if (eventPlanMode !== undefined) writePlanMode(planScope, eventPlanMode);
      if (event.type === "error") sawError = true;
      if (event.type === "compact") sawCompact = true;
      updateTurn({ waiting: event.type === "waiting_account", ...compactionAfter(turn, event.type, compact) });
      turnDispatch({ type: "event", id: id ?? crypto.randomUUID(), event });
      // The chat's goal changed (H7.1c): the goal card takes it, also after the turn's done (the stream is read on).
      publishChatGoalEvent(event);
      // A notice may be the model's "wakeup set" line: the chat's wakeup strip reads again (H7.2e).
      if (event.type === "user_notice" && row) publishChatNoticeHint(row.id);
      // The chat's name as it is now (it may have been renamed); a first turn has only its reserved row's.
      if (event.type === "user_notice" || event.type === "user_file" || event.type === "user_artifact") alertAgentNotice(event, row
        ? sessionsRef.current.find((session) => session.id === row.id)?.title ?? row.title : reservation?.title, row?.id ?? reservation?.id);
      rememberPendingTurn(turn);
      if (event.type === "done") {
        sawDone = true;
        updateTurn({ completed: true, saving: true });
        doneCliId = event.cli_session_id ?? null;
        if (!row) updateTurn({ targetLocked: true });
        if (requestedFast && event.fast_mode_state === "off") {
          const reason = event.fast_mode_disabled_reason === "extra_usage_disabled"
            ? tKey("Claude hesabında ek kullanım (extra usage) kapalı")
            : event.fast_mode_disabled_reason || tKey("Fast mod bu turda etkinleşmedi");
          turnDispatch({ type: "event", id: crypto.randomUUID(), event: {
            type: "fast_mode_warning", message: `Fast mod uygulanmadı: ${reason}`,
          } });
        }
      }
    };
    try { stream = openTurnStream({
      ...streamTargetFields(row, firstTurn?.target, filterAgentEffort),
      ...(turnApprovalMode ? { approval_mode: turnApprovalMode } : {}),
      ...(turnPlanMode ? { plan_mode: true } : {}),
      ...(sessionChatProjectId !== undefined && sessionChatProjectId !== null
        ? { chat_project_id: sessionChatProjectId } : {}),
      ...(compact ? { action: "compact" } : {}),
      session_id: requestSessionId, prompt: streamPrompt, wait_for_account: true,
      // A server whose gateway owns automatic resume (VPS-2a) keeps the intent itself when this turn ends on a usage
      // limit, even with the app closed: it is told the "otomatik devam" preference with every turn. A resume the
      // person sent (marked input.auto_resume) asks for none, so a limit on it does not chain. Nowhere else is it sent.
      ...(serverOwnsResume(turnEnv) ? { auto_resume: readAutoResumeEnabled()
        && autoResumeKindOf({ kind: "user", input: options?.input }) === undefined } : {}),
      // What the user typed, when streamPrompt is a rebuilt context; the journal shows this as the message.
      ...(streamPrompt !== prompt ? { display_prompt: prompt } : {}),
      ...(journalConversation ? { conversation_id: journalConversation, client_message_id: clientMessageId } : {}),
      skill_ids: compact ? [] : options?.skillIds ?? [],
      workdir: row ? projects.find((project) => project.id === row.project_id)?.repo_path
        ?? row.adhoc_workdir ?? undefined
        : firstTurn?.adhocWorkdir ?? firstTurn?.project?.repo_path,
      ...(resumeCliSessionId
        ? { cli_session_id: resumeCliSessionId } : {}),
      ...(streamAttachmentIds.length ? { attachments: streamAttachmentIds } : {}),
      ...(forkRequest ? { fork: forkRequest } : {}),
      ...(options?.roomDeliveredSeq ? { room_delivered_seq: options.roomDeliveredSeq } : {}),
      // The automatic hand-over of sub-agent messages is not a message the person wrote: the gateway must not
      // count it as one (it restarts the chains of automatic turns). An older gateway ignores the field.
      ...(options?.kind === "room_update" ? { room_update: true } : {}),
    }, handleLine, undefined, apiTargetOf(turnEnv)); }
    catch (error) {
      persistence?.release();
      dropReservation();
      finishChatTurn(turn);
      if (options?.kind === "room_update") turnDispatch({ type: "reset", items: turn.transcript.items.filter(
        (item) => item.id !== optimisticUserId || (item.kind !== "user" && item.kind !== "room_update")) });
      throw error;
    }
    const lifecycle = createChatSessionStreamLifecycle(stream);
    void stream.done.then(lifecycle.markDone, lifecycle.markDone);
    turn.stream = stream;
    rememberPendingTurn(turn);
    turn.stop = () => {
      if (turn.stopping || turn.completed) return;
      stoppedByUser = true;
      updateTurn({ stopping: true, waiting: false });
      turnDispatch({ type: "event", id: crypto.randomUUID(), event: { type: "user_stopped" } });
      if (persistence && historyLoaded) {
        const checkpoint = stream.checkpoint();
        if (checkpoint && checkpoint.seq > 0) {
          turn.transcript = checkpointTurn(turn.transcript, { ...checkpoint, sessionId: requestSessionId }, turn.compactPriorIds);
          publishChatTurn(turn);
        }
        stopWrite = lifecycle.trackPersistence(persistence.save(toWire(turn.transcript.items)));
        void stopWrite.catch((error) => {
          console.warn("Durdurulan tur kaydedilemedi:", error);
          updateTurn({ persistError: describeError(error) });
        });
      }
      void stream.cancel().catch((error) => {
        console.warn("Tur durdurulamadı:", error);
        updateTurn({ persistError: describeError(error), stopping: false });
      });
    };
    publishChatTurn(turn);
    if (trackedSessionId !== null) {
      lifecycle.trackSession(trackedSessionId);
    }
    try { options?.onStarted?.(); }
    catch (error) { console.warn("Teslim başlangıcı işlenemedi:", error); }
    const restoreFailedPrompt = () => {
      // A compaction has no prompt to give back and no user message to take out.
      if (compact) return;
      if (options?.kind === "room_update") {
        // Until provider work starts, the gateway still queues this report for retry.
        // Remove its optimistic card even when the user has switched to another chat.
        if (deliveryConfirmed) return;
        if (visible()) restorePrompt();
        turnDispatch({ type: "reset", items: turn.transcript.items.filter(
          (item) => item.id !== optimisticUserId || (item.kind !== "user" && item.kind !== "room_update")) });
        return;
      }
      if (stoppedByUser || (stream.checkpoint()?.seq ?? 0) > 0 || (sawError && turn.cliSessionId)) return;
      // The prompt goes back to the composer: sending it again is this same message.
      // (A reserved first turn is dropped with its conversation; the retry starts a new one.)
      if (journalConversation && row) retryMessageRef.current = { conversation: journalConversation, prompt, id: clientMessageId };
      if (visible() && restorePrompt()) turnDispatch({ type: "reset", items: turn.transcript.items.filter(
        (item) => item.id !== optimisticUserId || (item.kind !== "user" && item.kind !== "room_update")) });
    };
    return runManagedChatTurn(turn, async () => {
      try {
        let streamError: string | undefined;
        try { await stream.done; }
        // Read errors must reach the same partial-transcript save path as EOF. The transcript (shown and saved)
        // gets only a safe summary; the raw error goes to the console.
        catch (error) {
          if (!sawDone) {
            console.warn("Sohbet akışı koptu:", error);
            streamError = compact && turnConflict(error) ? COMPACT_BUSY_TEXT : describeError(error);
          }
        }
        updateTurn({ compacting: false, compactStartIds: undefined });
        if (stopWrite) await stopWrite.catch(() => undefined);
        // A compaction that failed before the provider answered (refused, network, the stream ended without
        // compact or done) left nothing in the gateway journal: its error is the client's own, so it is not put
        // in the transcript or saved; the caller shows it as a passing notice instead.
        if (compact && !sawDone && !sawError && !sawCompact && !stoppedByUser) {
          // A "waiting for an account" card is all such a turn can have shown; it goes with the turn.
          const prior = turn.compactPriorIds;
          turnDispatch({ type: "reset", items: turn.transcript.items.filter(
            (item) => item.kind !== "waiting_account" || prior?.has(item.id)) });
          // Nothing of it is saved, so there is nothing to recover either.
          const failed = stream.checkpoint();
          if (failed) forgetPendingTurn(failed.id);
          return { ok: false, notice: streamError === COMPACT_BUSY_TEXT ? COMPACT_BUSY_TEXT : COMPACT_FAILED_TEXT };
        }
        if (!sawDone) {
          if (!sawError && !stoppedByUser) turnDispatch({ type: "event", id: crypto.randomUUID(), event: {
            type: "error", message: streamError ?? tKey("Yanıt tamamlanmadan akış kapandı."),
          } });
          restoreFailedPrompt();
          if (!row && !turn.cliSessionId) return { ok: false };
        }
        if (sawDone && sawError && options?.kind === "room_update") {
          restoreFailedPrompt();
        }
        updateTurn({ saving: true });
        const cliSessionId = doneCliId ?? turn.cliSessionId;
        const checkpoint = stream.checkpoint();
        if (checkpoint && checkpoint.seq > 0) {
          turn.transcript = checkpointTurn(turn.transcript, { ...checkpoint, sessionId: requestSessionId }, turn.compactPriorIds);
          publishChatTurn(turn);
        }
        const messages = toWire(turn.transcript.items);
        if (doneCliId) updateTurn({ cliSessionId: doneCliId });
        let savedRow = row;
        let createdRow = false;
        try {
          if (!savedRow) {
            const sessionCliId = cliSessionId
              ?? (activeBrand === "ollama" ? madeUpSessionId() : null);
            if (!sessionCliId) {
              dropReservation();
              persistenceFailed = true;
              updateTurn({ persistError: t("Oturum kimliği alınamadı") });
              return { ok: false, persistenceFailed: true };
            }
            let created: ChatSession | null = null;
            let savedApprovalMode = firstTurn?.approvalMode;
            if (reservation) {
              // The reserved row already holds the draft's target and title; it only gets its provider id.
              try {
                created = await apiJson<ChatSession>("backend", "POST", `/chat/sessions/${reservation.id}/finalize`,
                  { cli_session_id: sessionCliId });
                reservation = null;
              } catch (error) {
                console.warn("Ayrılmış oturum tamamlanamadı; oturum eski yoldan oluşturuluyor:", error);
              }
            }
            if (!created) {
              savedApprovalMode = currentKeyRef.current === sendKey ? approvalModeRef?.current ?? firstTurn?.approvalMode : firstTurn?.approvalMode;
              created = await apiJson<ChatSession>("backend", "POST", "/chat/sessions", {
                ...firstTurnSessionFields(firstTurn!, turnEnv, prompt, savedApprovalMode, filterAgentEffort),
                cli_session_id: sessionCliId,
              }, ...targetTail(turnEnv));
              dropReservation();
            }
            savedRow = shellSession(turnEnv, created);
            // A selection can change while the initial POST is in flight.
            while (currentKeyRef.current === sendKey && approvalModeRef?.current && approvalModeRef.current !== savedApprovalMode) {
              savedApprovalMode = approvalModeRef.current;
              try {
                // The server answers with its own id; the chat keeps the shell id it was given.
                savedRow = shellSession(turnEnv, await apiJson<ChatSession>("backend", "PATCH", `/chat/sessions/${savedRow.id}`, { approval_mode: savedApprovalMode }));
              } catch (error) {
                // The session already exists: keep its transcript even if this extra setting fails.
                console.warn("Onay modu kaydedilemedi:", error);
                approvalSaveError = t("Onay modu kaydedilemedi; yeniden seç.");
                break;
              }
            }
            // The draft's choice as it stands now, on screen or not; the turn
            // itself keeps the one it started with.
            carryDraftPlanMode(`draft:${draftId}`, `session:${savedRow.id}`, turnPlanAvailable);
            trackedSessionId = savedRow.id;
            lifecycle.trackSession(savedRow.id);
            persistence = registerPendingPersistence(savedRow.id);
            historyLoaded = true;
            createdRow = true;
          }
          if (!historyLoaded) return { ok: sawDone && !sawError && !stoppedByUser };
          const write = lifecycle.trackPersistence(persistence!.save(messages));
          if (createdRow) {
            onChangedRef.current();
            await promoteChatWindowScope(sendKey, `session:${savedRow.id}`);
            moveChatTurn(turn, savedRow.id);
            // Report to the originating workspace even if its view detached.
            // The active view's callback may now belong to another draft.
            if (notifyCreatedForSend && !notifiedCreatedTurns.has(turn)) {
              notifiedCreatedTurns.add(turn);
              notifyCreatedForSend(savedRow);
            }
            updateTurn({ row: savedRow });
          }
          await write;
          updateTurn({ persistError: approvalSaveError });
          // Ack only after the transcript is durable; a failed save remains recoverable.
          await stream.ack().then(() => {
            const checkpoint = stream.checkpoint();
            if (checkpoint?.settled) forgetPendingTurn(checkpoint.id);
          }).catch((error) => console.warn("Tur ack gönderilemedi:", error));
          if (sawDone && !sawError && !stoppedByUser) notifyAccepted();
        } catch (error) {
          persistenceFailed = true;
          console.warn("Sohbet kaydedilemedi:", error);
          updateTurn({ persistError: describeError(error) });
        }
        return { ok: sawDone && !sawError && !stoppedByUser && !persistenceFailed,
          ...(persistenceFailed ? { persistenceFailed: true } : {}) };
      } catch (error) {
        console.warn("Sohbet turu tamamlanamadı:", error);
        // The next save writes this item too, so it carries only a safe summary.
        if (visible()) {
          turnDispatch({ type: "event", id: crypto.randomUUID(), event: { type: "error", message: describeError(error) } });
        }
        restoreFailedPrompt();
        return { ok: false };
      } finally {
        // Anything still reserved here never became a session (no result, no provider id, failed save).
        dropReservation();
        persistence?.release();
        lifecycle.finishSend();
      }
    });
  }, [approvalModeRef, chatProjectId, dispatch, draftId, fork, forkWorkdir, loading, projects, attachTurn,
    env, sessionId, sessions]);

  const send = useCallback(async (...args: Parameters<typeof sendImpl>): Promise<ChatSendResult> => {
    // Browser previews have no native leases; keep their existing synchronous stream setup.
    if (!("__TAURI_INTERNALS__" in window)) return sendImpl(...args);
    let release: (() => Promise<void>) | undefined;
    try {
      release = await beginChatWindowTurnActivity(selectionKey(sessionId, draftId), args[4]?.queuedContinuation);
    } catch {
      args[3]();
      return { ok: false };
    }
    try { return await sendImpl(...args); }
    finally { await release().catch(() => {}); }
  }, [sendImpl, sessionId, draftId]);

  // Compacts the chat's context as a turn of its own (see ChatSendOptions.action).
  // A refusal before the turn starts (another send won the race, no provider session) gives back no prompt; it
  // comes back as a notice like the failures sendImpl reports itself.
  const compact = useCallback(async (): Promise<ChatSendResult> => {
    let refused = false;
    const result = await send("", null, null, () => { refused = true; return true; }, { action: "compact" });
    return refused && !result.ok && !result.notice ? { ...result, notice: COMPACT_FAILED_TEXT } : result;
  }, [send]);

  const stop = useCallback(() => {
    if (!sendingRef.current || stoppingRef.current || completedRef.current) return;
    const preflight = preflightRef.current;
    if (preflight) {
      generationRef.current += 1;
      preflight.stoppedByUser = true;
      stoppingRef.current = true;
      setStopping(true);
      setWaiting(false);
      preflight.controller.abort();
      return;
    }
    attachedTurnRef.current?.stop?.();
  }, []);

  const decideApproval = useCallback(async (approvalId: string, decision: ApprovalChoice) => {
    if (!approvalId || approvalPending.includes(approvalId)) return;
    const turn = attachedTurnRef.current;
    const approvalDispatch = (action: Parameters<typeof transcriptReducer>[1]) => {
      if (turn) dispatchChatTurn(turn, action);
      else dispatch(action);
    };
    if (turn) { turn.approvalPending = [...turn.approvalPending, approvalId]; publishChatTurn(turn); }
    else setApprovalPending((pending) => [...pending, approvalId]);
    try {
      await apiJson<void>("gateway", "POST", `/v1/harness/approvals/${encodeURIComponent(approvalId)}`, { decision },
        ...targetTail(turn?.env ?? (sessionId !== null ? targetOfSessionId(sessionId) : env)));
      approvalDispatch({ type: "approval", approvalId, decision });
    } catch (error) {
      const resolution: ApprovalDecision | undefined = error instanceof ApiError && error.status === 404
        ? "canceled" : undefined;
      if (!resolution) console.warn("Onay kararı gönderilemedi:", error);
      approvalDispatch({ type: "approval", approvalId, decision: resolution,
        error: resolution ? undefined : describeError(error) });
    } finally {
      if (turn) { turn.approvalPending = turn.approvalPending.filter((id) => id !== approvalId); publishChatTurn(turn); }
      else setApprovalPending((pending) => pending.filter((id) => id !== approvalId));
    }
  }, [approvalPending, dispatch, env, sessionId]);

  return { items: transcript.items, loading, loadFinished: loadFinishedRef.current,
    historyLoaded: historyLoadedRef.current,
    selectionReady: currentKeyRef.current === selectionKey(sessionId, draftId),
    sending, stopping, saving, waiting, turnStartedAt, compacting, targetLocked,
    // While compacting: the items the transcript had when the compaction began (see ManagedChatTurn).
    compactStartIds: compacting ? compactStartIds : undefined,
    // Whether this chat has a provider session a compaction could resume.
    hasCliSession: gatewayKeepsChat(cliSessionIdRef.current ?? rowRef.current?.cli_session_id),
    heartbeatSessionId,
    gatewaySessionId: attachedTurnRef.current?.key === selectionKey(sessionId, draftId)
      ? attachedTurnRef.current.gatewaySessionId
      : gatewaySession?.key === selectionKey(sessionId, draftId) ? gatewaySession.id : null,
    lockedTarget: targetLocked ? firstTurnRef.current?.target ?? null : null,
    lockedProject: targetLocked ? firstTurnRef.current?.project ?? null : null,
    persistError, approvalPending, sameConversationTransition,
    forkContextMode: forkContext?.key === selectionKey(sessionId, draftId) ? forkContext.mode : null,
    send, compact, stop, retryLoad, decideApproval, isQueueable, activeTurnInput };
}
