import { useCallback, useEffect, useRef, useState } from "react";
import { cancelChatWakeup, cancelSubagentWake, readChatWakeup, stopBackgroundWorkflow, subscribeChatNoticeHints, wakeupErrorText, type BackgroundWorkflow, type ChatWakeup, type SubagentWake } from "@/lib/chat-wakeup";
import { targetOfSessionId } from "@/lib/session-ref";

interface Options {
  sessionId: number | null;
  gatewaySessionId?: string | null;
  cliSessionId?: string | null;
  // The chat's turn is running; when it ends the wakeup is read again.
  turnActive?: boolean;
}

interface View { identity: string; gatewayId: string; wakeup: ChatWakeup | null; subagent: SubagentWake | null; workflow: BackgroundWorkflow | null; error: string | null; busy: boolean }

// How long past its time the wakeup's one re-read waits: the gateway's clock and this one need not agree to the second.
const REREAD_SLACK_MS = 1000;
// The longest a timer may be set (setTimeout's own limit); a wakeup is at most 24 hours away.
const MAX_TIMER_MS = 2 ** 31 - 1;
// While sub-agent results wait to wake the chat (H6.1d) the strip is read again at this gap: the wait is short (a busy chat's
// turn, a few seconds of gathering) and nothing tells the client when it ends. Only while one is pending.
const SUBAGENT_REREAD_MS = 5000;
// The same while a background workflow goes on, which may take an hour.
const WORKFLOW_REREAD_MS = 15_000;

// The pending wakeup of the chat (H7.2e) for its strip above the composer.
// - Read (GET /v1/chat/wakeup) when the chat opens, when its turn ends and when a notice reaches it (the model's "wakeup
//   set" line comes on the turn's stream): no polling, an idle open chat sends nothing.
// - One timer per pending wakeup, set to its time: then the strip goes and the wakeup is read once more (a chain's next
//   wakeup is there, or nothing). A wakeup that is already past when read is not drawn and sets no timer.
// - Cancel goes to the endpoint and the strip changes with its answer, never before it. A failure is one line; a cancel
//   that lost the race to the wakeup's start (409) or found none (404) reads the strip again.
// - A gateway without wakeups (no route) draws nothing and says nothing; lib/chat-wakeup.ts remembers it.
export function useChatWakeup({ sessionId, gatewaySessionId = null, cliSessionId = null, turnActive = false }: Options) {
  const identity = `${sessionId ?? ""}`;
  const fresh: View = { identity, gatewayId: "", wakeup: null, subagent: null, workflow: null, error: null, busy: false };
  const [view, setView] = useState<View>(fresh);
  if (view.identity !== identity) setView(fresh);
  const current: View = view.identity === identity ? view : fresh;
  const [, setTick] = useState(0);

  const identityRef = useRef(identity);
  identityRef.current = identity;
  const viewRef = useRef(current);
  viewRef.current = current;
  const idsRef = useRef({ gatewaySessionId, cliSessionId });
  idsRef.current = { gatewaySessionId, cliSessionId };
  const env = sessionId === null ? undefined : targetOfSessionId(sessionId);
  const envRef = useRef(env);
  envRef.current = env;
  const ticket = useRef(0);
  const timer = useRef<ReturnType<typeof setTimeout> | null>(null);
  const alive = useRef(true);
  // The read that is out (its ticket) and whether another was asked for meanwhile: those join into one follow-up read.
  const inFlight = useRef<number | null>(null);
  const followUp = useRef<{ clearError: boolean } | null>(null);
  // What the last effect run read for (the chat, and whether its turn was active): when the chat opens, and when its turn ends.
  const lastRead = useRef<{ key: string; active: boolean } | null>(null);

  const update = useCallback((forIdentity: string, change: (view: View) => View) => {
    setView((previous) => {
      const base = previous.identity === forIdentity ? previous : { identity: forIdentity, gatewayId: "", wakeup: null, subagent: null, workflow: null, error: null, busy: false };
      const next = change(base);
      viewRef.current = next;
      return next;
    });
  }, []);
  const stopTimer = useCallback(() => {
    if (timer.current !== null) clearTimeout(timer.current);
    timer.current = null;
  }, []);

  const readRef = useRef<(clearError: boolean) => void>(() => {});
  readRef.current = (clearError: boolean) => {
    const forIdentity = identityRef.current;
    const ids = idsRef.current;
    if (sessionId === null || !(ids.gatewaySessionId || ids.cliSessionId)) return;
    // A read of this chat is out: this one joins its follow-up (a read for another chat no longer counts, its ticket is stale).
    if (inFlight.current !== null && inFlight.current === ticket.current) {
      followUp.current = { clearError: clearError || (followUp.current?.clearError ?? false) };
      return;
    }
    followUp.current = null;
    const mine = ++ticket.current;
    inFlight.current = mine;
    const settled = () => {
      if (inFlight.current !== mine) return;
      inFlight.current = null;
      const next = followUp.current;
      followUp.current = null;
      if (next && alive.current && identityRef.current === forIdentity) readRef.current(next.clearError);
    };
    const apply = (answer: Awaited<ReturnType<typeof readChatWakeup>>) => {
      if (!alive.current || identityRef.current !== forIdentity || mine !== ticket.current) return;
      stopTimer();
      const wakeup = answer?.wakeup ?? null;
      const subagent = answer?.subagent ?? null;
      const workflow = answer?.workflow ?? null;
      update(forIdentity, (previous) => ({ ...previous, wakeup, subagent, workflow, gatewayId: answer?.sessionId || previous.gatewayId,
        error: clearError ? null : previous.error }));
      // One timer for whichever comes first: the wakeup's time, or the next look at waiting sub-agent results.
      let delay: number | null = null;
      if (wakeup) {
        const wait = Date.parse(wakeup.wakeAt) - Date.now();
        // Already past (the gateway is starting it, or waits for a busy chat): not drawn, nothing to wait for.
        if (wait > 0) delay = Math.min(wait + REREAD_SLACK_MS, MAX_TIMER_MS);
      }
      if (subagent) delay = delay === null ? SUBAGENT_REREAD_MS : Math.min(delay, SUBAGENT_REREAD_MS);
      if (workflow) delay = delay === null ? WORKFLOW_REREAD_MS : Math.min(delay, WORKFLOW_REREAD_MS);
      if (delay === null) return;
      timer.current = setTimeout(() => {
        timer.current = null;
        if (!alive.current || identityRef.current !== forIdentity) return;
        setTick((value) => value + 1);
        readRef.current(false);
      }, delay);
    };
    // The answer is applied first, then the joined follow-up read (if any) starts: its ticket would drop this answer.
    readChatWakeup({ sessionId: ids.gatewaySessionId, cliSessionId: ids.cliSessionId }, envRef.current).then(
      (answer) => { try { apply(answer); } finally { settled(); } },
      (error: unknown) => {
        try {
          if (!alive.current || identityRef.current !== forIdentity) return;
          console.warn("Uyandırma okunamadı:", error);
        } finally { settled(); }
      });
  };

  // Another chat: nothing of the last one's wakeup goes on, and what is still out for it counts for nothing.
  useEffect(() => {
    ticket.current += 1;
    return () => { stopTimer(); };
  }, [identity, stopTimer]);
  useEffect(() => {
    alive.current = true;
    // Set up again (StrictMode, or a remount): the read that was out is dropped by the new ticket, so the chat counts as
    // not read yet and the effect below reads it again.
    return () => { alive.current = false; stopTimer(); lastRead.current = null; inFlight.current = null; followUp.current = null; };
  }, [stopTimer]);

  // When the chat (or its gateway identity) changes, and when its turn ends.
  useEffect(() => {
    const key = `${identity}|${gatewaySessionId ?? ""}|${cliSessionId ?? ""}`;
    const previous = lastRead.current;
    lastRead.current = { key, active: turnActive };
    if (turnActive) return;
    const opened = previous?.key !== key;
    if (!opened && !previous?.active) return;
    readRef.current(!opened);
  }, [identity, gatewaySessionId, cliSessionId, turnActive]);

  // A notice reached this chat: read again, whatever its turn is doing.
  useEffect(() => subscribeChatNoticeHints((noticed) => {
    if (sessionId !== null && noticed === sessionId) readRef.current(true);
  }), [sessionId]);

  const cancel = async (): Promise<boolean> => {
    const forIdentity = identityRef.current;
    const target = viewRef.current.gatewayId || idsRef.current.gatewaySessionId;
    if (!target || viewRef.current.busy) return false;
    update(forIdentity, (previous) => ({ ...previous, busy: true, error: null }));
    const stale = () => !alive.current || identityRef.current !== forIdentity;
    try {
      const answer = await cancelChatWakeup(target, envRef.current);
      if (stale()) return false;
      stopTimer();
      update(forIdentity, (previous) => ({ ...previous, wakeup: answer.wakeup, busy: false, error: null }));
      return true;
    } catch (error) {
      if (stale()) return false;
      const status = (error as { status?: unknown } | null)?.status;
      // 404: nothing was pending any more; 409: its turn is just starting. The strip is read again either way.
      const gone = status === 404;
      update(forIdentity, (previous) => ({ ...previous, busy: false, error: gone ? null : wakeupErrorText(error) }));
      if (gone || status === 409) readRef.current(false);
      return false;
    }
  };

  // Cancel the waiting sub-agent results (the chat is not woken for them) or stop the background workflow. Same rules as
  // cancel above; the strip is read again, as the other of the two may still need its timer.
  const end = async (request: typeof cancelSubagentWake): Promise<boolean> => {
    const forIdentity = identityRef.current;
    const target = viewRef.current.gatewayId || idsRef.current.gatewaySessionId;
    if (!target || viewRef.current.busy) return false;
    update(forIdentity, (previous) => ({ ...previous, busy: true, error: null }));
    const stale = () => !alive.current || identityRef.current !== forIdentity;
    try {
      const answer = await request(target, envRef.current);
      if (stale()) return false;
      stopTimer();
      update(forIdentity, (previous) => ({ ...previous, wakeup: answer.wakeup, subagent: answer.subagent, workflow: answer.workflow, busy: false, error: null }));
      if (answer.wakeup || answer.subagent || answer.workflow) readRef.current(false);
      return true;
    } catch (error) {
      if (stale()) return false;
      const status = (error as { status?: unknown } | null)?.status;
      // 404: nothing waited any more (the turn started, or it was collected): the strip is read again.
      const gone = status === 404;
      update(forIdentity, (previous) => ({ ...previous, busy: false, error: gone ? null : wakeupErrorText(error) }));
      if (gone) readRef.current(false);
      return false;
    }
  };

  const wakeup = current.wakeup;
  return {
    subagent: current.subagent,
    cancelSubagent: () => end(cancelSubagentWake),
    workflow: current.workflow,
    stopWorkflow: () => end(stopBackgroundWorkflow),
    wakeup,
    // Drawn only while its time is ahead: a past one is on its way (or gone) and the timer reads it again.
    visible: wakeup !== null && Date.parse(wakeup.wakeAt) > Date.now(),
    busy: current.busy,
    error: current.error,
    cancel,
  };
}

export type ChatWakeupControls = ReturnType<typeof useChatWakeup>;
