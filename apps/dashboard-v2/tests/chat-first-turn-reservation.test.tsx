// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { useChatSession } from "@/hooks/use-chat-session";
import { brandTarget } from "@/components/app/model-picker";
import type { ChatSession, ApprovalMode } from "@/lib/api";
import { encodeSessionId, resetSessionSlotsForTests } from "@/lib/session-ref";
import type { WireItem } from "@/lib/transcript";

const mocks = vi.hoisted(() => ({ apiJson: vi.fn(), apiStream: vi.fn(), promote: vi.fn() }));
vi.mock("@/lib/api", async () => {
  const actual = await vi.importActual<typeof import("@/lib/api")>("@/lib/api");
  return { ...actual, apiJson: mocks.apiJson, apiStream: mocks.apiStream };
});
vi.mock("@/lib/chat-window-client", async () => {
  const actual = await vi.importActual<typeof import("@/lib/chat-window-client")>("@/lib/chat-window-client");
  return { ...actual, promoteChatWindowScope: mocks.promote };
});

// The id the backend hands out for a reservation, and the row it later settles into.
const RESERVED_ID = 31;
const reservedRow: ChatSession = {
  id: RESERVED_ID, agent_id: null, brand: "claude", model: null, account_id: null, effort: null, fast: null,
  project_id: null, adhoc_workdir: null, cli_session_id: "reserved:abc", title: "Brand new",
  created_at: "2026-10-28T10:00:00.000Z", parent_session_id: null,
};
const legacyRow: ChatSession = { ...reservedRow, id: 12, cli_session_id: "cli-1" };
const existing: ChatSession = { ...legacyRow, id: 5, title: "Old chat" };
const approvalModeRef: { current: ApprovalMode } = { current: "ask" };
const onSessionCreated = vi.fn();
const onSessionPersisted = vi.fn();
let root: Root | undefined;
let state: ReturnType<typeof useChatSession> | null;
let streams: { body: Record<string, unknown>; onLine: (line: string) => void; finish: () => void; fail: (error: Error) => void }[];
let messages: WireItem[];
let reserveImpl: (body: Record<string, unknown>) => Promise<ChatSession>;
let finalizeImpl: (id: string, body: { cli_session_id: string }) => Promise<ChatSession>;

type Call = [string, string, string, unknown, ...unknown[]];
const calls = (): Call[] => mocks.apiJson.mock.calls as Call[];
const callsTo = (method: string, path: string | RegExp) => calls().filter((call) =>
  call[1] === method && (typeof path === "string" ? call[2] === path : path.test(call[2])));
const sessionWrites = () => calls().filter((call) => call[1] !== "GET" && String(call[2]).startsWith("/chat/sessions")
  && !String(call[2]).endsWith("/messages"));

function Harness({ sessionId, env, sessions, fork }: { sessionId: number | null; env?: string; sessions: ChatSession[];
  fork?: Parameters<typeof useChatSession>[0]["fork"] }) {
  state = useChatSession({ approvalModeRef, sessionId, draftId: 1, env, sessions, projects: [], fork,
    onSessionCreated, onSessionPersisted, onSessionsChanged: vi.fn() });
  return null;
}
function mount(node: React.ReactNode) {
  const container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  act(() => root?.render(node));
}
const settle = () => act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });
const done = { type: "done", cli_session_id: "cli-1" };
const target = brandTarget("claude");

// Starts a send and waits until its stream is open (or the send ended without one).
async function start(prompt: string, restore = vi.fn(() => true), options?: Parameters<NonNullable<typeof state>["send"]>[4]) {
  let sent!: Promise<unknown>;
  const before = streams.length;
  act(() => { sent = state!.send(prompt, target, null, restore, options); });
  sent.catch(() => undefined);
  await act(async () => { await Promise.race([sent, vi.waitFor(() => expect(streams.length).toBeGreaterThan(before))]).catch(() => undefined); });
  return { sent, restore, stream: streams[streams.length - 1] };
}
async function finish(run: { sent: Promise<unknown>; stream: (typeof streams)[number] }, line: object | null = done) {
  await act(async () => {
    if (line) run.stream.onLine(JSON.stringify(line));
    run.stream.finish();
    await run.sent;
  });
}

beforeEach(() => {
  localStorage.clear();
  resetSessionSlotsForTests();
  mocks.apiJson.mockReset(); mocks.apiStream.mockReset(); mocks.promote.mockReset();
  onSessionCreated.mockReset(); onSessionPersisted.mockReset();
  mocks.promote.mockResolvedValue(undefined);
  streams = []; messages = []; state = null;
  reserveImpl = async () => reservedRow;
  finalizeImpl = async (_id, body) => ({ ...reservedRow, cli_session_id: body.cli_session_id });
  mocks.apiJson.mockImplementation((_service: string, method: string, path: string, body: unknown) => {
    if (method === "GET" && path.endsWith("/messages")) return Promise.resolve([...messages]);
    if (method === "GET" && path.endsWith("/messages/snapshot")) return Promise.resolve({ items: [...messages], count: messages.length, last_id: null });
    if (method === "PATCH" && path.endsWith("/messages")) {
      const patch = body as { from_seq: number; items: WireItem[] };
      messages = [...messages.slice(0, patch.from_seq), ...patch.items];
      return Promise.resolve({ count: messages.length, last_id: messages.length || null });
    }
    if (method === "POST" && path === "/chat/sessions/reserve") return reserveImpl(body as Record<string, unknown>);
    const finalize = /^\/chat\/sessions\/(\d+)\/finalize$/.exec(path);
    if (method === "POST" && finalize) return finalizeImpl(finalize[1], body as { cli_session_id: string });
    if (method === "DELETE" && /^\/chat\/sessions\/\d+$/.test(path)) return Promise.resolve({ status: "deleted" });
    if (method === "POST" && path === "/chat/sessions") return Promise.resolve(legacyRow);
    if (method === "POST" && path.includes("/ack")) return Promise.resolve(undefined);
    return Promise.reject(new Error(`Unexpected request: ${method} ${path}`));
  });
  mocks.apiStream.mockImplementation((_service: string, _method: string, _path: string, body: unknown, onLine: (line: string) => void) => {
    let finish!: () => void;
    let fail!: (error: Error) => void;
    const finished = new Promise<void>((resolve, reject) => { finish = resolve; fail = reject; });
    streams.push({ body: body as Record<string, unknown>, onLine, finish, fail });
    return { done: finished, cancel: vi.fn(async () => undefined) };
  });
});
afterEach(async () => {
  vi.useRealTimers();
  if (root) await act(async () => root?.unmount());
  root = undefined;
  document.body.innerHTML = "";
});

describe("first turn of a new chat: reservation", () => {
  it("names the conversation on the very first request", async () => {
    mount(<Harness sessionId={null} sessions={[]} />);
    await settle();
    const run = await start("Brand new");
    expect(run.stream.body.conversation_id).toBe(`chat-${RESERVED_ID}`);
    expect(typeof run.stream.body.client_message_id).toBe("string");
    await finish(run);
  });

  it("reserves with the draft's target and title but no cli_session_id, before the stream opens", async () => {
    mount(<Harness sessionId={null} sessions={[]} />);
    await settle();
    const run = await start("Brand new");
    const [reserve] = callsTo("POST", "/chat/sessions/reserve");
    expect(reserve[3]).toMatchObject({ brand: "claude", title: "Brand new", approval_mode: "ask", project_id: null });
    expect(reserve[3]).not.toHaveProperty("cli_session_id");
    expect(mocks.apiJson.mock.invocationCallOrder[mocks.apiJson.mock.calls.indexOf(reserve)])
      .toBeLessThan(mocks.apiStream.mock.invocationCallOrder[0]);
    await finish(run);
  });

  it("settles the reservation instead of creating a second session, keeping the id, tab and scope", async () => {
    mount(<Harness sessionId={null} sessions={[]} />);
    await settle();
    const run = await start("Brand new");
    await finish(run);
    expect(callsTo("POST", "/chat/sessions")).toHaveLength(0);
    const finalize = callsTo("POST", `/chat/sessions/${RESERVED_ID}/finalize`);
    expect(finalize).toHaveLength(1);
    expect(finalize[0][3]).toEqual({ cli_session_id: "cli-1" });
    expect(callsTo("DELETE", /.*/)).toHaveLength(0);
    // The draft becomes that same session: scope promoted, workspace told, transcript written under its id.
    expect(mocks.promote).toHaveBeenCalledWith("draft:1", `session:${RESERVED_ID}`);
    expect(onSessionPersisted).toHaveBeenCalledTimes(1);
    expect(onSessionPersisted.mock.calls[0][0]).toMatchObject({ id: RESERVED_ID, cli_session_id: "cli-1" });
    expect(callsTo("PATCH", `/chat/sessions/${RESERVED_ID}/messages`).length).toBeGreaterThan(0);
    expect(messages.find((item) => item.kind === "user")?.id).toBe(run.stream.body.client_message_id);
  });

  it("settles a bridged turn that moved to another account with the last session id (H3.2d)", async () => {
    mount(<Harness sessionId={null} sessions={[]} />);
    await settle();
    const run = await start("Brand new");
    // The first account announced its session and hit its limit before any content; the turn went on on the
    // second account's own session.
    await act(async () => {
      run.stream.onLine(JSON.stringify({ seq: 1, type: "session", cli_session_id: "cli-first" }));
      run.stream.onLine(JSON.stringify({ seq: 2, type: "account_switch", message: "Hesap değişti: claude-a → claude-b (hız sınırı)",
        from_account: "claude-a", to_account: "claude-b", error_class: "rate_limited" }));
      run.stream.onLine(JSON.stringify({ seq: 3, type: "session", cli_session_id: "cli-second" }));
      run.stream.onLine(JSON.stringify({ seq: 4, type: "text", delta: "tamam" }));
    });
    await finish(run, { seq: 5, type: "done", cli_session_id: "cli-second" });
    expect(callsTo("POST", `/chat/sessions/${RESERVED_ID}/finalize`).map((call) => call[3])).toEqual([{ cli_session_id: "cli-second" }]);
    expect(messages.some((item) => item.kind === "fast_warning")).toBe(true);
    expect(state!.items.find((item) => item.kind === "fast_warning")).toMatchObject({ fromAccount: "claude-a", toAccount: "claude-b",
      errorClass: "rate_limited" });
  });

  it("still applies an approval mode picked while the turn ran", async () => {
    mount(<Harness sessionId={null} sessions={[]} />);
    await settle();
    const run = await start("Brand new");
    approvalModeRef.current = "full_auto";
    try { await finish(run); } finally { approvalModeRef.current = "ask"; }
    expect(callsTo("PATCH", `/chat/sessions/${RESERVED_ID}`).map((call) => call[3])).toEqual([{ approval_mode: "full_auto" }]);
  });

  it("carries the fork parent into the reservation", async () => {
    const fork = { parentSessionId: 5, items: [], prompt: "Edited", autoSend: false };
    mount(<Harness sessionId={null} sessions={[existing]} fork={fork} />);
    await settle();
    const run = await start("Edited");
    expect(callsTo("POST", "/chat/sessions/reserve")[0][3]).toMatchObject({ parent_session_id: 5 });
    await finish(run);
  });

  it("on a saved server reserves there and names the conversation by that server's own id", async () => {
    reserveImpl = async () => reservedRow;
    mount(<Harness sessionId={null} env="srv1" sessions={[]} />);
    await settle();
    const run = await start("Brand new");
    expect(callsTo("POST", "/chat/sessions/reserve")[0].slice(4)).toEqual([expect.any(Number), undefined, "srv1"]);
    expect(run.stream.body.conversation_id).toBe(`chat-${RESERVED_ID}`);
    await finish(run);
    const shell = encodeSessionId("srv1", RESERVED_ID);
    expect(callsTo("POST", `/chat/sessions/${shell}/finalize`)).toHaveLength(1);
    expect(onSessionPersisted.mock.calls[0][0].id).toBe(shell);
    expect(mocks.promote).toHaveBeenCalledWith("draft:1", `session:${shell}`);
  });
});

describe("first turn: reservation fails or is slow", () => {
  it("falls back to the old behaviour when the reservation is refused: no identity, no new error, session made at the end", async () => {
    reserveImpl = async () => { throw new Error("404 Not Found"); };
    mount(<Harness sessionId={null} sessions={[]} />);
    await settle();
    const run = await start("Brand new");
    expect(run.stream.body).not.toHaveProperty("conversation_id");
    expect(run.stream.body).not.toHaveProperty("client_message_id");
    await finish(run);
    expect(callsTo("POST", "/chat/sessions")).toHaveLength(1);
    expect(callsTo("POST", /finalize/)).toHaveLength(0);
    expect(callsTo("DELETE", /.*/)).toHaveLength(0);
    expect(state!.persistError).toBeNull();
    expect(onSessionPersisted).toHaveBeenCalledWith(legacyRow);
  });

  it("does not wait for a slow reservation: the stream goes out without identity and the late row is dropped", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    let late!: (row: ChatSession) => void;
    reserveImpl = () => new Promise<ChatSession>((resolve) => { late = resolve; });
    mount(<Harness sessionId={null} sessions={[]} />);
    await act(async () => { await vi.advanceTimersByTimeAsync(0); });
    let sent!: Promise<unknown>;
    act(() => { sent = state!.send("Brand new", target, null, () => true); });
    expect(streams).toHaveLength(0);
    await act(async () => { await vi.advanceTimersByTimeAsync(5000); });
    expect(streams).toHaveLength(1);
    expect(streams[0].body).not.toHaveProperty("conversation_id");
    await act(async () => { late(reservedRow); await vi.advanceTimersByTimeAsync(0); });
    expect(callsTo("DELETE", `/chat/sessions/${RESERVED_ID}`)).toHaveLength(1);
    await act(async () => {
      streams[0].onLine(JSON.stringify(done));
      streams[0].finish();
      await sent;
    });
    expect(callsTo("POST", "/chat/sessions")).toHaveLength(1);
    expect(callsTo("POST", /finalize/)).toHaveLength(0);
  });

  it("when settling fails it creates the session the old way and drops the reservation", async () => {
    finalizeImpl = async () => { throw new Error("network down"); };
    mount(<Harness sessionId={null} sessions={[]} />);
    await settle();
    const run = await start("Brand new");
    await finish(run);
    expect(callsTo("POST", "/chat/sessions")).toHaveLength(1);
    expect(callsTo("DELETE", `/chat/sessions/${RESERVED_ID}`)).toHaveLength(1);
    expect(onSessionPersisted).toHaveBeenCalledWith(legacyRow);
    expect(state!.persistError).toBeNull();
  });
});

describe("first turn: nothing may be left behind", () => {
  it("a stream that ends with no result and no provider id removes the reservation and gives the prompt back", async () => {
    mount(<Harness sessionId={null} sessions={[]} />);
    await settle();
    const run = await start("Brand new");
    await finish(run, null);
    expect(run.restore).toHaveBeenCalled();
    expect(callsTo("DELETE", `/chat/sessions/${RESERVED_ID}`)).toHaveLength(1);
    expect(callsTo("POST", "/chat/sessions")).toHaveLength(0);
    expect(callsTo("POST", /finalize/)).toHaveLength(0);
  });

  it("a request that cannot even open removes the reservation and still throws as before", async () => {
    mocks.apiStream.mockImplementation(() => { throw new Error("gateway unreachable"); });
    mount(<Harness sessionId={null} sessions={[]} />);
    await settle();
    let error: unknown;
    await act(async () => { await state!.send("Brand new", target, null, () => true).catch((e: unknown) => { error = e; }); });
    expect(String(error)).toContain("gateway unreachable");
    expect(callsTo("DELETE", `/chat/sessions/${RESERVED_ID}`)).toHaveLength(1);
  });

  it("a send that is dropped while the reservation is in flight does not leave it behind", async () => {
    let resolveReserve!: (row: ChatSession) => void;
    reserveImpl = () => new Promise<ChatSession>((resolve) => { resolveReserve = resolve; });
    mount(<Harness sessionId={null} sessions={[]} />);
    await settle();
    let sent!: Promise<unknown>;
    act(() => { sent = state!.send("Brand new", target, null, () => true); });
    await vi.waitFor(() => expect(resolveReserve).toBeDefined());
    await act(async () => { root?.render(<Harness sessionId={null} sessions={[]} key="other" />); });
    await act(async () => { resolveReserve(reservedRow); await sent; });
    if (streams.length === 0) expect(callsTo("DELETE", `/chat/sessions/${RESERVED_ID}`)).toHaveLength(1);
  });

  it("a failed reservation delete is not an error the user sees", async () => {
    const base = mocks.apiJson.getMockImplementation()!;
    mocks.apiJson.mockImplementation((service: string, method: string, path: string, ...rest: unknown[]) =>
      method === "DELETE" ? Promise.reject(new Error("offline")) : base(service, method, path, ...rest));
    mount(<Harness sessionId={null} sessions={[]} />);
    await settle();
    const run = await start("Brand new");
    await finish(run, null);
    expect(state!.persistError).toBeNull();
  });
});

describe("first turn: exactly one session", () => {
  it("sending twice at once reserves once and opens one stream", async () => {
    mount(<Harness sessionId={null} sessions={[]} />);
    await settle();
    let first!: Promise<unknown>; let second!: Promise<unknown>;
    act(() => {
      first = state!.send("Brand new", target, null, () => true);
      second = state!.send("Brand new", target, null, () => true);
    });
    await act(async () => { await vi.waitFor(() => expect(streams).toHaveLength(1)); });
    await act(async () => {
      streams[0].onLine(JSON.stringify(done));
      streams[0].finish();
      await Promise.all([first, second]);
    });
    expect(callsTo("POST", "/chat/sessions/reserve")).toHaveLength(1);
    expect(streams).toHaveLength(1);
    expect(callsTo("POST", /finalize/)).toHaveLength(1);
    expect(callsTo("POST", "/chat/sessions")).toHaveLength(0);
  });

  it("a retry after a failed first send makes one session in the end", async () => {
    mount(<Harness sessionId={null} sessions={[]} />);
    await settle();
    const failed = await start("Brand new");
    await finish(failed, null);
    const retried = await start("Brand new");
    await finish(retried);
    expect(callsTo("POST", /finalize/)).toHaveLength(1);
    expect(callsTo("POST", "/chat/sessions")).toHaveLength(0);
    const kept = callsTo("POST", "/chat/sessions/reserve").length - callsTo("DELETE", /.*/).length;
    expect(kept).toBe(1);
  });
});

describe("no reservation where there is nothing to send", () => {
  it("an untouched draft makes no backend session call", async () => {
    mount(<Harness sessionId={null} sessions={[]} />);
    await settle();
    expect(sessionWrites()).toEqual([]);
  });

  it("a blank message does not reserve", async () => {
    mount(<Harness sessionId={null} sessions={[]} />);
    await settle();
    const restore = vi.fn(() => true);
    await act(async () => { await state!.send("   ", target, null, restore); });
    expect(restore).toHaveBeenCalled();
    expect(sessionWrites()).toEqual([]);
    expect(streams).toHaveLength(0);
  });

  it("an existing chat never reserves, and its turns carry its own id", async () => {
    mount(<Harness sessionId={existing.id} sessions={[existing]} />);
    await settle();
    const run = await start("Next");
    expect(run.stream.body.conversation_id).toBe("chat-5");
    await finish(run);
    expect(sessionWrites()).toEqual([]);
  });
});
