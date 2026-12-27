import type { PushConfig } from './push-config';
import type { ListedTurn } from './gateway-turns';

// PUSH-2: when does a waiting approval deserve a phone notification. Pure
// and in-memory; the caller supplies the turn list and both clocks.
//
// Clocks: every duration the policy keeps (gaps, windows, retry delays,
// tombstone life, time since the first sighting) is measured on a MONOTONIC
// clock, so moving the wall clock neither frees nor blocks anything. The
// wall clock is used only against the gateway's `since` (a wall time).
//
// Per turn:
// - running, awaiting_approval.count > 0, a valid `since`, ids present;
// - `watchers` missing (old gateway): unknown, never notify;
// - the candidate is the oldest open id whose retries are not used up
//   (ids are oldest first). If that id was already delivered the turn is
//   covered and nothing else in it is sent while it stays open: the person
//   already knows this turn waits. An id whose retries ran out is skipped,
//   so it never blocks the approvals after it;
// - wait T_unwatched (watchers == 0) or T_watched (watchers > 0). For ids[0]
//   the wait runs from `since` (wall clock); `since` in the future (beyond a
//   small tolerance) or older than maxSinceAge is not believed. A later id,
//   or an unbelievable `since`, uses the backend's own first sighting of
//   that (turn, id) instead (later, never earlier, than the truth);
// - DELIVERED notifications only: per turn at least turnMinGap apart and at
//   most turnMaxNotifications.
//
// Failures (no device got it) are kept per approval: at most
// approvalMaxAttempts tries, the n-th retry approvalRetryDelays[n-1] after
// the n-th failure. They never touch the turn's gap or cap, nor the
// delivered window.
//
// Only a real attempt is recorded: the sender was called and answered sent
// or failed. A due approval for which the sender was never called (every
// target revoked or re-registered before its send, or no target left), or
// whose only answers were invalid_token (that token is gone, so the target
// no longer exists), is released with recordNotAttempted: no per-approval
// try, no failure-window entry, no delivery, nothing marked notified. It is
// a plain candidate again on the next poll.
//
// Across turns, per poll:
// - an approval id is due at most once per poll, even if two turns list it,
//   and an id already delivered under any remembered turn is not sent again;
// - at most pollMaxNotifications attempts per poll; at most
//   windowMaxNotifications DELIVERED per sliding window. Due approvals are
//   taken longest-waiting first; the rest are simply not attempted and come
//   back on the next poll (nothing is lost). The limits count approvals,
//   not devices;
// - failed attempts have their own sliding window: up to windowMaxFailures
//   at the normal pace, past that one attempt per failureProbeMs. A delivery
//   proves the sender works and clears this counter.
//
// Forgetting: a turn or id that leaves the list is kept as a tombstone for
// max(forgetAfter, turnMinGap × turnMaxNotifications, sum of retry delays).
// A turn missing from one poll and back on the next keeps its delivered ids,
// failure counts and gap. After the tombstone expires it is dropped;
// tombstones are also capped in number (oldest dropped first).
//
// Restart: memory is lost, so ids already notified before a restart look new.
// On a cold poll (first after start, or after a stretch with no target
// device) everything already due collapses into ONE attempt (the
// longest-waiting). Only if that attempt is DELIVERED are the others counted
// as covered by it and the policy warm. If nothing could be attempted (no
// room) or the attempt failed, nothing is marked and the next poll is cold
// again, so it collapses again: a restart still costs at most one repeated
// notification, and no approval is silently dropped by an undelivered one.
// The same holds when the collapsed attempt was not really made
// (recordNotAttempted): the policy stays cold.
// A cold poll with nothing due warms up at once.

export interface PolicyNow {
  // Wall clock (ms since epoch): only for the gateway's `since`.
  wall: number;
  // Monotonic clock (ms, arbitrary origin): every duration.
  mono: number;
}

export interface DueApproval {
  turnId: string;
  approvalId: string;
  conversationId?: string;
}

interface ApprovalMemory {
  delivered: boolean;
  failures: number;
  lastFailedAt?: number;
  // Last poll it was seen open in this turn.
  lastSeenAt: number;
}

interface TurnMemory {
  approvals: Map<string, ApprovalMemory>;
  deliveries: number;
  lastDeliveredAt?: number;
  // Last poll the turn was listed as running.
  lastSeenAt: number;
}

interface Sighting {
  firstSeenAt: number;
  lastSeenAt: number;
}

interface ColdCollapse {
  turnId: string;
  approvalId: string;
  covered: DueApproval[];
}

// Tombstones (entries not in the current list) kept at most; live entries
// are bounded by the list itself (MAX_LISTED_TURNS × 64 ids).
export const MAX_TOMBSTONED_TURNS = 1000;
export const MAX_TOMBSTONED_IDS = 5000;

const elapsed = (now: number, since: number) => Math.max(0, now - since);

// Approval ids are only trusted unique within their turn. SAFE_ID has no
// space, so this key is unambiguous.
const sightingKey = (turnId: string, approvalId: string) =>
  `${turnId} ${approvalId}`;

export class ApprovalPushPolicy {
  private readonly turns = new Map<string, TurnMemory>();
  private readonly firstSeen = new Map<string, Sighting>();
  private deliveredTimes: number[] = [];
  private failedTimes: number[] = [];
  private warmedUp = false;
  private cold?: ColdCollapse;

  constructor(private readonly config: PushConfig) {}

  // The next observation is treated like the first after a restart.
  coldStart(): void {
    this.warmedUp = false;
  }

  observe(listed: ListedTurn[], now: PolicyNow): DueApproval[] {
    const mono = now.mono;
    const waiting = listed.filter(
      (turn) => turn.running && turn.count > 0 && turn.ids.length > 0,
    );
    const live = this.touch(listed, waiting, mono);
    this.prune(mono, live);
    this.cold = undefined;

    let due: Array<DueApproval & { waited: number }> = [];
    for (const turn of waiting) {
      if (turn.watchers === undefined || turn.since === undefined) continue;
      const memory = this.turns.get(turn.turnId);

      const candidate = this.candidate(turn, memory);
      if (candidate === undefined) continue;
      if (memory && memory.deliveries >= this.config.turnMaxNotifications) {
        continue;
      }
      if (
        memory?.lastDeliveredAt !== undefined &&
        elapsed(mono, memory.lastDeliveredAt) < this.config.turnMinGapMs
      ) {
        continue;
      }
      if (this.backingOff(memory?.approvals.get(candidate), mono)) continue;

      const believable =
        turn.since <= now.wall + this.config.futureToleranceMs &&
        turn.since >= now.wall - this.config.maxSinceAgeMs;
      const waited =
        candidate === turn.ids[0] && believable
          ? elapsed(now.wall, turn.since)
          : elapsed(
              mono,
              this.firstSeen.get(sightingKey(turn.turnId, candidate))!
                .firstSeenAt,
            );
      const threshold =
        turn.watchers === 0 ? this.config.unwatchedMs : this.config.watchedMs;
      if (waited < threshold) continue;

      due.push({
        turnId: turn.turnId,
        approvalId: candidate,
        conversationId: turn.conversationId,
        waited,
      });
    }

    // Longest waiting first (stable: list order breaks ties), then one per
    // approval id, and never an id some other remembered turn delivered.
    due.sort((a, b) => b.waited - a.waited);
    const ids = new Set<string>();
    due = due.filter((d) => {
      if (ids.has(d.approvalId) || this.deliveredAnywhere(d.approvalId)) {
        return false;
      }
      ids.add(d.approvalId);
      return true;
    });

    if (!this.warmedUp) {
      if (due.length === 0) {
        this.warmedUp = true;
      } else {
        const [first, ...rest] = due;
        due = [first];
        this.cold = {
          turnId: first.turnId,
          approvalId: first.approvalId,
          covered: rest,
        };
      }
    }

    return due
      .slice(0, this.room(mono))
      .map(({ turnId, approvalId, conversationId }) => ({
        turnId,
        approvalId,
        conversationId,
      }));
  }

  // A due approval for which no real send happened (see the header): nothing
  // is counted or marked, and a cold collapse on it stays cold.
  recordNotAttempted(due: DueApproval): void {
    const cold = this.cold;
    if (
      cold &&
      cold.turnId === due.turnId &&
      cold.approvalId === due.approvalId
    ) {
      this.cold = undefined;
    }
  }

  // A send was really attempted (the sender answered sent or failed for at
  // least one target); `delivered` means at least one device got it.
  recordAttempt(due: DueApproval, mono: number, delivered: boolean): void {
    const memory = this.memory(due.turnId, mono);
    const approval = this.approval(memory, due.approvalId, mono);
    if (delivered) {
      approval.delivered = true;
      memory.deliveries += 1;
      memory.lastDeliveredAt = mono;
      this.deliveredTimes.push(mono);
      this.failedTimes = [];
    } else {
      approval.failures += 1;
      approval.lastFailedAt = mono;
      this.failedTimes.push(mono);
    }

    const cold = this.cold;
    if (
      cold &&
      cold.turnId === due.turnId &&
      cold.approvalId === due.approvalId
    ) {
      this.cold = undefined;
      if (delivered) {
        // Covered by this one notification; not counted as deliveries.
        for (const other of cold.covered) {
          const turn = this.memory(other.turnId, mono);
          this.approval(turn, other.approvalId, mono).delivered = true;
        }
        this.warmedUp = true;
      }
    }
  }

  // Test/diagnostic view of how much is held.
  size(): { turns: number; ids: number; window: number; failures: number } {
    return {
      turns: this.turns.size,
      ids: this.firstSeen.size,
      window: this.deliveredTimes.length,
      failures: this.failedTimes.length,
    };
  }

  private get forgetAfterMs(): number {
    return Math.max(
      this.config.forgetAfterMs,
      this.config.turnMinGapMs * this.config.turnMaxNotifications,
      this.config.approvalRetryDelaysMs.reduce((sum, ms) => sum + ms, 0),
    );
  }

  // Attempts allowed this poll.
  private room(mono: number): number {
    const delivered =
      this.config.windowMaxNotifications - this.deliveredTimes.length;
    let failures = this.config.windowMaxFailures - this.failedTimes.length;
    if (failures <= 0) {
      const last = this.failedTimes[this.failedTimes.length - 1];
      failures =
        last === undefined || elapsed(mono, last) >= this.config.failureProbeMs
          ? 1
          : 0;
    }
    return Math.max(
      0,
      Math.min(this.config.pollMaxNotifications, delivered, failures),
    );
  }

  private candidate(
    turn: ListedTurn,
    memory: TurnMemory | undefined,
  ): string | undefined {
    for (const id of turn.ids) {
      const approval = memory?.approvals.get(id);
      if (approval?.delivered) return undefined;
      if (approval && approval.failures >= this.config.approvalMaxAttempts) {
        continue;
      }
      return id;
    }
    return undefined;
  }

  private backingOff(approval: ApprovalMemory | undefined, mono: number) {
    if (!approval || approval.failures === 0) return false;
    const delays = this.config.approvalRetryDelaysMs;
    const delay = delays[Math.min(approval.failures, delays.length) - 1] ?? 0;
    return elapsed(mono, approval.lastFailedAt ?? mono) < delay;
  }

  private memory(turnId: string, mono: number): TurnMemory {
    let memory = this.turns.get(turnId);
    if (!memory) {
      memory = { approvals: new Map(), deliveries: 0, lastSeenAt: mono };
      this.turns.set(turnId, memory);
    }
    return memory;
  }

  private approval(
    memory: TurnMemory,
    approvalId: string,
    mono: number,
  ): ApprovalMemory {
    let approval = memory.approvals.get(approvalId);
    if (!approval) {
      approval = { delivered: false, failures: 0, lastSeenAt: mono };
      memory.approvals.set(approvalId, approval);
    }
    return approval;
  }

  private deliveredAnywhere(approvalId: string): boolean {
    for (const memory of this.turns.values()) {
      if (memory.approvals.get(approvalId)?.delivered) return true;
    }
    return false;
  }

  // Marks what the list shows right now; returns the live keys.
  private touch(
    listed: ListedTurn[],
    waiting: ListedTurn[],
    mono: number,
  ): { turns: Set<string>; ids: Set<string> } {
    const liveTurns = new Set<string>();
    for (const turn of listed) {
      if (!turn.running) continue;
      liveTurns.add(turn.turnId);
      const memory = this.turns.get(turn.turnId);
      if (memory) memory.lastSeenAt = mono;
    }
    const liveIds = new Set<string>();
    for (const turn of waiting) {
      const memory = this.turns.get(turn.turnId);
      for (const id of turn.ids) {
        const key = sightingKey(turn.turnId, id);
        liveIds.add(key);
        const sighting = this.firstSeen.get(key);
        if (sighting) sighting.lastSeenAt = mono;
        else this.firstSeen.set(key, { firstSeenAt: mono, lastSeenAt: mono });
        const approval = memory?.approvals.get(id);
        if (approval) approval.lastSeenAt = mono;
      }
    }
    return { turns: liveTurns, ids: liveIds };
  }

  // Expired tombstones go; then, if still too many, the oldest go first.
  // Live entries are never dropped here.
  private prune(mono: number, live: { turns: Set<string>; ids: Set<string> }) {
    const keep = this.forgetAfterMs;
    for (const [turnId, memory] of this.turns) {
      if (!live.turns.has(turnId) && elapsed(mono, memory.lastSeenAt) > keep) {
        this.turns.delete(turnId);
        continue;
      }
      for (const [id, approval] of memory.approvals) {
        if (elapsed(mono, approval.lastSeenAt) > keep) {
          memory.approvals.delete(id);
        }
      }
    }
    for (const [key, sighting] of this.firstSeen) {
      if (!live.ids.has(key) && elapsed(mono, sighting.lastSeenAt) > keep) {
        this.firstSeen.delete(key);
      }
    }
    evictOldest(
      this.turns,
      (turnId) => !live.turns.has(turnId),
      (memory) => memory.lastSeenAt,
      MAX_TOMBSTONED_TURNS,
    );
    evictOldest(
      this.firstSeen,
      (key) => !live.ids.has(key),
      (sighting) => sighting.lastSeenAt,
      MAX_TOMBSTONED_IDS,
    );
    const inWindow = (at: number) => elapsed(mono, at) < this.config.windowMs;
    this.deliveredTimes = this.deliveredTimes.filter(inWindow);
    this.failedTimes = this.failedTimes.filter(inWindow);
  }
}

function evictOldest<V>(
  map: Map<string, V>,
  isTombstone: (key: string) => boolean,
  lastSeen: (value: V) => number,
  max: number,
): void {
  const tombstones = [...map].filter(([key]) => isTombstone(key));
  if (tombstones.length <= max) return;
  tombstones.sort((a, b) => lastSeen(a[1]) - lastSeen(b[1]));
  for (const [key] of tombstones.slice(0, tombstones.length - max)) {
    map.delete(key);
  }
}
