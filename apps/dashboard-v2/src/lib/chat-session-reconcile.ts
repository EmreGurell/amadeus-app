import { targetOfSessionId } from "@/lib/session-ref";

interface ChatRouteLike { page: string; sessionId?: number | null }

// The session ids a refresh leaves known. A chat on a server that did not answer
// is unknown, not deleted, so routes to it are kept; `null` (the refresh itself
// failed) reconciles nothing.
export function knownSessionIdsAfterRefresh(refreshedIds: readonly number[] | null, routes: readonly ChatRouteLike[],
  down: ReadonlySet<string>): number[] | null {
  if (!refreshedIds) return null;
  if (down.size === 0) return [...refreshedIds];
  const held = routes.flatMap((route) => route.page === "chat" && typeof route.sessionId === "number"
    && down.has(targetOfSessionId(route.sessionId)) ? [route.sessionId] : []);
  return [...refreshedIds, ...held];
}

// Whether the chat on screen is gone: not listed, and not merely on a server that is down.
export function chatIsDeleted(sessionId: number, refreshedIds: readonly number[], down: ReadonlySet<string>): boolean {
  return !refreshedIds.includes(sessionId) && !down.has(targetOfSessionId(sessionId));
}
