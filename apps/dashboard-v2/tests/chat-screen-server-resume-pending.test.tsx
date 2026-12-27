// @vitest-environment jsdom
import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import type { ChatSession } from "@/lib/api";
import { resetSessionSlotsForTests, shellSession } from "@/lib/session-ref";
import type { WireItem } from "@/lib/transcript";

// VPS-2a fix 1, item 2, in the mounted ChatScreen of a chat on a server: while that server's meta has not answered
// (it may own the resume), a stored due intent of the app's own is not sent through the real send path. A valid
// "no" sends as today, "yes" drops it unsent, a failed read from a server never heard say yes is today's behaviour.
// Item 1: a limit shown while the server owned the resume never gets an intent of the app's own after a later "no".

const mocks = vi.hoisted(() => ({ apiJson: vi.fn(), apiStream: vi.fn() }));
vi.mock("@tauri-apps/api/core", () => ({ invoke: vi.fn(async () => null) }));
vi.mock("@tauri-apps/api/event", () => ({ listen: vi.fn(async () => () => {}) }));
vi.mock("@tauri-apps/plugin-opener", () => ({ openUrl: vi.fn() }));
vi.mock("voice-glow", () => ({ VoiceBeam: ({ children }: { children?: ReactNode }) => <>{children}</> }));vi.mock("@/lib/api", async () => {
  const actual = await vi.importActual<typeof import("@/lib/api")>("@/lib/api");
  return { ...actual, apiJson: mocks.apiJson, apiStream: mocks.apiStream };
});
import { ChatScreen } from "@/components/app/chat-screen";
import { CONTINUE_PROMPT, getResumeIntent, listResumeIntents, reloadResumeIntents, runResumeClock } from "@/lib/usage-limit-resume";
import { resetAccountLabelsForTests } from "@/hooks/use-account-labels";
import { resetServerResumeCapabilityForTests } from "@/lib/chat-resume-server";

// An account id shaped like an email address: it must never be drawn (fix 1, item 4).
const ACCOUNT = "limit.person@example.com";

type Stream = { path: string; body: Record<string, unknown>; onLine: (line: string) => void;
  onHeaders: (id: string | null) => void; finish: () => void };

let root: Root | undefined;
let container: HTMLDivElement;
let streams: Stream[];
let messages: WireItem[];
let sessionId = 500;
let row: ChatSession;
let meta: { mode: "no" | "yes" | "hang" | "fail"; answer?: (capable: boolean) => void; fail?: () => void; calls: number };

beforeEach(() => {
  localStorage.clear();
  reloadResumeIntents();
  resetAccountLabelsForTests();
  resetSessionSlotsForTests();
  vi.stubGlobal("matchMedia", (query: string) => ({ matches: false, media: query, addEventListener() {}, removeEventListener() {},
    addListener() {}, removeListener() {} }));
  vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
  Element.prototype.scrollIntoView = () => {};
  mocks.apiJson.mockReset(); mocks.apiStream.mockReset();
  streams = []; messages = [];
  sessionId += 1;
  row = shellSession("srv", { id: sessionId, agent_id: null, brand: "claude", model: null, account_id: null, effort: null, fast: null,
    project_id: null, adhoc_workdir: null, cli_session_id: "cli-1", title: "Chat", created_at: "2026-10-28T10:00:00.000Z",
    parent_session_id: null });
  meta = { mode: "no", calls: 0 };
  resetServerResumeCapabilityForTests();
  mocks.apiJson.mockImplementation((_service: string, method: string, path: string, body: unknown) => {
    if (path === "/v1/meta") {
      meta.calls += 1;
      const answer = (capable: boolean) => ({ api_version: 1, min_client_api: 1, gateway_version: "x",
        capabilities: ["chat.stream", ...(capable ? ["chat.resume"] : [])] });
      if (meta.mode === "no" || meta.mode === "yes") return Promise.resolve(answer(meta.mode === "yes"));
      return new Promise((resolve, reject) => {
        meta.answer = (capable) => resolve(answer(capable));
        meta.fail = () => reject(new Error("timeout"));
      });
    }
    if (method === "GET" && path === "/v1/chat/resumes") return Promise.resolve([]);
    if (method === "GET" && path.endsWith("/messages")) return Promise.resolve([...messages]);
    if (method === "GET" && path.endsWith("/messages/snapshot")) return Promise.resolve({ items: [...messages], count: messages.length, last_id: null });
    if (method === "PATCH" && path.endsWith("/messages")) {
      const patch = body as { from_seq: number; items: WireItem[] };
      messages = [...messages.slice(0, patch.from_seq), ...patch.items];
      return Promise.resolve({ count: messages.length, last_id: messages.length || null });
    }
    if (method === "POST" && /\/(ack|cancel)$/.test(path)) return Promise.resolve(undefined);
    // The account list the labels come from (use-account-labels); the limited account is the second Claude one.
    if (method === "GET" && path === "/v1/accounts/usage") return Promise.resolve({ date: "", accounts: [
      { id: "first.person@example.com", brand: "claude", active: true, provider_quota_known: false },
      { id: ACCOUNT, brand: "claude", active: true, provider_quota_known: false }] });
    if (method === "GET") return Promise.resolve([]);
    return Promise.reject(new Error(`Unexpected request: ${method} ${path}`));
  });
  mocks.apiStream.mockImplementation((_service: string, _method: string, path: string, body: unknown,
    onLine: (line: string) => void, onHeaders: (id: string | null) => void) => {
    let finish!: () => void;
    const finished = new Promise<void>((resolve) => { finish = resolve; });
    streams.push({ path, body: body as Record<string, unknown>, onLine, onHeaders, finish });
    // An error-only turn is confirmed finished by an empty replay of its events.
    if (path.includes("/events")) finish();
    return { done: finished, cancel: vi.fn(async () => undefined) };
  });
});
afterEach(async () => {
  if (root) await act(async () => root?.unmount());
  root = undefined;
  document.body.innerHTML = "";
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

const settle = (ms = 0) => act(async () => { await new Promise((resolve) => setTimeout(resolve, ms)); });
const turnStreams = () => streams.filter((stream) => stream.path === "/v1/chat/stream");
const chatKey = () => `session:${row.id}`;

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

async function setComposer(text: string) {
  const textarea = container.querySelector("textarea")!;
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(textarea, text);
    textarea.dispatchEvent(new Event("input", { bubbles: true }));
  });
}
async function type(text: string) {
  await setComposer(text);
  await act(async () => { container.querySelector("textarea")!.form!.requestSubmit(); });
  await settle();
}

const limitError = (seq: number) => ({ seq, type: "error", terminal: true, message: "You've hit your session limit",
  code: "usage_limit", error_class: "rate_limited", retry_at: new Date(Date.now() + 3_600_000).toISOString(),
  retry_source: "provider", limit_window: "five_hour", brand: "claude", account: ACCOUNT, has_fallback: false });

// One turn that ends on the limit; `before` are the events streamed before it.
async function limitedTurn(index: number, before: object[] = []) {
  await vi.waitFor(() => expect(turnStreams()).toHaveLength(index + 1));
  const stream = turnStreams()[index]!;
  await act(async () => { stream.onHeaders(`T${index + 1}`); });
  let seq = 1;
  for (const value of before) await act(async () => { stream.onLine(JSON.stringify({ seq: seq++, ...value })); });
  await act(async () => { stream.onLine(JSON.stringify(limitError(seq))); stream.finish(); });
  await settle(50);
}

const openIntent = () => listResumeIntents().find((intent) => intent.chatKey === chatKey() && intent.status === "scheduled");
async function wake() {
  const intent = openIntent();
  expect(intent).toBeTruthy();
  vi.setSystemTime(intent!.fireAt + 1);
  await act(async () => { runResumeClock(intent!.fireAt + 1); });
  await settle(50);
  return intent!;
}


async function dueOnReopen(mode: "hang" | "fail") {
  await mount();
  await type("ilk iş");
  await limitedTurn(0);
  const intent = openIntent()!;
  expect(intent).toBeTruthy();
  await act(async () => root?.unmount());
  root = undefined;
  vi.setSystemTime(intent.fireAt + 1);
  await act(async () => { runResumeClock(intent.fireAt + 1); });
  expect(getResumeIntent(intent.chatKey, intent.limitId)?.status).toBe("due");
  // As after an app restart: nothing known about the server yet, and its meta does not answer at once.
  reloadResumeIntents();
  resetServerResumeCapabilityForTests();
  meta.mode = mode;
  streams = [];
  await mount();
  await settle(50);
  return intent;
}

it("sends nothing while the meta is on its way; a valid no then sends as today", async () => {
  const intent = await dueOnReopen("hang");
  expect(meta.answer).toBeTruthy();
  expect(turnStreams()).toHaveLength(0);
  expect(getResumeIntent(intent.chatKey, intent.limitId)?.status).toBe("due");
  // No card of the app's own is drawn (it could start an intent) while the answer is not known.
  expect(container.textContent).not.toContain("otomatik devam");
  await act(async () => { meta.answer!(false); });
  await vi.waitFor(() => expect(turnStreams()).toHaveLength(1));
  expect(turnStreams()[0]!.body).toMatchObject({ prompt: "ilk iş" });
  expect(turnStreams()[0]!.body).not.toHaveProperty("auto_resume");
});

it("sends nothing while the meta is on its way; yes then drops the intent unsent", async () => {
  const intent = await dueOnReopen("hang");
  await act(async () => { meta.answer!(true); });
  await settle(50);
  expect(turnStreams()).toHaveLength(0);
  expect(getResumeIntent(intent.chatKey, intent.limitId)).toBeUndefined();
  expect(listResumeIntents()).toHaveLength(0);
});

it("a meta that fails, from a server never heard say yes: today's behaviour (sends)", async () => {
  const warn = vi.spyOn(console, "warn").mockImplementation(() => {});
  await dueOnReopen("hang");
  expect(turnStreams()).toHaveLength(0);
  await act(async () => { meta.fail!(); });
  await vi.waitFor(() => expect(turnStreams()).toHaveLength(1));
  warn.mockRestore();
});

it("a limit shown while the server owned the resume starts no intent of the app's own after a later no", async () => {
  meta.mode = "yes";
  await mount();
  await type("ilk iş");
  await limitedTurn(0);
  await settle(50);
  expect(listResumeIntents()).toHaveLength(0);
  // The switch is turned off on the server: a valid "no" on the next read (after the cache's time).
  meta.mode = "no";
  vi.setSystemTime(Date.now() + 6 * 60_000);
  await act(async () => { window.dispatchEvent(new Event("focus")); });
  await settle(50);
  await vi.waitFor(() => expect(container.textContent).not.toContain("Sunucudaki otomatik devam"));
  await settle(50);
  expect(listResumeIntents()).toHaveLength(0);
});
