const listeners = new Set<() => void>();
let streamingSessionIds = new Set<number>();
const activeStreamsBySessionId = new Map<number, Set<object>>();

export function getStreamingChatSessionIds(): ReadonlySet<number> {
  return streamingSessionIds;
}

export function subscribeToChatSessionRuntime(listener: () => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

export function setChatSessionStream(sessionId: number | null, stream: object, streaming: boolean): void {
  if (sessionId === null) return;
  const activeStreams = activeStreamsBySessionId.get(sessionId);
  if (streaming) {
    if (activeStreams?.has(stream)) return;
    const nextActiveStreams = activeStreams ?? new Set<object>();
    nextActiveStreams.add(stream);
    activeStreamsBySessionId.set(sessionId, nextActiveStreams);
    if (streamingSessionIds.has(sessionId)) return;
  } else {
    if (!activeStreams?.delete(stream)) return;
    if (activeStreams.size > 0) return;
    activeStreamsBySessionId.delete(sessionId);
  }

  const next = new Set(streamingSessionIds);
  if (streaming) next.add(sessionId);
  else next.delete(sessionId);
  streamingSessionIds = next;
  for (const listener of listeners) listener();
}

export interface ChatSessionStreamLifecycle {
  trackSession: (sessionId: number | null) => void;
  trackPersistence: <T>(write: Promise<T>) => Promise<T>;
  markDone: () => void;
  finishSend: () => void;
}

export function createChatSessionStreamLifecycle(stream: object): ChatSessionStreamLifecycle {
  let sessionId: number | null = null;
  let streamDone = false;
  let sendFinished = false;
  let pendingWrites = 0;
  let released = false;

  const releaseWhenSettled = () => {
    if (released || sessionId === null || !streamDone || !sendFinished || pendingWrites > 0) return;
    released = true;
    setChatSessionStream(sessionId, stream, false);
  };

  return {
    trackSession: (nextSessionId) => {
      if (nextSessionId === null || sessionId !== null || released) return;
      sessionId = nextSessionId;
      setChatSessionStream(sessionId, stream, true);
      releaseWhenSettled();
    },
    trackPersistence: (write) => {
      pendingWrites += 1;
      return write.finally(() => {
        pendingWrites -= 1;
        releaseWhenSettled();
      });
    },
    markDone: () => {
      streamDone = true;
      releaseWhenSettled();
    },
    finishSend: () => {
      sendFinished = true;
      releaseWhenSettled();
    },
  };
}

const unreadListeners = new Set<() => void>();
const UNREAD_KEY = "amadeus.v2.unreadTurns";
function loadUnread(): Set<number> {
  try { return new Set((JSON.parse(localStorage.getItem(UNREAD_KEY) ?? "[]") as unknown[])
    .filter((id): id is number => typeof id === "number" && Number.isSafeInteger(id))); }
  catch { return new Set(); }
}
let unreadSessionIds = loadUnread();
export const getUnreadChatSessionIds = (): ReadonlySet<number> => unreadSessionIds;
export function subscribeToUnreadChatSessions(listener: () => void): () => void {
  unreadListeners.add(listener);
  return () => unreadListeners.delete(listener);
}
function publishUnread(next: Set<number>) {
  unreadSessionIds = next;
  try { localStorage.setItem(UNREAD_KEY, JSON.stringify([...next])); } catch { /* Optional UI preference. */ }
  for (const listener of unreadListeners) listener();
}
export function markChatTurnRead(sessionId: number): void {
  if (!unreadSessionIds.has(sessionId)) return;
  const next = new Set(unreadSessionIds);
  next.delete(sessionId);
  publishUnread(next);
}
// A result written to a chat by an automation (H7.2f): unread unless the person has the chat open.
export function markChatResultDelivered(sessionId: number, open: boolean): void {
  if (!open) markChatTurnFinished(sessionId, false);
}
export function markChatTurnFinished(sessionId: number, visible: boolean): void {
  if (visible) { markChatTurnRead(sessionId); return; }
  if (!unreadSessionIds.has(sessionId)) publishUnread(new Set([...unreadSessionIds, sessionId]));
}
