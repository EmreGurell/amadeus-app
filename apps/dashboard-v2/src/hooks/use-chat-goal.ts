import { useCallback, useEffect, useRef, useState } from "react";
import { applyGoalEvent, dismissGoal, dismissedGoalOf, goalErrorText, isGoalFinished, postChatGoalAction,
  postChatGoalBudget, readChatGoal, subscribeChatGoalEvents, type ChatGoalAction, type ChatGoalBudget,
  type ChatGoalState } from "@/lib/chat-goal";
import { targetOfSessionId } from "@/lib/session-ref";
import type { StreamEvent } from "@/lib/transcript";

interface Options {
  // draft:<id> or session:<id>, as the chat screen keys the chat.
  scope: string;
  sessionId: number | null;
  gatewaySessionId?: string | null;
  cliSessionId?: string | null;
  // The chat's turn is running; when it ends the goal is read again.
  turnActive?: boolean;
  // A goal turn the gateway started by itself that this chat is not in yet (its turn id): the chat joins it.
  onGoalTurn?: (turnId: string) => void;
  // After a read that says the gateway carries the goal on (a goal turn starts about a second after the chat's last
  // turn ended), the goal is read again after each of these delays until it names a new goal turn.
  watchDelaysMs?: readonly number[];
}

export const GOAL_TURN_WATCH_DELAYS_MS: readonly number[] = [1500, 3000, 6000];
let defaultWatchDelays: readonly number[] = GOAL_TURN_WATCH_DELAYS_MS;
/** For tests of a screen that uses the hook: the delays of the goal turn search (none = the real ones). */
export function setGoalTurnWatchDelays(next?: readonly number[]): void { defaultWatchDelays = next ?? GOAL_TURN_WATCH_DELAYS_MS; }

interface View { identity: string; goal: ChatGoalState | null; error: string | null; busy: boolean }

// The chat's goal (H7.1c) for its goal card.
// - Read from the gateway (GET /v1/chat/goal) when the chat opens and when its turn ends: the goal event of a turn's
//   end can come after its done, and the stream is read to its end anyway (use-chat-session.ts), so this read is the
//   one refresh that catches what a stream did not bring (a change made elsewhere, a stream that broke).
// - Then kept by the chat's goal events (any stream of this window that names the chat's gateway session): the event's
//   goal is what counts. A read that was out while an event came keeps the event's goal.
// - An answer for a chat the screen has left, or one a later read overtook, is dropped.
// - Pause, resume, clear and a budget change go to the endpoints; the card changes with their answer, never before it.
//   A failure is one short line on the card.
// - A gateway without goals answers nothing (lib/chat-goal.ts remembers it): no card and no error.
// - The goal turns: the gateway starts one by itself after a turn ends (no person's message). While the gateway says it
//   carries the goal on, the goal is read again after each of a few short waits; a goal turn it names that this chat
//   was not in goes to onGoalTurn (the chat screen joins it the way it joins any turn it did not send: turn recovery).
//   Once the chat is in it (its turn runs) the search stops, and the joined turn's end reads the goal again.
export function useChatGoal({ scope, sessionId, gatewaySessionId = null, cliSessionId = null, turnActive = false,
  onGoalTurn, watchDelaysMs }: Options) {
  // The chat the state belongs to. Its gateway identity becoming known (its first turn) reads again but keeps the card.
  const identity = `${scope}|${sessionId ?? ""}`;
  const [view, setView] = useState<View>({ identity, goal: null, error: null, busy: false });
  // Another chat than the state's: the state starts over (nothing of the last chat, a pending action's busy included,
  // is there when that chat is come back to).
  const fresh: View = { identity, goal: null, error: null, busy: false };
  if (view.identity !== identity) setView(fresh);
  const current: View = view.identity === identity ? view : fresh;
  const [, setDismissed] = useState(0);

  const identityRef = useRef(identity);
  identityRef.current = identity;
  const viewRef = useRef(current);
  viewRef.current = current;
  const idsRef = useRef({ gatewaySessionId, cliSessionId });
  idsRef.current = { gatewaySessionId, cliSessionId };
  const turnActiveRef = useRef(turnActive);
  turnActiveRef.current = turnActive;
  const onGoalTurnRef = useRef(onGoalTurn);
  onGoalTurnRef.current = onGoalTurn;
  const delaysRef = useRef(watchDelaysMs ?? defaultWatchDelays);
  delaysRef.current = watchDelaysMs ?? defaultWatchDelays;
  const env = sessionId === null ? undefined : targetOfSessionId(sessionId);
  const envRef = useRef(env);
  envRef.current = env;

  // Reads out, and events taken: a read's answer counts only if no later read left, and its goal only if no event (or
  // endpoint answer) came while it was out.
  const readTicket = useRef(0);
  const changes = useRef(0);
  // Goal turns this chat was in (seen while its turn ran): never handed over.
  const seenTurns = useRef(new Set<string>());
  const watch = useRef<{ attempt: number; timer: ReturnType<typeof setTimeout> | null }>({ attempt: 0, timer: null });
  // Whether the screen is still there, and which visit to the chat this is (it changes whenever the chat does): what comes
  // back from a read or an action after the screen closed or the chat was left changes nothing and starts nothing.
  const alive = useRef(true);
  const visit = useRef(0);

  const update = useCallback((forIdentity: string, change: (view: View) => View) => {
    setView((previous) => {
      const base = previous.identity === forIdentity ? previous : { identity: forIdentity, goal: null, error: null, busy: false };
      const next = change(base);
      viewRef.current = next;
      return next;
    });
  }, []);

  const stopWatch = useCallback(() => {
    if (watch.current.timer !== null) clearTimeout(watch.current.timer);
    watch.current.timer = null;
  }, []);

  const readRef = useRef<(fromWatch: boolean) => void>(() => {});

  const afterAnswer = useCallback((answer: ChatGoalState) => {
    const turnId = answer.continueTurnId;
    if (turnActiveRef.current) {
      if (turnId) seenTurns.current.add(turnId);
      return;
    }
    // Handed over on every read until the chat is in it (its turn runs and the search stops): a turn recovery that was
    // already out when the turn started does not see it, the next one does.
    if (turnId && !seenTurns.current.has(turnId)) onGoalTurnRef.current?.(turnId);
    if (!answer.continuing || answer.goal?.status !== "active") return;
    const delay = delaysRef.current[watch.current.attempt];
    if (delay === undefined) return;
    watch.current.attempt += 1;
    stopWatch();
    watch.current.timer = setTimeout(() => {
      watch.current.timer = null;
      readRef.current(true);
    }, delay);
  }, [stopWatch]);

  readRef.current = (fromWatch: boolean) => {
    const forIdentity = identityRef.current;
    const ids = idsRef.current;
    if (sessionId === null || !(ids.gatewaySessionId || ids.cliSessionId)) return;
    if (!fromWatch) { stopWatch(); watch.current.attempt = 0; }
    const ticket = ++readTicket.current;
    const changesAtStart = changes.current;
    readChatGoal({ sessionId: ids.gatewaySessionId, cliSessionId: ids.cliSessionId }, envRef.current).then((answer) => {
      if (!alive.current || identityRef.current !== forIdentity || ticket !== readTicket.current) return;
      if (!answer) {
        // A gateway that has no goals: the chat has none, unless an event came while this read was out.
        if (changes.current === changesAtStart) update(forIdentity, (previous) => ({ ...previous, goal: null }));
        return;
      }
      let next = answer;
      if (changes.current !== changesAtStart) {
        const goal = viewRef.current.goal?.goal ?? null;
        next = { ...answer, goal, continuing: answer.continuing && goal?.status === "active" };
      }
      update(forIdentity, (previous) => ({ ...previous, goal: next }));
      afterAnswer(next);
    }, (error: unknown) => {
      if (!alive.current || identityRef.current !== forIdentity) return;
      console.warn("Hedef okunamadı:", error);
    });
  };

  // A new chat: nothing of the last one's goal search goes on, and what is still out for it counts for nothing.
  useEffect(() => {
    seenTurns.current = new Set();
    visit.current += 1;
    return () => { stopWatch(); watch.current.attempt = 0; };
  }, [identity, stopWatch]);

  // The screen closing: no read or action answer after it does anything.
  useEffect(() => {
    alive.current = true;
    return () => { alive.current = false; stopWatch(); };
  }, [stopWatch]);

  // When the chat (or its gateway identity) changes, and when its turn ends.
  const lastRead = useRef<{ key: string; active: boolean } | null>(null);
  useEffect(() => {
    const key = `${identity}|${gatewaySessionId ?? ""}|${cliSessionId ?? ""}`;
    const previous = lastRead.current;
    lastRead.current = { key, active: turnActive };
    if (turnActive) stopWatch();
    if (previous?.key === key && !(previous.active && !turnActive)) return;
    readRef.current(false);
  }, [identity, gatewaySessionId, cliSessionId, turnActive, stopWatch]);

  // The chat's goal events, from any of this window's streams.
  useEffect(() => subscribeChatGoalEvents((event: StreamEvent) => {
    const known = viewRef.current.goal;
    const named = event.session_id;
    if (!named || (named !== idsRef.current.gatewaySessionId && named !== known?.sessionId)) return;
    const base: ChatGoalState = known ?? { sessionId: named, goal: null, limits: null, continuing: false, continueTurnId: "" };
    const next = applyGoalEvent(base, event);
    if (next === base) return;
    changes.current += 1;
    update(identityRef.current, (previous) => ({ ...previous, goal: next }));
  }), [update]);

  // Whether the gateway took the call (its answer is then the card's state).
  const act = async (send: (sessionId: string, env: string | undefined) => Promise<ChatGoalState>): Promise<boolean> => {
    const forIdentity = identityRef.current;
    const target = viewRef.current.goal?.sessionId || idsRef.current.gatewaySessionId;
    if (!target || viewRef.current.busy) return false;
    const forVisit = visit.current;
    const stale = () => !alive.current || identityRef.current !== forIdentity || visit.current !== forVisit;
    update(forIdentity, (previous) => ({ ...previous, busy: true, error: null }));
    try {
      const answer = await send(target, envRef.current);
      if (stale()) return false;
      changes.current += 1;
      update(forIdentity, (previous) => ({ ...previous, goal: answer, busy: false, error: null }));
      afterAnswer(answer);
      return true;
    } catch (error) {
      if (stale()) return false;
      update(forIdentity, (previous) => ({ ...previous, busy: false, error: goalErrorText(error) }));
      return false;
    }
  };
  const action = (name: ChatGoalAction) => act((id, target) => postChatGoalAction(id, name, target));

  const state = current.goal;
  const goal = state?.goal ?? null;
  const dismissed = goal !== null && isGoalFinished(goal.status) && dismissedGoalOf(scope) === goal.id;
  return {
    goal,
    limits: state?.limits ?? null,
    continuing: state?.continuing ?? false,
    visible: goal !== null && !dismissed,
    busy: current.busy,
    error: current.error,
    pause: () => action("pause"),
    resume: () => action("resume"),
    clear: () => action("clear"),
    raise: (budget: ChatGoalBudget) => act((id, target) => postChatGoalBudget(id, budget, target)),
    dismiss: () => {
      if (!goal || !isGoalFinished(goal.status)) return;
      dismissGoal(scope, goal.id);
      setDismissed((tick) => tick + 1);
    },
  };
}

export type ChatGoalControls = ReturnType<typeof useChatGoal>;
