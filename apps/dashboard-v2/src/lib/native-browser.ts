import { t } from "@amadeus/chat-core/i18n";
import { invoke } from "@tauri-apps/api/core";
import { listen } from "@tauri-apps/api/event";
import { overlaysBlocked, subscribeOverlays } from "./native-overlay";
export type BrowserEvent = { tab: number; generation: number; kind: string; url?: string; title?: string; loading?: boolean; action?: string };
type Rect = { x: number; y: number; width: number; height: number };
let queue: Promise<unknown> = Promise.resolve(import.meta.hot?.data?.nativeBrowserCleanup);
let reconciled = false;
let generation = Date.now();
const controllers = new Map<number, ReturnType<typeof createNativeBrowser>>();
export const nativeBrowserForTab = (tab: number) => controllers.get(tab);
function send<T = unknown>(request: object): Promise<T> {
  const result = queue.then(() => invoke<T>("preview_browser", { request }));
  queue = result.catch(() => undefined);
  return result;
}
// Called by the workspace even when it has no browser tabs after a full reload.
export function reconcileNativeBrowsers() {
  if (!reconciled) { reconciled = true; return send({ action: "reset" }); }
  return Promise.resolve();
}
export function createNativeBrowser(tab: number, element: HTMLElement, changed: (event: BrowserEvent) => void) {
  const predecessor = controllers.get(tab)?.dispose();
  const currentGeneration = ++generation;
  let stopped = false, created = false, creating = false, failed = false, active = false;
  let url = "", frame = 0, pending = false, last = "", error = false;
  const metrics: number[] = [];
  const events: BrowserEvent[] = [];
  const observers = new Set<(event: BrowserEvent) => void>();
  let cleanup: (() => void) | undefined;
  let disposal: Promise<void> | undefined;
  let creation: Promise<void> | undefined;
  let pendingNavigation: string | undefined;
  const event = (payload: BrowserEvent) => {
    if (stopped || payload.tab !== tab || payload.generation !== currentGeneration) return;
    events.push(payload); if (events.length > 200) events.shift();
    changed(payload); observers.forEach(listener => listener(payload));
  };
  const failure = (kind = "error") => { error = true; event({ tab, generation: currentGeneration, kind }); };
  const listening = listen<BrowserEvent>("native-browser", ({ payload }) => event(payload)).then(unlisten => {
    if (stopped) unlisten(); else cleanup = unlisten;
  }).catch(() => { failed = true; failure("create-error"); });
  const rect = (): Rect => {
    const r = element.getBoundingClientRect();
    return { x: r.x, y: r.y, width: r.width, height: r.height };
  };
  const visible = (r: Rect) => active && !overlaysBlocked() && !document.hidden && element.isConnected
    && (element.checkVisibility?.({ checkOpacity: true, checkVisibilityCSS: true }) ?? element.getClientRects().length > 0)
    && r.width > 0 && r.height > 0 && r.x < innerWidth && r.y < innerHeight && r.x + r.width > 0 && r.y + r.height > 0;
  // The frame loop parks itself while there is nothing to track; dirty() wakes it.
  const schedule = () => { if (!stopped && !frame) frame = requestAnimationFrame(loop); };
  const dirty = () => { last = ""; schedule(); };
  async function hide() {
    dirty();
    await creation;
    if (!created || stopped) return;
    try { await send({ action: "layout", tab, rect: rect(), visible: false }); }
    catch {
      // If hiding fails, close the child before releasing an overlay to React.
      await send({ action: "close", tab }); created = false; failed = true; failure("create-error");
    } finally {
      // An earlier in-flight show may have repopulated the cache while this
      // hide waited in the IPC queue. The next active frame must show again.
      dirty();
    }
  }
  const unsubscribe = subscribeOverlays(blocked => blocked ? hide() : dirty());
  const observer = new ResizeObserver(dirty); observer.observe(element);
  window.addEventListener("resize", dirty); document.addEventListener("visibilitychange", dirty);
  function create() {
    if (!creating) creation = doCreate();
    return creation;
  }
  async function doCreate() {
    if (creating || created || failed || stopped || !active || (!url && !pendingNavigation)) return;
    const bounds = rect(); if (bounds.width <= 0 || bounds.height <= 0) return;
    creating = true;
    try {
      await predecessor;
      await listening;
      if (stopped || failed) return;
      await reconcileNativeBrowsers();
      if (stopped) return;
      // Consume the latest address before dispatch; requests during the IPC
      // remain pending and are coalesced until the child actually exists.
      const initialUrl = pendingNavigation ?? url;
      pendingNavigation = undefined;
      await send({ action: "create", tab, generation: currentGeneration, url: initialUrl, rect: bounds });
      created = true; dirty();
      if (!stopped && pendingNavigation !== undefined) {
        const nextUrl = pendingNavigation; pendingNavigation = undefined;
        await send({ action: "navigate", tab, url: nextUrl });
      }
    } catch { failed = true; failure("create-error"); }
    finally { creating = false; }
  }
  // Polls geometry every frame only while the tab is active and the window is
  // shown. Otherwise it settles the latest change (e.g. the hide) and parks
  // until dirty() reports a resize, visibility, overlay or activity change.
  function loop() {
    frame = 0;
    if (stopped) return;
    const tracking = active && !document.hidden;
    if (!created) { void create(); if (tracking) schedule(); return; }
    if (pending) return;
    const bounds = rect(), show = visible(bounds);
    const key = JSON.stringify({ bounds, show, dpr: devicePixelRatio });
    if (tracking) schedule();
    if (key === last) return;
    pending = true;
    const start = performance.now();
    // Re-read visibility after queued create/navigation. An overlay opened while
    // layout waited must never be followed by a stale show.
    queue = queue.then(async () => {
      if (stopped) return;
      await invoke("preview_browser", { request: { action: "layout", tab, rect: rect(), visible: visible(rect()) } });
      last = key; error = false; metrics.push(performance.now() - start);
      if (metrics.length > 1000) metrics.shift();
    }).catch(() => { last = key; failure(); }).finally(() => { pending = false; schedule(); });
  }
  const controller = {
    update(nextUrl: string, nextActive: boolean) {
      url = nextUrl; const wasActive = active; active = nextActive; dirty();
      if (wasActive && !active) void hide();
      if (active) void create();
    },
    async command(action: "navigate" | "back" | "forward" | "reload" | "focus" | "menu", nextUrl?: string, anchor?: Rect) {
      if (stopped) return;
      if (!created) {
        if (action === "navigate" && nextUrl) {
          pendingNavigation = nextUrl;
          await create();
        }
        return;
      }
      await send({ action, tab, ...(nextUrl ? { url: nextUrl } : {}), ...(anchor ? { anchor } : {}),
        ...(action === "menu" ? { labels: [t("Ayrı pencerede aç"), t("Tarayıcıda aç"), t("Yeniden yükle")] } : {}) });
    },
    ready: async () => { await listening; await queue; },
    observe(listener: (event: BrowserEvent) => void) { observers.add(listener); return () => { observers.delete(listener); }; },
    events, metrics,
    hasError: () => error,
    dispose(): Promise<void> {
      return disposal ??= (async () => {
        stopped = true; cancelAnimationFrame(frame); frame = 0; observer.disconnect(); unsubscribe();
        window.removeEventListener("resize", dirty); document.removeEventListener("visibilitychange", dirty);
        cleanup?.(); await listening; await creation;
        // Queued after a create that may still be in flight. A newer mount's
        // commands share this queue, so this close cannot destroy its child.
        await send({ action: "close", tab }); created = false;
        if (controllers.get(tab) === controller) controllers.delete(tab);
      })();
    },
  };
  controllers.set(tab, controller);
  schedule();
  return controller;
}
import.meta.hot?.dispose(data => {
  data.nativeBrowserCleanup = Promise.all([...controllers.values()].map(controller => controller.dispose()));
});
