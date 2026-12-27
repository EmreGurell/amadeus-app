// Native Rust bootstrap imports this dev source only with browser-spike + probe env.
import { createElement } from "react";
import { createRoot } from "react-dom/client";
import { DropdownMenu, DropdownMenuTrigger, DropdownMenuContent, DropdownMenuItem } from "@/components/ui/dropdown-menu";
import { invoke, Channel } from "@tauri-apps/api/core";
import { mountBrowserSpike } from "./browser-spike";
import { runBrowserProbe, type ProbeResults } from "./browser-spike-probe";
async function boundedInvoke<T>(command: string, args: Record<string, unknown>): Promise<T> {
  let timer: ReturnType<typeof setTimeout> | undefined;
  try {
    return await Promise.race([
      invoke<T>(command, args),
      new Promise<never>((_, reject) => { timer = setTimeout(() => reject(new Error("Probe IPC timeout")), 15000); }),
    ]);
  } finally { clearTimeout(timer); }
}
const call = <T = unknown>(request: object) => boundedInvoke<T>("preview_browser_spike", { request });
const sleep = (ms: number) => new Promise<void>(resolve => setTimeout(resolve, ms));
async function wait(predicate: () => boolean | Promise<boolean>, timeout = 10000) {
  const end = performance.now() + timeout;
  do { if (await predicate()) return true; await sleep(100); } while (performance.now() < end);
  return false;
}
// Invisible anchor keeps the real dropdown/overlay path without adding probe
// controls to the product toolbar or moving keyboard focus on close.
export function ProbeOverlay({ open }: { open: boolean }) {
  return createElement(DropdownMenu, { open },
    createElement(DropdownMenuTrigger, { asChild: true }, createElement("button", {
      "aria-label": "Probe overlay anchor", tabIndex: -1,
      style: { position: "fixed", top: "50%", left: "50%", width: 1, height: 1, opacity: 0, pointerEvents: "none" },
    })),
    createElement(DropdownMenuContent, { "aria-label": "Probe overlay", onCloseAutoFocus: (e: Event) => e.preventDefault() },
      createElement(DropdownMenuItem, {}, "Overlay testi")));
}
let started = false;
export async function start() {
  if (!import.meta.env.DEV || !__BROWSER_SPIKE_PROBE__ || started) return;
  const config = await call<{ url: string }>({ action: "probeConfig" });
  started = true;
  // The timer starts when the chat composer actually exists, including after auth.
  if (!await wait(() => !!document.querySelector("main.relative.flex-row textarea"), 120000)) {
    await call({ action: "probeWrite", results: { completed: false, failureStep: 100 } }); return;
  }
  await sleep(3000);
  let spike: Awaited<ReturnType<typeof mountBrowserSpike>>;
  let slot: HTMLElement;
  const commands = async () => {
    const result: ProbeResults = {};
    let terminal: string | undefined;
    try {
      const cwd = await boundedInvoke<string>("desktop_home_dir", {});
      const onEvent = new Channel(); onEvent.onmessage = () => {};
      terminal = await boundedInvoke<string>("terminal_open", { cwd, cols: 80, rows: 24, onEvent });
      await boundedInvoke("terminal_resize", { id: terminal, cols: 90, rows: 25 });
      await boundedInvoke("terminal_write", { id: terminal, data: "" });
      result.terminalCommandsSucceed = true;
    } catch { result.terminalCommandsSucceed = false; }
    finally { if (terminal) try { await boundedInvoke("terminal_close", { id: terminal }); } catch { result.terminalCommandsSucceed = false; } }
    try { await boundedInvoke("voice_stop_speech", {}); result.voiceCommandSucceeds = true; } catch { result.voiceCommandSucceeds = false; }
    try { await boundedInvoke("preview_open", { url: config.url }); result.previewOpenSucceeds = true; } catch { result.previewOpenSucceeds = false; }
    finally { await call({ action: "probePreviewCleanup" }); }
    return result;
  };
  const overlayHost = document.createElement("div"); document.body.append(overlayHost);
  const overlayRoot = createRoot(overlayHost);
  const dropdown = async (open: boolean) => {
    overlayRoot.render(createElement(ProbeOverlay, { open }));
    return wait(() => !!document.querySelector('[role="menu"][aria-label="Probe overlay"]') === open);
  };
  await runBrowserProbe({
    url: config.url, sleep, wait,
    async mount() {
      document.querySelector<HTMLButtonElement>('[aria-label="Terminali göster"]')?.click();
      if (!await wait(() => !!document.querySelector('[aria-label="Yeni önizleme"]'))) throw new Error("Probe column unavailable");
      window.dispatchEvent(new CustomEvent("browser-spike-open-preview", { detail: config.url }));
      if (!await wait(() => !!document.querySelector('[id^="browser-output-"]:not([hidden]) > .relative'))) throw new Error("Probe slot unavailable");
      slot = document.querySelector<HTMLElement>('[id^="browser-output-"]:not([hidden]) > .relative')!;
      spike = await mountBrowserSpike(slot, config.url);
      return spike;
    },
    checkpoint: name => call<void>({ action: "probeCheckpoint", name }),
    commands, dropdown,
    downloads: () => call<number>({ action: "probeDownloads" }),
    async resize(checkpoint) {
      const old = await call<{ width: number; height: number }>({ action: "probeWindowSize" });
      const result: ProbeResults = {};
      const measure = async (prefix: string) => {
        // Wait for the layout coordinator and the native bounds to converge.
        const matches = await wait(async () => {
          const native = await spike.snapshot(), rect = slot.getBoundingClientRect();
          return Math.abs(native.x - rect.x) <= 2 && Math.abs(native.y - rect.y) <= 2
            && Math.abs(native.width - rect.width) <= 2 && Math.abs(native.height - rect.height) <= 2;
        });
        const native = await spike.snapshot(), rect = slot.getBoundingClientRect();
        Object.assign(result, {
          [`${prefix}BoundsMatch`]: matches,
          [`${prefix}ChildX`]: native.x, [`${prefix}ChildY`]: native.y,
          [`${prefix}ChildWidth`]: native.width, [`${prefix}ChildHeight`]: native.height,
          [`${prefix}SlotX`]: rect.x, [`${prefix}SlotY`]: rect.y,
          [`${prefix}SlotWidth`]: rect.width, [`${prefix}SlotHeight`]: rect.height,
        });
      };
      try {
        await call({ action: "probeResize", width: 1200, height: 800 });
        await sleep(750); await measure("resized");
        const size = await call<{ width: number; height: number }>({ action: "probeWindowSize" });
        result.windowResized = Math.abs(size.width - 1200) < 2 && Math.abs(size.height - 800) < 2;
        await checkpoint();
      } finally {
        await call({ action: "probeResize", width: old.width, height: old.height });
        await sleep(750); await measure("restored");
        const restored = await call<{ width: number; height: number }>({ action: "probeWindowSize" });
        result.windowRestored = Math.abs(restored.width - old.width) < 2 && Math.abs(restored.height - old.height) < 2;
      }
      return result;
    },
    write: results => call<void>({ action: "probeWrite", results }),
  });
  overlayRoot.unmount(); overlayHost.remove();
}
