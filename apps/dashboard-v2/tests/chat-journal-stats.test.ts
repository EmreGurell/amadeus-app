import {
  decideHistorySource, readJournalStats, recordJournalStat, resetJournalStats, shadowReadHistory,
  subscribeJournalFlags, subscribeJournalStats, writeJournalFlag, journalReadEnabled, journalShadowReadEnabled,
  JOURNAL_READ_FLAG, JOURNAL_SHADOW_READ_FLAG,
} from "@/lib/chat-journal-read";
import type { GatewayMeta } from "@/lib/gateway-compat";
import { resetSessionSlotsForTests } from "@/lib/session-ref";
import type { WireItem } from "@/lib/transcript";

const SECRET = "SECRET-BODY-TEXT-NEVER-STORED";
const STATS_KEY = "amadeus.journalStats";

function wire(id: string, kind: string, text: string | null): WireItem {
  return { id, kind, text, tool: null, input: null, output: null, is_error: null, cost_usd: null, input_tokens: null, output_tokens: null };
}

beforeEach(() => { window.localStorage.clear(); resetSessionSlotsForTests(); });

describe("journal flags", () => {
  it("default to off, toggle through localStorage and notify subscribers", () => {
    expect(journalReadEnabled()).toBe(false);
    expect(journalShadowReadEnabled()).toBe(false);
    const listener = vi.fn();
    const unsubscribe = subscribeJournalFlags(listener);
    writeJournalFlag(JOURNAL_READ_FLAG, true);
    writeJournalFlag(JOURNAL_SHADOW_READ_FLAG, true);
    expect(window.localStorage.getItem(JOURNAL_READ_FLAG)).toBe("1");
    expect(journalReadEnabled()).toBe(true);
    expect(journalShadowReadEnabled()).toBe(true);
    writeJournalFlag(JOURNAL_READ_FLAG, false);
    expect(window.localStorage.getItem(JOURNAL_READ_FLAG)).toBeNull();
    expect(journalReadEnabled()).toBe(false);
    expect(listener).toHaveBeenCalledTimes(3);
    unsubscribe();
    writeJournalFlag(JOURNAL_READ_FLAG, true);
    expect(listener).toHaveBeenCalledTimes(3);
  });
});

describe("journal stats", () => {
  it("increments, notifies, returns a stable snapshot and resets", () => {
    const listener = vi.fn();
    const unsubscribe = subscribeJournalStats(listener);
    expect(readJournalStats()).toEqual({ read: {}, shadow: {} });
    recordJournalStat("read", "journal");
    recordJournalStat("read", "journal");
    recordJournalStat("read", "different");
    recordJournalStat("shadow", "equal");
    expect(readJournalStats()).toEqual({ read: { journal: 2, different: 1 }, shadow: { equal: 1 } });
    expect(readJournalStats()).toBe(readJournalStats());
    expect(listener).toHaveBeenCalledTimes(4);
    resetJournalStats();
    expect(readJournalStats()).toEqual({ read: {}, shadow: {} });
    expect(window.localStorage.getItem(STATS_KEY)).toBeNull();
    expect(listener).toHaveBeenCalledTimes(5);
    unsubscribe();
  });

  it("caps a count at 999999", () => {
    window.localStorage.setItem(STATS_KEY, JSON.stringify({ read: { journal: 999_999 }, shadow: {} }));
    recordJournalStat("read", "journal");
    expect(readJournalStats().read.journal).toBe(999_999);
  });

  it("survives corrupt JSON and drops unexpected shapes", () => {
    for (const raw of ["{not json", "null", "42", '{"read":[1],"shadow":"x"}']) {
      window.localStorage.setItem(STATS_KEY, raw);
      expect(readJournalStats()).toEqual({ read: {}, shadow: {} });
    }
    window.localStorage.setItem(STATS_KEY, "{broken");
    recordJournalStat("read", "empty");
    expect(readJournalStats()).toEqual({ read: { empty: 1 }, shadow: {} });
  });

  it("never throws when storage fails and refuses names that could carry content", () => {
    recordJournalStat("read", `Merhaba ${SECRET}`);
    expect(window.localStorage.getItem(STATS_KEY)).toBeNull();
    vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => { throw new Error("kota"); });
    expect(() => recordJournalStat("read", "journal")).not.toThrow();
    expect(() => writeJournalFlag(JOURNAL_READ_FLAG, true)).not.toThrow();
    vi.restoreAllMocks();
  });
});

describe("outcome counting", () => {
  const meta: GatewayMeta = { apiVersion: 1, minClientApi: 1, capabilities: ["chat.stream", "chat.journal"], gatewayVersion: "x" };
  const history = [wire("u1", "user", SECRET), wire("turn:t1:2", "text", SECRET)];
  const rows = (text: string) => [
    { epoch: 1, seq: 1, kind: "user_message", client_message_id: "u1", turn_id: "t1", data: { text: SECRET } },
    { epoch: 1, seq: 2, kind: "item", item_id: "turn:t1:2", revision: 1, turn_id: "t1", data: { type: "text", text } },
  ];
  const page = (list: object[]) => ({ ok: true, epoch: 1, rows: list, next: { epoch: 1, seq: 9 }, has_more: false });
  const base = { sessionId: 12, items: history, meta, isTurnActive: () => false, enabled: true, log: () => {} };

  it("counts each decideHistorySource outcome once and skips disabled", async () => {
    await decideHistorySource({ ...base, enabled: false, send: async () => page(rows(SECRET)) });
    expect(readJournalStats().read).toEqual({});
    await decideHistorySource({ ...base, send: async () => page(rows(SECRET)) });
    await decideHistorySource({ ...base, send: async () => page(rows("kısa")) });
    await decideHistorySource({ ...base, meta: null });
    await decideHistorySource({ ...base, send: async () => { throw new Error("ağ"); } });
    expect(readJournalStats().read).toEqual({ journal: 1, different: 1, no_capability: 1, failed: 1 });
  });

  it("counts shadow equal, different, unreadable and failed, but not early exits", async () => {
    const run = (overrides: object, answer: unknown) => shadowReadHistory({
      ...base, attempted: new Set<number>(), send: async () => { if (answer instanceof Error) throw answer; return answer; }, ...overrides,
    });
    expect(await run({ enabled: false }, page([]))).toBe("disabled");
    expect(await run({ meta: null }, page([]))).toBe("no_capability");
    expect(await run({ isTurnActive: () => true }, page([]))).toBe("turn_active");
    expect(readJournalStats().shadow).toEqual({});
    expect(await run({}, page(rows(SECRET)))).toBe("equal");
    expect(await run({}, page(rows("kısa")))).toBe("different");
    expect(await run({}, { ok: false })).toBe("unreadable");
    expect(await run({}, new Error("ağ"))).toBe("failed");
    expect(readJournalStats().shadow).toEqual({ equal: 1, different: 1, unreadable: 1, failed: 1 });
  });

  it("never stores conversation content", async () => {
    await decideHistorySource({ ...base, send: async () => page(rows(SECRET)) });
    await shadowReadHistory({ ...base, attempted: new Set<number>(), send: async () => page(rows(SECRET)) });
    const stored = window.localStorage.getItem(STATS_KEY) ?? "";
    expect(stored).not.toContain(SECRET);
    expect(stored).not.toContain("u1");
  });
});
