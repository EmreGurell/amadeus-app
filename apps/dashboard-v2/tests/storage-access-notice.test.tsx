import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { StorageAccessNotice, readStorageBlocked } from "@/components/app/storage-access-notice";
import { parseGatewayMeta } from "@/lib/gateway-compat";

const mocks = vi.hoisted(() => ({ apiJson: vi.fn(), invoke: vi.fn() }));
vi.mock("@/lib/api", async (original) => ({ ...(await original<typeof import("@/lib/api")>()), apiJson: mocks.apiJson }));
vi.mock("@tauri-apps/api/core", () => ({ invoke: mocks.invoke }));
vi.mock("@tauri-apps/api/event", () => ({ listen: vi.fn(), emit: vi.fn() }));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
let host: HTMLDivElement, root: Root;
beforeEach(() => { vi.useFakeTimers(); mocks.apiJson.mockReset(); mocks.invoke.mockReset(); host = document.createElement("div"); document.body.append(host); root = createRoot(host); });
afterEach(() => { act(() => root.unmount()); host.remove(); vi.useRealTimers(); });

const flush = () => act(async () => { await Promise.resolve(); });
const tick = (ms = 30_000) => act(async () => { await vi.advanceTimersByTimeAsync(ms); });
const alertEl = () => host.querySelector("[role=alert]");
const button = (label: string) => [...host.querySelectorAll("button")].find((b) => b.textContent === label)!;

function mount(states: Array<boolean | null>, relaunch = vi.fn().mockResolvedValue(undefined)) {
  let i = 0;
  const check = vi.fn(async () => states[Math.min(i++, states.length - 1)]!);
  act(() => { root.render(<StorageAccessNotice check={check} relaunch={relaunch} />); });
  return { check, relaunch };
}

test("blocked shows the warning with both buttons", async () => {
  mount([true]);
  await flush();
  expect(alertEl()?.textContent).toContain("Dosyalara erişim kesildi");
  expect(alertEl()?.textContent).toContain("Çalışan işler durur.");
  expect(button("Yeniden başlat")).toBeTruthy();
  expect(button("Sonra")).toBeTruthy();
});

test("open stays silent", async () => {
  mount([false]);
  await flush();
  expect(alertEl()).toBeNull();
});

test("Sonra hides it for this outage; recovery clears it; a new cut shows it again", async () => {
  mount([true, true, false, true]);
  await flush();
  act(() => button("Sonra").click());
  expect(alertEl()).toBeNull();
  await tick(); // still blocked: stays hidden
  expect(alertEl()).toBeNull();
  await tick(); // recovered
  expect(alertEl()).toBeNull();
  await tick(); // cut again
  expect(alertEl()).not.toBeNull();
});

test("recovery removes the warning by itself", async () => {
  mount([true, false]);
  await flush();
  expect(alertEl()).not.toBeNull();
  await tick();
  expect(alertEl()).toBeNull();
});

test("an unreachable poll changes nothing", async () => {
  mount([true, null, null]);
  await flush();
  await tick();
  await tick();
  expect(alertEl()).not.toBeNull();
});

test("a failed restart is shown and the warning stays", async () => {
  const relaunch = vi.fn().mockRejectedValue("Bu sürüm kendini yeniden başlatamıyor; uygulamayı kapatıp açın");
  mount([true], relaunch);
  await flush();
  await act(async () => { button("Yeniden başlat").click(); });
  expect(relaunch).toHaveBeenCalledTimes(1);
  expect(host.querySelector("[data-testid=storage-restart-error]")?.textContent).toContain("kendini yeniden başlatamıyor");
  expect(alertEl()).not.toBeNull();
});

test("does not poll while the window is hidden", async () => {
  const hidden = vi.spyOn(document, "hidden", "get").mockReturnValue(true);
  const { check } = mount([true]);
  await flush();
  await tick();
  expect(check).not.toHaveBeenCalled();
  hidden.mockReturnValue(false);
  await act(async () => { document.dispatchEvent(new Event("visibilitychange")); });
  expect(check).toHaveBeenCalledTimes(1);
  hidden.mockRestore();
});

test("the real check asks this Mac's gateway only (no remote target) and reads the flag", async () => {
  mocks.apiJson.mockResolvedValue({ api_version: 1, min_client_api: 1, capabilities: [], gateway_version: "x", storage_blocked: true });
  expect(await readStorageBlocked()).toBe(true);
  expect(mocks.apiJson).toHaveBeenCalledWith("gateway", "GET", "/v1/meta");
  expect(mocks.apiJson.mock.calls[0]).toHaveLength(3);
  mocks.apiJson.mockResolvedValue({ api_version: 1, min_client_api: 1, capabilities: [], gateway_version: "x" });
  expect(await readStorageBlocked()).toBe(false);
  mocks.apiJson.mockRejectedValue(new Error("ağ"));
  expect(await readStorageBlocked()).toBeNull();
  mocks.apiJson.mockResolvedValue({ nonsense: true });
  expect(await readStorageBlocked()).toBeNull();
});

test("meta parsing knows the field and defaults to false", () => {
  const base = { api_version: 1, min_client_api: 1, capabilities: [], gateway_version: "x" };
  expect(parseGatewayMeta({ ...base, storage_blocked: true })?.storageBlocked).toBe(true);
  expect(parseGatewayMeta(base)?.storageBlocked).toBe(false);
  expect(parseGatewayMeta({ ...base, storage_blocked: "yes" })?.storageBlocked).toBe(false);
});
