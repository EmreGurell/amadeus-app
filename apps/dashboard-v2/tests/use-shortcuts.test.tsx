/** @vitest-environment jsdom */
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { useShortcutHandlers, type ShortcutHandlers } from "@/hooks/use-shortcuts";
import { getShortcutOverrides, updateShortcutOverrides } from "@/lib/shortcut-store";
import { SHORTCUT_STORAGE_KEY } from "@/lib/shortcuts";

let root: Root | undefined;
let container: HTMLDivElement;

function Harness({ handlers }: { handlers: ShortcutHandlers }) {
  useShortcutHandlers(handlers);
  return <div><input data-testid="field" /><div className="workspace-terminal"><div className="xterm"><textarea data-testid="xterm" /></div></div></div>;
}

async function mount(handlers: ShortcutHandlers) {
  container = document.createElement("div");
  document.body.append(container);
  root = createRoot(container);
  await act(async () => { root!.render(<Harness handlers={handlers} />); });
}

function press(target: EventTarget, init: KeyboardEventInit): KeyboardEvent {
  const event = new KeyboardEvent("keydown", { bubbles: true, cancelable: true, ...init });
  target.dispatchEvent(event);
  return event;
}

describe("useShortcutHandlers", () => {
  beforeEach(() => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  });
  afterEach(async () => {
    await act(async () => { root?.unmount(); });
    root = undefined;
    document.body.innerHTML = "";
    updateShortcutOverrides({});
    window.localStorage.clear();
  });

  it("runs the handler for a default shortcut and consumes the key", async () => {
    const search = vi.fn();
    await mount({ search });
    const event = press(document.body, { key: "k", code: "KeyK", metaKey: true });
    expect(search).toHaveBeenCalledTimes(1);
    expect(event.defaultPrevented).toBe(true);
  });

  it("opens the shortcut list with Cmd+/ on any layout", async () => {
    const help = vi.fn();
    await mount({ "shortcut-help": help });
    // Turkish Q: Shift+7 types "/", the physical key is Slash.
    press(document.body, { key: "/", code: "Slash", metaKey: true });
    expect(help).toHaveBeenCalledTimes(1);
  });

  it("opens the attention list with Cmd+Shift+I", async () => {
    const attention = vi.fn();
    await mount({ attention });
    press(document.body, { key: "I", code: "KeyI", metaKey: true, shiftKey: true });
    expect(attention).toHaveBeenCalledTimes(1);
  });

  it("follows a changed binding and ignores the old one", async () => {
    const search = vi.fn();
    await mount({ search });
    act(() => { updateShortcutOverrides({ search: "Meta+j" }); });
    press(document.body, { key: "k", code: "KeyK", metaKey: true });
    expect(search).not.toHaveBeenCalled();
    press(document.body, { key: "j", code: "KeyJ", metaKey: true });
    expect(search).toHaveBeenCalledTimes(1);
  });

  it("does nothing, and keeps the key for others, when the shortcut is disabled", async () => {
    const search = vi.fn();
    await mount({ search });
    act(() => { updateShortcutOverrides({ search: null }); });
    const event = press(document.body, { key: "k", code: "KeyK", metaKey: true });
    expect(search).not.toHaveBeenCalled();
    expect(event.defaultPrevented).toBe(false);
  });

  it("leaves a key alone when no handler is registered for it", async () => {
    await mount({ search: vi.fn() });
    const event = press(document.body, { key: "n", code: "KeyN", metaKey: true });
    expect(event.defaultPrevented).toBe(false);
  });

  it("still fires in a text field but not inside the terminal, except the terminal toggle", async () => {
    const newChat = vi.fn();
    const toggleTerminal = vi.fn();
    await mount({ "new-chat": newChat, "toggle-terminal": toggleTerminal });
    press(document.querySelector<HTMLElement>('[data-testid="field"]')!, { key: "n", code: "KeyN", metaKey: true });
    expect(newChat).toHaveBeenCalledTimes(1);
    const xterm = document.querySelector<HTMLElement>('[data-testid="xterm"]')!;
    press(xterm, { key: "n", code: "KeyN", metaKey: true });
    expect(newChat).toHaveBeenCalledTimes(1);
    press(xterm, { key: "\"", code: "Backquote", ctrlKey: true });
    expect(toggleTerminal).toHaveBeenCalledTimes(1);
  });

  it("ignores key repeat and IME composition", async () => {
    const search = vi.fn();
    await mount({ search });
    press(document.body, { key: "k", code: "KeyK", metaKey: true, repeat: true });
    press(document.body, { key: "k", code: "KeyK", metaKey: true, isComposing: true });
    expect(search).not.toHaveBeenCalled();
  });

  it("uses the latest handler without re-registering", async () => {
    const first = vi.fn();
    const second = vi.fn();
    await mount({ search: first });
    await act(async () => { root!.render(<Harness handlers={{ search: second }} />); });
    press(document.body, { key: "k", code: "KeyK", metaKey: true });
    expect(first).not.toHaveBeenCalled();
    expect(second).toHaveBeenCalledTimes(1);
  });

  it("persists a change and reports a failed save without losing the in-session change", async () => {
    expect(updateShortcutOverrides({ settings: null })).toBe(true);
    expect(window.localStorage.getItem(SHORTCUT_STORAGE_KEY)).toBe('{"settings":null}');
    const setItem = vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => { throw new Error("full"); });
    expect(updateShortcutOverrides({ settings: "Meta+j" })).toBe(false);
    expect(getShortcutOverrides()).toEqual({ settings: "Meta+j" });
    setItem.mockRestore();
  });
});
