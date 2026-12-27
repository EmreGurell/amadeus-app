import { beginChatWindowActivity } from "@/lib/chat-window-client";
import { useCallback, useEffect, useRef, useSyncExternalStore } from "react";
import { adoptAttachmentsScope, createAttachmentsScope, getAttachmentsScope, type AttachmentsScope } from "@/lib/attachment-draft-scopes";
import { t } from "@amadeus/chat-core/i18n";
export { getAttachmentsScope, releaseAttachmentsScope, releaseAllAttachmentsScopes } from "@/lib/attachment-draft-scopes";
const emptyIds = () => new Set<string>();
const mounts = new WeakMap<AttachmentsScope, number>();

export function useAttachments(scopeKey: string, getReferencedIds: () => ReadonlySet<string> = emptyIds,
  { retainOnScopeChange = false }: { retainOnScopeChange?: boolean } = {}) {
  const current = useRef<AttachmentsScope | null>(null);
  if (!current.current || current.current.key !== scopeKey) {
    current.current?.retainReferences();
    current.current = retainOnScopeChange ? getAttachmentsScope(scopeKey) : createAttachmentsScope(scopeKey);
  }
  const scope = current.current;
  scope.setReferencedIds(getReferencedIds);
  const snapshot = useSyncExternalStore(scope.subscribe, scope.getSnapshot);
  useEffect(() => {
    scope.setReferencedIds(getReferencedIds);
    mounts.set(scope, (mounts.get(scope) ?? 0) + 1);
    return () => {
      mounts.set(scope, (mounts.get(scope) ?? 1) - 1);
      scope.retainReferences();
      // StrictMode immediately mounts the same scope again; only a real departure releases it.
      queueMicrotask(() => { if (!retainOnScopeChange && !mounts.get(scope)) scope.release(); });
    };
  }, [scope, retainOnScopeChange]);
  const adoptScope = useCallback((nextScope: string) => { adoptAttachmentsScope(scope, nextScope); }, [scope]);
  const addFiles = useCallback(async (files: File[]) => {
    let release: (() => Promise<void>) | undefined;
    try { release = await beginChatWindowActivity(scope.key); await scope.addFiles(files); }
    catch { scope.setNotice(t("Sohbet taşınırken yeni dosya eklenemez.")); }
    finally { await release?.().catch(() => {}); }
  }, [scope]);
  return {
    ...snapshot, setNotice: scope.setNotice, addFiles, remove: scope.remove,
    takeReady: scope.takeReady, restore: scope.restore,
    adoptScope,
  };
}
