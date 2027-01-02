import { emptyTranscript, GATEWAY_TURN_ID, pendingAutomationResults, withAutomationResults, transcriptReducer, turnItemId, type AttachmentMetadata, type StreamEvent, type TranscriptItem, type TranscriptState } from '@amadeus/chat-core';
import type { ApprovalMode, MobileConnectionConfig } from '../domain/entities.ts';
import { ApprovalGoneError } from '../domain/errors.ts';
import type { ApprovalAnswerOptions, ApprovalDecisionChoice, ChatStreamEvent, ChatTransport, ChatTurnRequest, ChatTurnStream, QuestionReplyBody } from '../domain/chat-transport.ts';

// `input` marks the user item (and so the stored message): a resume the person sent from a limit card carries
// { auto_resume: "continue" | "resend" }, which also keeps auto_resume false on its request (no chain).
export interface QueuedPrompt { text: string; skillIds: string[]; attachments: AttachmentMetadata[]; input?: Record<string, unknown> }

/** The opening message of a server's resume turn (chat-core serverResumeOpenerItem). */
export interface ResumeOpener { id: string; text: string; input: Record<string, unknown> }

export interface ChatSessionState {
  transcript: TranscriptState;
  streaming: boolean;
  queue: QueuedPrompt[];
  // Set when saving the chat to the backend failed; the transcript on screen is still intact.
  persistError: string | null;
  // The running turn was started elsewhere and is only looked on at (attach with `watch`).
  watching?: boolean;
  // The CLI session the chat runs in, once it has one; its sub-agents are read by it.
  cliSessionId?: string;
}

/** `openTurn`: the turn just began and goes on; only what stands before its answer is handed over. */
export interface ChatSettled { items: TranscriptItem[]; cliSessionId?: string; openTurn?: string }

interface ChatSessionOptions {
  transport: ChatTransport;
  getConfig: () => MobileConnectionConfig | null;
  // Defaults are sent on every turn; per-turn fields (prompt, cli_session_id) are added here.
  request?: Omit<ChatTurnRequest, 'prompt' | 'cli_session_id'>;
  // Asked when each turn starts (the switch may change between turns); true adds `plan_mode: true`, false adds nothing.
  planMode?: () => boolean;
  // Asked when each turn starts: how much the bot may do without asking.
  approvalMode?: () => ApprovalMode;
  // Asked when each turn starts: the chat's conversation id (chat-<number on the backend>) once it has a stored row.
  // With it the turn carries conversation_id and client_message_id (the user item's own id); without it neither.
  conversationId?: () => string | undefined;
  // Asked when each turn starts: a boolean is sent as auto_resume (the server owns automatic resume); undefined sends
  // nothing (a server without the capability, or not known yet).
  autoResume?: () => boolean | undefined;
  // The gateway accepted an answer (not for "gone" or a failed send). Desktop plan-approval-card.tsx:65 closes
  // the chat's plan mode from the same spot; the caller decides from `tool` whether this was a plan card.
  onDecisionSent?: (sent: { tool: string | undefined; decision: ApprovalDecisionChoice }) => void;
  // A stored chat: its loaded transcript and the CLI session its next turn resumes.
  initialItems?: TranscriptItem[];
  cliSessionId?: string;
  // Called whenever a turn ends (finished, failed or stopped) so the chat can be stored, and once as a turn begins:
  // the question is then kept (and a new chat has its row) even if the app goes away before the answer is in.
  persist?: (settled: ChatSettled) => Promise<void>;
  // Every live event of a running turn, before it reaches the transcript (used for notifications while backgrounded).
  onEvent?: (event: ChatStreamEvent) => void;
  // Once per turn, at the first event the gateway accepted (anything but `error` and `waiting_account`), like desktop
  // use-chat-session.ts:~580. A resumed stream does not repeat it.
  onTurnAccepted?: () => void;
  // A turn followed with `watch` ended, or was stopped here; whoever started it is storing it.
  onWatchedEnd?: (turnId: string) => void;
  onStateChange?: (state: ChatSessionState) => void;
  // Files of queued messages that were dropped without being sent (stop, a failed turn, leaving the chat).
  discardAttachments?: (attachments: AttachmentMetadata[]) => void;
  newId?: () => string;
  sleep?: (ms: number) => Promise<void>;
}

export interface ChatSession {
  getState(): ChatSessionState;
  subscribe(listener: () => void): () => void;
  // Sends now when idle, otherwise queues the prompt behind the running turn.
  // `skillIds` and `attachments` (already uploaded) ride along with this turn only.
  send(prompt: string, skillIds?: string[], attachments?: AttachmentMetadata[], options?: { input?: Record<string, unknown> }): void;
  // Follows a turn the server started by itself (an automatic resume): its opening message goes at the end of the
  // transcript under the gateway's id, then the turn's events from the start, like a turn of this session (approvals).
  // Stored when it ends (done, a terminal error or the person's stop), then acknowledged to the gateway. The phone only
  // watches it: only stop() (the person's Durdur, also while the first read is still opening) cancels it on the
  // gateway; detachWatched() and reset() leave it running there. Resolves once the first read is answered: true when the turn
  // was taken over (its stream opened, or the person stopped it), false when refused (a turn streams, the opener is
  // already in the transcript, no pairing), when that first read failed or got no answer within
  // ATTACH_FIRST_READ_TIMEOUT_MS, or when the chat was left (detachWatched, reset) before it: the transcript is then as it
  // was (nothing stored), and the caller may try again. A connection lost later stores nothing either and never
  // stops the turn.
  // Without an opener it is this phone's own turn, found again after the app went away: its question is stored already.
  // Such a turn is no longer "only watched": leaving the chat or the app does not let go of it. `ack: false` when
  // another client is writing the same turn and will acknowledge it itself.
  // `watch`: a turn another client started, and stores and acknowledges: here it is only shown (left like a server's
  // turn), and onWatchedEnd says when it is over.
  attach(turnId: string, opener: ResumeOpener | null, options?: { ack?: boolean; watch?: boolean }): Promise<boolean>;
  // This session started the turn, or followed it to its end: there is nothing of it left to look on at.
  hasRun(turnId: string): boolean;
  // Puts reloaded items on screen (the stored transcript) without touching the CLI session. Refused while a turn streams.
  replaceItems(items: TranscriptItem[]): boolean;
  // The person's Durdur: aborts the running turn (closing the stream cancels it on the gateway, a server's turn
  // followed by attach() too), stores it as stopped and drops the queue.
  stop(): void;
  // Leaving the chat, or the app. This session's own turn goes on (false). A server's turn followed by attach() is let
  // go (true): no cancel, nothing stored or acknowledged, its copy taken off the screen (the transcript goes back to how
  // it was before attach), so the next recovery brings it in once.
  detachWatched(): boolean;
  // Answers an approval card; the card shows the decision, or the failure so it can be tried again.
  // `answer.mode` (approved plan) and `answer.message` (rejected plan) ride along with the decision.
  decide(approvalId: string, decision: ApprovalDecisionChoice, answer?: ApprovalAnswerOptions): Promise<void>;
  // Answers the model's question card (AskUserQuestion, H2.9b).
  answer(approvalId: string, body: QuestionReplyBody): Promise<void>;
  // A server's turn followed by attach() is let go as by detachWatched() (not cancelled); this session's own turn is cancelled.
  reset(items?: TranscriptItem[]): void;
}

// Hermes has no Web Crypto; ids only key list rows locally, so uniqueness within a session is enough.
let idCounter = 0;
const defaultId = () => `${Date.now().toString(36)}-${(idCounter++).toString(36)}-${Math.random().toString(36).slice(2, 8)}`;

const RESUME_DELAYS_MS = [1_000, 2_000, 4_000];
// A phone without a connection tries for as long as it takes: the turn goes on at the gateway meanwhile.
const OFFLINE_DELAYS_MS = [1_000, 2_000, 4_000, 8_000, 15_000, 30_000];
// A turn may still move to another account, and so to another CLI session, until its first content.
const BEFORE_CONTENT = new Set(['session', 'error', 'waiting_account', 'account_switch']);
// Answers that more tries do not change: not paired any more, or the gateway no longer knows the turn.
const FINAL_STATUS = new Set([401, 403, 404, 410]);
// attach(): how long the server turn's first read may stay unanswered before it is given up (and may be tried again).
export const ATTACH_FIRST_READ_TIMEOUT_MS = 15_000;
// A new chat: how long the queued turn waits for the first turn's save to create the chat's row (see finish).
export const NEW_ROW_WAIT_MS = 10_000;

// Application-layer use case: owns one conversation's transcript while turns
// stream in. The reducer is chat-core's, shared with the desktop client.
export function createChatSession(options: ChatSessionOptions): ChatSession {
  const newId = options.newId ?? defaultId;
  const sleep = options.sleep ?? ((ms: number) => new Promise<void>((resolve) => setTimeout(resolve, ms)));
  const listeners = new Set<() => void>();
  let state: ChatSessionState = { transcript: { ...emptyTranscript, items: options.initialItems ?? [] }, streaming: false, queue: [], persistError: null,
    cliSessionId: options.cliSessionId || undefined };
  let controller: AbortController | null = null;
  // The config is kept with the id so a cancel goes to the server that started the turn, even after re-pairing.
  let streamOpen = false;
  let turn: { id: string; config: MobileConnectionConfig } | undefined;
  // The server's turn being followed by attach(): acknowledged once it is stored. `before` is the transcript ahead of
  // its opener, put back when the chat is left (detachWatched, reset) or the first read gets no answer.
  let attachedTurn: { id: string; config: MobileConnectionConfig; before: TranscriptState; own: boolean; ack: boolean; watch: boolean } | undefined;
  // Gives up attach()'s first read while it is unanswered (a stop, a detach, a reset, the timeout): the read is raced
  // against this, so attach() and its worker settle even when the read never answers.
  let pendingOpen: ((taken: boolean) => void) | undefined;
  const answerOpen = (taken: boolean) => { const open = pendingOpen; pendingOpen = undefined; open?.(taken); };
  // The session's short-lived timers (the first read's timeout, a new chat's wait for its row): cleared on every way
  // out (stop, detach, reset) and when what they wait for answers first.
  let openTimer: ReturnType<typeof setTimeout> | undefined;
  let holdTimer: ReturnType<typeof setTimeout> | undefined;
  const clearTimers = () => {
    if (openTimer !== undefined) clearTimeout(openTimer);
    if (holdTimer !== undefined) clearTimeout(holdTimer);
    openTimer = undefined;
    holdTimer = undefined;
  };
  // A stream answered after its read was given up: nobody reads it, so it is closed.
  const closeStream = (stream: ChatTurnStream) => {
    try { void Promise.resolve(stream.events[Symbol.asyncIterator]().return?.()).catch(() => {}); } catch { /* already closed */ }
  };
  const run = new Set<string>();
  let cliSessionId: string | undefined = options.cliSessionId || undefined;
  let generation = 0;
  // Automation results that went out with a request that was refused (not accepted), so the model has not seen them.
  let undelivered: TranscriptItem[] = [];
  // A finished turn's save is creating the chat's row; the queued turn waits for it (see finish).
  let holding = false;

  const set = (next: Partial<ChatSessionState>) => {
    state = { ...state, ...next };
    options.onStateChange?.(state);
    listeners.forEach((listener) => listener());
  };
  const dispatch = (action: Parameters<typeof transcriptReducer>[1]) =>
    set({ transcript: transcriptReducer(state.transcript, action) });
  // Queued messages that will never be sent: their uploaded files are given back.
  const discardQueued = (entries: QueuedPrompt[]) => {
    const files = entries.flatMap((entry) => entry.attachments);
    if (files.length > 0) options.discardAttachments?.(files);
  };
  const fail = (message: string) => dispatch({ type: 'event', id: newId(), event: { type: 'error', message } });

  // Best effort: the user already moved on, so a failed cancel has nowhere to be shown.
  const cancelTurn = (config: MobileConnectionConfig, id: string | undefined) =>
    id ? options.transport.cancel(config, id).catch(() => {}) : Promise.resolve();

  // Right after a stop the gateway may still be winding down the previous turn of this conversation and answers 409.
  async function startWithConflictRetry(config: MobileConnectionConfig, request: ChatTurnRequest, signal: AbortSignal, stale: () => boolean) {
    for (let attempt = 0; ; attempt++) {
      try { return await options.transport.start(config, request, signal); }
      catch (error) {
        const conflict = error instanceof Error && error.name === 'ChatConflictError';
        if (!conflict || attempt >= RESUME_DELAYS_MS.length || signal.aborted || stale()) throw error;
        await sleep(RESUME_DELAYS_MS[attempt]!);
        if (stale()) throw error;
      }
    }
  }

  // Stores the transcript; resolves whether that worked (never rejects).
  function settle(): Promise<boolean> {
    const persist = options.persist;
    if (!persist) return Promise.resolve(false);
    const mine = generation;
    return persist({ items: state.transcript.items, cliSessionId }).then(
      () => { if (mine === generation && state.persistError) set({ persistError: null }); return true; },
      (error: unknown) => {
        if (mine === generation) set({ persistError: error instanceof Error ? error.message : 'Sohbet kaydedilemedi.' });
        return false;
      },
    );
  }

  // A live item of a gateway turn is keyed turn:<turn id>:<seq>, as on the desktop: a limit card finds the limit's
  // turn by it, and a client recovering the same turn later writes the same ids (no second copy).
  const eventId = (turnId: string | undefined, event: ChatStreamEvent) =>
    turnId && GATEWAY_TURN_ID.test(turnId) && typeof event.seq === 'number' && Number.isSafeInteger(event.seq)
      ? turnItemId(turnId, event.seq) : newId();

  // Reads a turn's stream to its end, resuming a dropped connection from the last event. Null when this turn was
  // superseded (stop, reset). `watched`: a turn the server started; giving up never cancels it. `onOpen`: the turn's
  // first content is in and the chat has its CLI identity.
  async function follow(mine: number, abort: AbortController, config: MobileConnectionConfig, first: ChatTurnStream,
    watched: boolean, onOpen?: () => void): Promise<{ succeeded: boolean; ended: boolean; clean: boolean } | null> {
    let stream = first;
    let ended = false;
    let succeeded = false;
    let lastSeq = 0;
    let retries = 0;
    let offline = 0;
    let accepted = onOpen === undefined;
    let opened = accepted;
    let resumeFailed = false;
    for (;;) {
      // A resume that failed leaves an empty stream behind; that is not a clean end either.
      let readFailed = resumeFailed;
      resumeFailed = false;
      try {
        for await (const event of stream.events) {
          if (mine !== generation) return null;
          retries = 0;
          offline = 0;
          if (typeof event.seq === 'number') lastSeq = event.seq;
          if (typeof event.cli_session_id === 'string') {
            cliSessionId = event.cli_session_id;
            if (state.cliSessionId !== cliSessionId) set({ cliSessionId });
          }
          // Only done (or an error the gateway marks terminal) ends a turn; other errors are items inside it.
          if (event.type === 'done') { ended = true; succeeded = true; }
          if (event.type === 'error' && event.terminal === true) { ended = true; succeeded = false; }
          if (!accepted && event.type !== 'error' && event.type !== 'waiting_account') { accepted = true; options.onTurnAccepted?.(); }
          if (!opened && cliSessionId && !BEFORE_CONTENT.has(event.type)) { opened = true; onOpen?.(); }
          options.onEvent?.(event);
          dispatch({ type: 'event', id: eventId(turn?.id ?? first.turnId, event), event: event as StreamEvent });
        }
      } catch {
        // A read error is a dropped connection; the checks below decide between resuming and giving up.
        if (mine !== generation || abort.signal.aborted) return null;
        readFailed = true;
      }
      // A read error after done may have cut off a trailing terminal error, so only a clean EOF settles the turn.
      if (mine !== generation || abort.signal.aborted) return null;
      if (ended && !readFailed) return { succeeded, ended, clean: true };
      // The gateway keeps the turn running when the connection drops, so pick it back up from the last event.
      if (!turn || retries >= RESUME_DELAYS_MS.length) {
        if (watched) return { succeeded: false, ended: false, clean: false };
        fail('Bağlantı koptu.');
        if (turn) void cancelTurn(turn.config, turn.id);
        return { succeeded: false, ended, clean: false };
      }
      await sleep(RESUME_DELAYS_MS[retries++]!);
      if (mine !== generation) return null;
      try { stream = await options.transport.resume(config, turn.id, lastSeq, abort.signal); }
      catch (error) {
        if (mine !== generation || abort.signal.aborted) return null;
        if (error instanceof Error && error.name === 'ChatCursorExpiredError') {
          if (watched) return { succeeded: false, ended: false, clean: false };
          fail(error.message);
          void cancelTurn(turn.config, turn.id);
          return { succeeded: false, ended, clean: false };
        }
        // Offline or a transient server error: another try instead of giving the turn up.
        if (!watched && !FINAL_STATUS.has((error as { status?: number } | null)?.status ?? 0)) {
          retries = 0;
          await sleep(OFFLINE_DELAYS_MS[Math.min(offline++, OFFLINE_DELAYS_MS.length - 1)]!);
          if (mine !== generation) return null;
        }
        stream = { turnId: turn.id, events: (async function* () {})() };
        resumeFailed = true;
      }
    }
  }

  // After a turn: the queue moves on only after a clean finish; a failed or dropped turn discards it.
  function finish(succeeded: boolean, store: boolean): Promise<boolean> {
    controller = null;
    turn = undefined;
    streamOpen = false;
    const [next, ...rest] = state.queue;
    // A new chat has no stored row until this save creates it: the queued turn waits for the save, so it goes out
    // with the chat's conversation_id and client_message_id. Meanwhile the chat still counts as busy (a new message
    // queues behind it, a stop drops the queue). A failed save, or one with no answer within NEW_ROW_WAIT_MS, sends
    // it anyway, without the ids, as before: the queue is never stuck.
    if (succeeded && next !== undefined && store && options.persist && options.conversationId && !options.conversationId()) {
      const mine = generation;
      holding = true;
      const stored = settle();
      // Runs once: the save answered or the wait ran out, whichever is first. A stop, detach or reset in between
      // already cleared the timer (and moved the generation on).
      const moveOn = () => {
        if (mine !== generation || !holding) return;
        if (holdTimer !== undefined) clearTimeout(holdTimer);
        holdTimer = undefined;
        holding = false;
        const [queued, ...others] = state.queue;
        set({ streaming: false, queue: others });
        if (queued !== undefined) void runTurn(queued);
      };
      holdTimer = setTimeout(moveOn, NEW_ROW_WAIT_MS);
      void stored.then(moveOn);
      return stored;
    }
    if (!succeeded) discardQueued(state.queue);
    set({ streaming: false, queue: succeeded ? rest : [] });
    const stored = store ? settle() : Promise.resolve(false);
    if (succeeded && next !== undefined) void runTurn(next);
    return stored;
  }

  async function runTurn({ text: prompt, skillIds, attachments, input }: QueuedPrompt): Promise<void> {
    const config = options.getConfig();
    if (!config) { fail('Cihaz eşleşmesi yok.'); discardQueued([{ text: prompt, skillIds, attachments }, ...state.queue]); set({ queue: [] }); return; }
    const mine = ++generation;
    const abort = new AbortController();
    controller = abort;
    attachedTurn = undefined;
    set({ streaming: true, persistError: null });
    // The user item's id doubles as the message's client_message_id, so the stored row and the journal agree.
    const userId = newId();
    // An automation's result was written to this chat with no turn, so the model has not seen it: it rides at the head
    // of this prompt, once (the user item below ends the run of pending results). Taken before that item is added.
    // Results a refused send carried before are taken again: a result is delivered once the request carrying it is accepted.
    const carried = [...undelivered, ...pendingAutomationResults(state.transcript.items).filter((item) => !undelivered.some((old) => old.id === item.id))];
    const modelPrompt = withAutomationResults(prompt, carried);
    dispatch({ type: 'user', id: userId, text: prompt, ...(input ? { input } : {}), ...(attachments.length > 0 ? { attachments } : {}) });
    let started = false;
    let succeeded = false;
    try {
      const conversation = options.conversationId?.();
      const autoResume = options.autoResume?.();
      // A resume the person sent (input.auto_resume) asks for none, so a limit on it does not chain.
      const resumeSent = input?.auto_resume === 'continue' || input?.auto_resume === 'resend';
      const startRequest = { ...options.request, ...(options.approvalMode ? { approval_mode: options.approvalMode() } : {}), session_id: newId(), prompt: modelPrompt, ...(modelPrompt !== prompt ? { display_prompt: prompt } : {}), ...(options.planMode?.() ? { plan_mode: true as const } : {}), ...(skillIds.length > 0 ? { skill_ids: skillIds } : {}), ...(attachments.length > 0 ? { attachments: attachments.map((attachment) => attachment.id) } : {}), ...(cliSessionId ? { cli_session_id: cliSessionId } : {}),
        ...(conversation ? { conversation_id: conversation, client_message_id: userId } : {}),
        ...(autoResume !== undefined ? { auto_resume: autoResume && !resumeSent } : {}) };
      const stream = await startWithConflictRetry(config, startRequest, abort.signal, () => mine !== generation);
      started = true;
      undelivered = [];
      if (mine !== generation) {
        // Stopped while the request was opening: only now is the turn id known, so cancel it and close the stream.
        if (stream.turnId) run.add(stream.turnId);
        void cancelTurn(config, stream.turnId);
        abort.abort();
        return;
      }
      streamOpen = true;
      turn = stream.turnId ? { id: stream.turnId, config } : undefined;
      if (stream.turnId) run.add(stream.turnId);
      const openTurn = stream.turnId;
      const outcome = await follow(mine, abort, config, stream, false, () => {
        if (!openTurn || !options.persist) return;
        const items = state.transcript.items.slice(0, state.transcript.items.findIndex((item) => item.id === userId) + 1);
        // A failure shows nothing: the save at the turn's end brings everything.
        void options.persist({ items, cliSessionId, openTurn }).catch(() => {});
      });
      if (!outcome) return;
      succeeded = outcome.succeeded;
    } catch (error) {
      // The draft handed these files over, but a rejected start never bound them to a turn.
      // Discard only unbound uploads; the gateway preserves files if an uncertain request did bind them.
      if (!started) {
        discardQueued([{ text: prompt, skillIds, attachments }]);
        // The request never opened: its results were not delivered, the next send carries them again.
        if (mine === generation) undelivered = carried;
      }
      if (mine !== generation || abort.signal.aborted) return;
      fail(error instanceof Error ? error.message : 'Sohbet başlatılamadı.');
    }
    if (mine !== generation) return;
    void finish(succeeded, true);
  }

  // attach()'s worker up to the first read's answer (what attach() resolves); the rest of the turn is read by
  // followAttached. The read is raced against giving up (stop, detach, reset, the timeout), so this settles even when
  // the read ignores its abort signal and never answers; a stream answered after that is closed unread.
  async function runAttached(turnId: string, opener: ResumeOpener | null, config: MobileConnectionConfig, ack: boolean, watch: boolean): Promise<boolean> {
    const mine = ++generation;
    const abort = new AbortController();
    controller = abort;
    const before = state.transcript;
    set({ streaming: true, watching: watch, persistError: null });
    if (opener) dispatch({ type: 'user', id: opener.id, text: opener.text, input: opener.input });
    // The id is the server's own, known before anything is read: the person's stop from here on cancels it.
    turn = { id: turnId, config };
    attachedTurn = { id: turnId, config, before, own: opener === null && !watch, ack, watch };
    // Not even the first read (failed, or no answer in time): nothing of the turn is known, so the transcript goes
    // back to how it was. The turn itself is left running on the gateway.
    const unopened = () => {
      generation += 1;
      abort.abort();
      controller = null;
      turn = undefined;
      attachedTurn = undefined;
      set({ transcript: before, streaming: false, watching: false });
    };
    const givenUp = new Promise<{ taken: boolean }>((resolve) => { pendingOpen = (taken) => resolve({ taken }); });
    const timer = setTimeout(() => {
      if (openTimer === timer) openTimer = undefined;
      if (mine !== generation) return;
      unopened();
      answerOpen(false);
    }, ATTACH_FIRST_READ_TIMEOUT_MS);
    openTimer = timer;
    const reading = options.transport.resume(config, turnId, 0, abort.signal);
    const first = await Promise.race([
      reading.then((stream) => ({ stream }), () => ({ failed: true as const })),
      givenUp,
    ]);
    if (openTimer === timer) { clearTimeout(timer); openTimer = undefined; }
    if ('taken' in first) {
      // Stopped (taken), left or timed out (not taken): that path already set the transcript.
      void reading.then(closeStream, () => {});
      return first.taken;
    }
    if (mine !== generation) {
      // Given up in the same moment the read answered: the way out already answered (and its answer is kept).
      abort.abort();
      if ('stream' in first) closeStream(first.stream);
      return (await Promise.race([givenUp, Promise.resolve({ taken: false })])).taken;
    }
    pendingOpen = undefined;
    if ('failed' in first) { unopened(); return false; }
    streamOpen = true;
    void followAttached(mine, abort, config, first.stream);
    return true;
  }

  async function followAttached(mine: number, abort: AbortController, config: MobileConnectionConfig, stream: ChatTurnStream): Promise<void> {
    const outcome = await follow(mine, abort, config, stream, !attachedTurn?.own);
    if (!outcome) return;
    const ackTurn = attachedTurn;
    attachedTurn = undefined;
    // Only a turn read to its end is stored: a lost connection leaves it to a later recovery (or the desktop).
    if (outcome.clean) run.add(ackTurn!.id);
    if (ackTurn?.watch) {
      set({ watching: false });
      void finish(outcome.succeeded, false);
      options.onWatchedEnd?.(ackTurn.id);
      return;
    }
    const stored = await finish(outcome.succeeded, outcome.clean);
    if (stored && ackTurn?.ack) void options.transport.ack?.(ackTurn.config, ackTurn.id).catch(() => {});
  }

  // Ends the running turn locally and (unless `cancel` is false: a server's turn being let go) on the gateway. While
  // the request is still opening the turn id is unknown, so the connection stays up until runTurn learns it and
  // cancels (aborting early would orphan the turn).
  function release(cancel = true) {
    if (turn || streamOpen) {
      controller?.abort();
      if (turn && cancel) void cancelTurn(turn.config, turn.id);
      turn = undefined;
      streamOpen = false;
      controller = null;
    }
  }

  const session: ChatSession = {
    getState: () => state,
    subscribe(listener) { listeners.add(listener); return () => { listeners.delete(listener); }; },
    send(prompt, skillIds = [], attachments = [], sendOptions) {
      const text = prompt.trim();
      if (!text) return;
      const entry = { text, skillIds: [...skillIds], attachments: [...attachments], ...(sendOptions?.input ? { input: sendOptions.input } : {}) };
      if (state.streaming) set({ queue: [...state.queue, entry] });
      else void runTurn(entry);
    },
    stop() {
      if (!state.streaming) return;
      generation += 1;
      clearTimers();
      if (holding) {
        // No turn runs (the last one finished and is being saved): only the queue is dropped.
        holding = false;
        discardQueued(state.queue);
        set({ streaming: false, queue: [] });
        return;
      }
      dispatch({ type: 'event', id: newId(), event: { type: 'user_stopped' } });
      const stopped = attachedTurn;
      attachedTurn = undefined;
      if (stopped) run.add(stopped.id);
      release();
      // A first read still opening: the turn is taken over (and stopped) now, whatever that read answers later.
      answerOpen(true);
      discardQueued(state.queue);
      set({ streaming: false, watching: false, queue: [] });
      if (stopped?.watch) { options.onWatchedEnd?.(stopped.id); return; }
      // A server's turn the person stopped here is over: once stored, nobody needs to recover it again.
      void settle().then((stored) => { if (stored && stopped) void options.transport.ack?.(stopped.config, stopped.id).catch(() => {}); });
    },
    detachWatched() {
      const watched = attachedTurn;
      if (!state.streaming || !watched || watched.own) return false;
      generation += 1;
      clearTimers();
      attachedTurn = undefined;
      release(false);
      answerOpen(false);
      discardQueued(state.queue);
      set({ transcript: watched.before, streaming: false, watching: false, queue: [] });
      return true;
    },
    hasRun: (turnId) => run.has(turnId),
    attach(turnId, opener, { ack = true, watch = false } = {}) {
      if (state.streaming || (opener && state.transcript.items.some((item) => item.id === opener.id))) return Promise.resolve(false);
      const config = options.getConfig();
      if (!config) return Promise.resolve(false);
      return runAttached(turnId, opener, config, ack, watch);
    },
    replaceItems(items) {
      if (state.streaming) return false;
      undelivered = [];
      set({ transcript: { ...emptyTranscript, items } });
      return true;
    },
    async decide(approvalId, decision, answer) {
      const config = options.getConfig();
      if (!config) { dispatch({ type: 'approval', approvalId, error: 'Cihaz eşleşmesi yok.' }); return; }
      try {
        await options.transport.decideApproval(config, approvalId, decision, answer);
        const tool = state.transcript.items.find((item) => item.kind === 'approval' && item.approvalId === approvalId)?.tool;
        dispatch({ type: 'approval', approvalId, decision, ...(decision === 'once' && answer?.mode ? { mode: answer.mode } : {}) });
        options.onDecisionSent?.({ tool, decision });
      } catch (error) {
        // Answered elsewhere or no longer waiting: the card stops asking, as on the desktop.
        if (error instanceof ApprovalGoneError) dispatch({ type: 'approval', approvalId, decision: 'canceled' });
        else dispatch({ type: 'approval', approvalId, error: error instanceof Error ? error.message : 'Karar gönderilemedi.' });
      }
    },
    async answer(approvalId, body) {
      const config = options.getConfig();
      if (!config) { dispatch({ type: 'approval', approvalId, error: 'Cihaz eşleşmesi yok.' }); return; }
      if (!options.transport.answerQuestion) { dispatch({ type: 'approval', approvalId, error: 'Bu bağlantı soruyu yanıtlayamıyor.' }); return; }
      try {
        await options.transport.answerQuestion(config, approvalId, body);
        // The stream's approval.decided says the same; until it arrives the card shows what was sent.
        dispatch('dismissed' in body
          ? { type: 'approval', approvalId, decision: 'dismissed' }
          : { type: 'approval', approvalId, decision: 'answered', answers: body.answers });
      } catch (error) {
        // Answered elsewhere, withdrawn, or its turn ended: the card stops asking.
        if (error instanceof ApprovalGoneError) dispatch({ type: 'approval', approvalId, decision: 'canceled' });
        else dispatch({ type: 'approval', approvalId, error: error instanceof Error ? error.message : 'Cevap gönderilemedi.' });
      }
    },
    reset(items = []) {
      generation += 1;
      clearTimers();
      holding = false;
      const watched = attachedTurn;
      attachedTurn = undefined;
      release(!watched);
      answerOpen(false);
      cliSessionId = undefined;
      undelivered = [];
      discardQueued(state.queue);
      set({ transcript: { ...emptyTranscript, items }, streaming: false, watching: false, queue: [], persistError: null, cliSessionId });
    },
  };
  return session;
}
