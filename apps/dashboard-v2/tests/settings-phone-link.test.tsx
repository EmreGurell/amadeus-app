import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { SettingsPhoneLink } from "@/components/app/settings-phone-link";
import { ApiError } from "@/lib/api";
import { phoneLinkApi, type PhoneLinkStatus } from "@/lib/phone-link-api";

vi.mock("@tauri-apps/api/core", () => ({ invoke: vi.fn() }));
let root: Root;
const changed = vi.fn();
const servers = [{ id: "s1", name: "Atölye", url: "https://amadeus.example.test", signed_in: true }];
const off: PhoneLinkStatus = { enabled: false, state: null, server_url: null, phones: [] };
const on: PhoneLinkStatus = { enabled: true, state: "online", server_url: "https://amadeus.example.test", phones: [] };
const button = (text: string) => Array.from(document.querySelectorAll("button")).filter((item) => item.textContent === text).at(-1);
const qr = () => document.querySelector("[data-phone-link-qr]");
async function render(first: PhoneLinkStatus, list = servers) {
  const status = vi.spyOn(phoneLinkApi, "status").mockResolvedValue(first);
  await act(async () => { root.render(<SettingsPhoneLink onDevicesChanged={changed} servers={list} />); });
  return status;
}
beforeEach(() => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  vi.useFakeTimers();
  changed.mockClear();
  const container = document.createElement("div"); document.body.appendChild(container); root = createRoot(container);
});
afterEach(async () => { await act(async () => { root.unmount(); }); document.body.innerHTML = ""; vi.useRealTimers(); vi.restoreAllMocks(); });

it("is off until turned on, and asks for a server first", async () => {
  await render(off, []);
  expect(document.body.textContent).toContain("Önce bir sunucu ekleyip giriş yap");
  expect(button("Telefon bağlantısını aç")).toBeUndefined();
});

it("turns on through the signed-in server; a failure is said", async () => {
  await render(off);
  const turnOn = vi.spyOn(phoneLinkApi, "turnOn")
    .mockRejectedValueOnce(new ApiError(502, JSON.stringify({ message: "Sunucuya ulaşılamadı" }))).mockResolvedValueOnce(on);
  await act(async () => { button("Telefon bağlantısını aç")!.click(); });
  expect(document.querySelector('[role="alert"]')?.textContent).toBe("Sunucuya ulaşılamadı");
  await act(async () => { button("Telefon bağlantısını aç")!.click(); });
  expect(turnOn).toHaveBeenLastCalledWith(servers[0]);
  expect(document.querySelector('[role="status"]')?.textContent).toContain("Açık");
});

it("shows the code until it ends or a phone paired with it", async () => {
  const status = await render(on);
  vi.spyOn(phoneLinkApi, "createPairing").mockResolvedValue({ link: "amadeus://mac?v=1" });
  await act(async () => { button("Telefon ekle")!.click(); });
  expect(qr()).not.toBeNull();
  await act(async () => { await vi.advanceTimersByTimeAsync(10 * 60_000); });
  expect(qr()).toBeNull();
  expect(document.body.textContent).toContain("Kodun süresi doldu");
  await act(async () => { button("Yeni kod oluştur")!.click(); });
  expect(qr()).not.toBeNull();
  expect(changed).not.toHaveBeenCalled();
  status.mockResolvedValue({ ...on, phones: [{ device_id: "d1" }] });
  await act(async () => { await vi.advanceTimersByTimeAsync(5000); });
  expect(qr()).toBeNull();
  expect(changed).toHaveBeenCalledTimes(1);
});

it("turns off only after confirmation, and offers no code to a refused computer", async () => {
  await render({ ...on, state: "refused" });
  expect(button("Telefon ekle")).toBeUndefined();
  const turnOff = vi.spyOn(phoneLinkApi, "turnOff").mockResolvedValue(off);
  await act(async () => { button("Bağlantıyı durdur")!.click(); });
  expect(turnOff).not.toHaveBeenCalled();
  await act(async () => { button("Bağlantıyı durdur")!.click(); });
  expect(turnOff).toHaveBeenCalledTimes(1);
  expect(button("Telefon bağlantısını aç")).toBeDefined();
});
