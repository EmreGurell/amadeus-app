import { useCallback, useEffect, useRef, useState } from "react";
import { useSessionVisible } from "@/components/ui/session-visibility";
import { BROWSER_MAX_INPUTS, BrowserPictures, browserErrorText, postChatBrowser, queueInput, readChatBrowser, samePage, type BrowserAction, type BrowserInput, type ChatBrowser } from "@/lib/chat-browser";
import { targetOfSessionId } from "@/lib/session-ref";

interface Options {
  sessionId: number | null;
  gatewaySessionId?: string | null;
  cliSessionId?: string | null;
  turnActive?: boolean;
  /** Browser calls in the transcript; none: the chat never asks. */
  calls: number;
  /** Whose page, when not the chat's own bot's: a sub-agent's session (H9.1f). */
  part?: string;
  /** The chat is on screen. */
  shown?: boolean;
}
interface View { identity: string; page: ChatBrowser | null; error: string | null; pending: BrowserAction | null }

// The least time from one picture to the next, from a gateway that answers when there is something new.
const STREAM_MS = 25;
const STREAM_CARD_MS = 80;
// From one that takes a picture when asked.
const CONTROL_MS = 350;
const WATCH_MS = 900;
const CARD_TURN_MS = 1500;
const CARD_IDLE_MS = 8000;
const TURN_MS = 3000;
const IDLE_MS = 15_000;

// The chat's browser page (H9.1c) for the strip above the composer and the live view.
// - Asked only in a chat whose bot used the browser, one read at a time, each set after the last one's answer; pictures
//   only while the card or the large view is shown. While something may happen in it the gateway holds the question until
//   it does, which makes the pictures a stream; they go to `pictures`, not through the chat's state. With no page open and no turn running it stops until the bot uses the browser again.
// - What the person does is sent in order, one request at a time; what comes meanwhile joins the next one.
export function useChatBrowser({ sessionId, gatewaySessionId = null, cliSessionId = null, turnActive = false, calls, part = "", shown = true }: Options) {
  const identity = `${sessionId ?? ""}${part && `|${part}`}`;
  const fresh = (): View => ({ identity, page: null, error: null, pending: null });
  const [stored, setView] = useState<View>(fresh);
  const view = stored.identity === identity ? stored : fresh();
  // watching: the picture card is shown (put away: a small pill, no pictures); large: the big view is open.
  const [watching, setWatching] = useState(true);
  const [large, setLarge] = useState(false);
  const visible = useSessionVisible() && shown;
  const env = sessionId === null ? undefined : targetOfSessionId(sessionId);
  const live = useRef({ identity, view, env, watching, large, turnActive, gatewaySessionId, cliSessionId });
  live.current = { identity, view, env, watching, large, turnActive, gatewaySessionId, cliSessionId };
  const holder = useRef({ identity, pictures: new BrowserPictures() });
  if (holder.current.identity !== identity) holder.current = { identity, pictures: new BrowserPictures() };
  const pictures = holder.current.pictures;
  const alive = useRef(true);
  useEffect(() => { alive.current = true; return () => { alive.current = false; }; }, []);
  useEffect(() => { setWatching(true); setLarge(false); }, [identity]);

  const change = useCallback((forIdentity: string, next: (view: View) => View) => {
    if (!alive.current || live.current.identity !== forIdentity) return;
    setView((previous) => next(previous.identity === forIdentity ? previous
      : { identity: forIdentity, page: null, error: null, pending: null }));
  }, []);
  const show = useCallback((forIdentity: string, page: ChatBrowser | null, rest: Partial<View> = {}) => {
    if (holder.current.identity === forIdentity) holder.current.pictures.take(page);
    change(forIdentity, (old) => samePage(old.page, page) && Object.keys(rest).length === 0 ? old : { ...old, page, ...rest });
  }, [change]);

  // --- reading
  const wake = useRef<() => void>(() => {});
  const active = visible && sessionId !== null && calls > 0 && Boolean(gatewaySessionId || cliSessionId);
  // Bumped by every POST: an answer that was on its way before it says nothing about what came after.
  const epoch = useRef(0);
  useEffect(() => {
    if (!active) return;
    const forIdentity = identity;
    let stopped = false;
    let timer: ReturnType<typeof setTimeout> | null = null;
    let reading = false;
    let again = false;
    const read = async () => {
      if (stopped) return;
      if (reading) { again = true; return; }
      if (timer) clearTimeout(timer);
      timer = null;
      reading = true;
      again = false;
      const now = live.current;
      const mine = epoch.current;
      let delay: number | null = IDLE_MS;
      const began = Date.now();
      try {
        const hidden = document.visibilityState === "hidden";
        const stream = now.large || now.turnActive || now.view.page?.control === true;
        const page = await readChatBrowser({ sessionId: now.gatewaySessionId, cliSessionId: now.cliSessionId }, (now.watching || now.large) && !hidden, now.env,
          stream ? holder.current.pictures.mark : null);
        if (stopped) return;
        if (mine === epoch.current) {
          show(forIdentity, page);
          if (!page?.open) { setWatching(true); setLarge(false); }
        }
        const state = live.current;
        if (page === null) delay = null;
        else if (!page.open) delay = state.turnActive ? TURN_MS : null;
        else if (hidden) delay = IDLE_MS;
        else if (page.mark) delay = Math.max(0, (state.large ? STREAM_MS : STREAM_CARD_MS) - (Date.now() - began));
        else if (state.large) delay = page.control ? CONTROL_MS : WATCH_MS;
        else if (state.watching) delay = state.turnActive || page.control ? CARD_TURN_MS : CARD_IDLE_MS;
        else delay = state.turnActive ? TURN_MS : IDLE_MS;
      } catch (error) {
        if (!stopped && live.current.large) change(forIdentity, (old) => ({ ...old, error: browserErrorText(error) }));
        delay = live.current.large ? TURN_MS : IDLE_MS;
      } finally {
        reading = false;
      }
      if (stopped) return;
      if (again) void read();
      else if (delay !== null) timer = setTimeout(() => { void read(); }, delay);
    };
    wake.current = () => { void read(); };
    void read();
    const seen = () => { if (document.visibilityState !== "hidden") void read(); };
    document.addEventListener("visibilitychange", seen);
    return () => { stopped = true; if (timer) clearTimeout(timer); wake.current = () => {}; document.removeEventListener("visibilitychange", seen); };
  }, [active, identity, gatewaySessionId, cliSessionId, change, show]);
  // A browser call more, the turn's start or end, or somebody looks: read now.
  const reason = `${calls}|${turnActive}|${watching}|${large}`;
  const lastReason = useRef(reason);
  useEffect(() => {
    if (lastReason.current === reason) return; // the opening read is the effect's above
    lastReason.current = reason;
    wake.current();
  }, [reason]);

  // --- acting
  const queue = useRef<{ identity: string; turn: string; inputs: BrowserInput[]; sending: boolean; sent: Promise<void> }>(
    { identity, turn: "", inputs: [], sending: false, sent: Promise.resolve() });
  // Another chat: what was typed for the last one goes nowhere.
  if (queue.current.identity !== identity) queue.current = { identity, turn: "", inputs: [], sending: false, sent: Promise.resolve() };
  const act = useCallback(async (action: BrowserAction): Promise<boolean> => {
    const now = live.current;
    const id = now.view.page?.sessionId || now.gatewaySessionId;
    if (!id || now.view.pending) return false;
    const forIdentity = now.identity;
    change(forIdentity, (old) => ({ ...old, pending: action, error: null }));
    try {
      if (action === "release" || action === "remember") await queue.current.sent; // what was typed is the person's still
      else queue.current.inputs = [];
      if (live.current.identity !== forIdentity) return false;
      const page = await postChatBrowser(id, action, null, now.env);
      epoch.current++;
      show(forIdentity, page, { pending: null });
      wake.current();
      return true;
    } catch (error) {
      change(forIdentity, (old) => ({ ...old, pending: null, error: browserErrorText(error) }));
      wake.current();
      return false;
    }
  }, [change, show]);

  const input = useCallback((next: BrowserInput) => {
    const now = live.current;
    const turn = now.view.page?.turn ?? "";
    // Another turn of the person's: what the last one left goes nowhere.
    if (queue.current.turn !== turn) queue.current = { identity: now.identity, turn, inputs: [], sending: false, sent: Promise.resolve() };
    const q = queue.current;
    const id = now.view.page?.sessionId || now.gatewaySessionId;
    if (!id || !now.view.page?.control || now.view.pending) return;
    q.inputs = queueInput(q.inputs, next);
    if (q.sending) return;
    q.sending = true;
    q.sent = (async () => {
      try {
        while (q.inputs.length > 0 && queue.current === q && alive.current) {
          const batch = q.inputs.slice(0, BROWSER_MAX_INPUTS);
          q.inputs = q.inputs.slice(BROWSER_MAX_INPUTS);
          // After a click or a key the page may be another: a picture asked for before says nothing any more. Typing and
          // scrolling come in a stream, which must not hold every picture back.
          if (batch.some((one) => one.type !== "text" && one.type !== "scroll")) epoch.current++;
          await postChatBrowser(id, "input", { turn, inputs: batch }, now.env);
          change(q.identity, (old) => old.error ? { ...old, error: null } : old);
          wake.current();
        }
      } catch (error) {
        q.inputs = []; // the rest was meant for a page that did not get what came before it
        change(q.identity, (old) => ({ ...old, error: browserErrorText(error) }));
        wake.current();
      } finally {
        q.sending = false;
      }
    })();
  }, [change]);

  // Fits the page's height to where it is watched; 0: its own size again. In order, and never worth an error line.
  // A long step of the bot (a download) can outlast the gateway's wait: the size wanted last is asked for again.
  const pageId = view.page?.sessionId || gatewaySessionId;
  const sizing = useRef<Promise<unknown>>(Promise.resolve());
  const wanted = useRef({ pageId: "", height: 0 });
  const resize = useCallback((height: number) => {
    if (!pageId) return;
    const mine = { pageId, height };
    wanted.current = mine;
    sizing.current = sizing.current.then(async () => {
      for (let tries = 0; tries < 6 && (tries === 0 || wanted.current === mine); tries++) {
        try { await postChatBrowser(pageId, "size", { height }, env); return; }
        catch (error) { if ((error as { status?: unknown } | null)?.status !== 504) return; }
      }
    });
  }, [pageId, env]);

  return { page: view.page?.open ? view.page : null, pictures, error: view.error, pending: view.pending,
    watching, setWatching, large, setLarge, act, input, resize };
}
export type ChatBrowserControls = ReturnType<typeof useChatBrowser>;
