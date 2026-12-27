// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { COMPACT_BUSY_TEXT, COMPACT_FAILED_TEXT, useChatSession } from "@/hooks/use-chat-session";
import { brandTarget } from "@/components/app/model-picker";
import { ApiError, type ChatSession } from "@/lib/api";
import { getManagedChatTurn, finishChatTurn } from "@/lib/chat-turn-manager";
import { toWire, type WireItem } from "@/lib/transcript";
import { turnWorkingLabel } from "@/lib/turn-working";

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

// 401 and 402: Claude chats with a provider session; 403: never got one; 404: a local model's, kept by no gateway (its id is the desktop's own).
const sessions: ChatSession[] = [401, 402, 403, 404].map((id) => ({
  id, agent_id: null, brand: id === 404 ? "ollama" : "claude", model: null, account_id: null, effort: null,
  fast: null, project_id: null, adhoc_workdir: null, cli_session_id: id === 403 ? null : id === 404 ? "local-ollama-1" : `cli-${id}`,
  title: "Saved chat", created_at: "2026-10-16T00:00:00.000Z", parent_session_id: null,
} as ChatSession));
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
  for (const key of ["session:401", "session:402", "session:403", "session:404", "draft:1"]) {
    const turn = getManagedChatTurn(key);
    if (turn && !turn.sending) { turn.persistError = null; finishChatTurn(turn); }
  }
  document.body.innerHTML = "";
});


async function beginCompact() {
  let sent!: ReturnType<HookState["compact"]>;
  const opened = streams.length;
  act(() => { sent = state.compact(); });
  await act(async () => { await vi.waitFor(() => expect(streams.length).toBeGreaterThan(opened)).catch(() => undefined); });
  return { sent, stream: streams.at(-1)! };
}
const line = (stream: PendingStream, event: Record<string, unknown>) => act(() => stream.onLine(JSON.stringify(event)));
const streamBody = () => mocks.apiStream.mock.calls.at(-1)![3] as Record<string, unknown>;

it("compacts as a turn of its own: compact action, empty prompt, the chat's provider session, no user message", async () => {
  await select(401);
  const before = state.items.map((item) => item.id);
  const { sent, stream } = await beginCompact();
  expect(mocks.apiStream.mock.calls.at(-1)!.slice(1, 3)).toEqual(["POST", "/v1/chat/stream"]);
  expect(streamBody()).toMatchObject({ action: "compact", prompt: "", cli_session_id: "cli-401", brand: "claude",
    skill_ids: [], conversation_id: expect.any(String), client_message_id: expect.any(String) });
  expect(streamBody()).not.toHaveProperty("attachments");
  expect(streamBody()).not.toHaveProperty("plan_mode");
  expect(state.sending).toBe(true);
  expect(state.compacting).toBe(true);
  expect(state.items.map((item) => item.id)).toEqual(before);

  line(stream, { type: "compacting" });
  expect(state.compacting).toBe(true);
  line(stream, { type: "compact", compact_trigger: "manual", pre_tokens: 152000, post_tokens: 31000 });
  line(stream, { type: "done", cost_usd: 0, context_tokens: 31000, context_window: 200000 });
  expect(state.compacting).toBe(false);
  await act(async () => { stream.finish(); expect(await sent).toEqual({ ok: true }); });

  expect(state.items.map((item) => item.kind)).toEqual(["user", "text", "compact", "done"]);
  expect(state.items.some((item) => item.kind === "user" && item.text === "")).toBe(false);
  const saved = stored.get(401)!.items;
  expect(saved.map((item) => item.kind)).toEqual(["user", "text", "compact", "done"]);
  expect(saved[2].input).toMatchObject({ compact_trigger: "manual", pre_tokens: 152000, post_tokens: 31000 });
  expect(saved[3].input).toMatchObject({ context_tokens: 31000, context_window: 200000 });
  expect(state.sending).toBe(false);
});

it("tells the user to wait for the turn when the gateway answers 409, without a transcript entry", async () => {
  await select(401);
  const before = structuredClone(stored.get(401)!.items);
  const items = state.items;
  const { sent, stream } = await beginCompact();
  await act(async () => { stream.fail(new Error("HTTP 409: chat busy"));
    expect(await sent).toEqual({ ok: false, notice: COMPACT_BUSY_TEXT }); });
  expect(COMPACT_BUSY_TEXT).toBe("Tur bitince sıkıştırılabilir");
  expect(state.items).toEqual(items);
  expect(state.items.some((item) => item.kind === "error")).toBe(false);
  expect(stored.get(401)!.items).toEqual(before);
  expect(messageWrites()).toHaveLength(0);
  expect(state.compacting).toBe(false);
  expect(state.sending).toBe(false);
});

it.each([
  ["a network error", (stream: PendingStream) => stream.fail(new Error("fetch failed"))],
  ["a stream that ends without compact or done", (stream: PendingStream) => stream.finish()],
])("reports %s as a passing notice and saves nothing", async (_name, end) => {
  await select(401);
  const before = structuredClone(stored.get(401)!.items);
  const { sent, stream } = await beginCompact();
  line(stream, { type: "waiting_account", message: "Hesap bekleniyor" });
  await act(async () => { end(stream); expect(await sent).toEqual({ ok: false, notice: COMPACT_FAILED_TEXT }); });
  expect(state.items.map((item) => item.kind)).toEqual(["user", "text"]);
  expect(stored.get(401)!.items).toEqual(before);
  expect(messageWrites()).toHaveLength(0);
  expect(state.sending).toBe(false);
});

it("leaves no recovery record behind for a compaction that failed after the gateway started it", async () => {
  await select(401);
  const { sent, stream } = await beginCompact();
  act(() => stream.onHeaders("t-failed"));
  line(stream, { type: "waiting_account", seq: 1, message: "Hesap bekleniyor" });
  expect(localStorage.getItem("amadeus.v2.pendingTurn:t-failed")).not.toBeNull();
  // The client replays the turn; the gateway no longer has it.
  await act(async () => { stream.finish(); await vi.waitFor(() => expect(streams).toHaveLength(2)); });
  await act(async () => { streams[1].fail(new Error("HTTP 404: turn not found"));
    expect(await sent).toEqual({ ok: false, notice: COMPACT_FAILED_TEXT }); });
  expect(localStorage.getItem("amadeus.v2.pendingTurn:t-failed")).toBeNull();
  expect(messageWrites()).toHaveLength(0);
});

it("anchors the turn checkpoint on its own compact item, not the earlier user message", async () => {
  await select(401);
  const { sent, stream } = await beginCompact();
  act(() => stream.onHeaders("t-compact"));
  line(stream, { type: "compacting", seq: 1 });
  line(stream, { type: "compact", seq: 2, compact_trigger: "manual", pre_tokens: 152000, post_tokens: 31000 });
  line(stream, { type: "done", seq: 3, cost_usd: 0 });
  await act(async () => { stream.finish(); expect(await sent).toEqual({ ok: true }); });
  const saved = stored.get(401)!.items;
  expect(saved.map((item) => item.kind)).toEqual(["user", "text", "compact", "done"]);
  expect(saved[2]).toMatchObject({ id: "turn:t-compact:2",
    input: { _amadeusTurn: { id: "t-compact", seq: 3, settled: true } } });
  for (const item of [saved[0], saved[1], saved[3]]) {
    expect((item.input as { _amadeusTurn?: unknown } | undefined)?._amadeusTurn).toBeUndefined();
  }
  // The earlier turn's items were kept as they were: only the compaction was appended.
  for (const call of messageWrites()) expect((call[3] as { from_seq: number }).from_seq).toBeGreaterThanOrEqual(2);
});

it("anchors a compaction stopped before its compact item on its own stopped item", async () => {
  await select(401);
  const { sent, stream } = await beginCompact();
  act(() => stream.onHeaders("t-compact"));
  line(stream, { type: "compacting", seq: 1 });
  await act(async () => { state.stop(); });
  await act(async () => { stream.finish(); await vi.waitFor(() => expect(streams).toHaveLength(2)); });
  await act(async () => { streams[1].finish(); await sent; });
  const saved = stored.get(401)!.items;
  expect(saved.map((item) => item.kind)).toEqual(["user", "text", "stopped"]);
  expect(saved[2].input).toMatchObject({ _amadeusTurn: { id: "t-compact", seq: 1 } });
  for (const item of saved.slice(0, 2)) {
    expect((item.input as { _amadeusTurn?: unknown } | undefined)?._amadeusTurn).toBeUndefined();
  }
  for (const call of messageWrites()) expect((call[3] as { from_seq: number }).from_seq).toBeGreaterThanOrEqual(2);
});

it.each([["stopped", { kind: "stopped", text: "Durduruldu" }], ["error", { kind: "error", text: "Akış koptu" }]] as const)(
  "names the compaction asked after a turn that ended %s, until its own stop", async (_end, end) => {
  stored.get(401)!.items = [...stored.get(401)!.items, ...toWire([{ id: "prior-end-401", ...end }])];
  stored.get(401)!.lastId = 3;
  await select(401);
  const working = () => turnWorkingLabel({ items: state.items, running: state.sending, compacting: state.compacting,
    compactStartIds: state.compactStartIds });
  const { sent, stream } = await beginCompact();
  expect(state.items.at(-1)).toMatchObject({ id: "prior-end-401", kind: end.kind });
  expect(working()).toBe("Sıkıştırıyor");
  act(() => stream.onHeaders("t-compact"));
  line(stream, { type: "compacting", seq: 1 });
  expect(working()).toBe("Sıkıştırıyor");
  // Away to another chat and back: the running compaction still shows.
  await select(402);
  expect(state.compactStartIds).toBeUndefined();
  await select(401);
  expect(working()).toBe("Sıkıştırıyor");
  await act(async () => { state.stop(); });
  expect(working()).toBeNull();
  await act(async () => { stream.finish(); await vi.waitFor(() => expect(streams).toHaveLength(2)); });
  await act(async () => { streams[1].finish(); await sent; });
  expect(state.compactStartIds).toBeUndefined();
});

it("can be stopped like any turn", async () => {
  await select(401);
  const { sent, stream } = await beginCompact();
  act(() => stream.onHeaders("t-compact"));
  line(stream, { type: "compacting" });
  await act(async () => { state.stop(); });
  expect(mocks.apiJson).toHaveBeenCalledWith("gateway", "POST", "/v1/chat/turns/t-compact/cancel");
  expect(state.stopping).toBe(true);
  expect(state.items.at(-1)).toMatchObject({ kind: "stopped" });
  // The stopped turn is confirmed by an empty replay of its events.
  await act(async () => { stream.finish(); await vi.waitFor(() => expect(streams).toHaveLength(2)); });
  await act(async () => { streams[1].finish(); await sent; });
  expect(state.compacting).toBe(false);
  expect(state.items.filter((item) => item.kind === "user")).toHaveLength(1);
});

it.each([[403, "no provider session"], [404, "an Ollama chat no gateway keeps"]])("does not start for chat %i (%s)", async (id) => {
  await select(id);
  let result!: Awaited<ReturnType<HookState["compact"]>>;
  await act(async () => { result = await state.compact(); });
  expect(result).toEqual({ ok: false, notice: COMPACT_FAILED_TEXT });
  expect(mocks.apiStream).not.toHaveBeenCalled();
  expect(state.sending).toBe(false);
});

it("exposes whether the chat has a provider session", async () => {
  await select(401);
  expect(state.hasCliSession).toBe(true);
  await select(403);
  expect(state.hasCliSession).toBe(false);
  await select(404);
  expect(state.hasCliSession).toBe(false);
});

it("shows a provider's own compaction during a normal turn until its compact item arrives", async () => {
  await select(401);
  const restorePrompt = vi.fn(() => true);
  let sent!: ReturnType<HookState["send"]>;
  act(() => { sent = state.send("Soru", null, null, restorePrompt); });
  await act(async () => { await vi.waitFor(() => expect(streams.length).toBe(1)); });
  const stream = streams[0];
  expect(streamBody()).not.toHaveProperty("action");
  expect(state.compacting).toBe(false);
  line(stream, { type: "compacting" });
  expect(state.compacting).toBe(true);
  expect(state.items.at(-1)).toMatchObject({ kind: "user", text: "Soru" });
  line(stream, { type: "compact", compact_trigger: "auto" });
  expect(state.compacting).toBe(false);
  line(stream, { type: "done" });
  await act(async () => { stream.finish(); await sent; });
});
