import { describe, expect, it } from "vitest";
import { messageQueueReducer } from "@/lib/message-queue-state.mjs";
import {
  addChatSkill, backspaceChatSkillId, chatSkillRemovalNotice, filterPromptSkills, foldTr, MAX_CHAT_SKILLS,
  matchesSlashQuery, moveSlashSelection, parseLeadingSkills, prepareChatPrompt, resolveChatSkillSelection,
  serializeLeadingSkills, slashMenuQuery,
} from "@/lib/chat-skills";

const skill = (id: string, name = id, description = "", type = "prompt") => ({ id, name, description, type });

describe("chat skill slash helpers", () => {
  it("folds Turkish dotted and dotless I and filters both names and descriptions", () => {
    expect(foldTr("İSTANBUL IŞIK ı")).toBe("istanbul işik i");
    expect(matchesSlashQuery(["Akıl yürütme", "Sınırlı efor"], "AKIL")).toBe(true);
    expect(filterPromptSkills([skill("plan", "daily-planning", "Günün planını yap"), skill("mcp", "daily", "", "mcp")], "GÜNÜN")).toEqual([
      skill("plan", "daily-planning", "Günün planını yap"),
    ]);
  });

  it("opens only for a slash-only, whitespace-free composer value", () => {
    expect(slashMenuQuery("/")).toBe("");
    expect(slashMenuQuery("/ar")).toBe("ar");
    expect(slashMenuQuery("/ar x")).toBeNull();
    expect(slashMenuQuery("a /ar")).toBeNull();
    expect(slashMenuQuery("https://example.test/a")).toBeNull();
  });

  it("parses only known leading prompt skills and preserves unknown or excess tokens", () => {
    const known = [skill("one", "one"), skill("two", "two"), skill("three", "three"), skill("four", "four")];
    expect(parseLeadingSkills("/one /two write it", known)).toEqual({ skills: known.slice(0, 2), rest: "write it" });
    expect(parseLeadingSkills("/unknown /one text", known)).toEqual({ skills: [], rest: "/unknown /one text" });
    expect(parseLeadingSkills("/one /two /three /four text", known)).toEqual({ skills: known.slice(0, 3), rest: "/four text" });
    expect(parseLeadingSkills("text /one", known)).toEqual({ skills: [], rest: "text /one" });
    expect(parseLeadingSkills("/one", known).rest).toBe("");
  });

  it("preserves selection order and makes leading skill serialization idempotent", () => {
    const [one, two] = [skill("one"), skill("two")];
    expect(parseLeadingSkills("/two /one write this", [one, two]))
      .toEqual({ skills: [two, one], rest: "write this" });
    expect(serializeLeadingSkills([two, one], "write this")).toBe("/two /one write this");
    expect(serializeLeadingSkills([two, one], "/two /one write this")).toBe("/two /one write this");
    expect(serializeLeadingSkills([two, one], "/one /two /two write this")).toBe("/two /one write this");
  });

  it("resolves selected skills in ID order and reports IDs missing from the catalog", () => {
    const one = skill("one");
    const two = skill("two");
    const mcp = skill("tools", "tools", "", "mcp");
    expect(resolveChatSkillSelection([one, two, mcp], ["two", "missing", "one", "two", "tools"]))
      .toEqual({ skills: [two, one], skillIds: ["two", "one"], missingIds: ["missing", "tools"] });
  });

  it("prepares a send with valid skills in selection order and the exact removal notice", () => {
    const one = skill("one");
    const two = skill("two");
    expect(prepareChatPrompt([one, two], ["two", "deleted", "one"], "/two /one Keep this"))
      .toEqual({ skills: [two, one], skillIds: ["two", "one"], missingIds: ["deleted"],
        text: "/two /one Keep this" });
    expect(chatSkillRemovalNotice("Planning")).toBe('"Planning" skill\'i bu hedefte kullanılamıyor, kaldırıldı.');
  });

  it("preserves selections until a catalog is loaded and then removes only selected stale prefixes", () => {
    const one = skill("one");
    const two = skill("two");
    expect(prepareChatPrompt([], ["one"], "/one Keep this", { catalogLoaded: false }))
      .toEqual({ skills: [], skillIds: ["one"], missingIds: [], text: "/one Keep this" });

    expect(prepareChatPrompt([two], ["one", "two"], "/one /two Keep this", {
      knownSkills: [one],
    })).toEqual({ skills: [two], skillIds: ["two"], missingIds: ["one"], text: "/two Keep this" });
    expect(prepareChatPrompt([two], ["two"], "/ad /two Keep this"))
      .toMatchObject({ skillIds: ["two"], text: "/two /ad Keep this" });
  });

  it("serializes skill chips and enforces the three-chip, no-duplicate limit", () => {
    const three = [skill("one"), skill("two"), skill("three")];
    expect(serializeLeadingSkills(three, "write this")).toBe("/one /two /three write this");
    expect(addChatSkill(three, skill("one"))).toBe(three);
    expect(addChatSkill(three, skill("four"))).toBe(three);
    expect(addChatSkill([], skill("one"))).toEqual([skill("one")]);
    expect(MAX_CHAT_SKILLS).toBe(3);
  });

  it("keeps skill ids on queued messages", () => {
    const queued = messageQueueReducer({ items: [], paused: false }, {
      type: "enqueue", message: { id: "queued-1", text: "/one do this", skill_ids: ["one"] },
    });
    expect(queued.items[0]).toMatchObject({ text: "/one do this", skill_ids: ["one"] });
  });

  it("removes the last selected chip only when the composer text is empty", () => {
    expect(backspaceChatSkillId("", ["one", "two"])).toBe("two");
    expect(backspaceChatSkillId("draft", ["one"])).toBeNull();
    expect(backspaceChatSkillId("", [])).toBeNull();
  });

  it("wraps keyboard selection through the available options", () => {
    expect(moveSlashSelection(0, 3, -1)).toBe(2);
    expect(moveSlashSelection(2, 3, 1)).toBe(0);
    expect(moveSlashSelection(0, 0, 1)).toBe(-1);
  });
});

describe("serializeLeadingSkills keeps the user's own text", () => {
  it("does not rewrite a message that starts with a path when no skill is selected", () => {
    const text = "/tmp/example\n    açıklama\n\n  devam";
    expect(serializeLeadingSkills([], text)).toBe(text);
  });

  it("keeps whitespace after an unselected leading token when a skill is selected", () => {
    const skills = [{ id: "s1", name: "alpha", type: "prompt" as const, description: "" }];
    expect(serializeLeadingSkills(skills as never, "/tmp/example\n    açıklama")).toBe("/alpha /tmp/example\n    açıklama");
  });
});

describe("skill names with spaces", () => {
  const spaced = { id: "u1", name: "daily planning", type: "prompt" as const, description: "" };
  it("serializes, parses and strips the hyphenated token", () => {
    expect(serializeLeadingSkills([spaced] as never, "görev")).toBe("/daily-planning görev");
    expect(serializeLeadingSkills([spaced] as never, "/daily-planning görev")).toBe("/daily-planning görev");
    expect(parseLeadingSkills("/daily-planning görev", [spaced] as never)).toMatchObject({ rest: "görev" });
  });
});
