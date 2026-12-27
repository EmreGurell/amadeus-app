import { describe, expect, it } from "vitest";
import { availableChatSkills, prepareChatPrompt } from "@/lib/chat-skills";

const prompt = { id: "authored", name: "plan", description: "", type: "prompt", source: "authored", content: "Plan first", active: true, gateway_synced: true };
const plugin = { ...prompt, id: "plugin", name: "plugin", source: "github", content: null };
const other = { ...plugin, id: "other", name: "other" };
const agent = (brand: string, engine: string | null = null, skill_ids = ["plugin"]) => ({ kind: "agent" as const, agent: { brand, engine, skill_ids } });

describe("chat skill eligibility", () => {
  it("preserves authored one-off prompts across brands while rejecting inactive and unsynced skills", () => {
    const unavailable = [{ ...prompt, id: "inactive", active: false }, { ...prompt, id: "offline", gateway_synced: false }];
    for (const target of [{ kind: "brand" as const, brand: "claude" }, { kind: "brand" as const, brand: "codex" }, { kind: "brand" as const, brand: "ollama" }, agent("claude", "native", [])]) {
      expect(availableChatSkills([prompt, plugin, ...unavailable], target).map((s) => s.id)).toEqual(["authored"]);
    }
  });
  it("offers source-only plugins only to assigned CLI/bridge agents", () => {
    for (const target of [agent("claude", "cli"), agent("codex", "bridge"), agent("codex")]) {
      expect(availableChatSkills([prompt, plugin, other], target).map((s) => s.id)).toEqual(["authored", "plugin"]);
    }
    for (const target of [agent("codex", "native"), agent("ollama", "cli"), agent("claude", "cli", [])]) {
      expect(availableChatSkills([prompt, plugin], target).map((s) => s.id)).toEqual(["authored"]);
    }
  });
  it("preserves a typed fourth token when three skills are already selected", () => {
    const entries = ["one", "two", "three", "four"].map((id) => ({ ...prompt, id, name: id }));
    const result = prepareChatPrompt(entries, ["one", "two", "three"], "/four work", { knownSkills: entries });
    expect(result.skillIds).toEqual(["one", "two", "three"]);
    expect(result.text).toBe("/one /two /three /four work");
  });
  it("removes stale selected tokens when target changes but preserves unselected slash text", () => {
    const all = [prompt, plugin];
    const allowed = availableChatSkills(all, { kind: "brand", brand: "ollama" });
    expect(prepareChatPrompt(allowed, ["plugin"], "/plugin task", { knownSkills: all }))
      .toMatchObject({ skillIds: [], missingIds: ["plugin"], text: "task" });
    expect(prepareChatPrompt(allowed, [], "/plugin task", { knownSkills: all }))
      .toMatchObject({ skillIds: [], text: "/plugin task" });
    expect(prepareChatPrompt(allowed, [], "/plan task", { knownSkills: all }))
      .toMatchObject({ skillIds: ["authored"], text: "/plan task" });
  });
});
