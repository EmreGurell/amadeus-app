// Catch-up of a server's own resume turn from its gateway's journal (VPS-2b).
//
// A server whose gateway owns automatic resume (chat.resume) sends the continue message itself, with nobody attached.
// The app brings that turn into the transcript through the gateway's turn listing (VPS-2a, chat-turn-recovery.ts),
// but the listing lives in memory: a finished turn is kept 24 hours and a restart forgets it. The journal keeps the
// turn: its opening message (client_message_id resume:<limit turn>), its items, its end. Here, and only here, the app
// reads one such turn back from the journal (GET /v1/chat/conversations/{conversation}/turn) and writes it into the
// chat, in the order and under the ids live recovery uses for its opener.
//
// Narrow on purpose: a server known to own the resume, an intent the gateway says it fired, its turn no longer in the
// turn listing (else live recovery owns it), and the chat's transcript holding the limit turn but not the finished
// resume (its opener absent, or present with a turn that was saved only in part). Everything else is left as it is:
// this Mac's gateway, a server without the capability, the journal's shadow read and its flag.

import { ApiError, apiJson, type ChatSession } from "@/lib/api";
import { LOCAL_ENV } from "@/lib/connection-client";
import { beginChatWindowActivity, mayRecoverChatWindowScope } from "@/lib/chat-window-client";
import { journalConversationId } from "@/lib/chat-journal-ids";
import { projectJournalRows } from "@/lib/chat-journal-read";
import { rememberLoadedMessages } from "@/lib/chat-message-store";
import { persistedTurn, readTurnCheckpoint } from "@/lib/chat-turn-checkpoint";
import { chatTurnOwnedHere, createManagedChatTurn, getManagedChatTurn, publishChatTurn, runManagedChatTurn,
  finishChatTurn } from "@/lib/chat-turn-manager";
import { registerPendingPersistence, savedTranscripts } from "@/lib/chat-turn-persistence";
import { forgetPendingTurn, holdsLimitTurn, serverResumeOpener } from "@/lib/chat-turn-recovery";
import { RESUME_CLIENT_MESSAGE_ID, ensureServerOwnsResume, listServerResumes, serverHasJournal, serverOwnsResume,
  type ServerResume } from "@/lib/chat-resume-server";
import { targetOfSessionId } from "@/lib/session-ref";
import { emptyTranscript, fromWire, toWire, type WireItem } from "@/lib/transcript";
import { t, tKey } from "@amadeus/chat-core/i18n";

/** At most this many fired intents per server are looked at in one run (the newest first). */
export const CATCH_UP_MAX_INTENTS = 5;
/** A turn the journal does not have (journal off, nothing written) is asked again only after this long. */
export const CATCH_UP_NOT_FOUND_RETRY_MS = 10 * 60_000;
/** A turn still running in the journal, or a failed read or save: the next run may try again after this long. */
export const CATCH_UP_RETRY_MS = 15_000;
const READ_TIMEOUT_MS = 15_000;

export const JOURNAL_PARTIAL_TEXT = tKey("Turun bir kısmı sunucu kaydının sınırını aştığı için alınamadı.");

// ---------------------------------------------------------------------------------------------------------
// The journal's answer for one turn.

export interface JournalTurnPage { turnId: string; rows: unknown[]; complete: boolean; truncated: boolean }

/** The most rows a turn page carries: the gateway's own bound (chatjournal.MaxTurnRows, terminal row included). */
export const MAX_JOURNAL_TURN_ROWS = 2000;

/** What the page must be: this chat's journal, this turn, opened by this message. */
export interface JournalTurnExpect { conversationId: string; turnId: string; clientMessageId: string }

const isRecord = (value: unknown): value is Record<string, unknown> => typeof value === "object" && value !== null && !Array.isArray(value);

/** The gateway starts both epoch and seq at 1 (internal/chatjournal/writer.go), so 0, negatives, fractions and
 *  anything past the safe range never come from it. */
const isPositiveSafeInteger = (value: unknown): value is number => typeof value === "number" && Number.isSafeInteger(value) && value > 0;

/** The page, when it holds up as the expected turn; null otherwise. Checked before anything touches a transcript:
 *  the answer's shape (field types, `complete` and `truncated` booleans), the chat and the turn it names, the row bound,
 *  every row of one epoch and in seq order, every row but a gap row of this turn, the opener first (with the expected
 *  client_message_id), and the terminal row last exactly when the page says complete. */
export function parseJournalTurn(raw: unknown, expect: JournalTurnExpect): JournalTurnPage | null {
  if (!isRecord(raw)) return null;
  const { ok, session_id: session, turn_id: turnId, epoch, rows, complete, truncated } = raw;
  if (ok !== true || session !== expect.conversationId || turnId !== expect.turnId || !turnId) return null;
  if (!isPositiveSafeInteger(epoch)) return null;
  if (typeof complete !== "boolean" || typeof truncated !== "boolean") return null;
  if (!Array.isArray(rows) || rows.length === 0 || rows.length > MAX_JOURNAL_TURN_ROWS) return null;
  let lastSeq = -Infinity;
  let terminals = 0;
  for (const row of rows) {
    if (!isRecord(row) || !isPositiveSafeInteger(row.seq) || row.seq <= lastSeq) return null;
    lastSeq = row.seq;
    if (typeof row.kind !== "string" || !isPositiveSafeInteger(row.epoch) || row.epoch !== epoch) return null;
    if (row.session_id !== undefined && row.session_id !== expect.conversationId) return null;
    if (row.kind !== "gap" && row.turn_id !== expect.turnId) return null;
    if (row.kind === "terminal") terminals += 1;
  }
  const first = rows[0] as Record<string, unknown>;
  if (first.kind !== "user_message" || first.client_message_id !== expect.clientMessageId) return null;
  const endsWithTerminal = (rows.at(-1) as Record<string, unknown>).kind === "terminal";
  if (complete ? terminals !== 1 || !endsWithTerminal : terminals !== 0) return null;
  return { turnId, rows, complete, truncated };
}

/** A journal answer that does not hold up as the expected turn: nothing is written from it. */
export class JournalTurnInvalid extends Error {}

/** null: the journal has no such turn (or no journal at all). A page that does not hold up throws JournalTurnInvalid;
 *  other failures throw as they come. */
export async function readJournalTurn(target: string, expect: JournalTurnExpect): Promise<JournalTurnPage | null> {
  let raw: unknown;
  try {
    raw = await apiJson<unknown>("gateway", "GET", `/v1/chat/conversations/${encodeURIComponent(expect.conversationId)}/turn`
      + `?client_message_id=${encodeURIComponent(expect.clientMessageId)}`, undefined, READ_TIMEOUT_MS, undefined, target);
  } catch (error) {
    if (error instanceof ApiError && error.status === 404) return null;
    throw error;
  }
  const page = parseJournalTurn(raw, expect);
  if (!page) throw new JournalTurnInvalid(t("Defter turu okunamadı: geçersiz yanıt"));
  return page;
}

// ---------------------------------------------------------------------------------------------------------
// The transcript with the turn in it. Pure.

export interface CatchUpResume { limitTurnId: string; firedTurnId: string; clientMessageId: string }

const isUserLike = (item: WireItem) => (item.kind === "user" && !(item.input as { mid_turn?: unknown } | null)?.mid_turn)
  || item.kind === "room_update";

/** Whether messages already hold the finished resume turn: its opener, and the turn saved whole (its checkpoint
 *  settled, or its end item there). A saved part (an unsettled checkpoint) is not: the journal completes it. */
export function resumeCaughtUp(messages: WireItem[], resume: CatchUpResume): boolean {
  return messages.some((item) => item.id === resume.clientMessageId) && persistedTurn(messages, resume.firedTurnId).settled;
}

/** Why catchUpDecision leaves messages as they are. */
export type CatchUpSkip = "not_this_turn" | "no_limit_turn" | "unprojectable" | "would_shrink";
export type CatchUpDecision = { next: WireItem[] } | { skip: CatchUpSkip };

/** An item of the turn's content: under the turn's id prefix, not its end (done, stopped, or the error the journal's
 *  end becomes) and not a note the catch-up adds (a gap, a cut page). */
function isTurnContent(item: WireItem, turnPrefix: string): boolean {
  const id = item.id ?? "";
  if (!id.startsWith(turnPrefix) || item.kind === "done" || item.kind === "stopped") return false;
  const rest = id.slice(turnPrefix.length);
  return rest !== "interrupted" && rest !== "end" && rest !== "partial" && !/^gap-\d+$/.test(rest);
}

/** messages with the resume turn written from the journal page, or null when they are left as they are (see
 *  catchUpDecision). */
export function catchUpTranscript(messages: WireItem[], page: JournalTurnPage, resume: CatchUpResume): WireItem[] | null {
  const decision = catchUpDecision(messages, page, resume);
  return "next" in decision ? decision.next : null;
}

/** messages with the resume turn written from the journal page: the "Otomatik devam" opener (as live recovery writes
 *  it, its checkpoint settled), then the turn's items, right after the limit turn (or where a partial copy's opener
 *  stood, that copy replaced). Left as they are (skip): the page is not this finished turn, the limit turn is not in
 *  messages, the page does not project whole (a row it cannot show and does not leave out on purpose, or nothing at
 *  all: a complete page always gives at least its end), or a partial copy would lose content (the turn written in its
 *  place must hold every content item id of that copy; failing that, a cut page never replaces it, a whole one only
 *  with at least as many content items). */
export function catchUpDecision(messages: WireItem[], page: JournalTurnPage, resume: CatchUpResume): CatchUpDecision {
  if (page.turnId !== resume.firedTurnId || !page.complete) return { skip: "not_this_turn" };
  if (!holdsLimitTurn(messages, resume.clientMessageId)) return { skip: "no_limit_turn" };
  const opener = serverResumeOpener({ auto_resume: "continue", client_message_id: resume.clientMessageId });
  if (!opener) return { skip: "not_this_turn" };
  const turnPrefix = `turn:${resume.firedTurnId}:`;
  const own = (item: WireItem) => item.id === resume.clientMessageId || (item.id ?? "").startsWith(turnPrefix);
  const at = messages.findIndex((item) => item.id === resume.clientMessageId);
  // A partial copy's checkpoint may sit on another item (the last user message when it was saved): it goes too, so
  // the turn reads as settled from its own opener only.
  const kept = messages.filter((item) => !own(item)).map((item) => {
    if (readTurnCheckpoint(item.input)?.id !== resume.firedTurnId) return item;
    const { _amadeusTurn: _stale, ...input } = item.input as Record<string, unknown>;
    return { ...item, input: Object.keys(input).length > 0 ? input : null };
  });
  let position: number;
  if (at >= 0) {
    position = messages.slice(0, at).filter((item) => !own(item)).length;
  } else {
    const limitPrefix = `turn:${resume.limitTurnId}:`;
    let last = -1;
    kept.forEach((item, index) => { if ((item.id ?? "").startsWith(limitPrefix)) last = index; });
    if (last < 0) {
      // The limit turn known only by its opener's checkpoint: after that turn's items.
      const start = kept.findIndex((item) => readTurnCheckpoint(item.input)?.id === resume.limitTurnId);
      if (start < 0) return { skip: "no_limit_turn" };
      last = start;
      while (last + 1 < kept.length && !isUserLike(kept[last + 1]!)) last += 1;
    }
    position = last + 1;
  }
  const [wireOpener] = toWire([opener]);
  const input = { ...(wireOpener!.input as Record<string, unknown>), _amadeusTurn: { id: resume.firedTurnId, seq: 0, settled: true } };
  // Every row must come out as an item or be one the projection leaves out on purpose (an approval, a session, a
  // taken-back attempt...): a row without data, of a kind, type or end the app does not know, or with a field of the
  // wrong type means the turn would be written without part of it.
  const unprojectable: string[] = [];
  const body = projectJournalRows(page.rows.filter((row) => !((row as { kind?: unknown; client_message_id?: unknown }).kind === "user_message"
    && (row as { client_message_id?: unknown }).client_message_id === resume.clientMessageId)),
  { turnId: resume.firedTurnId, onSkip: (skip) => { if (!skip.known) unprojectable.push(skip.reason); } });
  if (unprojectable.length > 0 || body.length === 0) return { skip: "unprojectable" };
  // A partial copy is replaced only by a turn that carries at least what it has, counted in the turn's content (its
  // end, a gap note and the cut-page note are not content): every content id of the copy in the new turn; else never
  // from a cut page, and from a whole page only with at least as many content items.
  const partial = messages.filter((item) => isTurnContent(item, turnPrefix)).map((item) => item.id!);
  if (partial.length > 0) {
    const content = body.filter((item) => isTurnContent(item, turnPrefix));
    const written = new Set(content.map((item) => item.id));
    if (!partial.every((id) => written.has(id)) && (page.truncated || content.length < partial.length)) return { skip: "would_shrink" };
  }
  if (page.truncated) {
    const notice: WireItem = { id: `${turnPrefix}partial`, kind: "fast_warning", text: JOURNAL_PARTIAL_TEXT, tool: null,
      input: null, output: null, is_error: null, cost_usd: null, input_tokens: null, output_tokens: null };
    const end = body.length > 0 && (body.at(-1)!.kind === "done" || body.at(-1)!.kind === "stopped") ? body.length - 1 : body.length;
    body.splice(end, 0, notice);
  }
  return { next: [...kept.slice(0, position), { ...wireOpener!, input }, ...body, ...kept.slice(position)] };
}

// ---------------------------------------------------------------------------------------------------------
// The run.

const caughtUp = new Set<string>();
const retryAt = new Map<string, number>();
const inFlight = new Set<string>();
let running: Promise<void> | undefined;
/** The one run queued behind `running` for turns a limit card asked for meanwhile (only), with their sessions. */
let queued: { run: Promise<void>; only: Set<string>; sessions: Map<number, ChatSession> } | undefined;

export function resetResumeCatchUpForTests(): void {
  caughtUp.clear();
  retryAt.clear();
  inFlight.clear();
  running = undefined;
  queued = undefined;
}

// A longer wait already set (a page that does not hold up) is never shortened by a generic retry after it.
const later = (turnId: string, ms: number) => { retryAt.set(turnId, Math.max(retryAt.get(turnId) ?? 0, Date.now() + ms)); };

interface ListedTurn { turn_id?: unknown }

/** The fired intents worth a look on target: a valid resume id of their own limit, a conversation, a turn named by
 *  exactly one intent; the newest first, at most CATCH_UP_MAX_INTENTS, none already caught up or waiting to retry. */
export function catchUpCandidates(resumes: ServerResume[], now = Date.now(), only?: ReadonlySet<string>)
  : (ServerResume & CatchUpResume)[] {
  const named = new Map<string, number>();
  for (const resume of resumes) if (resume.firedTurnId) named.set(resume.firedTurnId, (named.get(resume.firedTurnId) ?? 0) + 1);
  return resumes
    .filter((resume): resume is ServerResume & { firedTurnId: string } => resume.status === "fired" && !!resume.firedTurnId
      && !!resume.conversationId && resume.clientMessageId === `resume:${resume.limitTurnId}`
      && RESUME_CLIENT_MESSAGE_ID.test(resume.clientMessageId) && named.get(resume.firedTurnId) === 1
      && (!only || only.has(resume.firedTurnId)))
    .filter((resume) => !caughtUp.has(resume.firedTurnId) && !inFlight.has(resume.firedTurnId)
      && now >= (retryAt.get(resume.firedTurnId) ?? 0))
    .sort((a, b) => b.changedAt - a.changedAt)
    .slice(0, CATCH_UP_MAX_INTENTS);
}

/** Brings fired resume turns the turn listing no longer has into their chats, for every server among sessions whose
 *  gateway owns the resume and keeps a journal that takes writes (only = one fired turn id, from a limit card).
 *  Background work: it never throws, and nothing here sets a timer. A run already going is the answer; a limit card's
 *  turn asked for meanwhile is not lost: it gets one run of its own right after (several such asks share that run). */
export function catchUpServerResumes(sessions: ChatSession[], options: { only?: string } = {}): Promise<void> {
  if (!running) return startRun(sessions, options.only ? new Set([options.only]) : undefined);
  if (!options.only) return running;
  if (!queued) {
    const only = new Set<string>();
    const pending = new Map<number, ChatSession>();
    const run = running.then(() => {
      queued = undefined;
      // Another run may have started in between: this one goes after it, still a single run.
      const go = () => startRun([...pending.values()], only);
      return running ? running.then(go) : go();
    });
    queued = { run, only, sessions: pending };
  }
  queued.only.add(options.only);
  for (const row of sessions) queued.sessions.set(row.id, row);
  return queued.run;
}

function startRun(sessions: ChatSession[], only?: ReadonlySet<string>): Promise<void> {
  const run: Promise<void> = (async () => {
    const targets = [...new Set(sessions.map((row) => targetOfSessionId(row.id)))]
      .filter((target) => target !== LOCAL_ENV && target !== "");
    for (const target of targets) {
      try {
        // Known now, or learned in the background (cached per server); a server that does not own it is left alone.
        if (!serverOwnsResume(target) && !await ensureServerOwnsResume(target)) continue;
        // Without a journal that takes writes (off, or read-only) there is nothing to read back: no request at all.
        if (!serverHasJournal(target)) continue;
        await catchUpTarget(target, sessions.filter((row) => targetOfSessionId(row.id) === target), only);
      } catch { /* The next run tries again. */ }
    }
  })().finally(() => { if (running === run) running = undefined; });
  running = run;
  return run;
}

async function catchUpTarget(target: string, sessions: ChatSession[], only?: ReadonlySet<string>): Promise<void> {
  const candidates = catchUpCandidates(await listServerResumes(target), Date.now(), only);
  if (candidates.length === 0) return;
  // A turn still listed belongs to live recovery. An unreadable listing (a failed read, or not a list) tells nothing:
  // nothing is done, a later run tries again.
  const listed = await apiJson<unknown>("gateway", "GET", "/v1/chat/turns", undefined, READ_TIMEOUT_MS, undefined, target);
  if (!Array.isArray(listed)) return;
  const listedIds = new Set((listed as ListedTurn[]).map((turn) => turn?.turn_id).filter((id) => typeof id === "string"));
  for (const resume of candidates) {
    if (listedIds.has(resume.firedTurnId) || chatTurnOwnedHere(resume.firedTurnId)) continue;
    const rows = sessions.filter((row) => journalConversationId(row.id) === resume.conversationId);
    if (rows.length !== 1) continue;
    inFlight.add(resume.firedTurnId);
    try {
      await catchUpOne(target, rows[0]!, resume);
    } catch (error) {
      if (error instanceof JournalTurnInvalid) {
        // A page that does not hold up: the transcript is left as it is; asked again only after a while.
        console.warn("Sunucunun devam turu defterden alınmadı: geçersiz defter yanıtı");
        later(resume.firedTurnId, CATCH_UP_NOT_FOUND_RETRY_MS);
      } else {
        later(resume.firedTurnId, CATCH_UP_RETRY_MS);
      }
    } finally {
      inFlight.delete(resume.firedTurnId);
    }
  }
}

async function catchUpOne(target: string, row: ChatSession, resume: ServerResume & CatchUpResume): Promise<void> {
  const key = `session:${row.id}`;
  // Another turn of this chat is being written here: never a second writer.
  if (getManagedChatTurn(key)) { later(resume.firedTurnId, CATCH_UP_RETRY_MS); return; }
  const read = () => apiJson<WireItem[]>("backend", "GET", `/chat/sessions/${row.id}/messages`).then((value) => value ?? []);
  const before = await read();
  if (resumeCaughtUp(before, resume)) { caughtUp.add(resume.firedTurnId); return; }
  // The chat must be the one that hit the limit (the conversation id is only a pointer): else nothing is written.
  if (!holdsLimitTurn(before, resume.clientMessageId)) { later(resume.firedTurnId, CATCH_UP_NOT_FOUND_RETRY_MS); return; }
  const page = await readJournalTurn(target, { conversationId: resume.conversationId!, turnId: resume.firedTurnId,
    clientMessageId: resume.clientMessageId });
  if (!page) { later(resume.firedTurnId, CATCH_UP_NOT_FOUND_RETRY_MS); return; }
  // Still running in the journal (or the gateway has not closed it yet): the next run looks again.
  if (!page.complete) { later(resume.firedTurnId, CATCH_UP_RETRY_MS); return; }
  if (!await mayRecoverChatWindowScope(key) || getManagedChatTurn(key) || chatTurnOwnedHere(resume.firedTurnId)) {
    later(resume.firedTurnId, CATCH_UP_RETRY_MS);
    return;
  }

  const turn = createManagedChatTurn(key, emptyTranscript, row, row.cli_session_id, null);
  turn.turnId = resume.firedTurnId;
  turn.env = target;
  let release: (() => Promise<void>) | undefined;
  try {
    release = await beginChatWindowActivity(key);
    const result = await runManagedChatTurn(turn, async () => {
      // Behind this chat's pending writes in this window; later writers wait for this one.
      const persistence = registerPendingPersistence(row.id);
      let shown: WireItem[] | null = null;
      let skipped: CatchUpSkip | null = null;
      try {
        const outcome = await writeGuarded(row.id, (stored) => {
          if (resumeCaughtUp(stored, resume)) return "done";
          const decision = catchUpDecision(stored, page, resume);
          if (!("next" in decision)) { skipped = decision.skip; return null; }
          const next = decision.next;
          shown = stored;
          turn.transcript = { ...emptyTranscript, items: fromWire(next) };
          turn.saving = true;
          publishChatTurn(turn);
          return next;
        });
        if (outcome === "skipped") {
          // The stored transcript is kept whole: a page that projects to nothing, or a turn smaller than the partial
          // copy it would replace, is never written over it.
          if (skipped === "unprojectable" || skipped === "would_shrink") {
            console.warn("Sunucunun devam turu defterden yazılmadı:", skipped);
            later(resume.firedTurnId, CATCH_UP_NOT_FOUND_RETRY_MS);
          }
          return { ok: false };
        }
        // Only a turn written here counts as new in the chat (unread); one found written is left as it is.
        turn.completed = outcome === "written";
        caughtUp.add(resume.firedTurnId);
        retryAt.delete(resume.firedTurnId);
        if (outcome === "written") forgetPendingTurn(resume.firedTurnId);
        return { ok: true };
      } catch (error) {
        console.warn("Sunucunun devam turu defterden yazılamadı:", error instanceof ApiError ? error.status : t("ağ"));
        // Nothing was saved: an open chat goes back to what is stored, a later run tries again.
        if (shown) turn.transcript = { ...emptyTranscript, items: fromWire(shown) };
        return { ok: false };
      } finally {
        persistence.release();
      }
    });
    if (!result.ok && !caughtUp.has(resume.firedTurnId)) later(resume.firedTurnId, CATCH_UP_RETRY_MS);
  } catch {
    finishChatTurn(turn);
    later(resume.firedTurnId, CATCH_UP_RETRY_MS);
  } finally {
    await release?.().catch(() => {});
  }
}

const MAX_WRITE_ATTEMPTS = 3;

/** One guarded write of a chat's transcript: read the stored transcript with its head, decide (build: the new
 *  transcript, "done" when it is already there, null to leave it), write from the first changed row with the head it
 *  was read with. A 409 (someone wrote meanwhile) reads again and decides again, so what is written is always decided
 *  on what is stored: the turn is never written next to a copy of itself. */
export async function writeGuarded(sessionId: number, build: (stored: WireItem[]) => WireItem[] | "done" | null)
  : Promise<"written" | "done" | "skipped"> {
  const path = `/chat/sessions/${sessionId}/messages`;
  for (let attempt = 0; attempt < MAX_WRITE_ATTEMPTS; attempt += 1) {
    const snapshot = await apiJson<{ items?: unknown; count?: unknown; last_id?: unknown }>("backend", "GET", `${path}/snapshot`);
    const stored = snapshot?.items;
    if (!Array.isArray(stored) || typeof snapshot?.count !== "number" || stored.length !== snapshot.count) {
      throw new Error(t("Sohbetin güncel kayıt başlığı okunamadı; kayıt yapılmadı."));
    }
    const next = build(stored as WireItem[]);
    if (next === "done") return "done";
    if (next === null) return "skipped";
    let from = 0;
    while (from < stored.length && from < next.length && sameRow(stored[from] as WireItem, next[from]!)) from += 1;
    try {
      await apiJson<unknown>("backend", "PATCH", path, { from_seq: from, expected_count: snapshot.count,
        expected_last_id: snapshot.last_id ?? null, items: next.slice(from) });
      rememberLoadedMessages(savedTranscripts, sessionId, next);
      return "written";
    } catch (error) {
      if (!(error instanceof ApiError && error.status === 409)) throw error;
    }
  }
  throw new Error(t("Sohbet başka bir istemcide değişmeye devam ediyor; devam turu yazılmadı."));
}

const rowOf = (item: WireItem) => JSON.stringify({ id: item.id, kind: item.kind, text: item.text ?? null, tool: item.tool ?? null,
  input: item.input ?? null, output: item.output ?? null, is_error: item.is_error ?? null, cost_usd: item.cost_usd ?? null,
  input_tokens: item.input_tokens ?? null, output_tokens: item.output_tokens ?? null, attachments: item.attachments ?? null });
const sameRow = (a: WireItem, b: WireItem) => rowOf(a) === rowOf(b);
