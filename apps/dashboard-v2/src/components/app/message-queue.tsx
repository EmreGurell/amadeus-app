import { useCallback, useSyncExternalStore } from "react";
import { ArrowUpIcon } from "@/components/app/icons";
import { Queue, QueueItem, QueueItemAction, QueueItemActions, QueueItemContent } from "@/components/ai-elements/queue";
import { Paperclip, X } from "@/components/icons";
import { messageQueueReducer, type MessageQueueAction, type MessageQueueState, type QueuedMessage } from "@/lib/message-queue-state.mjs";
import type { AttachmentMetadata } from "@/lib/attachment-state.mjs";
import { t } from "@amadeus/chat-core/i18n";

export { messageQueueReducer } from "@/lib/message-queue-state.mjs";
export type { MessageQueueAction, MessageQueueState, QueuedMessage } from "@/lib/message-queue-state.mjs";

const EMPTY_QUEUE: MessageQueueState = { items: [], paused: false };
const queueByKey = new Map<string, MessageQueueState>();
const queueAliases = new Map<string, string>();
const queueListeners = new Map<string, Set<() => void>>();
const runningQueuePumps = new Set<string>();

export function messageQueueKey(sessionId: number | null, draftId: number): string {
  return sessionId === null ? `draft:${draftId}` : `session:${sessionId}`;
}

function resolveQueueKey(key: string): string {
  let resolved = key;
  const visited = new Set<string>();
  while (queueAliases.has(resolved) && !visited.has(resolved)) {
    visited.add(resolved);
    resolved = queueAliases.get(resolved)!;
  }
  return resolved;
}

export function sameMessageQueue(keyA: string, keyB: string): boolean {
  return resolveQueueKey(keyA) === resolveQueueKey(keyB);
}

export function getMessageQueueState(key: string): MessageQueueState {
  return queueByKey.get(resolveQueueKey(key)) ?? EMPTY_QUEUE;
}

export function clearMessageQueue(sessionId: number): QueuedMessage[] {
  const key = resolveQueueKey(messageQueueKey(sessionId, 0));
  const removed = queueByKey.get(key)?.items ?? [];
  queueByKey.delete(key);
  runningQueuePumps.delete(key);
  for (const alias of queueAliases.keys()) {
    if (resolveQueueKey(alias) === key) queueAliases.delete(alias);
  }
  notifyQueueListeners(key);
  return removed;
}

export function claimMessageQueuePump(key: string): boolean {
  const resolved = resolveQueueKey(key);
  if (runningQueuePumps.has(resolved)) return false;
  runningQueuePumps.add(resolved);
  return true;
}

export function releaseMessageQueuePump(key: string): void {
  runningQueuePumps.delete(resolveQueueKey(key));
}

function notifyQueueListeners(key: string): void {
  const resolved = resolveQueueKey(key);
  for (const [listenerKey, listeners] of queueListeners) {
    if (resolveQueueKey(listenerKey) !== resolved) continue;
    for (const listener of listeners) listener();
  }
}

export function updateMessageQueue(key: string, action: MessageQueueAction): MessageQueueState {
  const resolved = resolveQueueKey(key);
  const current = queueByKey.get(resolved) ?? EMPTY_QUEUE;
  const next = messageQueueReducer(current, action);
  if (next === current) return current;
  if (next.items.length) queueByKey.set(resolved, next);
  else queueByKey.delete(resolved);
  notifyQueueListeners(resolved);
  return next;
}

export function moveMessageQueue(fromKey: string, toKey: string): void {
  const sourceKey = resolveQueueKey(fromKey);
  const destinationKey = resolveQueueKey(toKey);
  if (sourceKey === destinationKey) return;
  const source = queueByKey.get(sourceKey);
  const destination = queueByKey.get(destinationKey) ?? EMPTY_QUEUE;
  if (source?.items.length) {
    const seen = new Set(destination.items.map((item) => item.id));
    const items = [...source.items.filter((item) => !seen.has(item.id)), ...destination.items];
    queueByKey.set(destinationKey, {
      items,
      paused: source.paused || destination.paused,
    });
    queueByKey.delete(sourceKey);
  }
  if (runningQueuePumps.delete(sourceKey)) runningQueuePumps.add(destinationKey);
  queueAliases.set(sourceKey, destinationKey);
  notifyQueueListeners(sourceKey);
  notifyQueueListeners(destinationKey);
}

function subscribeQueue(key: string, listener: () => void): () => void {
  const listeners = queueListeners.get(key) ?? new Set<() => void>();
  listeners.add(listener);
  queueListeners.set(key, listeners);
  return () => {
    listeners.delete(listener);
    if (!listeners.size) queueListeners.delete(key);
  };
}

export function useMessageQueue(key: string): MessageQueueState {
  const subscribe = useCallback((listener: () => void) => subscribeQueue(key, listener), [key]);
  const getSnapshot = useCallback(() => getMessageQueueState(key), [key]);
  return useSyncExternalStore(subscribe, getSnapshot, getSnapshot);
}

export function MessageQueue({ state, onRemove, onSendNext, sendNextDisabled }: {
  state: MessageQueueState;
  onRemove: (id: string) => void;
  onSendNext: () => void;
  sendNextDisabled: boolean;
}) {
  if (!state.items.length) return null;
  return <Queue aria-label={t("Mesaj kuyruğu")}
    className="mb-3 rounded-xl border-panel-border bg-surface-raised px-3 py-2 shadow-none">
    <div className="flex items-center justify-between gap-3 px-1">
      <div className="flex min-w-0 items-baseline gap-2">
        <span className="text-xs font-medium text-foreground">
          {state.paused ? t("Duraklatıldı") : t("Sırada {itemsLength} mesaj", { itemsLength: state.items.length })}
        </span>
        {state.paused && <span className="truncate text-[12px] text-text-dim">{t("Sırada {itemsLength} mesaj", { itemsLength: state.items.length })}</span>}
      </div>
      {state.paused && <button type="button" onClick={onSendNext} disabled={sendNextDisabled}
        className="flex shrink-0 items-center gap-1.5 rounded-md px-2 py-1 text-[12px] text-foreground hover:bg-surface-raised disabled:cursor-not-allowed disabled:opacity-40">
        <ArrowUpIcon size={12} />{t("Sıradakini gönder")}
      </button>}
    </div>
    <ul className="mt-1 space-y-0.5">
      {state.items.map((message) => <QueueItem key={message.id}
        className="flex-row items-center gap-2 rounded-md px-1 py-0.5 hover:bg-background/60">
        <span aria-hidden="true" className="size-1 shrink-0 rounded-full bg-muted-foreground/50" />
        <QueueItemContent title={message.text} className="min-w-0 truncate text-xs text-muted-foreground">
          {message.text}
        </QueueItemContent>
        {message.attachments?.length ? <span title={message.attachments.map((item: AttachmentMetadata) => item.name).join(", ")}
          className="flex shrink-0 items-center gap-1 text-[11px] text-text-dim">
          <Paperclip aria-hidden="true" size={12} />{message.attachments.length}
        </span> : null}
        {/* Handed to the running turn (N41): the process already has it, so it cannot be taken back. */}
        {message.delivery ? <span title={message.delivery === "delivered"
          ? t("Çalışan tura iletildi; model sıradaki adımda okuyacak") : t("Çalışan tura iletiliyor")}
          className="shrink-0 text-[11px] text-text-dim">
          {message.delivery === "delivered" ? t("Tura iletildi") : t("İletiliyor…")}
        </span> : <QueueItemActions className="shrink-0">
          <QueueItemAction aria-label={t("Kuyruktan kaldır")} title={t("Kuyruktan kaldır")}
            onClick={() => onRemove(message.id)} className="p-1 focus-visible:opacity-100">
            <X className="size-3.5" />
          </QueueItemAction>
        </QueueItemActions>}
      </QueueItem>)}
    </ul>
  </Queue>;
}
