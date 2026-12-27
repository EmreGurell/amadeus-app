import {
  Inject,
  Injectable,
  Logger,
  OnModuleDestroy,
  OnModuleInit,
  Optional,
} from '@nestjs/common';
import { eq } from 'drizzle-orm';
import { createHash } from 'node:crypto';
import { performance } from 'node:perf_hooks';
import { DB } from '../db/database.module';
import type { DrizzleDb } from '../db/client';
import { chatSessions } from '../db/schema';
import { DevicesService } from '../devices/devices.service';
import { EventsService, type ChangeEventView } from '../events/events.service';
import { gatewayAuthHeaders, gatewayUrl } from '../gateway-client';
import { ApprovalPushPolicy, type DueApproval } from './approval-push-policy';
import { readGatewayTurns } from './gateway-turns';
import { NoticePushPolicy, type DueNotice } from './notice-push-policy';
import { pushConfigFromEnv, type PushConfig } from './push-config';
import {
  APPROVAL_NOTIFICATION_TEXT,
  PUSH_CLOCK,
  PUSH_CONFIG,
  PUSH_FETCH,
  PUSH_MONOTONIC_CLOCK,
  PUSH_SCHEDULER,
  NOTICE_NOTIFICATION_TEXT,
  PUSH_SENDER,
  PUSH_TELEGRAM,
  realScheduler,
  type Clock,
  type FetchLike,
  type PushNotification,
  type PushSendMeta,
  type PushSendResult,
  type PushSender,
  type PushTelegramChannel,
  type Scheduler,
} from './push.types';

export type PollOutcome =
  | { kind: 'disabled' }
  | { kind: 'stopped' }
  | { kind: 'no_targets' }
  | { kind: 'error'; reason: string }
  | { kind: 'ok'; due: number };

// Backend chat ids are SQLite integer keys.
// Delivered-result events waiting for their turn to send.
const MAX_WAITING_CHATS = 32;

const CHAT_ID = /^[1-9][0-9]{0,15}$/;

type Counts = Record<PushSendResult | 'skipped', number>;

// Derived, content-free collapse id: a hash of ids the lock screen never
// shows, cut to what APNs allows (64 bytes).
const collapseId = (prefix: string, ...parts: string[]) =>
  `${prefix}-${createHash('sha256').update(parts.join(' ')).digest('hex').slice(0, 24)}`;

// PUSH-2 / H7.3b-1: polls the gateway's turn list and wakes the person's
// channels (APNs phones, a Telegram bot) when an approval has waited too long
// or an agent left a notice nobody saw. A notification counts as sent when at
// least one channel took it. Off unless a channel exists AND the matching
// switch is on (AMADEUS_PUSH_APPROVALS / AMADEUS_PUSH_NOTICES; a configured
// Telegram channel switches both on unless set to 0). Logs carry counts and
// outcome kinds only: never a push token, bot token, approval id, chat id or
// the gateway address.
@Injectable()
export class ApprovalPushService implements OnModuleInit, OnModuleDestroy {
  private readonly logger = new Logger(ApprovalPushService.name);
  private readonly config: PushConfig;
  private readonly fetch: FetchLike;
  private readonly now: Clock;
  private readonly monotonic: Clock;
  private readonly scheduler: Scheduler;
  private readonly policy: ApprovalPushPolicy;
  private readonly noticePolicy: NoticePushPolicy;
  private readonly unsubscribers: Array<() => void> = [];
  // Outside events (a delivered automation result) run one at a time so the
  // quota check and its record cannot interleave. Waiting chats sit in a
  // bounded set: a burst while sending is slow merges per chat and drops the
  // overflow instead of growing without limit.
  private readonly waitingChats = new Set<string>();
  private draining = false;
  private overflowWarned = false;
  private timer: unknown;
  // The timer chain runs only between onModuleInit and onModuleDestroy.
  private stopped = true;
  // Set once by onModuleDestroy. A poll still in flight then finishes
  // WITHOUT sending: on shutdown the database may be closing, and a send
  // whose outcome cannot be recorded would only repeat after the restart.
  private destroyed = false;
  private inFlight?: Promise<PollOutcome>;
  private failures = 0;
  private hadTargets = false;

  constructor(
    private readonly devices: DevicesService,
    @Inject(DB) private readonly db: DrizzleDb,
    @Inject(PUSH_SENDER) private readonly sender: PushSender,
    @Optional() @Inject(PUSH_FETCH) fetchImpl?: FetchLike,
    @Optional() @Inject(PUSH_CLOCK) clock?: Clock,
    @Optional() @Inject(PUSH_SCHEDULER) scheduler?: Scheduler,
    @Optional() @Inject(PUSH_CONFIG) config?: PushConfig,
    @Optional() @Inject(PUSH_MONOTONIC_CLOCK) monotonic?: Clock,
    @Optional()
    @Inject(PUSH_TELEGRAM)
    private readonly telegram?: PushTelegramChannel,
    @Optional() private readonly events?: EventsService,
  ) {
    this.config = config ?? pushConfigFromEnv(process.env);
    this.fetch = fetchImpl ?? ((url, init) => fetch(url, init));
    this.now = clock ?? Date.now;
    this.monotonic = monotonic ?? (() => performance.now());
    this.scheduler = scheduler ?? realScheduler;
    this.policy = new ApprovalPushPolicy(this.config);
    this.noticePolicy = new NoticePushPolicy(this.config);
  }

  onModuleInit(): void {
    if (this.telegram) {
      this.unsubscribers.push(
        this.telegram.onChange(() => this.ensureRunning(false)),
      );
    }
    if (this.sender.onChange) {
      this.unsubscribers.push(
        this.sender.onChange(() => this.ensureRunning(false)),
      );
    }
    // A phone registering its token (or the last one going) starts / ends the
    // chain: an APNs setup with no phone must not keep a timer running.
    this.unsubscribers.push(
      this.devices.onPushTargetsChange(() => this.ensureRunning(false)),
    );
    if (this.events) {
      this.unsubscribers.push(
        this.events.subscribe((event) => this.onChange(event)),
      );
    }
    this.ensureRunning(true);
  }

  onModuleDestroy(): void {
    this.stopped = true;
    this.destroyed = true;
    if (this.timer !== undefined) this.scheduler.cancel(this.timer);
    this.timer = undefined;
    for (const unsubscribe of this.unsubscribers.splice(0)) unsubscribe();
  }

  private telegramOn(): boolean {
    return this.telegram?.available === true;
  }

  // An APNs key set up from the UI plus a registered phone counts like a
  // configured Telegram channel; the env-built APNs path keeps needing its
  // explicit switch.
  private apnsFromSettingsOn(): boolean {
    return (
      this.sender.fromSettings === true &&
      this.sender.configured &&
      this.devices.hasPushTargets()
    );
  }

  // A configured Telegram channel turns both kinds on (unless set to 0).
  private approvalsOn(): boolean {
    return (
      !this.config.approvalsOff &&
      (this.config.enabled || this.telegramOn() || this.apnsFromSettingsOn())
    );
  }

  private noticesOn(): boolean {
    return (
      !this.config.noticesOff &&
      (this.config.noticesEnabled ||
        this.telegramOn() ||
        this.apnsFromSettingsOn())
    );
  }


  // Starts the timer chain when something is on and a channel exists. Safe to
  // call any time: a running chain is left alone.
  private ensureRunning(initial: boolean): void {
    if (!this.stopped || this.destroyed) return;
    if (!this.approvalsOn() && !this.noticesOn()) return;
    if (!this.hasChannel()) {
      // A configured sender with no phone yet is normal: stay quiet, a token
      // registration starts the chain. Warn only when nothing could ever send.
      if (initial && !this.sender.configured && !this.telegramOn()) {
        this.logger.warn(
          this.config.enabled || !this.config.noticesEnabled
            ? 'AMADEUS_PUSH_APPROVALS açık ama push göndericisi yapılandırılmadı; onay yoklaması başlamadı.'
            : 'AMADEUS_PUSH_NOTICES açık ama push göndericisi yapılandırılmadı; haber yoklaması başlamadı.',
        );
      }
      return;
    }
    this.stopped = false;
    this.logger.log(
      `Bildirim yoklaması açık (her ${Math.round(this.config.pollIntervalMs / 1000)} sn).`,
    );
    this.scheduleNext(this.config.pollIntervalMs);
  }

  // Delay before the next poll: the interval, doubled per consecutive
  // failure, capped.
  nextDelayMs(): number {
    if (this.failures === 0) return this.config.pollIntervalMs;
    return Math.min(
      this.config.pollIntervalMs * 2 ** Math.min(this.failures, 16),
      this.config.maxBackoffMs,
    );
  }

  // One poll. A call while another is running joins it instead of starting
  // a second request.
  pollOnce(): Promise<PollOutcome> {
    if (!this.approvalsOn() && !this.noticesOn()) {
      return Promise.resolve({ kind: 'disabled' });
    }
    if (this.destroyed) return Promise.resolve({ kind: 'stopped' });
    if (!this.inFlight) {
      this.inFlight = this.poll().finally(() => {
        this.inFlight = undefined;
      });
    }
    return this.inFlight;
  }

  private scheduleNext(delayMs: number): void {
    if (this.stopped) return;
    this.timer = this.scheduler.schedule(() => {
      this.timer = undefined;
      void this.pollOnce()
        .catch(() => undefined)
        .finally(() => {
          // The last channel went away: let the chain end; the next change
          // (a channel configured) starts it again.
          if (
            !this.hasChannel() ||
            (!this.approvalsOn() && !this.noticesOn())
          ) {
            this.stopped = true;
            this.noteNoChannel();
            return;
          }
          this.scheduleNext(this.nextDelayMs());
        });
    }, delayMs);
  }

  private async poll(): Promise<PollOutcome> {
    // No phone can be woken: do not touch the gateway at all. When one
    // appears, the first poll is a cold start again (see policy).
    if (!this.hasChannel()) {
      this.noteNoChannel();
      return { kind: 'no_targets' };
    }
    this.hadTargets = true;

    const read = await readGatewayTurns(
      this.fetch,
      `${gatewayUrl()}/v1/chat/turns`,
      gatewayAuthHeaders(),
      {
        maxBytes: this.config.maxResponseBytes,
        timeoutMs: this.config.requestTimeoutMs,
        scheduler: this.scheduler,
      },
    );
    if (this.destroyed) return { kind: 'stopped' };
    if (!read.ok) {
      this.noticePolicy.pollFailed();
      this.failures += 1;
      if (this.failures === 1 || this.failures % 20 === 0) {
        this.logger.warn(
          `Gateway tur listesi okunamadı (${read.reason}); art arda ${this.failures}. hata.`,
        );
      }
      return { kind: 'error', reason: read.reason };
    }
    if (this.failures > 0) {
      this.logger.log(
        `Gateway tur listesi ${this.failures} hatadan sonra okundu.`,
      );
    }
    this.failures = 0;

    const clock = { wall: this.now(), mono: this.monotonic() };
    const due = this.approvalsOn()
      ? this.policy.observe(read.turns, clock)
      : [];
    const dueNotices = this.noticesOn()
      ? this.noticePolicy.observe(read.turns, clock)
      : [];
    for (const approval of due) {
      if (this.destroyed) return { kind: 'stopped' };
      await this.deliver(approval);
    }
    for (const notice of dueNotices) {
      if (this.destroyed) return { kind: 'stopped' };
      await this.deliverNotice(notice);
    }
    return { kind: 'ok', due: due.length + dueNotices.length };
  }

  // When a channel appears again, the first poll is a cold start.
  private noteNoChannel(): void {
    if (this.hadTargets) {
      this.policy.coldStart();
      this.noticePolicy.coldStart();
    }
    this.hadTargets = false;
  }

  // Something can receive a notification right now: an APNs-registered phone
  // (with a configured sender) or a usable Telegram channel.
  private hasChannel(): boolean {
    return (
      this.telegramOn() ||
      (this.sender.configured && this.devices.hasPushTargets())
    );
  }

  // Hands one notification to every channel and counts what each said. The
  // Telegram call runs next to the device loop, so a slow bot does not hold
  // the phones up (both have their own timeouts).
  private async dispatch(
    notification: PushNotification,
    meta: PushSendMeta,
  ): Promise<Counts> {
    const counts: Counts = { sent: 0, invalid_token: 0, failed: 0, skipped: 0 };
    const telegram =
      this.telegram && this.telegram.available && !this.destroyed
        ? this.telegram.send(notification).catch(() => 'failed' as const)
        : undefined;
    if (this.sender.configured) {
      // One target per token (see DevicesService.pushTargets).
      for (const target of this.devices.pushTargets()) {
        if (this.destroyed) {
          counts.skipped += 1;
          continue;
        }
        // Re-checked per device right before sending: revoked or re-registered
        // since the list was read means no send.
        if (!this.devices.isPushTargetCurrent(target)) {
          counts.skipped += 1;
          continue;
        }
        let result: PushSendResult;
        try {
          result = await this.sender.send(target, notification, meta);
        } catch {
          result = 'failed';
        }
        if (result !== 'sent' && result !== 'invalid_token') result = 'failed';
        counts[result] += 1;
        if (result === 'invalid_token') this.devices.dropPushToken(target);
      }
    }
    if (telegram) counts[(await telegram) === 'sent' ? 'sent' : 'failed'] += 1;
    return counts;
  }

  private async deliver(approval: DueApproval): Promise<void> {
    const counts = await this.dispatch(this.notificationFor(approval), {
      collapseId: collapseId('ap', approval.turnId, approval.approvalId),
    });
    // Only a real attempt counts (see ApprovalPushPolicy): sent (by any
    // channel) wins, then failed. No call at all, or invalid_token only (those
    // tokens are gone, so there is no target left to retry for), is not an
    // attempt.
    if (counts.sent > 0) {
      this.policy.recordAttempt(approval, this.monotonic(), true);
    } else if (counts.failed > 0) {
      this.policy.recordAttempt(approval, this.monotonic(), false);
    } else {
      this.policy.recordNotAttempted(approval);
    }
    this.logger.log(
      `Onay bildirimi: gönderildi ${counts.sent}, geçersiz token ${counts.invalid_token}, hata ${counts.failed}, atlandı ${counts.skipped}.`,
    );
  }

  private async deliverNotice(notice: DueNotice): Promise<void> {
    const counts = await this.dispatch(
      this.noticeNotification(notice.conversationId),
      {
        collapseId: collapseId('nt', notice.turnId),
      },
    );
    if (counts.sent > 0) {
      this.noticePolicy.recordAttempt(notice, this.monotonic(), true);
    } else if (counts.failed > 0) {
      this.noticePolicy.recordAttempt(notice, this.monotonic(), false);
    } else {
      this.noticePolicy.recordNotAttempted(notice);
    }
    this.logger.log(
      `Haber bildirimi: gönderildi ${counts.sent}, geçersiz token ${counts.invalid_token}, hata ${counts.failed}, atlandı ${counts.skipped}.`,
    );
  }

  // H7.2d: an automation's accepted result landed in its chat. Whether that
  // chat is open on some client is not known here (the gateway lists turns,
  // not what the desktop shows), so it is always sent, within the notice quota.
  private onChange(event: ChangeEventView): void {
    if (event.collection !== 'chat_sessions' || event.kind !== 'delivered')
      return;
    if (this.destroyed || this.waitingChats.has(event.entity_id)) return;
    if (this.waitingChats.size >= MAX_WAITING_CHATS) {
      if (!this.overflowWarned) {
        this.overflowWarned = true;
        this.logger.warn(
          `Otomasyon sonucu bildirim kuyruğu dolu (${MAX_WAITING_CHATS}); fazlası atıldı.`,
        );
      }
      return;
    }
    this.waitingChats.add(event.entity_id);
    void this.drainWaiting();
  }

  private async drainWaiting(): Promise<void> {
    if (this.draining) return;
    this.draining = true;
    try {
      while (!this.destroyed) {
        const next = this.waitingChats.values().next();
        if (next.done) break;
        this.waitingChats.delete(next.value);
        try {
          await this.notifyDelivered(next.value);
        } catch {
          // One failed notification must not stop the rest.
        }
      }
    } finally {
      this.draining = false;
      this.overflowWarned = false;
      if (this.destroyed) this.waitingChats.clear();
    }
  }

  private async notifyDelivered(chatId: string): Promise<void> {
    if (this.destroyed || !this.noticesOn() || !this.hasChannel()) return;
    const key = `chat:${chatId}`;
    if (!this.noticePolicy.admitExternal(key, this.monotonic())) return;
    const counts = await this.dispatch(this.noticeNotification(chatId), {
      collapseId: collapseId('nt', key),
    });
    this.noticePolicy.recordExternal(key, this.monotonic(), counts.sent > 0);
    this.logger.log(
      `Otomasyon sonucu bildirimi: gönderildi ${counts.sent}, geçersiz token ${counts.invalid_token}, hata ${counts.failed}, atlandı ${counts.skipped}.`,
    );
  }

  private noticeNotification(
    conversationId: string | undefined,
  ): PushNotification {
    const href = this.chatHref(conversationId);
    return {
      title: NOTICE_NOTIFICATION_TEXT.title,
      body: NOTICE_NOTIFICATION_TEXT.body,
      data: href ? { kind: 'agent_notice', href } : { kind: 'agent_notice' },
    };
  }

  private notificationFor(approval: DueApproval): PushNotification {
    const href = this.chatHref(approval.conversationId);
    return {
      title: APPROVAL_NOTIFICATION_TEXT.title,
      body: APPROVAL_NOTIFICATION_TEXT.body,
      data: href
        ? { kind: 'approval_request', href }
        : { kind: 'approval_request' },
    };
  }

  // Only a chat row that really exists here becomes a link; anything else
  // from the gateway is dropped, not copied.
  private chatHref(conversationId: string | undefined): string | undefined {
    if (!conversationId || !CHAT_ID.test(conversationId)) return undefined;
    const id = Number(conversationId);
    if (!Number.isSafeInteger(id)) return undefined;
    const row = this.db
      .select({ id: chatSessions.id })
      .from(chatSessions)
      .where(eq(chatSessions.id, id))
      .get();
    return row ? `/sohbet/${row.id}` : undefined;
  }
}
