// @vitest-environment jsdom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const win = vi.hoisted(() => ({ maximized: false, resized: () => {},
  minimize: vi.fn(async () => {}), toggleMaximize: vi.fn(async () => {}), close: vi.fn(async () => {}) }));
vi.mock("@tauri-apps/api/window", () => ({ getCurrentWindow: () => ({ ...win,
  isMaximized: async () => win.maximized, onResized: async (cb: () => void) => { win.resized = cb; return () => {}; } }) }));
import { WindowControls } from "../src/components/app/window-controls";

describe("the window's own buttons on Windows", () => {
  let host: HTMLDivElement, root: ReturnType<typeof createRoot>;
  const button = (name: string) => host.querySelector<HTMLButtonElement>(`[aria-label="${name}"]`);
  beforeEach(async () => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    host = document.body.appendChild(document.createElement("div")); root = createRoot(host);
    await act(async () => root.render(<WindowControls />));
  });
  afterEach(() => { act(() => root.unmount()); host.remove(); win.maximized = false; });

  it("minimizes, maximizes and closes", () => {
    button("Simge durumuna küçült")!.click(); button("Ekranı kapla")!.click(); button("Pencereyi kapat")!.click();
    expect([win.minimize, win.toggleMaximize, win.close].map((f) => f.mock.calls.length)).toEqual([1, 1, 1]);
  });
  it("offers the earlier size while maximized", async () => {
    win.maximized = true; await act(async () => win.resized());
    expect(button("Önceki boyuta getir")).not.toBeNull(); expect(button("Ekranı kapla")).toBeNull();
  });
  it("does not count as a click beside an open dialog", () => {
    const outside = vi.fn(); document.addEventListener("pointerdown", outside);
    button("Ekranı kapla")!.dispatchEvent(new Event("pointerdown", { bubbles: true }));
    document.removeEventListener("pointerdown", outside); expect(outside).not.toHaveBeenCalled();
  });
});
