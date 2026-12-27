import { act, createElement } from "react";
import { createRoot } from "react-dom/client";
import { describe, expect, it, vi } from "vitest";
import { ProbeOverlay } from "../src/lib/browser-spike-probe-entry";
vi.mock("@tauri-apps/api/core", () => ({ invoke: vi.fn(async () => ({})), Channel: vi.fn() }));
describe("probe overlay stays outside the product toolbar", () => {
  it("has no visible trigger text and cleans up its real dropdown", async () => {
    (globalThis as any).IS_REACT_ACT_ENVIRONMENT = true;
    const host = document.createElement("div"); document.body.append(host);
    const root = createRoot(host);
    try {
      await act(async () => root.render(createElement(ProbeOverlay, { open: false })));
      const trigger = host.querySelector<HTMLButtonElement>("button")!;
      expect(trigger.textContent).toBe("");
      expect(trigger.style.opacity).toBe("0");
      expect(trigger.style.pointerEvents).toBe("none");
      expect(trigger.tabIndex).toBe(-1);
      await act(async () => root.render(createElement(ProbeOverlay, { open: true })));
      expect(document.querySelector('[role="menu"][aria-label="Probe overlay"]')).not.toBeNull();
      expect(document.body.textContent).not.toContain("Probe overlay");
      await act(async () => root.render(createElement(ProbeOverlay, { open: false })));
      expect(document.querySelector('[role="menu"][aria-label="Probe overlay"]')).toBeNull();
    } finally { await act(async () => root.unmount()); host.remove(); }
  });
});
