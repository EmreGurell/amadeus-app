import { describe, expect, it } from "vitest";
import { activeRailIndex, railScrollable, railTitle, railVisible, revealScrollTop } from "@/components/app/chat-message-rail";

describe("railTitle", () => {
  it("collapses whitespace and keeps short text", () => {
    expect(railTitle("  merhaba\n\n dünya ")).toBe("merhaba dünya");
  });
  it("truncates to 60 characters with an ellipsis", () => {
    const out = railTitle("a".repeat(100));
    expect(out).toBe(`${"a".repeat(60)}…`);
  });
  it("falls back for empty text", () => {
    expect(railTitle("  ")).toBe("Ek mesajı");
    expect(railTitle(undefined)).toBe("Ek mesajı");
  });
});

describe("railVisible", () => {
  it("needs at least two messages", () => {
    expect(railVisible(0)).toBe(false);
    expect(railVisible(1)).toBe(false);
    expect(railVisible(2)).toBe(true);
  });
});

describe("activeRailIndex", () => {
  it("returns -1 when empty", () => expect(activeRailIndex([], 100)).toBe(-1));
  it("picks the last message whose top passed the offset", () => {
    expect(activeRailIndex([-500, -100, 80, 600], 100)).toBe(2);
  });
  it("defaults to the first when none passed", () => {
    expect(activeRailIndex([300, 900], 100)).toBe(0);
  });
  it("picks the last at the bottom", () => {
    expect(activeRailIndex([-500, 200, 400], 100, true)).toBe(2);
  });
  it("returns -1 when no node was found", () => {
    expect(activeRailIndex([Infinity, Infinity], 100)).toBe(-1);
    expect(activeRailIndex([Infinity, Infinity], 100, true)).toBe(-1);
  });
  it("ignores missing nodes among found ones", () => {
    expect(activeRailIndex([-50, Infinity], 100)).toBe(0);
  });
});

describe("revealScrollTop", () => {
  it("keeps scrollTop when the item is visible", () => {
    expect(revealScrollTop(10, 100, 40, 12)).toBe(10);
  });
  it("scrolls up to an item above the view", () => {
    expect(revealScrollTop(50, 100, 20, 12)).toBe(20);
  });
  it("scrolls down to an item below the view", () => {
    expect(revealScrollTop(0, 100, 150, 12)).toBe(62);
  });
});

describe("railScrollable", () => {
  it("is true only when content overflows", () => {
    expect(railScrollable(900, 600)).toBe(true);
    expect(railScrollable(600, 600)).toBe(false);
    expect(railScrollable(601, 600)).toBe(false);
    expect(railScrollable(500, 600)).toBe(false);
  });
  it("is false for unmeasured containers", () => {
    expect(railScrollable(0, 0)).toBe(false);
    expect(railScrollable(Number.NaN, 600)).toBe(false);
  });
});

describe("railFitsPane", () => {
  it("uses the pane width, not the 1000px conversation inside it", async () => {
    const { railFitsPane, RAIL_MIN_PANE_WIDTH } = await import("@/components/app/chat-message-rail");
    expect(RAIL_MIN_PANE_WIDTH).toBe(1056);
    expect(railFitsPane(1000)).toBe(false);
    expect(railFitsPane(1055)).toBe(false);
    expect(railFitsPane(1056)).toBe(true);
    expect(railFitsPane(Number.NaN)).toBe(false);
  });
});
