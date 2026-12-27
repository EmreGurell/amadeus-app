import { subscribeToChangeStream, type ChangeStreamApi } from "./change-stream.ts";

export type ChatApiStream = ChangeStreamApi;

export function subscribeToChatChanges(
  apiStream: ChatApiStream,
  onRefresh: () => void,
  onDeleted: (sessionId: number) => void,
  onTouched?: (sessionId: number, touch: { kind: "created" | "updated"; at?: string }) => void,
  // An automation's result landed in the chat (H7.2f). A backend that does not send this kind still sends `updated`.
  onDelivered?: (sessionId: number, at?: string) => void,
): () => void {
  return subscribeToChangeStream(apiStream, {
    collections: ["chat_sessions"],
    onRefresh,
    onChange: ({ entityId, kind, at }, refresh) => {
      const sessionId = Number(entityId);
      const named = Number.isSafeInteger(sessionId) && sessionId > 0;
      if (kind === "deleted") {
        if (named) onDeleted(sessionId);
        else refresh();
        return;
      }
      if (kind === "delivered") {
        if (named) onDelivered?.(sessionId, at);
        refresh();
        return;
      }
      if (named) onTouched?.(sessionId, { kind, ...(at ? { at } : {}) });
      // formatEvent has no changed-field details, so coalesce updates through the shared quiet debounce.
      refresh();
    },
  });
}
