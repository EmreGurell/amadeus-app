/** @vitest-environment jsdom */
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import LoadingState, { formatLoadingElapsed } from "@/components/beautiful-ui/loading-state";
import { AssistantTurn } from "@/components/app/message-parts";

vi.mock("@tauri-apps/plugin-opener", () => ({ openUrl: vi.fn() }));

let root: Root | undefined;
let container: HTMLDivElement;

const START = Date.parse("2026-12-05T10:00:00Z");
const status = () => container.querySelector<HTMLElement>('[role="status"]')!;
const elapsed = () => status().querySelector<HTMLElement>('[aria-hidden="true"]:not(.grid)')!;

describe("Loading State", () => {
  beforeEach(() => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    vi.useFakeTimers();
    vi.setSystemTime(START);
    container = document.createElement("div");
    document.body.append(container);
    root = createRoot(container);
  });
  afterEach(async () => {
    await act(async () => { root?.unmount(); });
    root = undefined;
    document.body.innerHTML = "";
    vi.useRealTimers();
  });

  it("writes durations in whole seconds, then minutes and seconds, then hours and minutes", () => {
    expect(formatLoadingElapsed(0)).toBe("0 sn");
    expect(formatLoadingElapsed(12_900)).toBe("12 sn");
    expect(formatLoadingElapsed(65_000)).toBe("1 dk 5 sn");
    expect(formatLoadingElapsed(3_600_000)).toBe("1 sa");
    expect(formatLoadingElapsed(3_900_000)).toBe("1 sa 5 dk");
    expect(formatLoadingElapsed(-500)).toBe("0 sn");
  });

  it("is a status named by its Turkish label, with the ticking time hidden from screen readers", async () => {
    await act(async () => { root!.render(<LoadingState />); });
    expect(status().getAttribute("aria-label")).toBe("Düşünüyor");
    expect(status().textContent).toContain("Düşünüyor");
    expect(elapsed().textContent).toBe("0 sn");
    expect(container.querySelector("video")).toBeNull();
  });

  it("draws the Dots grid by default and keeps the other grids", async () => {
    await act(async () => { root!.render(<LoadingState />); });
    const cells = container.querySelectorAll(".bui-loader-cell");
    expect(cells).toHaveLength(9);
    expect([...cells].every((cell) => cell.classList.contains("rounded-full"))).toBe(true);
    await act(async () => { root!.render(<LoadingState variant="Drive" />); });
    expect(container.querySelector(".bui-loader-cell")?.classList.contains("rounded-full")).toBe(false);
    await act(async () => { root!.render(<LoadingState variant="Surfer" />); });
    expect(container.querySelector(".bui-loader-cell")?.classList.contains("rounded-full")).toBe(true);
    expect(container.querySelector("video")).toBeNull();
  });

  it("keeps ten rounds of the grid in one iteration, so the page is woken rarely", async () => {
    for (const [variant, seconds] of [["Dots", 6.5], ["Orbit", 9.5]] as const) {
      await act(async () => { root!.render(<LoadingState variant={variant} />); });
      const animations = [...container.querySelectorAll<HTMLElement>(".bui-loader-cell")].map((cell) => cell.style.animation)
        .filter((animation) => animation && animation !== "none");
      expect(animations.length).toBeGreaterThan(0);
      for (const animation of animations) expect(animation).toContain(`pixel-on ${seconds * 1000}ms`);
    }
  });

  it("writes the label once and follows it with the highlight's copy", async () => {
    await act(async () => { root!.render(<LoadingState label="Çalışıyor" />); });
    const label = container.querySelector(".bui-loader-label")!;
    expect(label.textContent).toBe("Çalışıyor");
    expect(label.querySelector<HTMLElement>(".bui-loader-shine")?.dataset.text).toBe("Çalışıyor");
    await act(async () => { root!.render(<LoadingState label="Düşünüyor" />); });
    expect(label.querySelector<HTMLElement>(".bui-loader-shine")?.dataset.text).toBe("Düşünüyor");
  });

  it("counts from the given start, and a fresh mount does not restart the count", async () => {
    vi.setSystemTime(START + 42_000);
    await act(async () => { root!.render(<LoadingState startedAt={START} />); });
    expect(elapsed().textContent).toBe("42 sn");
    await act(async () => { vi.advanceTimersByTime(3_000); });
    expect(elapsed().textContent).toBe("45 sn");

    await act(async () => { root!.unmount(); });
    root = createRoot(container);
    await act(async () => { root!.render(<LoadingState startedAt={START} />); });
    expect(elapsed().textContent).toBe("45 sn");
  });

  it("counts from mount without a start", async () => {
    vi.setSystemTime(START + 42_000);
    await act(async () => { root!.render(<LoadingState />); });
    await act(async () => { vi.advanceTimersByTime(2_000); });
    expect(elapsed().textContent).toBe("2 sn");
  });

  it("shows the working state of a running assistant turn from the turn's start, inside the Beautiful UI scope", async () => {
    vi.setSystemTime(START + 7_000);
    await act(async () => {
      root!.render(<AssistantTurn turn={{ items: [] }} assistant={{ label: "" }} sending latest canRetry={false}
        approvalPending={[]} decideApproval={vi.fn()} startedAt={START} />);
    });
    expect(status().getAttribute("aria-label")).toBe("Düşünüyor");
    expect(status().closest(".bui")).not.toBeNull();
    expect(elapsed().textContent).toBe("7 sn");

    await act(async () => {
      root!.render(<AssistantTurn turn={{ items: [] }} assistant={{ label: "" }} sending={false} latest canRetry={false}
        approvalPending={[]} decideApproval={vi.fn()} startedAt={START} />);
    });
    expect(container.querySelector('[role="status"]')).toBeNull();
  });
});
