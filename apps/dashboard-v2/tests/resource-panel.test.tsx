import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { ResourcePanel, type ResourceSnapshot } from "@/components/app/sidebar-footer/resource-usage";
const api = vi.hoisted(() => ({ apiJsonWithTimeout: vi.fn() }));
vi.mock("@/lib/chat-turn-manager", () => ({ getManagedChatTurn: () => undefined }));
vi.mock("@/lib/api", () => api);
const snapshot: ResourceSnapshot = {
  collected_at: "2026-10-19T12:00:00Z", total_rss_bytes: 1024 ** 3,
  host: { memory_total_bytes: 16 * 1024 ** 3, memory_used_bytes: 8 * 1024 ** 3, load_average: [1, 2, 3] },
  processes: [
    { pid: 10, ppid: 1, pgid: 10, kind: "app", rss_bytes: 256 * 1024 ** 2, cpu_percent: 1, can_stop: false },
    { pid: 20, ppid: 10, pgid: 20, kind: "gateway", rss_bytes: 256 * 1024 ** 2, cpu_percent: 2, can_stop: false },
    { pid: 21, ppid: 10, pgid: 21, kind: "backend", rss_bytes: 0, cpu_percent: 3, can_stop: false },
    { pid: 30, ppid: 20, pgid: 30, kind: "agent", rss_bytes: 256 * 1024 ** 2, cpu_percent: 7, can_stop: true, session_id: "session-fixture" },
    { pid: 31, ppid: 30, pgid: 30, kind: "agent", rss_bytes: 256 * 1024 ** 2, cpu_percent: 5, can_stop: false, session_id: "session-fixture" },
  ],
};
describe("resource panel", () => {
  let root: Root; let container: HTMLDivElement;
  let refresh: ReturnType<typeof vi.fn>;
  beforeEach(() => {
    globalThis.IS_REACT_ACT_ENVIRONMENT = true;
    api.apiJsonWithTimeout.mockReset().mockResolvedValue({ status: "cancel_requested" });
    refresh = vi.fn();
    container = document.createElement("div"); document.body.append(container); root = createRoot(container);
  });
  afterEach(async () => { await act(async () => root.unmount()); document.body.innerHTML = ""; vi.restoreAllMocks(); });
  async function render(value: ResourceSnapshot | null = snapshot, failed = false) {
    await act(async () => root.render(<ResourcePanel snapshot={value} failed={failed}
      titles={new Map([["session-fixture", "Örnek sohbet"]])} refresh={refresh} />));
  }
  const click = async (label: string) => { await act(async () => document.querySelector<HTMLButtonElement>(`button[aria-label="${label}"]`)?.click()); };

  it("shows total RSS, host summary, grouped process tree and chat titles", async () => {
    await render();
    expect(container.textContent?.includes("1 GB")).toBe(true);
    for (const text of ["Uygulama", "Servisler", "Botlar", "Örnek sohbet", "Bilgisayarın belleği: 16 GB, dolu olan 8 GB", "%18"]) {
      expect(document.body.textContent?.includes(text)).toBe(true);
    }
    expect(document.querySelector('[data-process-pid="30"] ul [data-process-pid="31"]')).not.toBeNull();
    expect(document.querySelectorAll('button[aria-label^="Süreci durdur"]')).toHaveLength(1);
  }, 5000);

  it("requires confirmation and posts only the registered group leader", async () => {
    await render(); await click("Süreci durdur 30");
    expect(api.apiJsonWithTimeout).not.toHaveBeenCalled();
    await click("Durdurmayı onayla");
    expect(api.apiJsonWithTimeout).toHaveBeenCalledWith("gateway", "POST", "/v1/system/resources/30/stop", undefined, 8000);
    expect(refresh).toHaveBeenCalledTimes(1);
    expect(document.body.textContent?.includes("İptal istendi")).toBe(true);
  }, 5000);

  it("cancels the dialog without stopping and keeps service processes protected", async () => {
    await render(); await click("Süreci durdur 30"); await click("Durdurmaktan vazgeç");
    expect(api.apiJsonWithTimeout).not.toHaveBeenCalled();
    expect(document.querySelector('button[aria-label="Süreci durdur 20"]')).toBeNull();
  }, 5000);

  it("uses safe failure copy, preserves stale resources and allows a stop retry", async () => {
    const identity = ["synthetic", "example.invalid"].join("@");
    api.apiJsonWithTimeout.mockRejectedValue(new Error(identity));
    const warn = vi.spyOn(console, "warn").mockImplementation(() => {});
    const error = vi.spyOn(console, "error").mockImplementation(() => {});
    await render(snapshot, true); await click("Süreci durdur 30"); await click("Durdurmayı onayla");
    expect(document.body.textContent?.includes("Durdurma isteği gönderilemedi")).toBe(true);
    expect(document.body.textContent?.includes("Eski veri")).toBe(true);
    expect(document.body.innerHTML.includes(identity)).toBe(false);
    expect(warn).not.toHaveBeenCalled(); expect(error).not.toHaveBeenCalled();
    api.apiJsonWithTimeout.mockResolvedValue({ status: "cancel_requested" }); await click("Durdurmayı onayla");
    expect(refresh).toHaveBeenCalledTimes(1);
  }, 5000);

  it("handles loading, unavailable and empty process states without a false zero", async () => {
    await render(null); expect(document.body.textContent?.includes("yükleniyor")).toBe(true);
    await render(null, true); expect(document.body.textContent?.includes("alınamadı")).toBe(true);
    expect(container.textContent?.includes("0 MB")).toBe(false);
    await render({ ...snapshot, processes: [], total_rss_bytes: 0 });
    expect(document.body.textContent?.includes("İzlenen süreç yok")).toBe(true);
  }, 5000);
});
