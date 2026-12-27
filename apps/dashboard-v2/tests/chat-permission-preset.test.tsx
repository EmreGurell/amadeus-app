// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { PermissionPresetPicker } from "@/components/app/permission-preset-picker";
import { resetPresetEndpointMemory } from "@/lib/permission-preset";
import { useChatPermissionPreset } from "@/hooks/use-chat-permission-preset";
import { carryDraftPlanMode, closeActivePlanMode, readPlanMode, resetPlanModeMemory, writePlanMode } from "@/hooks/use-chat-plan-mode";
import type { ApprovalMode } from "@/lib/api";

const mocks = vi.hoisted(() => ({ apiJson: vi.fn() }));
vi.mock("@/lib/api", () => ({ apiJson: mocks.apiJson }));
let root: Root;
let container: HTMLDivElement;
let state: ReturnType<typeof useChatPermissionPreset>;
const changed = vi.fn();
const missing = (status: number) => Object.assign(new Error("not found"), { status });

function Harness({ scope = "session:7", sessionId = 7, defaultMode = "ask", gatewaySessionId = "chat-7", cliSessionId = null,
  planAvailable = true, turnActive = false }: {
  scope?: string; sessionId?: number | null; defaultMode?: ApprovalMode; gatewaySessionId?: string | null; cliSessionId?: string | null;
  planAvailable?: boolean; turnActive?: boolean;
}) {
  state = useChatPermissionPreset({ scope, sessionId, defaultMode, onSessionsChanged: changed, gatewaySessionId, cliSessionId,
    planAvailable, turnActive });
  return <><PermissionPresetPicker value={state.preset} onChange={state.change} planAvailable={planAvailable} />
    {state.error && <span role="alert">{state.error}</span>}</>;
}
const trigger = () => container.querySelector<HTMLButtonElement>('button[aria-label^="İzin hazır ayarı"]')!;
async function openMenu() {
  await act(async () => trigger().dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true })));
  return [...document.querySelectorAll<HTMLElement>('[role="menuitemradio"]')];
}
const gatewayCalls = () => mocks.apiJson.mock.calls.filter((call) => call[0] === "gateway");
const presetWrites = () => gatewayCalls().filter((call) => call[1] === "POST").map((call) => [call[2], call[3]]);
const presetReads = () => gatewayCalls().filter((call) => call[1] === "GET" && String(call[2]).startsWith("/v1/chat/permission-preset"));
async function flush() { await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); }); }

beforeEach(() => {
  localStorage.clear();
  resetPlanModeMemory();
  resetPresetEndpointMemory();
  // A gateway whose preset read fails (500: the old-gateway memory is not set by it) unless a test says otherwise.
  mocks.apiJson.mockReset().mockImplementation(async (_service: string, method: string) => { if (method === "GET") throw missing(500); return {}; });
  changed.mockReset();
  container = document.createElement("div"); document.body.appendChild(container);
  root = createRoot(container); globalThis.IS_REACT_ACT_ENVIRONMENT = true;
});
afterEach(async () => { await act(async () => root.unmount()); document.body.innerHTML = ""; vi.restoreAllMocks(); });

// Acceptance 1.
it("lists Plan first and then the three modes; without plan mode only the three", async () => {
  await act(async () => root.render(<PermissionPresetPicker value="ask" onChange={changed} planAvailable />));
  let options = await openMenu();
  expect(options.map((option) => option.querySelector(".font-medium")?.textContent)).toEqual(
    ["Plan", "Her seferinde sor", "Benim için onayla", "Tam otomatik"]);
  expect(options[0].textContent).toContain("Dosyaları okur, değişiklik yapmadan plan çıkarır; planı onaylayınca devam eder.");
  expect(options[0].querySelector('[data-testid="approval-option-icon-plan"]')?.classList.contains("icon-list-checks")).toBe(true);
  expect(options[0].querySelector('[data-testid="approval-option-icon-plan"]')?.classList.contains("text-warning")).toBe(false);
  await act(async () => root.unmount());
  root = createRoot(container);
  await act(async () => root.render(<PermissionPresetPicker value="ask" onChange={changed} planAvailable={false} />));
  options = await openMenu();
  expect(options.map((option) => option.querySelector(".font-medium")?.textContent)).toEqual(
    ["Her seferinde sor", "Benim için onayla", "Tam otomatik"]);
});

it("shows Plan on the trigger with its icon, neutral, and only its check", async () => {
  await act(async () => root.render(<PermissionPresetPicker value="plan" onChange={changed} planAvailable />));
  expect(trigger().textContent).toContain("Plan");
  expect(trigger().querySelector('[data-testid="approval-mode-icon-plan"]')).not.toBeNull();
  expect(trigger().className).toContain("text-muted-foreground");
  expect(trigger().className).not.toContain("text-warning");
  const options = await openMenu();
  expect(document.querySelectorAll('[data-testid="approval-mode-selected"]')).toHaveLength(1);
  expect(options[0].querySelector('[data-testid="approval-mode-selected"]')).not.toBeNull();
});

// Acceptance 11.
it("is reachable by keyboard: the arrow opens it, arrows move, Enter chooses", async () => {
  const chosen = vi.fn();
  await act(async () => root.render(<PermissionPresetPicker value="ask" onChange={chosen} planAvailable />));
  expect(trigger().getAttribute("aria-haspopup")).toBe("menu");
  await openMenu();
  const menu = document.querySelector<HTMLElement>('[role="menu"]')!;
  await act(async () => menu.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true })));
  await act(async () => (document.activeElement as HTMLElement).dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true })));
  expect(chosen).toHaveBeenCalledTimes(1);
  expect(["plan", "ask", "auto_risky", "full_auto"]).toContain(chosen.mock.calls[0][0]);
});

// Acceptance 2.
it("Plan keeps the mode under it, writes only the plan preset to the gateway and nothing to the chat's record", async () => {
  await act(async () => root.render(<Harness defaultMode="auto_risky" />));
  const options = await openMenu();
  await act(async () => options[0].click());
  await flush();
  expect(state.preset).toBe("plan");
  expect(state.mode).toBe("auto_risky");
  expect(state.plan).toBe(true);
  expect(trigger().textContent).toContain("Plan");
  expect(presetWrites()).toEqual([["/v1/chat/permission-preset", { session_id: "chat-7", preset: "plan" }]]);
  expect(mocks.apiJson.mock.calls.some((call) => call[0] === "backend")).toBe(false);
});

// Acceptance 3.
it("a mode leaves plan mode: the preset is written live and saved with the chat", async () => {
  writePlanMode("session:7", true);
  await act(async () => root.render(<Harness />));
  expect(state.preset).toBe("plan");
  const options = await openMenu();
  await act(async () => options[3].click());
  await flush();
  expect(state.preset).toBe("full_auto");
  expect(state.plan).toBe(false);
  expect(readPlanMode("session:7")).toBe(false);
  expect(presetWrites()).toEqual([["/v1/chat/permission-preset", { session_id: "chat-7", preset: "full_auto" }]]);
  expect(mocks.apiJson).toHaveBeenCalledWith("backend", "PATCH", "/chat/sessions/7", { approval_mode: "full_auto" });
});

// Acceptance 4.
it("a draft's Plan stays local and reaches the gateway once its first turn made it a chat", async () => {
  await act(async () => root.render(<Harness scope="draft:3" sessionId={null} gatewaySessionId={null} />));
  await act(async () => state.change("plan"));
  expect(state.preset).toBe("plan");
  expect(mocks.apiJson).not.toHaveBeenCalled();
  // useChatSession does this when the first message creates the chat.
  carryDraftPlanMode("draft:3", "session:12");
  await act(async () => root.render(<Harness scope="session:12" sessionId={12} gatewaySessionId="chat-12" />));
  await flush();
  expect(state.preset).toBe("plan");
  expect(presetWrites()).toEqual([["/v1/chat/permission-preset", { session_id: "chat-12", preset: "plan" }]]);
  // Once only.
  await act(async () => root.render(<Harness scope="session:12" sessionId={12} gatewaySessionId="chat-12" />));
  await flush();
  expect(presetWrites()).toHaveLength(1);
});

it("a draft's mode choice is not written to the gateway (the first turn carries it)", async () => {
  await act(async () => root.render(<Harness scope="draft:3" sessionId={null} gatewaySessionId={null} />));
  await act(async () => state.change("plan"));
  await act(async () => state.change("ask"));
  carryDraftPlanMode("draft:3", "session:12");
  await act(async () => root.render(<Harness scope="session:12" sessionId={12} gatewaySessionId="chat-12" />));
  await flush();
  expect(state.preset).toBe("ask");
  expect(presetWrites()).toEqual([]);
});

// Acceptance 5.
it("on opening a chat the gateway's plan mode wins over the local state", async () => {
  mocks.apiJson.mockImplementation(async (_service: string, method: string, path: string) => method === "GET"
    && path.startsWith("/v1/chat/permission-preset")
    ? { session_id: "chat-7", preset: "plan", approval_mode: "full_auto", plan_mode: true, plan_source: "model" } : {});
  await act(async () => root.render(<Harness cliSessionId="provider/7" gatewaySessionId={null} />));
  await flush();
  expect(presetReads().map((call) => call[2])).toEqual(["/v1/chat/permission-preset?cli_session_id=provider%2F7"]);
  expect(state.preset).toBe("plan");
  expect(state.mode).toBe("full_auto");
  expect(readPlanMode("session:7")).toBe(true);
});

it.each([
  [{ preset: "auto_risky", approval_mode: "auto_risky", plan_mode: false }, "auto_risky"],
  [{ preset: "", plan_mode: false }, "ask"],
] as const)("on opening a chat the gateway's %o shows %s, and clears a stale local plan", async (answer, shown) => {
  writePlanMode("session:7", true);
  mocks.apiJson.mockImplementation(async (_service: string, method: string, path: string) => method === "GET"
    && path.startsWith("/v1/chat/permission-preset") ? { session_id: "chat-7", ...answer } : {});
  await act(async () => root.render(<Harness />));
  await flush();
  expect(presetReads().map((call) => call[2])).toEqual(["/v1/chat/permission-preset?session_id=chat-7"]);
  expect(state.preset).toBe(shown);
  expect(readPlanMode("session:7")).toBe(false);
  expect(mocks.apiJson.mock.calls.some((call) => call[1] === "POST" || call[1] === "PATCH")).toBe(false);
});

it("reads again when a turn ends, and a choice made meanwhile is not overwritten by an older answer", async () => {
  let answer: Record<string, unknown> = { preset: "ask", approval_mode: "ask", plan_mode: false };
  mocks.apiJson.mockImplementation(async (_service: string, method: string, path: string) => method === "GET"
    && path.startsWith("/v1/chat/permission-preset") ? { session_id: "chat-7", ...answer } : {});
  await act(async () => root.render(<Harness turnActive />));
  await flush();
  expect(presetReads()).toHaveLength(1);
  answer = { preset: "plan", approval_mode: "ask", plan_mode: true };
  await act(async () => root.render(<Harness turnActive={false} />));
  await flush();
  expect(presetReads()).toHaveLength(2);
  expect(state.preset).toBe("plan");
  // A read in flight when the person chooses is dropped.
  let release!: (value: unknown) => void;
  mocks.apiJson.mockImplementation((_service: string, method: string, path: string) => method === "GET"
    && path.startsWith("/v1/chat/permission-preset") ? new Promise((resolve) => { release = resolve; }) : Promise.resolve({}));
  await act(async () => root.render(<Harness turnActive />));
  await act(async () => root.render(<Harness turnActive={false} />));
  await act(async () => state.change("full_auto"));
  await act(async () => release({ session_id: "chat-7", preset: "plan", approval_mode: "ask", plan_mode: true }));
  await flush();
  expect(state.preset).toBe("full_auto");
});

// Acceptance 7 (hook level; the card's own flow is in chat-native-only-agent.test.tsx).
it("an approved plan brings back the mode under it", async () => {
  await act(async () => root.render(<Harness defaultMode="auto_risky" />));
  await act(async () => state.change("plan"));
  expect(state.preset).toBe("plan");
  await act(async () => closeActivePlanMode("session:7"));
  expect(state.preset).toBe("auto_risky");
});

it("Plan is not offered where plan mode is not: the preset is the mode even with a local plan state", async () => {
  writePlanMode("session:7", true);
  await act(async () => root.render(<Harness planAvailable={false} />));
  expect(state.preset).toBe("ask");
  expect(state.plan).toBe(false);
  await act(async () => state.change("plan"));
  expect(presetWrites()).toEqual([]);
});

// Review fix 1, finding 5: the trigger's name carries the choice, and the menu says which item is chosen.
it("names the chosen preset on the trigger and marks the chosen item as checked", async () => {
  await act(async () => root.render(<PermissionPresetPicker value="plan" onChange={changed} planAvailable />));
  expect(trigger().getAttribute("aria-label")).toBe("İzin hazır ayarı: Plan");
  const options = await openMenu();
  expect(options).toHaveLength(4);
  expect(options.map((option) => option.getAttribute("aria-checked"))).toEqual(["true", "false", "false", "false"]);
  await act(async () => root.render(<PermissionPresetPicker value="full_auto" onChange={changed} planAvailable={false} />));
  expect(trigger().getAttribute("aria-label")).toBe("İzin hazır ayarı: Tam otomatik");
});

// A gateway answer to hold back until the test lets it through.
function heldReads() {
  const releases: ((value: unknown) => void)[] = [];
  mocks.apiJson.mockImplementation((_service: string, method: string, path: string) => method === "GET"
    && path.startsWith("/v1/chat/permission-preset") ? new Promise((resolve) => { releases.push(resolve); }) : Promise.resolve({}));
  return releases;
}

// Review fix 1, finding 2: a read asked before the stream moved the chat to Plan does not take it out again.
it("an older read does not undo a plan_mode event that came while it was in flight", async () => {
  const releases = heldReads();
  await act(async () => root.render(<Harness />));
  await flush();
  expect(releases).toHaveLength(1);
  // useChatSession does this for the turn's plan_mode event.
  await act(async () => writePlanMode("session:7", true));
  await act(async () => releases[0]({ session_id: "chat-7", preset: "ask", approval_mode: "ask", plan_mode: false }));
  await flush();
  expect(state.preset).toBe("plan");
  // The next turn asks for plan mode (chat-screen sends state.plan as plan_mode).
  expect(state.plan).toBe(true);
});

it("an older read does not bring Plan back after the plan was approved", async () => {
  writePlanMode("session:7", true);
  const releases = heldReads();
  await act(async () => root.render(<Harness defaultMode="auto_risky" />));
  await flush();
  expect(state.preset).toBe("plan");
  // The plan card's approval.
  await act(async () => closeActivePlanMode("session:7"));
  await act(async () => releases[0]({ session_id: "chat-7", preset: "plan", approval_mode: "auto_risky", plan_mode: true }));
  await flush();
  expect(state.preset).toBe("auto_risky");
  expect(readPlanMode("session:7")).toBe(false);
});

it("an older read of another chat is dropped when the chat changes", async () => {
  const releases = heldReads();
  await act(async () => root.render(<Harness />));
  await flush();
  await act(async () => root.render(<Harness scope="session:8" sessionId={8} gatewaySessionId="chat-8" />));
  await act(async () => releases[0]({ session_id: "chat-7", preset: "plan", approval_mode: "ask", plan_mode: true }));
  await flush();
  expect(readPlanMode("session:7")).toBe(false);
  expect(state.preset).toBe("ask");
});

// Review fix 1, finding 3: Plan reaches the gateway only where the chat has plan mode.
it("a draft's Plan is dropped when its first turn went to a target without plan mode", async () => {
  await act(async () => root.render(<Harness scope="draft:3" sessionId={null} gatewaySessionId={null} />));
  await act(async () => state.change("plan"));
  expect(state.preset).toBe("plan");
  // useChatSession: the first turn's target has no plan mode.
  carryDraftPlanMode("draft:3", "session:12", false);
  expect(readPlanMode("session:12")).toBe(false);
  await act(async () => root.render(<Harness scope="session:12" sessionId={12} gatewaySessionId="chat-12" planAvailable={false} />));
  await flush();
  expect(state.preset).toBe("ask");
  expect(presetWrites()).toEqual([]);
});

it("a Plan waiting for the gateway is not written once the chat has no plan mode", async () => {
  await act(async () => root.render(<Harness scope="draft:3" sessionId={null} gatewaySessionId={null} />));
  await act(async () => state.change("plan"));
  carryDraftPlanMode("draft:3", "session:12");
  await act(async () => root.render(<Harness scope="session:12" sessionId={12} gatewaySessionId="chat-12" planAvailable={false} />));
  await flush();
  expect(presetWrites()).toEqual([]);
  expect(readPlanMode("session:12")).toBe(false);
  // Nor later, should the chat show Plan again.
  await act(async () => root.render(<Harness scope="session:12" sessionId={12} gatewaySessionId="chat-12" />));
  await flush();
  expect(presetWrites()).toEqual([]);
});

it("a Plan chosen before the gateway named the session is not written if the chat lost plan mode meanwhile", async () => {
  await act(async () => root.render(<Harness gatewaySessionId={null} />));
  await act(async () => state.change("plan"));
  expect(presetWrites()).toEqual([]);
  await act(async () => root.render(<Harness planAvailable={false} />));
  await flush();
  expect(presetWrites()).toEqual([]);
});

it("a chat without plan mode shows the mode under a gateway's plan_mode:true and does not send plan mode", async () => {
  mocks.apiJson.mockImplementation(async (_service: string, method: string, path: string) => method === "GET"
    && path.startsWith("/v1/chat/permission-preset") ? { session_id: "chat-7", preset: "plan", approval_mode: "full_auto", plan_mode: true } : {});
  await act(async () => root.render(<Harness planAvailable={false} />));
  await flush();
  expect(state.preset).toBe("full_auto");
  expect(state.plan).toBe(false);
  expect(trigger().getAttribute("aria-label")).toBe("İzin hazır ayarı: Tam otomatik");
  const options = await openMenu();
  expect(options.map((option) => option.querySelector(".font-medium")?.textContent)).toEqual(
    ["Her seferinde sor", "Benim için onayla", "Tam otomatik"]);
});

// Acceptance 8.
it("an older gateway (404) shows no error: plan stays local and modes go to the approval-mode endpoint", async () => {
  const warning = vi.spyOn(console, "warn").mockImplementation(() => {});
  mocks.apiJson.mockImplementation(async (_service: string, _method: string, path: string) => {
    if (path.startsWith("/v1/chat/permission-preset")) throw missing(404);
    return {};
  });
  await act(async () => root.render(<Harness />));
  await flush();
  await act(async () => state.change("plan"));
  await flush();
  expect(state.preset).toBe("plan");
  await act(async () => state.change("full_auto"));
  await flush();
  expect(state.preset).toBe("full_auto");
  expect(container.querySelector('[role="alert"]')).toBeNull();
  expect(state.error).toBeNull();
  // The opening read's 404 is remembered: no write goes to the new endpoint, Plan writes nothing, the mode goes to the old one.
  expect(presetWrites()).toEqual([["/v1/chat/approval-mode", { session_id: "chat-7", mode: "full_auto" }]]);
  expect(presetReads()).toHaveLength(1);
  expect(warning).not.toHaveBeenCalled();
});
