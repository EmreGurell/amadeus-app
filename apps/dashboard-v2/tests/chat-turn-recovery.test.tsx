import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { ApiError, type ChatSession } from "@/lib/api";
import { shellSession } from "@/lib/session-ref";
import { recoverChatTurns, rememberPendingTurn } from "@/lib/chat-turn-recovery";
import { checkpointTurn, persistedTurn } from "@/lib/chat-turn-checkpoint";
import { createManagedChatTurn, dispatchChatTurn, getManagedChatTurn, finishChatTurn, openTurnStream } from "@/lib/chat-turn-manager";
import { getStreamingChatSessionIds, getUnreadChatSessionIds, markChatTurnRead } from "@/lib/chat-session-runtime";
import { emptyTranscript, toWire, type WireItem } from "@/lib/transcript";
import { useSidebarData } from "@/hooks/use-sidebar-data";
import { useChatSession } from "@/hooks/use-chat-session";
import { AppSidebar } from "@/components/app/app-sidebar";
import { ApprovalCard } from "@/components/app/message-parts";
import { PersistErrorNotice } from "@/components/app/chat-screen";

const mocks = vi.hoisted(() => ({ json: vi.fn(), stream: vi.fn(), invoke: vi.fn() }));
vi.mock("@/lib/api", async () => ({
  ...await vi.importActual<typeof import("@/lib/api")>("@/lib/api"),
  apiJson: mocks.json, apiStream: mocks.stream,
  onBackendReady: vi.fn(async () => () => undefined), onGatewayReady: vi.fn(async () => () => undefined),
}));
vi.mock("@tauri-apps/api/core", () => ({ invoke: mocks.invoke, Channel: class {} }));
let id = 800;
let row: ChatSession;
let rows: ChatSession[];
let info: { turn_id: string; session_id: string; cli_session_id: string; brand: string; state: string; last_seq: number;
  started_at?: string };
let items: WireItem[];
let streams: { line: (value: object) => void; end: () => void; fail: (error: Error) => void }[];
let root: Root | undefined;
let element: HTMLDivElement;
const writes = () => mocks.json.mock.calls.filter((call) => call[1] === "PATCH");
const acks = () => mocks.json.mock.calls.filter((call) => call[2].endsWith("/ack"));
function base(seq = 0, settled = false) {
  return toWire(checkpointTurn({ ...emptyTranscript, items: [
    { id: `prompt-${id}`, kind: "user", text: "saved prompt" },
    ...(seq ? [{ id: `turn:${info.turn_id}:1`, kind: "text" as const, text: "partial " }] : []),
  ] }, { id: info.turn_id, seq, settled }).items);
}
function render(node: React.ReactNode) {
  if (!root) { element = document.createElement("div"); document.body.append(element); root = createRoot(element); }
  return act(async () => { root!.render(node); });
}
function Sidebar({ active = null }: { active?: number | null }) {
  const data = useSidebarData();
  return <AppSidebar activeThreadId={active} activeGroupId={null} activePage="chat" activeProjectId={null}
    canGoBack={false} canGoForward={false} onBack={() => {}} onForward={() => {}} onDeleteThread={async () => {}}
    onDeleteGroup={async () => {}} onNewGroup={() => {}} onNewProject={() => {}} onNavigate={() => {}}
    onOpenSearch={() => {}} onOpenSettings={() => {}} onToggle={() => {}} reload={data.reload}
    repos={data.repos} sessions={data.sessions} status={data.status} chatProjects={[]} userName="Test"
    streamingSessionIds={getStreamingChatSessionIds()} />;
}
let chat: ReturnType<typeof useChatSession>;
function Chat() {
  chat = useChatSession({ sessionId: row.id, draftId: 0, sessions: rows, projects: [],
    onSessionCreated: () => {}, onSessionsChanged: () => {} });
  return <div>{chat.items.map((item) => item.kind === "approval"
    ? <ApprovalCard key={item.id} item={item} pending={chat.approvalPending.includes(item.approvalId!)} decide={chat.decideApproval} />
    : item.text)}</div>;
}
beforeEach(() => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  id += 1;
  localStorage.clear();
  mocks.json.mockReset(); mocks.stream.mockReset(); mocks.invoke.mockReset();
  mocks.invoke.mockResolvedValue("");
  row = { id, brand: "claude", agent_id: null, model: null, account_id: null, effort: null, fast: null,
    project_id: null, adhoc_workdir: null, cli_session_id: `cli-${id}`, title: "Recovery chat",
    created_at: "2026-10-17T00:00:00Z", parent_session_id: null };
  rows = [row];
  info = { turn_id: `recovery-${id}`, cli_session_id: row.cli_session_id, brand: row.brand,
    session_id: `gateway-${id}`, state: "running", last_seq: 4 };
  items = base(); streams = [];
  mocks.json.mockImplementation(async (_service: string, method: string, path: string, body: any) => {
    if (path === "/v1/chat/turns?active=1") return [info];
    if (path === "/chat/sessions") return [row];
    if (path === "/projects" || path === "/v1/rooms") return [];
    if (path.endsWith("/ack") || path.endsWith("/cancel") || path.startsWith("/v1/harness/approvals/")) return;
    if (path.endsWith("/snapshot")) return { items: structuredClone(items), count: items.length, last_id: items.length || null };
    if (method === "GET" && path.endsWith("/messages")) return structuredClone(items);
    if (method === "PATCH") {
      expect(body.expected_count).toBe(items.length);
      items = [...items.slice(0, body.from_seq), ...structuredClone(body.items)];
      return { count: items.length, last_id: items.length || null };
    }
    throw new Error(`Unexpected ${method} ${path}`);
  });
  mocks.stream.mockImplementation((_service: string, _method: string, _path: string, _body: unknown,
    onLine: (line: string) => void) => {
    let end!: () => void; let fail!: (error: Error) => void;
    const done = new Promise<void>((resolve, reject) => { end = resolve; fail = reject; });
    streams.push({ line: (value) => onLine(JSON.stringify(value)), end, fail });
    return { done, cancel: vi.fn() };
  });
});
afterEach(async () => {
  if (root) await act(async () => root!.unmount());
  root = undefined;
  const turn = getManagedChatTurn(`session:${id}`);
  if (turn && !turn.sending) { turn.persistError = null; finishChatTurn(turn); }
  markChatTurnRead(id);
  element?.remove();
});
async function start() {
  await recoverChatTurns([row]);
  await vi.waitFor(() => expect(streams).toHaveLength(1));
  return getManagedChatTurn(`session:${id}`)!;
}
async function complete(turn: ReturnType<typeof getManagedChatTurn>, seq = 3) {
  streams.at(-1)!.line({ type: "text", seq: seq - 1, delta: "result" });
  streams.at(-1)!.line({ type: "done", seq });
  streams.at(-1)!.end();
  await turn!.completion;
}

it("discovers on app start, shows the existing running row, then an unread marker after background completion", async () => {
  await render(<Sidebar />);
  expect(mocks.json).toHaveBeenCalledWith("gateway", "GET", "/v1/chat/turns?active=1");
  await vi.waitFor(() => expect(streams).toHaveLength(1));
  await render(<Sidebar />);
  expect(element.querySelector('[aria-label="Çalışıyor"]')).not.toBeNull();
  const turn = getManagedChatTurn(`session:${id}`)!;
  await act(async () => { await complete(turn); });
  await render(<Sidebar />);
  expect(element.querySelector('[aria-label="Çalışıyor"]')).toBeNull();
  expect(element.querySelector('[aria-label="Okunmamış yanıt"]')).not.toBeNull();
  expect(writes()).toHaveLength(1);
  expect(acks()).toHaveLength(1);
  await render(<Chat />);
  expect(getUnreadChatSessionIds().has(id)).toBe(false);
  expect(element.textContent).toContain("result");
});

it("reattaches after the persisted seq, skips repeats, saves once before ack, and deduplicates concurrent discovery", async () => {
  items = base(2);
  await Promise.all([recoverChatTurns([row]), recoverChatTurns([row])]);
  await vi.waitFor(() => expect(streams).toHaveLength(1));
  const turn = getManagedChatTurn(`session:${id}`)!;
  expect(mocks.stream).toHaveBeenCalledWith("gateway", "GET", `/v1/chat/turns/${info.turn_id}/events?after=2`, null,
    expect.any(Function), expect.any(Function));
  streams[0].line({ type: "text", seq: 2, delta: "duplicate" });
  await complete(turn, 4);
  expect(items.find((item) => item.kind === "text")?.text).toBe("partial result");
  expect(writes()).toHaveLength(1);
  expect(acks()).toHaveLength(1);
  expect(mocks.json.mock.invocationCallOrder[mocks.json.mock.calls.indexOf(writes()[0])])
    .toBeLessThan(mocks.json.mock.invocationCallOrder[mocks.json.mock.calls.indexOf(acks()[0])]);
  expect(persistedTurn(items, info.turn_id)).toMatchObject({ seq: 4, settled: true });
});

it("dates a recovered turn from the gateway's start time, which the chat view hands to its waiting indicator", async () => {
  info.started_at = "2026-12-05T09:58:30Z";
  const turn = await start();
  expect(turn.startedAt).toBe(Date.parse("2026-12-05T09:58:30Z"));
  await render(<Chat />);
  expect(chat.turnStartedAt).toBe(Date.parse("2026-12-05T09:58:30Z"));
  await act(async () => { await complete(turn); });
});

it("dates a recovered turn from discovery when the gateway gives no usable start time", async () => {
  info.started_at = "not a time";
  const before = Date.now();
  const turn = await start();
  expect(turn.startedAt).toBeGreaterThanOrEqual(before);
  expect(turn.startedAt).toBeLessThanOrEqual(Date.now());
  await complete(turn);
});

it("only acks a terminal result already in the transcript, without a stream or second write", async () => {
  items = base(4, true);
  await recoverChatTurns([row]);
  await vi.waitFor(() => expect(acks()).toHaveLength(1));
  expect(mocks.stream).not.toHaveBeenCalled();
  expect(writes()).toHaveLength(0);
});

// A chat's first turn reloads the chat list while it saves, and that reload runs discovery: its listing can still
// show the turn when the sender has already saved, acked and released it. The second ack finds no turn. That is
// not a failed save: the saved transcript already holds the terminal result.
it.each([404, 410])("treats an ack answered HTTP %s for a saved terminal result as already acknowledged", async (status) => {
  items = base(4, true);
  const original = mocks.json.getMockImplementation()!;
  mocks.json.mockImplementation(async (...args: unknown[]) => {
    if (String(args[2]).endsWith("/ack")) throw new ApiError(status, "turn not found");
    return original(...args);
  });
  await recoverChatTurns([row]);
  await vi.waitFor(() => expect(acks()).toHaveLength(1));
  await vi.waitFor(() => expect(getManagedChatTurn(`session:${id}`)).toBeUndefined());
  expect(writes()).toHaveLength(0);
  // Settled for good: the next discovery leaves the turn alone.
  await recoverChatTurns([row]);
  expect(acks()).toHaveLength(1);
});

it("keeps a turn whose ack fails for another reason recoverable", async () => {
  items = base(4, true);
  const original = mocks.json.getMockImplementation()!;
  mocks.json.mockImplementation(async (...args: unknown[]) => {
    if (String(args[2]).endsWith("/ack")) throw new ApiError(0, "gateway unreachable");
    return original(...args);
  });
  await recoverChatTurns([row]);
  // The transport text is the native layer's (it can name the URL), so only a generic reason is shown.
  await vi.waitFor(() => expect(getManagedChatTurn(`session:${id}`)?.persistError).toBe("İstek tamamlanamadı"));
});

it("recognizes a Phase 2 terminal stable id without checkpoint metadata", async () => {
  items = toWire([{ id: `turn:${info.turn_id}:4`, kind: "done" }]);
  await recoverChatTurns([row]);
  await vi.waitFor(() => expect(acks()).toHaveLength(1));
  expect(writes()).toHaveLength(0);
  expect(mocks.stream).not.toHaveBeenCalled();
});

it.each([404, 410])("preserves a Phase 2 partial on HTTP %s and never acks an unconfirmed result", async (status) => {
  items = toWire([{ id: "original-prompt", kind: "user", text: "saved prompt" },
    { id: `turn:${info.turn_id}:1`, kind: "text", text: "original partial" }]);
  const turn = await start();
  streams[0].fail(new Error(`HTTP ${status}: unavailable`));
  await turn.completion;
  expect(items).toEqual(expect.arrayContaining([
    expect.objectContaining({ id: "original-prompt", text: "saved prompt" }),
    expect.objectContaining({ text: "original partial" }),
  ]));
  expect(acks()).toHaveLength(0);
  expect(streams).toHaveLength(1);
});

it("uses the reload snapshot cursor and optimistic prompt while preserving remote messages through 409 merge", async () => {
  const pending = base(2);
  localStorage.setItem(`amadeus.v2.pendingTurn:${info.turn_id}`, JSON.stringify({ sessionId: row.id, messages: pending }));
  items = toWire([{ id: "remote", kind: "text", text: "remote edit" }]);
  const original = mocks.json.getMockImplementation()!;
  let conflict = true;
  mocks.json.mockImplementation(async (...args: unknown[]) => {
    if (args[1] === "PATCH" && conflict) {
      conflict = false;
      items.push(...toWire([{ id: "concurrent", kind: "text", text: "concurrent edit" }]));
      throw new ApiError(409, "conflict");
    }
    return original(...args);
  });
  const turn = await start();
  expect(mocks.stream.mock.calls[0][2]).toContain("after=2");
  await complete(turn, 4);
  expect(items.map((item) => item.text)).toEqual(expect.arrayContaining(["remote edit", "concurrent edit", "saved prompt", "partial result"]));
  expect(acks()).toHaveLength(1);
  expect(localStorage.getItem(`amadeus.v2.pendingTurn:${info.turn_id}`)).toBeNull();
});

it("keeps a failed save reviewable and does not ack", async () => {
  const turn = await start();
  const original = mocks.json.getMockImplementation()!;
  mocks.json.mockImplementation(async (...args: unknown[]) => {
    if (args[1] === "PATCH") throw new Error("disk unavailable");
    return original(...args);
  });
  await complete(turn);
  expect(turn.persistError).toContain("disk unavailable");
  expect(turn.transcript.items.some((item) => item.text === "result")).toBe(true);
  expect(acks()).toHaveLength(0);
});

it("shows a rejected recovery save by its status and short reason, keeping secrets in the body off screen", async () => {
  const turn = await start();
  const original = mocks.json.getMockImplementation()!;
  mocks.json.mockImplementation(async (...args: unknown[]) => {
    if (args[1] === "PATCH") {
      throw new ApiError(500, JSON.stringify({ message: "Kayıt reddedildi", token: "sk-secret", path: "/Users/x/y" }));
    }
    return original(...args);
  });
  await complete(turn);
  await render(<PersistErrorNotice error={turn.persistError!} />);
  const reason = element.querySelector<HTMLElement>("[data-persist-error]")!;
  for (const shown of [element.textContent!, reason.title]) {
    expect(shown).toContain("HTTP 500");
    expect(shown).toContain("Kayıt reddedildi");
    expect(shown).not.toContain("sk-secret");
    expect(shown).not.toContain("/Users/x/y");
  }
  expect(acks()).toHaveLength(0);
});

// The native stream rejects with its own "HTTP <status>: <body>" text; an ApiError carries the same body.
// 410 ends the stream at once (other statuses retry with backoff first).
it.each([
  ["the native stream's HTTP failure text", (body: string) => `HTTP 410: ${body}`],
  ["an API error", (body: string) => new ApiError(410, body)],
])("writes only a safe summary of %s into the recovered transcript and its save", async (_name, failure) => {
  const warn = vi.spyOn(console, "warn").mockImplementation(() => undefined);
  try {
    const turn = await start();
    streams[0].line({ type: "text", seq: 1, delta: "partial " });
    streams[0].fail(failure(JSON.stringify({ message: "Akış reddedildi", token: "sk-secret", path: "/Users/x/y" })) as Error);
    await turn.completion;
    const shown = turn.transcript.items.find((item) => item.kind === "error")?.text;
    expect(writes()).toHaveLength(1);
    for (const text of [shown, JSON.stringify(writes()[0][3])]) {
      expect(text).toContain("HTTP 410");
      expect(text).toContain("Akış reddedildi");
      expect(text).not.toContain("sk-secret");
      expect(text).not.toContain("/Users/x/y");
    }
    expect(warn.mock.calls.some((call) => String(call[1]).includes("sk-secret"))).toBe(true);
  } finally { warn.mockRestore(); }
});

const leakyReason = "open /Users/x/secret/app.db: permission denied token=sk-live-abc123def456ghi789jkl012";
const leaks = ["/Users/x", "app.db", "sk-live", "abc123def456"];

it.each([
  ["the native stream's HTTP failure text", (body: string) => `HTTP 410: ${body}`],
  ["an API error", (body: string) => new ApiError(410, body)],
])("masks paths and secrets inside the short reason of %s in the transcript and its save", async (_name, failure) => {
  const warn = vi.spyOn(console, "warn").mockImplementation(() => undefined);
  try {
    const turn = await start();
    streams[0].line({ type: "text", seq: 1, delta: "partial " });
    streams[0].fail(failure(JSON.stringify({ error: leakyReason })) as Error);
    await turn.completion;
    const shown = turn.transcript.items.find((item) => item.kind === "error")?.text;
    expect(writes()).toHaveLength(1);
    for (const text of [shown, JSON.stringify(writes()[0][3])]) {
      expect(text).toContain("HTTP 410");
      expect(text).toContain("permission denied");
      for (const leak of leaks) expect(text).not.toContain(leak);
    }
  } finally { warn.mockRestore(); }
});

it("masks paths and secrets inside a rejected recovery save's message", async () => {
  const turn = await start();
  const original = mocks.json.getMockImplementation()!;
  mocks.json.mockImplementation(async (...args: unknown[]) => {
    if (args[1] === "PATCH") throw new ApiError(500, JSON.stringify({ message: leakyReason }));
    return original(...args);
  });
  await complete(turn);
  await render(<PersistErrorNotice error={turn.persistError!} />);
  const reason = element.querySelector<HTMLElement>("[data-persist-error]")!;
  for (const shown of [element.textContent!, reason.title]) {
    expect(shown).toContain("HTTP 500");
    expect(shown).toContain("permission denied");
    for (const leak of leaks) expect(shown).not.toContain(leak);
  }
  expect(acks()).toHaveLength(0);
});

it("ignores a deleted session without attaching or acking", async () => {
  await recoverChatTurns([]);
  expect(mocks.stream).not.toHaveBeenCalled();
  expect(acks()).toHaveLength(0);
});

it("attaches a selected chat when discovery arrives after the history loader", async () => {
  await render(<Chat />);
  await act(async () => { await start(); });
  expect(chat.sending).toBe(true);
  const turn = getManagedChatTurn(`session:${id}`)!;
  await act(async () => { await complete(turn); });
  expect(element.textContent).toContain("result");
  expect(getUnreadChatSessionIds().has(id)).toBe(false);
});

it("bounds reconnect attempts and increases backoff without re-POSTing", async () => {
  vi.useFakeTimers();
  try {
    const stream = openTurnStream(null, () => {}, { turnId: info.turn_id, after: 7 });
    const result = stream.done.catch((error) => error);
    streams[0].fail(new Error("offline"));
    await vi.advanceTimersByTimeAsync(0);
    expect(streams).toHaveLength(2);
    streams[1].fail(new Error("offline"));
    await vi.advanceTimersByTimeAsync(249);
    expect(streams).toHaveLength(2);
    await vi.advanceTimersByTimeAsync(1);
    expect(streams).toHaveLength(3);
    streams[2].fail(new Error("offline"));
    await vi.advanceTimersByTimeAsync(999);
    expect(streams).toHaveLength(3);
    await vi.advanceTimersByTimeAsync(1);
    expect(streams).toHaveLength(4);
    streams[3].fail(new Error("offline"));
    await vi.advanceTimersByTimeAsync(2000);
    expect(streams).toHaveLength(5);
    streams[4].fail(new Error("offline"));
    expect(await result).toBeInstanceOf(Error);
    await vi.advanceTimersByTimeAsync(10_000);
    expect(streams).toHaveLength(5);
    expect(mocks.stream.mock.calls.every((call) => call[1] === "GET" && call[2].endsWith("after=7"))).toBe(true);
  } finally { vi.useRealTimers(); }
});


it("saves an error-only finished turn whose last persisted event is already the final seq", async () => {
  items = base(4);
  items.push(...toWire([{ id: `turn:${info.turn_id}:4`, kind: "error", text: "timeout" }]));
  info.state = "failed";
  const turn = await start();
  streams[0].end();
  await turn.completion;
  expect(streams).toHaveLength(1);
  expect(persistedTurn(items, info.turn_id)).toMatchObject({ seq: 4, settled: true });
  expect(acks()).toHaveLength(1);
});

it("commits a cached done result even if discovery saw it running before the cache advanced", async () => {
  const cached = base(4);
  cached.push(...toWire([{ id: `turn:${info.turn_id}:4`, kind: "done" }]));
  localStorage.setItem(`amadeus.v2.pendingTurn:${info.turn_id}`, JSON.stringify({ sessionId: row.id, messages: cached }));
  const turn = await start();
  streams[0].end();
  await turn.completion;
  expect(streams).toHaveLength(1);
  expect(writes()).toHaveLength(1);
  expect(acks()).toHaveLength(1);
  expect(items.filter((item) => item.kind === "done")).toHaveLength(1);
});

// The cache reached the terminal result but the backend write never happened (the app quit in between): the
// cache is the only copy. It is written before the ack lets the cache go.
it("saves a terminal result only the local cache holds before acking and forgetting it", async () => {
  const cached = toWire(checkpointTurn({ ...emptyTranscript, items: [
    { id: `prompt-${id}`, kind: "user", text: "saved prompt" },
    { id: `turn:${info.turn_id}:3`, kind: "text", text: "cached result" },
    { id: `turn:${info.turn_id}:4`, kind: "done" },
  ] }, { id: info.turn_id, seq: 4, settled: true }).items);
  localStorage.setItem(`amadeus.v2.pendingTurn:${info.turn_id}`, JSON.stringify({ sessionId: row.id, messages: cached }));
  info.state = "done";
  await recoverChatTurns([row]);
  await vi.waitFor(() => expect(acks()).toHaveLength(1));
  expect(mocks.stream).not.toHaveBeenCalled();
  expect(writes()).toHaveLength(1);
  expect(mocks.json.mock.invocationCallOrder[mocks.json.mock.calls.indexOf(writes()[0])])
    .toBeLessThan(mocks.json.mock.invocationCallOrder[mocks.json.mock.calls.indexOf(acks()[0])]);
  expect(items.map((item) => item.text)).toContain("cached result");
  expect(persistedTurn(items, info.turn_id)).toMatchObject({ seq: 4, settled: true });
  expect(localStorage.getItem(`amadeus.v2.pendingTurn:${info.turn_id}`)).toBeNull();
});


it("retains the longer original partial when cursorless replay expires after some deltas", async () => {
  items = toWire([{ id: "original-prompt", kind: "user", text: "saved prompt" },
    { id: `turn:${info.turn_id}:1`, kind: "text", text: "original partial answer" }]);
  const turn = await start();
  streams[0].line({ type: "text", seq: 1, delta: "original " });
  streams[0].fail(new Error("HTTP 410: expired during replay"));
  await turn.completion;
  expect(items.find((item) => item.kind === "text")?.text).toBe("original partial answer");
  expect(acks()).toHaveLength(0);
});


it("waits for the final save to resolve before acking the recovered result", async () => {
  const turn = await start();
  const original = mocks.json.getMockImplementation()!;
  let release!: () => void;
  const gate = new Promise<void>((resolve) => { release = resolve; });
  mocks.json.mockImplementation(async (...args: unknown[]) => {
    if (args[1] === "PATCH") await gate;
    return original(...args);
  });
  const completion = complete(turn);
  await vi.waitFor(() => expect(writes()).toHaveLength(1));
  expect(acks()).toHaveLength(0);
  expect(turn.saving).toBe(true);
  release();
  await completion;
  expect(acks()).toHaveLength(1);
  expect(writes()).toHaveLength(1);
});

it("uses the persisted turn identity to distinguish forks sharing a provider session", async () => {
  const fork = { ...row, id: row.id + 10_000 };
  const original = mocks.json.getMockImplementation()!;
  mocks.json.mockImplementation(async (...args: unknown[]) => {
    if (args[2] === `/chat/sessions/${fork.id}/messages`) return [];
    return original(...args);
  });
  await recoverChatTurns([row, fork]);
  await vi.waitFor(() => expect(streams).toHaveLength(1));
  const turn = getManagedChatTurn(`session:${id}`)!;
  expect(turn).toBeDefined();
  expect(getManagedChatTurn(`session:${fork.id}`)).toBeUndefined();
  await complete(turn);
});


it("recovers multiple unacked turns for the same conversation in order", async () => {
  const second = { ...info, turn_id: `${info.turn_id}-second` };
  const original = mocks.json.getMockImplementation()!;
  mocks.json.mockImplementation(async (...args: unknown[]) => {
    if (args[2] === "/v1/chat/turns?active=1") return [info, second];
    return original(...args);
  });
  const first = await start();
  await complete(first);
  await vi.waitFor(() => expect(streams).toHaveLength(2));
  const next = getManagedChatTurn(`session:${id}`)!;
  expect(next).not.toBe(first);
  expect(mocks.stream.mock.calls[1][2]).toContain(`${second.turn_id}/events?after=0`);
  await complete(next);
  expect(items.filter((item) => item.kind === "done")).toHaveLength(2);
  expect(acks()).toHaveLength(2);
  expect(persistedTurn(items, info.turn_id).settled).toBe(true);
  expect(persistedTurn(items, second.turn_id).settled).toBe(true);
});


it.each(["cache", "backend"])("restores a pending approval from the %s checkpoint after reload and sends its decision", async (source) => {
  const live = createManagedChatTurn(`session:${id}`, { ...emptyTranscript, items: [
    { id: `prompt-${id}`, kind: "user", text: "saved prompt" },
  ] }, row, row.cli_session_id, null);
  const request = { type: "approval_request", seq: 2, approval_id: `approval-${id}`, tool: "write_file",
    input: { path: "/repo/file.txt" }, risk: "write", summary: "Write file", signatures: ["write_file:/repo/*"], once_only: false };
  dispatchChatTurn(live, { type: "event", id: `turn:${info.turn_id}:2`, event: request });
  // The pending card predates the cursor; replay after this cursor cannot recreate it.
  dispatchChatTurn(live, { type: "event", id: `turn:${info.turn_id}:3`, event: { type: "text", delta: "waiting" } });
  const checkpoint = { id: info.turn_id, seq: 3, settled: false };
  live.stream = { checkpoint: () => checkpoint } as ReturnType<typeof openTurnStream>;
  rememberPendingTurn(live);
  if (source === "backend") {
    items = toWire(checkpointTurn(live.transcript, checkpoint).items);
    localStorage.clear();
  }
  finishChatTurn(live);
  const recovered = await start();
  try {
    expect(mocks.stream.mock.calls[0][2]).toContain("after=3");
    await render(<Chat />);
    expect(chat.items).toContainEqual(expect.objectContaining({ kind: "approval", approvalId: request.approval_id,
      input: request.input, signatures: request.signatures, onceOnly: false }));
    const button = [...element.querySelectorAll("button")].find((item) => item.textContent === "Sadece bu seferlik");
    expect(button).toBeDefined();
    await act(async () => { button!.click(); });
    expect(mocks.json).toHaveBeenCalledWith("gateway", "POST", `/v1/harness/approvals/${request.approval_id}`, { decision: "once" });
    expect(chat.items.find((item) => item.approvalId === request.approval_id)?.decision).toBe("once");
  } finally { await act(async () => { await complete(recovered, 5); }); }
});

it("retries a transient message-read failure on a later refresh after backoff", async () => {
  vi.useFakeTimers();
  try {
    const original = mocks.json.getMockImplementation()!;
    let reads = 0;
    mocks.json.mockImplementation(async (...args: unknown[]) => {
      if (args[1] === "GET" && args[2] === `/chat/sessions/${id}/messages` && ++reads === 1) throw new Error("temporarily offline");
      return original(...args);
    });
    await recoverChatTurns([row]);
    await vi.advanceTimersByTimeAsync(0);
    await recoverChatTurns([row]);
    expect(reads).toBe(1);
    await vi.advanceTimersByTimeAsync(250);
    await Promise.all([recoverChatTurns([row]), recoverChatTurns([row])]);
    await vi.advanceTimersByTimeAsync(0);
    expect(reads).toBe(2);
    expect(streams).toHaveLength(1);
    await complete(getManagedChatTurn(`session:${id}`));
    await recoverChatTurns([row]);
    expect(streams).toHaveLength(1);
    expect(acks()).toHaveLength(1);
  } finally { vi.useRealTimers(); }
});

it("bounds permanent message-read failures with increasing backoff across refreshes", async () => {
  vi.useFakeTimers();
  try {
    const original = mocks.json.getMockImplementation()!;
    let reads = 0;
    mocks.json.mockImplementation(async (...args: unknown[]) => {
      if (args[1] === "GET" && args[2] === `/chat/sessions/${id}/messages`) { reads++; throw new Error("offline"); }
      return original(...args);
    });
    await recoverChatTurns([row]);
    await vi.advanceTimersByTimeAsync(0);
    for (const delay of [250, 1000, 2000]) {
      const previous = reads;
      await vi.advanceTimersByTimeAsync(delay - 1);
      await recoverChatTurns([row]);
      expect(reads).toBe(previous);
      await vi.advanceTimersByTimeAsync(1);
      await recoverChatTurns([row]);
      await vi.advanceTimersByTimeAsync(0);
      expect(reads).toBe(previous + 1);
    }
    await vi.advanceTimersByTimeAsync(60_000);
    await recoverChatTurns([row]);
    expect(reads).toBe(4);
    expect(streams).toHaveLength(0);
    expect(acks()).toHaveLength(0);
    expect(writes()).toHaveLength(0);
  } finally { vi.useRealTimers(); }
});


it.each(["cache", "backend"])("replays a legacy %s checkpoint that could have skipped a pending approval", async (source) => {
  const legacy = base(3);
  legacy[0].input = { _amadeusTurn: { id: info.turn_id, seq: 3, settled: false } };
  if (source === "cache") localStorage.setItem(`amadeus.v2.pendingTurn:${info.turn_id}`,
    JSON.stringify({ sessionId: row.id, messages: legacy }));
  else items = legacy;
  const turn = await start();
  try {
    expect(mocks.stream.mock.calls[0][2]).toContain("after=0");
    streams[0].line({ type: "approval_request", seq: 2, approval_id: `legacy-${id}`, tool: "write_file" });
    expect(turn.transcript.items).toContainEqual(expect.objectContaining({ kind: "approval", approvalId: `legacy-${id}` }));
    streams[0].line({ type: "approval.decided", seq: 3, approval_id: `legacy-${id}`, decision: "once" });
    expect(turn.transcript.items.find((item) => item.approvalId === `legacy-${id}`)?.decision).toBe("once");
    const snapshot = JSON.parse(localStorage.getItem(`amadeus.v2.pendingTurn:${info.turn_id}`)!);
    expect(persistedTurn(snapshot.messages, info.turn_id).pendingApprovals).toEqual([]);
  } finally { await complete(turn, 5); }
});

it("recovers each server's turns through that server's own gateway and stream", async () => {
  const remoteRow = shellSession("s1", { ...row, id: 7, cli_session_id: "cli-remote", title: "Remote chat" });
  const remoteInfo = { ...info, turn_id: `remote-${id}`, cli_session_id: "cli-remote", session_id: `gateway-remote-${id}` };
  const original = mocks.json.getMockImplementation()!;
  mocks.json.mockImplementation(async (service: string, method: string, path: string, ...rest: any[]) => {
    if (path === "/v1/chat/turns?active=1") return rest[3] === "s1" ? [remoteInfo] : [];
    return original(service, method, path, ...rest);
  });
  const streamTargets: unknown[] = [];
  const stream = mocks.stream.getMockImplementation()!;
  mocks.stream.mockImplementation((...args: any[]) => { streamTargets.push(args[6]); return stream(...args); });
  await recoverChatTurns([row, remoteRow]);
  await vi.waitFor(() => expect(streams).toHaveLength(1));
  expect(mocks.json).toHaveBeenCalledWith("gateway", "GET", "/v1/chat/turns?active=1");
  expect(mocks.json).toHaveBeenCalledWith("gateway", "GET", "/v1/chat/turns?active=1", undefined, undefined, undefined, "s1");
  // The remote turn resumes on the remote gateway; this Mac's chats stay untouched.
  expect(streamTargets).toEqual(["s1"]);
  expect(getManagedChatTurn(`session:${remoteRow.id}`)?.env).toBe("s1");
  expect(getManagedChatTurn(`session:${row.id}`)).toBeUndefined();
  const turn = getManagedChatTurn(`session:${remoteRow.id}`)!;
  streams.at(-1)!.line({ type: "done", seq: 5 });
  streams.at(-1)!.end();
  await turn.completion;
  markChatTurnRead(remoteRow.id);
});

it("ignores a pending record that names a chat of another server and matches through the provider session", async () => {
  const other = shellSession("s1", { ...row, id: 5, cli_session_id: "cli-other" });
  const original = mocks.json.getMockImplementation()!;
  mocks.json.mockImplementation(async (service: string, method: string, path: string, ...rest: any[]) =>
    path === "/v1/chat/turns?active=1" && rest[3] === "s1" ? [] : original(service, method, path, ...rest));
  localStorage.setItem(`amadeus.v2.pendingTurn:${info.turn_id}`, JSON.stringify({ sessionId: other.id, messages: [] }));
  await recoverChatTurns([row, other]);
  // Not the cached chat id: the turn is matched by its provider session.
  await vi.waitFor(() => expect(streams).toHaveLength(1));
  const touched = mocks.json.mock.calls.map((call) => String(call[2]));
  expect(touched.some((path) => path.includes(`/chat/sessions/${other.id}/`))).toBe(false);
  expect(getManagedChatTurn(`session:${row.id}`)).toBeDefined();
});
