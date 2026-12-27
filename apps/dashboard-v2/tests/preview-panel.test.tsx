import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { PreviewPanel } from "@/components/app/preview-panel";
const m = vi.hoisted(() => ({ invoke: vi.fn(), openUrl: vi.fn(), listener: undefined as any }));
vi.mock("@tauri-apps/api/core", () => ({ invoke: m.invoke }));
vi.mock("@tauri-apps/api/event", () => ({ listen: vi.fn(async (_, cb) => { m.listener = cb; return () => {}; }) }));
vi.mock("@tauri-apps/plugin-opener", () => ({ openUrl: m.openUrl }));
const origin = `https:${"//"}example.test`;
let root: Root, container: HTMLDivElement, navigated: ReturnType<typeof vi.fn>;
const requests = () => m.invoke.mock.calls.filter(([command]) => command === "preview_browser").map(([, args]) => args.request);
const address = () => container.querySelector<HTMLInputElement>('[aria-label="Önizleme adresi"]')!;
const button = (name: string) => container.querySelector<HTMLButtonElement>(`[aria-label="${name}"]`)!;
const render = async (url = "", active = true) => { await act(async () => root.render(<PreviewPanel id={1} initialUrl={url} active={active} onNavigate={navigated} />)); };
async function enter(url: string) {
  await act(async () => { Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(address(), url); address().dispatchEvent(new Event("input", { bubbles: true })); });
  await act(async () => address().dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true })));
}
async function event(payload: object) {
  const generation = requests().find(r => r.action === "create")?.generation;
  await act(async () => m.listener({ payload: { tab: 1, generation, ...payload } }));
}
beforeEach(() => {
  (globalThis as any).IS_REACT_ACT_ENVIRONMENT = true;
  m.invoke.mockReset().mockResolvedValue({}); m.openUrl.mockReset().mockResolvedValue(undefined); navigated = vi.fn();
  container = document.createElement("div"); document.body.append(container); root = createRoot(container);
  vi.stubGlobal("ResizeObserver", class { observe() {} disconnect() {} });
  vi.stubGlobal("requestAnimationFrame", () => 1); vi.stubGlobal("cancelAnimationFrame", () => {});
  vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockReturnValue({ x: 10, y: 80, width: 300, height: 200 } as DOMRect);
});
afterEach(async () => { await act(async () => root.unmount()); container.remove(); vi.restoreAllMocks(); vi.unstubAllGlobals(); vi.useRealTimers(); });
describe("native workspace browser toolbar", () => {
  it("focuses an empty address and creates on Enter without any frame/preflight", async () => {
    await render(); expect(document.activeElement).toBe(address());
    expect(requests().some(r => r.action === "create")).toBe(false);
    await enter("example.test");
    expect(requests().find(r => r.action === "create")).toMatchObject({ tab: 1, url: `${origin}/` });
    expect(container.querySelector("iframe")).toBeNull();
    expect(m.invoke.mock.calls.some(([name]) => name === "preview_frame_check")).toBe(false);
  });
  it("uses engine navigation/history/reload and follows committed URL and host", async () => {
    await render(`${origin}/first`); await enter("example.test/next");
    expect(requests().at(-1)).toMatchObject({ action: "navigate", url: `${origin}/next` });
    await event({ kind: "load", loading: false, url: `${origin}/redirected` });
    expect(address().value).toBe(`${origin}/redirected`); expect(navigated).toHaveBeenLastCalledWith(`${origin}/redirected`);
    await event({ kind: "url", url: `${origin}/spa` }); expect(address().value).toBe(`${origin}/spa`);
    for (const label of ["Geri", "İleri", "Yeniden yükle"]) await act(async () => button(label).click());
    expect(requests().slice(-3).map(r => r.action)).toEqual(["back", "forward", "reload"]);
  });
  it("opens the native menu and handles allowlisted actions with the latest URL", async () => {
    await render(`${origin}/`); await event({ kind: "url", url: `${origin}/new` });
    await act(async () => button("Önizleme menüsü").click()); expect(requests().at(-1)).toMatchObject({ action: "menu", tab: 1, anchor: { x: 10, y: 80, width: 300, height: 200 } });
    expect(container.querySelector('[role="menu"]')).toBeNull();
    await event({ kind: "menu", action: "separate" }); expect(m.invoke).toHaveBeenCalledWith("preview_open", { url: `${origin}/new`, title: "Önizleme" });
    await event({ kind: "menu", action: "external" }); expect(m.openUrl).toHaveBeenCalledWith(`${origin}/new`);
    await event({ kind: "menu", action: "reload" }); expect(requests().at(-1)).toMatchObject({ action: "reload" });
  });
  it("shows fallback actions only if native creation fails without leaking error details", async () => {
    m.invoke.mockImplementation((_, { request }) => request?.action === "create" ? Promise.reject(new Error("private")) : Promise.resolve({}));
    await render(`${origin}/`); expect(container.textContent).toContain("Gömülü tarayıcı açılamadı.");
    expect(container.textContent).not.toContain("private");
    await act(async () => button("Ayrı pencerede aç").click()); expect(m.invoke).toHaveBeenCalledWith("preview_open", { url: `${origin}/`, title: "Önizleme" });
    await act(async () => button("Tarayıcıda aç").click()); expect(m.openUrl).toHaveBeenCalledWith(`${origin}/`);
  });
  it("rejects unsafe input without navigation and does not use framing-denied fallback", async () => {
    await render(`${origin}/`); const before = requests().length;
    await enter("javascript:alert(1)"); expect(requests()).toHaveLength(before);
    expect(container.querySelector('[role="alert"]')?.textContent).toContain("http");
    await event({ kind: "navigation-denied" }); expect(container.textContent).not.toContain("Gömülü tarayıcı açılamadı.");
    expect(container.textContent).not.toContain("Bu site gömülü açılmaya izin vermiyor");
  });
  it("keeps the committed address for every denied scheme and follows later real documents", async () => {
    await render(`${origin}/page`);
    await event({ kind: "url", url: `${origin}/spa` });
    for (const scheme of ["file", "tauri", "amadeus-attachment"]) {
      await event({ kind: "navigation-denied", url: `${scheme}:${"//"}blocked` });
      expect(address().value).toBe(`${origin}/spa`);
      expect(container.querySelector('[role="alert"]')).toBeNull();
      expect(navigated).toHaveBeenLastCalledWith(`${origin}/spa`);
    }
    for (const path of ["next", "page", "next", "redirected", "spa#section"]) {
      await event({ kind: "url", url: `${origin}/${path}` });
      expect(address().value).toBe(`${origin}/${path}`);
    }
  });
  it("does not start a load timeout for history commands at either bound", async () => {
    vi.useFakeTimers(); await render(`${origin}/`);
    await event({ kind: "load", loading: false });
    for (const label of ["Geri", "İleri"]) await act(async () => button(label).click());
    expect(requests().slice(-2).map(r => r.action)).toEqual(["back", "forward"]);
    expect(container.querySelector('[aria-busy="true"]')).toBeNull();
    await act(async () => vi.advanceTimersByTimeAsync(21000));
    expect(container.querySelector('[role="alert"]')).toBeNull();
    await event({ kind: "load", loading: true });
    expect(container.querySelector('[aria-busy="true"]')).not.toBeNull();
    await event({ kind: "load", loading: false });
    expect(container.querySelector('[aria-busy="true"]')).toBeNull();
  });
  it("does not start loading or a timeout for subframe policy activity", async () => {
    vi.useFakeTimers(); await render(`${origin}/page`);
    await event({ kind: "load", loading: false });
    await event({ kind: "navigation" });
    expect(container.querySelector('[aria-busy="true"]')).toBeNull();
    await act(async () => vi.advanceTimersByTimeAsync(21000));
    expect(container.querySelector('[role="alert"]')).toBeNull();
  });
  it("finishes hash navigation and cached history by committed URL without a native finish", async () => {
    vi.useFakeTimers(); await render(`${origin}/page`);
    await event({ kind: "load", loading: false });
    await event({ kind: "navigation" });
    await event({ kind: "url", url: `${origin}/page#section`, loading: false });
    expect(container.querySelector('[aria-busy="true"]')).toBeNull();
    // Address-bar hash requests, including no-ops, must not start loading.
    await enter(`${origin}/page#section`);
    expect(container.querySelector('[aria-busy="true"]')).toBeNull();
    await enter(`${origin}/page#another`);
    expect(container.querySelector('[aria-busy="true"]')).toBeNull();
    await event({ kind: "url", url: `${origin}/page#another`, loading: false });
    expect(container.querySelector('[aria-busy="true"]')).toBeNull();
    await act(async () => button("Geri").click());
    await event({ kind: "load", loading: true });
    await event({ kind: "url", url: `${origin}/page`, loading: false });
    expect(address().value).toBe(`${origin}/page`);
    expect(container.querySelector('[aria-busy="true"]')).toBeNull();
    await act(async () => vi.advanceTimersByTimeAsync(21000));
    expect(container.querySelector('[role="alert"]')).toBeNull();
  });
  it("shows bounded load failure and clears it after a real finish", async () => {
    vi.useFakeTimers(); await render(`${origin}/`); await event({ kind: "load", loading: true });
    await act(async () => vi.advanceTimersByTimeAsync(21000));
    expect(container.textContent).toContain("Sayfa yüklemesi tamamlanamadı");
    await event({ kind: "load", loading: false, url: `${origin}/` }); expect(container.querySelector('[role="alert"]')).toBeNull();
  });
});
