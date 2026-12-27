import { invoke } from "@tauri-apps/api/core";
import { listen } from "@tauri-apps/api/event";
import { getCurrentWindow, cursorPosition } from "@tauri-apps/api/window";
import type { ComposerTransferSeed } from "@/lib/composer-transfer";
import { t } from "@amadeus/chat-core/i18n";

export interface ChatWindowOwner { label: string; epoch: number }
export interface ChatWindowTransition {
  kind: 'focus' | 'queued' | 'freezeSnapshot' | 'openChild' | 'committed' | 'rolledBack' | 'hideUntilIdle' | 'closeSnapshot' | 'returnedToMain' | 'promoted';
  from?: string; to?: string; scopeKey?: string; epoch?: number; label?: string; source?: string; child?: string; transferId?: string;
}
const native = () => typeof window !== 'undefined' && '__TAURI_INTERNALS__' in window;
export const currentChatWindowLabel = () => native() ? getCurrentWindow().label : 'main';
export async function chatWindowOwner(scopeKey: string): Promise<ChatWindowOwner> {
  return native() ? invoke('chat_window_owner', { scopeKey }) : { label: 'main', epoch: 0 };
}
export async function registerChatWindowScope(scopeKey: string): Promise<ChatWindowOwner> {
  if (!native()) return { label: 'main', epoch: 0 };
  if (currentChatWindowLabel() === 'main') {
    const result = await invoke<{ owner: ChatWindowOwner }>('chat_window_register', { scopeKey });
    return result.owner;
  }
  return chatWindowOwner(scopeKey);
}
export async function beginChatWindowActivity(scopeKey: string, activityId: string = crypto.randomUUID(), continuationOf?: string): Promise<() => Promise<void>> {
  if (!native()) return async () => {};
  const owner = await registerChatWindowScope(scopeKey);
  if (owner.label !== currentChatWindowLabel()) throw new Error(t("Bu sohbet başka bir pencerede açık."));
  await invoke('chat_window_activity_begin', { scopeKey, epoch: owner.epoch, activityId, ...(continuationOf ? { continuationOf } : {}) });
  let released = false;
  return async () => {
    if (released) return; released = true;
    await invoke('chat_window_activity_end', { scopeKey, epoch: owner.epoch, activityId });
  };
}
export async function mayRecoverChatWindowScope(scopeKey: string): Promise<boolean> {
  return !native() || invoke<boolean>('chat_window_may_recover', { scopeKey });
}
export async function promoteChatWindowScope(from: string, to: string): Promise<void> {
  if (!native() || from === to) return;
  const owner = await chatWindowOwner(from);
  if (!owner.epoch) return;
  await invoke('chat_window_promote', { from, to, epoch: owner.epoch });
  for (const [key, record] of [...busyActivities]) if (key.startsWith(`${from}:`)) {
    busyActivities.delete(key); busyActivities.set(`${to}:${key.slice(from.length + 1)}`, record);
  }
}
export async function requestChatWindowDetach(scopeKey: string): Promise<ChatWindowTransition> {
  await registerChatWindowScope(scopeKey);
  return invoke('chat_window_request_detach', { scopeKey });
}
export async function focusChatWindowScope(scopeKey: string): Promise<boolean> {
  const owner = await registerChatWindowScope(scopeKey);
  return owner.label !== currentChatWindowLabel(); // register focuses the owner natively.
}
export async function prepareChatWindowDetach(seed: ComposerTransferSeed, transferId: string): Promise<ChatWindowTransition> {
  const owner = await chatWindowOwner(seed.scopeKey);
  return invoke('chat_window_prepare', { scopeKey: seed.scopeKey, epoch: owner.epoch, transferId, seed });
}
export async function rollbackChatWindowDetach(scopeKey: string): Promise<boolean> {
  const owner = await chatWindowOwner(scopeKey);
  if (owner.label !== currentChatWindowLabel()) return false; // Never roll back a committed child owner.
  await invoke('chat_window_rollback', { scopeKey, epoch: owner.epoch });
  return true;
}
export async function claimChatWindowSeed(nonce: string): Promise<ComposerTransferSeed> {
  return invoke('chat_window_claim_seed', { nonce });
}
export async function acknowledgeChatWindowSeed(scopeKey: string): Promise<ChatWindowTransition> {
  const owner = await chatWindowOwner(scopeKey);
  return invoke('chat_window_ready', { epoch: owner.epoch });
}
export async function commitChatWindowClose(seed: ComposerTransferSeed): Promise<void> {
  const owner = await chatWindowOwner(seed.scopeKey);
  await invoke('chat_window_close_commit', { epoch: owner.epoch, seed });
}
export async function claimReturnedChatWindowSeed(scopeKey: string, expectedEpoch?: number): Promise<ComposerTransferSeed | null> {
  const owner = await chatWindowOwner(scopeKey);
  return invoke('chat_window_claim_returned', { scopeKey, epoch: expectedEpoch ?? owner.epoch });
}
export async function acknowledgeReturnedChatWindowSeed(scopeKey: string, epoch: number): Promise<void> {
  await invoke('chat_window_ack_returned', { scopeKey, epoch });
}
export async function onChatWindowTransition(handler: (event: ChatWindowTransition) => void): Promise<() => void> {
  if (!native()) return () => {};
  let active = true;
  const stop = await listen<ChatWindowTransition>('chat-window-transition', ({ payload }) => {
    if (!active) return;
    // Event payload is a notification; authoritative ownership always comes from Rust IPC.
    if (payload.kind === 'committed' && payload.scopeKey) {
      void chatWindowOwner(payload.scopeKey).then((owner) => {
        if (active && owner.label === payload.child && owner.epoch === payload.epoch) handler(payload);
      }).catch(() => {});
    } else handler(payload);
  });
  // A recreated main may subscribe after the return event. Native seeds stay queued until claimed.
  if (currentChatWindowLabel() === 'main') {
    void invoke<Array<{ scopeKey: string; epoch: number }>>('chat_window_returned_scopes').then((pending) => {
      if (active && Array.isArray(pending)) pending.forEach((item) => handler({ kind: 'returnedToMain', ...item }));
    }).catch(() => {});
  }
  return () => { active = false; stop(); };
}
interface BusyActivity {
  id: string; started: Promise<() => Promise<void>>; claims: Set<Promise<void>>;
}
const busyActivities = new Map<string, BusyActivity>();
export function setChatWindowBusy(scopeKey: string, busy: boolean, reason: string): void {
  const key = `${scopeKey}:${reason}`;
  if (busy && !busyActivities.has(key)) {
    const id = `view-${reason}-${crypto.randomUUID()}`;
    const record: BusyActivity = { id, started: beginChatWindowActivity(scopeKey, id), claims: new Set() };
    busyActivities.set(key, record);
    void record.started.catch(() => { if (busyActivities.get(key) === record) busyActivities.delete(key); });
  } else if (!busy) {
    const record = busyActivities.get(key); busyActivities.delete(key);
    if (record) void (async () => {
      const release = await record.started;
      // Removing the last queue item renders an empty queue before its lease IPC resolves.
      // Keep the queue parent alive until every already-started continuation claim settles.
      await Promise.allSettled([...record.claims]);
      await release();
    })().catch(() => {});
  }
}
export async function beginChatWindowTurnActivity(scopeKey: string, queuedContinuation = false): Promise<() => Promise<void>> {
  const parent = queuedContinuation ? busyActivities.get(`${scopeKey}:queue`) : undefined;
  if (!parent) return beginChatWindowActivity(scopeKey);
  let finish!: () => void;
  const claim = new Promise<void>((resolve) => { finish = resolve; });
  parent.claims.add(claim);
  try {
    await parent.started;
    return await beginChatWindowActivity(scopeKey, crypto.randomUUID(), parent.id);
  } finally { finish(); parent.claims.delete(claim); }
}
export async function cancelChatWindowClose(scopeKey: string): Promise<void> {
  const owner = await chatWindowOwner(scopeKey);
  if (owner.label !== currentChatWindowLabel()) return;
  await invoke('chat_window_close_cancel', { epoch: owner.epoch });
}

const snapshotProviders = new Map<string, () => ComposerTransferSeed>();
export function registerChatWindowSnapshot(scopeKey: string, provider: () => ComposerTransferSeed): () => void {
  snapshotProviders.set(scopeKey, provider);
  return () => { if (snapshotProviders.get(scopeKey) === provider) snapshotProviders.delete(scopeKey); };
}
export function readChatWindowSnapshot(scopeKey: string): ComposerTransferSeed {
  const provider = snapshotProviders.get(scopeKey);
  if (!provider) throw new Error(t("Sohbet taşıma için henüz hazır değil."));
  return provider();
}

export async function isChatWindowCursorOutside(): Promise<boolean> {
  if (!native()) return false;
  try {
    const window = getCurrentWindow();
    const [cursor, origin, size] = await Promise.all([cursorPosition(), window.innerPosition(), window.innerSize()]);
    return cursor.x < origin.x || cursor.y < origin.y || cursor.x >= origin.x + size.width || cursor.y >= origin.y + size.height;
  } catch { return false; } // A failed native hit-test never creates a surprise window.
}
