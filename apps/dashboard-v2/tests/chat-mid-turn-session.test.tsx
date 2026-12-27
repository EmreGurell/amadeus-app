// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { useChatSession } from "@/hooks/use-chat-session";
import { brandTarget } from "@/components/app/model-picker";
import type { ChatSession, ApprovalMode } from "@/lib/api";
import { resetSessionSlotsForTests } from "@/lib/session-ref";
import { isMidTurnUser, type WireItem } from "@/lib/transcript";

// N41: the chat session names its running turn for the queue, and a user_message event of that turn becomes a
// mid-turn user item.

const mocks = vi.hoisted(() => ({ apiJson: vi.fn(), apiStream: vi.fn() }));
vi.mock("@/lib/api", async () => {
  const actual = await vi.importActual<typeof import("@/lib/api")>("@/lib/api");
  return { ...actual, apiJson: mocks.apiJson, apiStream: mocks.apiStream };
});

const row: ChatSession = {
  id: 12, agent_id: null, brand: "claude", model: null, account_id: null, effort: null, fast: null,
  project_id: null, adhoc_workdir: null, cli_session_id: "cli-1", title: "First",
  created_at: "2026-10-25T10:00:00.000Z", parent_session_id: null,
};
const sessions = [row];
const noProjects: never[] = [];
const approvalModeRef: { current: ApprovalMode } = { current: "ask" };
let root: Root | undefined;
let state: ReturnType<typeof useChatSession> | null;
let streams: { onLine: (line: string) => void; onHeaders: (id: string | null) => void; finish: () => void }[];
let messages: WireItem[];

function Harness() {
  state = useChatSession({ approvalModeRef, sessionId: row.id, draftId: 1, sessions, projects: noProjects,
    onSessionCreated: vi.fn(), onSessionsChanged: vi.fn() });
  return null;
}
const settle = () => act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });

beforeEach(() => {
  localStorage.clear();
  resetSessionSlotsForTests();
  mocks.apiJson.mockReset(); mocks.apiStream.mockReset();
  streams = []; messages = []; state = null;
  mocks.apiJson.mockImplementation((_service: string, method: string, path: string, body: unknown) => {
    if (method === "GET" && path.endsWith("/messages")) return Promise.resolve([...messages]);
    if (method === "GET" && path.endsWith("/messages/snapshot")) return Promise.resolve({ items: [...messages], count: messages.length, last_id: null });
    if (method === "PATCH" && path.endsWith("/messages")) {
      const patch = body as { from_seq: number; items: WireItem[] };
      messages = [...messages.slice(0, patch.from_seq), ...patch.items];
      return Promise.resolve({ count: messages.length, last_id: messages.length || null });
    }
    if (method === "POST" && path.includes("/ack")) return Promise.resolve(undefined);
    return Promise.reject(new Error(`Unexpected request: ${method} ${path}`));
  });
  mocks.apiStream.mockImplementation((_service: string, _method: string, _path: string, _body: unknown,
    onLine: (line: string) => void, onHeaders: (id: string | null) => void) => {
    let finish!: () => void;
    const finished = new Promise<void>((resolve) => { finish = resolve; });
    streams.push({ onLine, onHeaders, finish });
    return { done: finished, cancel: vi.fn(async () => undefined) };
  });
});
afterEach(async () => {
  if (root) await act(async () => root?.unmount());
  root = undefined;
  document.body.innerHTML = "";
});

it("names the running turn until its done, and shows the model reading a handed-over message", async () => {
  const container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  act(() => root?.render(<Harness />));
  await settle();
  expect(state!.activeTurnInput()).toBeNull();

  let sent!: Promise<unknown>;
  act(() => { sent = state!.send("ilk iş", brandTarget("claude"), null, () => true, { clientMessageId: "m1" }); });
  await act(async () => { await vi.waitFor(() => expect(streams.length).toBe(1)); });
  const stream = streams[0];
  await act(async () => { stream.onHeaders("turn-abc"); });
  await act(async () => { stream.onLine(JSON.stringify({ seq: 1, type: "text", delta: "önce" })); });
  expect(state!.activeTurnInput()).toEqual({ turnId: "turn-abc", target: undefined });

  await act(async () => { stream.onLine(JSON.stringify({ seq: 2, type: "user_message", delta: "ek", input_id: "q1" })); });
  await act(async () => { stream.onLine(JSON.stringify({ seq: 3, type: "text", delta: "sonra" })); });
  const mid = state!.items.find((item) => item.id === "q1");
  expect(mid?.text).toBe("ek");
  expect(isMidTurnUser(mid)).toBe(true);
  expect(state!.items.map((item) => item.id)).toEqual(["m1", "turn:turn-abc:1", "q1", "turn:turn-abc:3"]);

  await act(async () => {
    stream.onLine(JSON.stringify({ seq: 4, type: "done", cli_session_id: "cli-1" }));
    stream.finish();
    await sent;
  });
  expect(state!.activeTurnInput()).toBeNull();
  // Saved with the rest of the turn, in its place.
  expect(messages.map((item) => item.id)).toContain("q1");
  expect(messages.findIndex((item) => item.id === "q1")).toBe(2);
});
