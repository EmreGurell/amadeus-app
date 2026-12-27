import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import type { TranscriptItem } from "@amadeus/chat-core/transcript";
import { useSessionVisible } from "@/components/ui/session-visibility";
import { computerCalls, computerErrorText, postChatComputer, readChatComputer, type ChatComputer, type ComputerAction } from "@/lib/chat-computer";
import { targetOfSessionId } from "@/lib/session-ref";

interface Options {
  sessionId: number | null;
  gatewaySessionId?: string | null;
  cliSessionId?: string | null;
  turnActive?: boolean;
  items?: readonly TranscriptItem[];
  /** How many computer calls there were, where there is no transcript to count them in: a sub-agent (H9.1j). */
  calls?: number;
  /** The chat is on screen. */
  shown?: boolean;
}
interface View { sessionId: number | null; live: ChatComputer | null; error: string | null; pending: ComputerAction | null }

const TURN_MS = 1200;
const IDLE_MS = 15_000;

// What the chat's bot does in an app (H9.1h). Asked only in a chat whose bot used one: often while a turn runs, slowly while there
// is something to show, and not at all otherwise, until the next call.
export function useChatComputer({ sessionId, gatewaySessionId = null, cliSessionId = null, turnActive = false, items, calls: counted = 0, shown = true }: Options) {
  const calls = useMemo(() => items ? computerCalls(items) : counted, [items, counted]);
  const fresh: View = { sessionId, live: null, error: null, pending: null };
  const [stored, setView] = useState<View>(fresh);
  const view = stored.sessionId === sessionId ? stored : fresh;
  const visible = useSessionVisible() && shown;
  const env = sessionId === null ? undefined : targetOfSessionId(sessionId);
  const now = useRef({ sessionId, view, env, turnActive });
  now.current = { sessionId, view, env, turnActive };
  const change = useCallback((mine: number | null, next: Partial<View>) => {
    if (now.current.sessionId !== mine) return;
    setView((old) => ({ ...(old.sessionId === mine ? old : { live: null, error: null, pending: null }), ...next, sessionId: mine }));
  }, []);
  // Bumped by every POST's answer: a read that began before it says nothing any more.
  const epoch = useRef(0);
  const wake = useRef<() => void>(() => {});
  const active = visible && sessionId !== null && calls > 0 && Boolean(gatewaySessionId || cliSessionId);
  useEffect(() => {
    if (!active) return;
    let stopped = false;
    let reading = false;
    let again = false;
    let timer: ReturnType<typeof setTimeout> | undefined;
    const read = async () => {
      if (stopped) return;
      if (reading) { again = true; return; }
      clearTimeout(timer);
      reading = true;
      again = false;
      const mine = epoch.current;
      let delay: number | null = IDLE_MS;
      try {
        const live = await readChatComputer({ sessionId: gatewaySessionId, cliSessionId }, now.current.env);
        if (stopped) return;
        if (mine === epoch.current) change(sessionId, { live });
        delay = live === null ? null : now.current.turnActive || live.busy ? TURN_MS : live.open ? IDLE_MS : null;
      } catch { /* the next read tries again */ } finally { reading = false; }
      if (stopped) return;
      if (again) void read();
      else if (delay !== null) timer = setTimeout(() => { void read(); }, delay);
    };
    wake.current = () => { void read(); };
    void read();
    return () => { stopped = true; clearTimeout(timer); wake.current = () => {}; };
  }, [active, sessionId, gatewaySessionId, cliSessionId, change]);
  // One call more, or the turn's start or end: read now.
  const reason = `${calls}|${turnActive}`;
  const lastReason = useRef(reason);
  useEffect(() => {
    if (lastReason.current === reason) return;
    lastReason.current = reason;
    wake.current();
  }, [reason]);

  const act = useCallback(async (action: ComputerAction) => {
    const { sessionId: mine, view: { live, pending }, env: target } = now.current;
    const id = live?.sessionId || gatewaySessionId;
    if (!id || pending) return;
    change(mine, { pending: action, error: null });
    try {
      const next = await postChatComputer(id, action, target);
      epoch.current++;
      change(mine, { live: next, pending: null });
    } catch (error) {
      change(mine, { pending: null, error: computerErrorText(error) });
    }
    wake.current();
  }, [change, gatewaySessionId]);
  return { live: view.live?.open ? view.live : null, error: view.error, pending: view.pending, act };
}
export type ChatComputerControls = ReturnType<typeof useChatComputer>;
