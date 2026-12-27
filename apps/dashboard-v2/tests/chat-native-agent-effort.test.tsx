// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { useChatSession, type AgentEffortFilter } from "@/hooks/use-chat-session";
import { agentTarget, brandTarget, type ChatTarget } from "@/components/app/model-picker";
import type { Agent, ApprovalMode, ChatSession } from "@/lib/api";
import { resetSessionSlotsForTests } from "@/lib/session-ref";

// H3.6d: a native agent's chat sends its effort with every turn; one the model no longer lists is left out.

const mocks = vi.hoisted(() => ({ apiJson: vi.fn(), apiStream: vi.fn(), promote: vi.fn() }));
vi.mock("@/lib/api", async () => {
  const actual = await vi.importActual<typeof import("@/lib/api")>("@/lib/api");
  return { ...actual, apiJson: mocks.apiJson, apiStream: mocks.apiStream };
});
vi.mock("@/lib/chat-window-client", async () => {
  const actual = await vi.importActual<typeof import("@/lib/chat-window-client")>("@/lib/chat-window-client");
  return { ...actual, promoteChatWindowScope: mocks.promote };
});

const agent = { id: "ds", name: "DS", brand: "deepseek", engine: "native", disabled: false } as Agent;
const row = (fields: Partial<ChatSession>): ChatSession => ({
  id: 7, agent_id: "ds", brand: "deepseek", model: null, account_id: null, effort: "high", fast: null,
  project_id: null, adhoc_workdir: null, cli_session_id: "cli-7", title: "Eski",
  created_at: "2026-11-28T10:00:00.000Z", parent_session_id: null, ...fields,
});
const approvalModeRef: { current: ApprovalMode } = { current: "ask" };
let root: Root | undefined;
let state: ReturnType<typeof useChatSession> | null;
let streams: { body: Record<string, unknown>; onLine: (line: string) => void; finish: () => void }[];
let reserved: Record<string, unknown>[];

function Harness({ sessionId, sessions, agentEffort }: { sessionId: number | null; sessions: ChatSession[]; agentEffort?: AgentEffortFilter }) {
  state = useChatSession({ approvalModeRef, sessionId, draftId: 1, sessions, projects: [],
    onSessionCreated: vi.fn(), onSessionPersisted: vi.fn(), onSessionsChanged: vi.fn(), agentEffort });
  return null;
}
const settle = () => act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });
async function send(target: ChatTarget) {
  let sent!: Promise<unknown>;
  const before = streams.length;
  act(() => { sent = state!.send("selam", target, null, vi.fn(() => true)); });
  sent.catch(() => undefined);
  await act(async () => { await vi.waitFor(() => expect(streams.length).toBeGreaterThan(before)); });
  const stream = streams[streams.length - 1];
  await act(async () => {
    stream.onLine(JSON.stringify({ type: "done", cli_session_id: "cli-1" }));
    stream.finish();
    await sent.catch(() => undefined);
  });
  return stream.body;
}
async function mount(sessionId: number | null, sessions: ChatSession[], agentEffort?: AgentEffortFilter) {
  const container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  act(() => root?.render(<Harness sessionId={sessionId} sessions={sessions} agentEffort={agentEffort} />));
  await settle();
}

beforeEach(() => {
  localStorage.clear();
  resetSessionSlotsForTests();
  streams = []; reserved = []; state = null;
  mocks.apiJson.mockReset(); mocks.apiStream.mockReset(); mocks.promote.mockReset().mockResolvedValue(undefined);
  mocks.apiJson.mockImplementation((_service: string, method: string, path: string, body: unknown) => {
    if (method === "GET" && path.endsWith("/messages")) return Promise.resolve([]);
    if (method === "GET" && path.endsWith("/messages/snapshot")) return Promise.resolve({ items: [], count: 0, last_id: null });
    if (method === "PATCH" && path.endsWith("/messages")) return Promise.resolve({ count: 0, last_id: null });
    if (method === "POST" && path === "/chat/sessions/reserve") {
      reserved.push(body as Record<string, unknown>);
      return Promise.resolve(row({ id: 31, cli_session_id: "reserved:x", effort: (body as { effort: string | null }).effort }));
    }
    if (method === "POST" && /\/finalize$/.test(path)) return Promise.resolve(row({ id: 31, cli_session_id: "cli-1" }));
    if (method === "POST" && path === "/chat/sessions") return Promise.resolve(row({ id: 32 }));
    if (method === "POST" && path.includes("/ack")) return Promise.resolve(undefined);
    return Promise.reject(new Error(`Unexpected request: ${method} ${path}`));
  });
  mocks.apiStream.mockImplementation((_s: string, _m: string, _p: string, body: unknown, onLine: (line: string) => void) => {
    let finish!: () => void;
    const finished = new Promise<void>((resolve) => { finish = resolve; });
    streams.push({ body: body as Record<string, unknown>, onLine, finish });
    return { done: finished, cancel: vi.fn(async () => undefined) };
  });
});
afterEach(async () => {
  if (root) await act(async () => root?.unmount());
  root = undefined;
  document.body.innerHTML = "";
});

it("a new chat sends the agent's effort and keeps it on its row", async () => {
  await mount(null, []);
  const body = await send(agentTarget(agent, "high"));
  expect(body).toMatchObject({ agent_id: "ds", effort: "high" });
  expect(body).not.toHaveProperty("brand");
  expect(reserved[0]).toMatchObject({ agent_id: "ds", effort: "high", fast: null, model: null });
});

it("a new chat without an effort sends none", async () => {
  await mount(null, []);
  const body = await send(agentTarget(agent));
  expect(body).not.toHaveProperty("effort");
  expect(reserved[0]).toMatchObject({ effort: null });
});

it("an effort the model no longer lists is left out of the request and the row", async () => {
  await mount(null, [], (_id, effort) => (effort === "xhigh" ? undefined : effort ?? undefined));
  const body = await send(agentTarget(agent, "xhigh"));
  expect(body).not.toHaveProperty("effort");
  expect(reserved[0]).toMatchObject({ effort: null });
});

it("a resumed chat sends its row's effort with every turn, filtered the same way", async () => {
  await mount(7, [row({})]);
  expect(await send(agentTarget(agent))).toMatchObject({ agent_id: "ds", effort: "high" });
  await act(async () => root?.unmount());
  await mount(7, [row({})], () => undefined);
  expect(await send(agentTarget(agent))).not.toHaveProperty("effort");
  await act(async () => root?.unmount());
  await mount(7, [row({ effort: null })]);
  expect(await send(agentTarget(agent))).not.toHaveProperty("effort");
});

it("a brand chat's effort goes as before", async () => {
  await mount(null, []);
  expect(await send(brandTarget("claude", { effort: "high" }))).toMatchObject({ brand: "claude", effort: "high" });
});
