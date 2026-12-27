import { beforeEach, afterEach, describe, expect, it, vi } from "vitest";
import { mountBrowserSpike } from "../src/lib/browser-spike";
const m = vi.hoisted(() => ({ invoke: vi.fn(), controllers: new Map<number, any>() }));
vi.mock("@tauri-apps/api/core", () => ({ invoke: m.invoke }));
vi.mock("../src/lib/native-browser", () => ({ nativeBrowserForTab: (tab: number) => m.controllers.get(tab) }));
const url = new URL("/", `https:${"//"}example.test`).href;
let host: HTMLDivElement, slot: HTMLDivElement, close: HTMLButtonElement;
const controller = () => ({ ready: vi.fn(async () => {}), command: vi.fn(async () => {}), dispose: vi.fn(async () => {}), events: [], metrics: [2], hasError: () => false });
beforeEach(() => {
  vi.stubGlobal("__BROWSER_SPIKE_PROBE__", true); m.controllers.clear(); m.controllers.set(7, controller());
  m.invoke.mockReset().mockResolvedValue({ count: 1, url, hidden: false });
  host = document.createElement("div"); host.id = "browser-output-7";
  slot = document.createElement("div"); host.append(slot); close = document.createElement("button");
  close.setAttribute("aria-label", "Önizleme 7 kapat"); close.onclick = () => host.remove(); host.append(close); document.body.append(host);
});
afterEach(() => { document.body.replaceChildren(); vi.unstubAllGlobals(); });
describe("dev probe uses the product browser", () => {
  it("stays unavailable without the dev probe switch", async () => {
    vi.stubGlobal("__BROWSER_SPIKE_PROBE__", false);
    await expect(mountBrowserSpike(slot, url)).rejects.toThrow(); expect(m.invoke).not.toHaveBeenCalled();
  });
  it("observes the existing controller without creating or resetting a shadow browser", async () => {
    const browser = await mountBrowserSpike(slot, url);
    await browser.back(); await browser.forward(); await browser.reload();
    const menu = document.createElement("button"); menu.setAttribute("aria-label", "Önizleme menüsü");
    menu.onclick = () => { void m.controllers.get(7).command("menu"); }; host.append(menu);
    await browser.menu();
    expect(m.controllers.get(7).command.mock.calls.map(([action]: string[]) => action)).toEqual(["back", "forward", "reload", "menu"]);
    expect((await browser.status()).layoutRoundTripP95Ms).toBe(2);
    expect(m.controllers.get(7).ready).toHaveBeenCalledTimes(2);
    expect(m.invoke.mock.calls.map(([, args]) => args.request.action)).toEqual(["snapshot"]);
  });
  it("requires a fresh native menu close event for each product menu click", async () => {
    const product = m.controllers.get(7);
    product.events.push({ kind: "menu-closed" });
    const menu = document.createElement("button"); menu.setAttribute("aria-label", "Önizleme menüsü"); host.append(menu);
    const browser = await mountBrowserSpike(slot, url);
    await browser.menu(); expect(browser.menuClosed()).toBe(false);
    product.events.push({ kind: "menu-closed" }); expect(browser.menuClosed()).toBe(true);
    await browser.menu(); expect(browser.menuClosed()).toBe(false);
  });
  it("accepts native document finish and ready URL changes, including cached back, as completion", async () => {
    const browser = await mountBrowserSpike(slot, url), product = m.controllers.get(7);
    product.events.push({ kind: "load", loading: true });
    expect(browser.loaded()).toBe(false); expect(browser.loadVersion()).toBe(0);
    product.events.push({ kind: "load", loading: false, url });
    expect(browser.loaded(url)).toBe(true); expect(browser.loadVersion()).toBe(1);
    expect(browser.loaded(new URL("page#section", url).href)).toBe(false);
    product.events.push({ kind: "load", loading: true });
    expect(browser.loaded()).toBe(false);
    product.events.push({ kind: "url", loading: false, url: new URL("page#section", url).href });
    expect(browser.loaded(new URL("page#section", url).href)).toBe(true); expect(browser.loadVersion()).toBe(2);
    expect(browser.loaded(url)).toBe(false);
    // Subframe policy checks and titles cannot undo a completed main document.
    product.events.push({ kind: "navigation" }, { kind: "title", title: "Frame" });
    expect(browser.loaded(new URL("page#section", url).href)).toBe(true); expect(browser.loadVersion()).toBe(2);
    expect(browser.loaded(url)).toBe(false);
  });
  it("uses real tab close and disposes idempotently", async () => {
    const browser = await mountBrowserSpike(slot, url), product = m.controllers.get(7);
    await browser.dispose(); await browser.dispose(); expect(host.isConnected).toBe(false); expect(product.dispose).toHaveBeenCalledOnce();
  });
  it("opens extra probe tabs through the product tab event", async () => {
    const browser = await mountBrowserSpike(slot, url);
    const open = () => {
      const panel = document.createElement("div"); panel.id = "browser-output-8"; document.body.append(panel); m.controllers.set(8, controller());
      const tab = document.createElement("button"); tab.id = "browser-tab-8"; document.body.append(tab);
    };
    window.addEventListener("browser-spike-open-preview", open, { once: true });
    await browser.add(2); await browser.activate(2); await browser.back(); expect(m.controllers.get(8).command).toHaveBeenCalledWith("back");
  });
});
