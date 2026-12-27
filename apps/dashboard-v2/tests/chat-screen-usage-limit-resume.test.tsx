// @vitest-environment jsdom
import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import type { ChatSession } from "@/lib/api";
import { resetSessionSlotsForTests } from "@/lib/session-ref";
import type { WireItem } from "@/lib/transcript";

// L1 end to end in the mounted ChatScreen: a structured limit error schedules the card's intent; when the app-level
// clock marks it due, the screen runs its checks and sends: the same message after a turn that did nothing, a short
// continue message after one that did. The clock is driven directly (runResumeClock) instead of waiting an hour,
// with the system time moved along (an intent is not sent before its time).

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

it("after a turn that ran nothing, sends the same message once when the reset comes", async () => {
  await mount();
  await type("ilk iş");
  await limitedTurn(0);
  await vi.waitFor(() => expect(container.textContent).toContain("Hesap: Claude hesabı 2"));
  expect(container.textContent).not.toContain(ACCOUNT);
  expect(container.textContent).toContain("'de otomatik devam edecek");
  const intent = await wake();
  await vi.waitFor(() => expect(turnStreams()).toHaveLength(2));
  expect(turnStreams()[1]!.body).toMatchObject({ prompt: "ilk iş" });
  // The approval mode is the chat's own; nothing is raised for the resume.
  expect(turnStreams()[1]!.body.approval_mode).toBe(turnStreams()[0]!.body.approval_mode);
  expect(getResumeIntent(intent.chatKey, intent.limitId)?.status).toBe("fired");
  expect(container.querySelector("[data-auto-resume-user]")?.textContent).toContain("aynı mesaj");
  await act(async () => { runResumeClock(intent.fireAt + 60_000); });
  await settle(50);
  expect(turnStreams()).toHaveLength(2);
});

it("after a turn that streamed part of an answer, sends a continue message instead, and a new limit on it starts off", async () => {
  await mount();
  await type("uzun iş");
  await limitedTurn(0, [{ type: "text", delta: "yarım yanıt" }]);
  await wake();
  await vi.waitFor(() => expect(turnStreams()).toHaveLength(2));
  expect(turnStreams()[1]!.body).toMatchObject({ prompt: CONTINUE_PROMPT });
  expect(container.textContent).toContain("Otomatik devam · limit sıfırlandıktan sonra gönderildi");
  // The resumed turn hits the limit again: a new card, its automatic resume off.
  await limitedTurn(1);
  expect(openIntent()).toBeUndefined();
  expect(container.textContent).toContain("yine limite takıldı");
  expect(turnStreams()).toHaveLength(2);
});

it("does not send when the composer has text, and says why on the card", async () => {
  await mount();
  await type("ilk iş");
  await limitedTurn(0);
  await setComposer("yazıyorum");
  const intent = await wake();
  expect(turnStreams()).toHaveLength(1);
  expect(getResumeIntent(intent.chatKey, intent.limitId)).toMatchObject({ status: "failed", reason: "yazı alanında mesaj ya da ek var" });
  expect(container.textContent).toContain("Otomatik devam gönderilemedi: yazı alanında mesaj ya da ek var");
});

it("a message of the person's own drops the intent", async () => {
  await mount();
  await type("ilk iş");
  await limitedTurn(0);
  const intent = openIntent()!;
  await type("başka bir şey");
  await vi.waitFor(() => expect(turnStreams()).toHaveLength(2));
  await settle(20);
  expect(getResumeIntent(intent.chatKey, intent.limitId)).toMatchObject({ status: "failed", reason: "sohbete yeni mesaj yazıldı" });
});

it("keeps the intent while the chat is not on screen and sends when it is opened again", async () => {
  await mount();
  await type("ilk iş");
  await limitedTurn(0);
  const intent = openIntent()!;
  await act(async () => root?.unmount());
  root = undefined;
  vi.setSystemTime(intent.fireAt + 1);
  await act(async () => { runResumeClock(intent.fireAt + 1); });
  expect(getResumeIntent(intent.chatKey, intent.limitId)?.status).toBe("due");
  // As after an app restart: the transcript comes back from the saved messages.
  reloadResumeIntents();
  streams = [];
  await mount();
  await vi.waitFor(() => expect(turnStreams()).toHaveLength(1));
  expect(turnStreams()[0]!.body).toMatchObject({ prompt: "ilk iş" });
});

// Fix 2, item 1: nothing is sent before the intent's time, and the intent stays scheduled.
it("sends nothing for a stored due intent whose time is still ahead", async () => {
  await mount();
  await type("ilk iş");
  await limitedTurn(0);
  const intent = openIntent()!;
  await act(async () => root?.unmount());
  root = undefined;
  localStorage.setItem("amadeus.v2.usage-limit.resume-intents", JSON.stringify([{ ...intent, status: "due" }]));
  reloadResumeIntents();
  streams = [];
  await mount();
  await settle(50);
  expect(turnStreams()).toHaveLength(0);
  expect(getResumeIntent(intent.chatKey, intent.limitId)?.status).toBe("scheduled");
  expect(container.textContent).toContain("'de otomatik devam edecek");
});

it("sends nothing when the clock was set back after the intent became due, and sends when its time comes", async () => {
  await mount();
  await type("ilk iş");
  await limitedTurn(0);
  const intent = openIntent()!;
  // Marked due, but the system time is before fireAt.
  await act(async () => { runResumeClock(intent.fireAt + 1); });
  await settle(50);
  expect(turnStreams()).toHaveLength(1);
  expect(getResumeIntent(intent.chatKey, intent.limitId)?.status).toBe("scheduled");
  expect(container.textContent).toContain("'de otomatik devam edecek");
  await wake();
  await vi.waitFor(() => expect(turnStreams()).toHaveLength(2));
  expect(getResumeIntent(intent.chatKey, intent.limitId)?.status).toBe("fired");
});

// Fix 1, item 2: an intent read back from storage that does not hold up (an estimated or unknown source, a missing
// field, a time that is not a number) is dropped on load, and a broken store is no intents: nothing is sent.
it.each([
  ["an estimated source", (intent: Record<string, unknown>) => ({ ...intent, source: "estimate" })],
  ["an unknown source", (intent: Record<string, unknown>) => ({ ...intent, source: "guess" })],
  ["a missing field", (intent: Record<string, unknown>) => { const { createdAt: _drop, ...rest } = intent; return rest; }],
  ["a time that is not a number", (intent: Record<string, unknown>) => ({ ...intent, fireAt: String(intent.fireAt) })],
  ["broken JSON", null],
] as const)("sends nothing for a stored intent with %s", async (_name, tamper) => {
  await mount();
  await type("ilk iş");
  await limitedTurn(0);
  const intent = openIntent()!;
  await act(async () => root?.unmount());
  root = undefined;
  const due = { ...intent, status: "due" } as unknown as Record<string, unknown>;
  localStorage.setItem("amadeus.v2.usage-limit.resume-intents", tamper ? JSON.stringify([tamper(due)]) : "[{\"chatKey\":");
  // Its time has come: only the damaged record keeps it from being sent.
  vi.setSystemTime(intent.fireAt + 1);
  reloadResumeIntents();
  streams = [];
  await mount();
  await settle(50);
  expect(listResumeIntents()).toHaveLength(0);
  expect(turnStreams()).toHaveLength(0);
});
