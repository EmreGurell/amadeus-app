// @vitest-environment jsdom
import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { ApiError, type ChatSession } from "@/lib/api";
import { finishChatTurn, getManagedChatTurn } from "@/lib/chat-turn-manager";
import { compactDisabledReason } from "@/lib/context-usage";
import { resetSessionSlotsForTests } from "@/lib/session-ref";
import { resetPlanModeMemory } from "@/hooks/use-chat-plan-mode";

const mocks = vi.hoisted(() => ({ apiJson: vi.fn(), apiStream: vi.fn(), apiJsonCancellable: vi.fn() }));
vi.mock("@tauri-apps/api/core", () => ({ invoke: vi.fn(async () => null) }));
vi.mock("@tauri-apps/api/event", () => ({ listen: vi.fn(async () => () => {}) }));
vi.mock("@tauri-apps/plugin-opener", () => ({ openUrl: vi.fn() }));
vi.mock("voice-glow", () => ({ VoiceBeam: ({ children }: { children?: ReactNode }) => <>{children}</> }));vi.mock("@/lib/api", async () => {
  const actual = await vi.importActual<typeof import("@/lib/api")>("@/lib/api");
  return { ...actual, apiJson: mocks.apiJson, apiStream: mocks.apiStream, apiJsonCancellable: mocks.apiJsonCancellable };
});
import { ChatScreen } from "@/components/app/chat-screen";

// H3.1f-2: an agent whose provider has no CLI runs its main chat on the gateway's native loop. It can be chosen and
// written to; what its chat cannot do yet is dimmed with the reason the gateway gives, not refused at send time.
// H3.6a: text attachments are open (embedded in the prompt). H3.6b: images follow the model the chat runs, so the
// capability question names it; PDFs are not open yet.
const NATIVE_REASON = "Bu botun sohbetinde görsel ve PDF ekleri henüz desteklenmiyor; metin dosyaları (toplam en çok 256 KiB) eklenebilir";
const providers = [
  { id: "claude", label: "Claude", unit: "", kind: "cloud_cli", logo_id: "claude" },
  { id: "openrouter", label: "OpenRouter", unit: "", kind: "api", logo_id: "openrouter" },
];
const agents = [
  { id: "router", name: "Router", brand: "openrouter", engine: "native", model: "vendor/goren", disabled: false },
  { id: "marketer", name: "Marketer", brand: "claude", engine: null, model: "opus", disabled: false },
  // A Codex agent: its chat has no plan mode.
  { id: "coder", name: "Coder", brand: "codex", engine: null, model: null, disabled: false },
];
type Stream = { path: string; body: Record<string, unknown>; onLine: (line: string) => void; finish: () => void; gone: () => void };
let root: Root, host: HTMLDivElement, streams: Stream[];

async function mount(sessionId: number | null, agentId: string) {
  const row = { id: sessionId ?? 900, agent_id: agentId, brand: agents.find((agent) => agent.id === agentId)!.brand, model: null, account_id: null, effort: null,
    fast: null, project_id: null, adhoc_workdir: null, cli_session_id: "11111111-2222-4333-8444-555555555555", title: "Chat",
    created_at: "2026-11-25T10:00:00.000Z", parent_session_id: null } as ChatSession;
  const noop = vi.fn();
  await act(async () => root.render(<ChatScreen sessionId={sessionId} draftId={1} sessions={[row]} projects={[]}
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
const chatStreams = () => streams.filter((stream) => stream.body && "prompt" in stream.body);
// H5.1f: Plan is a preset in the one permission picker.
const presetTrigger = () => host.querySelector<HTMLButtonElement>('button[aria-label^="İzin hazır ayarı"]')!;
async function presetOptions() {
  await act(async () => presetTrigger().dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true })));
  return [...document.querySelectorAll<HTMLElement>('[role="menuitemradio"]')];
}
const optionLabels = (options: HTMLElement[]) => options.map((option) => option.querySelector(".font-medium")?.textContent);
async function planOffered() {
  const offered = optionLabels(await presetOptions()).includes("Plan");
  await act(async () => document.querySelector('[role="menu"]')!.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })));
  return offered;
}
async function choosePreset(label: string) {
  const options = await presetOptions();
  await act(async () => options.find((option) => option.querySelector(".font-medium")?.textContent === label)!.click());
  await settle();
}
// The chat's gateway session as the gateway resolves the saved provider id, and a gateway preset answer.
function gatewayAnswers(preset?: Record<string, unknown>) {
  const base = mocks.apiJson.getMockImplementation()!;
  mocks.apiJson.mockImplementation(async (service: string, method: string, path: string, ...rest: unknown[]) => {
    if (method === "GET" && path.startsWith("/v1/chat/approval-mode?cli_session_id=")) return { session_id: "chat-5" };
    if (method === "GET" && path.startsWith("/v1/chat/permission-preset?")) return preset ?? [];
    if (method === "POST" && (path === "/v1/chat/permission-preset" || path === "/v1/chat/approval-mode")) return { applied: true };
    return base(service, method, path, ...rest);
  });
}
const presetWrites = () => mocks.apiJson.mock.calls.filter((call) => call[1] === "POST" && call[2] === "/v1/chat/permission-preset")
  .map((call) => call[3]);
const approvalPatches = () => mocks.apiJson.mock.calls.filter((call) => call[1] === "PATCH" && /^\/chat\/sessions\/\d+$/.test(call[2]));
const addButtons = () => Array.from(host.querySelectorAll<HTMLButtonElement>('button[aria-label="Ekle"]'));

beforeEach(() => {
  localStorage.clear();
  resetPlanModeMemory();
  resetSessionSlotsForTests();
  vi.stubGlobal("matchMedia", (query: string) => ({ matches: false, media: query, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {} }));
  vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
  Element.prototype.scrollIntoView = () => {};
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  streams = [];
  mocks.apiStream.mockReset().mockImplementation((_service: string, _method: string, path: string, body: Record<string, unknown>,
    onLine: (line: string) => void, onHeaders?: (id: string | null) => void) => {
    let finish!: () => void, gone!: () => void;
    const done = new Promise<void>((resolve, reject) => { finish = resolve; gone = () => reject(new ApiError(410, "turn gone")); });
    if (path === "/v1/chat/stream") onHeaders?.("turn-1");
    streams.push({ path, body, onLine, finish, gone });
    return { done, cancel: vi.fn(async () => undefined) };
  });
  mocks.apiJsonCancellable.mockReset().mockImplementation((_service: string, _method: string, path: string) => ({
    promise: Promise.resolve(path.includes("agent_id=router")
      ? { brand: "openrouter", image: false, pdf: false, text: true, reason: NATIVE_REASON }
      : { brand: "claude", image: true, pdf: true, text: true }),
    cancel: vi.fn(),
  }));
  mocks.apiJson.mockReset().mockImplementation(async (_service: string, method: string, path: string) => {
    if (path === "/accounts/providers") return { providers };
    if (path === "/agents") return agents;
    if (path.endsWith("/messages/snapshot")) return { items: [], count: 0, last_id: null };
    if (method === "PATCH" && path.endsWith("/messages")) return { count: 0, last_id: null };
    if (path === "/chat/sessions") return { id: 901 };
    return [];
  });
  host = document.createElement("div"); document.body.append(host); root = createRoot(host);
});
afterEach(async () => {
  // A turn left open would keep the chat busy for the next test (the turn registry is the module's).
  // A stream that ends with no terminal event is resubscribed (up to four times, 250 ms to 2 s apart). Those timers
  // would outlive this test and open a replay stream inside the next one, so every replay is answered "gone" (410):
  // the subscription gives up at once and nothing is left to fire later. Streams still open are ended first.
  for (const stream of streams) await act(async () => (stream.path === "/v1/chat/stream" ? stream.finish() : stream.gone()));
  await settle();
  for (const key of ["session:900", "session:901", "session:904", "session:905", "session:906", "draft:1"]) {
    const turn = getManagedChatTurn(key);
    if (turn) { turn.persistError = null; finishChatTurn(turn); }
  }
  await act(async () => root.unmount()); document.body.innerHTML = ""; vi.unstubAllGlobals();
});

it("sends to the agent, with no notice that it cannot", async () => {
  await mount(900, "router");
  expect(host.querySelector("[data-native-only-notice]")).toBeNull();
  await send("selam");
  expect(chatStreams()).toHaveLength(1);
  expect(chatStreams()[0].body).toMatchObject({ agent_id: "router", prompt: "selam" });
  // Nothing the native turn refuses travels with it.
  expect(chatStreams()[0].body).not.toHaveProperty("plan_mode");
  expect(chatStreams()[0].body).not.toHaveProperty("effort");
  expect(chatStreams()[0].body).not.toHaveProperty("fast");
});

it("opens Ekle once the gateway takes text, dims what its chat does not have, and leaves other agents as they were", async () => {
  await mount(900, "router");
  const [add] = addButtons();
  expect(addButtons()).toHaveLength(1);
  // Text is open (H3.6a): the button works, no refusal on it.
  expect(add.getAttribute("aria-disabled")).toBeNull();
  expect(add.hasAttribute("data-attachments-refused")).toBe(false);
  expect(add.title).toBe("");
  // Plan mode is open (H3.6g): the gateway's native plan mode, offered in the permission picker (H5.1f).
  expect(await planOffered()).toBe(true);
  // A native chat compacts (H3.6c); the same brand not known to the catalog as native does not.
  expect(compactDisabledReason({ hasCliSession: true, brand: "openrouter", native: true, busy: false, queued: false, approvalWaiting: false, ready: true }))
    .toBeNull();
  expect(compactDisabledReason({ hasCliSession: true, brand: "openrouter", busy: false, queued: false, approvalWaiting: false, ready: true }))
    .toBe("Bu modelde sıkıştırma yok");

  await act(async () => root.unmount());
  root = createRoot(host);
  await mount(900, "marketer");
  expect(addButtons()).toHaveLength(1);
  expect(addButtons()[0].getAttribute("aria-disabled")).toBeNull();
  expect(addButtons()[0].title).toBe("");
  expect(await planOffered()).toBe(true);
});

// H3.6g: Plan sends plan_mode with the turn; the plan card's approval turns it off, so the next turn has none.
// H5.1f: Plan is a preset of the one picker. Choosing it writes only the plan preset to the gateway (nothing to the
// chat's record), the turn keeps the mode under it, and the approval brings that mode back to the picker.
it("offers Plan in the permission picker, sends it, and the plan card's approval brings back the mode under it", async () => {
  gatewayAnswers();
  await mount(906, "router");
  expect(presetTrigger().textContent).toContain("Her seferinde sor");
  expect(host.querySelector('button[aria-label="Plan modu"]')).toBeNull();
  await choosePreset("Plan");
  expect(presetTrigger().textContent).toContain("Plan");
  expect(presetTrigger().querySelector('[data-testid="approval-mode-icon-plan"]')).not.toBeNull();
  expect(presetWrites()).toEqual([{ session_id: "chat-5", preset: "plan" }]);
  expect(approvalPatches()).toEqual([]);
  await send("planla");
  const stream = chatStreams()[0];
  expect(stream.body).toMatchObject({ agent_id: "router", prompt: "planla", plan_mode: true, approval_mode: "ask" });
  await emit(stream, { type: "session", cli_session_id: "11111111-2222-4333-8444-555555555555", session_id: "chat-5", seq: 1 },
    { type: "tool_use", tool: "ExitPlanMode", call_id: "c_plan", input: { plan: "1. README'yi güncelle" }, seq: 2 },
    { type: "approval_request", approval_id: "ap-plan", tool: "ExitPlanMode", call_id: "c_plan", input: { plan: "1. README'yi güncelle" },
      once_only: true, session_id: "chat-5", seq: 3 });
  const card = host.querySelector("[data-plan-approval-card]");
  expect(card?.textContent).toContain("README'yi güncelle");
  const approve = Array.from(card!.querySelectorAll("button")).find((button) => button.textContent === "Onayla")!;
  await act(async () => approve.click());
  await settle();
  const decision = mocks.apiJson.mock.calls.find((call) => call[2] === "/v1/harness/approvals/ap-plan");
  expect(decision?.slice(0, 4)).toEqual(["gateway", "POST", "/v1/harness/approvals/ap-plan", { decision: "once", mode: "default" }]);
  expect(presetTrigger().textContent).toContain("Her seferinde sor");
  await emit(stream, { type: "approval.decided", approval_id: "ap-plan", decision: "once", mode: "default", seq: 4 },
    { type: "tool_result", tool: "ExitPlanMode", call_id: "c_plan", output: "onaylandı", seq: 5 },
    { type: "done", cli_session_id: "11111111-2222-4333-8444-555555555555", input_tokens: 3, output_tokens: 2, seq: 6 });
  await act(async () => stream.finish());
  await settle();
  await send("devam");
  expect(chatStreams()[1].body).not.toHaveProperty("plan_mode");
});

// H5.1f acceptance 3: a mode is written to the gateway as a preset and saved with the chat; the turn has no plan_mode.
it("a mode from the picker is written live and saved, and its turn carries no plan_mode", async () => {
  gatewayAnswers();
  await mount(906, "router");
  expect(optionLabels(await presetOptions())).toEqual(["Plan", "Her seferinde sor", "Benim için onayla", "Tam otomatik"]);
  await act(async () => document.querySelector('[role="menu"]')!.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })));
  await choosePreset("Tam otomatik");
  expect(presetTrigger().textContent).toContain("Tam otomatik");
  expect(presetWrites()).toEqual([{ session_id: "chat-5", preset: "full_auto" }]);
  expect(approvalPatches().map((call) => call[3])).toEqual([{ approval_mode: "full_auto" }]);
  await send("yap");
  expect(chatStreams()[0].body).toMatchObject({ approval_mode: "full_auto" });
  expect(chatStreams()[0].body).not.toHaveProperty("plan_mode");
});

// H5.1f acceptance 5: the gateway's plan mode wins when the chat opens, with the mode under it.
it("opens on the gateway's Plan even with no local plan state, and the turn asks for it", async () => {
  gatewayAnswers({ session_id: "chat-5", preset: "plan", approval_mode: "auto_risky", plan_mode: true, plan_source: "model" });
  await mount(906, "router");
  expect(mocks.apiJson.mock.calls.some((call) => call[1] === "GET"
    && call[2] === "/v1/chat/permission-preset?cli_session_id=11111111-2222-4333-8444-555555555555")).toBe(true);
  expect(presetTrigger().textContent).toContain("Plan");
  await send("planla");
  expect(chatStreams()[0].body).toMatchObject({ plan_mode: true, approval_mode: "auto_risky" });
});

// H5.1f acceptance 6: the model entered plan mode during the turn.
it("a plan_mode event moves the picker to Plan and leaves one notice line", async () => {
  gatewayAnswers();
  await mount(906, "router");
  await send("bunu yeniden düzenle");
  const stream = chatStreams()[0];
  expect(stream.body).not.toHaveProperty("plan_mode");
  await emit(stream, { type: "session", cli_session_id: "11111111-2222-4333-8444-555555555555", session_id: "chat-5", seq: 1 },
    { type: "plan_mode", plan_mode: true, plan_source: "model", message: "çok dosyalı değişiklik", session_id: "chat-5", seq: 2 });
  expect(presetTrigger().textContent).toContain("Plan");
  expect(host.textContent).toContain("Plan moduna geçildi: çok dosyalı değişiklik");
  await emit(stream, { type: "done", cli_session_id: "11111111-2222-4333-8444-555555555555", input_tokens: 3, output_tokens: 2, seq: 3 });
  await act(async () => stream.finish());
  await settle();
  // The model's choice is not written back by the client.
  expect(presetWrites()).toEqual([]);
  await send("devam");
  expect(chatStreams()[1].body).toMatchObject({ plan_mode: true });
});

// Review fix 1, finding 2 (a): a read that left before the turn's plan_mode event cannot take the chat out of Plan.
it("a delayed read of plan_mode:false does not undo the turn's plan_mode event, and the next turn asks for plan mode", async () => {
  gatewayAnswers();
  const answers = mocks.apiJson.getMockImplementation()!;
  const held: ((value: unknown) => void)[] = [];
  let hold = false;
  mocks.apiJson.mockImplementation((service: string, method: string, path: string, ...rest: unknown[]) => {
    if (hold && method === "GET" && path.startsWith("/v1/chat/permission-preset?")) return new Promise((resolve) => { held.push(resolve); });
    return answers(service, method, path, ...rest);
  });
  await mount(906, "router");
  hold = true;
  await send("bunu yeniden düzenle");
  const stream = chatStreams()[0];
  // The session event names the chat's gateway session: the chat reads its preset again (held).
  await emit(stream, { type: "session", cli_session_id: "11111111-2222-4333-8444-555555555555", session_id: "chat-5", seq: 1 });
  await settle();
  expect(held).toHaveLength(1);
  await emit(stream, { type: "plan_mode", plan_mode: true, plan_source: "model", session_id: "chat-5", seq: 2 });
  expect(presetTrigger().textContent).toContain("Plan");
  await act(async () => held[0]({ session_id: "chat-5", preset: "ask", approval_mode: "ask", plan_mode: false }));
  await settle();
  expect(presetTrigger().textContent).toContain("Plan");
  await emit(stream, { type: "done", cli_session_id: "11111111-2222-4333-8444-555555555555", input_tokens: 3, output_tokens: 2, seq: 3 });
  await act(async () => stream.finish());
  await settle();
  // The read after the turn is still out: the next turn goes on the client's own state.
  await send("devam");
  expect(chatStreams()[1].body).toMatchObject({ plan_mode: true });
});

// Review fix 1, finding 2 (c): the gateway's plan_mode:false moves the picker back to the mode under Plan.
it("a plan_mode:false event brings back the mode under Plan", async () => {
  gatewayAnswers();
  await mount(906, "router");
  await choosePreset("Plan");
  await send("planla");
  const stream = chatStreams()[0];
  expect(stream.body).toMatchObject({ plan_mode: true });
  await emit(stream, { type: "session", cli_session_id: "11111111-2222-4333-8444-555555555555", session_id: "chat-5", seq: 1 },
    { type: "plan_mode", plan_mode: false, session_id: "chat-5", seq: 2 });
  expect(presetTrigger().textContent).toContain("Her seferinde sor");
  expect(host.textContent).not.toContain("Plan moduna geçildi");
  await emit(stream, { type: "done", cli_session_id: "11111111-2222-4333-8444-555555555555", input_tokens: 3, output_tokens: 2, seq: 3 });
  await act(async () => stream.finish());
  await settle();
  await send("devam");
  expect(chatStreams()[1].body).not.toHaveProperty("plan_mode");
});

// Review fix 1, finding 3: a chat without plan mode is not broken by a gateway that says plan_mode:true.
it("a Codex chat shows the mode under a gateway's plan_mode:true and its turn does not ask for plan mode", async () => {
  gatewayAnswers({ session_id: "chat-5", preset: "plan", approval_mode: "full_auto", plan_mode: true });
  await mount(906, "coder");
  expect(presetTrigger().textContent).toContain("Tam otomatik");
  expect(presetTrigger().getAttribute("aria-label")).toBe("İzin hazır ayarı: Tam otomatik");
  expect(await planOffered()).toBe(false);
  await send("düzelt");
  expect(chatStreams()[0].body).toMatchObject({ approval_mode: "full_auto" });
  expect(chatStreams()[0].body).not.toHaveProperty("plan_mode");
});

// H5.1f acceptance 4: a draft has no gateway session; its Plan reaches the gateway once the first turn made it a chat.
it("a draft's Plan is sent with the first turn and written to the gateway once the chat exists", async () => {
  gatewayAnswers();
  // No reservation: the chat is made by POST /chat/sessions after the turn ({ id: 901 } in this harness).
  const answers = mocks.apiJson.getMockImplementation()!;
  mocks.apiJson.mockImplementation(async (service: string, method: string, path: string, ...rest: unknown[]) => {
    if (path === "/chat/sessions/reserve") throw new ApiError(503, "no reservation");
    return answers(service, method, path, ...rest);
  });
  await mount(null, "router");
  await choosePreset("Plan");
  expect(presetWrites()).toEqual([]);
  await send("ilk plan");
  const stream = chatStreams()[0];
  expect(stream.body).toMatchObject({ plan_mode: true, approval_mode: "ask" });
  await emit(stream, { type: "session", cli_session_id: "11111111-2222-4333-8444-555555555555", session_id: "chat-5", seq: 1 },
    { type: "done", cli_session_id: "11111111-2222-4333-8444-555555555555", input_tokens: 3, output_tokens: 2, seq: 2 });
  await act(async () => stream.finish());
  await settle();
  expect(presetWrites()).toEqual([]);
  // The app opens the chat the first message created (onSessionCreated).
  await mount(901, "router");
  expect(presetTrigger().textContent).toContain("Plan");
  expect(presetWrites()).toEqual([{ session_id: "chat-5", preset: "plan" }]);
  expect(approvalPatches().filter((call) => "plan_mode" in (call[3] as object))).toEqual([]);
});

// H5.1f acceptance 7: a rejected plan keeps Plan.
it("a rejected plan keeps the picker on Plan", async () => {
  gatewayAnswers();
  await mount(906, "router");
  await choosePreset("Plan");
  await send("planla");
  const stream = chatStreams()[0];
  await emit(stream, { type: "session", cli_session_id: "11111111-2222-4333-8444-555555555555", session_id: "chat-5", seq: 1 },
    { type: "tool_use", tool: "ExitPlanMode", call_id: "c_plan", input: { plan: "1. README'yi güncelle" }, seq: 2 },
    // An approval id of its own: an answered card is remembered by id for the module's lifetime.
    { type: "approval_request", approval_id: "ap-plan-rejected", tool: "ExitPlanMode", call_id: "c_plan", input: { plan: "1. README'yi güncelle" },
      once_only: true, session_id: "chat-5", seq: 3 });
  const card = () => host.querySelector("[data-plan-approval-card]")!;
  const button = (label: string) => Array.from(card().querySelectorAll("button")).find((candidate) => candidate.textContent === label)!;
  await act(async () => button("Reddet").click());
  await act(async () => button("Reddet").click());
  await settle();
  const decision = mocks.apiJson.mock.calls.find((call) => call[2] === "/v1/harness/approvals/ap-plan-rejected");
  expect(decision?.[3]).toMatchObject({ decision: "deny" });
  expect(presetTrigger().textContent).toContain("Plan");
});

it("dims Ekle with the gateway's reason when it takes no kind at all", async () => {
  const closed = "Bu hedef ek kabul etmiyor";
  mocks.apiJsonCancellable.mockImplementation(() => ({
    promise: Promise.resolve({ brand: "openrouter", image: false, pdf: false, text: false, reason: closed }), cancel: vi.fn(),
  }));
  await mount(900, "router");
  const [add] = addButtons();
  expect(add.getAttribute("aria-disabled")).toBe("true");
  expect(add.title).toBe(closed);
});

it("can start a new chat with it", async () => {
  await mount(null, "router");
  expect(host.querySelector('[aria-label^="Bot veya model:"]')?.getAttribute("aria-label")).toBe("Bot veya model: Router");
  await send("ilk mesaj");
  expect(chatStreams()[0].body).toMatchObject({ agent_id: "router", prompt: "ilk mesaj" });
});

it("shows the answer once when the gateway sends a failed request again", async () => {
  await mount(904, "router");
  await send("say");
  const stream = chatStreams()[0];
  await emit(stream, { type: "session", cli_session_id: "11111111-2222-4333-8444-555555555555", session_id: "chat-1", seq: 1 },
    { type: "thinking", delta: "plan", seq: 2 }, { type: "text", delta: "YARIM-CEVAP", seq: 3 },
    { type: "provider_retry", attempt: 2, max_attempts: 5, seq: 4 });
  expect(host.textContent).not.toContain("YARIM-CEVAP");
  await emit(stream, { type: "text", delta: "TAM-CEVAP", seq: 5 },
    { type: "done", cli_session_id: "11111111-2222-4333-8444-555555555555", input_tokens: 3, output_tokens: 2, seq: 6 });
  await act(async () => stream.finish());
  await settle();
  expect(host.textContent).not.toContain("YARIM-CEVAP");
  expect(host.textContent!.split("TAM-CEVAP")).toHaveLength(2);
  expect(host.textContent).toContain("Tur tamamlandı");
});

it("reads the turn limit (an error, then done) as one failed turn", async () => {
  await mount(905, "router");
  await send("devam et");
  const stream = chatStreams()[0];
  await emit(stream, { type: "session", cli_session_id: "11111111-2222-4333-8444-555555555555", session_id: "chat-1", seq: 1 },
    { type: "tool_use", tool: "Bash", call_id: "c1", input: { command: "ls" }, seq: 2 },
    { type: "tool_result", tool: "Bash", call_id: "c1", output: "a.txt", seq: 3 },
    { type: "error", message: "tur sınırına ulaşıldı (40) - görev tamamlanmadı", seq: 4 },
    { type: "done", cli_session_id: "11111111-2222-4333-8444-555555555555", input_tokens: 9, output_tokens: 1, seq: 5 });
  await act(async () => stream.finish());
  await settle();
  expect(host.textContent!.split("tur sınırına ulaşıldı")).toHaveLength(2);
  expect(host.textContent).toContain("Tur başarısız");
  expect(host.textContent).not.toContain("Tur tamamlandı");
  expect(host.textContent).not.toContain("Yanıt tamamlanmadan akış kapandı");
});

it("asks a native agent's capabilities for the model its chat runs, and a CLI agent's as before", async () => {
  const capabilityPaths = () => mocks.apiJsonCancellable.mock.calls.map((call) => String(call[2]))
    .filter((path) => path.startsWith("/v1/chat/attachment-capabilities"));
  await mount(900, "router");
  expect(capabilityPaths()).toContain("/v1/chat/attachment-capabilities?agent_id=router&model=vendor%2Fgoren");

  mocks.apiJsonCancellable.mockClear();
  await act(async () => root.unmount());
  root = createRoot(host);
  await mount(900, "marketer");
  expect(capabilityPaths()).toContain("/v1/chat/attachment-capabilities?agent_id=marketer");
  expect(capabilityPaths().some((path) => path.includes("model="))).toBe(false);
});

// H3.6c: a native chat compacts from the context panel once its window is known; without one there is no gauge and so
// no button (the gauge's own rule, the same for every brand).
it("opens Sıkıştır on a native chat with a known window, and shows no gauge without one", async () => {
  const cli = "11111111-2222-4333-8444-555555555555";
  await mount(904, "router");
  await send("selam");
  const first = chatStreams()[0];
  await emit(first, { type: "session", cli_session_id: cli, session_id: "chat-1", seq: 1 },
    { type: "text", delta: "merhaba", seq: 2 },
    { type: "done", cli_session_id: cli, input_tokens: 9, output_tokens: 1, context_tokens: 31_000, context_window: 200_000, seq: 3 });
  await act(async () => first.finish());
  await settle();
  const indicator = host.querySelector<HTMLButtonElement>("button[data-context-indicator]");
  expect(indicator).not.toBeNull();
  await act(async () => indicator!.click());
  const compact = document.querySelector<HTMLButtonElement>("[data-context-panel] [data-context-compact]")!;
  expect(compact.disabled).toBe(false);
  expect(document.querySelector("[data-context-panel]")!.textContent).not.toContain("Bu modelde sıkıştırma yok");
  await act(async () => compact.click());
  await settle();
  expect(streams.at(-1)!.body).toMatchObject({ action: "compact", prompt: "", cli_session_id: cli, agent_id: "router" });

  await act(async () => root.unmount());
  root = createRoot(host);
  await mount(905, "router");
  await send("pencere yok");
  const unknown = chatStreams().at(-1)!;
  await emit(unknown, { type: "session", cli_session_id: cli, session_id: "chat-2", seq: 1 },
    { type: "text", delta: "tamam", seq: 2 },
    { type: "done", cli_session_id: cli, input_tokens: 9, output_tokens: 1, seq: 3 });
  await act(async () => unknown.finish());
  await settle();
  expect(host.querySelector("button[data-context-indicator]")).toBeNull();
  expect(host.querySelector("[data-context-compact]")).toBeNull();
});
