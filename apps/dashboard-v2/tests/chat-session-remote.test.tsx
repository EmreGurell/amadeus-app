// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { useChatSession } from "@/hooks/use-chat-session";
import { brandTarget } from "@/components/app/model-picker";
import type { ChatSession, ApprovalMode } from "@/lib/api";
import { encodeSessionId, resetSessionSlotsForTests, shellSession } from "@/lib/session-ref";
import type { WireItem } from "@/lib/transcript";

const mocks = vi.hoisted(() => ({ apiJson: vi.fn(), apiStream: vi.fn() }));
vi.mock("@/lib/api", async () => {
  const actual = await vi.importActual<typeof import("@/lib/api")>("@/lib/api");
  return { ...actual, apiJson: mocks.apiJson, apiStream: mocks.apiStream };
});

// What the server sends: its own small ids, which a second server may repeat.
const serverRow: ChatSession = {
  id: 12, agent_id: null, brand: "claude", model: null, account_id: null, effort: null, fast: null,
  project_id: null, adhoc_workdir: null, cli_session_id: "cli-remote", title: "Remote prompt",
  created_at: "2026-10-25T10:00:00.000Z", parent_session_id: null,
};
const approvalModeRef: { current: ApprovalMode } = { current: "ask" };
const onSessionCreated = vi.fn();
let root: Root | undefined;
let state: ReturnType<typeof useChatSession> | null;
let streams: { body: Record<string, unknown>; onLine: (line: string) => void; finish: () => void }[];
let messages: WireItem[];

function Harness({ sessionId, env, sessions }: { sessionId: number | null; env?: string; sessions: ChatSession[] }) {
  state = useChatSession({ approvalModeRef, sessionId, draftId: 1, env, sessions, projects: [],
    onSessionCreated, onSessionsChanged: vi.fn() });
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

beforeEach(() => {
  localStorage.clear();
  resetSessionSlotsForTests();
  mocks.apiJson.mockReset(); mocks.apiStream.mockReset(); onSessionCreated.mockReset();
  streams = []; messages = []; state = null;
  mocks.apiJson.mockImplementation((_service: string, method: string, path: string, body: unknown) => {
    if (method === "GET" && path.endsWith("/messages")) return Promise.resolve([...messages]);
    if (method === "GET" && path.endsWith("/messages/snapshot")) return Promise.resolve({ items: [...messages], count: messages.length, last_id: null });
    if (method === "PATCH" && path.endsWith("/messages")) {
      const patch = body as { from_seq: number; items: WireItem[] };
      messages = [...messages.slice(0, patch.from_seq), ...patch.items];
      return Promise.resolve({ count: messages.length, last_id: messages.length || null });
    }
    if (method === "POST" && path === "/chat/sessions") return Promise.resolve(serverRow);
    if (method === "POST" && path.startsWith("/v1/harness/approvals/")) return Promise.resolve(undefined);
    if (method === "PATCH" && /^\/chat\/sessions\/\d+$/.test(path)) return Promise.resolve(serverRow);
    return Promise.reject(new Error(`Unexpected request: ${method} ${path}`));
  });
  mocks.apiStream.mockImplementation((_service: string, _method: string, _path: string, body: unknown, onLine: (line: string) => void) => {
    let finish!: () => void;
    const done = new Promise<void>((resolve) => { finish = resolve; });
    streams.push({ body: body as Record<string, unknown>, onLine, finish });
    return { done, cancel: vi.fn(async () => undefined) };
  });
});
afterEach(async () => {
  if (root) await act(async () => root?.unmount());
  root = undefined;
  document.body.innerHTML = "";
});

it("starts a new chat on the chosen server: stream, session and transcript all go there, and the row gets a shell id", async () => {
  mount(<Harness sessionId={null} env="srv1" sessions={[]} />);
  await settle();
  let sent!: Promise<unknown>;
  act(() => { sent = state!.send("Remote prompt", brandTarget("claude"), null, () => true); });
  // The stream opens once the session reservation has been answered or refused.
  await vi.waitFor(() => expect(mocks.apiStream).toHaveBeenCalledTimes(1));
  // (service, method, path, body, onLine, onHeaders, target)
  expect(mocks.apiStream.mock.calls[0][2]).toBe("/v1/chat/stream");
  expect(mocks.apiStream.mock.calls[0][6]).toBe("srv1");
  await act(async () => {
    streams[0].onLine(JSON.stringify({ type: "done", cli_session_id: "cli-remote" }));
    streams[0].finish();
    await sent;
  });
  const created = mocks.apiJson.mock.calls.find((call) => call[1] === "POST" && call[2] === "/chat/sessions")!;
  expect(created.slice(4)).toEqual([undefined, undefined, "srv1"]);
  const shell = encodeSessionId("srv1", serverRow.id);
  expect(shell).toBeGreaterThan(2 ** 32);
  expect(onSessionCreated).toHaveBeenCalledWith(shellSession("srv1", serverRow));
  expect(onSessionCreated.mock.calls[0][0].id).toBe(shell);
  // The transcript is written through the shell id, which the api layer sends to that server.
  expect(mocks.apiJson.mock.calls.some((call) => call[1] === "PATCH" && String(call[2]).startsWith(`/chat/sessions/${shell}/messages`))).toBe(true);
});

it("keeps a server chat on its server for every later turn, whatever the default environment is", async () => {
  const row = shellSession("srv1", serverRow);
  mount(<Harness sessionId={row.id} env="local" sessions={[row]} />);
  await settle();
  let sent!: Promise<unknown>;
  act(() => { sent = state!.send("Next", brandTarget("claude"), null, () => true); });
  expect(mocks.apiStream.mock.calls[0][6]).toBe("srv1");
  await act(async () => {
    streams[0].onLine(JSON.stringify({ type: "approval_request", approval_id: "ap-1", tool: "write_file" }));
    await Promise.resolve();
  });
  await act(async () => { await state!.decideApproval("ap-1", "once"); });
  const decision = mocks.apiJson.mock.calls.find((call) => String(call[2]).startsWith("/v1/harness/approvals/"))!;
  expect(decision.slice(4)).toEqual([undefined, undefined, "srv1"]);
  await act(async () => {
    streams[0].onLine(JSON.stringify({ type: "done", cli_session_id: "cli-remote" }));
    streams[0].finish();
    await sent;
  });
});

it("a chat on this Mac sends no target at all", async () => {
  mount(<Harness sessionId={null} sessions={[]} />);
  await settle();
  let sent!: Promise<unknown>;
  act(() => { sent = state!.send("Local prompt", brandTarget("claude"), null, () => true); });
  await vi.waitFor(() => expect(mocks.apiStream).toHaveBeenCalledTimes(1));
  expect(mocks.apiStream.mock.calls[0]).toHaveLength(6);
  await act(async () => {
    streams[0].onLine(JSON.stringify({ type: "done", cli_session_id: "cli-local" }));
    streams[0].finish();
    await sent;
  });
  const created = mocks.apiJson.mock.calls.find((call) => call[1] === "POST" && call[2] === "/chat/sessions")!;
  expect(created).toHaveLength(4);
});

it("keeps the shell id when the approval mode is saved while the session is being created", async () => {
  let resolveCreate!: (row: ChatSession) => void;
  const original = mocks.apiJson.getMockImplementation()!;
  mocks.apiJson.mockImplementation((service: string, method: string, path: string, body: unknown, ...rest: unknown[]) =>
    method === "POST" && path === "/chat/sessions"
      ? new Promise<ChatSession>((resolve) => { resolveCreate = resolve; })
      : original(service, method, path, body, ...rest));
  mount(<Harness sessionId={null} env="srv1" sessions={[]} />);
  await settle();
  let sent!: Promise<unknown>;
  act(() => { sent = state!.send("Remote prompt", brandTarget("claude"), null, () => true); });
  await vi.waitFor(() => expect(streams).toHaveLength(1));
  await act(async () => {
    streams[0].onLine(JSON.stringify({ type: "done", cli_session_id: "cli-remote" }));
    streams[0].finish();
    await Promise.resolve();
  });
  await vi.waitFor(() => expect(resolveCreate).toBeDefined());
  approvalModeRef.current = "full_auto";
  await act(async () => { resolveCreate(serverRow); await sent; });
  const shell = encodeSessionId("srv1", serverRow.id);
  const patch = mocks.apiJson.mock.calls.find((call) => call[1] === "PATCH" && /^\/chat\/sessions\/\d+$/.test(String(call[2])))!;
  expect(patch[2]).toBe(`/chat/sessions/${shell}`);
  expect(onSessionCreated.mock.calls[0][0].id).toBe(shell);
  expect(mocks.apiJson.mock.calls.some((call) => call[1] === "PATCH" && String(call[2]) === `/chat/sessions/${serverRow.id}/messages`)).toBe(false);
  approvalModeRef.current = "ask";
});

it("does not send in a server chat whose project was deleted there", async () => {
  const row = { ...shellSession("srv1", serverRow), project_missing: true };
  mount(<Harness sessionId={row.id} env="local" sessions={[row]} />);
  await settle();
  const restore = vi.fn(() => true);
  let result!: unknown;
  await act(async () => { result = await state!.send("Next", brandTarget("claude"), null, restore); });
  expect(result).toEqual({ ok: false });
  expect(restore).toHaveBeenCalled();
  expect(mocks.apiStream).not.toHaveBeenCalled();
});


it("renders a result from backend history and rejects every send before opening a stream", async () => {
  const row = shellSession("srv1", { ...serverRow, cli_session_id: "routine-result:9" });
  messages = [{ id: "result-9", kind: "text", text: "Doğrulanmış sonuç", tool: null, input: null, output: null, is_error: null, cost_usd: null, input_tokens: null, output_tokens: null }];
  localStorage.setItem("amadeus.chat.journal.read", "1");
  mount(<Harness sessionId={row.id} sessions={[row]} />);
  await settle(); await settle();
  expect(state!.items.map((item) => item.text)).toContain("Doğrulanmış sonuç");
  const restore = vi.fn(() => true);
  let result: unknown;
  await act(async () => { result = await state!.send("devam", brandTarget("claude"), null, restore); });
  expect(result).toEqual({ ok: false }); expect(restore).toHaveBeenCalled();
  expect(mocks.apiStream).not.toHaveBeenCalled();
  expect(mocks.apiJson.mock.calls.filter((call) => call[0] === "gateway")).toEqual([]);
});
