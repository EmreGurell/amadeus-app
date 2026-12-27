// @vitest-environment jsdom
import { act, useState } from "react";
import { createRoot, type Root } from "react-dom/client";
import { PermissionPresetPicker as ApprovalModePicker } from "@/components/app/permission-preset-picker";
import { AgentWorkspaceStep } from "@/components/app/customize/agent-workspace-step";
import { agentFormFrom } from "@/components/app/customize/agent-dialog-types";
import { useChatApprovalMode } from "@/hooks/use-chat-approval-mode";
import type { ApprovalMode } from "@/lib/api";

const mocks = vi.hoisted(() => ({ apiJson: vi.fn() }));
vi.mock("@/lib/api", () => ({ apiJson: mocks.apiJson }));
let root: Root;
let container: HTMLDivElement;
let modeState: ReturnType<typeof useChatApprovalMode>;
const changed = vi.fn();
function deferred() {
  let resolve!: (value: unknown) => void;
  let reject!: (reason: Error) => void;
  const promise = new Promise((res, rej) => { resolve = res; reject = rej; });
  return { promise, resolve, reject };
}
function ModeHarness({ scope = "session:7", sessionId = 7, defaultMode = "ask", gatewaySessionId = "chat-gateway-7", cliSessionId = null }: {
  scope?: string; sessionId?: number | null; defaultMode?: ApprovalMode; gatewaySessionId?: string | null; cliSessionId?: string | null;
}) {
  modeState = useChatApprovalMode(scope, sessionId, defaultMode, changed, gatewaySessionId, cliSessionId);
  return <><ApprovalModePicker value={modeState.mode} onChange={(preset) => { if (preset !== "plan") modeState.change(preset); }} />
    {modeState.error && <span role="alert">{modeState.error}</span>}</>;
}
function WorkspaceHarness({ initial = "" }: { initial?: string }) {
  const [form, setForm] = useState(() => ({ ...agentFormFrom(), filesystemAccess: initial }));
  return <AgentWorkspaceStep form={form} onChange={setForm} />;
}
beforeEach(() => {
  mocks.apiJson.mockReset().mockResolvedValue({});
  changed.mockReset();
  container = document.createElement("div"); document.body.appendChild(container);
  root = createRoot(container); globalThis.IS_REACT_ACT_ENVIRONMENT = true;
});
afterEach(async () => { await act(async () => root.unmount()); document.body.innerHTML = ""; vi.restoreAllMocks(); });

it("shows the current label and all three menu descriptions, then selects full auto", async () => {
  await act(async () => root.render(<ModeHarness />));
  const trigger = container.querySelector<HTMLButtonElement>('button[aria-label^="İzin hazır ayarı"]')!;
  expect(trigger.textContent).toContain("Her seferinde sor");
  await act(async () => trigger.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true })));
  const options = [...document.querySelectorAll<HTMLElement>('[role="menuitemradio"]')];
  expect(options).toHaveLength(3);
  expect(options.map((option) => option.textContent)).toEqual([
    expect.stringContaining("Her seferinde sor"), expect.stringContaining("Sıradan işleri sormadan yapar"), expect.stringContaining("Engelli komutlar dışında"),
  ]);
  await act(async () => options[2].click());
  expect(trigger.textContent).toContain("Tam otomatik");
  expect(trigger.className).toContain("text-warning");
  expect(mocks.apiJson).toHaveBeenCalledWith("backend", "PATCH", "/chat/sessions/7", { approval_mode: "full_auto" });
});
it("tells that only full auto passes to sub-agents called into the conversation", async () => {
  await act(async () => root.render(<ApprovalModePicker value="ask" onChange={changed} />));
  const trigger = container.querySelector<HTMLButtonElement>('button[aria-label^="İzin hazır ayarı"]')!;
  await act(async () => trigger.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true })));
  const options = [...document.querySelectorAll<HTMLElement>('[role="menuitemradio"]')];
  const note = "Konuşmaya çağrılan yardımcı botlara da geçer";
  expect(options.map((option) => option.textContent?.includes(note))).toEqual([false, false, true]);
  expect(options[2].textContent).toContain("Engelli komutlar dışında");
});
it.each(["ask", "auto_risky", "full_auto"] as const)("shows the %s icon and only its selection check", async (mode) => {
  await act(async () => root.render(<ApprovalModePicker value={mode} onChange={changed} />));
  const trigger = container.querySelector<HTMLButtonElement>('button[aria-label^="İzin hazır ayarı"]')!;
  expect(trigger.querySelector(`[data-testid="approval-mode-icon-${mode}"]`)).not.toBeNull();
  expect(trigger.querySelector(`.icon-${{ ask: "hand", auto_risky: "shield-check", full_auto: "zap" }[mode]}`)).not.toBeNull();
  expect(trigger.querySelector(".icon-chevron-down")).not.toBeNull();
  expect(trigger.className.includes("text-warning")).toBe(mode === "full_auto");
  await act(async () => trigger.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true })));
  const options = [...document.querySelectorAll<HTMLElement>('[role="menuitemradio"]')];
  expect(options).toHaveLength(3);
  expect(document.querySelectorAll('[data-testid="approval-mode-selected"]')).toHaveLength(1);
  expect(options[["ask", "auto_risky", "full_auto"].indexOf(mode)].querySelector('[data-testid="approval-mode-selected"]')).not.toBeNull();
  expect(options[2].querySelector('[data-testid="approval-option-icon-full_auto"]')?.classList.contains("text-warning")).toBe(true);
  expect(options[2].querySelector(".font-medium")?.classList.contains("text-warning")).toBe(true);
  expect(document.querySelector('[role="separator"]')).toBeNull();
});
it("opens the menu when openPickerRequest changes", async () => {
  await act(async () => root.render(<ApprovalModePicker value="ask" onChange={changed} openPickerRequest={0} />));
  expect(document.querySelector('[role="menu"]')).toBeNull();
  await act(async () => root.render(<ApprovalModePicker value="ask" onChange={changed} openPickerRequest={1} />));
  expect(document.querySelectorAll('[role="menuitemradio"]')).toHaveLength(3);
});
it("uses a saved or agent default, keeps draft choices local and isolates other conversations", async () => {
  await act(async () => root.render(<ModeHarness scope="draft:1" sessionId={null} defaultMode="auto_risky" />));
  expect(modeState.mode).toBe("auto_risky");
  await act(async () => modeState.change("full_auto"));
  expect(modeState.mode).toBe("full_auto"); expect(mocks.apiJson).not.toHaveBeenCalled();
  await act(async () => root.render(<ModeHarness scope="session:8" sessionId={8} defaultMode="ask" />));
  expect(modeState.mode).toBe("ask");
});
it("serializes changes made during a turn and restores the last saved choice on failure", async () => {
  vi.spyOn(console, "warn").mockImplementation(() => {});
  await act(async () => root.render(<ModeHarness />));
  let saves = 0;
  mocks.apiJson.mockImplementation(async (service: string) => {
    if (service === "backend" && ++saves === 2) throw new Error("unavailable");
    return {};
  });
  await act(async () => { modeState.change("auto_risky"); modeState.change("full_auto"); });
  expect(mocks.apiJson.mock.calls.filter((call) => call[0] === "backend").map((call) => call[3].approval_mode)).toEqual(["auto_risky", "full_auto"]);
  expect(modeState.mode).toBe("auto_risky"); expect(modeState.error).toContain("kaydedilemedi");
  expect(mocks.apiJson.mock.calls.filter((call) => call[0] === "gateway").map((call) => call[3])).toEqual([
    { session_id: "chat-gateway-7", preset: "auto_risky" },
    { session_id: "chat-gateway-7", preset: "full_auto" },
    { session_id: "chat-gateway-7", preset: "auto_risky" },
  ]);
});
it("shows only the three current file access options", async () => {
  await act(async () => root.render(<WorkspaceHarness />));
  expect(container.querySelectorAll('button[aria-pressed]')).toHaveLength(3);
  expect(container.textContent).not.toContain("eski ayar");
  expect(container.textContent).toContain("klasör dışı okuma için sorar");
});
it.each(["workspace_rw", "full"])("preserves %s as a legacy option until another option is selected", async (initial) => {
  await act(async () => root.render(<WorkspaceHarness initial={initial} />));
  expect(container.querySelectorAll('button[aria-pressed]')).toHaveLength(4);
  expect(container.querySelector('button[aria-pressed="true"]')?.textContent).toContain("(eski ayar)");
  await act(async () => (container.querySelector('button[aria-pressed]') as HTMLButtonElement).click());
  expect(container.querySelectorAll('button[aria-pressed]')).toHaveLength(3);
  expect(container.textContent).not.toContain("eski ayar");
});

it("updates the actual gateway session immediately while persistence is still pending", async () => {
  let finishSave!: (value: unknown) => void;
  mocks.apiJson.mockImplementation((service: string) => service === "backend"
    ? new Promise((resolve) => { finishSave = resolve; }) : Promise.resolve({ applied: true }));
  await act(async () => root.render(<ModeHarness />));
  await act(async () => modeState.change("full_auto"));
  expect(mocks.apiJson).toHaveBeenCalledWith("gateway", "POST", "/v1/chat/permission-preset", {
    session_id: "chat-gateway-7", preset: "full_auto",
  });
  expect(changed).not.toHaveBeenCalled();
  await act(async () => finishSave({}));
  expect(changed).toHaveBeenCalledOnce();
});
it.each([
  ["full_auto", "ask"], ["full_auto", "auto_risky"], ["auto_risky", "ask"], ["ask", "full_auto"],
] as const)("warns when live POST fails for %s → %s and keeps the selected mode", async (initial, next) => {
  const warning = vi.spyOn(console, "warn").mockImplementation(() => {});
  mocks.apiJson.mockImplementation(async (service: string) => {
    if (service === "gateway") throw new Error("offline");
    return {};
  });
  await act(async () => root.render(<ModeHarness defaultMode={initial} />));
  await act(async () => modeState.change(next));
  expect(modeState.mode).toBe(next);
  expect(container.querySelector('[role="alert"]')?.textContent).toBe(
    "Onay modu uygulanamadı; çalışan iş ve konuşmaya çağrılan yardımcı botlar eski modda sürebilir.");
  expect(mocks.apiJson).toHaveBeenCalledWith("backend", "PATCH", "/chat/sessions/7", { approval_mode: next });
  expect(changed).toHaveBeenCalledOnce();
  expect(warning).toHaveBeenCalledWith("Canlı onay modu uygulanamadı:", expect.any(Error));
});
it("keeps gateway changes ordered and isolates the selected conversation", async () => {
  await act(async () => root.render(<ModeHarness />));
  await act(async () => { modeState.change("auto_risky"); modeState.change("ask"); });
  await act(async () => root.render(<ModeHarness sessionId={8} scope="session:8" gatewaySessionId="chat-gateway-8" />));
  await act(async () => modeState.change("full_auto"));
  expect(mocks.apiJson.mock.calls.filter((call) => call[0] === "gateway").map((call) => call[3])).toEqual([
    { session_id: "chat-gateway-7", preset: "auto_risky" },
    { session_id: "chat-gateway-7", preset: "ask" },
    { session_id: "chat-gateway-8", preset: "full_auto" },
  ]);
});
it("persists idle chats whose gateway identity has not been observed", async () => {
  await act(async () => root.render(<ModeHarness gatewaySessionId={null} />));
  await act(async () => modeState.change("full_auto"));
  expect(mocks.apiJson).toHaveBeenCalledOnce();
  expect(mocks.apiJson).toHaveBeenCalledWith("backend", "PATCH", "/chat/sessions/7", { approval_mode: "full_auto" });
  expect(modeState.error).toBeNull();
});

it("applies a choice made before the turn's first event once the gateway session is known", async () => {
  await act(async () => root.render(<ModeHarness defaultMode="full_auto" gatewaySessionId={null} />));
  await act(async () => modeState.change("ask"));
  expect(mocks.apiJson.mock.calls.some((call) => call[0] === "gateway")).toBe(false);
  await act(async () => root.render(<ModeHarness defaultMode="full_auto" gatewaySessionId="chat-gateway-7" />));
  expect(mocks.apiJson.mock.calls.filter((call) => call[0] === "gateway").map((call) => call[3])).toEqual([
    { session_id: "chat-gateway-7", preset: "ask" },
  ]);
  await act(async () => root.render(<ModeHarness defaultMode="full_auto" gatewaySessionId="chat-gateway-7" />));
  expect(mocks.apiJson.mock.calls.filter((call) => call[0] === "gateway")).toHaveLength(1);
});
it("does not carry a pending choice into another conversation", async () => {
  await act(async () => root.render(<ModeHarness gatewaySessionId={null} />));
  await act(async () => modeState.change("full_auto"));
  await act(async () => root.render(<ModeHarness scope="session:8" sessionId={8} gatewaySessionId="chat-gateway-8" />));
  expect(mocks.apiJson.mock.calls.some((call) => call[0] === "gateway")).toBe(false);
});

it("resolves a saved provider alias before the first gateway stream event", async () => {
  mocks.apiJson.mockImplementation(async (_service: string, method: string) =>
    method === "GET" ? { session_id: "chat-resolved" } : {});
  await act(async () => root.render(<ModeHarness gatewaySessionId={null} cliSessionId="provider/7" />));
  await act(async () => modeState.change("full_auto"));
  expect(mocks.apiJson).toHaveBeenCalledWith("gateway", "GET", "/v1/chat/approval-mode?cli_session_id=provider%2F7");
  expect(mocks.apiJson).toHaveBeenCalledWith("gateway", "POST", "/v1/chat/permission-preset", { session_id: "chat-resolved", preset: "full_auto" });
});

it("warns when alias lookup fails without changing the restrictive selection", async () => {
  vi.spyOn(console, "warn").mockImplementation(() => {});
  mocks.apiJson.mockImplementation(async (_service: string, method: string) => {
    if (method === "GET") throw new Error("offline");
    return {};
  });
  await act(async () => root.render(<ModeHarness defaultMode="full_auto" gatewaySessionId={null} cliSessionId="provider/7" />));
  await act(async () => modeState.change("ask"));
  expect(modeState.mode).toBe("ask");
  expect(container.querySelector('[role="alert"]')?.textContent).toContain("Onay modu uygulanamadı");
  expect(mocks.apiJson.mock.calls.some((call) => call[1] === "POST")).toBe(false);
  expect(changed).toHaveBeenCalledOnce();
});

it("does not warn when the gateway reports applied:false", async () => {
  mocks.apiJson.mockResolvedValue({ applied: false });
  await act(async () => root.render(<ModeHarness defaultMode="full_auto" />));
  await act(async () => modeState.change("ask"));
  expect(mocks.apiJson).toHaveBeenCalledWith("gateway", "POST", "/v1/chat/permission-preset", {
    session_id: "chat-gateway-7", preset: "ask",
  });
  expect(modeState.mode).toBe("ask");
  expect(container.querySelector('[role="alert"]')).toBeNull();
});

it("resolves the alias for rollback as well as the initial live change", async () => {
  vi.spyOn(console, "warn").mockImplementation(() => {});
  mocks.apiJson.mockImplementation(async (service: string, method: string) => {
    if (service === "backend") throw new Error("unavailable");
    return method === "GET" ? { session_id: "chat-resolved" } : {};
  });
  await act(async () => root.render(<ModeHarness gatewaySessionId={null} cliSessionId="provider/7" />));
  await act(async () => modeState.change("full_auto"));
  expect(modeState.mode).toBe("ask");
  expect(mocks.apiJson.mock.calls.filter((call) => call[1] === "GET")).toHaveLength(2);
  expect(mocks.apiJson.mock.calls.filter((call) => call[1] === "POST").map((call) => call[3])).toEqual([
    { session_id: "chat-resolved", preset: "full_auto" },
    { session_id: "chat-resolved", preset: "ask" },
  ]);
});

it("queues rollback behind a pending live request and keeps the save error when both live requests fail", async () => {
  vi.spyOn(console, "warn").mockImplementation(() => {});
  const live = deferred();
  mocks.apiJson.mockImplementation((service: string) => {
    if (service === "backend") return Promise.reject(new Error("save failed"));
    return live.promise;
  });
  await act(async () => root.render(<ModeHarness />));
  await act(async () => modeState.change("full_auto"));
  expect(modeState.mode).toBe("ask");
  expect(mocks.apiJson.mock.calls.filter((call) => call[0] === "gateway")).toHaveLength(1);
  await act(async () => live.reject(new Error("offline")));
  expect(mocks.apiJson.mock.calls.filter((call) => call[0] === "gateway").map((call) => call[3].preset)).toEqual(["full_auto", "ask"]);
  expect(container.querySelector('[role="alert"]')?.textContent).toBe("Onay modu kaydedilemedi; yeniden seç.");
});

it("replaces an earlier live warning with the save error when persistence later fails", async () => {
  vi.spyOn(console, "warn").mockImplementation(() => {});
  const save = deferred();
  mocks.apiJson.mockImplementation((service: string) => service === "backend"
    ? save.promise : Promise.reject(new Error("offline")));
  await act(async () => root.render(<ModeHarness />));
  await act(async () => modeState.change("full_auto"));
  expect(modeState.error).toContain("Onay modu uygulanamadı");
  await act(async () => save.reject(new Error("save failed")));
  expect(modeState.mode).toBe("ask");
  expect(container.querySelector('[role="alert"]')?.textContent).toBe("Onay modu kaydedilemedi; yeniden seç.");
});

it("ignores a stale live failure while applying the newest choice in order", async () => {
  vi.spyOn(console, "warn").mockImplementation(() => {});
  const live = deferred();
  mocks.apiJson.mockImplementationOnce(() => live.promise);
  await act(async () => root.render(<ModeHarness />));
  await act(async () => modeState.change("full_auto"));
  await act(async () => modeState.change("ask"));
  await act(async () => live.reject(new Error("offline")));
  expect(modeState.mode).toBe("ask");
  expect(modeState.error).toBeNull();
  expect(mocks.apiJson.mock.calls.filter((call) => call[0] === "gateway").map((call) => call[3].preset)).toEqual(["full_auto", "ask"]);
});

it("does not enqueue stale rollback after a newer selection", async () => {
  vi.spyOn(console, "warn").mockImplementation(() => {});
  const save = deferred();
  mocks.apiJson.mockImplementation((service: string, _method: string, _path: string, body: { approval_mode?: string }) =>
    service === "backend" && body.approval_mode === "full_auto" ? save.promise : Promise.resolve({}));
  await act(async () => root.render(<ModeHarness />));
  await act(async () => modeState.change("full_auto"));
  await act(async () => modeState.change("auto_risky"));
  await act(async () => save.reject(new Error("save failed")));
  expect(modeState.mode).toBe("auto_risky");
  expect(modeState.error).toBeNull();
  expect(mocks.apiJson.mock.calls.filter((call) => call[0] === "gateway").map((call) => call[3].preset)).toEqual(["full_auto", "auto_risky"]);
});
