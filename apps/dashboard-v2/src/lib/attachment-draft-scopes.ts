import { attachmentReducer, createUploadingAttachment, preflightAttachmentFiles, type AttachmentStateItem } from "@/lib/attachment-state.mjs";
import { deleteAttachment, uploadAttachment } from "@/lib/attachment-api";
import { apiJson } from "@/lib/api";
import { deleteUnboundOrQueueAttachments } from "@/lib/chat-attachment-cleanup";
import { tServer } from "@amadeus/chat-core/i18n";

function deleteItems(items: AttachmentStateItem[], referencedIds: ReadonlySet<string>): void {
  const ids = items.flatMap((item) => item.metadata ? [item.metadata.id] : []);
  void deleteUnboundOrQueueAttachments(ids, referencedIds, {
    deleteUnbound: deleteAttachment,
    queueRelease: (ids) => apiJson("backend", "POST", "/chat/attachments/release-queue", { ids }),
    onError: (id, error) => console.warn(`Bekleyen ek temizlenemedi (${id}):`, error),
  });
}
function releasePreviews(items: AttachmentStateItem[]) {
  for (const item of items) if (item.previewUrl) URL.revokeObjectURL(item.previewUrl);
}

export function createAttachmentsScope(key: string) {
  let snapshot = { items: [] as AttachmentStateItem[], notice: null as string | null, gatewayWaiting: false };
  const listeners = new Set<() => void>();
  const controllers = new Map<string, AbortController>();
  const waiting = new Set<string>();
  let released = false;
  let referencedIds: ReadonlySet<string> = new Set();
  let getReferencedIds: (() => ReadonlySet<string>) | null = null;
  const references = () => new Set([...referencedIds, ...(getReferencedIds?.() ?? [])]);
  const set = (change: Partial<typeof snapshot>) => {
    snapshot = { ...snapshot, ...change };
    listeners.forEach((listener) => listener());
  };
  const update = (change: (items: AttachmentStateItem[]) => AttachmentStateItem[]) => set({ items: change(snapshot.items) });
  const markWaiting = (id: string, value: boolean) => {
    if (value) waiting.add(id); else waiting.delete(id);
    if (!released) set({ gatewayWaiting: waiting.size > 0 });
  };
  const scope = {
    key,
    subscribe(listener: () => void) { listeners.add(listener); return () => { listeners.delete(listener); }; },
    getSnapshot: () => snapshot,
    setReferencedIds(getter: () => ReadonlySet<string>) { getReferencedIds = getter; },
    retainReferences() { referencedIds = references(); getReferencedIds = null; },
    setNotice(notice: string | null) { if (!released) set({ notice }); },
    async addFiles(files: File[]) {
      if (released) return;
      const checked = preflightAttachmentFiles(files, snapshot.items.length);
      set({ notice: checked.rejected.map((item) => `${item.name}: ${item.reason}`).join(" ") || null });
      const additions = checked.accepted.map(({ file, kind }) => ({
        file, local: { ...createUploadingAttachment(crypto.randomUUID(), file.name, kind, file.size),
          ...(kind === "image" ? { previewUrl: URL.createObjectURL(file) } : {}) }, kind,
      }));
      update((current) => additions.reduce((next, entry) => attachmentReducer(next, { type: "add", item: entry.local }), current));
      for (const entry of additions) {
        if (released) break;
        if (!snapshot.items.some((item) => item.id === entry.local.id)) continue;
        const controller = new AbortController();
        controllers.set(entry.local.id, controller);
        try {
          const metadata = await uploadAttachment(entry.file, entry.kind, {
            signal: controller.signal,
            onWaiting: () => markWaiting(entry.local.id, true),
          });
          if (released || !snapshot.items.some((item) => item.id === entry.local.id)) {
            deleteItems([{ ...entry.local, status: "ready", metadata }], references());
            continue;
          }
          releasePreviews([entry.local]);
          update((current) => attachmentReducer(current, { type: "ready", id: entry.local.id, metadata }));
        } catch (error) {
          if (!released && !controller.signal.aborted) {
            const message = tServer(error instanceof Error ? error.message : String(error));
            update((current) => attachmentReducer(current, { type: "error", id: entry.local.id, message }));
          }
        } finally {
          controllers.delete(entry.local.id);
          markWaiting(entry.local.id, false);
        }
      }
    },
    remove(id: string) {
      const item = snapshot.items.find((candidate) => candidate.id === id);
      if (!item) return;
      controllers.get(id)?.abort();
      releasePreviews([item]);
      update((current) => attachmentReducer(current, { type: "remove", id }));
      deleteItems([item], references());
    },
    takeReady() {
      const ready = snapshot.items.filter((item) => item.status === "ready" && item.metadata);
      releasePreviews(ready);
      update((current) => current.filter((item) => !ready.some((sent) => sent.id === item.id)));
      return ready.map((item) => ({ ...item, previewUrl: undefined }));
    },
    restore(items: AttachmentStateItem[]) {
      if (!released) update((current) => attachmentReducer(current, { type: "restore", items }));
      else deleteItems(items, references());
    },
    release(extraReferences: ReadonlySet<string> = new Set()) {
      if (released) return;
      referencedIds = new Set([...references(), ...extraReferences]);
      getReferencedIds = null;
      released = true;
      for (const controller of controllers.values()) controller.abort();
      controllers.clear(); waiting.clear();
      releasePreviews(snapshot.items);
      deleteItems(snapshot.items, referencedIds);
      set({ items: [], notice: null, gatewayWaiting: false });
    },
  };
  return scope;
}
export type AttachmentsScope = ReturnType<typeof createAttachmentsScope>;
const scopes = new Map<string, AttachmentsScope>();
export function getAttachmentsScope(key: string): AttachmentsScope {
  let scope = scopes.get(key);
  if (!scope) { scope = createAttachmentsScope(key); scopes.set(key, scope); }
  return scope;
}
export function adoptAttachmentsScope(scope: AttachmentsScope, nextKey: string) {
  if (scope.key === nextKey) return;
  if (scopes.get(scope.key) === scope) {
    scopes.delete(scope.key);
    const previous = scopes.get(nextKey);
    if (previous && previous !== scope) previous.release();
    scopes.set(nextKey, scope);
  }
  scope.key = nextKey;
}
export function releaseAttachmentsScope(key: string, referencedIds: ReadonlySet<string> = new Set()) {
  const scope = scopes.get(key);
  if (!scope) return;
  scopes.delete(key);
  scope.release(referencedIds);
}
export function releaseAllAttachmentsScopes() {
  for (const key of [...scopes.keys()]) releaseAttachmentsScope(key);
}
