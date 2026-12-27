import { describe, expect, it } from "vitest";
import { hasNewContent, type ContentSnapshot } from "@/lib/new-content";

const snap = (itemCount: number, lastItemId: string | null, lastTextLength: number): ContentSnapshot =>
  ({ itemCount, lastItemId, lastTextLength });

describe("hasNewContent", () => {
  it("detects a new item even when the new last item has less text", () => {
    expect(hasNewContent(snap(3, "a", 100), snap(4, "b", 0))).toBe(true);
  });

  it("detects text streamed into the same last item", () => {
    expect(hasNewContent(snap(3, "a", 10), snap(3, "a", 25))).toBe(true);
  });

  it("ignores identical, shrinking and replaced transcripts", () => {
    expect(hasNewContent(snap(3, "a", 10), snap(3, "a", 10))).toBe(false);
    expect(hasNewContent(snap(3, "a", 10), snap(3, "a", 4))).toBe(false);
    expect(hasNewContent(snap(3, "a", 10), snap(3, "z", 50))).toBe(false);
    expect(hasNewContent(snap(3, "a", 10), snap(0, null, 0))).toBe(false);
  });
});
