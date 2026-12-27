import { useSyncExternalStore } from 'react';
import type { AttachmentDrafts } from '../../application/attachment-drafts.ts';

export function useAttachmentDrafts(drafts: AttachmentDrafts) {
  const items = useSyncExternalStore(drafts.subscribe, drafts.getItems);
  return { items, uploading: items.some((item) => item.status === 'uploading'), failed: items.some((item) => item.status === 'error') };
}
