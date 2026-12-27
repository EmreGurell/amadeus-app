import { ApprovalPushPolicy, MAX_TOMBSTONED_IDS, MAX_TOMBSTONED_TURNS, type DueApproval } from './approval-push-policy';
import type { ListedTurn } from './gateway-turns';
import { PUSH_DEFAULTS, pushConfigFromEnv, type PushConfig } from './push-config';

const T0 = Date.parse('2026-12-05T10:00:00.000Z');
const SEC = 1000;
const MIN = 60 * SEC;

function turn(over: Partial<ListedTurn> = {}): ListedTurn {
  return {
    turnId: 'turn-1',
    running: true,
    conversationId: '7',
    watchers: 0,
    count: 1,
    since: T0,
    ids: ['ap-1'],
    ...over,
  };
}

// Both clocks in step (the usual case); `mono` given separately for the
// clock-jump tests. The monotonic value is T-based only for readability.
const at = (wall: number, mono = wall) => ({ wall, mono });

const make = (config: Partial<PushConfig> = {}) =>
  new ApprovalPushPolicy({ ...PUSH_DEFAULTS, enabled: true, ...config });

// Warm the policy with an empty list so tests exercise steady state unless
// they are about the restart rule.
function warm(policy = make()) {
  policy.observe([], at(T0));
  return policy;
}

// Observe, then record every due approval with one outcome.
function step(policy: ApprovalPushPolicy, listed: ListedTurn[], wall: number, delivered: boolean, mono = wall): DueApproval[] {
  const due = policy.observe(listed, at(wall, mono));
  for (const d of due) policy.recordAttempt(d, mono, delivered);
  return due;
}

const many = (n: number, over: Partial<ListedTurn> = {}) =>
  Array.from({ length: n }, (_, i) => turn({ turnId: `turn-${i}`, ids: [`ap-${i}`], ...over }));

describe('ApprovalPushPolicy', () => {
  it('unwatched: notifies once T_unwatched (60 s) has passed since `since`', () => {
    const policy = warm();
    expect(policy.observe([turn()], at(T0 + 59 * SEC))).toEqual([]);
    expect(policy.observe([turn()], at(T0 + 60 * SEC))).toEqual([{ turnId: 'turn-1', approvalId: 'ap-1', conversationId: '7' }]);
  });

  it('watched: waits T_watched (300 s)', () => {
    const policy = warm();
    expect(policy.observe([turn({ watchers: 1 })], at(T0 + 299 * SEC))).toEqual([]);
    expect(policy.observe([turn({ watchers: 2 })], at(T0 + 300 * SEC))).toHaveLength(1);
  });

  it('never notifies when `watchers` is missing (old gateway)', () => {
    const policy = warm();
    expect(policy.observe([turn({ watchers: undefined })], at(T0 + 3600 * SEC))).toEqual([]);
  });

  it('requires a running turn, count > 0, a valid since and ids', () => {
    const policy = warm();
    const late = T0 + 10 * MIN;
    expect(policy.observe([turn({ running: false })], at(late))).toEqual([]);
    expect(policy.observe([turn({ count: 0 })], at(late))).toEqual([]);
    expect(policy.observe([turn({ since: undefined })], at(late))).toEqual([]);
    expect(policy.observe([turn({ ids: [] })], at(late))).toEqual([]);
  });

  it('since in the future: uses the backend first sighting, not the gateway clock', () => {
    const policy = warm();
    const future = T0 + 10 * MIN;
    // First seen at T0; the gateway claims it opened 10 min from now.
    expect(policy.observe([turn({ since: future })], at(T0))).toEqual([]);
    expect(policy.observe([turn({ since: future })], at(T0 + 59 * SEC))).toEqual([]);
    expect(policy.observe([turn({ since: future })], at(T0 + 60 * SEC))).toHaveLength(1);
  });

  it('a few seconds of skew ahead is tolerated', () => {
    const policy = warm();
    expect(policy.observe([turn({ since: T0 + 3 * SEC })], at(T0))).toEqual([]);
    expect(policy.observe([turn({ since: T0 + 3 * SEC })], at(T0 + 63 * SEC))).toHaveLength(1);
  });

  it('since older than 7 days: not believed, the first sighting counts', () => {
    const policy = warm();
    const ancient = T0 - 8 * 24 * 60 * MIN;
    expect(policy.observe([turn({ since: ancient })], at(T0))).toEqual([]);
    expect(policy.observe([turn({ since: ancient })], at(T0 + 60 * SEC))).toHaveLength(1);
  });

  it('dedupes: one notification per approval id', () => {
    const policy = warm();
    expect(step(policy, [turn()], T0 + MIN, true)).toHaveLength(1);
    for (let t = 2; t < 30; t += 1) expect(policy.observe([turn()], at(T0 + t * MIN))).toEqual([]);
  });

  it('several open approvals in one turn: a delivered oldest id covers the turn; the next after it closes and passes its own threshold', () => {
    const policy = warm();
    const both = turn({ count: 2, ids: ['ap-old', 'ap-new'] });
    const due = step(policy, [both], T0 + MIN, true);
    expect(due.map((d) => d.approvalId)).toEqual(['ap-old']);
    expect(policy.observe([both], at(T0 + 10 * MIN))).toEqual([]);

    // ap-old answered; ap-new opened at T0 + 30 s (gateway's `since` moves).
    const next = turn({ count: 1, ids: ['ap-new'], since: T0 + 30 * SEC });
    // Past its own threshold, but the per-turn gap (5 min from the delivery) holds it back.
    expect(policy.observe([next], at(T0 + 3 * MIN))).toEqual([]);
    expect(policy.observe([next], at(T0 + 6 * MIN)).map((d) => d.approvalId)).toEqual(['ap-new']);
  });

  it('per turn: at least 5 min apart and at most 3 delivered notifications', () => {
    const policy = warm();
    let now = T0 + MIN;
    const sent: string[] = [];
    for (let i = 0; i < 10; i += 1) {
      for (const d of step(policy, [turn({ ids: [`ap-${i}`], since: now - 2 * MIN })], now, true)) {
        sent.push(`${d.approvalId}@${(now - T0) / MIN}`);
      }
      now += MIN;
    }
    // ap-0 at 1 min, the gap blocks ap-1..ap-4, ap-5 at 6 min, the gap blocks ap-6..ap-9.
    expect(sent).toEqual(['ap-0@1', 'ap-5@6']);
    const capped = warm();
    now = T0 + MIN;
    let count = 0;
    for (let i = 0; i < 10; i += 1) {
      count += step(capped, [turn({ ids: [`ap-${i}`], since: now - 2 * MIN })], now, true).length;
      now += 5 * MIN;
    }
    expect(count).toBe(3);
  });

  it('an id that leaves the list before its threshold is never notified (e.g. bridge CLI timeout withdrew it)', () => {
    const policy = warm();
    expect(policy.observe([turn()], at(T0 + 30 * SEC))).toEqual([]);
    // Withdrawn: the turn is still running, nothing waits.
    expect(policy.observe([turn({ count: 0, ids: [], since: undefined })], at(T0 + 45 * SEC))).toEqual([]);
    expect(policy.observe([turn({ count: 0, ids: [], since: undefined })], at(T0 + 5 * MIN))).toEqual([]);
    // Kept as a tombstone for 30 min after it was last seen, then dropped.
    expect(policy.size().ids).toBe(1);
    policy.observe([turn({ count: 0, ids: [], since: undefined })], at(T0 + 30 * SEC + 30 * MIN + 1));
    expect(policy.size().ids).toBe(0);
  });

  it('a finished turn and its notified id are tombstoned for 30 min, then forgotten', () => {
    const policy = warm();
    step(policy, [turn()], T0 + MIN, true);
    expect(policy.size()).toMatchObject({ turns: 1, ids: 1 });
    policy.observe([turn({ running: false, count: 0, ids: [] })], at(T0 + 2 * MIN));
    expect(policy.size()).toMatchObject({ turns: 1, ids: 1 });
    policy.observe([], at(T0 + 31 * MIN));
    expect(policy.size()).toMatchObject({ turns: 1, ids: 1 }); // exactly 30 min: still kept
    policy.observe([], at(T0 + 31 * MIN + 1));
    expect(policy.size()).toMatchObject({ turns: 0, ids: 0 });
  });

  it('a turn missing from one poll keeps its notified id: no second notification when it is back', () => {
    const policy = warm();
    step(policy, [turn()], T0 + MIN, true);
    expect(policy.observe([], at(T0 + MIN + 15 * SEC))).toEqual([]); // the gateway dropped it once
    for (let t = 2; t < 25; t += 1) expect(policy.observe([turn()], at(T0 + t * MIN))).toEqual([]);
  });

  it('a turn missing from one poll keeps the approval retry delay and attempt count', () => {
    const policy = warm();
    step(policy, [turn()], T0 + MIN, false); // failed: retry after 1 min
    policy.observe([], at(T0 + MIN + 15 * SEC));
    expect(policy.observe([turn()], at(T0 + MIN + 30 * SEC))).toEqual([]); // delay still holds
    expect(policy.observe([turn()], at(T0 + 2 * MIN))).toHaveLength(1);

    // Three tries per approval in total; absences in between do not reset it.
    const capped = warm();
    let now = T0 + MIN;
    let attempts = 0;
    for (let i = 0; i < 6; i += 1) {
      attempts += step(capped, [turn()], now, false).length;
      capped.observe([], at(now + 15 * SEC));
      now += 6 * MIN;
    }
    expect(attempts).toBe(3);
  });

  it('a tombstone that expired is gone: the turn starts over', () => {
    const policy = warm();
    step(policy, [turn()], T0 + MIN, true);
    policy.observe([], at(T0 + 2 * MIN));
    policy.observe([], at(T0 + 40 * MIN));
    expect(policy.size()).toMatchObject({ turns: 0, ids: 0 });
    expect(policy.observe([turn()], at(T0 + 41 * MIN))).toHaveLength(1);
  });

  it('tombstones are capped in number; the oldest go first, live entries never', () => {
    const policy = make({ windowMaxNotifications: 1e6, pollMaxNotifications: 1e6, windowMaxFailures: 1e6 });
    policy.observe([], at(T0));
    const batch = (prefix: string, n: number) =>
      Array.from({ length: n }, (_, i) => turn({ turnId: `${prefix}-${i}`, ids: Array.from({ length: 10 }, (_, j) => `ap-${prefix}-${i}-${j}`) }));
    const a = batch('a', 600);
    const b = batch('b', 600);
    const t1 = T0 + 2 * MIN;
    step(policy, a, t1, true);
    const t2 = t1 + MIN;
    step(policy, b, t2, true);
    policy.observe([], at(t2 + 15 * SEC));
    expect(policy.size()).toMatchObject({ turns: MAX_TOMBSTONED_TURNS, ids: MAX_TOMBSTONED_IDS });

    const t4 = t1 + 4 * MIN;
    // a-0 (oldest) was evicted: it starts over and is due at once.
    expect(policy.observe([a[0]], at(t4))).toHaveLength(1);
    // a-599 and b-0 were kept: their delivered oldest id still covers them.
    expect(policy.observe([a[599], b[0]], at(t4 + 15 * SEC))).toEqual([]);

    // Live entries are never evicted, even past the cap.
    const live = batch('c', 600); // 6000 live ids, more than the tombstone cap
    policy.observe(live, at(t4 + 30 * SEC));
    expect(policy.size().ids).toBe(6000 + MAX_TOMBSTONED_IDS);
  });

  it('first sighting is per (turn, approval id): the same id in another turn starts its own clock', () => {
    const policy = warm();
    const future = T0 + 10 * MIN; // not believed: the first sighting counts
    expect(policy.observe([turn({ turnId: 'turn-a', ids: ['ap-x'], since: future })], at(T0))).toEqual([]);
    expect(policy.observe([turn({ turnId: 'turn-b', ids: ['ap-x'], since: future })], at(T0 + 50 * SEC))).toEqual([]);
    expect(policy.observe([turn({ turnId: 'turn-b', ids: ['ap-x'], since: future })], at(T0 + 60 * SEC))).toEqual([]);
    expect(policy.observe([turn({ turnId: 'turn-b', ids: ['ap-x'], since: future })], at(T0 + 110 * SEC))).toHaveLength(1);
  });

  it('the same approval id in two turns: one notification per poll, and none again once delivered', () => {
    const policy = warm();
    const both = [turn({ turnId: 'turn-a', ids: ['ap-x'] }), turn({ turnId: 'turn-b', ids: ['ap-x'] })];
    expect(step(policy, both, T0 + MIN, true).map((d) => d.turnId)).toEqual(['turn-a']);
    for (let t = 2; t < 20; t += 1) expect(policy.observe(both, at(T0 + t * MIN))).toEqual([]);
  });

  it('total cap per poll (3): the longest-waiting go first, the rest wait and are not lost', () => {
    const policy = warm();
    // turn-0 opened last, turn-5 first.
    const turns = [0, 1, 2, 3, 4, 5].map((i) => turn({ turnId: `turn-${i}`, ids: [`ap-${i}`], since: T0 - i * MIN }));
    expect(step(policy, turns, T0 + 2 * MIN, true).map((d) => d.approvalId)).toEqual(['ap-5', 'ap-4', 'ap-3']);
    expect(step(policy, turns, T0 + 2 * MIN + 15 * SEC, true).map((d) => d.approvalId)).toEqual(['ap-2', 'ap-1', 'ap-0']);
    expect(policy.observe(turns, at(T0 + 3 * MIN))).toEqual([]);
  });

  it('total cap per sliding hour (20 delivered), across turns; it frees up as deliveries age out', () => {
    const policy = warm();
    const turns = many(40);
    const start = T0 + 2 * MIN;
    let sent = 0;
    for (let now = start; now < start + 60 * MIN; now += 15 * SEC) sent += step(policy, turns, now, true).length;
    expect(sent).toBe(20);
    // The first poll's three deliveries are now an hour old.
    expect(policy.observe(turns, at(start + 60 * MIN))).toHaveLength(3);
  });

  describe('failures are kept apart from the delivered quota', () => {
    it('a failed approval is retried 1 min, then 5 min later, then given up', () => {
      const policy = warm();
      const tries: number[] = [];
      for (let now = T0 + MIN; now <= T0 + 30 * MIN; now += 15 * SEC) {
        if (step(policy, [turn()], now, false).length > 0) tries.push((now - T0) / SEC);
      }
      expect(tries).toEqual([60, 120, 420]);
    });

    it('three failures of one approval do not block the next approval of the same turn', () => {
      const policy = warm();
      const both = turn({ count: 2, ids: ['ap-1', 'ap-2'] });
      expect(step(policy, [both], T0 + MIN, false).map((d) => d.approvalId)).toEqual(['ap-1']);
      expect(step(policy, [both], T0 + 2 * MIN, false).map((d) => d.approvalId)).toEqual(['ap-1']);
      expect(step(policy, [both], T0 + 7 * MIN, false).map((d) => d.approvalId)).toEqual(['ap-1']);
      // ap-1 is given up; ap-2 (first seen at T0 + 1 min) is next, with no per-turn gap: nothing was delivered.
      expect(step(policy, [both], T0 + 7 * MIN + 15 * SEC, true).map((d) => d.approvalId)).toEqual(['ap-2']);
      expect(policy.observe([both], at(T0 + 20 * MIN))).toEqual([]);
    });

    it('a broken sender: ten failures at the normal pace, then one probe a minute', () => {
      const policy = warm();
      const turns = many(40);
      const perPoll: number[] = [];
      for (let now = T0 + 2 * MIN; now < T0 + 12 * MIN; now += 15 * SEC) perPoll.push(step(policy, turns, now, false).length);
      expect(perPoll.slice(0, 5)).toEqual([3, 3, 3, 1, 0]);
      // 10 + one probe per minute from 3:45 to 11:45.
      expect(perPoll.reduce((a, b) => a + b, 0)).toBe(10 + 9);
      expect(policy.size()).toMatchObject({ window: 0, failures: 19 });
    });

    it('20+ failures do not consume the delivered quota: a fixed sender delivers at the next probe, then full pace up to 20', () => {
      const policy = warm();
      const turns = many(40);
      let failures = 0;
      let now = T0 + 2 * MIN;
      for (; now < T0 + 30 * MIN; now += 15 * SEC) failures += step(policy, turns, now, false).length;
      expect(failures).toBeGreaterThan(20);
      const lastProbe = T0 + 29 * MIN + 45 * SEC;
      // The sender is fixed from here on. The first poll the throttle allows (one minute after the last failure) delivers.
      expect(step(policy, turns, lastProbe + 15 * SEC, true)).toEqual([]);
      expect(step(policy, turns, lastProbe + MIN, true)).toHaveLength(1);
      // The delivery cleared the failure counter: full pace again.
      expect(step(policy, turns, lastProbe + MIN + 15 * SEC, true)).toHaveLength(3);
      let delivered = 4;
      for (now = lastProbe + MIN + 30 * SEC; now < lastProbe + 30 * MIN; now += 15 * SEC) delivered += step(policy, turns, now, true).length;
      expect(delivered).toBe(20);
    });
  });

  describe('monotonic clock', () => {
    it('wall clock jumping forward then back neither frees nor resets the hourly window', () => {
      const policy = make();
      policy.observe([], at(T0, 0));
      const turns = many(40);
      let delivered = 0;
      let mono = 2 * MIN;
      for (; delivered < 20; mono += 15 * SEC) delivered += step(policy, turns, T0 + mono, true, mono).length;
      expect(delivered).toBe(20);
      // Wall clock jumps 2 h ahead: the window (monotonic) still holds.
      for (let i = 0; i < 20; i += 1, mono += 15 * SEC) expect(step(policy, turns, T0 + mono + 2 * 60 * MIN, true, mono)).toEqual([]);
      // And back: still held until the first delivery is an hour old on the monotonic clock.
      for (; mono < 2 * MIN + 60 * MIN; mono += 15 * SEC) expect(step(policy, turns, T0 + mono, true, mono)).toEqual([]);
      expect(step(policy, turns, T0 + mono, true, mono)).toHaveLength(3);
    });

    it('the per-turn gap follows the monotonic clock whatever the wall clock does', () => {
      const policy = make();
      policy.observe([], at(T0, 0));
      // Delivered at mono 1 min (the wall clock says T0 + 60 min).
      expect(step(policy, [turn()], T0 + 60 * MIN, true, MIN)).toHaveLength(1);
      const next = turn({ ids: ['ap-2'], since: T0 + 30 * SEC });
      expect(policy.observe([next], at(T0 + 5 * 60 * MIN, 3 * MIN))).toEqual([]); // wall far ahead
      expect(policy.observe([next], at(T0 + 2 * MIN, 5 * MIN))).toEqual([]); // wall back
      expect(policy.observe([next], at(T0 + 2 * MIN, 6 * MIN))).toHaveLength(1);
    });

    it('the time since the first sighting is monotonic: a wall jump does not make it due', () => {
      const policy = make();
      policy.observe([], at(T0, 0));
      const future = turn({ since: T0 + 100 * 24 * 60 * MIN }); // never believable here
      expect(policy.observe([future], at(T0, 0))).toEqual([]);
      expect(policy.observe([future], at(T0 + 10 * MIN, 30 * SEC))).toEqual([]);
      expect(policy.observe([future], at(T0 - 10 * MIN, 59 * SEC))).toEqual([]);
      expect(policy.observe([future], at(T0, 60 * SEC))).toHaveLength(1);
    });
  });

  it('`since` slightly ahead (within tolerance) counts as zero elapsed, not negative', () => {
    const policy = make({ unwatchedMs: 0 });
    policy.observe([], at(T0));
    // 4 s ahead: elapsed is 0, which meets a 0 ms threshold; a negative value would not.
    expect(policy.observe([turn({ since: T0 + 4 * SEC })], at(T0))).toHaveLength(1);
  });

  describe('restart (cold poll)', () => {
    it('a delivered cold notification covers everything else already due', () => {
      const policy = make();
      const now = T0 + 30 * MIN;
      const turns = [
        turn({ turnId: 'turn-a', ids: ['ap-a'], since: T0 + 10 * MIN }),
        turn({ turnId: 'turn-b', ids: ['ap-b'], since: T0 }),
        turn({ turnId: 'turn-c', ids: ['ap-c'], since: now - 10 * SEC }),
      ];
      expect(step(policy, turns, now, true).map((d) => d.approvalId)).toEqual(['ap-b']);
      // ap-a was covered by it; ap-c was not yet due and still gets its own.
      expect(policy.observe(turns, at(now + 30 * SEC))).toEqual([]);
      expect(policy.observe(turns, at(now + 50 * SEC)).map((d) => d.approvalId)).toEqual(['ap-c']);
    });

    it('coldStart re-arms the restart rule', () => {
      const policy = warm();
      policy.coldStart();
      const turns = [
        turn({ turnId: 'turn-a', ids: ['ap-a'], since: T0 }),
        turn({ turnId: 'turn-b', ids: ['ap-b'], since: T0 }),
      ];
      expect(policy.observe(turns, at(T0 + 10 * MIN))).toHaveLength(1);
    });

    it('no room on the cold poll: nothing is marked, and the collapse happens once there is room', () => {
      const policy = warm(make({ windowMaxNotifications: 1 }));
      step(policy, [turn({ turnId: 'turn-x', ids: ['ap-x'] })], T0 + MIN, true);
      policy.coldStart();
      const turns = [
        turn({ turnId: 'turn-a', ids: ['ap-a'], since: T0 }),
        turn({ turnId: 'turn-b', ids: ['ap-b'], since: T0 + MIN }),
      ];
      // The hourly window is full: nothing goes out, and nothing is swallowed.
      expect(step(policy, turns, T0 + 2 * MIN, true)).toEqual([]);
      expect(step(policy, turns, T0 + 30 * MIN, true)).toEqual([]);
      // Window free again: one notification for both (still a cold poll).
      expect(step(policy, turns, T0 + 61 * MIN, true).map((d) => d.approvalId)).toEqual(['ap-a']);
      // An hour after that delivery there is room again, and ap-b stays covered.
      expect(policy.observe(turns, at(T0 + 122 * MIN))).toEqual([]);
      expect(policy.size().window).toBe(0);
    });

    it('a failed cold attempt marks nothing; the next poll collapses again', () => {
      const policy = make();
      const now = T0 + 30 * MIN;
      const turns = [
        turn({ turnId: 'turn-a', ids: ['ap-a'], since: T0 }),
        turn({ turnId: 'turn-b', ids: ['ap-b'], since: T0 + MIN }),
        turn({ turnId: 'turn-c', ids: ['ap-c'], since: T0 + 2 * MIN }),
      ];
      expect(step(policy, turns, now, false).map((d) => d.approvalId)).toEqual(['ap-a']);
      // Still cold: ap-a waits for its retry, so the collapse is ap-b (one only).
      expect(step(policy, turns, now + 15 * SEC, true).map((d) => d.approvalId)).toEqual(['ap-b']);
      // Delivered: ap-c is covered; only ap-a's own retry may follow.
      const later: string[] = [];
      for (let t = now + 30 * SEC; t < now + 20 * MIN; t += 15 * SEC) later.push(...step(policy, turns, t, true).map((d) => d.approvalId));
      expect(later).not.toContain('ap-c');
      expect(later).not.toContain('ap-b');
    });
  });

  describe('a due approval that was not really attempted', () => {
    it('counts nothing: no try, no failure window, no delivery; it is due again next poll', () => {
      const policy = warm();
      const late = T0 + 2 * MIN;
      for (let i = 0; i < 5; i += 1) {
        const due = policy.observe([turn()], at(late + i * 15 * SEC));
        expect(due.map((d) => d.approvalId)).toEqual(['ap-1']);
        policy.recordNotAttempted(due[0]);
      }
      expect(policy.size()).toMatchObject({ window: 0, failures: 0 });
      // Retries are still all there: three real failures before giving up.
      const tries: string[] = [];
      for (const offset of [0, MIN, 6 * MIN, 30 * MIN]) {
        tries.push(...step(policy, [turn()], late + 2 * MIN + offset, false).map((d) => d.approvalId));
      }
      expect(tries).toEqual(['ap-1', 'ap-1', 'ap-1']);
    });

    it('cold collapse stays cold: nothing is marked covered and the next poll collapses again', () => {
      const policy = make();
      const now = T0 + 30 * MIN;
      const turns = [
        turn({ turnId: 'turn-a', ids: ['ap-a'], since: T0 }),
        turn({ turnId: 'turn-b', ids: ['ap-b'], since: T0 + MIN }),
      ];
      const first = policy.observe(turns, at(now));
      expect(first.map((d) => d.approvalId)).toEqual(['ap-a']);
      policy.recordNotAttempted(first[0]);
      // Still cold: one attempt again, the same longest-waiting one.
      expect(step(policy, turns, now + 15 * SEC, true).map((d) => d.approvalId)).toEqual(['ap-a']);
      // Delivered: warm now, ap-b counted as covered.
      expect(step(policy, turns, now + 30 * SEC, true)).toEqual([]);
    });
  });
});

describe('pushConfigFromEnv', () => {
  it('is off by default with the documented defaults', () => {
    expect(pushConfigFromEnv({})).toEqual({ ...PUSH_DEFAULTS, enabled: false });
    expect(PUSH_DEFAULTS).toMatchObject({ pollIntervalMs: 15 * SEC, unwatchedMs: 60 * SEC, watchedMs: 300 * SEC });
  });

  it('turns on with the flag and clamps thresholds', () => {
    expect(pushConfigFromEnv({ AMADEUS_PUSH_APPROVALS: '1' }).enabled).toBe(true);
    expect(pushConfigFromEnv({ AMADEUS_PUSH_APPROVALS: '0' }).enabled).toBe(false);
    const clamped = pushConfigFromEnv({
      AMADEUS_PUSH_UNWATCHED_SEC: '1',
      AMADEUS_PUSH_WATCHED_SEC: '999999',
      AMADEUS_PUSH_POLL_SEC: 'abc',
    });
    expect(clamped).toMatchObject({ unwatchedMs: 15 * SEC, watchedMs: 24 * 3600 * SEC, pollIntervalMs: 15 * SEC });
    // Watched never shorter than unwatched.
    expect(pushConfigFromEnv({ AMADEUS_PUSH_UNWATCHED_SEC: '600', AMADEUS_PUSH_WATCHED_SEC: '120' }).watchedMs).toBe(600 * SEC);
  });
});
