import { toWire, type TranscriptItem } from '@amadeus/chat-core';
import type { ApprovalMode, MobileConnectionConfig } from '../domain/entities.ts';
import { TranscriptConflictError } from '../domain/errors.ts';
import type { ChatLibraryRepository, ChatMessagesRepository } from '../domain/repositories.ts';

const MAX_ATTEMPTS = 3;
const TITLE_LIMIT = 120;

export interface ChatPersistTarget { agentId: string | null; brand: string; model?: string; accountId?: string; effort?: string; chatProjectId?: number }
export interface ChatPersistSnapshot { items: TranscriptItem[]; cliSessionId?: string }

export interface ChatPersister {
  readonly sessionId: number | null;
  save(snapshot: ChatPersistSnapshot): Promise<void>;
  // Waits for the saves already asked for (resolves even when one failed).
  settled(): Promise<void>;
  // The transcript on screen was replaced by the stored one (`count` wire items): those are saved, the next save
  // appends only what comes after them. Queued behind earlier saves.
  // `reconcile`: some of what comes after them may be stored
  // already (another client writes the same turn), so the next save looks at the stored ids.
  resync(count: number, reconcile?: boolean): Promise<void>;
}

// The gateway stream does not store the chat; the client writes it, as the
// desktop does: create the session row after the first turn, then append only
// the items the server has not seen, guarded by the head it just read. Append
// only (mobile never edits stored items), so a conflict re-reads the head and
// puts the new tail after whatever another client wrote.
export function createChatPersister(
  deps: { library: Pick<ChatLibraryRepository, 'sessions' | 'createSession'>; messages: ChatMessagesRepository; getConfig: () => MobileConnectionConfig | null },
  init: { sessionId: number | null; savedCount: number; target: ChatPersistTarget;
    // Asked when the row is created.
    approvalMode?: () => ApprovalMode },
): ChatPersister {
  let sessionId = init.sessionId;
  let saved = init.savedCount;
  let queue: Promise<void> = Promise.resolve();
  // An append that failed without a definite 409 may still have been written (a lost response).
  let uncertain = false;
  // Same for the session row: a lost POST response may have created it.
  let createUncertain = false;

  async function write(snapshot: ChatPersistSnapshot): Promise<void> {
    const wire = toWire(snapshot.items);
    if (wire.length <= saved) return;
    const config = deps.getConfig();
    if (!config) throw new Error('Cihaz eşleşmesi yok.');
    if (sessionId === null) {
      // No CLI identity yet (the turn failed before the session event): nothing to key a row on. The next turn saves it all.
      if (!snapshot.cliSessionId) return;
      const title = (wire.find((item) => item.kind === 'user')?.text ?? '').trim().slice(0, TITLE_LIMIT) || 'Yeni sohbet';
      const existing = createUncertain
        ? (await deps.library.sessions(config)).find((row) => row.cliSessionId === snapshot.cliSessionId)
        : undefined;
      try {
        const record = existing ?? await deps.library.createSession(config, {
          agentId: init.target.agentId, brand: init.target.brand,
          ...(init.target.model ? { model: init.target.model } : {}),
          ...(init.target.accountId ? { accountId: init.target.accountId } : {}),
          ...(init.target.effort ? { effort: init.target.effort } : {}),
          ...(init.target.chatProjectId !== undefined ? { chatProjectId: init.target.chatProjectId } : {}),
          ...(init.approvalMode ? { approvalMode: init.approvalMode() } : {}),
          cliSessionId: snapshot.cliSessionId, title,
        });
        sessionId = record.id;
        createUncertain = false;
      } catch (error) {
        createUncertain = true;
        throw error;
      }
    }
    for (let attempt = 0; attempt < MAX_ATTEMPTS; attempt += 1) {
      // One snapshot gives the guard and the stored ids together. After an ambiguous failure the ids reconcile
      // the tail, so a write that did land is not repeated.
      const head = await deps.messages.snapshot(config, sessionId);
      const stored = uncertain ? new Set(head.itemIds) : null;
      const tail = wire.slice(saved).filter((item) => !stored || !item.id || !stored.has(item.id));
      if (tail.length === 0) { saved = wire.length; uncertain = false; return; }
      try {
        await deps.messages.append(config, sessionId, { count: head.count, lastId: head.lastId }, tail);
        saved = wire.length;
        uncertain = false;
        return;
      } catch (error) {
        if (!(error instanceof TranscriptConflictError)) { uncertain = true; throw error; }
        // Another client wrote in between, and it may have written the same items (a server's resume turn the desktop
        // recovered too): the next attempt leaves out every id the server already has.
        uncertain = true;
      }
    }
    throw new Error('Sohbet başka bir istemcide değişmeye devam ediyor; kaydedilemedi.');
  }

  return {
    get sessionId() { return sessionId; },
    // Saves run one after another so a late one never races an earlier one's bookkeeping.
    save(snapshot) {
      const run = queue.then(() => write(snapshot));
      queue = run.catch(() => {});
      return run;
    },
    settled() { return queue; },
    resync(count, reconcile = false) {
      const run = queue.then(() => { saved = count; uncertain = reconcile; });
      queue = run;
      return run;
    },
  };
}
