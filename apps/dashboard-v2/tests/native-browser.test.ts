import { beforeEach, afterEach, describe, expect, it, vi } from "vitest";
import { createNativeBrowser, reconcileNativeBrowsers } from "../src/lib/native-browser";
import { acquireOverlay } from "../src/lib/native-overlay";
const m = vi.hoisted(() => ({ invoke: vi.fn(), listener: undefined as any }));
vi.mock("@tauri-apps/api/core", () => ({ invoke: m.invoke }));
vi.mock("@tauri-apps/api/event", () => ({ listen: vi.fn(async (_, cb) => { m.listener = cb; return () => {}; }) }));
const url = new URL("/", `https:${"//"}example.test`).href;
let frames: FrameRequestCallback[], element: HTMLDivElement;
let browser: ReturnType<typeof createNativeBrowser> | undefined;
const requests = () => m.invoke.mock.calls.map(([, args]) => args.request);
const flush = async () => { for (let i = 0; i < 80; i++) await Promise.resolve(); };
const tick = async () => { const f = frames; frames = []; f.forEach(cb => cb(0)); await flush(); };
beforeEach(() => {
  m.invoke.mockReset().mockResolvedValue({}); frames = [];
  vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => { frames.push(cb); return frames.length; });
  vi.stubGlobal("cancelAnimationFrame", () => {});
  vi.stubGlobal("ResizeObserver", class { observe() {} disconnect() {} });
  element = document.createElement("div"); document.body.append(element);
  element.getBoundingClientRect = () => ({ x: 20, y: 80, width: 200, height: 300 }) as DOMRect;
  element.checkVisibility = () => true;
});
afterEach(async () => { await browser?.dispose(); browser = undefined; element.remove(); vi.unstubAllGlobals(); });
describe("native product browser lifecycle", () => {
  it("removes stale native children on workspace mount even with zero restored tabs", async () => {
    await reconcileNativeBrowsers();
    expect(requests().map(r => r.action)).toEqual(["reset"]);
    await reconcileNativeBrowsers(); expect(requests()).toHaveLength(1);
  });
  it("creates only on first activation, hides on inactivity, and closes on disposal", async () => {
    browser = createNativeBrowser(1, element, vi.fn());
    await flush(); expect(requests().some(r => r.action === "create")).toBe(false);
    browser.update(url, true); await flush(); await tick();
    expect(requests().filter(r => r.action === "create")).toHaveLength(1);
    expect(requests().at(-1)).toMatchObject({ action: "layout", visible: true });
    browser.update(url, false); await flush();
    expect(requests().at(-1)).toMatchObject({ action: "layout", visible: false });
    browser.update(url, true); await flush(); await tick();
    expect(requests().filter(r => r.action === "create")).toHaveLength(1);
    await browser.dispose(); expect(requests().at(-1)).toMatchObject({ action: "close", tab: 1 });
  });
  it("hides before an overlay is released to React and waits for all nested overlays", async () => {
    browser = createNativeBrowser(2, element, vi.fn()); browser.update(url, true); await flush(); await tick();
    const first = acquireOverlay(); await first.ready;
    expect(requests().at(-1)).toMatchObject({ action: "layout", visible: false });
    const second = acquireOverlay(); await second.ready;
    first.release(); await tick();
    expect(requests().at(-1)).toMatchObject({ visible: false });
    second.release(); await flush(); await tick();
    expect(requests().at(-1)).toMatchObject({ visible: true });
  });
  it("ignores old generations and forwards real navigation, title and native menu actions", async () => {
    const changed = vi.fn(); browser = createNativeBrowser(3, element, changed);
    browser.update(url, true); await flush();
    const generation = requests().find(r => r.action === "create").generation;
    m.listener({ payload: { tab: 3, generation: generation - 1, kind: "url", url } });
    expect(changed).not.toHaveBeenCalled();
    const event = { tab: 3, generation, kind: "url", url };
    m.listener({ payload: event }); expect(changed).toHaveBeenCalledWith(event);
    await browser.command("back"); await browser.command("forward"); await browser.command("reload"); await browser.command("menu");
    expect(requests().slice(-4).map(r => r.action)).toEqual(["back", "forward", "reload", "menu"]);
  });
  it("continues layout after the menu command returns and routes its later completion", async () => {
    const changed = vi.fn(); browser = createNativeBrowser(12, element, changed);
    browser.update(url, true); await flush(); await tick();
    await browser.command("menu");
    element.getBoundingClientRect = () => ({ x: 30, y: 80, width: 220, height: 300 }) as DOMRect;
    await tick();
    expect(requests().at(-1)).toMatchObject({ action: "layout", rect: { width: 220 } });
    const generation = requests().find(r => r.action === "create").generation;
    m.listener({ payload: { tab: 12, generation, kind: "menu-closed" } });
    expect(changed).toHaveBeenLastCalledWith(expect.objectContaining({ kind: "menu-closed" }));
  });
  it("closes a late creation after unmount before a replacement can create", async () => {
    let finish!: (value: unknown) => void;
    m.invoke.mockImplementation((_, { request }) => request.action === "create" ? new Promise(resolve => { finish = resolve; }) : Promise.resolve({}));
    browser = createNativeBrowser(4, element, vi.fn()); browser.update(url, true); await flush();
    const disposed = browser.dispose(); finish({}); await disposed;
    expect(requests().slice(-2).map(r => r.action)).toEqual(["create", "close"]);
  });
  it("keeps only the latest address requested while creation is in flight", async () => {
    let finish!: (value: unknown) => void;
    m.invoke.mockImplementation((_, { request }) => request.action === "create" ? new Promise(resolve => { finish = resolve; }) : Promise.resolve({}));
    browser = createNativeBrowser(13, element, vi.fn()); browser.update(url, true); await flush();
    const first = browser.command("navigate", new URL("first", url).href);
    const latest = new URL("latest", url).href;
    const second = browser.command("navigate", latest);
    expect(requests().filter(r => r.action === "navigate")).toHaveLength(0);
    finish({}); await Promise.all([first, second]); await flush();
    expect(requests().filter(r => r.action === "navigate")).toEqual([{ action: "navigate", tab: 13, url: latest }]);
  });
  it("uses a queued address on first activation even before creation starts", async () => {
    browser = createNativeBrowser(14, element, vi.fn()); browser.update(url, false);
    const latest = new URL("latest", url).href;
    await browser.command("navigate", latest);
    browser.update(url, true); await flush();
    expect(requests().find(r => r.action === "create")).toMatchObject({ url: latest });
  });
  it("does not apply a queued navigation after disposal during creation", async () => {
    let finish!: (value: unknown) => void;
    m.invoke.mockImplementation((_, { request }) => request.action === "create" ? new Promise(resolve => { finish = resolve; }) : Promise.resolve({}));
    browser = createNativeBrowser(15, element, vi.fn()); browser.update(url, true); await flush();
    const navigation = browser.command("navigate", new URL("latest", url).href);
    const disposal = browser.dispose(); finish({}); await Promise.all([navigation, disposal]);
    expect(requests().filter(r => r.action === "navigate")).toHaveLength(0);
    expect(requests().at(-1)).toMatchObject({ action: "close" });
  });
  it("coalesces geometry while IPC is pending and sends the latest logical rectangle", async () => {
    browser = createNativeBrowser(6, element, vi.fn()); browser.update(url, true); await flush();
    let finish!: (value: unknown) => void;
    m.invoke.mockImplementationOnce(() => new Promise(resolve => { finish = resolve; }));
    await tick(); const before = requests().length;
    element.getBoundingClientRect = () => ({ x: 90, y: 100, width: 210, height: 320 }) as DOMRect;
    await tick(); await tick(); expect(requests()).toHaveLength(before);
    finish({}); await flush(); await tick();
    expect(requests().at(-1)).toMatchObject({ rect: { x: 90, y: 100, width: 210, height: 320 } });
    await tick(); expect(requests()).toHaveLength(before + 1);
    element.remove(); await tick(); expect(requests().at(-1)).toMatchObject({ visible: false });
  });
  it("shows an active tab again after a delayed show completes ahead of a queued hide", async () => {
    browser = createNativeBrowser(10, element, vi.fn()); browser.update(url, true); await flush();
    let finish!: (value: unknown) => void;
    m.invoke.mockImplementationOnce(() => new Promise(resolve => { finish = resolve; }));
    await tick();
    browser.update(url, false); browser.update(url, true); await flush();
    finish({}); await flush();
    expect(requests().at(-1)).toMatchObject({ action: "layout", visible: false });
    await tick();
    expect(requests().at(-1)).toMatchObject({ action: "layout", visible: true });
  });
  it("routes committed and SPA addresses only to the current tab generation", async () => {
    const changed = vi.fn(); browser = createNativeBrowser(11, element, changed);
    browser.update(url, true); await flush();
    const generation = requests().find(r => r.action === "create").generation;
    for (const path of ["next", "redirected", "first", "next", "spa"]) {
      const next = new URL(path, url).href;
      const payload = { tab: 11, generation, kind: "url", url: next };
      m.listener({ payload }); expect(changed).toHaveBeenLastCalledWith(payload);
    }
    const before = changed.mock.calls.length;
    m.listener({ payload: { tab: 11, generation: generation - 1, kind: "url", url } });
    expect(changed).toHaveBeenCalledTimes(before);
  });
  it("keeps an overlay hidden if creation was still in flight when it opened", async () => {
    let finish!: (value: unknown) => void;
    m.invoke.mockImplementation((_, { request }) => request.action === "create" ? new Promise(resolve => { finish = resolve; }) : Promise.resolve({}));
    browser = createNativeBrowser(7, element, vi.fn()); browser.update(url, true); await flush();
    const overlay = acquireOverlay(); let ready = false; void overlay.ready.then(() => { ready = true; });
    await flush(); expect(ready).toBe(false);
    finish({}); await overlay.ready; await tick();
    expect(requests().at(-1)).toMatchObject({ action: "layout", visible: false }); overlay.release();
  });
  it("finishes an old same-tab cleanup before a StrictMode replacement creates", async () => {
    let finish!: (value: unknown) => void, first = true;
    m.invoke.mockImplementation((_, { request }) => {
      if (request.action === "create" && first) { first = false; return new Promise(resolve => { finish = resolve; }); }
      return Promise.resolve({});
    });
    const old = createNativeBrowser(9, element, vi.fn()); old.update(url, true); await flush();
    const ending = old.dispose(); browser = createNativeBrowser(9, element, vi.fn()); browser.update(url, true); await flush();
    finish({}); await ending; await flush();
    expect(requests().filter(r => ["create", "close"].includes(r.action)).map(r => r.action)).toEqual(["create", "close", "create"]);
  });
  it("reports a generic creation failure without exposing native details", async () => {
    const changed = vi.fn();
    m.invoke.mockImplementation((_, { request }) => request.action === "create" ? Promise.reject(new Error("private")) : Promise.resolve({}));
    browser = createNativeBrowser(5, element, changed); browser.update(url, true); await flush();
    expect(changed).toHaveBeenCalledWith(expect.objectContaining({ kind: "create-error" }));
    expect(JSON.stringify(changed.mock.calls)).not.toContain("private");
  });
  it("stops requesting frames while inactive or hidden and wakes on a change", async () => {
    browser = createNativeBrowser(16, element, vi.fn());
    await flush(); await tick(); expect(frames).toHaveLength(0);
    browser.update(url, true); await flush(); await tick(); await tick();
    expect(frames.length).toBeGreaterThan(0);
    browser.update(url, false); await flush(); await tick(); await tick(); await tick();
    expect(frames).toHaveLength(0);
    const sent = requests().length; await tick(); expect(requests()).toHaveLength(sent);
    browser.update(url, true); await flush(); await tick();
    expect(requests().at(-1)).toMatchObject({ action: "layout", visible: true });
    const hidden = vi.spyOn(document, "hidden", "get").mockReturnValue(true);
    document.dispatchEvent(new Event("visibilitychange")); await tick(); await tick(); await tick();
    expect(requests().at(-1)).toMatchObject({ action: "layout", visible: false });
    expect(frames).toHaveLength(0);
    hidden.mockRestore();
    document.dispatchEvent(new Event("visibilitychange")); await tick();
    expect(requests().at(-1)).toMatchObject({ action: "layout", visible: true });
  });
});
