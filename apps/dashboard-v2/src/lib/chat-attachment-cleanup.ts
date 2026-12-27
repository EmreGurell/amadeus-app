import { unreferencedAttachmentIds } from "./attachment-state.mjs";
import type { AttachmentStateItem } from "./attachment-state.mjs";

interface CleanupActions {
  queueRelease: (ids: string[]) => Promise<unknown>;
  onError: (id: string, error: unknown) => void;
}

interface DeleteCleanupActions extends CleanupActions {
  deleteUnbound: (id: string) => Promise<unknown>;
}

function statusCode(error: unknown): number | null {
  if (typeof error === "object" && error !== null && "status" in error) {
    const status = error.status;
    if (typeof status === "number") return status;
  }
  const match = String(error).match(/\bHTTP (\d{3})\b/);
  return match ? Number(match[1]) : null;
}

function attachmentIds(items: AttachmentStateItem[]): string[] {
  return items.flatMap((item) => item.metadata ? [item.metadata.id] : []);
}

function unreferencedIds(ids: string[], retainedIds: ReadonlySet<string>): string[] {
  return unreferencedAttachmentIds(ids.map((id) => ({ id })), retainedIds);
}

async function queueIds(ids: string[], actions: CleanupActions): Promise<string[]> {
  if (ids.length === 0) return [];
  try {
    await actions.queueRelease(ids);
    return ids;
  } catch (error) {
    for (const id of ids) actions.onError(id, error);
    return [];
  }
}

export async function queueUnpersistedMessageAttachments(
  ids: string[], actions: CleanupActions, isRetained?: () => boolean,
): Promise<string[]> {
  if (isRetained?.()) return [];
  return queueIds([...new Set(ids)], actions);
}

export async function queueAbandonedDraftAttachments(
  items: AttachmentStateItem[], retainedIds: ReadonlySet<string>, actions: CleanupActions,
): Promise<string[]> {
  return queueIds(unreferencedIds(attachmentIds(items), retainedIds), actions);
}

export async function deleteUnboundOrQueueAttachments(
  ids: string[], retainedIds: ReadonlySet<string>, actions: DeleteCleanupActions,
): Promise<string[]> {
  const candidates = unreferencedIds(ids, retainedIds);
  const cleaned: string[] = [];
  const queue: string[] = [];

  for (const id of candidates) {
    try {
      await actions.deleteUnbound(id);
      cleaned.push(id);
    } catch (error) {
      const status = statusCode(error);
      if (status === 404) cleaned.push(id);
      else if (status === 409) queue.push(id);
      else actions.onError(id, error);
    }
  }

  return [...cleaned, ...await queueIds(queue, actions)];
}
