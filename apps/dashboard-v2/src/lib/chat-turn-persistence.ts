import { ApiError, apiJson } from "@/lib/api";
import { saveMessages, type SavedTranscripts } from "@/lib/chat-message-store";
import type { WireItem } from "@/lib/transcript";

export const pendingMessageWrites = new Map<number, Promise<void>>();

// What each recently used chat last saved, so the next save sends only the difference.
export const savedTranscripts: SavedTranscripts = new Map();

interface PendingPersistence {
  save: (messages: WireItem[]) => Promise<void>;
  release: () => void;
}

export function registerPendingPersistence(sessionId: number): PendingPersistence {
  const previous = pendingMessageWrites.get(sessionId) ?? Promise.resolve();
  let resolveFinished!: () => void;
  const finished = new Promise<void>((resolve) => { resolveFinished = resolve; });
  const pending = previous.then(() => finished);
  pendingMessageWrites.set(sessionId, pending);
  void pending.then(() => {
    if (pendingMessageWrites.get(sessionId) === pending) pendingMessageWrites.delete(sessionId);
  });
  let writes = previous;
  const release = () => { void writes.then(resolveFinished); };
  return {
    save: (messages) => {
      const write = writes.then(() => saveMessages({
        sessionId, messages, saved: savedTranscripts,
        send: (method, path, body) => apiJson<unknown>("backend", method, path, body),
        isConflict: (error) => error instanceof ApiError && error.status === 409,
      }));
      writes = write.then(() => undefined, () => undefined);
      return write;
    },
    release,
  };
}

