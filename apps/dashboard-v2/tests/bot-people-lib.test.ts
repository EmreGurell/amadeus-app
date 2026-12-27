import type { AdminAgent } from "@/hooks/use-agents-admin";
import { appName, appNote, botBehavior } from "@/lib/bot-behavior";
import { botPromptsFor, hasMailApp } from "@/lib/bot-prompts";
import { botGroupFor, botGroupOrder, botTitleFor, foldBotText } from "@/lib/bot-roles";
import { BOT_TEMPLATES } from "@/lib/bot-templates";
import type { DashboardSkill } from "@/lib/api";

const BUILT_IN = ["amadeus", "architect", "coder", "reviewer", "qa", "devops", "designer", "product", "researcher",
  "librarian", "marketer", "copywriter", "chief-of-staff", "companion", "influencer"];

const agent = (over: Partial<AdminAgent> = {}) => ({
  id: "coder", name: "CODER", persona: "", approval_mode: "ask", model: null, delegation_enabled: false,
  delegation_allowed_agents: [], memory_isolated: false, memory_write_policy: null, skill_ids: [], ...over,
}) as unknown as AdminAgent;

describe("botTitleFor", () => {
  it("uses the Turkish role as the title of a built-in bot and hides a name that only repeats it", () => {
    expect(botTitleFor({ id: "coder", name: "CODER", persona: "" })).toEqual({ title: "Yazılımcı", subtitle: null });
    expect(botTitleFor({ id: "coder", name: "Yazılımcı", persona: "" })).toEqual({ title: "Yazılımcı", subtitle: null });
    expect(botTitleFor({ id: "coder", name: "Kod Ustası", persona: "" })).toEqual({ title: "Yazılımcı", subtitle: "Kod Ustası" });
  });

  it("folds a dotted capital I from stored data", () => {
    expect(botTitleFor({ id: "architect", name: "ARCHİTECT", persona: "" }).subtitle).toBeNull();
    expect(botTitleFor({ id: "reviewer", name: "REVİEWER", persona: "" }).subtitle).toBeNull();
    expect(botTitleFor({ id: "ik-uzmani", name: "İK UZMANI", persona: "" })).toEqual({ title: "İK UZMANI", subtitle: null });
    expect(foldBotText("İİıIiı")).toBe("iiiiii");
    expect(foldBotText("Yazılımcı")).toBe(foldBotText("YAZILIMCI"));
  });

  it("keeps the stored name as the title of a template or custom bot, with the role below", () => {
    expect(botTitleFor({ id: "satis-elemani", name: "Ayşe", persona: "" })).toEqual({ title: "Ayşe", subtitle: "Satış elemanı" });
    expect(botTitleFor({ id: "satis-elemani-2", name: "Satış elemanı", persona: "" })).toEqual({ title: "Satış elemanı", subtitle: null });
    expect(botTitleFor({ id: "my-bot", name: "Muhasebeci", persona: "x" })).toEqual({ title: "Muhasebeci", subtitle: "Özel bot" });
  });
});

describe("botGroupFor", () => {
  it("splits the built-in bots and calls everything else the user's own", () => {
    expect(botGroupFor({ id: "amadeus" })).toBe("software");
    for (const id of ["architect", "coder", "reviewer", "qa", "devops", "designer", "product"]) expect(botGroupFor({ id })).toBe("software");
    for (const id of ["researcher", "librarian", "marketer", "copywriter", "chief-of-staff", "companion", "influencer"]) {
      expect(botGroupFor({ id })).toBe("daily");
    }
    for (const id of ["satis-elemani", "yazilimci", "ik-uzmani-2", "kisisel-asistan", "my-bot"]) expect(botGroupFor({ id })).toBe("mine");
  });

  it("orders the software team with amadeus first", () => {
    const ids = ["qa", "amadeus", "architect", "coder"].sort((a, b) => botGroupOrder({ id: a }) - botGroupOrder({ id: b }));
    expect(ids).toEqual(["amadeus", "architect", "coder", "qa"]);
  });
});

describe("botPromptsFor", () => {
  it("gives 3 or 4 Turkish requests to every built-in bot and template", () => {
    for (const id of [...BUILT_IN, ...BOT_TEMPLATES.map((template) => template.agentId)]) {
      const prompts = botPromptsFor(id, true);
      expect(prompts.length, id).toBeGreaterThanOrEqual(3);
      expect(prompts.length, id).toBeLessThanOrEqual(4);
      for (const prompt of prompts) expect(prompt.includes("—")).toBe(false);
    }
  });

  it("offers the personal assistant the mail with a file only while mail is reachable, in at most 4", () => {
    const withMail = botPromptsFor("kisisel-asistan", true);
    expect(withMail).toContain("Amadeus Ekler klasöründeki dosyayı ekleyip mail at.");
    expect(withMail).toContain("Çok yazan ve cevap vermediğim markaları bul.");
    expect(withMail.length).toBeLessThanOrEqual(4);
    const without = botPromptsFor("kisisel-asistan", false);
    expect(without).not.toContain("Amadeus Ekler klasöründeki dosyayı ekleyip mail at.");
    expect(without.length).toBeGreaterThanOrEqual(2);
  });

  it("gives a custom bot none and ignores a -2 suffix and case", () => {
    expect(botPromptsFor("my-bot", true)).toEqual([]);
    expect(botPromptsFor("ik-uzmani-2", true)).toEqual(botPromptsFor("IK-UZMANI", true));
  });

  it("leaves out mail requests while the bot cannot reach mail", () => {
    const skills = [{ id: "gmail", name: "Gmail", type: "mcp", active: true }, { id: "gh", name: "GitHub", type: "mcp", active: true }] as unknown as DashboardSkill[];
    expect(hasMailApp(["gmail"], skills)).toBe(true);
    expect(hasMailApp(["gh"], skills)).toBe(false);
    expect(hasMailApp(undefined, skills)).toBe(false);
    expect(hasMailApp(["gmail"], [{ id: "gmail", name: "Gmail", type: "mcp", active: false }] as unknown as DashboardSkill[])).toBe(false);
    const withMail = botPromptsFor("satis-elemani", true);
    const without = botPromptsFor("satis-elemani", false);
    expect(without.length).toBeGreaterThanOrEqual(2);
    expect(without.length).toBeLessThan(withMail.length);
    expect(without.some((prompt) => /e-posta/u.test(prompt))).toBe(false);
  });
});

describe("botBehavior", () => {
  it("says an ask bot asks unless the user already allowed that action for good", () => {
    expect(botBehavior(agent(), [])[0]).toEqual({ text: "Bir şeyi değiştirmeden ya da göndermeden önce sana sorar. Kalıcı izin verdiğin işleri sormadan yapar." });
    expect(botBehavior(agent({ approval_mode: undefined }), [])[0].text).toBe("Bir şeyi değiştirmeden ya da göndermeden önce sana sorar. Kalıcı izin verdiğin işleri sormadan yapar.");
  });

  it("warns clearly that a full_auto bot acts without asking", () => {
    const [first] = botBehavior(agent({ approval_mode: "full_auto" }), []);
    expect(first.warning).toBe(true);
    expect(first.text).toContain("Çoğu işi sormadan yapar");
    expect(first.text).toContain("Bazı uygulama işlemleri için yine de sorar");
    expect(first.text).not.toContain("sana sorar");
  });

  it("describes auto_risky by what it does", () => {
    expect(botBehavior(agent({ approval_mode: "auto_risky" }), [])[0].text).toBe("Sıradan işleri sormadan yapar, riskli olanları sana sorar.");
  });

  it("names the model and falls back to the default model", () => {
    expect(botBehavior(agent({ model: "claude-opus-5-5" }), []).map((line) => line.text)).toContain("Model: Opus 5.5.");
    expect(botBehavior(agent(), []).map((line) => line.text)).toContain("Model: varsayılan model.");
  });

  it("says who it may hand work to, and says nothing stronger than the setting when it is off", () => {
    const others = [{ id: "qa", name: "Test uzmanı" }];
    expect(botBehavior(agent({ delegation_enabled: true }), others).map((line) => line.text)).toContain("Gerekirse başka botlara iş verebilir.");
    expect(botBehavior(agent({ delegation_enabled: true, delegation_allowed_agents: ["qa", "coder"] }), others).map((line) => line.text))
      .toContain("Gerekirse şu botlara iş verebilir: Test uzmanı.");
    expect(botBehavior(agent(), []).map((line) => line.text)).toContain("Başka botlara iş vermesi açık değil.");
  });

  it("reports memory settings only when set", () => {
    const texts = botBehavior(agent({ memory_isolated: true, memory_write_policy: "none" }), []).map((line) => line.text);
    expect(texts).toContain("Ortak belleği görmez ve ona yazamaz.");
    expect(texts).toContain("Belleğe yazmaz, yalnız okur.");
    expect(botBehavior(agent(), []).map((line) => line.text).join(" ")).not.toContain("bellek");
  });
});

describe("appName", () => {
  it("uses the everyday name and still tells a writing connection apart", () => {
    expect(appName({ id: "playwright-mcp-1", name: "Playwright MCP" })).toBe("Tarayıcı");
    expect(appName({ id: "searxng-1", name: "SearXNG Search" })).toBe("Web araması");
    expect(appName({ id: "ob-1", name: "Obsidian Vault (okuma)" })).toBe("Obsidian notları");
    expect(appName({ id: "ob-2", name: "Obsidian Vault (yazma)" })).toBe("Obsidian notları (yazma izniyle)");
    expect(appName({ id: "penpot-1", name: "Penpot MCP" })).toBe("Penpot");
  });
});

describe("appNote", () => {
  it("describes known apps in plain words and tells read from write", () => {
    expect(appNote({ id: "gmail", name: "Gmail", description: "" })).toBe("Maillerini okur, yanıtlar, yeni mail yazar (dosya ekleyebilir) ve çöp kutusuna taşır.");
    expect(appNote({ id: "obsidian-read", name: "Obsidian okuma", description: "" })).toBe("Notlarını okur.");
  });

  it("falls back to the first sentence of the description", () => {
    expect(appNote({ id: "x", name: "Bilinmeyen", description: "Ilk cümle. Ikinci." })).toBe("Ilk cümle.");
    expect(appNote({ id: "x", name: "Bilinmeyen", description: "" })).toBe("Bağlı uygulama.");
  });
});
