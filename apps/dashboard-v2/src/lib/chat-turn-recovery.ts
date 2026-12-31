import { beginChatWindowActivity, mayRecoverChatWindowScope } from "@/lib/chat-window-client";
import { ApiError, apiJson, type ChatSession } from "@/lib/api";
import { LOCAL_ENV } from "@/lib/connection-client";
import { apiTargetOf, bodylessTargetTail, targetOfSessionId } from "@/lib/session-ref";
import { rememberLoadedMessages } from "@/lib/chat-message-store";
import { describeError } from "@/lib/error-summary";
import { checkpointTurn, persistedTurn, readTurnCheckpoint } from "@/lib/chat-turn-checkpoint";
import { createChatSessionStreamLifecycle } from "@/lib/chat-session-runtime";
import { createManagedChatTurn, dispatchChatTurn, getManagedChatTurn, openTurnStream,
  publishChatTurn, runManagedChatTurn, finishChatTurn, compactionAfter, chatTurnOwnedHere,
  type ManagedChatTurn } from "@/lib/chat-turn-manager";
import { registerPendingPersistence, savedTranscripts } from "@/lib/chat-turn-persistence";
import { isStreamEventAllowed } from "@/lib/chat-stream-events";
import { publishChatGoalEvent } from "@/lib/chat-goal";
import { alertAgentNotice } from "@/lib/agent-notice-alerts";
import { emptyTranscript, fromWire, toWire, type StreamEvent, type TranscriptItem, type WireItem } from "@/lib/transcript";
import { journalConversationId } from "@/lib/chat-journal-ids";
import { RESUME_CLIENT_MESSAGE_ID, limitTurnIdOf, listServerResumes } from "@/lib/chat-resume-server";
import { AUTO_RESUME_INPUT_KEY } from "@/lib/usage-limit";
import { CONTINUE_PROMPT } from "@/lib/usage-limit-resume";
import { tKey } from "@amadeus/chat-core/i18n";

interface ActiveTurn {
  turn_id: string; session_id: string; cli_session_id: string; brand: string;
  state: string; last_seq: number;
  // When the gateway started the turn (RFC 3339).
  started_at?: string;
  conversation_id?: string;
  // Set only on a turn a server's gateway started itself to resume after a usage limit (VPS-2a): "continue" and
  // its opening message's fixed id (resume:<limit turn>). That message is in no event of the turn.
  auto_resume?: string; client_message_id?: string;
}

/** The opening message of a gateway's own resume turn, as the app writes it: the continue message, marked like the
 *  app's own resume ("Otomatik devam"), under the id the gateway gave it. Null for every other turn. */
export function serverResumeOpener(info: Pick<ActiveTurn, "auto_resume" | "client_message_id">): TranscriptItem | null {
  if (info.auto_resume !== "continue" || !info.client_message_id || !RESUME_CLIENT_MESSAGE_ID.test(info.client_message_id)) return null;
  return { id: info.client_message_id, kind: "user", text: CONTINUE_PROMPT, input: { [AUTO_RESUME_INPUT_KEY]: "continue" } };
}

/** The opening message of a gateway's wakeup turn (ScheduleWakeup, H7.2c), as the journal writes it: marked so the app
 *  labels it "Zamanlanmış uyandırma", under the id the gateway gave it (wakeup:<id>). The reason is not in the listing,
 *  so the line is the label alone. Null for every other turn. */
export function wakeupOpener(info: Pick<ActiveTurn, "auto_resume" | "client_message_id">): TranscriptItem | null {
  if (info.auto_resume === "subagent_result") return subagentResultOpener(info.client_message_id);
  if (info.auto_resume !== "wakeup" || !info.client_message_id || !WAKEUP_CLIENT_MESSAGE_ID.test(info.client_message_id)) return null;
  return { id: info.client_message_id, kind: "user", text: tKey("Zamanlanmış uyandırma"), input: { [AUTO_RESUME_INPUT_KEY]: "wakeup" } };
}
const WAKEUP_CLIENT_MESSAGE_ID = /^wakeup:[0-9a-f]{1,32}$/;

/** The opening line of the turn a sub-agent's result woke the chat with (H6.1d, subagent-wake:<id>): the label alone,
 *  as the journal's own line reads "Yardımcı bot sonucu: <agents>". It carries no input marker: the transcript shows the
 *  text and no extra caption (a kind the app does not know is drawn as the plain line it is). */
function subagentResultOpener(clientMessageId: string | undefined): TranscriptItem | null {
  if (!clientMessageId || !SUBAGENT_WAKE_CLIENT_MESSAGE_ID.test(clientMessageId)) return null;
  return { id: clientMessageId, kind: "user", text: tKey("Yardımcı bot sonucu") };
}
const SUBAGENT_WAKE_CLIENT_MESSAGE_ID = /^subagent-wake:[0-9a-f]{1,32}$/;

/** items with the opener in its place: once (an id already there is left alone: a second recovery, another window, a
 *  saved copy), before the turn's first item when some are saved already, else at the end (under the limit error). */
export function withServerResumeOpener(items: TranscriptItem[], opener: TranscriptItem, turnId: string): TranscriptItem[] {
  if (items.some((item) => item.id === opener.id)) return items;
  const first = items.findIndex((item) => item.id.startsWith(`turn:${turnId}:`));
  return first < 0 ? [...items, opener] : [...items.slice(0, first), opener, ...items.slice(first)];
}
/** A resume turn marked "continue" whose opening message id is missing or not valid: the id is taken back from the
 *  gateway's intent that sent it (fired_turn_id). Only exactly one intent naming the turn counts, and only when its
 *  message id is the one of its own limit (resume:<limit_turn_id>, a valid turn id); none, several or a mismatch (a
 *  malformed listing) give null, and the turn is then left for a later try. */
async function serverResumeIdOf(target: string, info: ActiveTurn): Promise<string | null> {
  if (target === LOCAL_ENV) return null;
  try {
    const sent = (await listServerResumes(target)).filter((resume) => resume.firedTurnId === info.turn_id);
    if (sent.length !== 1) return null;
    const { clientMessageId, limitTurnId } = sent[0]!;
    return clientMessageId === `resume:${limitTurnId}` && RESUME_CLIENT_MESSAGE_ID.test(clientMessageId) ? clientMessageId : null;
  } catch {
    return null;
  }
}

/** Whether a chat's saved messages hold the limit turn a resume id names (resume:<limit turn>), found the way the
 *  limit card finds it (limitTurnIdOf: the item's turn id, else its turn checkpoint). */
export function holdsLimitTurn(messages: WireItem[], clientMessageId: string): boolean {
  const limitTurnId = clientMessageId.slice("resume:".length);
  return messages.some((item) => limitTurnIdOf({ item: { id: item.id ?? "" }, user: { input: item.input } }) === limitTurnId);
}

const UNREADABLE_ERROR = tKey("Tur bir hatayla bitti; hata metni okunamadı.");

/** A recovered line as an event the reducer can take: an object with a string type, an error's message a string.
 *  Null for anything else (skipped). The live stream path is left as it is. */
export function recoveredEvent(line: string): StreamEvent | null {
  let raw: unknown;
  try { raw = JSON.parse(line); } catch { return null; }
  if (typeof raw !== "object" || raw === null || Array.isArray(raw)) return null;
  const event = raw as StreamEvent & { message?: unknown };
  if (typeof event.type !== "string") return null;
  if (event.type === "error" && event.message !== undefined && typeof event.message !== "string") {
    return { ...event, message: UNREADABLE_ERROR } as StreamEvent;
  }
  return event;
}

// sessionId is the shell id (session-ref), so it already says which server's chat it is.
interface PendingTurn { sessionId: number; messages: WireItem[] }
const pendingKey = (id: string) => `amadeus.v2.pendingTurn:${id}`;
// This snapshot also retains an optimistic prompt that has not reached the backend
// yet. Cursor and transcript are one atomic value; quota failure never advances it.
export function rememberPendingTurn(turn: ManagedChatTurn): void {
  const checkpoint = turn.stream?.checkpoint();
  if (!turn.row || !checkpoint) return;
  if (checkpoint.seq > 0) turn.transcript = checkpointTurn(turn.transcript,
    { ...checkpoint, sessionId: turn.gatewaySessionId ?? undefined }, turn.compactPriorIds);
  try { localStorage.setItem(pendingKey(checkpoint.id), JSON.stringify({
    sessionId: turn.row.id, messages: toWire(turn.transcript.items),
  })); } catch { /* Gateway replay and the backend checkpoint remain available. */ }
}
export function forgetPendingTurn(turnId: string): void {
  try { localStorage.removeItem(pendingKey(turnId)); } catch { /* Optional recovery cache. */ }
}
function pendingTurn(turnId: string): PendingTurn | null {
  try {
    const value = JSON.parse(localStorage.getItem(pendingKey(turnId)) ?? "null") as PendingTurn | null;
    return value && Number.isSafeInteger(value.sessionId) && Array.isArray(value.messages) ? value : null;
  } catch { return null; }
}

let discovery: Promise<void> | undefined;
const recovered = new Set<string>();
// Refreshes may retry a failed read, but cannot turn a permanent backend failure
// into a busy loop. The initial attempt gets at most three delayed retries.
const RECOVERY_RETRY_DELAYS_MS = [250, 1000, 2000] as const;
const recoveryFailures = new Map<string, { attempts: number; retryAt: number }>();
function recoveryFailed(turnId: string): void {
  const attempts = (recoveryFailures.get(turnId)?.attempts ?? 0) + 1;
  const delay = RECOVERY_RETRY_DELAYS_MS[attempts - 1];
  recoveryFailures.set(turnId, { attempts, retryAt: delay === undefined ? Infinity : Date.now() + delay });
}
// Each server's gateway holds its own in-flight turns, and a session id (shell
// id) names a chat on exactly one of them. A server that does not answer is
// skipped; the next refresh tries it again.
export function recoverChatTurns(sessions: ChatSession[]): Promise<void> {
  if (discovery) return discovery;
  discovery = (async () => {
    const targets = new Set<string>([LOCAL_ENV, ...sessions.map((row) => targetOfSessionId(row.id))]);
    for (const target of targets) {
      const own = sessions.filter((row) => targetOfSessionId(row.id) === target);
      try { await recoverTarget(target, own, sessions); } catch { /* retried on the next refresh */ }
    }
  })().finally(() => { discovery = undefined; });
  return discovery;
}

async function recoverTarget(target: string, sessions: ChatSession[], allSessions: ChatSession[]): Promise<void> {
  {
    const active = await apiJson<ActiveTurn[]>("gateway", "GET", "/v1/chat/turns?active=1", ...bodylessTargetTail(target));
    for (let info of active ?? []) {
      if (recovered.has(info.turn_id) || Date.now() < (recoveryFailures.get(info.turn_id)?.retryAt ?? 0)) continue;
      // This process's own send saves and acks its turn; a second writer would race it (a first turn is still under
      // its draft key until it has been moved, so the session lookup below cannot see it).
      if (chatTurnOwnedHere(info.turn_id)) continue;
      try {
        // A gateway's own resume turn whose opening message id did not come: never completed as an ordinary turn
        // (the "Otomatik devam" message would be lost and the turn acked). Its id comes back from the intent, or the
        // turn waits for a later try (not recovered, not acked).
        if (info.auto_resume === "continue" && !serverResumeOpener(info)) {
          const id = await serverResumeIdOf(target, info);
          if (!id) continue;
          info = { ...info, client_message_id: id };
        }
        const stored = pendingTurn(info.turn_id);
        // A record written for another server's chat names a shell id that is
        // not in this server's list: it only counts when it is one of its chats.
        const pending = stored && sessions.some((row) => row.id === stored.sessionId) ? stored : null;
        // One read per chat for this turn's identification below.
        const read = new Map<number, Promise<WireItem[]>>();
        const messagesOf = (id: number) => {
          let messages = read.get(id);
          if (!messages) {
            messages = apiJson<WireItem[]>("backend", "GET", `/chat/sessions/${id}/messages`).then((value) => value ?? []);
            read.set(id, messages);
          }
          return messages;
        };
        const resumeId = serverResumeOpener(info) ? info.client_message_id! : null;
        // A gateway's own resume turn names its chat by the conversation id the limited turn was sent with; that chat
        // counts only when its transcript holds the limit turn the resume names. Else the usual identification below.
        let byConversation = !pending && resumeId && info.conversation_id
          ? sessions.filter((row) => journalConversationId(row.id) === info.conversation_id) : [];
        if (byConversation.length === 1 && !holdsLimitTurn(await messagesOf(byConversation[0]!.id), resumeId!)) byConversation = [];
        let matches = byConversation.length === 1 ? byConversation : sessions.filter((row) => pending ? row.id === pending.sessionId
          : info.cli_session_id && row.cli_session_id === info.cli_session_id && row.brand === info.brand);
        if (!pending && matches.length !== 1) {
          const candidates = matches.length ? matches : sessions.filter((row) => row.brand === info.brand);
          const identified = await Promise.all(candidates.map(async (row) => {
            const messages = await messagesOf(row.id);
            return messages.some((item) => readTurnCheckpoint(item.input)?.id === info.turn_id
              || readTurnCheckpoint(item.input)?.sessionId === info.session_id
              || item.id?.startsWith(`turn:${info.turn_id}:`)) ? row : null;
          }));
          matches = identified.filter((row): row is ChatSession => row !== null);
        }
        // Never guess between forks sharing a provider id, or resurrect deleted chats.
        if (matches.length !== 1) continue;
        const row = matches[0];
        // A gateway's own resume turn is written only to a chat whose transcript holds its limit turn, however the
        // chat was found (conversation id, provider session, checkpoint, this device's cache). Else nothing is
        // written or acked; a later refresh tries again.
        if (resumeId && !holdsLimitTurn(await messagesOf(row.id), resumeId)) continue;
        if (!await mayRecoverChatWindowScope(`session:${row.id}`)) continue;
        // The lookups above wait on the backend and the window owner; the sender may have acked meanwhile.
        if (chatTurnOwnedHere(info.turn_id)) continue;
        const existing = getManagedChatTurn(`session:${row.id}`);
        if (existing) {
          // Serialize multiple unacked turns for one conversation through the same
          // transcript writer, while other conversations recover independently.
          if (existing.completion && !existing.persistError) {
            void existing.completion.then(() => recoverChatTurns(allSessions)).catch(() => {});
          }
          continue;
        }
        const startedAt = info.started_at ? Date.parse(info.started_at) : Number.NaN;
        const turn = createManagedChatTurn(`session:${row.id}`, emptyTranscript, row,
          info.cli_session_id || row.cli_session_id, null, Number.isFinite(startedAt) ? startedAt : undefined);
        turn.turnId = info.turn_id;
        turn.env = target;
        turn.gatewaySessionId = info.session_id;
        // Discovery registers every turn without waiting for another live stream.
        void (async () => {
          let release: (() => Promise<void>) | undefined;
          try {
            release = await beginChatWindowActivity(`session:${row.id}`);
            await recoverTurn(turn, info, pending);
          } catch { finishChatTurn(turn); }
          finally { await release?.().catch(() => {}); }
        })();
      } catch {
        // Identity lookup reads can fail before a managed turn exists, too.
        recoveryFailed(info.turn_id);
      }
    }
  }
}

async function recoverTurn(turn: ManagedChatTurn, info: ActiveTurn, pending: PendingTurn | null): Promise<void> {
  const row = turn.row!;
  const persistence = registerPendingPersistence(row.id);
  const lifecycle = createChatSessionStreamLifecycle(turn);
  lifecycle.trackSession(row.id);
  let loaded = false;
  const result = await runManagedChatTurn(turn, async () => {
    try {
      const stored = await apiJson<WireItem[]>("backend", "GET", `/chat/sessions/${row.id}/messages`);
      loaded = true;
      rememberLoadedMessages(savedTranscripts, row.id, stored);
      const durable = persistedTurn(stored, info.turn_id);
      const cached = pending ? persistedTurn(pending.messages, info.turn_id) : null;
      const useCache = !durable.settled && cached && cached.seq >= durable.seq;
      let messages = useCache ? pending!.messages : stored;
      const savedCursor = useCache ? cached! : durable;
      // Older snapshots advanced past approval requests without retaining cards.
      // Replay those snapshots from zero to recover any still-unanswered request.
      const cursor = savedCursor.seq && !savedCursor.settled && !savedCursor.pendingApprovals
        ? { ...savedCursor, seq: 0 } : savedCursor;
      if (!cursor.seq && !cursor.settled) {
        // Old Phase 2 partials lack a cursor for coalesced deltas. Replay that
        // turn from zero, retaining the original if reattach cannot start.
        messages = messages.filter((item) => !item.id?.startsWith(`turn:${info.turn_id}:`));
      }
      const original = useCache ? pending!.messages : stored;
      const restored = fromWire(messages);
      for (const { index, item } of cursor.pendingApprovals ?? []) {
        if (item.kind === "approval" && item.approvalId && !item.decision
          && !restored.some((existing) => existing.id === item.id)) restored.splice(index, 0, item);
      }
      const opener = serverResumeOpener(info) ?? wakeupOpener(info);
      turn.transcript = { ...emptyTranscript, items: opener ? withServerResumeOpener(restored, opener, info.turn_id) : restored };
      const tail = turn.transcript.items.at(-1);
      if (cursor.seq && tail?.id.startsWith(`turn:${info.turn_id}:`)) {
        if (tail.kind === "text") turn.transcript.openTextId = tail.id;
        if (tail.kind === "thinking") turn.transcript.openThinkingId = tail.id;
      }
      publishChatTurn(turn);
      let sawError = messages.some((item) => item.kind === "error" && item.id?.startsWith(`turn:${info.turn_id}:`));
      const stream = openTurnStream(null, (line, id) => {
        const event = recoveredEvent(line);
        if (!event || !isStreamEventAllowed(event.type)) return;
        if (event.cli_session_id) turn.cliSessionId = event.cli_session_id;
        if (event.type === "error") sawError = true;
        turn.waiting = event.type === "waiting_account";
        Object.assign(turn, compactionAfter(turn, event.type, false));
        dispatchChatTurn(turn, { type: "event", id: id ?? crypto.randomUUID(), event });
        // A recovered turn (a goal turn the gateway started, H7.1c) brings the chat's goal changes to its goal card.
        publishChatGoalEvent(event);
        // Up to last_seq the turn was already there when it was found: its replay is history, only what follows is live.
        if (event.seq !== undefined && event.seq > info.last_seq) alertAgentNotice(event, row.title, row.id);
        rememberPendingTurn(turn);
      }, { turnId: info.turn_id, after: cursor.seq, settled: cursor.settled,
        terminalSeen: messages.some((item) => item.kind === "done" && item.id?.startsWith(`turn:${info.turn_id}:`)),
        ...(info.state !== "running" ? { finishedSeq: info.last_seq } : {}) },
      apiTargetOf(targetOfSessionId(row.id)));
      turn.stream = stream;
      turn.stop = () => {
        if (turn.stopping || turn.completed) return;
        turn.stopping = true;
        dispatchChatTurn(turn, { type: "event", id: crypto.randomUUID(), event: { type: "user_stopped" } });
        publishChatTurn(turn);
        void stream.cancel().catch((error) => {
          console.warn("Kurtarılan tur durdurulamadı:", error);
          turn.persistError = describeError(error);
          publishChatTurn(turn);
        });
      };
      let failure: unknown;
      try { await stream.done; } catch (error) {
        failure = error;
        console.warn("Kurtarılan turun akışı koptu:", error);
      }
      const checkpoint = stream.checkpoint()!;
      turn.completed = checkpoint.settled;
      if (!checkpoint.settled) {
        if (!cursor.seq) {
          // A replay can expire after delivering only part of an old, cursorless
          // snapshot. Keep the longer original deltas and completed tool output.
          const replayed = new Map(turn.transcript.items.map((item) => [item.id, item]));
          const retained = fromWire(original).map((item) => {
            const next = replayed.get(item.id);
            replayed.delete(item.id);
            if (!next) return item;
            return { ...item, ...next,
              text: (item.text?.length ?? 0) > (next.text?.length ?? 0) ? item.text : next.text,
              output: next.output ?? item.output };
          });
          turn.transcript = { ...emptyTranscript, items: [...retained, ...replayed.values()] };
          if (original.some((item) => item.id?.startsWith(`turn:${info.turn_id}:`))) {
            checkpoint.seq = 0;
            forgetPendingTurn(info.turn_id);
          }
        }
        // The item is shown and saved, so it carries only a safe summary of the caught failure.
        if (!sawError && !turn.stopping) dispatchChatTurn(turn, { type: "event", id: crypto.randomUUID(), event: {
          type: "error", message: failure ? describeError(failure) : tKey("Yanıt tamamlanmadan akış kapandı."),
        } });
      }
      // A saved terminal result only needs its missing ack; never write it twice. A terminal result only this
      // device's cache holds is not saved yet: write it before the ack below lets the cache go.
      if (!durable.settled) {
        turn.transcript = checkpointTurn(turn.transcript, { ...checkpoint, sessionId: info.session_id });
        turn.saving = true;
        publishChatTurn(turn);
        await lifecycle.trackPersistence(persistence.save(toWire(turn.transcript.items)));
      }
      if (checkpoint.settled) {
        // The transcript is durable here (saved above, or read back settled). A gateway that no longer has the turn
        // was already acked: a chat's first turn reloads the chat list, and so runs discovery, while it saves, and
        // that listing can still show the turn after the sender acked and released it. Not a failed save.
        await stream.ack().catch((error: unknown) => {
          if (!(error instanceof ApiError && (error.status === 404 || error.status === 410))) throw error;
        });
        forgetPendingTurn(info.turn_id);
        recovered.add(info.turn_id);
        recoveryFailures.delete(info.turn_id);
      }
      return { ok: checkpoint.settled && !sawError };
    } catch (error) {
      // No transcript was loaded or written yet. Release this empty manager so
      // the next eligible refresh can retry instead of retaining a failed save.
      if (!loaded) return { ok: false };
      console.warn("Kurtarılan tur kaydedilemedi:", error);
      turn.persistError = describeError(error);
      publishChatTurn(turn);
      return { ok: false, persistenceFailed: true };
    } finally {
      persistence.release();
      lifecycle.markDone();
      lifecycle.finishSend();
    }
  });
  if (!result.ok && !recovered.has(info.turn_id)) recoveryFailed(info.turn_id);
}
