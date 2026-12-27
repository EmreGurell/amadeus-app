import type { ListedTurn } from './gateway-turns';
import type { PushConfig } from './push-config';
import type { PolicyNow } from './approval-push-policy';

// H7.3b-1: when does an agent notice (NotifyUser) deserve a phone
// notification. Pure and in-memory, same clock rules as ApprovalPushPolicy:
// durations on the monotonic clock, only the notice time itself against the
// wall clock. Its counters are its own: approvals never eat notice quota.
//
// "Watched" is sampled, not event-driven: the gateway only reports the current
// watcher count. So a notice is due only if EVERY poll from the first sighting
// to the decision saw watchers === 0 (an unknown count or a failed poll
// disqualifies it for good). Known limit: a client that opens and closes the
// turn between two polls goes unseen and may still get a notification sent.
//
// A notice is due when its turn lists it (last_notice), nobody is reading
// the turn (watchers === 0; a missing count is unknown, never notified),
// nobody was reading it since the notice appeared (someone who saw it live
// does not get buzzed after leaving), and it has stood unseen for
// noticeDelayMs. One notification per notice; at most turnMaxNotifications
// delivered per turn; at most windowMaxNotifications delivered per window
// (events from outside the poll share that window); at most
// pollMaxNotifications attempts per poll.
//
// Failures: at most approvalMaxAttempts tries per notice, waiting
// approvalRetryDelaysMs[n - 1] after the n-th failure; they never count as
// deliveries.
//
// Restart: memory is lost, so notices already sent look new. A notice older
// than noticeMaxAgeMs is not news, and on a cold poll everything due
// collapses into ONE attempt (covered ones are marked only if it is
// delivered), so a restart repeats at most one notification.

export interface DueNotice {
  turnId: string;
  noticeId: string;
  conversationId?: string;
}

interface NoticeMemory {
  firstSeenAt: number;
  lastSeenAt: number;
  delivered: boolean;
  // Someone was reading the turn while this notice stood: they saw it.
  seen: boolean;
  // A poll while this notice stood could not say who was reading (count
  // missing, or the poll failed): "nobody saw it" can no longer be claimed.
  unverified: boolean;
  failures: number;
  lastFailedAt?: number;
}

interface CountMemory {
  deliveries: number;
  lastSeenAt: number;
}

const elapsed = (now: number, since: number) => Math.max(0, now - since);
const noticeKey = (turnId: string, noticeId: string) => `${turnId} ${noticeId}`;
// Poll turns and outside events count in one map; the prefix keeps a turn id
// that happens to look like an event key apart.
const turnCount = (turnId: string) => `t ${turnId}`;
const externalCount = (key: string) => `e ${key}`;

export class NoticePushPolicy {
  private readonly notices = new Map<string, NoticeMemory>();
  private readonly counts = new Map<string, CountMemory>();
  private deliveredTimes: number[] = [];
  private warmedUp = false;
  private cold?: { key: string; covered: DueNotice[] };

  constructor(private readonly config: PushConfig) {}

  coldStart(): void {
    this.warmedUp = false;
  }

  // A poll failed: a reader could have come and gone unseen, so every notice
  // standing now loses the claim that all polls saw nobody.
  pollFailed(): void {
    for (const memory of this.notices.values()) memory.unverified = true;
  }

  observe(listed: ListedTurn[], now: PolicyNow): DueNotice[] {
    const mono = now.mono;
    this.cold = undefined;
    const live = new Set<string>();
    const liveTurns = new Set<string>();
    let due: Array<DueNotice & { waited: number }> = [];

    for (const turn of listed) {
      const count = this.counts.get(turnCount(turn.turnId));
      if (count) count.lastSeenAt = mono;
      liveTurns.add(turnCount(turn.turnId));
      const notice = turn.lastNotice;
      if (!notice) continue;
      const key = noticeKey(turn.turnId, notice.id);
      live.add(key);
      let memory = this.notices.get(key);
      if (!memory) {
        memory = {
          firstSeenAt: mono,
          lastSeenAt: mono,
          delivered: false,
          seen: false,
          unverified: false,
          failures: 0,
        };
        this.notices.set(key, memory);
      }
      memory.lastSeenAt = mono;
      if (turn.watchers === undefined) {
        memory.unverified = true;
        continue;
      }
      if (turn.watchers > 0) memory.seen = true;
      if (memory.delivered || memory.seen || memory.unverified) continue;
      if (memory.failures >= this.config.approvalMaxAttempts) continue;
      if (this.backingOff(memory, mono)) continue;
      if ((count?.deliveries ?? 0) >= this.config.turnMaxNotifications)
        continue;

      let waited: number;
      if (
        notice.at !== undefined &&
        notice.at < now.wall - this.config.noticeMaxAgeMs
      ) {
        continue;
      }
      if (
        notice.at !== undefined &&
        notice.at <= now.wall + this.config.futureToleranceMs
      ) {
        waited = elapsed(now.wall, notice.at);
      } else {
        // No believable time: the first sighting is later, never earlier,
        // than the truth.
        waited = elapsed(mono, memory.firstSeenAt);
      }
      if (waited < this.config.noticeDelayMs) continue;
      due.push({
        turnId: turn.turnId,
        noticeId: notice.id,
        conversationId: turn.conversationId,
        waited,
      });
    }
    this.prune(mono, live, liveTurns);

    due.sort((a, b) => b.waited - a.waited);
    const ids = new Set<string>();
    due = due.filter((d) => {
      if (ids.has(d.noticeId)) return false;
      ids.add(d.noticeId);
      return true;
    });

    if (!this.warmedUp) {
      if (due.length === 0) {
        this.warmedUp = true;
      } else {
        const [first, ...rest] = due;
        due = [first];
        this.cold = {
          key: noticeKey(first.turnId, first.noticeId),
          covered: rest,
        };
      }
    }
    const room = Math.min(
      this.config.pollMaxNotifications,
      this.windowRoom(mono),
    );
    return due
      .slice(0, Math.max(0, room))
      .map(({ turnId, noticeId, conversationId }) => ({
        turnId,
        noticeId,
        conversationId,
      }));
  }

  // The sender was called and no device or channel took it (or one did).
  recordAttempt(due: DueNotice, mono: number, delivered: boolean): void {
    const key = noticeKey(due.turnId, due.noticeId);
    const memory = this.notices.get(key);
    if (memory) {
      if (delivered) {
        memory.delivered = true;
      } else {
        memory.failures += 1;
        memory.lastFailedAt = mono;
      }
    }
    if (delivered) {
      this.addDelivery(turnCount(due.turnId), mono);
    }
    const cold = this.cold;
    if (cold && cold.key === key) {
      this.cold = undefined;
      if (delivered) {
        for (const other of cold.covered) {
          const covered = this.notices.get(
            noticeKey(other.turnId, other.noticeId),
          );
          if (covered) covered.delivered = true;
        }
        this.warmedUp = true;
      }
    }
  }

  // Nothing was really sent (no target left): not an attempt, still a
  // candidate next poll, and a cold collapse on it stays cold.
  recordNotAttempted(due: DueNotice): void {
    if (this.cold && this.cold.key === noticeKey(due.turnId, due.noticeId)) {
      this.cold = undefined;
    }
  }

  // An event outside the poll (an automation's result landing in a chat):
  // `key` names what it is about; same window, same per-key cap.
  admitExternal(key: string, mono: number): boolean {
    this.trimWindow(mono);
    if (this.windowRoom(mono) <= 0) return false;
    const count = this.counts.get(externalCount(key));
    return (count?.deliveries ?? 0) < this.config.turnMaxNotifications;
  }

  recordExternal(key: string, mono: number, delivered: boolean): void {
    if (delivered) this.addDelivery(externalCount(key), mono);
  }

  size(): { notices: number; counts: number; window: number } {
    return {
      notices: this.notices.size,
      counts: this.counts.size,
      window: this.deliveredTimes.length,
    };
  }

  private addDelivery(countKey: string, mono: number): void {
    const count = this.counts.get(countKey) ?? {
      deliveries: 0,
      lastSeenAt: mono,
    };
    count.deliveries += 1;
    count.lastSeenAt = mono;
    this.counts.set(countKey, count);
    this.deliveredTimes.push(mono);
  }

  private windowRoom(mono: number): number {
    this.trimWindow(mono);
    return this.config.windowMaxNotifications - this.deliveredTimes.length;
  }

  private trimWindow(mono: number): void {
    this.deliveredTimes = this.deliveredTimes.filter(
      (at) => elapsed(mono, at) < this.config.windowMs,
    );
  }

  private backingOff(memory: NoticeMemory, mono: number): boolean {
    if (memory.failures === 0) return false;
    const delays = this.config.approvalRetryDelaysMs;
    const delay = delays[Math.min(memory.failures, delays.length) - 1] ?? 0;
    return elapsed(mono, memory.lastFailedAt ?? mono) < delay;
  }

  private prune(mono: number, live: Set<string>, liveTurns: Set<string>): void {
    const keep = Math.max(
      this.config.forgetAfterMs,
      this.config.approvalRetryDelaysMs.reduce((sum, ms) => sum + ms, 0),
    );
    for (const [key, memory] of this.notices) {
      if (!live.has(key) && elapsed(mono, memory.lastSeenAt) > keep) {
        this.notices.delete(key);
      }
    }
    for (const [key, count] of this.counts) {
      if (!liveTurns.has(key) && elapsed(mono, count.lastSeenAt) > keep) {
        this.counts.delete(key);
      }
    }
    this.trimWindow(mono);
  }
}
