// Feature-gated dev adapter observing the real product controllers and tabs.
import { invoke } from "@tauri-apps/api/core";
import { nativeBrowserForTab } from "./native-browser";
import { acquireOverlay } from "./native-overlay";
type Snapshot = { url: string; count: number; legacyMainAvailable: boolean; hidden: boolean; x: number; y: number; width: number; height: number };
async function call<T = unknown>(request: object): Promise<T> {
  let timer: ReturnType<typeof setTimeout> | undefined;
  try {
    return await Promise.race([invoke<T>("preview_browser_spike", { request }), new Promise<never>((_, reject) => { timer = setTimeout(() => reject(new Error("Probe IPC timeout")), 15000); })]);
  } finally { clearTimeout(timer); }
}
const pause = (ms: number) => new Promise<void>(resolve => setTimeout(resolve, ms));
async function until<T>(read: () => T | undefined): Promise<T> {
  for (let i = 0; i < 100; i++) { const result = read(); if (result !== undefined) return result; await pause(100); }
  throw new Error("Product tab unavailable");
}
export async function mountBrowserSpike(element: HTMLElement, url?: string) {
  if (!import.meta.env.DEV || !__BROWSER_SPIKE_PROBE__) throw new Error("Probe is disabled");
  const root = element.closest('[id^="browser-output-"]')!;
  const first = Number(root.id.slice("browser-output-".length));
  const tabs = new Map([[1, first]]);
  let active = 1;
  let lock: ReturnType<typeof acquireOverlay> | undefined;
  let disposed = false, menuCompletions = 0;
  const nativeTab = () => tabs.get(active) ?? first;
  const controller = () => nativeBrowserForTab(nativeTab());
  const events = () => controller()?.events ?? [];
  await until(() => controller()); await controller()!.ready();
  const api = {
    async add(tab: number, nextUrl = url) {
      if (tabs.has(tab)) return;
      const before = new Set([...document.querySelectorAll('[id^="browser-output-"]')].map(el => el.id));
      window.dispatchEvent(new CustomEvent("browser-spike-open-preview", { detail: nextUrl }));
      const panel = await until(() => [...document.querySelectorAll('[id^="browser-output-"]')].find(el => !before.has(el.id)));
      const actual = Number(panel.id.slice("browser-output-".length)); tabs.set(tab, actual);
      await until(() => nativeBrowserForTab(actual)); await nativeBrowserForTab(actual)!.ready();
    },
    async activate(tab: number) {
      const actual = tabs.get(tab); if (actual === undefined) throw new Error("Unknown probe tab");
      document.getElementById(`browser-tab-${actual}`)?.click(); active = tab;
      await pause(150); await controller()?.ready();
    },
    async close(tab: number) {
      const actual = tabs.get(tab); if (actual === undefined) return;
      const existing = nativeBrowserForTab(actual);
      document.querySelector<HTMLButtonElement>(`[aria-label="Önizleme ${actual} kapat"]`)?.click();
      await until(() => !document.getElementById(`browser-output-${actual}`) ? true : undefined);
      await existing?.dispose(); tabs.delete(tab);
    },
    async overlay(open: boolean) {
      if (open) { lock ??= acquireOverlay(); await lock.ready; }
      else { lock?.release(); lock = undefined; }
    },
    navigate(nextUrl: string) { return controller()!.command("navigate", nextUrl); },
    back() { return controller()!.command("back"); }, forward() { return controller()!.command("forward"); },
    reload() { return controller()!.command("reload"); }, focus() { return controller()!.command("focus"); },
    async menu() {
      menuCompletions = events().filter(e => e.kind === "menu-closed").length;
      const button = document.getElementById(`browser-output-${nativeTab()}`)?.querySelector<HTMLButtonElement>('[aria-label="Önizleme menüsü"]');
      if (!button || button.disabled) throw new Error("Product menu unavailable");
      button.click(); await controller()!.ready();
    },
    menuClosed() { return events().filter(e => e.kind === "menu-closed").length > menuCompletions; },
    fixture(step: "link" | "redirect" | "spa" | "popup" | "download" | "file" | "tauri" | "custom" | "storage-set") { return call({ action: "probeFixture", tab: nativeTab(), step }); },
    // A ready main-document URL update also completes hash/SPA/BFCache
    // transitions for which WebKit need not send a native Finished callback.
    loaded(expected?: string) {
      const last = events().filter(e => e.kind === "load" || (e.kind === "url" && e.loading === false)).at(-1);
      return last?.loading === false && (!expected || last.url === new URL(expected).href);
    },
    loadVersion() { return events().filter(e => (e.kind === "load" || e.kind === "url") && e.loading === false).length; },
    fixtureReport(): Record<string, boolean> | undefined {
      const title = events().filter(e => e.kind === "title").at(-1)?.title;
      if (!title?.startsWith("probe:")) return;
      try { const report = JSON.parse(title.slice(6)); if (report && typeof report === "object" && Object.values(report).every(v => typeof v === "boolean")) return report; } catch { /* local boolean report only */ }
    },
    snapshot: () => call<Snapshot>({ action: "snapshot", tab: nativeTab() }),
    async urlIs(expected: string) { return (await api.snapshot()).url === new URL(expected).href; },
    addressIs(expected: string) {
      const actual = nativeTab(), panel = document.getElementById(`browser-output-${actual}`);
      return panel?.querySelector<HTMLInputElement>('[aria-label="Önizleme adresi"]')?.value === new URL(expected).href
        && document.getElementById(`browser-tab-${actual}`)?.textContent === new URL(expected).host;
    },
    titleIs(expected: string) { return events().filter(e => e.kind === "title").at(-1)?.title === expected; },
    async status() {
      const snapshot = await api.snapshot(), metrics = [...(controller()?.metrics ?? [])].sort((a, b) => a - b);
      return { count: snapshot.count, legacyMainAvailable: snapshot.legacyMainAvailable, lastError: controller()?.hasError() ?? false,
        layoutRoundTripP95Ms: metrics[Math.max(0, Math.ceil(metrics.length * .95) - 1)] ?? null };
    },
    async dispose() {
      if (disposed) return; disposed = true; lock?.release(); lock = undefined;
      for (const tab of [...tabs.keys()]) await api.close(tab);
    },
  };
  return api;
}
