import {
  createServerResumePoller, serverResumeRefusalText, type ServerResume, type ServerResumeAnswer, type ServerResumeView,
} from '@amadeus/chat-core';
import type { ListedTurn } from '../domain/repositories.ts';
import type { RecoveryOutcome } from './recover-server-resume.ts';

// The phone's limit card on a server whose gateway owns automatic resume: everything it shows comes from the gateway's
// intent for this limit (GET /v1/chat/resumes, matched by the limit turn's id), read by chat-core's reader on the
// desktop's schedule (when opened, right after a limit, around the fire time, bounded). Its one switch turns the intent
// on or off (PUT enabled + revision); a refused change is said in plain words, a revision conflict only refreshes. When
// the intent says "fired" the sent turn is brought into the chat (a few tries while the card is up). It never sends a
// message by itself, never reads in the background (the screen stops it), and stop() leaves no timer behind.

export const RECOVERY_TRIES = 3;
export const RECOVERY_RETRY_MS = 3_000;

export interface ServerResumeCardState {
  view: ServerResumeView;
  /** What bringing the sent turn in came to (absent until it was tried). */
  recovery?: RecoveryOutcome;
}

export interface ServerResumeCard {
  start(): void;
  /** The app came back to the foreground: read again (a read on its way is the answer). */
  focus(): void;
  /** The main switch. */
  setEnabled(enabled: boolean): void;
  state(): ServerResumeCardState;
  stop(): void;
}

export function createServerResumeCard(options: {
  limitTurnId: string | null;
  live: boolean;
  list: () => Promise<ServerResume[]>;
  update: (limitTurnId: string, body: { enabled: boolean; revision: number }) => Promise<ServerResumeAnswer>;
  turns: () => Promise<ListedTurn[]>;
  recover: (resume: ServerResume) => Promise<RecoveryOutcome>;
  onChange: (state: ServerResumeCardState) => void;
  now?: () => number;
}): ServerResumeCard {
  let current: ServerResumeCardState = {
    view: { loaded: false, resume: null, unreachable: false, busy: false, awaitingApproval: false },
  };
  let stopped = false;
  let recovering: string | undefined;
  let tries = 0;
  let settled = false;
  let retryTimer: ReturnType<typeof setTimeout> | undefined;
  const emit = (next: Partial<ServerResumeCardState>) => {
    current = { ...current, ...next };
    if (!stopped) options.onChange(current);
  };

  async function bringIn(resume: ServerResume): Promise<void> {
    if (stopped || settled || recovering) return;
    recovering = resume.firedTurnId;
    tries += 1;
    let outcome: RecoveryOutcome = 'busy';
    try { outcome = await options.recover(resume); } catch { outcome = 'busy'; }
    recovering = undefined;
    if (stopped) return;
    // Retried only when it may still work out: a busy chat or a failed read.
    settled = outcome !== 'busy';
    emit({ recovery: outcome });
    if (!settled && tries < RECOVERY_TRIES) {
      retryTimer = setTimeout(() => { retryTimer = undefined; void bringIn(resume); }, RECOVERY_RETRY_MS);
    }
  }

  function fired(resume: ServerResume): void {
    if (tries > 0 || !resume.firedTurnId) return;
    void bringIn(resume);
    // Whether the sent turn waits on an approval (the card says so; the approval card itself is in the chat).
    const turnId = resume.firedTurnId;
    options.turns().then((turns) => {
      if (stopped) return;
      poller.setAwaitingApproval((turns.find((turn) => turn.turnId === turnId)?.awaitingApproval ?? 0) > 0);
    }, () => { /* Optional detail on the card. */ });
  }

  const poller = createServerResumePoller({
    limitTurnId: options.limitTurnId, live: options.live, list: options.list, now: options.now,
    onChange: (view) => {
      emit({ view });
      if (view.resume?.status === 'fired') fired(view.resume);
    },
  });

  function answer(result: ServerResumeAnswer): void {
    if (stopped) return;
    if (result.ok) { poller.setBusy(false); poller.apply(result.resume); return; }
    // Someone changed it since it was read: show it as it is now, without an error.
    if (result.code === 'revision_mismatch') {
      poller.setBusy(false);
      if (result.resume) poller.apply(result.resume); else poller.refresh();
      return;
    }
    poller.setBusy(false, serverResumeRefusalText(result.code));
    if (result.resume) poller.apply(result.resume); else poller.refresh();
  }

  return {
    start: () => poller.start(),
    focus: () => poller.focus(),
    setEnabled(enabled) {
      const resume = poller.view().resume;
      if (!resume || poller.view().busy) return;
      poller.setBusy(true);
      void options.update(resume.limitTurnId, { enabled, revision: resume.revision }).then(answer,
        () => answer({ ok: false, status: 0, code: 'unreachable' }));
    },
    state: () => current,
    stop() {
      stopped = true;
      poller.stop();
      if (retryTimer !== undefined) clearTimeout(retryTimer);
      retryTimer = undefined;
    },
  };
}
