import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { SettingsShortcuts } from "@/components/app/settings-shortcuts";
import { useShortcutHandlers } from "@/hooks/use-shortcuts";
import { getShortcutOverrides, updateShortcutOverrides } from "@/lib/shortcut-store";
import { SHORTCUT_STORAGE_KEY } from "@/lib/shortcuts";

let root: Root, container: HTMLDivElement;
const search = vi.fn();
function Screen() { useShortcutHandlers({ search }); return <SettingsShortcuts />; }
beforeEach(() => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  search.mockClear();
  container = document.createElement("div"); document.body.appendChild(container); root = createRoot(container);
});
afterEach(async () => {
  await act(async () => { root.unmount(); }); document.body.innerHTML = "";
  updateShortcutOverrides({}); window.localStorage.clear(); vi.restoreAllMocks();
});

const button = (label: string) => document.querySelector<HTMLButtonElement>(`button[aria-label="${label}"]`)!;
const text = (value: string) => Array.from(document.querySelectorAll("button")).filter((item) => item.textContent === value);
const press = (init: KeyboardEventInit) => act(async () => { window.dispatchEvent(new KeyboardEvent("keydown", { bubbles: true, cancelable: true, ...init })); });
const open = () => act(async () => { root.render(<Screen />); });

it("lists every shortcut with its binding", async () => {
  await open();
  expect(document.body.textContent).toContain("Ara");
  expect(button("Ara kısayolunu değiştir").textContent).toBe("⌘ K");
  expect(document.body.textContent).toContain("Şunlar da çalışır: ⌃ K");
});

it("records a new binding without firing the app shortcut, then persists it", async () => {
  await open();
  await act(async () => { button("Ara kısayolunu değiştir").click(); });
  await press({ key: "k", code: "KeyK", metaKey: true }); // the current binding: captured, not run as the search shortcut
  expect(search).not.toHaveBeenCalled();
  expect(getShortcutOverrides()).toEqual({});
  await act(async () => { button("Ara kısayolunu değiştir").click(); });
  await press({ key: "j", code: "KeyJ", metaKey: true });
  expect(getShortcutOverrides()).toEqual({ search: "Meta+j" });
  expect(window.localStorage.getItem(SHORTCUT_STORAGE_KEY)).toBe('{"search":"Meta+j"}');
  expect(button("Ara kısayolunu değiştir").textContent).toBe("⌘ J");
  await press({ key: "j", code: "KeyJ", metaKey: true });
  expect(search).toHaveBeenCalledTimes(1);
});

it("rejects a combination that would hijack typing and keeps waiting", async () => {
  await open();
  await act(async () => { button("Ara kısayolunu değiştir").click(); });
  await press({ key: "j", code: "KeyJ" });
  expect(document.querySelector('[role="status"]')?.textContent).toContain("Cmd, Ctrl veya Alt");
  expect(getShortcutOverrides()).toEqual({});
});

it("Escape cancels recording and leaves the binding alone", async () => {
  await open();
  await act(async () => { button("Ara kısayolunu değiştir").click(); });
  await press({ key: "Escape", code: "Escape" });
  expect(document.querySelector('[role="status"]')).toBeNull();
  expect(getShortcutOverrides()).toEqual({});
});

it("disables and resets a shortcut", async () => {
  await open();
  await act(async () => { text("Kapat")[0]!.click(); });
  expect(getShortcutOverrides()).toEqual({ search: null });
  expect(button("Ara kısayolunu değiştir").textContent).toBe("Kapalı");
  await act(async () => { text("Sıfırla")[0]!.click(); });
  expect(getShortcutOverrides()).toEqual({});
});

it("warns when two shortcuts share a binding", async () => {
  await open();
  await act(async () => { updateShortcutOverrides({ "new-chat": "Meta+k" }); });
  const alerts = Array.from(document.querySelectorAll('[role="alert"]')).map((item) => item.textContent);
  expect(alerts.some((item) => item?.includes("Yeni sohbet ile aynı tuş"))).toBe(true);
  expect(alerts.some((item) => item?.includes("Ara ile aynı tuş"))).toBe(true);
});

it("tells the user when the change could not be saved", async () => {
  vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => { throw new Error("full"); });
  await open();
  await act(async () => { text("Kapat")[0]!.click(); });
  expect(document.body.textContent).toContain("Değişiklik kaydedilemedi");
  expect(button("Ara kısayolunu değiştir").textContent).toBe("Kapalı");
});
