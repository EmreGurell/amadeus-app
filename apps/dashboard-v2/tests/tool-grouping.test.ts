import { describe, expect, it } from "vitest";
import {
  segmentToolRuns,
  toolGroupLabel,
  toolGroupStats,
  toolGroupSummary,
  type IndexedItem,
} from "@/lib/tool-grouping";
import type { TranscriptItem } from "@/lib/transcript";

const tool = (id: string, extra: Partial<TranscriptItem> = {}): TranscriptItem => ({
  id, kind: "tool", tool: "mcp__amadeus__grep", completed: true, ...extra,
});
const entries = (items: TranscriptItem[]): IndexedItem[] => items.map((item, index) => ({ item, index }));
const groupable = (item: TranscriptItem) => item.kind === "tool" && !item.id.startsWith("own");

describe("segmentToolRuns", () => {
  it("groups two or more consecutive tools and keeps a single tool alone", () => {
    const segments = segmentToolRuns(entries([tool("a"), tool("b"), { id: "t", kind: "text" }, tool("c")]), groupable);
    expect(segments.map((s) => s.kind)).toEqual(["group", "single", "single"]);
    expect(segments[0]).toMatchObject({ kind: "group" });
    expect(segments[0]!.kind === "group" && segments[0]!.entries.map((e) => e.item.id)).toEqual(["a", "b"]);
  });

  it("ends a run at an approval and at a tool with its own panel", () => {
    const segments = segmentToolRuns(entries([
      tool("a"), tool("b"), { id: "ap", kind: "approval" }, tool("c"), tool("d"), tool("own1"), tool("e"), tool("f"),
    ]), groupable);
    expect(segments.map((s) => s.kind)).toEqual(["group", "single", "group", "single", "group"]);
  });

  it("keeps original indexes on grouped entries", () => {
    const segments = segmentToolRuns([{ item: tool("a"), index: 3 }, { item: tool("b"), index: 5 }], groupable);
    expect(segments[0]!.kind === "group" && segments[0]!.entries.map((e) => e.index)).toEqual([3, 5]);
  });
});

describe("toolGroupLabel", () => {
  it("labels finished, running, failed and stopped groups", () => {
    const done = [tool("a"), tool("b"), tool("c")];
    expect(toolGroupLabel(toolGroupStats(done, false))).toBe("3 araç tamamlandı");
    expect(toolGroupLabel(toolGroupStats([...done, tool("r", { completed: false })], true)))
      .toBe("3 araç tamamlandı · 1 çalışıyor");
    expect(toolGroupLabel(toolGroupStats([tool("a"), tool("e", { isError: true }), tool("c")], false)))
      .toBe("3 araç · 1 hata");
    expect(toolGroupLabel(toolGroupStats([tool("a"), tool("s", { completed: false })], false)))
      .toBe("2 araç · 1 durduruldu");
  });

  it("keeps the running count when a failure is present", () => {
    expect(toolGroupLabel(toolGroupStats([tool("e", { isError: true }), tool("r", { completed: false })], true)))
      .toBe("2 araç · 1 hata · 1 çalışıyor");
  });
});

describe("toolGroupLabel noun", () => {
  it("names what the group holds", () => {
    expect(toolGroupLabel(toolGroupStats([tool("a"), tool("b")], false), "komut")).toBe("2 komut tamamlandı");
    expect(toolGroupLabel(toolGroupStats([tool("a"), tool("e", { isError: true })], false), "komut")).toBe("2 komut · 1 hata");
  });
});

describe("toolGroupSummary", () => {
  it("counts repeated names in first-seen order", () => {
    expect(toolGroupSummary(["grep", "grep", "glob", "grep", "read_file", "read_file"]))
      .toBe("grep × 3 · glob · read_file × 2");
  });

  it("caps the list with an ellipsis", () => {
    expect(toolGroupSummary(["a", "b", "c", "d"])).toBe("a · b · c …");
  });
});
