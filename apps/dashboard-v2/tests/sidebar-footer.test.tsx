import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { SidebarFooter } from "@/components/app/sidebar-footer/sidebar-footer";
const mocks = vi.hoisted(() => ({ apiJsonWithTimeout: vi.fn(), apiJson: vi.fn(), invoke: vi.fn(), getVersion: vi.fn() }));
vi.mock("@/lib/api", () => ({ apiJsonWithTimeout: mocks.apiJsonWithTimeout, apiJson: mocks.apiJson }));
vi.mock("@tauri-apps/api/core", () => ({ invoke: mocks.invoke, Channel: class {} }));
vi.mock("@tauri-apps/api/app", () => ({ getVersion: mocks.getVersion }));
vi.mock("@/components/app/settings-accounts", () => ({ ProviderLogo: () => <svg aria-hidden="true" /> }));
vi.mock("@/lib/chat-turn-manager", () => ({ getManagedChatTurn: () => undefined }));
const USAGE = "/v1/accounts/usage"; const RESOURCES = "/v1/system/resources";
const resources = { collected_at: "2026-10-19T12:00:00Z", total_rss_bytes: 0, processes: [],
  host: { memory_total_bytes: 100, memory_used_bytes: 50, load_average: [0, 0, 0] } };
const account = (used: number) => ({ id: "a", brand: "claude", active: true, provider_quota_known: true, windows: [{ kind: "weekly", percent_used: used, resets_at: null }] });
const cli = (state: string) => ({ enabled: true, tools: [{ tool: "claude", package: "p", managed: true, state, installed_version: "1.0.0", latest_version: "1.1.0" }] });

describe("the bottom of the sidebar", () => {
  let root: Root; let container: HTMLDivElement; let state: DocumentVisibilityState; let used: number; let onToggleArchive: ReturnType<typeof vi.fn>; let onOpenSettings: ReturnType<typeof vi.fn>;
  beforeEach(() => {
    globalThis.IS_REACT_ACT_ENVIRONMENT = true;
    vi.useFakeTimers(); localStorage.clear(); state = "visible"; used = 10;
    vi.spyOn(document, "visibilityState", "get").mockImplementation(() => state);
    mocks.apiJsonWithTimeout.mockReset().mockImplementation(async (_service, _method, path) => path === USAGE ? { accounts: [account(used)] } : resources);
    mocks.apiJson.mockReset().mockResolvedValue(cli("up_to_date"));
    mocks.invoke.mockReset(); mocks.getVersion.mockReset().mockResolvedValue("0.3.0");
    onToggleArchive = vi.fn(); onOpenSettings = vi.fn();
    container = document.createElement("div"); document.body.append(container); root = createRoot(container);
  });
  afterEach(async () => {
    await act(async () => root.unmount()); document.body.innerHTML = ""; delete (window as any).__TAURI_INTERNALS__;
    vi.useRealTimers(); vi.restoreAllMocks();
  });
  const render = (viewerKey = "viewer-a") => act(async () => root.render(<SidebarFooter viewerKey={viewerKey} sessions={[]} archivedCount={3} archiveOpen={false}
    onToggleArchive={onToggleArchive} onOpenSettings={onOpenSettings} />));
  const calls = (path: string) => mocks.apiJsonWithTimeout.mock.calls.filter((args) => args[2] === path).length;
  const tick = (ms: number) => act(async () => { await vi.advanceTimersByTimeAsync(ms); });
  const button = (label: string) => document.querySelector<HTMLButtonElement>(`button[aria-label="${label}"]`);
  const click = (label: string) => act(async () => button(label)!.click());
  const mark = (label: string) => button(label)!.querySelector("[data-mark]")?.getAttribute("data-mark") ?? null;
  const visibility = (value: DocumentVisibilityState) => act(async () => { state = value; document.dispatchEvent(new Event("visibilitychange")); });

  it("has the archive with its count, and settings", async () => {
    await render();
    const archive = button("Arşiv, 3 sohbet")!;
    expect(archive.textContent).toBe("Arşiv3");
    await click("Arşiv, 3 sohbet"); await click("Ayarlar");
    expect(onToggleArchive).toHaveBeenCalledOnce(); expect(onOpenSettings).toHaveBeenCalledOnce();
  });

  it("reads the usage every minute, and the resources only while their panel is open", async () => {
    await render(); await tick(59_999);
    expect(calls(USAGE)).toBe(1); expect(calls(RESOURCES)).toBe(0);
    await tick(1); expect(calls(USAGE)).toBe(2);
    await click("Kaynak izleyici"); expect(calls(RESOURCES)).toBe(1);
    await tick(5_000); expect(calls(RESOURCES)).toBe(2);
    await click("Kaynak izleyici"); await tick(20_000); expect(calls(RESOURCES)).toBe(2);
  });

  it("reads nothing while the window is hidden", async () => {
    state = "hidden"; await render(); await tick(120_000); expect(calls(USAGE)).toBe(0);
    await visibility("visible"); expect(calls(USAGE)).toBe(1);
  });

  it("aborts an in-flight read on hide and ignores its late answer", async () => {
    let resolve!: (value: unknown) => void;
    mocks.apiJsonWithTimeout.mockImplementation(() => new Promise((done) => { resolve = done; }));
    await render(); await tick(120_000); expect(calls(USAGE)).toBe(1);
    const signal = mocks.apiJsonWithTimeout.mock.calls[0][5] as AbortSignal;
    await visibility("hidden"); expect(signal.aborted).toBe(true);
    await act(async () => resolve({ accounts: [account(99)] }));
    expect(mark("Kullanım limitleri")).toBeNull();
  });

  it("marks the gauge once a limit is nearly full, and names the limit", async () => {
    await render(); expect(mark("Kullanım limitleri")).toBeNull();
    used = 93; await tick(60_000);
    expect(mark("Kullanım limitleri")).toBe("warning");
    expect(button("Kullanım limitleri")!.title).toBe("Claude hesabı 1: Haftalık limitinin %93 kadarı doldu");
    await click("Kullanım limitleri"); expect(document.body.textContent).toContain("%93");
  });

  it("says when the usage cannot be read", async () => {
    mocks.apiJsonWithTimeout.mockRejectedValue(new Error("down"));
    await render(); await click("Kullanım limitleri");
    expect(document.querySelector('[role="status"]')?.textContent).toBe("Kullanım alınamadı.");
  });

  it("drops one viewer's numbers when another signs in", async () => {
    used = 95; await render(); expect(mark("Kullanım limitleri")).toBe("warning");
    mocks.apiJsonWithTimeout.mockImplementation(() => new Promise(() => {}));
    await render("viewer-b"); expect(mark("Kullanım limitleri")).toBeNull();
  });

  it.each([["up_to_date", null], ["waiting", "info"], ["busy", "info"], ["error", "warning"]])("shows %s updates as %s, with the versions in the panel", async (toolState, expected) => {
    (window as any).__TAURI_INTERNALS__ = {}; mocks.invoke.mockResolvedValue({ supported: false, enabled: false });
    mocks.apiJson.mockResolvedValue(cli(toolState as string));
    await render(); expect(mark("Güncellemeler")).toBe(expected);
    await click("Güncellemeler");
    expect(document.querySelector('[aria-label="Uygulama sürümü"]')?.textContent).toBe("v0.3.0");
    expect(document.body.textContent).toContain("Sürüm 1.0.0");
  });

  it("keeps the computer awake on request", async () => {
    (window as any).__TAURI_INTERNALS__ = {};
    mocks.invoke.mockImplementation(async (command: string, args?: { enabled: boolean }) => ({ supported: true, enabled: command === "keep_awake_set" && args!.enabled }));
    await render(); const coffee = "Bilgisayarı uyanık tut";
    expect(button(coffee)!.getAttribute("aria-pressed")).toBe("false");
    await click(coffee);
    expect(mocks.invoke).toHaveBeenLastCalledWith("keep_awake_set", { enabled: true });
    expect(button(coffee)!.getAttribute("aria-pressed")).toBe("true");
    expect(button(coffee)!.parentElement!.querySelector('[role="status"]')?.textContent).toBe("Bilgisayar uyanık kalacak");
    mocks.invoke.mockRejectedValue(new Error("no")); await click(coffee);
    expect(button(coffee)!.getAttribute("aria-pressed")).toBe("true"); expect(mark(coffee)).toBe("warning");
  });

  it("has no coffee where the system cannot be kept awake", async () => {
    (window as any).__TAURI_INTERNALS__ = {}; mocks.invoke.mockResolvedValue({ supported: false, enabled: false });
    await render(); expect(button("Bilgisayarı uyanık tut")).toBeNull();
  });
});
