import {
  decideLegacyImport, importLegacyHistory, journalHeadOf, legacyImportBody, MAX_IMPORT_BODY_BYTES,
  type JournalHead,
} from "@/lib/chat-legacy-import";
import type { GatewayMeta } from "@/lib/gateway-compat";
import { resetSessionSlotsForTests, shellSession } from "@/lib/session-ref";
import type { WireItem } from "@/lib/transcript";

const SECRET = "SECRET-BODY-TEXT-NEVER-LOGGED";

function wire(id: string, kind: string, text: string | null = SECRET, extra: Partial<WireItem> = {}): WireItem {
  return { id, kind, text, tool: null, input: null, output: null, is_error: null, cost_usd: null, input_tokens: null, output_tokens: null, ...extra };
}

const history = [wire("u1", "user"), wire("turn:t1:2", "text"), wire("turn:t1:3", "done", null, { cost_usd: 0.1 }), wire("u2", "user"), wire("turn:t2:2", "text")];
const meta = (capabilities: string[]): GatewayMeta => ({ apiVersion: 1, minClientApi: 1, capabilities, gatewayVersion: "x" });
const withJournal = meta(["chat.stream", "chat.journal"]);
const epochRow = (reason: string) => ({ kind: "epoch", data: { reason } });
const userRow = (cmid: string) => ({ kind: "user_message", client_message_id: cmid });
const page = (...rows: object[]) => ({ ok: true, epoch: 1, rows, has_more: false });

describe("legacyImportBody", () => {
  it("sends the wire items as they are, with the source and its tip", () => {
    const body = legacyImportBody(history)!;
    expect(body.source).toBe("backend.chat_messages");
    expect(body.source_version).toBe(1);
    expect(body.source_tip).toEqual({ count: 5, last_id: "turn:t2:2" });
    expect(body.items).toEqual(history);
  });

  it("leaves out what the journal does not hold: approvals, waiting markers, items without an id", () => {
    const body = legacyImportBody([wire("u1", "user"), wire("a1", "approval"), wire("w1", "waiting_account"), { ...wire("x", "text"), id: undefined }, wire("t", "text")])!;
    expect(body.items.map((item) => item.id)).toEqual(["u1", "t"]);
  });

  it("is null when nothing importable is left", () => {
    expect(legacyImportBody([])).toBeNull();
    expect(legacyImportBody([wire("a1", "approval")])).toBeNull();
  });

  it("keeps only the tail when the history is over the body budget, and says how many it saw", () => {
    const big = "x".repeat(1 << 20);
    const items = Array.from({ length: 20 }, (_, i) => wire(`m${i}`, "text", big));
    const body = legacyImportBody(items)!;
    expect(JSON.stringify(body).length).toBeLessThanOrEqual(MAX_IMPORT_BODY_BYTES);
    expect(body.items.length).toBeLessThan(20);
    expect(body.items.at(-1)?.id).toBe("m19");
    expect(body.source_tip.count).toBe(20);
  });

  it("does not modify its input", () => {
    const copy = JSON.parse(JSON.stringify(history));
    legacyImportBody(history);
    expect(history).toEqual(copy);
  });
});

describe("journalHeadOf", () => {
  it("reads how the epoch began and the first user message", () => {
    expect(journalHeadOf(page(epochRow("session_created"), userRow("u1"), userRow("u2")))).toEqual({ reason: "session_created", firstUserId: "u1" });
    expect(journalHeadOf(page(epochRow("legacy_import")))).toEqual({ reason: "legacy_import", firstUserId: null });
  });
  it("treats an empty journal as a head with nothing in it", () => {
    expect(journalHeadOf(page())).toEqual({ reason: null, firstUserId: null });
  });
  it("is null for a reset, an error body or anything unreadable", () => {
    expect(journalHeadOf({ ok: false, reset: { reason: "epoch_mismatch" } })).toBeNull();
    expect(journalHeadOf(null)).toBeNull();
    expect(journalHeadOf("nope")).toBeNull();
    expect(journalHeadOf({ ok: true })).toBeNull();
  });
});

describe("decideLegacyImport", () => {
  const head = (reason: string | null, firstUserId: string | null): JournalHead => ({ reason, firstUserId });
  it("imports a chat the journal has never seen", () => {
    expect(decideLegacyImport(history, head(null, null))).toBe("import");
  });
  it("imports a chat the journal joined half way (its first user message is a later one)", () => {
    expect(decideLegacyImport(history, head("session_created", "u2"))).toBe("import");
  });
  it("skips a chat the journal already carries from its first message", () => {
    expect(decideLegacyImport(history, head("session_created", "u1"))).toBe("skip");
  });
  it("skips a chat that is already a legacy import", () => {
    expect(decideLegacyImport(history, head("legacy_import", null))).toBe("skip");
  });
  it("skips a chat with nothing to import", () => {
    expect(decideLegacyImport([], head(null, null))).toBe("skip");
  });

  // Fork: the child's backend history starts with the parent's copied items, but its journal
  // only ever sees the turns sent from the child.
  it("imports a branched chat whose journal holds only the new turn (the parent's prefix is missing)", () => {
    const branched = [...history, wire("u3", "user"), wire("turn:t3:2", "text")];
    expect(decideLegacyImport(branched, head("session_created", "u3"))).toBe("import");
  });
  it("imports a branched chat nobody has written to yet", () => {
    expect(decideLegacyImport(history, head(null, null))).toBe("import");
  });
  it("skips an edit-and-resend fork of the first message: the journal already starts at the edited prompt", () => {
    const edited = [wire("u-new", "user"), wire("turn:t9:2", "text")];
    expect(decideLegacyImport(edited, head("session_created", "u-new"))).toBe("skip");
  });
});

describe("importLegacyHistory", () => {
  beforeEach(() => resetSessionSlotsForTests());
  function setup(over: Partial<Parameters<typeof importLegacyHistory>[0]> = {}, answers: Record<string, unknown> = {}) {
    const calls: { method: string; path: string; body?: unknown }[] = [];
    const logs: string[] = [];
    const send = vi.fn(async (method: string, path: string, body?: unknown) => {
      calls.push({ method, path, body });
      const answer = answers[`${method} ${path.split("?")[0]}`];
      if (answer instanceof Error) throw answer;
      return answer;
    });
    const attempted = new Set<number>();
    const args = { sessionId: 12, items: history, meta: withJournal, isTurnActive: () => false, send, log: (m: string) => logs.push(m), attempted, ...over };
    return { args, calls, logs, send, attempted };
  }
  const itemsPath = "GET /v1/chat/conversations/chat-12/items";
  const importPath = "POST /v1/chat/conversations/chat-12/import";

  it("does nothing at all without the chat.journal capability", async () => {
    for (const m of [null, meta(["chat.stream"]), meta([])]) {
      const { args, calls } = setup({ meta: m });
      expect(await importLegacyHistory(args)).toBe("no_capability");
      expect(calls).toEqual([]);
      expect(args.attempted.size).toBe(0);
    }
  });

  it("does nothing for a chat on a saved server: the meta it holds is this Mac's", async () => {
    const remote = shellSession("srv1", { id: 12 } as never).id;
    const { args, calls } = setup({ sessionId: remote });
    expect(await importLegacyHistory(args)).toBe("remote");
    expect(calls).toEqual([]);
  });

  it("checks the journal, then imports the history", async () => {
    const { args, calls } = setup({}, { [itemsPath]: page(epochRow("session_created")), [importPath]: { ok: true, imported: true } });
    expect(await importLegacyHistory(args)).toBe("imported");
    expect(calls.map((c) => `${c.method} ${c.path.split("?")[0]}`)).toEqual([itemsPath, importPath]);
    expect((calls[1].body as { items: unknown[] }).items).toHaveLength(5);
  });

  it("sends nothing when the journal already carries the chat", async () => {
    const { args, calls } = setup({}, { [itemsPath]: page(epochRow("session_created"), userRow("u1")) });
    expect(await importLegacyHistory(args)).toBe("covered");
    expect(calls).toHaveLength(1);
  });

  it("tries a chat at most once per app session", async () => {
    const { args, calls } = setup({}, { [itemsPath]: page(epochRow("session_created")), [importPath]: { ok: true } });
    expect(await importLegacyHistory(args)).toBe("imported");
    expect(await importLegacyHistory(args)).toBe("already_attempted");
    expect(calls).toHaveLength(2);
  });

  it("does not start while a turn is running, and does not use up the one attempt", async () => {
    let active = true;
    const { args, calls } = setup({ isTurnActive: () => active }, { [itemsPath]: page(epochRow("session_created")), [importPath]: { ok: true } });
    expect(await importLegacyHistory(args)).toBe("turn_active");
    expect(calls).toEqual([]);
    active = false;
    expect(await importLegacyHistory(args)).toBe("imported");
  });

  it("does not send if a turn started while the journal was being checked", async () => {
    let active = false;
    const { args, calls } = setup({ isTurnActive: () => active }, { [itemsPath]: page(epochRow("session_created")), [importPath]: { ok: true } });
    args.send.mockImplementationOnce(async (method, path) => { calls.push({ method, path }); active = true; return page(epochRow("session_created")); });
    expect(await importLegacyHistory(args)).toBe("turn_active");
    expect(calls.map((c) => c.method)).toEqual(["GET"]);
    expect(args.attempted.has(12)).toBe(false);
  });

  it("a 409 from the gateway frees the attempt for a later open", async () => {
    const { args } = setup({}, { [itemsPath]: page(), [importPath]: Object.assign(new Error("{}"), { status: 409 }) });
    expect(await importLegacyHistory(args)).toBe("turn_active");
    expect(args.attempted.has(12)).toBe(false);
  });

  it("swallows every failure and logs only a class, never content", async () => {
    for (const failing of [itemsPath, importPath]) {
      const { args, logs } = setup({}, { [itemsPath]: page(), [importPath]: { ok: true }, [failing]: Object.assign(new Error(`boom ${SECRET}`), { status: 503 }) });
      await expect(importLegacyHistory(args)).resolves.toBe("failed");
      expect(logs).toHaveLength(1);
      expect(logs[0]).not.toContain(SECRET);
      expect(logs[0]).not.toContain("chat-12");
      expect(args.attempted.has(12)).toBe(true);
    }
  });

  it("treats a network-level failure the same way", async () => {
    const { args, logs } = setup({}, { [itemsPath]: new TypeError("fetch failed") });
    expect(await importLegacyHistory(args)).toBe("failed");
    expect(logs[0]).not.toContain("fetch failed");
  });

  it("does nothing when the journal answers something unreadable", async () => {
    const { args, calls } = setup({}, { [itemsPath]: { ok: false, reset: { reason: "epoch_mismatch" } } });
    expect(await importLegacyHistory(args)).toBe("skipped");
    expect(calls).toHaveLength(1);
  });
});
