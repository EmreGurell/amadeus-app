import type { ListedTurn } from './gateway-turns';
import { NoticePushPolicy } from './notice-push-policy';
import { PUSH_DEFAULTS, type PushConfig } from './push-config';

const SEC = 1000;
const MIN = 60 * SEC;
const WALL0 = Date.parse('2026-12-13T10:00:00.000Z');

const config: PushConfig = { ...PUSH_DEFAULTS, noticesEnabled: true };

function turn(over: Partial<ListedTurn> = {}): ListedTurn {
  return {
    turnId: 'turn-1',
    running: true,
    conversationId: '1',
    watchers: 0,
    count: 0,
    ids: [],
    lastNotice: { id: 'n-1', at: WALL0 },
    ...over,
  };
}

describe('NoticePushPolicy', () => {
  let policy: NoticePushPolicy;
  let wall: number;
  let mono: number;
  const at = (offsetMs: number) => ({ wall: WALL0 + offsetMs, mono: 10_000 + offsetMs });
  const observe = (turns: ListedTurn[], offsetMs: number) => {
    const now = at(offsetMs);
    wall = now.wall;
    mono = now.mono;
    return policy.observe(turns, now);
  };
  // A first poll with nothing due so the policy is warm.
  const warm = () => observe([], -1 * MIN);

  beforeEach(() => {
    policy = new NoticePushPolicy(config);
    warm();
  });

  it('waits for the delay: nothing at 19 s, one at 20 s', () => {
    expect(observe([turn()], 19 * SEC)).toEqual([]);
    const due = observe([turn()], 20 * SEC);
    expect(due).toEqual([{ turnId: 'turn-1', noticeId: 'n-1', conversationId: '1' }]);
  });

  it('a turn with no notice, or a nobody-knows watcher count, is never due', () => {
    expect(observe([turn({ lastNotice: undefined })], 5 * MIN)).toEqual([]);
    expect(observe([turn({ watchers: undefined })], 5 * MIN)).toEqual([]);
  });

  it('every poll from the notice to the decision must have seen zero watchers: one unknown count disqualifies it', () => {
    expect(observe([turn()], 5 * SEC)).toEqual([]);
    expect(observe([turn({ watchers: undefined })], 10 * SEC)).toEqual([]);
    // Later polls see 0 again, but the poll in between is a hole.
    expect(observe([turn()], 30 * SEC)).toEqual([]);
    expect(observe([turn()], 5 * MIN)).toEqual([]);
    // The next notice starts clean.
    expect(observe([turn({ lastNotice: { id: 'n-2', at: WALL0 + 5 * MIN } })], 6 * MIN)).toHaveLength(1);
  });

  it('a failed poll in between is a hole too', () => {
    expect(observe([turn()], 5 * SEC)).toEqual([]);
    policy.pollFailed();
    expect(observe([turn()], 30 * SEC)).toEqual([]);
  });

  it('a poll that saw zero throughout is enough: no extra wait beyond the delay', () => {
    for (const offset of [3, 6, 9, 12, 15, 18]) expect(observe([turn()], offset * SEC)).toEqual([]);
    expect(observe([turn()], 21 * SEC)).toHaveLength(1);
  });

  it('someone watching: nothing, and a notice that was watched stays quiet after they leave', () => {
    expect(observe([turn({ watchers: 1 })], 5 * SEC)).toEqual([]);
    expect(observe([turn({ watchers: 0 })], 2 * MIN)).toEqual([]);
    // A new notice is judged anew.
    expect(observe([turn({ lastNotice: { id: 'n-2', at: WALL0 + 2 * MIN } })], 3 * MIN)).toHaveLength(1);
  });

  it('one notification per notice, even across polls and after delivery', () => {
    const [due] = observe([turn()], 30 * SEC);
    policy.recordAttempt(due, mono, true);
    expect(observe([turn()], 40 * SEC)).toEqual([]);
    expect(observe([turn()], 10 * MIN)).toEqual([]);
  });

  it('a failed send does not use quota and is retried after the delay, up to 3 attempts', () => {
    let offset = 30 * SEC;
    for (let attempt = 1; attempt <= 3; attempt += 1) {
      const due = observe([turn()], offset);
      expect(due).toHaveLength(1);
      policy.recordAttempt(due[0], mono, false);
      // Still inside the retry wait.
      expect(observe([turn()], offset + 10 * SEC)).toEqual([]);
      offset += attempt === 1 ? 1 * MIN + 20 * SEC : 5 * MIN + 20 * SEC;
    }
    expect(observe([turn()], offset + 30 * MIN)).toEqual([]);
    // No delivery was counted: a different notice still fits.
    expect(observe([turn({ turnId: 'turn-2', lastNotice: { id: 'n-9', at: WALL0 + 30 * MIN } })], offset + 31 * MIN)).toHaveLength(1);
  });

  it('at most 3 delivered per turn', () => {
    for (let i = 1; i <= 4; i += 1) {
      const offset = i * 10 * MIN;
      const due = observe([turn({ lastNotice: { id: `n-${i}`, at: WALL0 + offset - 1 * MIN } })], offset);
      if (i <= 3) {
        expect(due).toHaveLength(1);
        policy.recordAttempt(due[0], mono, true);
      } else {
        expect(due).toEqual([]);
      }
    }
  });

  it('at most 3 attempts per poll, 20 delivered per hour, independent of anything approvals do', () => {
    const turns = Array.from({ length: 30 }, (_, i) =>
      turn({ turnId: `t-${i}`, lastNotice: { id: `n-${i}`, at: WALL0 } }),
    );
    let delivered = 0;
    let offset = 1 * MIN;
    while (offset < 50 * MIN) {
      const due = observe(turns, offset);
      expect(due.length).toBeLessThanOrEqual(3);
      for (const d of due) {
        policy.recordAttempt(d, mono, true);
        delivered += 1;
      }
      offset += 15 * SEC;
    }
    expect(delivered).toBe(20);
    // The window frees up after an hour (the notices are then too old, so use fresh ones).
    const fresh = turn({ turnId: 'late', lastNotice: { id: 'n-late', at: WALL0 + 70 * MIN } });
    expect(observe([fresh], 71 * MIN)).toHaveLength(1);
  });

  it('a notice older than the max age is not news', () => {
    expect(observe([turn()], 61 * MIN)).toEqual([]);
  });

  it('a missing or future time falls back to the first sighting', () => {
    const future = turn({ lastNotice: { id: 'n-f', at: WALL0 + 10 * MIN } });
    expect(observe([future], 1 * SEC)).toEqual([]);
    expect(observe([future], 25 * SEC)).toHaveLength(1);
    const none = turn({ turnId: 'u', lastNotice: { id: 'n-u', at: undefined } });
    expect(observe([none], 100 * SEC)).toEqual([]);
    expect(observe([none], 130 * SEC)).toHaveLength(1);
  });

  it('after a restart (cold) everything due collapses into one attempt; covered ones are not repeated once it is delivered', () => {
    const cold = new NoticePushPolicy(config);
    const turns = [
      turn({ turnId: 'a', lastNotice: { id: 'na', at: WALL0 } }),
      turn({ turnId: 'b', lastNotice: { id: 'nb', at: WALL0 } }),
      turn({ turnId: 'c', lastNotice: { id: 'nc', at: WALL0 } }),
    ];
    const now = { wall: WALL0 + 1 * MIN, mono: 5_000 };
    const first = cold.observe(turns, now);
    expect(first).toHaveLength(1);
    cold.recordAttempt(first[0], now.mono, true);
    expect(cold.observe(turns, { wall: now.wall + 15 * SEC, mono: now.mono + 15 * SEC })).toEqual([]);
  });

  it('a cold attempt that failed keeps the policy cold (still one attempt next time)', () => {
    const cold = new NoticePushPolicy(config);
    const turns = [
      turn({ turnId: 'a', lastNotice: { id: 'na', at: WALL0 } }),
      turn({ turnId: 'b', lastNotice: { id: 'nb', at: WALL0 } }),
    ];
    const now = { wall: WALL0 + 1 * MIN, mono: 5_000 };
    const first = cold.observe(turns, now);
    cold.recordAttempt(first[0], now.mono, false);
    const later = { wall: now.wall + 2 * MIN, mono: now.mono + 2 * MIN };
    expect(cold.observe(turns, later)).toHaveLength(1);
  });

  it('forgets notices of turns that left the list, without forgetting them too early', () => {
    const [due] = observe([turn()], 30 * SEC);
    policy.recordAttempt(due, mono, true);
    // Gone for 10 minutes and back: still remembered, not repeated.
    expect(observe([], 5 * MIN)).toEqual([]);
    expect(observe([turn()], 10 * MIN)).toEqual([]);
    // Gone long enough to be forgotten: its (old) notice is then too old to resend anyway.
    expect(observe([], 3 * 60 * MIN)).toEqual([]);
    expect(policy.size().notices).toBe(0);
  });

  describe('delivered events (outside the poll)', () => {
    it('shares the notice window and the per-key cap, never the approval counters', () => {
      for (let i = 0; i < 3; i += 1) {
        expect(policy.admitExternal('chat:1', mono)).toBe(true);
        policy.recordExternal('chat:1', mono, true);
      }
      expect(policy.admitExternal('chat:1', mono)).toBe(false);
      expect(policy.admitExternal('chat:2', mono)).toBe(true);
    });

    it('a failed one does not use quota', () => {
      for (let i = 0; i < 10; i += 1) {
        expect(policy.admitExternal('chat:9', mono)).toBe(true);
        policy.recordExternal('chat:9', mono, false);
      }
    });

    it('20 per hour across poll and events together', () => {
      let sent = 0;
      for (let i = 0; i < 40; i += 1) {
        if (policy.admitExternal(`chat:${i}`, mono)) {
          policy.recordExternal(`chat:${i}`, mono, true);
          sent += 1;
        }
      }
      expect(sent).toBe(20);
    });
  });
});
