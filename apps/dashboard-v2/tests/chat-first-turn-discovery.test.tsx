// @vitest-environment jsdom
// A chat's first turn reloads the chat list while it saves (onSessionsChanged), and the reload runs turn discovery.
// The gateway's listing it reads can still show the turn after the sender has saved, acked and released it (seen
// live on a branch's first turn), or while the sender is still moving the turn from its draft key to the new
// chat's key. Discovery leaves a turn this process owns to its sender: one write, one ack, nothing to review.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { useChatSession } from "@/hooks/use-chat-session";
import { brandTarget } from "@/components/app/model-picker";
import { ApiError, type ApprovalMode, type ChatSession } from "@/lib/api";
import { resetSessionSlotsForTests } from "@/lib/session-ref";
import { recoverChatTurns } from "@/lib/chat-turn-recovery";
import { checkpointTurn } from "@/lib/chat-turn-checkpoint";
import { getManagedChatTurn } from "@/lib/chat-turn-manager";
import { savedTranscripts } from "@/lib/chat-turn-persistence";
import { emptyTranscript, fromWire, toWire, type WireItem } from "@/lib/transcript";

const mocks = vi.hoisted(() => ({ apiJson: vi.fn(), apiStream: vi.fn(), promoteHeld: null as Promise<void> | null }));
vi.mock("@/lib/api", async () => {
  const actual = await vi.importActual<typeof import("@/lib/api")>("@/lib/api");
  return { ...actual, apiJson: mocks.apiJson, apiStream: mocks.apiStream };
});
// The window-scope promotion is a native IPC round trip; a test can hold it open to widen that window.
vi.mock("@/lib/chat-window-client", async () => {
  const actual = await vi.importActual<typeof import("@/lib/chat-window-client")>("@/lib/chat-window-client");
  return { ...actual, promoteChatWindowScope: async (from: string, to: string) => {
    await mocks.promoteHeld;
    return actual.promoteChatWindowScope(from, to);
  } };
});

const PARENT_CLI = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa";
const NEW_CLI = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb";
const PARENT_TURN = "11111111-1111-4111-8111-111111111111";
const shared = { agent_id: null, brand: "claude", model: null, account_id: null, effort: null, fast: null,
  project_id: null, adhoc_workdir: null, title: "t", created_at: "2026-11-21T00:00:00Z", parent_session_id: null };
const PARENT_ID = 133;
const NEW_ID = 134;

type ActiveTurn = { turn_id: string; session_id: string; cli_session_id: string; brand: string; state: string; last_seq: number };
let rows: ChatSession[];
let stored: Map<number, { items: WireItem[]; ids: number[] }>;
let rowIds: number;
let active: ActiveTurn[];
let turnId: string;
let streams: { body: Record<string, unknown>; onLine: (line: string) => void; onHeaders: (id: string | null) => void; finish: () => void }[];
let root: Root | undefined;
let state: ReturnType<typeof useChatSession> | null;
const approvalModeRef: { current: ApprovalMode } = { current: "ask" };

// The parent's first turn, ending in a done with a branch point: what "branch here" copies into the new chat.
const parentItems = (): WireItem[] => toWire(checkpointTurn({ ...emptyTranscript, items: [
  { id: "u-1", kind: "user", text: "q1" },
  { id: `turn:${PARENT_TURN}:2`, kind: "text", text: "a1" },
  { id: `turn:${PARENT_TURN}:3`, kind: "done", forkAnchor: "cccccccc-cccc-4ccc-8ccc-cccccccccccc" },
] }, { id: PARENT_TURN, seq: 3, settled: true }).items);

let rowSeq = 0;
const head = (id: number) => {
  const chat = stored.get(id);
  return { count: chat?.items.length ?? 0, last_id: chat?.ids.at(-1) ?? null };
};
const listed = () => rows.filter((row) => !row.cli_session_id.startsWith("reserved:")).map((row) => ({ ...row }));

// The backend's contract for the calls a first turn makes (reserve, finalize, snapshot, guarded patch).
function backend(method: string, path: string, body: any): unknown {
  if (method === "POST" && path === "/chat/sessions/reserve") {
    const row = { ...shared, ...body, id: rowIds++, cli_session_id: `reserved:${crypto.randomUUID()}` } as ChatSession;
    rows.push(row);
    return { ...row };
  }
  const finalize = /^\/chat\/sessions\/(\d+)\/finalize$/.exec(path);
  if (method === "POST" && finalize) {
    const row = rows.find((candidate) => candidate.id === Number(finalize[1]))!;
    row.cli_session_id = body.cli_session_id;
    return { ...row };
  }
  if (method === "GET" && path === "/chat/sessions") return listed();
  const snapshot = /^\/chat\/sessions\/(\d+)\/messages\/snapshot$/.exec(path);
  if (method === "GET" && snapshot) return { items: structuredClone(stored.get(Number(snapshot[1]))?.items ?? []), ...head(Number(snapshot[1])) };
  const messages = /^\/chat\/sessions\/(\d+)\/messages$/.exec(path);
  if (method === "GET" && messages) return structuredClone(stored.get(Number(messages[1]))?.items ?? []);
  if (method === "PATCH" && messages) {
    const id = Number(messages[1]);
    const current = head(id);
    if (current.count !== body.expected_count || current.last_id !== body.expected_last_id) throw new ApiError(409, "conflict");
    const chat = stored.get(id) ?? { items: [], ids: [] };
    stored.set(id, {
      items: [...chat.items.slice(0, body.from_seq), ...structuredClone(body.items)],
      ids: [...chat.ids.slice(0, body.from_seq), ...body.items.map(() => ++rowSeq)],
    });
    return head(id);
  }
  throw new Error(`Unexpected ${method} ${path}`);
}

function Harness({ fork }: { fork?: Parameters<typeof useChatSession>[0]["fork"] }) {
  state = useChatSession({ approvalModeRef, sessionId: null, draftId: 7, sessions: listed(), projects: [], fork,
    onSessionCreated: vi.fn(), onSessionPersisted: vi.fn(),
    // The sidebar's reload: a fresh chat list, then discovery over it.
    onSessionsChanged: () => { void recoverChatTurns(listed()); } });
  return null;
}

beforeEach(() => {
  localStorage.clear();
  savedTranscripts.clear();
  resetSessionSlotsForTests();
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  rows = [{ ...shared, id: PARENT_ID, cli_session_id: PARENT_CLI }];
  rowIds = NEW_ID;
  stored = new Map([[PARENT_ID, { items: parentItems(), ids: parentItems().map(() => ++rowSeq) }]]);
  active = [];
  turnId = crypto.randomUUID();
  streams = [];
  state = null;
  mocks.promoteHeld = null;
  mocks.apiJson.mockReset(); mocks.apiStream.mockReset();
  mocks.apiJson.mockImplementation(async (service: string, method: string, path: string, body: unknown) => {
    if (service !== "gateway") return backend(method, path, body);
    if (path === "/v1/chat/turns?active=1") {
      // The listing is taken now and reaches the client a moment later, after the sender's own ack.
      const listing = structuredClone(active);
      await new Promise((resolve) => setTimeout(resolve, 0));
      return listing;
    }
    const ack = /^\/v1\/chat\/turns\/([^/]+)\/ack$/.exec(path);
    if (method === "POST" && ack) {
      const index = active.findIndex((turn) => turn.turn_id === decodeURIComponent(ack[1]));
      if (index < 0) throw new ApiError(404, "turn not found");
      active.splice(index, 1);
      return undefined;
    }
    throw new Error(`Unexpected gateway ${method} ${path}`);
  });
  mocks.apiStream.mockImplementation((_service: string, method: string, _path: string, body: unknown,
    onLine: (line: string) => void, onHeaders: (id: string | null) => void) => {
    let finish!: () => void;
    const done = new Promise<void>((resolve) => { finish = resolve; });
    if (method === "POST") streams.push({ body: body as Record<string, unknown>, onLine, onHeaders, finish });
    else finish();
    return { done, cancel: vi.fn(async () => undefined) };
  });
});
afterEach(async () => {
  if (root) await act(async () => root?.unmount());
  root = undefined;
  document.body.innerHTML = "";
});

async function sendFirstTurn(branch: boolean, whileSaving?: () => Promise<void>): Promise<unknown> {
  const container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  const fork = branch ? { parentSessionId: PARENT_ID, items: fromWire(parentItems()), prompt: "", autoSend: false } : undefined;
  act(() => root!.render(<Harness fork={fork} />));
  await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });
  let sent!: Promise<unknown>;
  act(() => { sent = state!.send("next question", brandTarget("claude"), null, () => true); });
  await act(async () => { await vi.waitFor(() => expect(streams).toHaveLength(1)); });
  const stream = streams[0];
  if (branch) expect(stream.body.fork).toMatchObject({ cli_session_id: PARENT_CLI, anchor: "cccccccc-cccc-4ccc-8ccc-cccccccccccc" });
  else expect(stream.body).not.toHaveProperty("fork");
  active.push({ turn_id: turnId, session_id: String(stream.body.session_id), cli_session_id: "", brand: "claude", state: "running", last_seq: 0 });
  await act(async () => {
    stream.onHeaders(turnId);
    stream.onLine(JSON.stringify({ seq: 1, type: "session", cli_session_id: NEW_CLI, ...(branch ? { fork_mode: "session" } : {}) }));
    active[0].cli_session_id = NEW_CLI;
    stream.onLine(JSON.stringify({ seq: 2, type: "text", delta: "answer" }));
    stream.onLine(JSON.stringify({ seq: 3, type: "done", cli_session_id: NEW_CLI, fork_anchor: "dddddddd-dddd-4ddd-8ddd-dddddddddddd" }));
    active[0].state = "done"; active[0].last_seq = 3;
    stream.finish();
    await whileSaving?.();
    await sent;
  });
  await act(async () => { await new Promise((resolve) => setTimeout(resolve, 20)); });
  return sent;
}

function expectSavedOnce(branch: boolean) {
  // Discovery did list the turn (the case this guards) ...
  expect(mocks.apiJson.mock.calls.filter((call) => call[2] === "/v1/chat/turns?active=1").length).toBeGreaterThanOrEqual(1);
  // ... and left it to the sender: one ack, and no reading or writing the new chat on the turn's behalf.
  const acks = mocks.apiJson.mock.calls.filter((call) => String(call[2]).endsWith("/ack"));
  expect(acks).toHaveLength(1);
  expect(mocks.apiJson.mock.calls.filter((call) => call[1] === "GET" && call[2] === `/chat/sessions/${NEW_ID}/messages`)).toHaveLength(0);
  // Nothing left behind for the new chat's view to show.
  expect(getManagedChatTurn(`session:${NEW_ID}`)).toBeUndefined();
  expect(state!.persistError).toBeNull();
  // One write: the first turn's whole transcript, copied history included; the parent is untouched.
  const writes = mocks.apiJson.mock.calls.filter((call) => call[1] === "PATCH");
  expect(writes.map((call) => call[2])).toEqual([`/chat/sessions/${NEW_ID}/messages`]);
  expect(stored.get(NEW_ID)!.items.map((item) => item.kind)).toEqual(branch
    ? ["user", "text", "done", "user", "text", "done"] : ["user", "text", "done"]);
  expect(stored.get(PARENT_ID)!.items).toEqual(parentItems());
}

it.each([
  ["a new chat", false],
  ["a branch (H2.8c: offered the parent's session)", true],
])("the first turn of %s ends saved, with nothing left to review", async (_name, branch) => {
  expect(await sendFirstTurn(branch)).toEqual({ ok: true });
  expectSavedOnce(branch);
});

it.each([
  ["a new chat", false],
  ["a branch", true],
])("discovery leaves the first turn of %s alone while it moves from its draft key to the chat's key", async (_name, branch) => {
  let release!: () => void;
  mocks.promoteHeld = new Promise<void>((resolve) => { release = resolve; });
  const sent = await sendFirstTurn(branch, async () => {
    // The row is finalized and the list reloaded; the turn is still filed under its draft key. Discovery's
    // listing (still showing the unacked turn) arrives and is fully handled before the move completes.
    await vi.waitFor(() => expect(mocks.apiJson.mock.calls.some((call) => call[2] === "/v1/chat/turns?active=1")).toBe(true));
    await new Promise((resolve) => setTimeout(resolve, 20));
    expect(active).toHaveLength(1);
    release();
  });
  expect(sent).toEqual({ ok: true });
  expectSavedOnce(branch);
});
