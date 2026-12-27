/** @vitest-environment jsdom */
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { AgentAvatar } from "@/components/app/agent-avatar";
import type { Agent } from "@/lib/api";
import { CHARACTER_PRESETS } from "@/lib/bot-character-presets";

vi.mock("@tauri-apps/api/core", () => ({ invoke: vi.fn() }));
// jsdom draws nothing; whether something is drawn is what counts here.
const gl = vi.hoisted(() => ({ drawCharacter: vi.fn(() => true), characterPicture: vi.fn((): string | null => "data:image/png;base64,AAAA"), knownPicture: vi.fn((): string | undefined => undefined), whenFree: (draw: () => void) => { draw(); return () => {}; } }));
vi.mock("@/lib/bot-character-gl", () => gl);

const agent: Agent = { id: "tester", name: "Tester", brand: "claude", engine: null, disabled: false };
const stored = { kind: "character" as const, definition: CHARACTER_PRESETS[0] };

let root: Root | undefined;
let frames: ReturnType<typeof vi.fn>;

async function mount(animated: boolean | undefined) {
  const container = document.createElement("div");
  document.body.append(container);
  root = createRoot(container);
  await act(async () => {
    root!.render(animated === undefined
      ? <AgentAvatar agent={agent} avatarOverride={stored} size={22} />
      : <AgentAvatar agent={agent} animated={animated} avatarOverride={stored} size={22} />);
  });
  return container;
}

describe("AgentAvatar motion", () => {
  beforeEach(() => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    window.matchMedia = vi.fn().mockReturnValue({ matches: false, addEventListener: vi.fn(), removeEventListener: vi.fn() }) as never;
    vi.clearAllMocks();
    vi.spyOn(HTMLCanvasElement.prototype, "getContext").mockReturnValue({} as never);
    frames = vi.fn().mockReturnValue(1);
    window.requestAnimationFrame = frames as never;
    window.cancelAnimationFrame = vi.fn() as never;
  });
  afterEach(async () => {
    await act(async () => { root?.unmount(); });
    root = undefined;
    document.body.innerHTML = "";
  });

  it("draws the avatar without starting an animation loop by default", async () => {
    const container = await mount(undefined);

    expect(container.querySelector("img")?.getAttribute("src")).toContain("data:image/png");
    expect(frames).not.toHaveBeenCalled();
  });

  it("shows a flat face where there is no 3D", async () => {
    gl.characterPicture.mockReturnValueOnce(null);
    expect((await mount(undefined)).querySelectorAll("svg ellipse")).toHaveLength(2);
    await act(async () => { root!.unmount(); });
    gl.drawCharacter.mockReturnValueOnce(false);
    expect((await mount(true)).querySelectorAll("svg ellipse")).toHaveLength(2);
  });

  it("starts the loop only when motion is requested", async () => {
    const container = await mount(true);

    expect(container.querySelector("canvas")).not.toBeNull();
    expect(frames).toHaveBeenCalled();
  });

  it("draws at most thirty times a second and leaves the page's elements alone", async () => {
    let tick: FrameRequestCallback = () => {};
    window.requestAnimationFrame = ((callback: FrameRequestCallback) => { tick = callback; return 1; }) as never;
    const container = await mount(true);
    const changes: MutationRecord[] = [];
    const observer = new MutationObserver((records) => changes.push(...records));
    observer.observe(container, { subtree: true, attributes: true, childList: true });
    gl.drawCharacter.mockClear();

    for (let now = 1000; now < 2000; now += 1000 / 120) tick(now);
    await Promise.resolve();
    expect(gl.drawCharacter.mock.calls.length).toBeGreaterThan(20);
    expect(gl.drawCharacter.mock.calls.length).toBeLessThanOrEqual(31);
    expect(changes).toEqual([]);
    observer.disconnect();
  });

  it("rests while it is scrolled out of view and goes on when it comes back", async () => {
    let show: (visible: boolean) => Promise<void> = async () => {};
    vi.stubGlobal("IntersectionObserver", class {
      constructor(callback: (entries: { isIntersecting: boolean }[]) => void) {
        show = async (visible) => { await act(async () => callback([{ isIntersecting: visible }])); };
      }
      observe() {}
      disconnect() {}
    });
    await mount(true);
    frames.mockClear();

    await show(false);
    expect(window.cancelAnimationFrame).toHaveBeenCalled();
    expect(frames).not.toHaveBeenCalled();

    await show(true);
    expect(frames).toHaveBeenCalled();
    vi.unstubAllGlobals();
  });

  // In WebKit the first observation can arrive before playback begins.
  it("starts no loop when it is out of view before playback begins", async () => {
    vi.stubGlobal("IntersectionObserver", class {
      constructor(private callback: (entries: { isIntersecting: boolean }[]) => void) {}
      observe() { this.callback([{ isIntersecting: false }]); }
      disconnect() {}
    });
    let live = 0;
    window.requestAnimationFrame = vi.fn(() => ++live) as never;
    const cancelled = new Set<number>();
    window.cancelAnimationFrame = vi.fn((id: number) => { cancelled.add(id); }) as never;
    await mount(true);

    expect(cancelled.size).toBe(live);
    vi.unstubAllGlobals();
  });

  it("stops the loop when motion is switched off again", async () => {
    const container = await mount(true);
    expect(frames).toHaveBeenCalled();
    frames.mockClear();

    await act(async () => {
      root!.render(<AgentAvatar agent={agent} animated={false} avatarOverride={stored} size={22} />);
    });

    expect(container.querySelector("img")).not.toBeNull();
    expect(frames).not.toHaveBeenCalled();
  });
});
