// @vitest-environment jsdom
import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { ApiError, type ChatSession } from "@/lib/api";
import { finishChatTurn, getManagedChatTurn } from "@/lib/chat-turn-manager";
import { resetSessionSlotsForTests } from "@/lib/session-ref";
import { resetPlanModeMemory } from "@/hooks/use-chat-plan-mode";
import { setGoalTurnWatchDelays } from "@/hooks/use-chat-goal";
import { resetGoalDismissMemory, resetGoalEndpointMemory } from "@/lib/chat-goal";

const mocks = vi.hoisted(() => ({ apiJson: vi.fn(), apiStream: vi.fn(), apiJsonCancellable: vi.fn() }));
vi.mock("@tauri-apps/api/core", () => ({ invoke: vi.fn(async () => null) }));
vi.mock("@tauri-apps/api/event", () => ({ listen: vi.fn(async () => () => {}) }));
vi.mock("@tauri-apps/plugin-opener", () => ({ openUrl: vi.fn() }));
vi.mock("voice-glow", () => ({ VoiceBeam: ({ children }: { children?: ReactNode }) => <>{children}</> }));vi.mock("@/lib/api", async () => {
  const actual = await vi.importActual<typeof import("@/lib/api")>("@/lib/api");
  return { ...actual, apiJson: mocks.apiJson, apiStream: mocks.apiStream, apiJsonCancellable: mocks.apiJsonCancellable };
});
import { ChatScreen } from "@/components/app/chat-screen";

// H7.1c: the goal card on a native chat, the goal event a turn's end sends after its done, and a goal turn the
// gateway starts by itself while the chat is open.
const providers = [{ id: "openrouter", label: "OpenRouter", unit: "", kind: "api", logo_id: "openrouter" }];
const agents = [{ id: "router", name: "Router", brand: "openrouter", engine: "native", model: "vendor/goren", disabled: false }];
const CLI = "11111111-2222-4333-8444-555555555555";
type Stream = { path: string; body: Record<string, unknown>; onLine: (line: string) => void; finish: () => void; gone: () => void };
let root: Root, host: HTMLDivElement, streams: Stream[];
let goalAnswers: unknown[];
let activeTurns: unknown[];

const goalView = (extra: Record<string, unknown> = {}) => ({
  id: "goal_1", objective: "Göçü bitir", success_criteria: ["testler geçiyor"], status: "active", source: "model",
  turns_used: 1, max_turns: 20, tokens_used: 4000, token_budget: null, empty_turns: 0, elapsed_seconds: 30,
  last_note: "", last_evidence: [], closed_reason: "", ...extra,
});
const goalBody = (goal: unknown, extra: Record<string, unknown> = {}) => ({ session_id: "chat-5", goal,
  limits: { default_max_turns: 20, max_turns_ceiling: 50, token_budget_ceiling: null }, continuing: false, continue_turn_id: "", ...extra });

async function mount() {
  const row = { id: 906, agent_id: "router", brand: "openrouter", model: null, account_id: null, effort: null, fast: null,
    project_id: null, adhoc_workdir: null, cli_session_id: CLI, title: "Chat", created_at: "2026-12-09T10:00:00.000Z",
    parent_session_id: null } as ChatSession;
  const noop = vi.fn();
  await act(async () => root.render(<ChatScreen sessionId={906} draftId={1} sessions={[row]} projects={[]}
    onSessionCreated={noop} onTranscriptAttachmentIdsChanged={noop} onSessionsChanged={noop} onForkEdit={noop}
    onForkBranch={noop} onForkAutoSendStarted={() => false} openSettings={noop} rightPanelOpen={false}
    onOpenRightPanel={noop} onOpenCustomize={noop} />));
  await settle();
}
async function settle() { await act(async () => { await new Promise((resolve) => setTimeout(resolve, 30)); }); }
async function send(text: string) {
  const textarea = host.querySelector("textarea")!;
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(textarea, text);
    textarea.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await act(async () => { textarea.form!.requestSubmit(); });
  await settle();
}
async function emit(stream: Stream, ...events: Record<string, unknown>[]) {
  for (const event of events) await act(async () => stream.onLine(JSON.stringify(event)));
}
const status = () => host.querySelector("[data-goal-status]")?.textContent ?? null;
const goalReads = () => mocks.apiJson.mock.calls.filter((call) => call[1] === "GET" && String(call[2]).startsWith("/v1/chat/goal?"));

beforeEach(() => {
  localStorage.clear();
  resetPlanModeMemory();
  resetSessionSlotsForTests();
  resetGoalEndpointMemory();
  resetGoalDismissMemory();
  setGoalTurnWatchDelays([0, 0, 0]);
  vi.stubGlobal("matchMedia", (query: string) => ({ matches: false, media: query, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {} }));
  vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
  Element.prototype.scrollIntoView = () => {};
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  streams = [];
  goalAnswers = [];
  activeTurns = [];
  mocks.apiStream.mockReset().mockImplementation((_service: string, _method: string, path: string, body: Record<string, unknown>,
    onLine: (line: string) => void, onHeaders?: (id: string | null) => void) => {
    let finish!: () => void, gone!: () => void;
    const done = new Promise<void>((resolve, reject) => { finish = resolve; gone = () => reject(new ApiError(410, "turn gone")); });
    if (path === "/v1/chat/stream") onHeaders?.("turn-1");
    streams.push({ path, body, onLine, finish, gone });
    return { done, cancel: vi.fn(async () => undefined) };
  });
  mocks.apiJsonCancellable.mockReset().mockImplementation(() => ({
    promise: Promise.resolve({ brand: "openrouter", image: false, pdf: false, text: true }), cancel: vi.fn(),
  }));
  mocks.apiJson.mockReset().mockImplementation(async (_service: string, method: string, path: string) => {
    if (path === "/accounts/providers") return { providers };
    if (path === "/agents") return agents;
    if (method === "GET" && path.startsWith("/v1/chat/approval-mode?cli_session_id=")) return { session_id: "chat-5" };
    if (method === "GET" && path.startsWith("/v1/chat/goal?")) return goalAnswers.length > 1 ? goalAnswers.shift() : goalAnswers[0];
    if (path === "/v1/chat/turns?active=1") return activeTurns;
    if (path.endsWith("/messages/snapshot")) return { items: [], count: 0, last_id: null };
    if (method === "PATCH" && path.endsWith("/messages")) return { count: 0, last_id: null };
    return [];
  });
  host = document.createElement("div"); document.body.append(host); root = createRoot(host);
});
afterEach(async () => {
  for (const stream of streams) await act(async () => (stream.path === "/v1/chat/stream" ? stream.finish() : stream.gone()));
  await settle();
  const turn = getManagedChatTurn("session:906");
  if (turn) { turn.persistError = null; finishChatTurn(turn); }
  await act(async () => root.unmount()); document.body.innerHTML = ""; vi.unstubAllGlobals();
  setGoalTurnWatchDelays();
});

it("shows the chat's goal above the composer, takes the goal event that comes after done, and reads once more at the end", async () => {
  goalAnswers = [goalBody(goalView())];
  await mount();
  expect(status()).toBe("Bekliyor");
  const card = host.querySelector('section[aria-label="Hedef"]')!;
  // In the composer dock, not in the message list.
  expect(card.closest("[data-chat-composer-dock]")).not.toBeNull();
  await send("devam et");
  const stream = streams.find((entry) => entry.path === "/v1/chat/stream")!;
  await emit(stream, { type: "session", cli_session_id: CLI, session_id: "chat-5", seq: 1 },
    { type: "text", delta: "tamam", seq: 2 },
    { type: "done", cli_session_id: CLI, input_tokens: 3, output_tokens: 2, seq: 3 },
    // The goal loop's accounting, after the turn's done, on the same stream.
    { type: "goal", session_id: "chat-5", goal_change: "limited", message: "Hedef bütçesi doldu: 20/20 tur",
      goal: goalView({ status: "budget_limited", turns_used: 20 }), seq: 4 });
  expect(status()).toBe("Bütçe doldu");
  expect(host.textContent).toContain("Hedef bütçesi doldu: 20/20 tur");
  const before = goalReads().length;
  goalAnswers = [goalBody(goalView({ status: "budget_limited", turns_used: 20 }))];
  await act(async () => stream.finish());
  await settle();
  expect(goalReads().length).toBe(before + 1);
  expect(status()).toBe("Bütçe doldu");
});

it("shows a change the stream did not bring once the turn has ended", async () => {
  goalAnswers = [goalBody(goalView())];
  await mount();
  await send("devam et");
  const stream = streams.find((entry) => entry.path === "/v1/chat/stream")!;
  await emit(stream, { type: "session", cli_session_id: CLI, session_id: "chat-5", seq: 1 },
    { type: "done", cli_session_id: CLI, seq: 2 });
  goalAnswers = [goalBody(goalView({ status: "blocked", last_note: "ilerleme yok" }))];
  await act(async () => stream.finish());
  await settle();
  expect(status()).toBe("Engellendi");
  expect(host.querySelector("[data-goal-note]")?.textContent).toBe("ilerleme yok");
});

it("joins the goal turn the gateway starts after the person's turn: a notice line, no message of the person", async () => {
  goalAnswers = [goalBody(goalView(), { continuing: true })];
  await mount();
  await send("hedefe başla");
  const stream = streams.find((entry) => entry.path === "/v1/chat/stream")!;
  await emit(stream, { type: "session", cli_session_id: CLI, session_id: "chat-5", seq: 1 },
    { type: "text", delta: "başladım", seq: 2 },
    { type: "done", cli_session_id: CLI, seq: 3 });
  // The turn's end: the gateway still names no goal turn, then the one it started a second later.
  goalAnswers = [goalBody(goalView(), { continuing: true, continue_turn_id: "" }),
    goalBody(goalView({ turns_used: 2 }), { continuing: true, continue_turn_id: "turn-goal-2" })];
  activeTurns = [{ turn_id: "turn-goal-2", session_id: "chat-5", cli_session_id: CLI, brand: "openrouter", state: "running",
    last_seq: 1, conversation_id: "conversation-906" }];
  await act(async () => stream.finish());
  await settle();
  await settle();
  const replay = streams.find((entry) => entry.path.startsWith("/v1/chat/turns/turn-goal-2/events"));
  expect(replay).toBeDefined();
  await emit(replay!, { type: "session", cli_session_id: CLI, session_id: "chat-5", seq: 1 },
    { type: "notice", message: "Hedef turu 2/20", seq: 2 },
    { type: "text", delta: "devam ediyorum", seq: 3 });
  expect(host.textContent).toContain("Hedef turu 2/20");
  expect(host.textContent).toContain("devam ediyorum");
  // The chat is in the goal turn (the recovered turn under its key), which opened with the notice and no person's message.
  const joined = getManagedChatTurn("session:906")!;
  expect(joined.turnId).toBe("turn-goal-2");
  const turnItems = joined.transcript.items.filter((item) => item.id.startsWith("turn:turn-goal-2:"));
  expect(turnItems.map((item) => `${item.kind}:${item.text ?? ""}`)).toEqual(["fast_warning:Hedef turu 2/20", "text:devam ediyorum"]);
  expect(joined.transcript.items.some((item) => item.kind === "user" && item.text !== "hedefe başla")).toBe(false);
  expect(status()).toBe("Sürüyor");
});
