import { isQuestionApproval } from "@amadeus/chat-core/question";
import { ApiError, apiJson, apiStream, type ChatSession, type Project, type ApprovalMode } from "@/lib/api";
import { markChatTurnFinished } from "@/lib/chat-session-runtime";
import type { ChatTarget } from "@/components/app/model-picker";
import { transcriptReducer, type TranscriptState } from "@/lib/transcript";
import { bodylessTargetTail } from "@/lib/session-ref";
import { t } from "@amadeus/chat-core/i18n";

// A view subscribes to a turn; its lifetime never owns the request or final save.
const turns = new Map<string, ManagedChatTurn>();
const registryListeners = new Set<() => void>();
export interface ChatTurnSidebarStatus {
  awaitingApproval: boolean;
  // The gateway's id for this turn (and its session), once known: what lets another list recognise this window's own turn.
  turnId: string | null;
  gatewaySessionId: string | null;
}
let sidebarStatuses: ReadonlyMap<number, ChatTurnSidebarStatus> = new Map();
const sidebarListeners = new Set<() => void>();
export const getChatTurnSidebarStatuses = () => sidebarStatuses;
export function subscribeToChatTurnSidebar(listener: () => void): () => void {
  sidebarListeners.add(listener);
  return () => sidebarListeners.delete(listener);
}
// The oldest permission or question a turn waits on.
const waitingCard = (turn: ManagedChatTurn) => turn.transcript.items.find((item) =>
  item.kind === "approval" && !!item.approvalId && !item.decision);

// `chat` is null until the first turn of a new chat has been saved.
export interface WaitingTurn { approvalId: string; tool: string; question: boolean; chat: { id: number; title: string } | null }
let waitingTurns: readonly WaitingTurn[] = [];
const waitingListeners = new Set<(waiting: readonly WaitingTurn[]) => void>();
export function subscribeToWaitingTurns(listener: (waiting: readonly WaitingTurn[]) => void): () => void {
  waitingListeners.add(listener);
  return () => waitingListeners.delete(listener);
}
function publishWaitingTurns(): void {
  const next: WaitingTurn[] = [];
  for (const turn of turns.values()) {
    const card = turn.sending ? waitingCard(turn) : undefined;
    if (card) next.push({ approvalId: card.approvalId!, tool: card.tool ?? "", question: isQuestionApproval(card),
      chat: turn.row && { id: turn.row.id, title: turn.row.title } });
  }
  if (next.length === waitingTurns.length && next.every(({ approvalId }, index) => waitingTurns[index]!.approvalId === approvalId)) return;
  waitingTurns = next;
  for (const listener of waitingListeners) listener(next);
}

// Text deltas must not invalidate the sidebar's snapshot.
function publishSidebarStatuses(): void {
  publishWaitingTurns();
  const next = new Map<number, ChatTurnSidebarStatus>();
  for (const turn of turns.values()) {
    if (!turn.sending || !turn.row) continue;
    const awaitingApproval = waitingCard(turn) !== undefined;
    const previous = sidebarStatuses.get(turn.row.id);
    const turnId = turn.turnId ?? turn.stream?.checkpoint()?.id ?? null;
    const gatewaySessionId = turn.gatewaySessionId ?? null;
    next.set(turn.row.id, previous?.awaitingApproval === awaitingApproval && previous.turnId === turnId
      && previous.gatewaySessionId === gatewaySessionId ? previous : { awaitingApproval, turnId, gatewaySessionId });
  }
  if (next.size === sidebarStatuses.size && [...next].every(([id, status]) => sidebarStatuses.get(id) === status)) return;
  sidebarStatuses = next;
  for (const listener of sidebarListeners) listener();
}
let registryVersion = 0;
export const getChatTurnRegistryVersion = () => registryVersion;
export function subscribeToChatTurns(listener: () => void): () => void {
  registryListeners.add(listener);
  return () => registryListeners.delete(listener);
}
function registryChanged() {
  publishSidebarStatuses();
  registryVersion += 1;
  for (const listener of registryListeners) listener();
}
export interface FirstTurn {
  // The environment the chat starts in ("local", or a server id).
  env?: string;
  approvalMode?: ApprovalMode;
  prompt: string; target: ChatTarget; project: Project | null;
  parentSessionId?: number; adhocWorkdir?: string | null;
  chatProjectId?: number | null;
}
export interface ChatSendResult {
  ok: boolean;
  persistenceFailed?: boolean;
  preflightCanceled?: boolean;
  // Compact turns only: a short message for a compaction that failed without leaving anything in the transcript.
  notice?: string;
}
export interface ManagedChatTurn {
  completion?: Promise<ChatSendResult>;
  turnId?: string;
  approvalPending: string[];
  firstTurn?: FirstTurn | null;
  targetLocked?: boolean;
  // Where this turn runs: "local" or a server id.
  env?: string;
  key: string;
  transcript: TranscriptState;
  row: ChatSession | null;
  cliSessionId: string | null;
  gatewaySessionId: string | null;
  heartbeatSessionId: string | null;
  sending: boolean;
  stopping: boolean;
  saving: boolean;
  waiting: boolean;
  // When the turn began, in epoch ms: the moment its message was sent, or the gateway's start time for a turn this
  // window recovered. The waiting indicator counts from here, so it does not restart when a view re-attaches.
  startedAt: number;
  completed: boolean;
  // The provider is compacting the context: the whole of a compact turn, or the stretch of a normal turn between
  // a "compacting" event and its compact (or the turn's end).
  compacting?: boolean;
  // While compacting: the ids of the items the transcript had when the compaction began. Only an item added after
  // them can say the compaction is over (see turnWorkingLabel); an earlier turn's stopped or error is not its end.
  compactStartIds?: ReadonlySet<string>;
  // Set on a compact turn (which adds no user message): the ids of the items the chat had before it, so its
  // checkpoint anchors only on an item the turn added itself (see checkpointTurn).
  compactPriorIds?: ReadonlySet<string>;
  persistError: string | null;
  stream?: ReturnType<typeof openTurnStream>;
  stop?: () => void;
  listeners: Set<() => void>;
}
export function getManagedChatTurn(key: string): ManagedChatTurn | undefined { return turns.get(key); }
// Turns this process is still running, whatever key they are filed under: a first turn keeps its draft key until
// it has been saved and moved, so a lookup by `session:<id>` cannot see it.
const runningTurns = new Set<ManagedChatTurn>();
// Turns this process's own stream acked. A gateway listing taken before that ack can still show them. Only a listing
// racing a recent ack needs this, so the set keeps the newest ids and drops the oldest instead of growing for the
// window's whole life.
export const ACKED_TURN_LIMIT = 500;
const ackedTurnIds = new Set<string>();
export function rememberAckedTurn(turnId: string): void {
  ackedTurnIds.delete(turnId);
  ackedTurnIds.add(turnId);
  while (ackedTurnIds.size > ACKED_TURN_LIMIT) ackedTurnIds.delete(ackedTurnIds.values().next().value as string);
}
// Whether this process already owns the gateway turn: a send (or recovery) still streaming, saving or acking it, or
// an ack it already sent. Discovery leaves such a turn to its owner. Turns of other windows' processes and of an
// earlier run of the app are not here, so they stay recoverable.
export function chatTurnOwnedHere(turnId: string): boolean {
  if (ackedTurnIds.has(turnId)) return true;
  for (const turn of runningTurns) {
    if ((turn.turnId ?? turn.stream?.checkpoint()?.id) === turnId) return true;
  }
  return false;
}
export function createManagedChatTurn(key: string, transcript: TranscriptState, row: ChatSession | null,
  cliSessionId: string | null, heartbeatSessionId: string | null, startedAt = Date.now()): ManagedChatTurn {
  const turn: ManagedChatTurn = { key, transcript, row, cliSessionId, gatewaySessionId: null,
    heartbeatSessionId, sending: true, stopping: false, saving: false, waiting: true, startedAt,
    completed: false, persistError: null, approvalPending: [], listeners: new Set() };
  turns.set(key, turn);
  runningTurns.add(turn);
  registryChanged();
  return turn;
}
export function publishChatTurn(turn: ManagedChatTurn): void {
  publishSidebarStatuses();
  for (const listener of turn.listeners) listener();
}
export function dispatchChatTurn(turn: ManagedChatTurn, action: Parameters<typeof transcriptReducer>[1]): void {
  turn.transcript = transcriptReducer(turn.transcript, action);
  publishChatTurn(turn);
}
export function moveChatTurn(turn: ManagedChatTurn, sessionId: number): void {
  if (turns.get(turn.key) === turn) turns.delete(turn.key);
  turn.key = `session:${sessionId}`;
  turns.set(turn.key, turn);
  registryChanged();
}
export function finishChatTurn(turn: ManagedChatTurn): void {
  runningTurns.delete(turn);
  turn.sending = false;
  turn.saving = false;
  turn.stopping = false;
  turn.waiting = false;
  if (!turn.row && !turn.cliSessionId) {
    turn.firstTurn = null;
    turn.targetLocked = false;
    turn.heartbeatSessionId = null;
  }
  turn.completed ||= turn.stream?.checkpoint()?.settled ?? false;
  if (turn.row && turn.completed) markChatTurnFinished(turn.row.id, turn.listeners.size > 0);
  publishChatTurn(turn);
  // Keep failed saves reviewable on return. Successful turns are read through the
  // ordinary message loader, after its pending-write barrier has settled.
  if (!turn.persistError && turns.get(turn.key) === turn) turns.delete(turn.key);
  registryChanged();
}

// The completion task (including its saveMessages write and ack) belongs to the
// turn. Reattaching views share this task and can never start a second save.
export function runManagedChatTurn(turn: ManagedChatTurn, complete: () => Promise<ChatSendResult>): Promise<ChatSendResult> {
  if (!turn.completion) turn.completion = complete().finally(() => finishChatTurn(turn));
  return turn.completion;
}

// Four reconnects per subscription, with a finite exponential backoff. The first
// replay is immediate so transient transport loss does not visibly stall a turn.
export const TURN_RECONNECT_DELAYS_MS = [0, 250, 1000, 2000] as const;
function unavailableTurn(error: unknown): boolean {
  return error instanceof ApiError && (error.status === 404 || error.status === 410)
    || /HTTP (404|410)\b/.test(String(error));
}

// A turn the gateway refused because the chat already has one running (or its target changed).
export function turnConflict(error: unknown): boolean {
  return error instanceof ApiError && error.status === 409 || /HTTP 409\b/.test(String(error));
}

// Whether a turn is compacting once this event has arrived. A compact turn compacts until it ends.
export function compactingAfter(current: boolean, eventType: string, compactTurn: boolean): boolean {
  if (compactTurn) return eventType !== "done" && eventType !== "error";
  if (eventType === "compacting") return true;
  if (eventType === "compact" || eventType === "done" || eventType === "error") return false;
  return current;
}

// The turn's compaction fields once this event has arrived (see compactingAfter): a compaction that begins with it
// takes the transcript's item ids as they are now, before the event's own item.
export function compactionAfter(turn: Pick<ManagedChatTurn, "compacting" | "compactStartIds" | "transcript">,
  eventType: string, compactTurn: boolean): Pick<ManagedChatTurn, "compacting" | "compactStartIds"> {
  const compacting = compactingAfter(turn.compacting ?? false, eventType, compactTurn);
  if (!compacting) return { compacting, compactStartIds: undefined };
  return { compacting, compactStartIds: turn.compacting && turn.compactStartIds ? turn.compactStartIds
    : new Set(turn.transcript.items.map((item) => item.id)) };
}

// `target` is the server the chat lives on ("local", or omitted, is this Mac).
export function openTurnStream(body: unknown, onLine: (line: string, id?: string) => void,
  resume?: { turnId: string; after: number; settled?: boolean; finishedSeq?: number; terminalSeen?: boolean },
  target?: string) {
  const api = target && target !== "local" ? target : undefined;
  const streamTail: [] | [string] = api ? [api] : [];
  let turnId: string | null = resume?.turnId ?? null;
  let lastSeq = resume?.after ?? 0;
  let terminal = resume?.terminalSeen ?? false;
  let sawError = false;
  let finished = resume?.settled ?? false;
  let stopRequested = false;
  let cancelPromise: Promise<void> | null = null;
  let resolveHeaders!: () => void;
  const headers = new Promise<void>((resolve) => { resolveHeaders = resolve; });
  if (turnId) resolveHeaders();
  const receive = (line: string) => {
    let event: { seq?: number; type?: string };
    try { event = JSON.parse(line); } catch { onLine(line); return; }
    // A line that parses to no object (null, a number) is no event: skipped, instead of a crash on its fields.
    if (typeof event !== "object" || event === null) return;
    if (event.seq !== undefined) {
      if (event.seq <= lastSeq) return;
      lastSeq = event.seq;
    }
    if (event.type === "done") terminal = true;
    if (event.type === "error") sawError = true;
    onLine(line, turnId && event.seq !== undefined ? `turn:${turnId}:${event.seq}` : undefined);
  };
  const onHeaders = (id: string | null) => { if (id) turnId = id; resolveHeaders(); };
  const replay = () => apiStream("gateway", "GET",
    `/v1/chat/turns/${encodeURIComponent(turnId!)}/events?after=${lastSeq}`, null, receive, onHeaders, ...streamTail);
  let subscription = resume ? (finished ? null : replay())
    : apiStream("gateway", "POST", "/v1/chat/stream", body, receive, onHeaders, ...streamTail);
  const done = (async () => {
    let reconnects = 0;
    try {
      while (subscription) {
        let failure: unknown;
        try { await subscription.done; }
        catch (error) { failure = error; }
        if (terminal || (!failure && resume?.finishedSeq !== undefined && lastSeq >= resume.finishedSeq)) { finished = true; return; }
        if (failure && unavailableTurn(failure)) throw failure;
        // An error-only turn is confirmed finished by a successful empty replay.
        if (!failure && (sawError || stopRequested) && reconnects > 0) { finished = true; return; }
        if (!turnId || reconnects === TURN_RECONNECT_DELAYS_MS.length) {
          if (failure) throw failure;
          return;
        }
        const delay = TURN_RECONNECT_DELAYS_MS[reconnects++];
        if (delay) await new Promise((resolve) => setTimeout(resolve, delay));
        subscription = replay();
      }
    } finally { resolveHeaders(); }
  })();
  return {
    done,
    checkpoint: () => turnId ? { id: turnId, seq: lastSeq, settled: finished } : null,
    cancel: () => {
      stopRequested = true;
      if (!cancelPromise) cancelPromise = (async () => {
        await headers;
        if (!turnId) throw new Error(t("Tur kimliği alınamadı; durdurma gönderilemedi."));
        await apiJson("gateway", "POST", `/v1/chat/turns/${encodeURIComponent(turnId)}/cancel`, ...bodylessTargetTail(api));
      })();
      return cancelPromise;
    },
    ack: async () => {
      if (turnId && (terminal || finished || stopRequested)) {
        await apiJson("gateway", "POST", `/v1/chat/turns/${encodeURIComponent(turnId)}/ack`, ...bodylessTargetTail(api));
        rememberAckedTurn(turnId);
      }
    },
  };
}
