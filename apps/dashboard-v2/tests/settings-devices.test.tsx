import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { SettingsDevices } from "@/components/app/settings-devices";
import { ApiError } from "@/lib/api";
import { connectionClient, resetServersForTests } from "@/lib/connection-client";
import { countdownLabel, devicesApi, lastSeenLabel, type PairedDevice } from "@/lib/devices-api";

vi.mock("@tauri-apps/api/core", () => ({ invoke: vi.fn() }));
let root: Root, container: HTMLDivElement;
beforeEach(() => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  resetServersForTests();
  vi.useFakeTimers({ shouldAdvanceTime: true });
  vi.spyOn(devicesApi, "phoneAddress").mockResolvedValue(null);
  container = document.createElement("div"); document.body.appendChild(container); root = createRoot(container);
});
afterEach(async () => { await act(async () => { root.unmount(); }); document.body.innerHTML = ""; vi.useRealTimers(); vi.restoreAllMocks(); });

const phone: PairedDevice = { id: "d1", name: "Telefon", platform: "ios", created_at: "2026-10-01T00:00:00Z", last_seen_at: null, revoked_at: null };
const button = (text: string) => Array.from(document.querySelectorAll("button")).find((item) => item.textContent === text);
// The devices of a saved server are picked in the panel; `server: false` stays on this Mac.
async function render(server = true) {
  vi.spyOn(connectionClient, "list").mockResolvedValue({
    servers: [{ id: "s1", name: "Atölye", url: "https://amadeus.example.test", signed_in: true }], default_env: "local",
  });
  await act(async () => { root.render(<SettingsDevices />); });
  if (!server) return;
  const select = document.querySelector<HTMLSelectElement>('select[aria-label="Cihazların sunucusu"]')!;
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, "value")!.set!.call(select, "s1");
    select.dispatchEvent(new Event("change", { bubbles: true }));
  });
}

it("lists paired devices with platform and last seen", async () => {
  vi.spyOn(devicesApi, "list").mockResolvedValue([{ ...phone, last_seen_at: new Date(Date.now() - 5 * 60_000).toISOString() }]);
  await render();
  expect(document.body.textContent).toContain("Telefon");
  expect(document.body.textContent).toContain("iOS · 5 dk önce");
});

it("shows an empty state and a load failure with retry", async () => {
  const list = vi.spyOn(devicesApi, "list").mockRejectedValueOnce(new Error("x")).mockResolvedValueOnce([]);
  await render(false);
  expect(document.querySelector('[role="alert"]')?.textContent).toContain("yüklenemedi");
  await act(async () => { button("Yeniden dene")!.click(); });
  expect(list).toHaveBeenCalledTimes(2);
  expect(document.body.textContent).toContain("Henüz eşleşmiş cihaz yok");
});

it("renames a device", async () => {
  vi.spyOn(devicesApi, "list").mockResolvedValue([phone]);
  const rename = vi.spyOn(devicesApi, "rename").mockResolvedValue({ ...phone, name: "iPhone" });
  await render();
  await act(async () => { button("Adı değiştir")!.click(); });
  const input = document.querySelector<HTMLInputElement>('input[aria-label="Cihaz adı"]')!;
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, "iPhone");
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await act(async () => { button("Kaydet")!.click(); });
  expect(rename).toHaveBeenCalledWith("d1", "iPhone", "s1");
  expect(document.body.textContent).toContain("iPhone");
});

it("revokes only after confirmation", async () => {
  vi.spyOn(devicesApi, "list").mockResolvedValue([phone]);
  const revoke = vi.spyOn(devicesApi, "revoke").mockResolvedValue({ ...phone, revoked_at: "2026-10-24T00:00:00Z" });
  await render();
  await act(async () => { button("İptal et")!.click(); });
  expect(revoke).not.toHaveBeenCalled();
  const confirm = Array.from(document.querySelectorAll("button")).filter((item) => item.textContent === "İptal et").at(-1)!;
  await act(async () => { confirm.click(); });
  expect(revoke).toHaveBeenCalledWith("d1", "s1");
  expect(document.body.textContent).toContain("Henüz eşleşmiş cihaz yok");
});

it("creates an enrollment code with the server address and a 10 minute countdown", async () => {
  vi.spyOn(devicesApi, "list").mockResolvedValue([]);
  vi.spyOn(devicesApi, "createEnrollment").mockResolvedValue({ code: "ABCD2345", expires_at: "2026-10-24T00:10:00Z" });
  await render();
  await act(async () => { button("Eşleştirme kodu oluştur")!.click(); });
  expect(document.querySelector("[data-enrollment-code]")?.textContent).toBe("ABCD2345");
  expect(document.querySelector("[data-enrollment-server]")?.textContent).toBe("https://amadeus.example.test");
  expect(document.querySelector('[role="timer"]')?.textContent).toContain("10:00");
  await act(async () => { vi.advanceTimersByTime(65_000); });
  expect(document.querySelector('[role="timer"]')?.textContent).toContain("8:55");
  await act(async () => { vi.advanceTimersByTime(10 * 60_000); });
  expect(document.querySelector("[data-enrollment-code]")).toBeNull();
  expect(document.body.textContent).toContain("Kodun süresi doldu");
});

it("refreshes the list while a code is live so a newly paired phone appears", async () => {
  const list = vi.spyOn(devicesApi, "list").mockResolvedValueOnce([]).mockResolvedValue([phone]);
  vi.spyOn(devicesApi, "createEnrollment").mockResolvedValue({ code: "ABCD2345", expires_at: "x" });
  await render(false);
  expect(document.body.textContent).toContain("Henüz eşleşmiş cihaz yok");
  await act(async () => { button("Eşleştirme kodu oluştur")!.click(); });
  await act(async () => { vi.advanceTimersByTime(4100); });
  expect(list.mock.calls.length).toBeGreaterThan(1);
  expect(document.body.textContent).toContain("Telefon");
  const callsAtExpiry = list.mock.calls.length;
  await act(async () => { vi.advanceTimersByTime(11 * 60_000); });
  const afterExpiry = list.mock.calls.length;
  await act(async () => { vi.advanceTimersByTime(30_000); });
  expect(list.mock.calls.length).toBe(afterExpiry);
  expect(afterExpiry).toBeGreaterThan(callsAtExpiry);
});

it("copies the code", async () => {
  vi.spyOn(devicesApi, "list").mockResolvedValue([]);
  vi.spyOn(devicesApi, "createEnrollment").mockResolvedValue({ code: "ABCD2345", expires_at: "x" });
  const writeText = vi.fn().mockResolvedValue(undefined);
  Object.defineProperty(navigator, "clipboard", { value: { writeText }, configurable: true });
  await render();
  await act(async () => { button("Eşleştirme kodu oluştur")!.click(); });
  await act(async () => { button("Kodu kopyala")!.click(); });
  expect(writeText).toHaveBeenCalledWith("ABCD2345");
  expect(button("Kopyalandı")).toBeDefined();
});

it("explains there is no phone-reachable address on this Mac's own server", async () => {
  vi.spyOn(devicesApi, "list").mockResolvedValue([]);
  vi.spyOn(devicesApi, "createEnrollment").mockResolvedValue({ code: "ABCD2345", expires_at: "x" });
  await render(false);
  await act(async () => { button("Eşleştirme kodu oluştur")!.click(); });
  expect(document.querySelector("[data-enrollment-server]")).toBeNull();
  expect(document.body.textContent).toContain("telefonun erişebileceği bir adresi yok");
});

it("lists and pairs the devices of the server that was picked, not this Mac's", async () => {
  const list = vi.spyOn(devicesApi, "list").mockResolvedValue([]);
  const create = vi.spyOn(devicesApi, "createEnrollment").mockResolvedValue({ code: "ABCD2345", expires_at: "x" });
  await render(false);
  expect(list).toHaveBeenLastCalledWith(undefined);
  expect(document.body.textContent).toContain("Bu bilgisayar");
  const select = document.querySelector<HTMLSelectElement>('select[aria-label="Cihazların sunucusu"]')!;
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, "value")!.set!.call(select, "s1");
    select.dispatchEvent(new Event("change", { bubbles: true }));
  });
  expect(list).toHaveBeenLastCalledWith("s1");
  await act(async () => { button("Eşleştirme kodu oluştur")!.click(); });
  expect(create).toHaveBeenCalledWith("s1");
});

it("says why a paired device cannot mint a code", async () => {
  vi.spyOn(devicesApi, "list").mockResolvedValue([]);
  vi.spyOn(devicesApi, "createEnrollment").mockRejectedValue(new ApiError(403, '{"message":"x"}'));
  await render();
  await act(async () => { button("Eşleştirme kodu oluştur")!.click(); });
  expect(document.querySelector('[role="alert"]')?.textContent).toContain("kullanıcı girişi gerekli");
});

it("formats last seen and countdown", () => {
  expect(lastSeenLabel(null)).toBe("Henüz görülmedi");
  expect(lastSeenLabel("2026-10-24T10:00:00Z", Date.parse("2026-10-24T13:00:00Z"))).toBe("3 sa önce");
  expect(lastSeenLabel("2026-10-20T10:00:00Z", Date.parse("2026-10-24T13:00:00Z"))).toBe("4 gün önce");
  expect(countdownLabel(0)).toBe("0:00");
  expect(countdownLabel(599_500)).toBe("10:00");
});

it("shows this Mac's own address once the phone has a way in", async () => {
  vi.spyOn(devicesApi, "list").mockResolvedValue([]);
  vi.spyOn(devicesApi, "createEnrollment").mockResolvedValue({ code: "ABCD2345", expires_at: "x" });
  vi.mocked(devicesApi.phoneAddress).mockResolvedValue("https://mac.tail1.ts.net");
  await render(false);
  await act(async () => { button("Eşleştirme kodu oluştur")!.click(); });
  expect(document.querySelector("[data-enrollment-server]")?.textContent).toBe("https://mac.tail1.ts.net");
});
