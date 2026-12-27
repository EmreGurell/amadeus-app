// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { useChatSession } from "@/hooks/use-chat-session";
import { brandTarget } from "@/components/app/model-picker";
import { ApiError, type ChatSession } from "@/lib/api";
import { getManagedChatTurn, finishChatTurn } from "@/lib/chat-turn-manager";
import { toWire, type WireItem } from "@/lib/transcript";

const mocks = vi.hoisted(() => ({ apiJson: vi.fn(), apiStream: vi.fn() }));
vi.mock("@/lib/api", async () => {
  const actual = await vi.importActual<typeof import("@/lib/api")>("@/lib/api");
  return { ...actual, apiJson: mocks.apiJson, apiStream: mocks.apiStream };
});

type HookState = ReturnType<typeof useChatSession>;
type PendingStream = {
  onLine: (line: string) => void;
  onHeaders: (id: string | null) => void;
  finish: () => void;
  fail: (error: Error) => void;
  cancel: ReturnType<typeof vi.fn>;
};
type StoredChat = { items: WireItem[]; lastId: number | null };

const sessions: ChatSession[] = [401, 402].map((id) => ({
  id, agent_id: null, brand: "claude", model: null, account_id: null, effort: null,
  fast: null, project_id: null, adhoc_workdir: null, cli_session_id: `cli-${id}`,
  title: "Saved chat", created_at: "2026-10-16T00:00:00.000Z", parent_session_id: null,
}));
const onSessionCreated = vi.fn();
const onSessionsChanged = vi.fn();
let root: Root | undefined;
let state: HookState;
let streams: PendingStream[];
let stored: Map<number, StoredChat>;

function Harness({ sessionId }: { sessionId: number | null }) {
  state = useChatSession({ sessionId, draftId: 1, sessions, projects: [], onSessionCreated, onSessionPersisted: onSessionCreated, onSessionsChanged });
  return null;
}

async function select(sessionId: number | null) {
  if (!root) {
    const container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
  }
  await act(async () => root!.render(<Harness sessionId={sessionId} />));
  expect(state.loading).toBe(false);
}

// A new chat's first stream opens once its session reservation has been answered or refused.
async function beginSend() {
  const restorePrompt = vi.fn(() => true);
  let sent!: ReturnType<HookState["send"]>;
  const opened = streams.length;
  act(() => { sent = state.send("New prompt", brandTarget("claude"), null, restorePrompt); });
  await act(async () => { await vi.waitFor(() => expect(streams.length).toBeGreaterThan(opened)).catch(() => undefined); });
  const stream = streams.at(-1)!;
  expect(stream).toBeDefined();
  return { sent, stream, restorePrompt };
}

function text(stream: PendingStream, delta = "partial answer") {
  act(() => stream.onLine(JSON.stringify({ type: "text", delta })));
}

function messageWrites() {
  return mocks.apiJson.mock.calls.filter((call) => call[1] === "PATCH" && call[2].endsWith("/messages"));
}

beforeEach(() => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  mocks.apiJson.mockReset();
  mocks.apiStream.mockReset();
  streams = [];
  stored = new Map(sessions.map(({ id }) => [id, {
    items: toWire([
      { id: `prior-user-${id}`, kind: "user", text: "Prior prompt" },
      { id: `prior-answer-${id}`, kind: "text", text: `Prior answer ${id}` },
    ]), lastId: 2,
  }]));
  mocks.apiJson.mockImplementation((_service: string, method: string, path: string, body: unknown) => {
    const match = /^\/chat\/sessions\/(\d+)\/messages(\/snapshot)?$/.exec(path);
    if (_service === "gateway" && method === "POST" && /\/(cancel|ack)$/.test(path)) return Promise.resolve();
    if (!match) throw new Error(`Unexpected request: ${method} ${path}`);
    const chat = stored.get(Number(match[1]))!;
    if (method === "GET") return Promise.resolve(match[2]
      ? { items: structuredClone(chat.items), count: chat.items.length, last_id: chat.lastId }
      : structuredClone(chat.items));
    if (method === "PATCH") {
      const patch = body as { from_seq: number; expected_count: number; expected_last_id: number | null; items: WireItem[] };
      if (patch.expected_count !== chat.items.length || patch.expected_last_id !== chat.lastId) {
        return Promise.reject(new ApiError(409, "conflict"));
      }
      chat.items = [...chat.items.slice(0, patch.from_seq), ...structuredClone(patch.items)];
      chat.lastId = (chat.lastId ?? 0) + patch.items.length;
      return Promise.resolve({ count: chat.items.length, last_id: chat.lastId });
    }
    throw new Error(`Unexpected request: ${method} ${path}`);
  });
  mocks.apiStream.mockImplementation((_service: string, _method: string, _path: string, _body: unknown,
    onLine: (line: string) => void, onHeaders: (id: string | null) => void = () => undefined) => {
    let finish!: () => void;
    let fail!: (error: Error) => void;
    const done = new Promise<void>((resolve, reject) => { finish = resolve; fail = reject; });
    const cancel = vi.fn(async () => undefined);
    streams.push({ onLine, onHeaders, finish, fail, cancel });
    return { done, cancel };
  });
});

afterEach(async () => {
  if (root) await act(async () => root!.unmount());
  root = undefined;
  for (const key of ["session:401", "session:402", "draft:1"]) {
    const turn = getManagedChatTurn(key);
    if (turn && !turn.sending) { turn.persistError = null; finishChatTurn(turn); }
  }
  document.body.innerHTML = "";
});

it.each(["read error", "EOF"])("saves the partial answer on %s and shows it after reopening", async (ending) => {
  await select(401);
  const { sent, stream } = await beginSend();
  text(stream);
  expect(state.items).toContainEqual(expect.objectContaining({ kind: "text", text: "partial answer" }));
  await act(async () => {
    if (ending === "read error") stream.fail(new Error("Transport read failed"));
    else stream.finish();
    expect(await sent).toEqual({ ok: false });
  });

  expect(messageWrites()).toHaveLength(1);
  expect(messageWrites()[0][3]).toMatchObject({ items: expect.arrayContaining([
    expect.objectContaining({ kind: "text", text: "partial answer" }),
    expect.objectContaining({ kind: "error", text: ending === "read error"
      ? "Transport read failed" : "Yanıt tamamlanmadan akış kapandı." }),
  ]) });
  const savedItems = toWire(state.items);
  expect(stored.get(401)!.items).toEqual(savedItems);
  await select(402);
  expect(state.items.some((item) => item.text === "partial answer")).toBe(false);
  await select(401);
  expect(toWire(state.items)).toEqual(savedItems);
  expect(state.items).toContainEqual(expect.objectContaining({ kind: "text", text: "partial answer" }));
  expect(state.persistError).toBeNull();
});

it("keeps Stop persistence and does not restore the prompt when cancellation rejects", async () => {
  await select(401);
  const { sent, stream, restorePrompt } = await beginSend();
  text(stream);
  stream.onHeaders("stop-turn");
  act(() => state.stop());
  await act(async () => {
    stream.fail(new Error("Cancelled read"));
    await Promise.resolve();
    streams.at(-1)!.finish();
    expect(await sent).toEqual({ ok: false });
  });

  expect(stream.cancel).not.toHaveBeenCalled();
  expect(mocks.apiJson).toHaveBeenCalledWith("gateway", "POST", "/v1/chat/turns/stop-turn/cancel");
  expect(restorePrompt).not.toHaveBeenCalled();
  expect(messageWrites()).toHaveLength(1);
  expect(stored.get(401)!.items).toEqual(toWire(state.items));
  expect(state.items).toContainEqual(expect.objectContaining({ kind: "user", text: "New prompt" }));
  expect(state.items).toContainEqual(expect.objectContaining({ kind: "stopped", text: "Durduruldu" }));
  expect(state.items.some((item) => item.kind === "error")).toBe(false);
  expect(state.sending).toBe(false);
  expect(state.stopping).toBe(false);
  await select(402);
  await select(401);
  expect(state.items).toContainEqual(expect.objectContaining({ kind: "text", text: "partial answer" }));
});

it("does not turn the gateway's cancellation echo after Stop into an error item", async () => {
  await select(401);
  const { sent, stream } = await beginSend();
  text(stream);
  stream.onHeaders("stop-echo");
  act(() => state.stop());
  act(() => stream.onLine(JSON.stringify({ type: "error", message: "context canceled" })));
  await act(async () => {
    stream.fail(new Error("Cancelled read"));
    await Promise.resolve();
    streams.at(-1)!.finish();
    await sent;
  });
  expect(state.items.some((item) => item.kind === "error")).toBe(false);
  expect(state.items).toContainEqual(expect.objectContaining({ kind: "stopped" }));
});

it("reports a persistence failure after receiving a partial answer and a read error", async () => {
  await select(401);
  const original = mocks.apiJson.getMockImplementation()!;
  mocks.apiJson.mockImplementation((service, method, path, body) => method === "PATCH"
    ? Promise.reject(new Error("Message save failed")) : original(service, method, path, body));
  const { sent, stream } = await beginSend();
  text(stream);
  await act(async () => {
    stream.fail(new Error("Transport read failed"));
    expect(await sent).toEqual({ ok: false, persistenceFailed: true });
  });
  expect(state.persistError).toContain("Message save failed");
  expect(state.items).toContainEqual(expect.objectContaining({ kind: "text", text: "partial answer" }));
  expect(stored.get(401)!.items).toHaveLength(2);
});

it("restores a prompt with nothing received without duplicating the saved user history", async () => {
  await select(401);
  const previous = structuredClone(stored.get(401)!.items);
  const { sent, stream, restorePrompt } = await beginSend();
  await act(async () => {
    stream.fail(new Error("Transport read failed"));
    expect(await sent).toEqual({ ok: false });
  });
  expect(restorePrompt).toHaveBeenCalledTimes(1);
  expect(state.items.some((item) => item.text === "New prompt")).toBe(false);
  expect(stored.get(401)!.items.slice(0, previous.length)).toEqual(previous);
  expect(stored.get(401)!.items.filter((item) => item.kind === "user")).toEqual([previous[0]]);
});

it("persists a background stream error without changing the selected chat", async () => {
  await select(401);
  const { sent, stream, restorePrompt } = await beginSend();
  text(stream);
  await select(402);
  const current = toWire(state.items);
  const writes = messageWrites().length;
  await act(async () => {
    stream.onLine(JSON.stringify({ type: "text", delta: "stale text" }));
    stream.fail(new Error("Stale read failed"));
    expect(await sent).toEqual({ ok: false });
  });
  expect(toWire(state.items)).toEqual(current);
  expect(restorePrompt).not.toHaveBeenCalled();
  expect(messageWrites()).toHaveLength(writes + 1);
  expect(stored.get(401)!.items).toEqual(expect.arrayContaining([
    expect.objectContaining({ kind: "text", text: "partial answerstale text" }),
    expect.objectContaining({ kind: "error", text: "Stale read failed" }),
  ]));
  expect(state.persistError).toBeNull();
});

it("restores an unanswered draft without creating a session or saving messages", async () => {
  await select(null);
  const { sent, stream, restorePrompt } = await beginSend();
  await act(async () => {
    stream.fail(new Error("Transport read failed"));
    expect(await sent).toEqual({ ok: false });
  });
  expect(restorePrompt).toHaveBeenCalledTimes(1);
  expect(state.items.some((item) => item.kind === "user")).toBe(false);
  // Only the (refused) reservation attempt: no session is created and no message is saved.
  expect(mocks.apiJson.mock.calls.filter((call) => call[2] !== "/chat/sessions/reserve")).toEqual([]);
});

it("still saves a completed response if the transport rejects after done", async () => {
  await select(401);
  const { sent, stream, restorePrompt } = await beginSend();
  text(stream, "complete answer");
  await act(async () => {
    stream.onLine(JSON.stringify({ type: "done", cli_session_id: "cli-401" }));
    stream.fail(new Error("Read failed after done"));
    expect(await sent).toEqual({ ok: true });
  });
  expect(restorePrompt).not.toHaveBeenCalled();
  expect(messageWrites()).toHaveLength(1);
  expect(stored.get(401)!.items).toEqual(toWire(state.items));
  expect(state.items.some((item) => item.kind === "error")).toBe(false);
});


it("switches away mid-stream, saves completion once in the background, and acks after saving", async () => {
  await select(401);
  const { sent, stream, restorePrompt } = await beginSend();
  stream.onHeaders("background-turn");
  text(stream, "first ");
  await select(402);
  const other = toWire(state.items);
  expect(stream.cancel).not.toHaveBeenCalled();
  await act(async () => {
    stream.onLine(JSON.stringify({ type: "text", seq: 2, delta: "second" }));
    stream.onLine(JSON.stringify({ type: "done", seq: 3 }));
    stream.finish();
    expect(await sent).toEqual({ ok: true });
  });
  expect(toWire(state.items)).toEqual(other);
  expect(restorePrompt).not.toHaveBeenCalled();
  expect(messageWrites()).toHaveLength(1);
  const calls = mocks.apiJson.mock.calls;
  expect(calls.findIndex((call) => call[2] === "/v1/chat/turns/background-turn/ack"))
    .toBeGreaterThan(calls.findIndex((call) => call[1] === "PATCH"));
  await select(401);
  expect(state.sending).toBe(false);
  expect(state.items).toContainEqual(expect.objectContaining({ kind: "text", text: "first second" }));
  expect(messageWrites()).toHaveLength(1);
});

it("reattaches the live transcript and approval state on return, then shows the final result", async () => {
  await select(401);
  const { sent, stream } = await beginSend();
  text(stream, "live");
  await select(402);
  act(() => stream.onLine(JSON.stringify({ type: "approval_request", approval_id: "approval-live", tool: "write" })));
  await select(401);
  expect(state.sending).toBe(true);
  expect(state.stopping).toBe(false);
  expect(state.items).toContainEqual(expect.objectContaining({ text: "live" }));
  expect(state.items).toContainEqual(expect.objectContaining({ kind: "approval", approvalId: "approval-live" }));
  expect(mocks.apiStream).toHaveBeenCalledTimes(1);
  await act(async () => {
    stream.onLine(JSON.stringify({ type: "done" }));
    stream.finish();
    await sent;
  });
  expect(state.sending).toBe(false);
  expect(messageWrites()).toHaveLength(1);
});

it("keeps consuming and saving after unmount and can attach from a new hook", async () => {
  await select(401);
  const { sent, stream } = await beginSend();
  text(stream, "before ");
  await act(async () => root!.unmount());
  root = undefined;
  expect(stream.cancel).not.toHaveBeenCalled();
  act(() => stream.onLine(JSON.stringify({ type: "text", delta: "unmounted" })));
  await select(401);
  expect(state.sending).toBe(true);
  expect(state.items).toContainEqual(expect.objectContaining({ text: "before unmounted" }));
  await act(async () => {
    stream.onLine(JSON.stringify({ type: "done" }));
    stream.finish();
    await sent;
  });
  expect(messageWrites()).toHaveLength(1);
  expect(state.sending).toBe(false);
});

it("replays only after the last seq on a broken subscription and deduplicates replay", async () => {
  await select(401);
  const { sent, stream } = await beginSend();
  stream.onHeaders("replay-turn");
  act(() => stream.onLine(JSON.stringify({ type: "text", seq: 1, delta: "first " })));
  await act(async () => { stream.fail(new Error("connection lost")); });
  expect(mocks.apiStream).toHaveBeenLastCalledWith("gateway", "GET",
    "/v1/chat/turns/replay-turn/events?after=1", null, expect.any(Function), expect.any(Function));
  const replay = streams.at(-1)!;
  await act(async () => {
    replay.onHeaders("replay-turn");
    replay.onLine(JSON.stringify({ type: "text", seq: 1, delta: "first " }));
    replay.onLine(JSON.stringify({ type: "text", seq: 2, delta: "second" }));
    replay.onLine(JSON.stringify({ type: "done", seq: 3 }));
    replay.finish();
    expect(await sent).toEqual({ ok: true });
  });
  expect(state.items).toContainEqual(expect.objectContaining({ kind: "text", text: "first second", id: "turn:replay-turn:1" }));
  expect(messageWrites()).toHaveLength(1);
  expect(mocks.apiJson.mock.calls.filter((call) => call[2].endsWith("/ack"))).toHaveLength(1);
});

it("waits for a pending final save on return and never flashes the old history", async () => {
  await select(401);
  const original = mocks.apiJson.getMockImplementation()!;
  let release!: () => void;
  const barrier = new Promise<void>((resolve) => { release = resolve; });
  mocks.apiJson.mockImplementation(async (service, method, path, body) => {
    if (method === "PATCH") await barrier;
    return original(service, method, path, body);
  });
  const { sent, stream } = await beginSend();
  text(stream, "final pending save");
  await select(402);
  await act(async () => {
    stream.onLine(JSON.stringify({ type: "done" }));
    stream.finish();
  });
  await select(401);
  expect(state.saving).toBe(true);
  expect(state.items).toContainEqual(expect.objectContaining({ text: "final pending save" }));
  await act(async () => { release(); await sent; });
  expect(state.saving).toBe(false);
  expect(messageWrites()).toHaveLength(1);
});

it("reports a rejected save by its status and short reason, never the raw response body", async () => {
  await select(401);
  const original = mocks.apiJson.getMockImplementation()!;
  mocks.apiJson.mockImplementation((service, method, path, body) => method === "PATCH"
    ? Promise.reject(new ApiError(500, JSON.stringify({ message: "Kayıt reddedildi", token: "sk-secret", path: "/Users/x/y" })))
    : original(service, method, path, body));
  const { sent, stream } = await beginSend();
  text(stream);
  await act(async () => {
    stream.fail(new Error("Transport read failed"));
    expect(await sent).toEqual({ ok: false, persistenceFailed: true });
  });
  expect(state.persistError).toBe("HTTP 500: Kayıt reddedildi");
});

const secretBody = JSON.stringify({ message: "Akış reddedildi", token: "sk-secret", path: "/Users/x/y" });

function expectSafeSummary(text: string | undefined) {
  expect(text).toContain("HTTP 500");
  expect(text).toContain("Akış reddedildi");
  expect(text).not.toContain("sk-secret");
  expect(text).not.toContain("/Users/x/y");
}

// The native stream rejects with its own "HTTP <status>: <body>" text; an ApiError carries the same body.
it.each([
  ["the native stream's HTTP failure text", () => `HTTP 500: ${secretBody}`],
  ["an API error", () => new ApiError(500, secretBody)],
])("writes only a safe summary of %s into the transcript and the saved messages", async (_name, failure) => {
  const warn = vi.spyOn(console, "warn").mockImplementation(() => undefined);
  try {
    await select(401);
    const { sent, stream } = await beginSend();
    text(stream);
    await act(async () => {
      stream.fail(failure() as Error);
      expect(await sent).toEqual({ ok: false });
    });
    expectSafeSummary(state.items.find((item) => item.kind === "error")?.text);
    expect(messageWrites()).toHaveLength(1);
    expectSafeSummary(JSON.stringify(messageWrites()[0][3]));
    expect(warn.mock.calls.some((call) => String(call[1]).includes("sk-secret"))).toBe(true);
  } finally { warn.mockRestore(); }
});

it("writes only a safe summary of an error the turn itself threw into the transcript", async () => {
  const warn = vi.spyOn(console, "warn").mockImplementation(() => undefined);
  try {
    await select(401);
    // Anything thrown outside the save step reaches the turn's last catch; restoring the prompt is one such step.
    const restorePrompt = vi.fn(() => true);
    restorePrompt.mockImplementationOnce(() => { throw new ApiError(500, secretBody); });
    let sent!: ReturnType<HookState["send"]>;
    act(() => { sent = state.send("New prompt", brandTarget("claude"), null, restorePrompt); });
    await act(async () => { await vi.waitFor(() => expect(streams).toHaveLength(1)); });
    await act(async () => {
      streams[0].finish();
      expect(await sent).toEqual({ ok: false });
    });
    expect(restorePrompt).toHaveBeenCalledTimes(2);
    expectSafeSummary(state.items.find((item) => item.kind === "error" && item.text?.startsWith("HTTP"))?.text);
    expect(warn.mock.calls.some((call) => call[1] instanceof ApiError)).toBe(true);
  } finally { warn.mockRestore(); }
});

it("shows only a safe summary when the chat history cannot be loaded", async () => {
  const warn = vi.spyOn(console, "warn").mockImplementation(() => undefined);
  try {
    const original = mocks.apiJson.getMockImplementation()!;
    mocks.apiJson.mockImplementation((service, method, path, body) => method === "GET" && path.includes("/401/")
      ? Promise.reject(new ApiError(500, secretBody)) : original(service, method, path, body));
    await select(401);
    expect(state.items).toHaveLength(1);
    expect(state.items[0].kind).toBe("error");
    expectSafeSummary(state.items[0].text);
  } finally { warn.mockRestore(); }
});
it("does not ack a turn whose final transcript could not be saved", async () => {
  await select(401);
  const original = mocks.apiJson.getMockImplementation()!;
  mocks.apiJson.mockImplementation((service, method, path, body) => method === "PATCH"
    ? Promise.reject(new Error("durable write failed")) : original(service, method, path, body));
  const { sent, stream } = await beginSend();
  stream.onHeaders("unsaved-turn");
  text(stream, "unsaved result");
  await select(402);
  await act(async () => {
    stream.onLine(JSON.stringify({ type: "done", seq: 2 }));
    stream.finish();
    expect(await sent).toEqual({ ok: false, persistenceFailed: true });
  });
  expect(mocks.apiJson.mock.calls.some((call) => call[2].endsWith("/ack"))).toBe(false);
  await select(401);
  expect(state.items).toContainEqual(expect.objectContaining({ text: "unsaved result" }));
  expect(state.persistError).toContain("durable write failed");
});


it("keeps errors received after done in the saved transcript", async () => {
  await select(401);
  const { sent, stream } = await beginSend();
  await act(async () => {
    stream.onLine(JSON.stringify({ type: "done" }));
    stream.onLine(JSON.stringify({ type: "error", message: "terminal provider error" }));
    stream.finish();
    expect(await sent).toEqual({ ok: false });
  });
  expect(stored.get(401)!.items).toContainEqual(expect.objectContaining({ kind: "error", text: "terminal provider error" }));
});

it("merges a background 409 without losing remote messages or generated attachments", async () => {
  await select(401);
  const original = mocks.apiJson.getMockImplementation()!;
  let conflicted = false;
  mocks.apiJson.mockImplementation((service, method, path, body) => {
    if (method === "PATCH" && path.endsWith("/messages") && !conflicted) {
      conflicted = true;
      const chat = stored.get(401)!;
      chat.items.push(...toWire([{ id: "remote-message", kind: "text", text: "another client" }]));
      chat.lastId = 3;
      return Promise.reject(new ApiError(409, "conflict"));
    }
    return original(service, method, path, body);
  });
  const { sent, stream } = await beginSend();
  stream.onHeaders("conflict-turn");
  const image = { id: "generated-image", name: "image.png", kind: "image", mime: "image/png", size: 12 };
  await select(402);
  await act(async () => {
    stream.onLine(JSON.stringify({ type: "image_generation", seq: 1, call_id: "image-call", status: "completed", attachment: image }));
    stream.onLine(JSON.stringify({ type: "done", seq: 2 }));
    stream.finish();
    expect(await sent).toEqual({ ok: true });
  });
  expect(conflicted).toBe(true);
  expect(messageWrites()).toHaveLength(2);
  expect(stored.get(401)!.items).toContainEqual(expect.objectContaining({ id: "remote-message" }));
  expect(stored.get(401)!.items).toContainEqual(expect.objectContaining({ kind: "image", attachments: [image] }));
  expect(mocks.apiJson.mock.calls.filter((call) => call[2].endsWith("/ack"))).toHaveLength(1);
});

it("sends Stop exactly once when the header arrives after the button click", async () => {
  await select(401);
  const { sent, stream, restorePrompt } = await beginSend();
  act(() => { state.stop(); state.stop(); });
  expect(state.stopping).toBe(true);
  expect(mocks.apiJson.mock.calls.some((call) => call[2].endsWith("/cancel"))).toBe(false);
  await act(async () => { stream.onHeaders("late-header"); });
  expect(mocks.apiJson.mock.calls.filter((call) => call[2].endsWith("/cancel"))).toHaveLength(1);
  expect(stream.cancel).not.toHaveBeenCalled();
  await select(402);
  await select(401);
  expect(state.stopping).toBe(true);
  await act(async () => {
    stream.onLine(JSON.stringify({ type: "done", seq: 1 }));
    stream.finish();
    expect(await sent).toEqual({ ok: false });
  });
  expect(restorePrompt).not.toHaveBeenCalled();
  expect(state.stopping).toBe(false);
});

it("acks a timed-out turn after error-only replay ends, without adding a closure error", async () => {
  await select(401);
  const { sent, stream } = await beginSend();
  stream.onHeaders("timed-out-turn");
  await act(async () => {
    stream.onLine(JSON.stringify({ type: "session", seq: 1, cli_session_id: "cli-401" }));
    stream.onLine(JSON.stringify({ type: "error", seq: 2, message: "tur zaman aşımına uğradı" }));
    stream.finish();
  });
  expect(mocks.apiStream).toHaveBeenLastCalledWith("gateway", "GET",
    "/v1/chat/turns/timed-out-turn/events?after=2", null, expect.any(Function), expect.any(Function));
  await act(async () => {
    streams.at(-1)!.finish();
    expect(await sent).toEqual({ ok: false });
  });
  expect(state.items.filter((item) => item.kind === "error")).toEqual([
    expect.objectContaining({ text: "tur zaman aşımına uğradı" }),
  ]);
  expect(mocks.apiJson).toHaveBeenCalledWith("gateway", "POST", "/v1/chat/turns/timed-out-turn/ack");
  expect(stored.get(401)!.items).toContainEqual(expect.objectContaining({ kind: "user", text: "New prompt" }));
});

it.each([404, 410])("keeps the prompt and partial transcript when reattach returns HTTP %s", async (status) => {
  await select(401);
  const { sent, stream, restorePrompt } = await beginSend();
  stream.onHeaders(`gone-${status}`);
  act(() => stream.onLine(JSON.stringify({ type: "text", seq: 1, delta: "keep this partial" })));
  await act(async () => { stream.fail(new Error("disconnected")); });
  await act(async () => {
    streams.at(-1)!.fail(new Error(`HTTP ${status}: expired`));
    expect(await sent).toEqual({ ok: false });
  });
  expect(restorePrompt).not.toHaveBeenCalled();
  expect(stored.get(401)!.items).toEqual(expect.arrayContaining([
    expect.objectContaining({ kind: "user", text: "New prompt" }),
    expect.objectContaining({ kind: "text", text: "keep this partial" }),
    expect.objectContaining({ kind: "error", text: `HTTP ${status}` }),
  ]));
  expect(mocks.apiStream).toHaveBeenCalledTimes(2);
  expect(mocks.apiJson.mock.calls.some((call) => call[2].endsWith("/ack"))).toBe(false);
});

it("reconnects more than once with bounded backoff, preserving the seq across failures", async () => {
  vi.useFakeTimers();
  try {
    await select(401);
    const { sent, stream } = await beginSend();
    stream.onHeaders("multi-reconnect");
    act(() => stream.onLine(JSON.stringify({ type: "text", seq: 1, delta: "one " })));
    await act(async () => { stream.fail(new Error("first disconnect")); });
    const replay = streams.at(-1)!;
    act(() => replay.onLine(JSON.stringify({ type: "text", seq: 2, delta: "two " })));
    await act(async () => { replay.fail(new Error("second disconnect")); });
    expect(streams).toHaveLength(2);
    await act(async () => { await vi.advanceTimersByTimeAsync(249); });
    expect(streams).toHaveLength(2);
    await act(async () => { await vi.advanceTimersByTimeAsync(1); });
    expect(mocks.apiStream).toHaveBeenLastCalledWith("gateway", "GET",
      "/v1/chat/turns/multi-reconnect/events?after=2", null, expect.any(Function), expect.any(Function));
    await act(async () => {
      const resumed = streams.at(-1)!;
      resumed.onLine(JSON.stringify({ type: "text", seq: 2, delta: "two " }));
      resumed.onLine(JSON.stringify({ type: "text", seq: 3, delta: "three" }));
      resumed.onLine(JSON.stringify({ type: "done", seq: 4 }));
      resumed.finish();
      expect(await sent).toEqual({ ok: true });
    });
    expect(state.items).toContainEqual(expect.objectContaining({ kind: "text", text: "one two three" }));
    expect(messageWrites()).toHaveLength(1);
  } finally { vi.useRealTimers(); }
});

it.each(["HTTP 503", "connection error", "EOF", "waiting_account -> error", "background HTTP 503"])(
  "M10105 fix round 1 retries an undelivered report once after %s", async (failure) => {
  await select(401);
  const report = { messages: [{ agent_id: "worker", content: "Review finished" }] };
  const options = { kind: "room_update" as const, input: report, roomDeliveredSeq: 17 };
  const restorePrompt = vi.fn(() => true);
  let sent!: ReturnType<HookState["send"]>;
  act(() => { sent = state.send("Worker report", brandTarget("claude"), null, restorePrompt, options); });
  const stream = streams.at(-1)!;
  if (failure === "background HTTP 503") await select(402);
  await act(async () => {
    if (failure === "waiting_account -> error") {
      // Neither a checkpoint nor the saved CLI session confirms provider work.
      stream.onHeaders("waiting-turn");
      stream.onLine(JSON.stringify({ type: "waiting_account", seq: 1 }));
      stream.onLine(JSON.stringify({ type: "error", seq: 2, message: "No account available" }));
      stream.finish();
      await Promise.resolve();
      streams.at(-1)!.finish();
    } else if (failure === "EOF") stream.finish();
    else stream.fail(new Error(failure));
    expect(await sent).toEqual({ ok: false });
  });
  if (failure === "background HTTP 503") {
    expect(restorePrompt).not.toHaveBeenCalled();
    await select(401);
  } else expect(restorePrompt).toHaveBeenCalledTimes(1);
  expect(state.items.filter((item) => item.kind === "room_update")).toHaveLength(0);
  expect(stored.get(401)!.items.filter((item) => item.kind === "room_update")).toHaveLength(0);

  act(() => { sent = state.send("Worker report", brandTarget("claude"), null, restorePrompt, options); });
  const retry = streams.at(-1)!;
  text(retry);
  await act(async () => {
    retry.onLine(JSON.stringify({ type: "done" }));
    retry.finish();
    expect(await sent).toEqual({ ok: true });
  });
  expect(messageWrites()).toHaveLength(2);
  expect(state.items.filter((item) => item.kind === "room_update")).toEqual([
    expect.objectContaining({ input: report }),
  ]);
  await select(402);
  await select(401);
  expect(state.items.filter((item) => item.kind === "room_update")).toHaveLength(1);
  expect(stored.get(401)!.items.filter((item) => item.kind === "room_update")).toHaveLength(1);
});

it.each(["EOF", "done", "Stop"])("M10105 keeps delivered room reports after text, error and %s", async (ending) => {
  await select(401);
  const report = { messages: [{ agent_id: "worker", content: "Review finished" }] };
  const restorePrompt = vi.fn(() => true);
  let sent!: ReturnType<HookState["send"]>;
  act(() => { sent = state.send("Worker report", brandTarget("claude"), null, restorePrompt, {
    kind: "room_update", input: report, roomDeliveredSeq: 17,
  }); });
  const stream = streams.at(-1)!;
  expect(mocks.apiStream.mock.calls.at(-1)![3]).toMatchObject({ room_delivered_seq: 17, room_update: true });
  // The gateway records delivery on this text event, before the provider fails.
  text(stream);
  await act(async () => {
    stream.onLine(JSON.stringify({ type: "error", message: "Provider failed after delivery" }));
    if (ending === "done") stream.onLine(JSON.stringify({ type: "done" }));
    if (ending === "Stop") state.stop();
    stream.finish();
    expect(await sent).toEqual({ ok: false });
  });
  expect(restorePrompt).not.toHaveBeenCalled();
  const card = expect.objectContaining({ kind: "room_update", input: report });
  expect(state.items).toContainEqual(card);
  expect(stored.get(401)!.items).toContainEqual(card);
  expect(state.items.filter((item) => item.kind === "room_update")).toHaveLength(1);
  expect(stored.get(401)!.items.filter((item) => item.kind === "room_update")).toHaveLength(1);
  if (ending !== "Stop") expect(messageWrites()).toHaveLength(1);
  expect(stored.get(401)!.items).toContainEqual(expect.objectContaining({ kind: "error", text: "Provider failed after delivery" }));
  await select(402);
  await select(401);
  expect(state.items).toContainEqual(card);
});

 it("notifies the originating draft once when its first turn completes in the background", async () => {
  onSessionCreated.mockClear();
  const existing = mocks.apiJson.getMockImplementation()!;
  const created = { ...sessions[0], id: 703, cli_session_id: "new-cli", title: "Background draft" };
  stored.set(703, { items: [], lastId: null });
  mocks.apiJson.mockImplementation((...args: any[]) => args[1] === "POST" && args[2] === "/chat/sessions"
    ? Promise.resolve(created) : existing(...args));
  await select(null);
  const { sent, stream } = await beginSend();
  text(stream, "answer");
  await select(402);
  const other = toWire(state.items);
  await act(async () => {
    stream.onLine(JSON.stringify({ type: "done", cli_session_id: "new-cli" }));
    stream.finish();
    expect(await sent).toEqual({ ok: true });
  });
  expect(onSessionCreated).toHaveBeenCalledExactlyOnceWith(created);
  expect(toWire(state.items)).toEqual(other);
  expect(stream.cancel).not.toHaveBeenCalled();
  expect(getManagedChatTurn("draft:1")).toBeUndefined();
  expect(messageWrites()).toHaveLength(1);
  const turn = getManagedChatTurn("session:703");
  if (turn) { turn.persistError = null; finishChatTurn(turn); }
 });

it("dates the turn from the send and keeps that start when the chat is selected again mid-turn", async () => {
  await select(401);
  expect(state.turnStartedAt).toBeNull();
  const before = Date.now();
  const { sent, stream } = await beginSend();
  const startedAt = state.turnStartedAt!;
  expect(startedAt).toBeGreaterThanOrEqual(before);
  expect(getManagedChatTurn("session:401")?.startedAt).toBe(startedAt);
  await select(402);
  expect(state.turnStartedAt).toBeNull();
  await select(401);
  expect(state.waiting).toBe(true);
  expect(state.turnStartedAt).toBe(startedAt);
  await act(async () => {
    stream.onLine(JSON.stringify({ type: "done" }));
    stream.finish();
    await sent;
  });
});

it("H6.1d marks only the automatic room_update hand-over, never a person's message", async () => {
  await select(401);
  let sent!: ReturnType<HookState["send"]>;
  act(() => { sent = state.send("Merhaba", brandTarget("claude"), null, () => true); });
  await vi.waitFor(() => expect(mocks.apiStream).toHaveBeenCalled());
  const person = streams.at(-1)!;
  expect(mocks.apiStream.mock.calls.at(-1)![3]).not.toHaveProperty("room_update");
  await act(async () => {
    text(person);
    person.onLine(JSON.stringify({ type: "done" }));
    person.finish();
    await sent;
  });
  act(() => { void state.send("Worker report", brandTarget("claude"), null, () => true, {
    kind: "room_update", input: { messages: [{ agent_id: "worker", content: "x" }] }, roomDeliveredSeq: 3,
  }); });
  expect(mocks.apiStream.mock.calls.at(-1)![3]).toMatchObject({ room_update: true, room_delivered_seq: 3 });
});
