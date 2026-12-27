import { t } from "@amadeus/chat-core/i18n";
export interface ChatDeletionTarget {
  id: number;
  title: string;
  hasBranches: boolean;
}

export function chatDeletionTarget(thread: ChatDeletionTarget): ChatDeletionTarget {
  return { id: thread.id, title: thread.title, hasBranches: thread.hasBranches };
}

export function chatDeletionPath(sessionId: number): string {
  return `/chat/sessions/${sessionId}`;
}

export function chatDeletionDisabled(streaming: boolean, deleting: boolean): boolean {
  return streaming || deleting;
}

export function shouldNavigateAfterChatDeletion(activeSessionId: number | null, deletedSessionId: number): boolean {
  return activeSessionId === deletedSessionId;
}

export function newChatRoute(draftId: number) {
  return { page: "chat" as const, sessionId: null, draftId };
}

export async function requestChatDeletion(
  sessionId: number,
  request: (path: string) => Promise<unknown>,
): Promise<void> {
  await request(chatDeletionPath(sessionId));
}

export const ATTACHMENT_RELEASE_INTERVAL_MS = 60 * 60 * 1000;
const MAX_ATTACHMENT_RELEASE_BATCHES_PER_CYCLE = 10;

function dueIds(response: unknown): string[] {
  if (typeof response !== "object" || response === null || !("ids" in response)
    || !Array.isArray((response as { ids?: unknown }).ids)) {
    throw new Error(t("Ek bırakma kuyruğu yanıtı geçersiz"));
  }
  return [...new Set((response as { ids: unknown[] }).ids.filter((id): id is string => typeof id === "string"))];
}

export async function releaseDueChatAttachments(actions: {
  getDue: () => Promise<unknown>;
  release: (ids: string[]) => Promise<unknown>;
  acknowledge: (ids: string[]) => Promise<unknown>;
}): Promise<string[]> {
  const released: string[] = [];
  for (let batch = 0; batch < MAX_ATTACHMENT_RELEASE_BATCHES_PER_CYCLE; batch += 1) {
    const ids = dueIds(await actions.getDue());
    if (ids.length === 0) break;
    await actions.release(ids);
    await actions.acknowledge(ids);
    released.push(...ids);
  }
  return released;
}

function messageField(value: unknown): string | null {
  if (typeof value === "string" && value.trim()) return value.trim();
  if (Array.isArray(value) && value.every((item) => typeof item === "string")) {
    const message = value.join(" · ").trim();
    return message || null;
  }
  return null;
}

export function chatDeletionErrorMessage(error: unknown): string {
  const errorRecord = typeof error === "object" && error !== null
    ? error as { body?: unknown; message?: unknown }
    : null;
  const body = typeof errorRecord?.body === "string"
    ? errorRecord.body
    : typeof errorRecord?.message === "string" ? errorRecord.message : String(error);
  try {
    const parsed = JSON.parse(body) as { message?: unknown; error?: unknown };
    return messageField(parsed.message) ?? messageField(parsed.error) ?? body;
  } catch {
    return body.trim() || t("Sohbet silinemedi.");
  }
}
