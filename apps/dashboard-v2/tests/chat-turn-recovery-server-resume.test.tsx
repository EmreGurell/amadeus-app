import type { ChatSession } from "@/lib/api";
import { recoverChatTurns, recoveredEvent, serverResumeOpener, wakeupOpener, withServerResumeOpener } from "@/lib/chat-turn-recovery";
import { resetSessionSlotsForTests, shellSession } from "@/lib/session-ref";
import { checkpointTurn } from "@/lib/chat-turn-checkpoint";
import { finishChatTurn, getManagedChatTurn } from "@/lib/chat-turn-manager";
import { markChatTurnRead } from "@/lib/chat-session-runtime";
import { emptyTranscript, fromWire, toWire, type TranscriptItem, type WireItem } from "@/lib/transcript";
import { autoResumeKindOf, findActiveUsageLimit, isWakeupTurn } from "@/lib/usage-limit";
import { CONTINUE_PROMPT, listResumeIntents } from "@/lib/usage-limit-resume";

const mocks = vi.hoisted(() => ({ json: vi.fn(), stream: vi.fn(), invoke: vi.fn() }));
vi.mock("@/lib/api", async () => ({
  ...await vi.importActual<typeof import("@/lib/api")>("@/lib/api"),
  apiJson: mocks.json, apiStream: mocks.stream,
  onBackendReady: vi.fn(async () => () => undefined), onGatewayReady: vi.fn(async () => () => undefined),
}));
vi.mock("@tauri-apps/api/core", () => ({ invoke: mocks.invoke, Channel: class {} }));

let n = 0;
let id: number;
let row: ChatSession;
let LIMIT: string;
let FIRED: string;
let info: Record<string, unknown>;
let items: WireItem[];
let streams: { line: (value: object) => void; end: () => void }[];
const writes = () => mocks.json.mock.calls.filter((call) => call[1] === "PATCH");

function limited(): WireItem[] {
  return toWire(checkpointTurn({ ...emptyTranscript, items: [
    { id: `prompt-${id}`, kind: "user", text: "uzun iş" },
    { id: `turn:${LIMIT}:1`, kind: "tool", tool: "Bash", text: "" },
    { id: `turn:${LIMIT}:2`, kind: "error", text: "limit", code: "usage_limit", errorClass: "rate_limited",
      retryAt: "2026-12-01T11:00:00Z", retrySource: "provider" },
  ] }, { id: LIMIT, seq: 2, settled: true }).items);
}

beforeEach(() => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  n += 1;
  id = 900 + n;
  LIMIT = `turn-ap-${String(n).padStart(16, "0")}`;
  FIRED = `turn-ap-${String(1000 + n).padStart(16, "0")}`;
  localStorage.clear();
  mocks.json.mockReset(); mocks.stream.mockReset(); mocks.invoke.mockReset();
  mocks.invoke.mockResolvedValue("");
  row = { id, brand: "claude", agent_id: null, model: null, account_id: null, effort: null, fast: null,
    project_id: null, adhoc_workdir: null, cli_session_id: `cli-${id}`, title: "Sunucu sohbeti",
    created_at: "2026-12-01T00:00:00Z", parent_session_id: null };
  // The gateway's own resume turn: its provider session may be an alias the row does not hold (a failover), so it
  // is matched by the conversation id the limited turn was sent with.
  info = { turn_id: FIRED, session_id: `gw-${id}`, cli_session_id: `alias-${id}`, brand: "claude", state: "completed",
    last_seq: 2, conversation_id: `chat-${id}`, auto_resume: "continue", client_message_id: `resume:${LIMIT}` };
  items = limited(); streams = [];
  mocks.json.mockImplementation(async (_service: string, method: string, path: string, body: any) => {
    if (path === "/v1/chat/turns?active=1") return [info];
    if (path.endsWith("/ack")) return;
    if (path.endsWith("/snapshot")) return { items: structuredClone(items), count: items.length, last_id: items.length || null };
    if (method === "GET" && path.endsWith("/messages")) return structuredClone(items);
    if (method === "PATCH") {
      expect(body.expected_count).toBe(items.length);
      items = [...items.slice(0, body.from_seq), ...structuredClone(body.items)];
      return { count: items.length, last_id: items.length || null };
    }
    throw new Error(`Unexpected ${method} ${path}`);
  });
  mocks.stream.mockImplementation((_s: string, _m: string, _p: string, _b: unknown, onLine: (line: string) => void) => {
    let end!: () => void;
    const done = new Promise<void>((resolve) => { end = resolve; });
    streams.push({ line: (value) => onLine(JSON.stringify(value)), end });
    return { done, cancel: vi.fn() };
  });
});
afterEach(() => {
  const turn = getManagedChatTurn(`session:${row.id}`);
  if (turn && !turn.sending) { turn.persistError = null; finishChatTurn(turn); }
  markChatTurnRead(row.id);
});

async function recover(lines: object[]) {
  await recoverChatTurns([row]);
  await vi.waitFor(() => expect(streams).toHaveLength(1));
  const turn = getManagedChatTurn(`session:${row.id}`)!;
  for (const line of lines) streams[0]!.line(line);
  streams[0]!.end();
  await turn.completion;
}

it("writes the gateway's resume as [limit error, 'Otomatik devam' message under resume:<limit>, answer]", async () => {
  await recover([{ type: "text", seq: 1, delta: "kaldığım yerden" }, { type: "done", seq: 2 }]);
  expect(writes()).toHaveLength(1);
  const saved = fromWire(items);
  expect(saved.map((item) => item.id)).toEqual([`prompt-${id}`, `turn:${LIMIT}:1`, `turn:${LIMIT}:2`, `resume:${LIMIT}`,
    `turn:${FIRED}:1`, `turn:${FIRED}:2`]);
  const opener = saved[3]!;
  expect(opener).toMatchObject({ kind: "user", text: CONTINUE_PROMPT });
  expect(autoResumeKindOf(opener)).toBe("continue");
  // The turn's checkpoint sits on its own opener, as for any turn.
  expect((opener.input as { _amadeusTurn?: { id: string } })._amadeusTurn?.id).toBe(FIRED);
  expect(mocks.json).toHaveBeenCalledWith("gateway", "POST", `/v1/chat/turns/${FIRED}/ack`);
  expect(findActiveUsageLimit(saved)).toBeNull();
});

it("a copy already saved (another window, a reopened app) is not written twice", async () => {
  // A first recovery saved the opener and part of the answer; the turn is still listed.
  items = toWire(checkpointTurn({ ...emptyTranscript, items: [...fromWire(limited()),
    { id: `resume:${LIMIT}`, kind: "user", text: CONTINUE_PROMPT, input: { auto_resume: "continue" } },
    { id: `turn:${FIRED}:1`, kind: "text", text: "kaldığım " },
  ] }, { id: FIRED, seq: 1, settled: false }).items);
  await recover([{ type: "text", seq: 1, delta: "kaldığım " }, { type: "text", seq: 2, delta: "yerden" }, { type: "done", seq: 3 }]);
  const saved = fromWire(items);
  expect(saved.filter((item) => item.id === `resume:${LIMIT}`)).toHaveLength(1);
  expect(saved.filter((item) => item.kind === "user")).toHaveLength(2);
  expect(saved.at(-1)!.id).toBe(`turn:${FIRED}:3`);
});

it("a settled copy is only acked, never written again", async () => {
  items = toWire(checkpointTurn({ ...emptyTranscript, items: [...fromWire(limited()),
    { id: `resume:${LIMIT}`, kind: "user", text: CONTINUE_PROMPT, input: { auto_resume: "continue" } },
    { id: `turn:${FIRED}:1`, kind: "text", text: "bitti" }, { id: `turn:${FIRED}:2`, kind: "done" },
  ] }, { id: FIRED, seq: 2, settled: true }).items);
  await recoverChatTurns([row]);
  await vi.waitFor(() => expect(mocks.json).toHaveBeenCalledWith("gateway", "POST", `/v1/chat/turns/${FIRED}/ack`));
  expect(writes()).toHaveLength(0);
});

it("a resume that hit the limit again: its card is a follow-up (comes off) and the app keeps no intent", async () => {
  await recover([{ type: "text", seq: 1, delta: "kısmen" }, { type: "error", seq: 2, message: "limit", code: "usage_limit",
    error_class: "rate_limited", retry_at: "2026-12-01T16:00:00Z", retry_source: "provider" }]);
  const limit = findActiveUsageLimit(fromWire(items))!;
  expect(limit.id).toBe(`turn:${FIRED}:2`);
  expect(limit.followUp).toBe(true);
  expect(limit.user?.id).toBe(`resume:${LIMIT}`);
  expect(listResumeIntents()).toHaveLength(0);
});

it("a client's turn, and a listing that only looks like a resume, get no opener", () => {
  expect(serverResumeOpener({})).toBeNull();
  expect(serverResumeOpener({ auto_resume: "continue", client_message_id: "m1" })).toBeNull();
  expect(serverResumeOpener({ auto_resume: "resend", client_message_id: `resume:turn-ap-0123456789abcdef` })).toBeNull();
  const opener = serverResumeOpener({ auto_resume: "continue", client_message_id: "resume:turn-ap-0123456789abcdef" })!;
  const list: TranscriptItem[] = [{ id: "a", kind: "error", text: "x" }];
  const once = withServerResumeOpener(list, opener, "t");
  expect(withServerResumeOpener(once, opener, "t")).toBe(once);
  expect(withServerResumeOpener([...list, { id: "turn:t:1", kind: "text", text: "y" }], opener, "t").map((item) => item.id))
    .toEqual(["a", opener.id, "turn:t:1"]);
});

// Fix 1, item 3: a conversation id that names another chat is checked against that chat's transcript first.
describe("a conversation id that names another chat", () => {
  let other: ChatSession;
  let otherItems: WireItem[];
  beforeEach(() => {
    other = { ...row, id: row.id + 50, cli_session_id: `cli-other-${id}`, title: "Başka sohbet" };
    otherItems = toWire([{ id: `prompt-other-${id}`, kind: "user", text: "başka" }, { id: `other-${id}`, kind: "text", text: "yanıt" }]);
    info = { ...info, conversation_id: `chat-${other.id}` };
    const base = mocks.json.getMockImplementation()!;
    mocks.json.mockImplementation(async (service: string, method: string, path: string, body: any) => {
      if (path.startsWith(`/chat/sessions/${other.id}/`)) {
        if (method === "GET" && path.endsWith("/messages")) return structuredClone(otherItems);
        throw new Error(`the other chat must not be written: ${method} ${path}`);
      }
      return base(service, method, path, body);
    });
  });
  const acked = () => mocks.json.mock.calls.some((call) => String(call[2]).endsWith("/ack"));

  it("without another safe match: nothing written, nothing acked", async () => {
    await recoverChatTurns([row, other]);
    await new Promise((resolve) => setTimeout(resolve, 20));
    expect(streams).toHaveLength(0);
    expect(writes()).toHaveLength(0);
    expect(acked()).toBe(false);
    expect(fromWire(otherItems).map((item) => item.id)).toEqual([`prompt-other-${id}`, `other-${id}`]);
  });

  it("the usual identification still finds the right chat (its provider session)", async () => {
    info = { ...info, cli_session_id: row.cli_session_id };
    await recover([{ type: "text", seq: 1, delta: "kaldığım yerden" }, { type: "done", seq: 2 }]);
    expect(fromWire(items).map((item) => item.id)).toContain(`resume:${LIMIT}`);
    expect(writes().every((call) => String(call[2]).startsWith(`/chat/sessions/${row.id}/`))).toBe(true);
  });

  // Fix 2, item 1: a provider-session match alone is not enough once the conversation id could not be confirmed.
  it("the right chat missing from the list, a single provider-session match without the limit: nothing written or acked", async () => {
    const wrong: ChatSession = { ...row, id: row.id + 70, cli_session_id: `cli-wrong-${id}`, title: "Yanlış sohbet" };
    const wrongItems = toWire([{ id: `prompt-wrong-${id}`, kind: "user", text: "yanlış" }]);
    info = { ...info, cli_session_id: wrong.cli_session_id };
    const base = mocks.json.getMockImplementation()!;
    mocks.json.mockImplementation(async (service: string, method: string, path: string, body: any) => {
      if (path.startsWith(`/chat/sessions/${wrong.id}/`)) {
        if (method === "GET" && path.endsWith("/messages")) return structuredClone(wrongItems);
        throw new Error(`the wrong chat must not be written: ${method} ${path}`);
      }
      return base(service, method, path, body);
    });
    await recoverChatTurns([other, wrong]);
    await new Promise((resolve) => setTimeout(resolve, 20));
    expect(streams).toHaveLength(0);
    expect(writes()).toHaveLength(0);
    expect(acked()).toBe(false);
  });

  it("a single provider-session match that holds the limit turn is written to", async () => {
    info = { ...info, cli_session_id: row.cli_session_id };
    await recoverChatTurns([other, row]);
    await vi.waitFor(() => expect(streams).toHaveLength(1));
    const turn = getManagedChatTurn(`session:${row.id}`)!;
    streams[0]!.line({ type: "done", seq: 1 });
    streams[0]!.end();
    await turn.completion;
    expect(fromWire(items).map((item) => item.id)).toContain(`resume:${LIMIT}`);
    expect(writes()).toHaveLength(1);
    expect(writes().every((call) => String(call[2]).startsWith(`/chat/sessions/${row.id}/`))).toBe(true);
    expect(acked()).toBe(true);
  });

  it("the right chat named by its conversation id is taken once its transcript holds the limit", async () => {
    info = { ...info, conversation_id: `chat-${row.id}` };
    await recover([{ type: "done", seq: 1 }]);
    expect(fromWire(items).map((item) => item.id)).toContain(`resume:${LIMIT}`);
  });
});

// Fix 1, item 4: a resume turn whose opening message id did not come is never completed as an ordinary turn.
describe("a resume turn without its opening message id", () => {
  const acked = () => mocks.json.mock.calls.some((call) => String(call[2]).endsWith("/ack"));
  beforeEach(() => {
    resetSessionSlotsForTests();
    row = shellSession("srv", row);
    const { client_message_id: _drop, ...rest } = info;
    info = { ...rest, cli_session_id: row.cli_session_id, conversation_id: `chat-${id}` };
  });

  it.each([["missing", undefined], ["not valid", "m-1"]])("%s: taken back from the intent that sent it", async (_name, value) => {
    if (value !== undefined) info = { ...info, client_message_id: value };
    const base = mocks.json.getMockImplementation()!;
    mocks.json.mockImplementation(async (service: string, method: string, path: string, body: any, ...rest: unknown[]) => {
      if (path === "/v1/chat/resumes") {
        expect(rest[2]).toBe("srv");
        return [{ chat_id: "c", conversation_id: `chat-${id}`, limit_turn_id: LIMIT, status: "fired", fire_at: "2026-12-01T11:00:15Z",
          revision: 4, fired_turn_id: FIRED, client_message_id: `resume:${LIMIT}` }];
      }
      return base(service, method, path, body);
    });
    await recover([{ type: "done", seq: 1 }]);
    const saved = fromWire(items);
    expect(saved.filter((item) => item.id === `resume:${LIMIT}`)).toHaveLength(1);
    expect(acked()).toBe(true);
  });

  // Fix 2, item 2: the id is taken back only from a single intent naming the turn.
  it("two intents name the same fired turn: not recovered, not acked", async () => {
    const base = mocks.json.getMockImplementation()!;
    const intent = (limit: string) => ({ chat_id: "c", conversation_id: `chat-${id}`, limit_turn_id: limit, status: "fired",
      fire_at: "2026-12-01T11:00:15Z", revision: 4, fired_turn_id: FIRED, client_message_id: `resume:${limit}` });
    mocks.json.mockImplementation(async (service: string, method: string, path: string, body: any) => {
      if (path === "/v1/chat/resumes") return [intent(LIMIT), intent("turn-ap-ffffffffffffffff")];
      return base(service, method, path, body);
    });
    await recoverChatTurns([row]);
    await new Promise((resolve) => setTimeout(resolve, 20));
    expect(streams).toHaveLength(0);
    expect(writes()).toHaveLength(0);
    expect(acked()).toBe(false);
  });

  // Fix 3: the intent's message id has to be the one of its own limit.
  it("a single intent whose message id names another limit: nothing written, nothing acked", async () => {
    const base = mocks.json.getMockImplementation()!;
    mocks.json.mockImplementation(async (service: string, method: string, path: string, body: any) => {
      if (path === "/v1/chat/resumes") {
        return [{ chat_id: "c", conversation_id: `chat-${id}`, limit_turn_id: "turn-ap-ffffffffffffffff", status: "fired",
          fire_at: "2026-12-01T11:00:15Z", revision: 4, fired_turn_id: FIRED, client_message_id: `resume:${LIMIT}` }];
      }
      return base(service, method, path, body);
    });
    await recoverChatTurns([row]);
    await new Promise((resolve) => setTimeout(resolve, 20));
    expect(streams).toHaveLength(0);
    expect(writes()).toHaveLength(0);
    expect(acked()).toBe(false);
  });

  it.each([
    ["no intent names it", async () => []],
    ["the intents cannot be read", async () => { throw new Error("offline"); }],
  ])("%s: not recovered, not acked (left for a later try)", async (_name, answer) => {
    const base = mocks.json.getMockImplementation()!;
    let listed = 0;
    mocks.json.mockImplementation(async (service: string, method: string, path: string, body: any) => {
      if (path === "/v1/chat/resumes") { listed += 1; return answer(); }
      return base(service, method, path, body);
    });
    await recoverChatTurns([row]);
    await new Promise((resolve) => setTimeout(resolve, 20));
    expect(streams).toHaveLength(0);
    expect(writes()).toHaveLength(0);
    expect(acked()).toBe(false);
    // The next refresh tries again (no back-off that would give up).
    await recoverChatTurns([row]);
    expect(listed).toBe(2);
  });
});

// Fix 1, item 7: recovered lines are checked before the reducer takes them.
describe("recovered events", () => {
  it("skips what is not an event, and never hands an object message on", () => {
    expect(recoveredEvent("null")).toBeNull();
    expect(recoveredEvent("42")).toBeNull();
    expect(recoveredEvent("[]")).toBeNull();
    expect(recoveredEvent("{\"type\":7}")).toBeNull();
    expect(recoveredEvent("{")).toBeNull();
    expect(recoveredEvent(JSON.stringify({ type: "error", message: { nested: true } }))).toMatchObject({ type: "error",
      message: expect.any(String) });
    expect(recoveredEvent(JSON.stringify({ type: "error", message: "limit" }))).toMatchObject({ message: "limit" });
    expect(recoveredEvent(JSON.stringify({ type: "text", delta: "a" }))).toEqual({ type: "text", delta: "a" });
  });

  it("a recovery stream with such lines does not break, and its error is saved as plain text", async () => {
    await recover([null as unknown as object, [] as unknown as object, { seq: 1, type: { not: "a string" } },
      { type: "text", seq: 1, delta: "kısmen" }, { type: "error", seq: 2, message: { nested: "nesne" } }]);
    const errors = fromWire(items).filter((item) => item.kind === "error" && item.id.startsWith(`turn:${FIRED}:`));
    expect(errors).toHaveLength(1);
    expect(typeof errors[0]!.text).toBe("string");
    expect(errors[0]!.text).not.toContain("nesne");
  });
});

// H7.2c fix 1: a recovered wakeup turn gets the "Zamanlanmış uyandırma" opener, as a resume turn gets its own.
it("a wakeup turn's opener is the labelled one, only for a wakeup listing with its own message id", () => {
  expect(wakeupOpener({})).toBeNull();
  expect(wakeupOpener({ auto_resume: "wakeup" })).toBeNull();
  expect(wakeupOpener({ auto_resume: "wakeup", client_message_id: "m1" })).toBeNull();
  expect(wakeupOpener({ auto_resume: "continue", client_message_id: "wakeup:0123456789abcdef" })).toBeNull();
  const opener = wakeupOpener({ auto_resume: "wakeup", client_message_id: "wakeup:0123456789abcdef" })!;
  expect(opener).toMatchObject({ id: "wakeup:0123456789abcdef", kind: "user" });
  expect(opener.text).toMatch(/^Zamanlanmış uyandırma/);
  expect(isWakeupTurn(opener)).toBe(true);
  expect(autoResumeKindOf(opener)).not.toBe("continue");
});

it("a recovered wakeup turn is written with its opener, once", async () => {
  info = { ...info, cli_session_id: `cli-${id}`, auto_resume: "wakeup", client_message_id: "wakeup:0123456789abcdef" };
  items = toWire(checkpointTurn({ ...emptyTranscript, items: [{ id: `prompt-${id}`, kind: "user", text: "uzun iş" }] },
    { id: LIMIT, seq: 0, settled: true }).items);
  await recover([{ type: "text", seq: 1, delta: "kontrol ettim" }, { type: "done", seq: 2 }]);
  const saved = fromWire(items);
  const openers = saved.filter((item) => item.id === "wakeup:0123456789abcdef");
  expect(openers).toHaveLength(1);
  expect(isWakeupTurn(openers[0])).toBe(true);
  expect(saved.at(-1)!.id).toBe(`turn:${FIRED}:2`);
});
