import { act } from "react";
import { createRoot } from "react-dom/client";
import type { ChatSession } from "@/lib/api";
import { CATCH_UP_MAX_INTENTS, CATCH_UP_NOT_FOUND_RETRY_MS, CATCH_UP_RETRY_MS, JOURNAL_PARTIAL_TEXT, MAX_JOURNAL_TURN_ROWS, catchUpDecision,
  catchUpServerResumes, catchUpTranscript, parseJournalTurn, resetResumeCatchUpForTests } from "@/lib/chat-resume-catchup";
import { JOURNAL_ERROR_TEXT, JOURNAL_GAP_TEXT, JOURNAL_INTERRUPTED_TEXT, JOURNAL_TRUNCATED_SUFFIX, decideHistorySource,
  projectJournalRows, shadowReadHistory, resetShadowReadAttemptsForTests } from "@/lib/chat-journal-read";
import { recoverChatTurns } from "@/lib/chat-turn-recovery";
import { resetServerResumeCapabilityForTests } from "@/lib/chat-resume-server";
import { LOCAL_ENV } from "@/lib/connection-client";
import { resetSessionSlotsForTests, shellSession } from "@/lib/session-ref";
import { checkpointTurn, persistedTurn } from "@/lib/chat-turn-checkpoint";
import { finishChatTurn, getManagedChatTurn } from "@/lib/chat-turn-manager";
import { markChatTurnRead } from "@/lib/chat-session-runtime";
import { emptyTranscript, fromWire, toWire, type WireItem } from "@/lib/transcript";
import { autoResumeKindOf } from "@/lib/usage-limit";
import { CONTINUE_PROMPT } from "@/lib/usage-limit-resume";
import { GeneratedImage } from "@/components/app/generated-image";

const mocks = vi.hoisted(() => ({ json: vi.fn(), stream: vi.fn(), invoke: vi.fn(), check: vi.fn() }));
vi.mock("@/lib/api", async () => ({
  ...await vi.importActual<typeof import("@/lib/api")>("@/lib/api"),
  apiJson: mocks.json, apiStream: mocks.stream,
  onBackendReady: vi.fn(async () => () => undefined), onGatewayReady: vi.fn(async () => () => undefined),
}));
vi.mock("@/lib/attachment-api", async () => ({
  ...await vi.importActual<typeof import("@/lib/attachment-api")>("@/lib/attachment-api"),
  checkAttachment: mocks.check,
}));
vi.mock("@tauri-apps/api/core", () => ({ invoke: mocks.invoke, Channel: class {} }));

const meta = (...capabilities: string[]) => ({ api_version: 1, min_client_api: 1, capabilities, gateway_version: "x" });
const IMAGE_ID = "0123456789abcdefghijklmnopqrstuv";

let n = 0;
let row: ChatSession;
let LIMIT: string;
let FIRED: string;
let items: WireItem[];
let listing: object[];
let page: Record<string, unknown> | null;
let capabilities: string[];
let resumes: object[];
let patchFails: number;
let conflictOnce: (() => void) | null;

const calls = (match: (method: string, path: string) => boolean) =>
  mocks.json.mock.calls.filter((call) => match(call[1] as string, call[2] as string));
const writes = () => calls((method) => method === "PATCH");
const journalReads = () => calls((_m, path) => path.includes("/turn?client_message_id="));

function limited(): WireItem[] {
  return toWire(checkpointTurn({ ...emptyTranscript, items: [
    { id: `prompt-${n}`, kind: "user", text: "uzun iş" },
    { id: `turn:${LIMIT}:1`, kind: "tool", tool: "Bash", text: "", output: "ok" },
    { id: `turn:${LIMIT}:2`, kind: "error", text: "limit", code: "usage_limit", errorClass: "rate_limited",
      retryAt: "2026-12-01T11:00:00Z", retrySource: "provider" },
  ] }, { id: LIMIT, seq: 2, settled: true }).items);
}

let seq = 0;
const r = (kind: string, over: Record<string, unknown> = {}) => ({ session_id: `chat-${700 + n}`, epoch: 1, seq: ++seq, ts: seq, kind,
  turn_id: kind === "gap" ? "" : FIRED, ...over });
const opener = () => r("user_message", { client_message_id: `resume:${LIMIT}`,
  data: { text: CONTINUE_PROMPT, input: { auto_resume: "continue" } } });
const item = (n2: number, data: Record<string, unknown>, revision = 1) => r("item", { item_id: `turn:${FIRED}:${n2}`, revision, data });
const terminal = (reason: string, over: Record<string, unknown> = {}) => r("terminal", { data: { reason, ...over } });
const answer = (rows: object[], over: Record<string, unknown> = {}) =>
  ({ ok: true, session_id: `chat-${700 + n}`, epoch: 1, turn_id: FIRED, rows, complete: true, truncated: false, ...over });

function intent(over: Record<string, unknown> = {}) {
  return { chat_id: "c", conversation_id: `chat-${row ? Number(row.id) : 0}`, limit_turn_id: LIMIT, status: "fired",
    fire_at: "2026-12-01T11:00:15Z", changed_at: "2026-12-01T11:00:16Z", revision: 4, fired_turn_id: FIRED,
    client_message_id: `resume:${LIMIT}`, ...over };
}

beforeEach(() => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  n += 1;
  seq = 0;
  LIMIT = `turn-ap-${String(n).padStart(16, "0")}`;
  FIRED = `turn-ap-${String(5000 + n).padStart(16, "0")}`;
  localStorage.clear();
  resetSessionSlotsForTests();
  resetServerResumeCapabilityForTests();
  resetResumeCatchUpForTests();
  mocks.json.mockReset(); mocks.stream.mockReset(); mocks.invoke.mockReset(); mocks.check.mockReset();
  mocks.invoke.mockResolvedValue("");
  row = shellSession("srv", { id: 700 + n, brand: "claude", agent_id: null, model: null, account_id: null, effort: null,
    fast: null, project_id: null, adhoc_workdir: null, cli_session_id: `cli-${n}`, title: "Sunucu sohbeti",
    created_at: "2026-12-01T00:00:00Z", parent_session_id: null });
  items = limited();
  listing = [];
  capabilities = ["chat.stream", "chat.journal", "chat.resume"];
  resumes = [intent({ conversation_id: `chat-${700 + n}` })];
  // The gateway answers each item once, with its last revision (chatjournal.ReadTurn).
  page = answer([opener(), item(1, { type: "text", status: "completed", text: "kaldığım yerden" }, 2),
    item(2, { type: "tool_call", status: "completed", tool: "Bash", call_id: "x", output: "bitti" }, 2),
    terminal("done", { cost_usd: 0.01, input_tokens: 10, output_tokens: 5 })]);
  patchFails = 0;
  conflictOnce = null;
  mocks.json.mockImplementation(async (service: string, method: string, path: string, body: any, ..._rest: unknown[]) => {
    if (service === "gateway") {
      if (path === "/v1/meta") return meta(...capabilities);
      if (path === "/v1/chat/resumes") return resumes;
      if (path === "/v1/chat/turns" || path === "/v1/chat/turns?active=1") return listing;
      if (path.startsWith(`/v1/chat/conversations/`)) {
        if (!page) { const { ApiError } = await vi.importActual<typeof import("@/lib/api")>("@/lib/api"); throw new ApiError(404, "{}"); }
        return structuredClone(page);
      }
      if (path.endsWith("/ack")) return;
    }
    // Only the chat under test holds anything; every other chat is empty.
    const mine = path.startsWith(`/chat/sessions/${row.id}/`);
    if (path.endsWith("/snapshot")) return mine ? { items: structuredClone(items), count: items.length, last_id: items.length || null }
      : { items: [], count: 0, last_id: null };
    if (method === "GET" && path.endsWith("/messages")) return mine ? structuredClone(items) : [];
    if (method === "PATCH") {
      if (patchFails > 0) { patchFails -= 1; throw new Error("backend down"); }
      if (conflictOnce) { const run = conflictOnce; conflictOnce = null; run(); }
      if (body.expected_count !== items.length) {
        const { ApiError } = await vi.importActual<typeof import("@/lib/api")>("@/lib/api");
        throw new ApiError(409, "{}");
      }
      items = [...items.slice(0, body.from_seq), ...structuredClone(body.items)];
      return { count: items.length, last_id: items.length || null };
    }
    throw new Error(`Unexpected ${service} ${method} ${path}`);
  });
});
afterEach(() => {
  const turn = getManagedChatTurn(`session:${row.id}`);
  if (turn && !turn.sending) { turn.persistError = null; finishChatTurn(turn); }
  markChatTurnRead(row.id);
});

const ids = () => items.map((entry) => entry.id);

describe("a fired resume the turn listing no longer has", () => {
  it("is written from the journal: [limit, 'Otomatik devam' under resume:<limit>, answer]; a second run reads nothing", async () => {
    await catchUpServerResumes([row]);
    expect(writes()).toHaveLength(1);
    expect(ids()).toEqual([`prompt-${n}`, `turn:${LIMIT}:1`, `turn:${LIMIT}:2`, `resume:${LIMIT}`,
      `turn:${FIRED}:1`, `turn:${FIRED}:2`, `turn:${FIRED}:done`]);
    const saved = fromWire(items);
    const resume = saved[3]!;
    expect(resume).toMatchObject({ kind: "user", text: CONTINUE_PROMPT });
    expect(autoResumeKindOf(resume)).toBe("continue");
    expect(saved[4]).toMatchObject({ kind: "text", text: "kaldığım yerden" });
    expect(saved[5]).toMatchObject({ kind: "tool", output: "bitti", completed: true });
    expect(saved[6]).toMatchObject({ kind: "done", costUsd: 0.01 });
    expect(persistedTurn(items, FIRED).settled).toBe(true);
    // The journal read went to the server, for that turn.
    const [read] = journalReads();
    expect(read![2]).toBe(`/v1/chat/conversations/chat-${700 + n}/turn?client_message_id=${encodeURIComponent(`resume:${LIMIT}`)}`);
    expect(read![6]).toBe("srv");

    // Again, in this run and after a restart (memory gone): the transcript says it is there; nothing is read.
    await catchUpServerResumes([row]);
    resetResumeCatchUpForTests();
    await catchUpServerResumes([row]);
    expect(writes()).toHaveLength(1);
    expect(journalReads()).toHaveLength(1);
  });

  it("a turn the listing still has is left to live recovery; both in a row write one copy", async () => {
    listing = [{ turn_id: FIRED, session_id: "gw", cli_session_id: "alias", brand: "claude", state: "completed", last_seq: 2,
      conversation_id: `chat-${700 + n}`, auto_resume: "continue", client_message_id: `resume:${LIMIT}` }];
    let end!: () => void;
    mocks.stream.mockImplementation((_s: string, _m: string, _p: string, _b: unknown, onLine: (line: string) => void) => {
      const done = new Promise<void>((resolve) => { end = () => {
        onLine(JSON.stringify({ type: "text", seq: 1, delta: "kaldığım yerden" }));
        onLine(JSON.stringify({ type: "done", seq: 2 }));
        resolve();
      }; });
      return { done, cancel: vi.fn() };
    });
    await catchUpServerResumes([row]);
    expect(journalReads()).toHaveLength(0);
    expect(writes()).toHaveLength(0);

    await recoverChatTurns([row]);
    await vi.waitFor(() => expect(mocks.stream).toHaveBeenCalled());
    const turn = getManagedChatTurn(`session:${row.id}`)!;
    end();
    await turn.completion;
    expect(writes()).toHaveLength(1);
    // Acked: the listing lets it go. The journal path finds it written and reads nothing.
    listing = [];
    await catchUpServerResumes([row]);
    expect(journalReads()).toHaveLength(0);
    expect(writes()).toHaveLength(1);
    expect(items.filter((entry) => entry.id === `resume:${LIMIT}`)).toHaveLength(1);
    expect(items.filter((entry) => entry.kind === "user")).toHaveLength(2);
  });

  it("an unreadable turn listing: nothing is read or written", async () => {
    const base = mocks.json.getMockImplementation()!;
    mocks.json.mockImplementation(async (service: string, method: string, path: string, ...rest: unknown[]) => {
      if (path === "/v1/chat/turns") throw new Error("down");
      return base(service, method, path, ...rest);
    });
    await catchUpServerResumes([row]);
    expect(journalReads()).toHaveLength(0);
    expect(writes()).toHaveLength(0);
  });
});

describe("the right chat only", () => {
  it("a conversation id naming another chat (no limit turn there) writes nothing", async () => {
    const other = shellSession("srv", { ...row, id: 600 + n, cli_session_id: "x" });
    resumes = [intent({ conversation_id: `chat-${600 + n}` })];
    await catchUpServerResumes([row, other]);
    expect(writes()).toHaveLength(0);
    expect(journalReads()).toHaveLength(0);
  });

  it("the chat without its limit turn writes nothing", async () => {
    items = [{ id: "u1", kind: "user", text: "başka", tool: null, input: null, output: null, is_error: null, cost_usd: null,
      input_tokens: null, output_tokens: null }];
    await catchUpServerResumes([row]);
    expect(writes()).toHaveLength(0);
    expect(journalReads()).toHaveLength(0);
  });

  it("a journal turn that is not the fired one writes nothing", async () => {
    page = { ...page!, turn_id: "turn-ap-ffffffffffffffff" };
    await catchUpServerResumes([row]);
    expect(writes()).toHaveLength(0);
  });

  it("intents that are not a plain fired resume are never read", async () => {
    resumes = [
      intent({ conversation_id: `chat-${700 + n}`, status: "armed" }),
      intent({ conversation_id: `chat-${700 + n}`, client_message_id: "resume:turn-ap-ffffffffffffffff" }),
      intent({ conversation_id: undefined }),
    ];
    await catchUpServerResumes([row]);
    expect(journalReads()).toHaveLength(0);
    // Two intents naming one turn: none is trusted.
    resumes = [intent({ conversation_id: `chat-${700 + n}` }), intent({ conversation_id: `chat-${700 + n}`, limit_turn_id: "turn-ap-eeeeeeeeeeeeeeee",
      client_message_id: "resume:turn-ap-eeeeeeeeeeeeeeee" })];
    await catchUpServerResumes([row]);
    expect(journalReads()).toHaveLength(0);
    expect(writes()).toHaveLength(0);
  });
});

describe("the turn's end", () => {
  it("still running in the journal: nothing is written; a later run writes it", async () => {
    vi.useFakeTimers({ toFake: ["Date"] });
    try {
      page = { ...page!, rows: (page!.rows as object[]).slice(0, 3), complete: false };
      await catchUpServerResumes([row]);
      expect(writes()).toHaveLength(0);
      // Too soon: not read again.
      await catchUpServerResumes([row]);
      expect(journalReads()).toHaveLength(1);
      vi.setSystemTime(Date.now() + CATCH_UP_RETRY_MS + 1);
      page = answer([opener(), item(1, { type: "text", text: "tamam" }), terminal("done")]);
      await catchUpServerResumes([row]);
      expect(writes()).toHaveLength(1);
      expect(ids().slice(3)).toEqual([`resume:${LIMIT}`, `turn:${FIRED}:1`, `turn:${FIRED}:done`]);
    } finally { vi.useRealTimers(); }
  });

  it.each([
    ["interrupted", () => [terminal("interrupted")], [["error", JOURNAL_INTERRUPTED_TEXT]]],
    ["stopped", () => [item(2, { type: "error", message: "context canceled" }), terminal("stopped")], [["stopped", undefined]]],
    ["error with its item", () => [item(2, { type: "error", message: "boom" }), terminal("error", { message: "boom" })], [["error", "boom"]]],
    ["error without an item", () => [terminal("error")], [["error", JOURNAL_ERROR_TEXT]]],
  ] as const)("%s", async (_name, tail, want) => {
    page = answer([opener(), item(1, { type: "text", text: "yarım" }), ...tail()]);
    await catchUpServerResumes([row]);
    const saved = fromWire(items).slice(5);
    expect(saved.map((entry) => [entry.kind, entry.kind === "stopped" ? undefined : entry.text])).toEqual(want);
    expect(persistedTurn(items, FIRED).settled).toBe(true);
  });

  it("a tool cut short by a restart ends as failed, not running", () => {
    const wire = projectJournalRows([item(1, { type: "tool_call", status: "canceled", tool: "Bash", call_id: "x", note: "interrupted" }),
      terminal("interrupted")], { turnId: FIRED });
    expect(fromWire(wire)[0]).toMatchObject({ kind: "tool", completed: true, isError: true });
  });
});

describe("what the journal could not keep", () => {
  it("a cut tool output, a gap, an image, an approval, a cut answer", async () => {
    page = answer([opener(),
      item(1, { type: "tool_call", status: "completed", tool: "Bash", call_id: "x", output: "çok uzun", truncated: true }),
      r("gap", { data: { count: 3 } }),
      item(2, { type: "approval", status: "decided", approval_id: "a1", decision: "allow" }),
      item(3, { type: "image_generation", attachment_id: IMAGE_ID, attachment_name: "gorsel.png", attachment_mime: "image/png" }),
      item(4, { type: "text", text: "son", truncated: true }),
      terminal("done")], { truncated: true });
    await catchUpServerResumes([row]);
    const saved = fromWire(items).slice(3);
    expect(saved.map((entry) => entry.kind)).toEqual(["user", "tool", "fast_warning", "image", "text", "fast_warning", "done"]);
    expect(saved[1]!.output).toBe(`çok uzun${JOURNAL_TRUNCATED_SUFFIX}`);
    expect(saved[2]!.text).toBe(JOURNAL_GAP_TEXT);
    expect(saved[3]!.attachments).toEqual([expect.objectContaining({ id: IMAGE_ID, name: "gorsel.png", mime: "image/png", kind: "image" })]);
    expect(saved[4]!.text).toBe(`son${JOURNAL_TRUNCATED_SUFFIX}`);
    expect(saved[5]!.text).toBe(JOURNAL_PARTIAL_TEXT);
  });

  it.each([[200, null], [404, "Dosya artık yok"]])("the image item draws the file, or the existing placeholder (%s)", async (status, text) => {
    page = answer([opener(), item(1, { type: "image_generation", attachment_id: IMAGE_ID, attachment_name: "gorsel.png",
      attachment_mime: "image/png" }), terminal("done")]);
    await catchUpServerResumes([row]);
    const image = fromWire(items).find((entry) => entry.kind === "image")!;
    mocks.check.mockResolvedValue({ status });
    const container = document.createElement("div");
    document.body.appendChild(container);
    const root = createRoot(container);
    act(() => root.render(<GeneratedImage item={image} />));
    const img = container.querySelector("img")!;
    expect(img).not.toBeNull();
    if (status === 404) {
      await act(async () => { img.dispatchEvent(new Event("error")); await Promise.resolve(); });
      await vi.waitFor(() => expect(container.textContent).toContain(text!));
    }
    act(() => root.unmount());
    container.remove();
  });
});

describe("saving", () => {
  it("a partly saved copy is completed from the journal, once", async () => {
    items = toWire(checkpointTurn({ ...emptyTranscript, items: [...fromWire(limited()),
      { id: `resume:${LIMIT}`, kind: "user", text: CONTINUE_PROMPT, input: { auto_resume: "continue" } },
      { id: `turn:${FIRED}:7`, kind: "text", text: "kaldığım " },
    ] }, { id: FIRED, seq: 7, settled: false }).items);
    await catchUpServerResumes([row]);
    expect(ids()).toEqual([`prompt-${n}`, `turn:${LIMIT}:1`, `turn:${LIMIT}:2`, `resume:${LIMIT}`,
      `turn:${FIRED}:1`, `turn:${FIRED}:2`, `turn:${FIRED}:done`]);
    expect(persistedTurn(items, FIRED).settled).toBe(true);
  });

  it("a partial copy whose checkpoint sat on an earlier message: that stale checkpoint goes, the turn reads settled", async () => {
    const base = fromWire(limited());
    base[0] = { ...base[0]!, input: { ...(base[0]!.input as object), _amadeusTurn: { id: FIRED, seq: 3, settled: false } } };
    items = toWire([...base, { id: `resume:${LIMIT}`, kind: "user", text: CONTINUE_PROMPT, input: { auto_resume: "continue" } }]);
    await catchUpServerResumes([row]);
    expect(persistedTurn(items, FIRED).settled).toBe(true);
    expect(items.filter((entry) => (entry.input as { _amadeusTurn?: { id: string } } | null)?._amadeusTurn?.id === FIRED)).toHaveLength(1);
    resetResumeCatchUpForTests();
    await catchUpServerResumes([row]);
    expect(journalReads()).toHaveLength(1);
  });

  it("a 409 (another window wrote the same turn meanwhile) reads again: one copy", async () => {
    conflictOnce = () => {
      const next = catchUpTranscript(items, { turnId: FIRED, rows: page!.rows as unknown[], complete: true, truncated: false },
        { limitTurnId: LIMIT, firedTurnId: FIRED, clientMessageId: `resume:${LIMIT}` })!;
      items = [...next, { id: "later", kind: "user", text: "sonra", tool: null, input: null, output: null, is_error: null,
        cost_usd: null, input_tokens: null, output_tokens: null }];
    };
    await catchUpServerResumes([row]);
    expect(items.filter((entry) => entry.id === `resume:${LIMIT}`)).toHaveLength(1);
    expect(items.filter((entry) => entry.id === `turn:${FIRED}:done`)).toHaveLength(1);
    expect(ids().at(-1)).toBe("later");
  });

  it("a failed save marks nothing done and can be tried again", async () => {
    vi.useFakeTimers({ toFake: ["Date"] });
    try {
      patchFails = 1;
      await catchUpServerResumes([row]);
      expect(items).toEqual(limited());
      expect(getManagedChatTurn(`session:${row.id}`)).toBeUndefined();
      vi.setSystemTime(Date.now() + CATCH_UP_RETRY_MS + 1);
      await catchUpServerResumes([row]);
      expect(items.filter((entry) => entry.id === `resume:${LIMIT}`)).toHaveLength(1);
      expect(persistedTurn(items, FIRED).settled).toBe(true);
    } finally { vi.useRealTimers(); }
  });

  it("a journal without the turn (404) is not asked again soon", async () => {
    page = null;
    await catchUpServerResumes([row]);
    await catchUpServerResumes([row]);
    expect(journalReads()).toHaveLength(1);
    expect(writes()).toHaveLength(0);
  });
});

describe("where it never runs", () => {
  it("this Mac's chats: nothing is asked", async () => {
    const local = { ...row, id: 50 + n };
    await catchUpServerResumes([local]);
    expect(mocks.json).not.toHaveBeenCalled();
    expect(LOCAL_ENV).toBe("local");
  });

  it("a server without the capability: only its meta is read", async () => {
    capabilities = ["chat.stream", "chat.journal"];
    await catchUpServerResumes([row]);
    expect(mocks.json.mock.calls.map((call) => call[2])).toEqual(["/v1/meta"]);
  });

  it("the shadow read and the history decision are unchanged: gap, cut text and an interrupted end stay out", async () => {
    const rows = [r("user_message", { client_message_id: "m1", data: { text: "selam" } }),
      item(1, { type: "text", text: "kesik", truncated: true }), r("gap", { data: { count: 1 } }), terminal("interrupted")];
    expect(projectJournalRows(rows).map((entry) => [entry.kind, entry.text])).toEqual([["user", "selam"], ["text", "kesik"]]);
    resetShadowReadAttemptsForTests();
    const local = { ...row, id: 40 + n };
    expect(await shadowReadHistory({ sessionId: local.id, items: [], meta: null, isTurnActive: () => false, enabled: true }))
      .toBe("no_capability");
    expect((await decideHistorySource({ sessionId: row.id, items: [], meta: meta("chat.journal") as never,
      isTurnActive: () => false, enabled: true, log: () => {} })).reason).toBe("remote");
  });
});

describe("the sidebar trigger", () => {
  it("looks at the newest few, sets no timer, and the list never waits", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "setInterval"] });
    try {
      const many = Array.from({ length: CATCH_UP_MAX_INTENTS + 3 }, (_, index) => {
        const limit = `turn-ap-${String(9000 + index).padStart(16, "0")}`;
        return intent({ conversation_id: `chat-${700 + n}`, limit_turn_id: limit, client_message_id: `resume:${limit}`,
          fired_turn_id: `turn-ap-${String(9500 + index).padStart(16, "0")}`, changed_at: `2026-12-01T11:${String(10 + index).padStart(2, "0")}:00Z` });
      });
      resumes = many;
      const run = catchUpServerResumes([row]);
      // The caller (the sidebar) has already returned; a second call shares the run.
      expect(catchUpServerResumes([row])).toBe(run);
      await run;
      // None of those limits is in this chat: each newest one is checked against the chat, none read from the journal.
      const messageReads = calls((method, path) => method === "GET" && path.endsWith("/messages"));
      expect(messageReads).toHaveLength(CATCH_UP_MAX_INTENTS);
      expect(journalReads()).toHaveLength(0);
      expect(vi.getTimerCount()).toBe(0);
    } finally { vi.useRealTimers(); }
  });
});

// (fix 1) A journal answer is checked before the transcript is touched; a partial copy is replaced only by a turn
// that carries at least what it has.
describe("a journal answer that does not hold up", () => {
  const partialCopy = () => toWire(checkpointTurn({ ...emptyTranscript, items: [
    ...fromWire(limited()),
    { id: `resume:${LIMIT}`, kind: "user", text: CONTINUE_PROMPT, input: { auto_resume: "continue" } },
    { id: `turn:${FIRED}:1`, kind: "text", text: "kaldığım " },
    { id: `turn:${FIRED}:7`, kind: "text", text: "yarım kalan" },
    { id: `turn:${FIRED}:8`, kind: "text", text: "yarım kalan 2" },
  ] }, { id: FIRED, seq: 8, settled: false }).items);

  const bad: [string, () => Record<string, unknown>][] = [
    ["another chat", () => ({ ...page!, session_id: "chat-1" })],
    ["another turn", () => ({ ...page!, turn_id: "turn-ap-ffffffffffffffff" })],
    ["truncated not a boolean", () => ({ ...page!, truncated: "no" })],
    ["complete not a boolean", () => ({ ...page!, complete: 1 })],
    ["no epoch", () => { const { epoch: _e, ...rest } = page!; return rest; }],
    // The gateway starts epoch and seq at 1 (internal/chatjournal/writer.go: `epoch: 1, next: 1`), so 0 is never real:
    // both lower bounds are > 0, not >= 0.
    ...([0, -1, 1.5, "1", Number.MAX_SAFE_INTEGER + 1] as unknown[]).map((value): [string, () => Record<string, unknown>] =>
      [`page epoch ${JSON.stringify(value)}`, () => ({ ...page!, epoch: value })]),
    ...([0, -1, 1.5, "1", undefined] as unknown[]).map((value): [string, () => Record<string, unknown>] =>
      [`page and rows both at epoch ${String(value)}`, () => ({ ...page!, epoch: value,
        rows: (page!.rows as object[]).map((row) => ({ ...row, epoch: value })) })]),
    ...([0, -1, 1.5, "1", undefined] as unknown[]).map((value): [string, () => Record<string, unknown>] =>
      [`a row epoch ${String(value)} under a valid page epoch`, () => ({ ...page!, rows: (page!.rows as object[]).map((row, index) =>
        index === 1 ? { ...row, epoch: value } : row) })]),
    ...([0, -1, 1.5, Number.MAX_SAFE_INTEGER + 1, Number.NaN] as unknown[]).map((value): [string, () => Record<string, unknown>] =>
      [`a row seq ${String(value)}`, () => ({ ...page!, rows: (page!.rows as object[]).map((row, index) =>
        index === 1 ? { ...row, seq: value } : row) })]),
    ["the opener at seq 0", () => ({ ...page!, rows: (page!.rows as object[]).map((row, index) => index === 0 ? { ...row, seq: 0 } : row) })],
    ["rows not a list", () => ({ ...page!, rows: {} })],
    ["more rows than the gateway's bound", () => {
      const rows = page!.rows as object[];
      const filler = Array.from({ length: MAX_JOURNAL_TURN_ROWS }, (_, index) => item(100 + index, { type: "text", text: "x" }));
      return { ...page!, rows: [rows[0], ...filler, terminal("done")] };
    }],
    ["no opener", () => ({ ...page!, rows: (page!.rows as object[]).slice(1) })],
    ["an opener with another message id", () => ({ ...page!, rows: [{ ...(page!.rows as object[])[0], client_message_id: "resume:turn-ap-ffffffffffffffff" },
      ...(page!.rows as object[]).slice(1)] })],
    ["complete without its terminal row", () => ({ ...page!, rows: (page!.rows as object[]).slice(0, -1) })],
    ["another turn's row inside", () => ({ ...page!, rows: [...(page!.rows as object[]).slice(0, 2),
      { ...(page!.rows as object[])[2], turn_id: "turn-ap-ffffffffffffffff" }, ...(page!.rows as object[]).slice(3)] })],
    ["rows of two epochs", () => ({ ...page!, rows: [...(page!.rows as object[]).slice(0, -1),
      { ...(page!.rows as object[]).at(-1), epoch: 2 }] })],
    ["rows out of order", () => ({ ...page!, rows: [(page!.rows as object[])[0], ...(page!.rows as object[]).slice(1).reverse()] })],
  ];
  for (const [name, make] of bad) {
    it(`${name}: the partial copy stays whole, nothing is written, not asked again soon`, async () => {
      const warn = vi.spyOn(console, "warn").mockImplementation(() => {});
      vi.useFakeTimers({ toFake: ["Date"] });
      try {
        items = partialCopy();
        const before = structuredClone(items);
        page = make();
        await catchUpServerResumes([row]);
        expect(writes()).toHaveLength(0);
        expect(items).toEqual(before);
        expect(warn).toHaveBeenCalled();
        // A short retry later the page is not asked for again (the wait is the long one).
        vi.setSystemTime(Date.now() + CATCH_UP_RETRY_MS + 1);
        await catchUpServerResumes([row]);
        expect(journalReads()).toHaveLength(1);
      } finally { vi.useRealTimers(); warn.mockRestore(); }
    });
  }

  it("a page of 200 000 rows is refused before any projection; a large projection does not throw", () => {
    const expect_ = { conversationId: `chat-${700 + n}`, turnId: FIRED, clientMessageId: `resume:${LIMIT}` };
    const huge = Array.from({ length: 200_000 }, (_, index) => item(index + 1, { type: "text", text: "x" }));
    expect(parseJournalTurn(answer([opener(), ...huge, terminal("done")]), expect_)).toBeNull();
    // The projection itself (shadow path and catch-up) copes with a very large row list.
    const rows = [opener(), ...huge, terminal("done")];
    expect(projectJournalRows(rows)).toHaveLength(200_002);
    expect(projectJournalRows(rows, { turnId: FIRED }).at(-1)?.kind).toBe("done");
  });

  it("a valid page that projects to nothing (an end row without data) writes nothing", async () => {
    const warn = vi.spyOn(console, "warn").mockImplementation(() => {});
    try {
      items = partialCopy();
      const before = structuredClone(items);
      page = answer([opener(), item(1, { type: "text", text: "x" }), r("terminal", {})]);
      // Shape holds; the projection must still prove it has the turn.
      expect(parseJournalTurn(page, { conversationId: `chat-${700 + n}`, turnId: FIRED, clientMessageId: `resume:${LIMIT}` })).not.toBeNull();
      page = answer([opener(), r("terminal", {})]);
      await catchUpServerResumes([row]);
      expect(writes()).toHaveLength(0);
      expect(items).toEqual(before);
      expect(warn).toHaveBeenCalledWith(expect.any(String), "unprojectable");
    } finally { warn.mockRestore(); }
  });

  it("an empty turn (opener and its end only) is a real turn: it is written", async () => {
    page = answer([opener(), terminal("done")]);
    await catchUpServerResumes([row]);
    expect(writes()).toHaveLength(1);
    expect(ids().slice(-2)).toEqual([`resume:${LIMIT}`, `turn:${FIRED}:done`]);
    expect(persistedTurn(items, FIRED).settled).toBe(true);
  });

  it("a turn smaller than the partial copy, not holding its items, does not replace it", async () => {
    const warn = vi.spyOn(console, "warn").mockImplementation(() => {});
    try {
      items = partialCopy();
      const before = structuredClone(items);
      page = answer([opener(), item(1, { type: "text", text: "kaldığım yerden" }), terminal("done")]);
      const resume = { limitTurnId: LIMIT, firedTurnId: FIRED, clientMessageId: `resume:${LIMIT}` };
      const parsed = { turnId: FIRED, rows: page.rows as unknown[], complete: true, truncated: false };
      expect(catchUpDecision(items, parsed, resume)).toEqual({ skip: "would_shrink" });
      await catchUpServerResumes([row]);
      expect(writes()).toHaveLength(0);
      expect(items).toEqual(before);
      expect(warn).toHaveBeenCalledWith(expect.any(String), "would_shrink");
    } finally { warn.mockRestore(); }
  });

  it("a turn holding every item of the partial copy replaces it, even with fewer items", () => {
    const resume = { limitTurnId: LIMIT, firedTurnId: FIRED, clientMessageId: `resume:${LIMIT}` };
    items = partialCopy();
    const rows = [opener(), item(1, { type: "text", text: "kaldığım yerden" }), item(7, { type: "text", text: "tam" }),
      item(8, { type: "text", text: "tam 2" }), terminal("done")];
    const decision = catchUpDecision(items, { turnId: FIRED, rows, complete: true, truncated: false }, resume);
    expect("next" in decision && decision.next.filter((entry) => (entry.id ?? "").startsWith(`turn:${FIRED}:`)).map((entry) => entry.id))
      .toEqual([`turn:${FIRED}:1`, `turn:${FIRED}:7`, `turn:${FIRED}:8`, `turn:${FIRED}:done`]);
  });
});

// (fix 3) A server whose meta does not announce a journal that takes writes is never asked for turns.
describe("a server without a writable journal", () => {
  it("chat.resume without chat.journal (journal off or read-only): only the meta is read", async () => {
    capabilities = ["chat.stream", "chat.resume"];
    await catchUpServerResumes([row]);
    expect(mocks.json.mock.calls.map((call) => call[2])).toEqual(["/v1/meta"]);
    expect(writes()).toHaveLength(0);
  });
});

// (fix 4) A turn listing that is not a list tells nothing: nothing is read or written.
describe("a turn listing that is not a list", () => {
  for (const value of [{}, null, "x", { turns: [] }]) {
    it(`${JSON.stringify(value)}: nothing is read or written`, async () => {
      listing = value as never;
      await catchUpServerResumes([row]);
      expect(journalReads()).toHaveLength(0);
      expect(writes()).toHaveLength(0);
    });
  }
});

// (fix 5) A limit card's turn asked for while another run goes is not lost: one run of its own right after.
describe("a limit card's turn while a run goes", () => {
  it("is caught up by one run queued after it; a second ask meanwhile shares that run", async () => {
    let release!: () => void;
    const gate = new Promise<void>((resolve) => { release = resolve; });
    const base = mocks.json.getMockImplementation()!;
    let resumeLists = 0;
    mocks.json.mockImplementation(async (service: string, method: string, path: string, ...rest: unknown[]) => {
      if (path === "/v1/chat/resumes") {
        resumeLists += 1;
        // The first run read the intents before this one fired: it sees nothing to do, and is slow about it.
        if (resumeLists === 1) { await gate; return []; }
      }
      return base(service, method, path, ...rest);
    });
    const sidebar = catchUpServerResumes([row]);
    await vi.waitFor(() => expect(resumeLists).toBe(1));
    const card = catchUpServerResumes([row], { only: FIRED });
    const again = catchUpServerResumes([row], { only: FIRED });
    expect(again).toBe(card);
    expect(card).not.toBe(sidebar);
    release();
    await sidebar;
    await card;
    expect(resumeLists).toBe(2);
    expect(writes()).toHaveLength(1);
    expect(persistedTurn(items, FIRED).settled).toBe(true);
    // No chain: nothing else runs afterwards.
    await new Promise((resolve) => setTimeout(resolve, 0));
    expect(resumeLists).toBe(2);
  });
});

// (fix2 1) Every row's data is checked before anything is written: a row the projection cannot show, and does not
// leave out on purpose, keeps the page from being written; it is asked again only after the long wait.
describe("a page with a row that does not project", () => {
  const partialCopy = () => toWire(checkpointTurn({ ...emptyTranscript, items: [
    ...fromWire(limited()),
    { id: `resume:${LIMIT}`, kind: "user", text: CONTINUE_PROMPT, input: { auto_resume: "continue" } },
    { id: `turn:${FIRED}:1`, kind: "text", text: "kaldığım " },
  ] }, { id: FIRED, seq: 1, settled: false }).items);
  const text = () => item(1, { type: "text", text: "kaldığım yerden" });

  const bad: [string, () => object[]][] = [
    ["an end row without data", () => [opener(), text(), r("terminal", {})]],
    ["an end row with an unknown reason", () => [opener(), text(), terminal("vanished")]],
    ["an end row whose cost is not a number", () => [opener(), text(), terminal("done", { cost_usd: "0.1" })]],
    ["an item of an unknown type", () => [opener(), text(), item(2, { type: "gelecek_tur", text: "x" }), terminal("done")]],
    ["an item without a type", () => [opener(), text(), item(2, { text: "x" }), terminal("done")]],
    ["an item without data", () => [opener(), text(), r("item", { item_id: `turn:${FIRED}:2`, revision: 1 }), terminal("done")]],
    ["a text whose text is not a string", () => [opener(), item(1, { type: "text", text: 42 }), terminal("done")]],
    ["a tool whose output is not a string", () => [opener(), text(),
      item(2, { type: "tool_call", status: "completed", tool: "Bash", output: { x: 1 } }), terminal("done")]],
    ["an error whose message is not a string", () => [opener(), text(), item(2, { type: "error", message: ["x"] }), terminal("error")]],
    ["a mid-turn message whose attachments are not ids", () => [opener(), text(),
      r("user_message", { data: { text: "ek", mid_turn: true, attachment_ids: [1] } }), terminal("done")]],
    // (fix3) The row's envelope: a revision that is not a positive integer, an item without its id, a field of the wrong type.
    ["a revision given as a string", () => [opener(), item(1, { type: "text", text: "kaldığım yerden" }, "3" as unknown as number), terminal("done")]],
    ["a revision of 0", () => [opener(), item(1, { type: "text", text: "kaldığım yerden" }, 0), terminal("done")]],
    ["a negative revision", () => [opener(), item(1, { type: "text", text: "kaldığım yerden" }, -2), terminal("done")]],
    ["a fractional revision", () => [opener(), item(1, { type: "text", text: "kaldığım yerden" }, 1.5), terminal("done")]],
    ["a revision of null", () => [opener(), item(1, { type: "text", text: "kaldığım yerden" }, null as unknown as number), terminal("done")]],
    ["a revision on an end row that is not a number", () => [opener(), text(), r("terminal", { revision: "2", data: { reason: "done" } })]],
    ["an item without an item id", () => [opener(), r("item", { revision: 1, data: { type: "text", text: "x" } }), terminal("done")]],
    ["an item with an empty item id", () => [opener(), r("item", { item_id: "", revision: 1, data: { type: "text", text: "x" } }), terminal("done")]],
    ["an item whose item id is a number", () => [opener(), r("item", { item_id: 7, revision: 1, data: { type: "text", text: "x" } }), terminal("done")]],
    ["a mid-turn message whose item id is a number", () => [opener(), text(),
      r("user_message", { item_id: 3, data: { text: "ek", mid_turn: true } }), terminal("done")]],
    ["a mid-turn message whose client_message_id is a number", () => [opener(), text(),
      r("user_message", { client_message_id: 9, data: { text: "ek", mid_turn: true } }), terminal("done")]],
    ["an item whose data is a list", () => [opener(), text(), r("item", { item_id: `turn:${FIRED}:2`, revision: 1, data: [{ type: "text" }] }),
      terminal("done")]],
    // (fix3) The gateway gives each item once: a second row of it, in any revision order, is refused.
    ["the current revision 2 followed by a revision given as \"3\"", () => [opener(), item(1, { type: "text", text: "a" }, 2),
      item(1, { type: "text", text: "b" }, "3" as unknown as number), terminal("done")]],
    ["one item twice, revisions going down", () => [opener(), item(1, { type: "text", text: "yeni" }, 2),
      item(1, { type: "text", text: "eski" }, 1), terminal("done")]],
    ["one item twice, the same revision", () => [opener(), item(1, { type: "text", text: "a" }, 2),
      item(1, { type: "text", text: "b" }, 2), terminal("done")]],
    ["one item twice, revisions going up", () => [opener(), item(1, { type: "text", text: "eski" }, 1),
      item(1, { type: "text", text: "yeni" }, 2), terminal("done")]],
  ];
  for (const [name, rows] of bad) {
    it(`${name}: nothing is written, the copy stays as it is, asked again only after the long wait`, async () => {
      const warn = vi.spyOn(console, "warn").mockImplementation(() => {});
      vi.useFakeTimers({ toFake: ["Date"] });
      try {
        items = partialCopy();
        const before = structuredClone(items);
        page = answer(rows());
        await catchUpServerResumes([row]);
        expect(writes()).toHaveLength(0);
        expect(items).toEqual(before);
        expect(warn).toHaveBeenCalledWith(expect.any(String), "unprojectable");
        vi.setSystemTime(Date.now() + CATCH_UP_RETRY_MS + 1);
        await catchUpServerResumes([row]);
        expect(journalReads()).toHaveLength(1);
        vi.setSystemTime(Date.now() + CATCH_UP_NOT_FOUND_RETRY_MS + 1);
        page = answer([opener(), text(), terminal("done")]);
        await catchUpServerResumes([row]);
        expect(journalReads()).toHaveLength(2);
        expect(writes()).toHaveLength(1);
      } finally { vi.useRealTimers(); warn.mockRestore(); }
    });
  }

  it("rows left out on purpose (approval, waiting, session, a taken-back attempt, a stop's cancel) are written", async () => {
    page = answer([opener(),
      item(1, { type: "session", cli_session_id: "cli" }),
      item(2, { type: "thinking", status: "canceled", text: "geri alındı" }),
      item(3, { type: "approval", status: "pending", approval_id: "a1", tool: "Bash" }),
      item(4, { type: "waiting_account", status: "pending", brand: "claude", retry_at: "2026-12-01T11:00:00Z" }),
      item(5, { type: "text", text: "yeni" }, 2),
      item(6, { type: "error", message: "context canceled" }),
      terminal("stopped")]);
    const skips: { reason: string; known: boolean }[] = [];
    projectJournalRows((page.rows as object[]).slice(1), { turnId: FIRED, onSkip: (skip) => skips.push(skip) });
    expect(skips.map((skip) => [skip.reason, skip.known])).toEqual([["invisible_type", true], ["retracted", true],
      ["invisible_type", true], ["invisible_type", true], ["stop_cancel", true]]);
    await catchUpServerResumes([row]);
    expect(writes()).toHaveLength(1);
    expect(fromWire(items).slice(3).map((entry) => [entry.kind, entry.text])).toEqual([
      ["user", CONTINUE_PROMPT], ["text", "yeni"], ["stopped", expect.any(String)]]);
  });

  it("a valid page with envelope fields left out (no revision on an item, none on its end) is still written", async () => {
    page = answer([opener(), r("item", { item_id: `turn:${FIRED}:1`, data: { type: "text", text: "kaldığım yerden" } }), terminal("done")]);
    await catchUpServerResumes([row]);
    expect(writes()).toHaveLength(1);
    expect(fromWire(items).slice(3).map((entry) => entry.kind)).toEqual(["user", "text", "done"]);
    expect(fromWire(items)[4]).toMatchObject({ kind: "text", text: "kaldığım yerden" });
  });

  it("the shadow projection of bad envelopes and a repeated item is unchanged (highest revision wins, no feedback)", () => {
    const rows = [opener(), item(1, { type: "text", text: "yeni" }, 2), item(1, { type: "text", text: "eski" }, 1),
      item(2, { type: "text", text: "iki" }, "3" as unknown as number), item(2, { type: "text", text: "iki-b" }, 0),
      r("item", { revision: 1, data: { type: "text", text: "kimliksiz" } }), terminal("done")];
    expect(projectJournalRows(rows).map((entry) => [entry.kind, entry.text ?? null])).toEqual([
      ["user", CONTINUE_PROMPT], ["text", "yeni"], ["text", "iki"], ["text", "kimliksiz"], ["done", null]]);
  });

  it("the shadow projection of the same rows is unchanged (no feedback, the same items)", () => {
    const rows = [opener(), item(1, { type: "gelecek_tur" }), item(2, { type: "text", text: 42 }), r("terminal", {}), text(), terminal("done")];
    expect(projectJournalRows(rows).map((entry) => entry.kind)).toEqual(["user", "text", "text", "done"]);
  });
});

// (fix2 2) A partial copy is compared on the turn's content only: the end, a gap note and the cut-page note do not count.
describe("a partial copy against a cut page", () => {
  const resume = () => ({ limitTurnId: LIMIT, firedTurnId: FIRED, clientMessageId: `resume:${LIMIT}` });
  const twoItems = () => toWire(checkpointTurn({ ...emptyTranscript, items: [
    ...fromWire(limited()),
    { id: `resume:${LIMIT}`, kind: "user", text: CONTINUE_PROMPT, input: { auto_resume: "continue" } },
    { id: `turn:${FIRED}:1`, kind: "text", text: "bir" },
    { id: `turn:${FIRED}:2`, kind: "text", text: "iki" },
  ] }, { id: FIRED, seq: 2, settled: false }).items);

  it("two items there, a cut page with one of them and its end: left as it is", async () => {
    const warn = vi.spyOn(console, "warn").mockImplementation(() => {});
    try {
      items = twoItems();
      const before = structuredClone(items);
      page = answer([opener(), item(1, { type: "text", text: "bir" }), terminal("done")], { truncated: true });
      const rows = page.rows as unknown[];
      expect(catchUpDecision(items, { turnId: FIRED, rows, complete: true, truncated: true }, resume())).toEqual({ skip: "would_shrink" });
      await catchUpServerResumes([row]);
      expect(writes()).toHaveLength(0);
      expect(items).toEqual(before);
      expect(warn).toHaveBeenCalledWith(expect.any(String), "would_shrink");
    } finally { warn.mockRestore(); }
  });

  it("a cut page with other ids but more items (and a gap) never replaces it", () => {
    const rows = [opener(), item(5, { type: "text", text: "a" }), item(6, { type: "text", text: "b" }), item(7, { type: "text", text: "c" }),
      r("gap", { data: { count: 1 } }), terminal("done")];
    expect(catchUpDecision(twoItems(), { turnId: FIRED, rows, complete: true, truncated: true }, resume())).toEqual({ skip: "would_shrink" });
  });

  it("a whole page with one item and its end (the old count of two) does not replace two items", () => {
    const rows = [opener(), item(1, { type: "text", text: "bir" }), terminal("done")];
    expect(catchUpDecision(twoItems(), { turnId: FIRED, rows, complete: true, truncated: false }, resume())).toEqual({ skip: "would_shrink" });
  });

  it("a cut page holding both items replaces it; its note and end come after them", async () => {
    items = twoItems();
    page = answer([opener(), item(1, { type: "text", text: "bir" }), item(2, { type: "text", text: "iki", truncated: true }),
      terminal("done")], { truncated: true });
    await catchUpServerResumes([row]);
    expect(writes()).toHaveLength(1);
    expect(ids().slice(3)).toEqual([`resume:${LIMIT}`, `turn:${FIRED}:1`, `turn:${FIRED}:2`, `turn:${FIRED}:partial`, `turn:${FIRED}:done`]);
    expect(persistedTurn(items, FIRED).settled).toBe(true);
  });
});
