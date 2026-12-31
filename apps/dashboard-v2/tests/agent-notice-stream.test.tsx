// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { useChatSession } from "@/hooks/use-chat-session";
import { brandTarget } from "@/components/app/model-picker";
import type { ChatSession } from "@/lib/api";
import { recoverChatTurns } from "@/lib/chat-turn-recovery";
import { finishChatTurn, getManagedChatTurn } from "@/lib/chat-turn-manager";
import { toWire, type WireItem } from "@/lib/transcript";

// H7.3a-2: which notices reach the system notification. A turn's own stream is live; loading a chat and the part of a
// recovered turn that was there before it was found are history.
const mocks = vi.hoisted(() => ({ apiJson: vi.fn(), apiStream: vi.fn(), notify: vi.fn() }));
vi.mock("@/lib/api", async () => ({ ...await vi.importActual<typeof import("@/lib/api")>("@/lib/api"),
  apiJson: mocks.apiJson, apiStream: mocks.apiStream }));
vi.mock("@/lib/desktop-bridge", async () => ({ ...await vi.importActual<typeof import("@/lib/desktop-bridge")>("@/lib/desktop-bridge"),
  notifyAgentNotice: mocks.notify }));

let id = 600;
let row: ChatSession;
let sessions: ChatSession[];
let items: WireItem[];
let running: { turn_id: string; session_id: string; cli_session_id: string; brand: string; state: string; last_seq: number }[];
let streams: { line: (value: object) => void; end: () => void }[];
let root: Root | undefined;
let state: ReturnType<typeof useChatSession>;
const notice = (seq: number, noticeId: string, message: string) => ({ type: "user_notice", seq, id: noticeId, message, at: "2026-12-09T10:05:00Z" });

function Harness() {
  state = useChatSession({ sessionId: row.id, draftId: 1, sessions, projects: [],
    onSessionCreated: () => {}, onSessionPersisted: () => {}, onSessionsChanged: () => {} });
  return null;
}
async function open() {
  root = createRoot(document.body.appendChild(document.createElement("div")));
  await act(async () => root!.render(<Harness />));
}

beforeEach(() => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  id += 1;
  localStorage.clear();
  mocks.apiJson.mockReset(); mocks.apiStream.mockReset(); mocks.notify.mockReset().mockResolvedValue(undefined);
  vi.spyOn(document, "hasFocus").mockReturnValue(false);
  row = { id, agent_id: null, brand: "claude", model: null, account_id: null, effort: null, fast: null, project_id: null,
    adhoc_workdir: null, cli_session_id: `cli-${id}`, title: "Paketleme", created_at: "2026-12-09T00:00:00Z", parent_session_id: null };
  sessions = [row];
  running = []; streams = [];
  items = toWire([{ id: `u-${id}`, kind: "user", text: "derle" },
    { id: `n-${id}`, kind: "user_notice", text: "eski haber", noticeId: `ntc_old_${id}`, at: "2026-12-09T09:00:00Z" }]);
  mocks.apiJson.mockImplementation(async (_service: string, method: string, path: string, body: any) => {
    if (path === "/v1/chat/turns?active=1") return running;
    if (path.endsWith("/snapshot")) return { items: structuredClone(items), count: items.length, last_id: items.length || null };
    if (method === "GET" && path.endsWith("/messages")) return structuredClone(items);
    if (method === "PATCH") {
      items = [...items.slice(0, body.from_seq), ...structuredClone(body.items)];
      return { count: items.length, last_id: items.length || null };
    }
    return undefined;
  });
  mocks.apiStream.mockImplementation((_service: string, _method: string, _path: string, _body: unknown,
    onLine: (line: string) => void, onHeaders?: (turnId: string | null) => void) => {
    let end!: () => void;
    const done = new Promise<void>((resolve) => { end = resolve; });
    onHeaders?.(`turn-${id}`);
    streams.push({ line: (value) => onLine(JSON.stringify(value)), end });
    return { done, cancel: vi.fn() };
  });
});
afterEach(async () => {
  if (root) await act(async () => root!.unmount());
  root = undefined;
  const turn = getManagedChatTurn(`session:${id}`);
  if (turn && !turn.sending) { turn.persistError = null; finishChatTurn(turn); }
  document.body.innerHTML = "";
  vi.restoreAllMocks();
});

it("notifies a notice of a running turn under the chat's name, and nothing when the chat is loaded", async () => {
  await open();
  expect(state.items.some((item) => item.kind === "user_notice")).toBe(true);
  expect(mocks.notify).not.toHaveBeenCalled();
  let sent!: ReturnType<typeof state.send>;
  act(() => { sent = state.send("devam", brandTarget("claude"), null, () => true); });
  await act(async () => { await vi.waitFor(() => expect(streams).toHaveLength(1)); });
  act(() => streams[0]!.line(notice(1, `ntc_live_${id}`, "Testler geçti")));
  expect(mocks.notify.mock.calls).toEqual([[`ntc_live_${id}`, "Paketleme", "Testler geçti", id]]);
  // A reconnect sends the same event again.
  act(() => streams[0]!.line(notice(1, `ntc_live_${id}`, "Testler geçti")));
  expect(mocks.notify).toHaveBeenCalledTimes(1);
  await act(async () => { streams[0]!.line({ type: "done", seq: 2 }); streams[0]!.end(); await sent; });
  expect(items.filter((item) => item.kind === "user_notice")).toHaveLength(2);
});

// H7.3c-2: the two streams a user_file reaches the notification from, the same ones.
it("notifies files handed to the person from a running and from a recovered turn, without their names", async () => {
  const file = (seq: number, fileId: string) => ({ type: "user_file", seq, id: fileId, at: "2026-12-10T10:05:00Z", caption: "gizli not",
    files: [{ attachment_id: "a".repeat(32), name: "gizli.pdf", mime: "application/pdf", size: 5 }] });
  await open();
  let sent!: ReturnType<typeof state.send>;
  act(() => { sent = state.send("devam", brandTarget("claude"), null, () => true); });
  await act(async () => { await vi.waitFor(() => expect(streams).toHaveLength(1)); });
  act(() => streams[0]!.line(file(1, `fil_live_${id}`)));
  expect(mocks.notify.mock.calls).toEqual([[`fil_live_${id}`, "Paketleme", "Bir dosya gönderildi", id]]);
  await act(async () => { streams[0]!.line({ type: "done", seq: 2 }); streams[0]!.end(); await sent; });
  // Saved with its attachments: what the backend queues for release when the chat is deleted.
  expect(items.find((item) => item.kind === "user_file")?.attachments).toMatchObject([{ id: "a".repeat(32), name: "gizli.pdf" }]);
});

// H7.3d-2: a page the model shows takes the same way, and is saved with its attachment like a file.
it("notifies a page from a running turn, without its title", async () => {
  await open();
  let sent!: ReturnType<typeof state.send>;
  act(() => { sent = state.send("devam", brandTarget("claude"), null, () => true); });
  await act(async () => { await vi.waitFor(() => expect(streams).toHaveLength(1)); });
  act(() => streams[0]!.line({ type: "user_artifact", seq: 1, id: `uar_live_${id}`, artifact_id: "art_0123456789abcdef", version: 1,
    title: "gizli başlık", attachment_id: "a".repeat(32), size: 5, at: "2026-12-10T10:05:00Z" }));
  expect(mocks.notify.mock.calls).toEqual([[`uar_live_${id}`, "Paketleme", "Bir sayfa hazırlandı", id]]);
  await act(async () => { streams[0]!.line({ type: "done", seq: 2 }); streams[0]!.end(); await sent; });
  expect(items.find((item) => item.kind === "user_artifact")?.attachments).toMatchObject([{ id: "a".repeat(32), name: "gizli başlık.html" }]);
});

it("a recovered turn notifies the files sent after it was found", async () => {
  running = [{ turn_id: `turn-${id}`, session_id: `gw-${id}`, cli_session_id: row.cli_session_id, brand: "claude", state: "running", last_seq: 4 }];
  await recoverChatTurns(sessions);
  await vi.waitFor(() => expect(streams).toHaveLength(1));
  const turn = getManagedChatTurn(`session:${id}`)!;
  for (const [seq, name] of [[4, "before"], [5, "after"]] as const) {
    streams[0]!.line({ type: "user_file", seq, id: `fil_${name}_${id}`, files: [{ attachment_id: `${name}`, name: "a.txt", mime: "text/plain", size: 1 }] });
  }
  expect(mocks.notify.mock.calls).toEqual([[`fil_after_${id}`, "Paketleme", "Bir dosya gönderildi", id]]);
  streams[0]!.line({ type: "done", seq: 6 });
  streams[0]!.end();
  await turn.completion;
});

it("a recovered turn notifies only what was sent after it was found; its replayed part is history", async () => {
  running = [{ turn_id: `turn-${id}`, session_id: `gw-${id}`, cli_session_id: row.cli_session_id, brand: "claude", state: "running", last_seq: 4 }];
  await recoverChatTurns(sessions);
  await vi.waitFor(() => expect(streams).toHaveLength(1));
  const turn = getManagedChatTurn(`session:${id}`)!;
  streams[0]!.line(notice(3, `ntc_a_${id}`, "bulunmadan önce"));
  streams[0]!.line(notice(4, `ntc_b_${id}`, "tam sınırda"));
  expect(mocks.notify).not.toHaveBeenCalled();
  streams[0]!.line(notice(5, `ntc_c_${id}`, "canlı"));
  expect(mocks.notify.mock.calls).toEqual([[`ntc_c_${id}`, "Paketleme", "canlı", id]]);
  expect(turn.transcript.items.filter((item) => item.kind === "user_notice")).toHaveLength(4);
  streams[0]!.line({ type: "done", seq: 6 });
  streams[0]!.end();
  await turn.completion;
});

// H7.2e: a notice on the chat's own stream (the model's "wakeup set" line) tells the wakeup strip to read again.
it("hints the chat's wakeup strip when a notice comes on its stream, and not when the chat is only loaded", async () => {
  const { subscribeChatNoticeHints } = await import("@/lib/chat-wakeup");
  const hints: number[] = [];
  const unsubscribe = subscribeChatNoticeHints((sessionId) => hints.push(sessionId));
  try {
    await open();
    expect(hints).toEqual([]);
    let sent!: ReturnType<typeof state.send>;
    act(() => { sent = state.send("devam", brandTarget("claude"), null, () => true); });
    await act(async () => { await vi.waitFor(() => expect(streams).toHaveLength(1)); });
    act(() => streams[0]!.line({ type: "text", seq: 1, delta: "tamam" }));
    expect(hints).toEqual([]);
    act(() => streams[0]!.line(notice(2, `ntc_wake_${id}`, "derleme bitti mi: 14:05'te uyanacak")));
    expect(hints).toEqual([row.id]);
    await act(async () => { streams[0]!.line({ type: "done", seq: 3 }); streams[0]!.end(); await sent; });
  } finally { unsubscribe(); }
});
