import type { AttachmentMetadata } from '@amadeus/chat-core';
import type { AttachmentCapabilities, AttachmentTarget, MobileConnectionConfig, PickedFile } from '../domain/entities.ts';
import type { AttachmentsRepository } from '../domain/repositories.ts';
import { attachmentProblem } from './attachment-rules.ts';

export interface AttachmentDraft {
  key: string;
  name: string;
  status: 'uploading' | 'ready' | 'error';
  // Set once uploaded; this is what the chat turn refers to.
  meta?: AttachmentMetadata;
  error?: string;
}

export interface AttachmentDrafts {
  getItems(): AttachmentDraft[];
  subscribe(listener: () => void): () => void;
  // Checks each file against what the target accepts, then uploads the ones that pass. Failures stay as error items.
  add(files: PickedFile[], target: AttachmentTarget): Promise<void>;
  // The target changed: files already uploaded that it cannot take are marked as errors (the person removes them).
  revalidate(target: AttachmentTarget): Promise<void>;
  // The composer is gone: every file that was never sent goes back to the gateway, uploads still running included.
  dispose(): void;
  // Drops an item; an uploaded file that was never sent is given back to the gateway.
  remove(key: string): void;
  // The uploaded files for the message being sent. They leave the list: from now on they belong to the message.
  take(): AttachmentMetadata[];
}

interface Options {
  repository: AttachmentsRepository;
  getConfig: () => MobileConnectionConfig | null;
}

// The gateway admits 8 uploads at a time across all clients; a batch stays well under that.
const UPLOAD_CONCURRENCY = 3;

const message = (error: unknown, fallback: string) => (error instanceof Error && error.message ? error.message : fallback);

// The files being prepared for the next message of a chat: picked, checked, uploaded, removable until sent.
export function createAttachmentDrafts({ repository, getConfig }: Options): AttachmentDrafts {
  const listeners = new Set<() => void>();
  let items: AttachmentDraft[] = [];
  let counter = 0;
  let activeUploads = 0;
  const uploadWaiters: Array<() => void> = [];
  async function withUploadSlot(task: () => Promise<void>): Promise<void> {
    if (activeUploads < UPLOAD_CONCURRENCY) activeUploads += 1;
    else await new Promise<void>((resolve) => uploadWaiters.push(resolve));
    try { await task(); }
    finally {
      const next = uploadWaiters.shift();
      if (next) next();
      else activeUploads -= 1;
    }
  }
  // The target the next message goes to; a file that finishes uploading is checked against it, not the one it was picked for.
  let latestTarget: AttachmentTarget | null = null;
  const capabilityCache = new Map<string, Promise<AttachmentCapabilities>>();
  const set = (next: AttachmentDraft[]) => { items = next; listeners.forEach((listener) => listener()); };
  const patch = (key: string, change: Partial<AttachmentDraft>) => set(items.map((item) => (item.key === key ? { ...item, ...change } : item)));
  const give = (ids: string[]) => {
    const config = getConfig();
    if (config) repository.discard(config, ids).catch(() => {});
  };

  function capabilitiesFor(config: MobileConnectionConfig, target: AttachmentTarget): Promise<AttachmentCapabilities> {
    const cacheKey = JSON.stringify(target);
    let cached = capabilityCache.get(cacheKey);
    if (!cached) {
      cached = repository.capabilities(config, target);
      capabilityCache.set(cacheKey, cached);
      // A failed lookup is not remembered, so the next pick asks again.
      cached.catch(() => capabilityCache.delete(cacheKey));
    }
    return cached;
  }

  // An uploaded file is ready once the latest target is known to take it, else an error. Until then it stays
  // "uploading", so a message cannot be sent with a file the target would reject.
  async function settle(config: MobileConnectionConfig, key: string, meta: AttachmentMetadata): Promise<void> {
    let problem: string | null = null;
    const asked = latestTarget;
    if (asked) {
      try {
        const capabilities = await capabilitiesFor(config, asked);
        // The per-message limit counts the files before this one that still count (not failed).
        const before = items.slice(0, Math.max(0, items.findIndex((item) => item.key === key))).filter((item) => item.status !== 'error').length;
        problem = attachmentProblem({ uri: '', name: meta.name, mimeType: meta.mime, size: meta.size }, capabilities, before);
      } catch { /* unknown: let the gateway decide at send time */ }
    }
    // The target moved on while the answer was coming: that answer is for the wrong target.
    if (latestTarget !== asked) return settle(config, key, meta);
    if (items.some((item) => item.key === key)) patch(key, problem ? { status: 'error', error: problem } : { status: 'ready', error: undefined });
  }

  async function upload(config: MobileConnectionConfig, key: string, file: PickedFile) {
    try {
      const meta = await repository.upload(config, file);
      // Removed while uploading: nobody will send it, so it goes back.
      if (!items.some((item) => item.key === key)) { give([meta.id]); return; }
      patch(key, { meta });
      await settle(config, key, meta);
    } catch (error) {
      if (items.some((item) => item.key === key)) patch(key, { status: 'error', error: message(error, 'Yüklenemedi.') });
    }
  }

  return {
    getItems: () => items,
    subscribe(listener) { listeners.add(listener); return () => { listeners.delete(listener); }; },
    async add(files, target) {
      const config = getConfig();
      if (!config) return;
      latestTarget = target;
      const fresh = files.map((file) => ({ file, key: `att-${++counter}` }));
      set([...items, ...fresh.map(({ file, key }): AttachmentDraft => ({ key, name: file.name, status: 'uploading' }))]);
      let capabilities: AttachmentCapabilities;
      try {
        // A target change can happen before any metadata exists for revalidate to check.
        // Ignore both stale answers and stale failures, and ask for the current target.
        for (;;) {
          const asked: AttachmentTarget = latestTarget ?? target;
          try {
            capabilities = await capabilitiesFor(config, asked);
          } catch (error) {
            if (latestTarget !== asked) continue;
            throw error;
          }
          if (latestTarget === asked) break;
        }
      }
      catch (error) {
        const reason = message(error, 'Ek desteği öğrenilemedi.');
        for (const { key } of fresh) if (items.some((item) => item.key === key)) patch(key, { status: 'error', error: reason });
        return;
      }
      // Count what is already on the message (earlier uploads and those accepted just now in this batch).
      let accepted = items.filter((item) => item.status !== 'error' && !fresh.some(({ key }) => key === item.key)).length;
      const queue: Array<{ file: PickedFile; key: string }> = [];
      for (const { file, key } of fresh) {
        if (!items.some((item) => item.key === key)) continue;
        const problem = attachmentProblem(file, capabilities, accepted);
        if (problem) { patch(key, { status: 'error', error: problem }); continue; }
        accepted += 1;
        queue.push({ file, key });
      }
      const worker = async () => {
        for (let job = queue.shift(); job; job = queue.shift()) {
          const { key, file } = job;
          await withUploadSlot(async () => {
            if (items.some((item) => item.key === key)) await upload(config, key, file);
          });
        }
      };
      await Promise.all(Array.from({ length: Math.min(UPLOAD_CONCURRENCY, queue.length) }, worker));
    },
    async revalidate(target) {
      latestTarget = target;
      const config = getConfig();
      // A file marked as an error only because of an earlier target may suit this one.
      const checking = items.filter((item) => item.meta && (item.status === 'ready' || item.status === 'error'));
      if (!config || checking.length === 0) return;
      // Blocks sending until the target's answer is in.
      for (const item of checking) patch(item.key, { status: 'uploading' });
      for (const item of checking) await settle(config, item.key, item.meta!);
    },
    remove(key) {
      const item = items.find((candidate) => candidate.key === key);
      if (!item) return;
      set(items.filter((candidate) => candidate.key !== key));
      if (item.meta) give([item.meta.id]);
    },
    dispose() {
      const ids = items.flatMap((item) => (item.meta ? [item.meta.id] : []));
      set([]);
      if (ids.length > 0) give(ids);
    },
    take() {
      const ready = items.flatMap((item) => (item.status === 'ready' && item.meta ? [item.meta] : []));
      set(items.filter((item) => item.status === 'uploading'));
      return ready;
    },
  };
}
