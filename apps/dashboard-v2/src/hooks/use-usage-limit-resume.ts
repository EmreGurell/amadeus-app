import { useEffect, useSyncExternalStore } from "react";
import { listResumeIntents, runResumeClock, subscribeResumeIntents, type ResumeIntent } from "@/lib/usage-limit-resume";
import { ensureServerOwnsResume, getServerResumeCapabilityVersion, serverOwnsResume, serverResumeKnown,
  subscribeServerResumeCapability } from "@/lib/chat-resume-server";
import { targetOfSessionId } from "@/lib/session-ref";

const EMPTY: readonly ResumeIntent[] = [];

export function useResumeIntents(): readonly ResumeIntent[] {
  return useSyncExternalStore(subscribeResumeIntents, listResumeIntents, () => EMPTY);
}

// Chats that are on screen right now (a chat screen is mounted for them): they send their own due intents.
const mounted = new Map<string, number>();
const mountedListeners = new Set<() => void>();
let mountedSnapshot: ReadonlySet<string> = new Set();

function publishMounted() {
  mountedSnapshot = new Set(mounted.keys());
  for (const listener of [...mountedListeners]) listener();
}

export function useMountedResumeChat(chatKey: string | null): void {
  useEffect(() => {
    if (!chatKey) return;
    mounted.set(chatKey, (mounted.get(chatKey) ?? 0) + 1);
    publishMounted();
    return () => {
      const count = (mounted.get(chatKey) ?? 1) - 1;
      if (count <= 0) mounted.delete(chatKey); else mounted.set(chatKey, count);
      publishMounted();
    };
  }, [chatKey]);
}

function subscribeMounted(listener: () => void): () => void {
  mountedListeners.add(listener);
  return () => { mountedListeners.delete(listener); };
}

/** The server a chat key's chat lives on ("local" for this Mac). */
export function targetOfChatKey(chatKey: string): string | null {
  const match = /^session:(\d+)$/.exec(chatKey);
  return match ? targetOfSessionId(Number(match[1])) : null;
}

/** Whether a server's gateway owns automatic resume (VPS-2a), re-rendered when that becomes known. */
export function useServerOwnsResume(target: string | null | undefined): boolean {
  useSyncExternalStore(subscribeServerResumeCapability, getServerResumeCapabilityVersion, getServerResumeCapabilityVersion);
  useEffect(() => {
    if (!target) return;
    void ensureServerOwnsResume(target);
    const onFocus = () => { void ensureServerOwnsResume(target); };
    window.addEventListener("focus", onFocus);
    return () => window.removeEventListener("focus", onFocus);
  }, [target]);
  return serverOwnsResume(target);
}

/** Whether the app's own intent for chatKey may act (be sent, be told about): not while its server's answer is
 *  not known yet (the server may own it), never when the server owns it (it is dropped as soon as that is known). */
export function appMayActOnResume(chatKey: string): boolean {
  const target = targetOfChatKey(chatKey);
  return serverResumeKnown(target) && !serverOwnsResume(target);
}

/** Due or stale intents whose chat is not on screen: the app tells the person about them. */
export function useUnattendedResumes(): ResumeIntent[] {
  const intents = useResumeIntents();
  useSyncExternalStore(subscribeServerResumeCapability, getServerResumeCapabilityVersion, getServerResumeCapabilityVersion);
  const onScreen = useSyncExternalStore(subscribeMounted, () => mountedSnapshot, () => mountedSnapshot);
  return intents.filter((intent) => (intent.status === "due" || intent.status === "stale") && !onScreen.has(intent.chatKey)
    && appMayActOnResume(intent.chatKey));
}

// Looks at least this often, so a machine that slept through a timer still wakes its intents soon after.
const CLOCK_POLL_MS = 60_000;

/** The app-level clock: mount once (App). Marks intents due (or stale) when their time comes. The servers of the
 *  stored intents are asked whether their gateway owns the resume: their intents are then dropped, unsent. */
export function useUsageLimitResumeClock(): void {
  const intents = useResumeIntents();
  useEffect(() => {
    const servers = new Set(intents.flatMap((intent) => { const target = targetOfChatKey(intent.chatKey); return target ? [target] : []; }));
    for (const target of servers) void ensureServerOwnsResume(target);
  }, [intents]);
  useEffect(() => {
    let timer: number | undefined;
    const tick = () => {
      if (timer !== undefined) window.clearTimeout(timer);
      const wakeAt = runResumeClock(Date.now());
      const delay = wakeAt === undefined ? CLOCK_POLL_MS : Math.max(250, Math.min(CLOCK_POLL_MS, wakeAt - Date.now() + 50));
      timer = window.setTimeout(tick, delay);
    };
    tick();
    const onVisible = () => { if (document.visibilityState === "visible") tick(); };
    document.addEventListener("visibilitychange", onVisible);
    return () => { if (timer !== undefined) window.clearTimeout(timer); document.removeEventListener("visibilitychange", onVisible); };
  }, [intents]);
}
