import { act } from "react";
import { readFileSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { WorkspaceColumns, WorkspaceRightPanel } from "@/components/app/workspace-columns";
import { TerminalPanel } from "@/components/app/terminal-panel";

const appCss = readFileSync(path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../src/index.css"), "utf8");

const mocks = vi.hoisted(() => ({ invoke: vi.fn(), terminals: [] as any[], observers: [] as any[] }));
vi.mock("@tauri-apps/api/core", () => ({
  invoke: mocks.invoke,
  Channel: class { onmessage = (_event: unknown) => {}; },
}));
vi.mock("@tauri-apps/api/event", () => ({ listen: vi.fn(async () => () => {}) }));
vi.mock("@xterm/xterm", () => ({ Terminal: class {
  cols = 80; rows = 24; options: any; input = (_data: string) => {};
  textarea = document.createElement("textarea");
  write = vi.fn(); dispose = vi.fn(); focus = vi.fn(() => this.textarea.focus()); paste = vi.fn();
  getSelection = () => "selected output";
  constructor(options: unknown) { this.options = options; mocks.terminals.push(this); }
  open = vi.fn((element: HTMLElement) => element.append(this.textarea));
  loadAddon = vi.fn((addon) => { addon.terminal = this; });
  attachCustomKeyEventHandler = vi.fn();
  onData(callback: (data: string) => void) { this.input = callback; return { dispose: vi.fn() }; }
} }));
vi.mock("@xterm/addon-fit", () => ({ FitAddon: class {
  terminal: any;
  fit() { this.terminal.cols = 100; this.terminal.rows = 30; }
} }));

let root: Root;
let container: HTMLDivElement;
let titleTarget: HTMLDivElement;
let onOpenChange: ReturnType<typeof vi.fn>;
async function render(open = true, cwd = "/workspace/project", viewerKey = "viewer-a", maxWidth = 900) {
  await act(async () => { root.render(<TerminalPanel cwd={cwd} open={open} onOpenChange={onOpenChange} viewerKey={viewerKey} maxWidth={maxWidth} titleTarget={titleTarget} />); });
}
async function click(label: string) {
  if (label === "Terminal seçimini kopyala" || label === "Terminale yapıştır") {
    await act(async () => container.querySelector('[aria-label="Terminal içeriği"]')?.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true })));
  }
  const button = document.querySelector(`[aria-label="${label}"]`);
  expect(button, label).not.toBeNull();
  await act(async () => { button!.dispatchEvent(new MouseEvent("click", { bubbles: true })); });
}
function openArgs(index = 0) { return mocks.invoke.mock.calls.filter(([command]) => command === "terminal_open")[index]?.[1]; }

beforeEach(() => {
  (globalThis as any).IS_REACT_ACT_ENVIRONMENT = true;
  localStorage.clear();
  vi.stubGlobal("innerWidth", 1600);
  vi.stubGlobal("requestAnimationFrame", () => 1); vi.stubGlobal("cancelAnimationFrame", () => {});
  vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockReturnValue({ x: 20, y: 80, width: 300, height: 240 } as DOMRect);
  mocks.terminals.length = 0; mocks.observers.length = 0; mocks.invoke.mockReset();
  let nextId = 0;
  mocks.invoke.mockImplementation(async (command) => {
    if (command === "terminal_open") return `pty-${++nextId}`;
  });
  vi.stubGlobal("ResizeObserver", class {
    constructor(public callback: () => void) { mocks.observers.push(this); }
    observe() {} disconnect() {}
  });
  vi.spyOn(HTMLElement.prototype, "clientWidth", "get").mockReturnValue(800);
  vi.spyOn(HTMLElement.prototype, "clientHeight", "get").mockReturnValue(240);
  onOpenChange = vi.fn(); container = document.createElement("div"); document.body.append(container);
  const titleRow = document.createElement("div");
  titleRow.setAttribute("data-tauri-drag-region", "");
  titleTarget = document.createElement("div"); titleRow.append(titleTarget); container.append(titleRow);
  const content = document.createElement("div"); container.append(content);
  root = createRoot(content);
});
afterEach(async () => {
  await act(async () => root.unmount()); container.remove(); vi.restoreAllMocks(); vi.unstubAllGlobals();
  vi.useRealTimers();
});

describe("user-only terminal panel", () => {
  it("mixes preview and terminal tabs without losing sessions, remembers URLs and closes independently", async () => {
    await render(); await click("Yeni terminal"); await click("Yeni önizleme");
    const input = () => container.querySelector<HTMLInputElement>('[aria-label="Önizleme adresi"]')!;
    await vi.waitFor(() => expect(document.activeElement).toBe(input()), { timeout: 500 });
    expect(titleTarget.querySelectorAll('[role="tab"]')).toHaveLength(2);
    expect(titleTarget.querySelector('[role="tab"][aria-selected="true"]')?.textContent).toContain("Önizleme");
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input(), "localhost:5173");
      input().dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => input().dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true })));
    expect(titleTarget.querySelector('[role="tab"][aria-selected="true"]')?.textContent).toContain("localhost:5173");
    const slot = container.querySelector('[id^="browser-output-"] > .relative');
    await render(false); await render();
    expect(container.querySelector('[id^="browser-output-"] > .relative')).toBe(slot);
    await click("Yeni önizleme");
    expect(container.querySelectorAll('[aria-label="Önizleme adresi"]')).toHaveLength(2);
    await click("Önizleme 3 kapat"); await click("Önizleme 2 kapat");
    expect(titleTarget.querySelectorAll('[role="tab"]')).toHaveLength(1);
    expect(mocks.terminals[0].dispose).not.toHaveBeenCalled();
    expect(mocks.invoke.mock.calls.filter(([command]) => command === "terminal_close")).toHaveLength(0);
    expect(document.activeElement).toBe(mocks.terminals[0].textarea);
    await click("Yeni önizleme"); await click("Yeni terminal");
    expect(titleTarget.querySelectorAll('[role="tab"]')).toHaveLength(3);
    expect(container.querySelector('[id^="browser-output-"] > .relative')).not.toBeNull();
  }, 3000);

  it("renders tabs only in the title row with active fills and no drag attributes on controls", async () => {
    await render(); await click("Yeni terminal"); await click("Yeni terminal");
    const tabs = [...titleTarget.querySelectorAll('[role="tab"]')];
    expect(tabs).toHaveLength(2);
    expect(tabs[0].parentElement!.classList.contains("bg-accent")).toBe(false);
    expect(tabs[0].classList.contains("text-muted-foreground")).toBe(true);
    expect(tabs[1].parentElement!.classList.contains("bg-accent")).toBe(true);
    expect(tabs[1].classList.contains("text-foreground")).toBe(true);
    expect(titleTarget.parentElement!.hasAttribute("data-tauri-drag-region")).toBe(true);
    expect(titleTarget.querySelector('[data-tauri-drag-region]')).toBeNull();
    for (const button of titleTarget.querySelectorAll("button")) expect((button.style as CSSStyleDeclaration & { WebkitAppRegion: string }).WebkitAppRegion).toBe("no-drag");
    const panel = container.querySelector('[aria-label="Terminal paneli"]')!;
    expect(panel.querySelector('[role="tablist"], header, button')).toBeNull();
    expect(panel.classList.contains("bg-[var(--workspace-background)]")).toBe(true);
    expect(mocks.terminals[0].options.fontSize).toBe(12.5);
    expect(mocks.terminals[0].options.theme.background).toBe("#16171a");
    const content = panel.querySelector<HTMLElement>('[aria-label="Terminal içeriği"]')!;
    const output = content.querySelector<HTMLElement>('[role="tabpanel"]')!;
    expect(output.classList.contains("inset-0")).toBe(true);
    expect(appCss).toMatch(/\.workspace-terminal \.xterm\s*\{[^}]*padding: 18px 20px 8px;/);
    await click("Terminal 2 kapat");
    expect(titleTarget.querySelectorAll('[role="tab"]')).toHaveLength(1);
    expect(mocks.invoke).toHaveBeenCalledWith("terminal_close", { id: "pty-2" });
  }, 3000);

  it("opens terminal directly from plus and preview from the adjacent globe without a menu", async () => {
    await render();
    const plus = titleTarget.querySelector<HTMLButtonElement>('[aria-label="Yeni terminal"]')!;
    const globe = titleTarget.querySelector<HTMLButtonElement>('[aria-label="Yeni önizleme"]')!;
    expect(plus).not.toBeNull();
    expect(plus.nextElementSibling).toBe(globe);
    expect(plus.querySelector(".icon-plus")).not.toBeNull();
    expect(globe.querySelector(".icon-globe")).not.toBeNull();
    expect(globe.title).toBe("Yeni önizleme");
    expect(plus.hasAttribute("aria-haspopup")).toBe(false);
    await click("Yeni terminal");
    expect(openArgs()).toMatchObject({ cwd: "/workspace/project" });
    expect(document.querySelector('[role="menu"]')).toBeNull();
    await click("Yeni önizleme");
    expect(titleTarget.querySelectorAll('[role="tab"]')).toHaveLength(2);
    expect(document.activeElement?.getAttribute("aria-label")).toBe("Önizleme adresi");
    expect(document.querySelector('[role="menu"]')).toBeNull();
    await render(false);
    expect(titleTarget.querySelector('[role="tablist"]')).toBeNull();
    expect(mocks.terminals[0].dispose).not.toHaveBeenCalled();
  }, 3000);

  it("uses one opaque column colour for xterm and its padding", async () => {
    const saved = document.documentElement.style.cssText;
    try {
      document.documentElement.style.setProperty("--background", "rgb(8 8 8 / var(--shell-alpha))");
      document.documentElement.style.setProperty("--shell-alpha", "0.8");
      const colour = appCss.match(/--workspace-background:\s*([^;]+);/)?.[1].trim();
      expect(colour).toBe("#060606");
      document.documentElement.style.setProperty("--workspace-background", colour!);
      await render(); await click("Yeni terminal");
      expect(mocks.terminals[0].options.theme.background).toBe(colour);
      expect(mocks.terminals[0].options.theme.background).not.toMatch(/var\(|#000|rgba/);
      await act(async () => document.documentElement.style.setProperty("--workspace-background", "#202124"));
      expect(mocks.terminals[0].options.theme.background).toBe("#202124");
      const panel = container.querySelector<HTMLElement>('[aria-label="Terminal paneli"]')!;
      expect(panel.classList.contains("bg-[var(--workspace-background)]")).toBe(true);
      expect(panel.querySelector('[class*="bg-black"], [style*="background: black"], [style*="background-color: rgb(0, 0, 0)"]')).toBeNull();
    } finally {
      await act(async () => { document.documentElement.style.cssText = saved; });
    }
  }, 3000);

  it("allows previews without a project directory and shares the eight-tab limit", async () => {
    await render(true, "");
    expect(titleTarget.querySelector<HTMLButtonElement>('[aria-label="Yeni terminal"]')!.disabled).toBe(true);
    for (let i = 0; i < 8; i++) await click("Yeni önizleme");
    expect(titleTarget.querySelector<HTMLButtonElement>('[aria-label="Yeni önizleme"]')!.disabled).toBe(true);
    await click("Yeni önizleme");
    expect(titleTarget.querySelectorAll('[role="tab"]')).toHaveLength(8);
    expect(mocks.invoke.mock.calls.filter(([name]) => name.startsWith("terminal_"))).toEqual([]);
  }, 3000);

  it("aligns title tabs and the divider with the real column through resizing and info-panel changes", async () => {
    vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockReturnValue({ width: 1800 } as DOMRect);
    const renderWorkspace = async (info = true, open = true) => {
      await act(async () => root.render(<WorkspaceColumns cwd="/workspace/project" open={open} onOpenChange={onOpenChange}
        titleBar={<span>Chat title</span>} titleBarControls={<button>Toggle</button>}>
        <main>Chat{info && <WorkspaceRightPanel expanded={false}><aside>Info</aside></WorkspaceRightPanel>}</main>
      </WorkspaceColumns>));
    };
    await renderWorkspace(); await click("Yeni terminal");
    const panel = container.querySelector<HTMLElement>('[aria-label="Terminal paneli"]')!;
    const tab = container.querySelector('[role="tab"]')!;
    const titleRow = tab.closest('[data-tauri-drag-region]')!.parentElement!;
    const outlet = tab.closest('[data-tauri-drag-region]') as HTMLElement;
    expect(titleRow.style.height).toBe("44px");
    expect(titleRow.nextElementSibling!.contains(panel)).toBe(true);
    expect(outlet.style.width).toBe(panel.style.width);
    expect(outlet.classList.contains("pl-[10px]")).toBe(true);
    expect(outlet.classList.contains("border-b")).toBe(true);
    expect(outlet.classList.contains("bg-[var(--workspace-background)]")).toBe(true);
    expect((outlet.nextElementSibling as HTMLElement).style.width).toBe(""); // Info is an overlay; titlebar keeps its original center.
    const separator = panel.querySelector<HTMLElement>('[role="separator"]')!;
    expect(separator.style.top).toBe("-44px");
    await act(async () => separator.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowLeft", bubbles: true })));
    expect(outlet.style.width).toBe("500px");
    expect(panel.style.width).toBe("500px");
    await renderWorkspace(false);
    expect((outlet.nextElementSibling as HTMLElement).style.width).toBe("");
    expect(outlet.classList.contains("pr-[calc(96px+var(--window-controls-inset,0px))]")).toBe(true);
    expect(mocks.terminals[0].dispose).not.toHaveBeenCalled();
    await renderWorkspace(false, false);
    expect(outlet.hidden).toBe(true);
    expect(mocks.terminals[0].dispose).not.toHaveBeenCalled();
  }, 3000);

  it("refits after width changes without taking focus from the chat input", async () => {
    await render(); await click("Yeni terminal");
    const terminal = mocks.terminals[0];
    const chat = document.createElement("textarea");
    container.append(chat);
    chat.focus();
    terminal.focus.mockClear();
    terminal.cols = 80;
    await render(true, "/workspace/project", "viewer-a", 350);
    expect(mocks.invoke).toHaveBeenCalledWith("terminal_resize", { id: "pty-1", cols: 100, rows: 30 });
    expect(document.activeElement).toBe(chat);
    expect(terminal.focus).not.toHaveBeenCalled();
    await act(async () => {
      mocks.observers.forEach((observer) => observer.callback([]));
      window.dispatchEvent(new Event("resize"));
    });
    expect(document.activeElement).toBe(chat);
    expect(terminal.focus).not.toHaveBeenCalled();
  }, 3000);

  it("focuses on opening the panel and on creating or switching tabs", async () => {
    await render(); await click("Yeni terminal");
    expect(document.activeElement).toBe(mocks.terminals[0].textarea);
    await render(false);
    const chat = document.createElement("textarea");
    container.append(chat);
    chat.focus();
    await render(true);
    expect(document.activeElement).toBe(mocks.terminals[0].textarea);
    await click("Yeni terminal");
    expect(document.activeElement).toBe(mocks.terminals[1].textarea);
    await act(async () => container.querySelector('[role="tab"]')!.dispatchEvent(new MouseEvent("click", { bubbles: true })));
    expect(document.activeElement).toBe(mocks.terminals[0].textarea);
  }, 3000);

  it("retries a busy paste chunk before later chunks and input, including the paste end sequence", async () => {
    vi.useFakeTimers();
    await render(); await click("Yeni terminal");
    const data = "\x1b[200~" + "a".repeat(20000) + "\x1b[201~";
    const accepted: string[] = [];
    let rejected = false;
    let inFlight = 0;
    let maxInFlight = 0;
    mocks.invoke.mockImplementation(async (command, args) => {
      if (command !== "terminal_write" || !args.data) return;
      maxInFlight = Math.max(maxInFlight, ++inFlight);
      await Promise.resolve();
      inFlight--;
      if (accepted.length === 1 && !rejected) {
        rejected = true;
        throw "terminal_input_busy";
      }
      accepted.push(args.data);
    });
    await act(async () => {
      mocks.terminals[0].input(data);
      mocks.terminals[0].input("next\r");
    });
    expect(accepted).toHaveLength(1);
    await act(async () => vi.advanceTimersByTimeAsync(100));
    const attempts = mocks.invoke.mock.calls.filter(([cmd, args]) => cmd === "terminal_write" && args.data);
    expect(attempts[1][1].data === attempts[2][1].data).toBe(true);
    expect(accepted.join("") === data + "next\r").toBe(true);
    expect(accepted.at(-2)?.endsWith("\x1b[201~")).toBe(true);
    expect(maxInFlight).toBe(1);
    expect(container.querySelector('[role="alert"]')).toBeNull();
  }, 3000);

  it("bounds retries for an unresponsive PTY and reports an incomplete paste", async () => {
    vi.useFakeTimers();
    await render(); await click("Yeni terminal");
    mocks.invoke.mockRejectedValue("terminal_input_busy");
    await act(async () => mocks.terminals[0].input("\x1b[200~paste\x1b[201~"));
    await act(async () => vi.advanceTimersByTimeAsync(6000));
    expect(container.textContent).toContain("Yapıştırma tamamlanamadı");
    const attempts = mocks.invoke.mock.calls.length;
    expect(attempts).toBeGreaterThan(1);
    await act(async () => vi.advanceTimersByTimeAsync(10000));
    expect(mocks.invoke.mock.calls).toHaveLength(attempts);
    expect(container.textContent).not.toContain("terminal_input_busy");
  }, 3000);

  it("does not retry a closed PTY or continue retries after tab close", async () => {
    vi.useFakeTimers();
    await render(); await click("Yeni terminal");
    mocks.invoke.mockRejectedValueOnce("Terminal kapalı");
    await act(async () => mocks.terminals[0].input("paste"));
    expect(container.textContent).toContain("Yapıştırma tamamlanamadı");
    const writes = () => mocks.invoke.mock.calls.filter(([cmd]) => cmd === "terminal_write");
    expect(writes()).toHaveLength(1);
    mocks.invoke.mockImplementation(async (command) => {
      if (command === "terminal_write") throw "terminal_input_busy";
    });
    await act(async () => mocks.terminals[0].input("pending"));
    await click("Terminal 1 kapat");
    await act(async () => vi.advanceTimersByTimeAsync(6000));
    expect(writes()).toHaveLength(2);
  }, 3000);

  it("opens in the current folder and forwards user input", async () => {
    await render(); await click("Yeni terminal");
    expect(openArgs()).toMatchObject({ cwd: "/workspace/project", cols: 100, rows: 30 });
    await act(async () => { mocks.terminals[0].input("echo ok\r"); });
    expect(mocks.invoke).toHaveBeenCalledWith("terminal_write", { id: "pty-1", data: "echo ok\r" });
  }, 3000);

  it("renders raw bytes and ACKs only after xterm consumes the output", async () => {
    await render(); await click("Yeni terminal");
    await act(async () => { openArgs().onEvent.onmessage({ kind: "data", id: "pty-1", seq: 1, bytes: [0xe2, 0x82] }); });
    const [bytes, consumed] = mocks.terminals[0].write.mock.calls[0];
    expect(bytes).toEqual(new Uint8Array([0xe2, 0x82]));
    expect(mocks.invoke.mock.calls.filter(([cmd, args]) => cmd === "terminal_write" && args.ack)).toHaveLength(0);
    await act(async () => consumed());
    expect(mocks.invoke).toHaveBeenCalledWith("terminal_write", { id: "pty-1", data: "", ack: 1 });
  }, 3000);

  it("fits on resize, keeps sessions while hidden, and closes only the selected tab", async () => {
    await render(); await click("Yeni terminal");
    mocks.terminals[0].cols = 80;
    await act(async () => { mocks.observers.forEach((observer) => observer.callback([])); window.dispatchEvent(new Event("resize")); });
    expect(mocks.invoke).toHaveBeenCalledWith("terminal_resize", { id: "pty-1", cols: 100, rows: 30 });
    await render(false);
    expect(mocks.invoke.mock.calls.filter(([cmd]) => cmd === "terminal_close")).toHaveLength(0);
    expect(mocks.terminals[0].dispose).not.toHaveBeenCalled();
    mocks.terminals[0].cols = 80;
    const resizesBeforeShow = mocks.invoke.mock.calls.filter(([cmd]) => cmd === "terminal_resize").length;
    await render(true, "/workspace/second");
    expect(mocks.invoke.mock.calls.filter(([cmd]) => cmd === "terminal_resize")).toHaveLength(resizesBeforeShow + 1);
    await click("Yeni terminal");
    expect(openArgs(1).cwd).toBe("/workspace/second");
    await click("Terminal 1 kapat");
    expect(mocks.invoke).toHaveBeenCalledWith("terminal_close", { id: "pty-1" });
    expect(mocks.terminals[0].dispose).toHaveBeenCalledOnce();
    expect(mocks.terminals[1].dispose).not.toHaveBeenCalled();
  }, 3000);

  it("keeps consuming hidden output, switches tabs without reopening, and resumes fitting", async () => {
    await render(); await click("Yeni terminal"); await click("Yeni terminal");
    await render(false);
    await act(async () => openArgs().onEvent.onmessage({ kind: "data", id: "pty-1", seq: 2, bytes: [0xac] }));
    await act(async () => mocks.terminals[0].write.mock.calls[0][1]());
    expect(mocks.invoke).toHaveBeenCalledWith("terminal_write", { id: "pty-1", data: "", ack: 2 });
    await render(true);
    const first = container.querySelectorAll('[role="tab"]')[0];
    await act(async () => first.dispatchEvent(new MouseEvent("click", { bubbles: true })));
    expect(first.getAttribute("aria-selected")).toBe("true");
    expect(mocks.terminals[0].focus).toHaveBeenCalled();
    expect(mocks.invoke.mock.calls.filter(([cmd]) => cmd === "terminal_open")).toHaveLength(2);
  }, 3000);

  it("retains exited output and rejects further input", async () => {
    await render(); await click("Yeni terminal");
    await act(async () => openArgs().onEvent.onmessage({ kind: "exit", id: "pty-1", code: 7, signal: null }));
    expect(container.textContent).toContain("Çıktı (7)");
    expect(mocks.terminals[0].dispose).not.toHaveBeenCalled();
    await act(async () => mocks.terminals[0].input("ignored"));
    expect(mocks.invoke.mock.calls.filter(([cmd]) => cmd === "terminal_write")).toHaveLength(0);
    await click("Terminal 1 kapat");
    expect(mocks.invoke).toHaveBeenCalledWith("terminal_close", { id: "pty-1" });
  }, 3000);

  it("copies selection, pastes through xterm, and preserves Ctrl+C for SIGINT", async () => {
    const clipboard = { writeText: vi.fn().mockResolvedValue(undefined), readText: vi.fn().mockResolvedValue("echo pasted\n") };
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: clipboard });
    await render(); await click("Yeni terminal");
    await click("Terminal seçimini kopyala"); await click("Terminale yapıştır");
    expect(clipboard.writeText).toHaveBeenCalledWith("selected output");
    expect(mocks.terminals[0].paste).toHaveBeenCalledWith("echo pasted\n");
    const handler = mocks.terminals[0].attachCustomKeyEventHandler.mock.calls[0][0];
    expect(handler(new KeyboardEvent("keydown", { key: "c", ctrlKey: true }))).toBe(true);
  }, 3000);

  it("cleans up a PTY whose open resolves after unmount", async () => {
    let resolve!: (id: string) => void;
    mocks.invoke.mockImplementation((command) => command === "terminal_open" ? new Promise((done) => { resolve = done; }) : Promise.resolve());
    await render(); await click("Yeni terminal");
    await act(async () => root.render(null));
    await act(async () => resolve("late-pty"));
    expect(mocks.invoke).toHaveBeenCalledWith("terminal_close", { id: "late-pty" });
    expect(mocks.terminals[0].dispose).toHaveBeenCalledOnce();
  }, 3000);

  it("keeps a failed close retryable without exposing the raw backend error", async () => {
    await render(); await click("Yeni terminal");
    mocks.invoke.mockRejectedValueOnce(new Error("private-backend-detail"));
    await click("Terminal 1 kapat");
    expect(container.textContent).toContain("Terminal kapatılamadı");
    expect(container.textContent).not.toContain("private-backend-detail");
    expect(mocks.terminals[0].dispose).not.toHaveBeenCalled();
    await click("Terminal 1 kapat");
    expect(mocks.terminals[0].dispose).toHaveBeenCalledOnce();
  }, 3000);

  it("recovers the previous tab after a failed open and enforces eight tabs", async () => {
    await render(); await click("Yeni terminal");
    mocks.invoke.mockRejectedValueOnce(new Error("private-backend-detail"));
    await click("Yeni terminal");
    expect(container.querySelector('[role="tab"][aria-selected="true"]')?.id).toBe("terminal-tab-1");
    expect(container.textContent).not.toContain("private-backend-detail");
    for (let index = 0; index < 7; index++) await click("Yeni terminal");
    expect(container.querySelectorAll('[role="tab"]')).toHaveLength(8);
    expect(titleTarget.querySelector<HTMLButtonElement>('[aria-label="Yeni terminal"]')!.disabled).toBe(true);
    expect(titleTarget.querySelector<HTMLButtonElement>('[aria-label="Yeni önizleme"]')!.disabled).toBe(true);
  }, 3000);

  it("resizes a PTY that changes dimensions while open is pending", async () => {
    let resolve!: (id: string) => void;
    mocks.invoke.mockImplementation((command) => command === "terminal_open" ? new Promise((done) => { resolve = done; }) : Promise.resolve());
    await render(); await click("Yeni terminal");
    const initial = openArgs();
    expect(initial.cols).toBe(100);
    mocks.terminals[0].cols = 70;
    // Simulate a fit during the IPC round trip with the new panel geometry.
    mocks.terminals[0].loadAddon.mock.calls[0][0].fit = () => { mocks.terminals[0].cols = 70; };
    await act(async () => mocks.observers.forEach((observer) => observer.callback([])));
    await act(async () => resolve("slow-pty"));
    expect(mocks.invoke).toHaveBeenCalledWith("terminal_resize", { id: "slow-pty", cols: 70, rows: 30 });
  }, 3000);

  it("forwards a large Unicode paste without splitting code points or exceeding IPC input limits", async () => {
    await render(); await click("Yeni terminal");
    const data = "a".repeat(8191) + String.fromCodePoint(0x1f680) + "中".repeat(30000);
    await act(async () => mocks.terminals[0].input(data));
    const chunks = mocks.invoke.mock.calls.filter(([cmd]) => cmd === "terminal_write").map(([, args]) => args.data as string);
    expect(chunks.length).toBeGreaterThan(1);
    expect(chunks.join("") === data).toBe(true);
    expect(chunks.every((chunk) => new TextEncoder().encode(chunk).length <= 65536)).toBe(true);
    expect(chunks.every((chunk) => !/[\uD800-\uDBFF]$/.test(chunk) && !/^[\uDC00-\uDFFF]/.test(chunk))).toBe(true);
  }, 3000);

  it("updates font and theme for existing terminals and resizes by dragging the separator", async () => {
    const style = document.documentElement.style.cssText;
    try {
      document.documentElement.style.setProperty("--chat-font-family", "Test Mono, monospace");
      document.documentElement.style.setProperty("--foreground", "#eeeeee");
      await render(); await click("Yeni terminal");
      expect(mocks.terminals[0].options.fontFamily).toBe("Test Mono, monospace");
      expect(mocks.terminals[0].options.theme.foreground).toBe("#eeeeee");
      await act(async () => document.documentElement.style.setProperty("--chat-font-family", "Other Mono, monospace"));
      expect(mocks.terminals[0].options.fontFamily).toBe("Other Mono, monospace");
      const separator = container.querySelector('[role="separator"]') as HTMLElement;
      expect(separator.getAttribute("aria-orientation")).toBe("vertical");
      expect(container.querySelector<HTMLElement>('[aria-label="Terminal paneli"]')!.style.height).toBe("");
      separator.setPointerCapture = vi.fn();
      const pointer = (type: string, x: number) => {
        const event = new MouseEvent(type, { bubbles: true, clientX: x, button: 0 });
        Object.defineProperty(event, "pointerId", { value: 1 });
        return event;
      };
      mocks.terminals[0].cols = 80;
      const resizesBeforeDrag = mocks.invoke.mock.calls.filter(([cmd]) => cmd === "terminal_resize").length;
      await act(async () => separator.dispatchEvent(pointer("pointerdown", 400)));
      await act(async () => separator.dispatchEvent(pointer("pointermove", 350)));
      await act(async () => separator.dispatchEvent(pointer("pointerup", 350)));
      expect(separator.getAttribute("aria-valuenow")).toBe("530");
      expect(mocks.invoke.mock.calls.filter(([cmd]) => cmd === "terminal_resize")).toHaveLength(resizesBeforeDrag + 1);
      mocks.terminals[0].cols = 80;
      await act(async () => mocks.observers.forEach((observer) => observer.callback([])));
      expect(mocks.invoke).toHaveBeenCalledWith("terminal_resize", { id: "pty-1", cols: 100, rows: 30 });
    } finally {
      await act(async () => { document.documentElement.style.cssText = style; });
    }
  }, 3000);
  it("remembers widths per viewer and clamps to the window and available chat space", async () => {
    await render();
    const separator = () => container.querySelector<HTMLElement>('[role="separator"]')!;
    const width = () => Number(separator().getAttribute("aria-valuenow"));
    expect(width()).toBe(480);
    await act(async () => separator().dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowLeft", bubbles: true })));
    expect(width()).toBe(500);
    await render(true, "/workspace/project", "viewer-b");
    expect(width()).toBe(480);
    await render(true);
    expect(width()).toBe(500);
    await render(true, "/workspace/project", "viewer-a", 350);
    expect(width()).toBe(350);
    await render(true, "/workspace/project", "viewer-a", 180);
    expect(width()).toBe(320); // The terminal minimum takes priority over a smaller available-space limit.
    await render(true);
    expect(width()).toBe(500); // A temporary narrow window must not overwrite the preference.
    vi.stubGlobal("innerWidth", 600);
    await act(async () => window.dispatchEvent(new Event("resize")));
    expect(width()).toBe(360);
    await act(async () => root.render(null));
    vi.stubGlobal("innerWidth", 1600);
  vi.stubGlobal("requestAnimationFrame", () => 1); vi.stubGlobal("cancelAnimationFrame", () => {});
  vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockReturnValue({ x: 20, y: 80, width: 300, height: 240 } as DOMRect);
    await render();
    expect(width()).toBe(500);
  }, 3000);

  it("clamps persisted extremes and tolerates unavailable storage", async () => {
    localStorage.setItem("amadeus.v2.terminalWidth:viewer-a", "99999");
    await render();
    const separator = () => container.querySelector<HTMLElement>('[role="separator"]')!;
    expect(separator().getAttribute("aria-valuenow")).toBe("900");
    await act(async () => root.render(null));
    localStorage.setItem("amadeus.v2.terminalWidth:viewer-a", "1");
    await render();
    expect(separator().getAttribute("aria-valuenow")).toBe("320");
    await act(async () => root.render(null));
    vi.spyOn(Storage.prototype, "getItem").mockImplementation(() => { throw new Error("unavailable"); });
    vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => { throw new Error("unavailable"); });
    await render();
    await act(async () => separator().dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowLeft", bubbles: true })));
    expect(separator().getAttribute("aria-valuenow")).toBe("500");
  }, 3000);

});


describe("feature-local automatic browser probe UI", () => {
  it("opens the requested fixture tab without loading or changing the persisted preview", async () => {
    vi.stubGlobal("__BROWSER_SPIKE_PROBE__", true);
    localStorage.setItem("amadeus.v2.previewUrl:viewer-a", "https://example.com/previous");
    await render();
    await act(async () => { window.dispatchEvent(new CustomEvent("browser-spike-open-preview", { detail: "http://localhost:8765/page" })); });
    expect(container.querySelector<HTMLInputElement>('[aria-label="Önizleme adresi"]')?.value).toBe("http://localhost:8765/page");
    expect(localStorage.getItem("amadeus.v2.previewUrl:viewer-a")).toBe("https://example.com/previous");
    expect(mocks.invoke).toHaveBeenCalledWith("preview_browser", { request: expect.objectContaining({ action: "create", url: "http://localhost:8765/page" }) });
    expect(mocks.invoke).not.toHaveBeenCalledWith("preview_browser", { request: expect.objectContaining({ action: "create", url: "https://example.com/previous" }) });
  });
  it("ignores the dev bootstrap event when the opt-in is disabled", async () => {
    vi.stubGlobal("__BROWSER_SPIKE_PROBE__", false);
    await render();
    await act(async () => { window.dispatchEvent(new CustomEvent("browser-spike-open-preview", { detail: "http://localhost:8765/page" })); });
    expect(container.querySelector('[aria-label="Önizleme adresi"]')).toBeNull();
  });
});


describe("project run terminals", () => {
  const run = { id: 1, projectKey: "local:42", cwd: "/workspace/app", command: "npm run dev", title: "App" };
  async function renderRun(request = run, onState = vi.fn()) {
    await act(async () => root.render(<TerminalPanel cwd="/workspace/other" open onOpenChange={onOpenChange}
      titleTarget={titleTarget} projectRunRequest={request} onProjectRunStateChange={onState} />));
    return onState;
  }
  it("opens a dedicated project terminal once, replaces the shell and focuses repeat requests", async () => {
    await render();
    await click("Yeni terminal");
    const onState = await renderRun();
    expect(mocks.invoke.mock.calls.filter(([name]) => name === "terminal_open")).toHaveLength(2);
    expect(openArgs(1).cwd).toBe("/workspace/app");
    expect(mocks.invoke).toHaveBeenCalledWith("terminal_write", { id: "pty-2", data: "exec /bin/zsh -lc 'npm run dev'\r" });
    await renderRun({ ...run, id: 2 }, onState);
    expect(mocks.invoke.mock.calls.filter(([name]) => name === "terminal_open")).toHaveLength(2);
    expect(titleTarget.querySelector('[aria-selected="true"]')?.textContent).toContain("App");
    await click("Terminal 2 kapat");
    expect(mocks.invoke).toHaveBeenCalledWith("terminal_close", { id: "pty-2" });
    expect(onState).toHaveBeenCalledWith({ projectKey: run.projectKey, status: "closed" });
  });
  it("coalesces rapid repeated play while terminal creation is pending", async () => {
    let resolveOpen!: (id: string) => void;
    mocks.invoke.mockImplementation((name) => name === "terminal_open"
      ? new Promise<string>((resolve) => { resolveOpen = resolve; }) : Promise.resolve());
    await renderRun();
    await renderRun({ ...run, id: 2 });
    expect(mocks.invoke.mock.calls.filter(([name]) => name === "terminal_open")).toHaveLength(1);
    await act(async () => resolveOpen("pty-delayed"));
    expect(mocks.invoke.mock.calls.filter(([name]) => name === "terminal_open")).toHaveLength(1);
    expect(mocks.invoke.mock.calls.filter(([name, args]) => name === "terminal_write" && args.data)).toHaveLength(1);
  });
  it("reports process exit and permits an explicit restart", async () => {
    const onState = await renderRun();
    await act(async () => openArgs().onEvent.onmessage({ kind: "exit", id: "pty-1", code: 1, signal: null }));
    expect(onState).toHaveBeenCalledWith({ projectKey: run.projectKey, status: "exited" });
    expect(titleTarget.textContent).toContain("Çıktı (1)");
    await renderRun({ ...run, id: 2 }, onState);
    expect(mocks.invoke.mock.calls.filter(([name]) => name === "terminal_open")).toHaveLength(2);
  });
  it("shows startup failure without retaining a duplicate pending terminal", async () => {
    mocks.invoke.mockRejectedValueOnce(new Error("unavailable"));
    const onState = await renderRun();
    expect(onState).toHaveBeenCalledWith(expect.objectContaining({ projectKey: run.projectKey, status: "error" }));
    expect(container.querySelector('[role="alert"]')?.textContent).toContain("Terminal açılamadı");
    await renderRun({ ...run, id: 2 }, onState);
    expect(mocks.invoke.mock.calls.filter(([name]) => name === "terminal_open")).toHaveLength(2);
  });
});
