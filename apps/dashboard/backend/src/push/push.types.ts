import type { PushTargetRow } from '../devices/devices.service';

// PUSH-2: the backend decides that a phone should be woken and hands a
// fixed-text notification to whatever sender is bound. The real sender
// (APNs) comes in a later slice; until then the default says "not
// configured" and the poller does not run.

export type PushTarget = PushTargetRow;

export type PushNotificationKind = 'approval_request' | 'agent_notice';

export interface PushNotification {
  // Fixed strings only. A lock screen shows them, so nothing from the chat
  // (title, command, path, question, agent or account name) goes in, and no
  // gateway text is ever copied here.
  title: string;
  body: string;
  data: {
    kind: PushNotificationKind;
    // '/sohbet/<id>' when the turn's conversation is a real backend chat row;
    // absent otherwise (the app then just opens).
    href?: string;
  };
}

export type PushSendResult = 'sent' | 'invalid_token' | 'failed';

// Delivery hints that are not part of the visible notification.
export interface PushSendMeta {
  // Derived, content-free id: a later notification for the same approval /
  // turn replaces the earlier one on the lock screen (APNs collapse-id).
  collapseId?: string;
}

export interface PushSender {
  // false: nothing can be delivered, so the poller does not start.
  readonly configured: boolean;
  // Set up from the UI (not the environment): approvals and notices then
  // default to on once a phone is registered, like a Telegram channel.
  readonly fromSettings?: boolean;
  // Configured / cleared / marked broken at run time (UI-managed sender).
  onChange?(listener: () => void): () => void;
  send(
    target: PushTarget,
    notification: PushNotification,
    meta?: PushSendMeta,
  ): Promise<PushSendResult>;
}

// Telegram bot channel (H7.3b-1). It has no per-device targets: one bot, one
// chat, configured from the UI at run time, so `available` can change while
// the process runs and onChange tells the poller to start or stop.
export interface PushTelegramChannel {
  // Configured and not marked broken.
  readonly available: boolean;
  send(notification: PushNotification): Promise<'sent' | 'failed'>;
  onChange(listener: () => void): () => void;
}
export const PUSH_TELEGRAM = 'AMADEUS_PUSH_TELEGRAM';

export const PUSH_SENDER = 'AMADEUS_PUSH_SENDER';
export const PUSH_FETCH = 'AMADEUS_PUSH_FETCH';
// Wall clock (Date.now): only compared with the gateway's `since`.
export const PUSH_CLOCK = 'AMADEUS_PUSH_CLOCK';
// Monotonic clock (performance.now): every duration the policy measures.
export const PUSH_MONOTONIC_CLOCK = 'AMADEUS_PUSH_MONOTONIC_CLOCK';
export const PUSH_SCHEDULER = 'AMADEUS_PUSH_SCHEDULER';
export const PUSH_CONFIG = 'AMADEUS_PUSH_CONFIG';

export type FetchLike = (url: string, init: RequestInit) => Promise<Response>;
export type Clock = () => number;

// setTimeout/clearTimeout behind a seam, so tests drive ticks by hand
// instead of waiting on real timers.
export interface Scheduler {
  schedule(fn: () => void, delayMs: number): unknown;
  cancel(handle: unknown): void;
}

export const realScheduler: Scheduler = {
  schedule(fn, delayMs) {
    const handle = setTimeout(fn, delayMs);
    handle.unref();
    return handle;
  },
  cancel(handle) {
    clearTimeout(handle as NodeJS.Timeout);
  },
};

export class UnconfiguredPushSender implements PushSender {
  readonly configured = false;
  send(): Promise<PushSendResult> {
    return Promise.resolve('failed');
  }
}

export const APPROVAL_NOTIFICATION_TEXT = {
  title: 'Onay bekleniyor',
  body: 'Bir sohbette yanıtını bekleyen bir istek var',
} as const;

export const NOTICE_NOTIFICATION_TEXT = {
  title: 'Bir iş sana haber verdi',
  body: 'Ayrıntı için Amadeus uygulamasını aç',
} as const;
