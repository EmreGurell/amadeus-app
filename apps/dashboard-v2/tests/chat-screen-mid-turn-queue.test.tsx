// @vitest-environment jsdom
import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { ApiError, type ChatSession } from "@/lib/api";
import { resetSessionSlotsForTests } from "@/lib/session-ref";
import type { WireItem } from "@/lib/transcript";

// N41 end to end in the mounted ChatScreen: the effect that hands the head of the queue to the running turn
// (POST /v1/chat/turns/{id}/input), drops it from the queue when the transcript shows the model started on it,
// and puts whatever is still handed over back in the queue when the turn ends, next to pumpQueue.

const mocks = vi.hoisted(() => ({ apiJson: vi.fn(), apiStream: vi.fn() }));
vi.mock("@tauri-apps/api/core", () => ({ invoke: vi.fn(async () => null) }));
vi.mock("@tauri-apps/api/event", () => ({ listen: vi.fn(async () => () => {}) }));
vi.mock("@tauri-apps/plugin-opener", () => ({ openUrl: vi.fn() }));
vi.mock("voice-glow", () => ({ VoiceBeam: ({ children }: { children?: ReactNode }) => <>{children}</> }));vi.mock("@/lib/api", async () => {
  const actual = await vi.importActual<typeof import("@/lib/api")>("@/lib/api");
  return { ...actual, apiJson: mocks.apiJson, apiStream: mocks.apiStream };
});
import { ChatScreen } from "@/components/app/chat-screen";
import { getMessageQueueState, messageQueueKey, updateMessageQueue } from "@/components/app/message-queue";

type Stream = { path: string; body: Record<string, unknown>; onLine: (line: string) => void;
  onHeaders: (id: string | null) => void; finish: () => void };
type InputCall = { turnId: string; id: string; prompt: string };
type InputAnswer = () => Promise<unknown>;

let root: Root | undefined;
let container: HTMLDivElement;
let streams: Stream[];
let messages: WireItem[];
let inputCalls: InputCall[];
let inputAnswer: (call: InputCall) => Promise<unknown>;
let sessionId = 100;
let row: ChatSession;

const accepted = (call: InputCall) => Promise.resolve({ status: "accepted", input_id: call.id });
const refused = () => Promise.reject(new ApiError(409, '{"status":"refused","reason":"attachments"}'));

beforeEach(() => {
  localStorage.clear();
  resetSessionSlotsForTests();
  vi.stubGlobal("matchMedia", (query: string) => ({ matches: false, media: query, addEventListener() {}, removeEventListener() {},
    addListener() {}, removeListener() {} }));
  vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
  Element.prototype.scrollIntoView = () => {};
  mocks.apiJson.mockReset(); mocks.apiStream.mockReset();
  streams = []; messages = []; inputCalls = []; inputAnswer = accepted;
  // A fresh chat per test: the queue lives in module memory, keyed by the chat.
  sessionId += 1;
  row = { id: sessionId, agent_id: null, brand: "claude", model: null, account_id: null, effort: null, fast: null,
    project_id: null, adhoc_workdir: null, cli_session_id: "cli-1", title: "Chat", created_at: "2026-10-28T10:00:00.000Z",
    parent_session_id: null };
  mocks.apiJson.mockImplementation((_service: string, method: string, path: string, body: unknown) => {
    if (method === "GET" && path.endsWith("/messages")) return Promise.resolve([...messages]);
    if (method === "GET" && path.endsWith("/messages/snapshot")) return Promise.resolve({ items: [...messages], count: messages.length, last_id: null });
    if (method === "PATCH" && path.endsWith("/messages")) {
      const patch = body as { from_seq: number; items: WireItem[] };
      messages = [...messages.slice(0, patch.from_seq), ...patch.items];
      return Promise.resolve({ count: messages.length, last_id: messages.length || null });
    }
    const input = /^\/v1\/chat\/turns\/([^/]+)\/input$/.exec(path);
    if (method === "POST" && input) {
      const { client_message_id: id, prompt } = body as { client_message_id: string; prompt: string };
      const call = { turnId: decodeURIComponent(input[1]), id, prompt };
      inputCalls.push(call);
      return inputAnswer(call);
    }
    if (method === "POST" && /\/(ack|cancel)$/.test(path)) return Promise.resolve(undefined);
    // Catalogs the screen loads (skills, accounts, agents, ...): nothing configured.
    if (method === "GET") return Promise.resolve([]);
    return Promise.reject(new Error(`Unexpected request: ${method} ${path}`));
  });
  mocks.apiStream.mockImplementation((_service: string, _method: string, path: string, body: unknown,
    onLine: (line: string) => void, onHeaders: (id: string | null) => void) => {
    let finish!: () => void;
    const finished = new Promise<void>((resolve) => { finish = resolve; });
    streams.push({ path, body: body as Record<string, unknown>, onLine, onHeaders, finish });
    return { done: finished, cancel: vi.fn(async () => undefined) };
  });
});
afterEach(async () => {
  if (root) await act(async () => root?.unmount());
  root = undefined;
  document.body.innerHTML = "";
  vi.unstubAllGlobals();
});

const settle = (ms = 0) => act(async () => { await new Promise((resolve) => setTimeout(resolve, ms)); });
const queue = () => getMessageQueueState(messageQueueKey(row.id, 1));
const turnStreams = () => streams.filter((stream) => stream.path === "/v1/chat/stream");
const queueText = () => container.querySelector("[data-message-queue], ul")?.textContent ?? "";
const removeButtons = () => container.querySelectorAll('button[aria-label="Kuyruktan kaldır"]');

async function mount() {
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  const noop = vi.fn();
  await act(async () => root?.render(<ChatScreen sessionId={row.id} draftId={1} sessions={[row]} projects={[]}
    onSessionCreated={noop} onTranscriptAttachmentIdsChanged={noop} onSessionsChanged={noop} onForkEdit={noop}
    onForkBranch={noop} onForkAutoSendStarted={() => false} openSettings={noop} rightPanelOpen={false}
    onOpenRightPanel={noop} onOpenCustomize={noop} />));
  await settle(20);
}

// Types into the composer and submits it, the way Enter does.
async function type(text: string) {
  const textarea = container.querySelector("textarea")!;
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(textarea, text);
    textarea.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await act(async () => { textarea.form!.requestSubmit(); });
  await settle();
}

// Sends the first message and opens its turn (the gateway names it T1).
async function startTurn(prompt = "ilk iş") {
  await type(prompt);
  await vi.waitFor(() => expect(turnStreams()).toHaveLength(1));
  const stream = turnStreams()[0];
  await act(async () => { stream.onHeaders("T1"); });
  await event(stream, { seq: 1, type: "text", delta: "önce" });
  return stream;
}
async function event(stream: Stream, value: object) {
  await act(async () => { stream.onLine(JSON.stringify(value)); });
  await settle();
}
async function endTurn(stream: Stream, extra: object = {}) {
  await act(async () => {
    stream.onLine(JSON.stringify({ seq: 90, type: "done", cli_session_id: "cli-1", ...extra }));
    stream.finish();
  });
  await settle(20);
}

it("hands a message typed during the turn to it once, shows it inside the turn, and never sends it again", async () => {
  await mount();
  const stream = await startTurn();
  await type("ek bilgi");
  await vi.waitFor(() => expect(inputCalls).toHaveLength(1));
  const id = inputCalls[0].id;
  expect(inputCalls[0]).toEqual({ turnId: "T1", id, prompt: "ek bilgi" });
  await vi.waitFor(() => expect(queue().items[0]).toMatchObject({ id, delivery: "delivered" }));
  expect(queueText()).toContain("Tura iletildi");
  expect(removeButtons()).toHaveLength(0);

  await event(stream, { seq: 2, type: "user_message", delta: "ek bilgi", input_id: id });
  expect(queue().items).toHaveLength(0);
  // In the transcript as the mid-turn bubble, with no actions of its own.
  const bubble = container.querySelector("[data-mid-turn-user]");
  expect(bubble?.textContent).toBe("ek bilgi");
  expect(bubble?.querySelectorAll("button")).toHaveLength(0);

  await event(stream, { seq: 3, type: "text", delta: "sonra" });
  await endTurn(stream);
  await settle(50);
  // One turn: only its opener offers edit and branch.
  expect(container.querySelectorAll('button[aria-label="Düzenle ve yeniden gönder"]')).toHaveLength(1);
  expect(container.querySelectorAll('button[aria-label="Buradan dallan"]')).toHaveLength(1);
  expect(turnStreams()).toHaveLength(1);
  expect(inputCalls).toHaveLength(1);
  expect(messages.map((item) => item.id)).toContain(id);
});

it("sends a handed-over message the model never started on as a turn of its own, once", async () => {
  await mount();
  const stream = await startTurn();
  await type("ek bilgi");
  await vi.waitFor(() => expect(queue().items[0]?.delivery).toBe("delivered"));
  const id = inputCalls[0].id;
  await endTurn(stream, { unprocessed_inputs: [id] });
  await vi.waitFor(() => expect(turnStreams()).toHaveLength(2));
  expect(turnStreams()[1].body).toMatchObject({ prompt: "ek bilgi", client_message_id: id });
  await settle(50);
  expect(turnStreams()).toHaveLength(2);
  expect(inputCalls).toHaveLength(1);
});

it("keeps a refused message in the queue, does not post it again in that turn, and sends it as the next turn", async () => {
  inputAnswer = refused;
  await mount();
  const stream = await startTurn();
  await type("ek bilgi");
  await vi.waitFor(() => expect(inputCalls).toHaveLength(1));
  await settle(20);
  expect(queue().items).toHaveLength(1);
  expect(queue().items[0].delivery).toBeUndefined();
  expect(removeButtons()).toHaveLength(1);
  // More text and more events in the same turn: no second try.
  await type("bir şey daha");
  await event(stream, { seq: 2, type: "text", delta: " devam" });
  await settle(20);
  expect(inputCalls).toHaveLength(1);

  await endTurn(stream);
  await vi.waitFor(() => expect(turnStreams()).toHaveLength(2));
  expect(turnStreams()[1].body).toMatchObject({ prompt: "ek bilgi" });
  expect(inputCalls).toHaveLength(1);
});

it("neither loses nor doubles a message whose 202 arrives after the turn's done", async () => {
  let answer!: () => void;
  inputAnswer = (call) => new Promise((resolve) => { answer = () => resolve({ status: "accepted", input_id: call.id }); });
  await mount();
  const stream = await startTurn();
  await type("ek bilgi");
  await vi.waitFor(() => expect(inputCalls).toHaveLength(1));
  const id = inputCalls[0].id;
  expect(queue().items[0]).toMatchObject({ id, delivery: "sending" });
  expect(queueText()).toContain("İletiliyor");

  // The gateway wrote it but the process ended first: done lists it, then the late 202 comes in.
  await endTurn(stream, { unprocessed_inputs: [id] });
  await act(async () => { answer(); });
  await settle(50);
  const sent = turnStreams().slice(1).filter((s) => s.body.prompt === "ek bilgi");
  expect(sent).toHaveLength(1);
  expect(queue().items).toHaveLength(0);
  expect(inputCalls).toHaveLength(1);
});

it("neither loses nor doubles a message the model started on before the late 202", async () => {
  let answer!: () => void;
  inputAnswer = (call) => new Promise((resolve) => { answer = () => resolve({ status: "accepted", input_id: call.id }); });
  await mount();
  const stream = await startTurn();
  await type("ek bilgi");
  await vi.waitFor(() => expect(inputCalls).toHaveLength(1));
  const id = inputCalls[0].id;
  await event(stream, { seq: 2, type: "user_message", delta: "ek bilgi", input_id: id });
  expect(queue().items).toHaveLength(0);
  await endTurn(stream);
  await act(async () => { answer(); });
  await settle(50);
  expect(turnStreams()).toHaveLength(1);
  expect(queue().items).toHaveLength(0);
});

it("does not post again after the turn ended during a retry wait, and sends the message as the next turn once", async () => {
  inputAnswer = () => Promise.reject(new ApiError(0, "network"));
  await mount();
  const stream = await startTurn();
  await type("ek bilgi");
  await vi.waitFor(() => expect(inputCalls).toHaveLength(1));
  await endTurn(stream);
  // Past the first retry delay (500 ms): the turn is over, nothing more goes to it.
  await settle(700);
  expect(inputCalls).toHaveLength(1);
  const sent = turnStreams().slice(1).filter((s) => s.body.prompt === "ek bilgi");
  expect(sent).toHaveLength(1);
  expect(queue().items).toHaveLength(0);
});

it("turns a handed-over message back into an ordinary queued one when the user stops the turn", async () => {
  await mount();
  const stream = await startTurn();
  await type("ek bilgi");
  await vi.waitFor(() => expect(queue().items[0]?.delivery).toBe("delivered"));
  const stop = container.querySelector<HTMLButtonElement>('button[aria-label="Durdur"]');
  expect(stop).toBeTruthy();
  await act(async () => { stop!.click(); });
  await settle(20);
  // Stopping pauses the queue, as before; the message is an ordinary one that can be removed again.
  expect(queue().paused).toBe(true);
  expect(queue().items).toHaveLength(1);
  expect(queue().items[0].delivery).toBeUndefined();
  await act(async () => { stream.onLine(JSON.stringify({ seq: 2, type: "stopped" })); stream.finish(); });
  await settle(50);
  expect(queue().items[0].delivery).toBeUndefined();
  expect(removeButtons()).toHaveLength(1);
  expect(turnStreams()).toHaveLength(1);
  expect(inputCalls).toHaveLength(1);
});

it("does not hand a plain message to the turn while one with files waits ahead of it", async () => {
  await mount();
  const stream = await startTurn();
  const key = messageQueueKey(row.id, 1);
  await act(async () => {
    updateMessageQueue(key, { type: "enqueue", message: { id: "with-file", text: "dosyaya bak",
      attachments: [{ id: "att-1", name: "a.txt", kind: "text", mime: "text/plain", size: 1 }] } });
  });
  await type("düz mesaj");
  await event(stream, { seq: 2, type: "text", delta: " devam" });
  await settle(20);
  expect(inputCalls).toHaveLength(0);
  expect(queue().items.map((item) => item.delivery)).toEqual([undefined, undefined]);
  await endTurn(stream);
});
