import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { withNativeOverlay } from "@/components/ui/native-overlay";
import { overlaysBlocked, subscribeOverlays } from "@/lib/native-overlay";
const Overlay = withNativeOverlay(({ open, children }: { open?: boolean; children?: React.ReactNode }) => open ? <div role="dialog">{children}</div> : null);
let root: Root, host: HTMLDivElement;
beforeEach(() => { (globalThis as any).IS_REACT_ACT_ENVIRONMENT = true; vi.useFakeTimers(); host = document.createElement("div"); document.body.append(host); root = createRoot(host); });
afterEach(async () => { await act(async () => root.unmount()); await vi.advanceTimersByTimeAsync(200); host.remove(); vi.useRealTimers(); });
describe("shared React overlay coordination", () => {
  it("waits for native hide acknowledgement before mounting content", async () => {
    let finish!: () => void;
    const off = subscribeOverlays(blocked => blocked ? new Promise<void>(resolve => { finish = resolve; }) : undefined);
    await act(async () => root.render(<Overlay open>Content</Overlay>));
    expect(overlaysBlocked()).toBe(true); expect(host.querySelector('[role="dialog"]')).toBeNull();
    await act(async () => finish()); expect(host.textContent).toBe("Content"); off();
  });
  it("holds through exit animations and overlapping overlays without an early show", async () => {
    const listener = vi.fn(); const off = subscribeOverlays(listener);
    await act(async () => root.render(<><Overlay open>A</Overlay><Overlay open>B</Overlay></>));
    await act(async () => root.render(<><Overlay open={false}>A</Overlay><Overlay open>B</Overlay></>));
    await vi.advanceTimersByTimeAsync(200); expect(overlaysBlocked()).toBe(true); expect(listener).not.toHaveBeenCalledWith(false);
    await act(async () => root.render(<><Overlay open={false}>A</Overlay><Overlay open={false}>B</Overlay></>));
    await vi.advanceTimersByTimeAsync(100); expect(overlaysBlocked()).toBe(true);
    await vi.advanceTimersByTimeAsync(100); expect(overlaysBlocked()).toBe(false); expect(listener).toHaveBeenCalledWith(false); off();
  });
});
