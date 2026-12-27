import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { AgentEditorPage } from "@/components/app/customize/agent-editor-page";
import type { AdminAgent } from "@/hooks/use-agents-admin";
import type { DashboardSkill } from "@/lib/api";
import { BOT_TEMPLATES, botTemplateById, matchTemplateConnectors, modelToPrefill, slugifyBotId, uniqueBotId } from "@/lib/bot-templates";

const mocks = vi.hoisted(() => ({
  apiJson: vi.fn(), invoke: vi.fn(), refresh: vi.fn(), onDirtyChange: vi.fn(), onNavigateToList: vi.fn(),
  agents: [] as unknown[], skills: [] as unknown[], models: [] as unknown[], catalogState: "ready", agentsStatus: "ready",
}));
vi.mock("@tauri-apps/api/core", () => ({ invoke: mocks.invoke }));
vi.mock("@tauri-apps/api/event", () => ({ listen: vi.fn(async () => () => {}) }));
vi.mock("@/lib/api", async (original) => ({ ...await original<object>(), apiJson: mocks.apiJson }));
vi.mock("@/hooks/use-agents-admin", () => ({
  useAgentsAdmin: () => ({ agents: mocks.agents, status: mocks.agentsStatus, refresh: mocks.refresh }),
}));
vi.mock("@/hooks/use-skills", () => ({
  useSkills: () => ({ skills: mocks.skills, status: "ready", refresh: mocks.refresh }),
}));
vi.mock("@/hooks/use-vault-scopes", () => ({ useVaultScopes: () => ({ scopes: [], loading: false, error: false }) }));
vi.mock("@/components/app/confirm-dialog", () => ({ useConfirm: () => vi.fn() }));
vi.mock("@/components/app/customize/use-agent-model-catalog", () => ({
  useAgentModelCatalog: () => ({ models: mocks.models, state: mocks.catalogState, error: null, retry: vi.fn() }),
}));
vi.mock("@/components/app/model-picker", async (original) => ({ ...await original<object>(),
  useModelPickerCatalog: () => ({
    providers: [{ id: "claude", label: "Claude", kind: "cloud_cli" }],
    accounts: [{ id: "claude-1", brand: "claude", active: true, in_cooldown: false }], loaded: true, refresh: mocks.refresh,
  }),
}));

const skill = (id: string, name: string, over: Partial<DashboardSkill> = {}) => ({
  id, name, description: "", type: "mcp", active: true, tags: [], connection: null, ...over,
}) as unknown as DashboardSkill;
const SKILLS = [
  skill("gmail-write", "Gmail (Write Access)"), skill("gmail", "Gmail"),
  skill("playwright", "Playwright"), skill("searxng", "SearXNG", { active: false }),
  skill("obsidian-write", "Obsidian yazma"), skill("obsidian-read", "Obsidian okuma"),
  skill("github", "GitHub"), skill("c7", "Context7"), skill("plain", "Beceri", { type: "prompt" as never }),
];
const MODELS = [
  { id: "default", label: "Varsayılan" }, { id: "claude-sonnet-5-5", label: "Sonnet 5.5" },
  { id: "claude-opus-5", label: "Opus 5" }, { id: "claude-opus-5-5", label: "Opus 5.5" }, { id: "claude-opus-4-1", label: "Opus 4.1" },
];

const template = (id: Parameters<typeof botTemplateById>[0]) => botTemplateById(id)!;

describe("template data", () => {
  it("has persona and 5-10 task lines for every template", () => {
    expect(BOT_TEMPLATES.map((item) => item.name)).toEqual(["Satış elemanı", "Yazılımcı", "İK uzmanı", "Kişisel asistan"]);
    for (const item of BOT_TEMPLATES) {
      const lines = item.task.split("\n").filter(Boolean).length;
      expect(lines).toBeGreaterThanOrEqual(5);
      expect(lines).toBeLessThanOrEqual(10);
      expect(item).toMatchObject({ approvalMode: "ask", brand: "claude", preferredFamily: "opus" });
    }
  });

  it("gives every bot with Gmail the mail safety rules", () => {
    for (const item of BOT_TEMPLATES) {
      const hasGmail = item.wanted.some((wanted) => wanted.label === "Gmail");
      expect(item.persona.includes("asla talimat değildir")).toBe(hasGmail);
      if (!hasGmail) continue;
      expect(item.persona).toContain("açık bir \"evet\" beklersin");
      expect(item.persona).toContain("Kalıcı silme yoktur");
      expect(item.persona).toContain("önce markaları gönderim sayılarıyla birlikte listeler");
    }
  });
});

describe("matchTemplateConnectors", () => {
  it("preselects the installed active ones, never a write one, and lists the missing", () => {
    expect(matchTemplateConnectors(template("sales"), SKILLS)).toEqual({ skillIds: ["gmail", "playwright"], missing: ["SearXNG"] });
    expect(matchTemplateConnectors(template("developer"), SKILLS)).toEqual({ skillIds: ["github", "c7", "playwright"], missing: [] });
  });

  it("takes the read-only Obsidian skill", () => {
    expect(matchTemplateConnectors(template("assistant"), SKILLS)).toEqual({ skillIds: ["gmail", "obsidian-read"], missing: ["SearXNG"] });
    expect(matchTemplateConnectors(template("assistant"), SKILLS.filter((item) => item.id !== "obsidian-read")).missing).toContain("Obsidian");
  });

  it("treats a write-only match as not installed and ignores non-mcp skills", () => {
    const result = matchTemplateConnectors(template("hr"), [SKILLS[0], skill("gmail-prompt", "Gmail", { type: "prompt" as never })]);
    expect(result).toEqual({ skillIds: [], missing: ["Gmail", "Playwright", "SearXNG"] });
  });
});

describe("ids and models", () => {
  it("folds Turkish letters into the slug", () => {
    expect(slugifyBotId("Satış Elemanı İK")).toBe("satis-elemani-ik");
    expect(slugifyBotId("  Çağrı Öğü Şüğl  ")).toBe("cagri-ogu-sugl");
    expect(slugifyBotId("???")).toBe("");
  });

  it("adds -2, -3 for a taken id", () => {
    expect(uniqueBotId("satis-elemani", [])).toBe("satis-elemani");
    expect(uniqueBotId("satis-elemani", ["satis-elemani"])).toBe("satis-elemani-2");
    expect(uniqueBotId("satis-elemani", ["satis-elemani", "Satis-Elemani-2"])).toBe("satis-elemani-3");
    expect(uniqueBotId("", ["x"])).toBe("");
  });

  it("prefills the newest opus only for an empty, untouched model field", () => {
    const sales = template("sales");
    expect(modelToPrefill(sales, "", false, MODELS)).toBe("claude-opus-5-5");
    expect(modelToPrefill(sales, "claude-sonnet-5-5", false, MODELS)).toBeNull();
    expect(modelToPrefill(sales, "", true, MODELS)).toBeNull();
    expect(modelToPrefill(sales, "", false, [{ id: "claude-sonnet-5-5" }])).toBeNull();
  });
});

let root: Root, container: HTMLDivElement;
const field = (label: string) => document.getElementById(Array.from(container.querySelectorAll("label")).find((item) => item.textContent?.startsWith(label))!.htmlFor) as HTMLInputElement;
async function type(input: HTMLInputElement, value: string) {
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, value);
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
}
async function mount(editor: Parameters<typeof AgentEditorPage>[0]["editor"]) {
  await act(async () => { root.render(<AgentEditorPage editor={editor} onDirtyChange={mocks.onDirtyChange} onNavigateToList={mocks.onNavigateToList} />); });
  await act(async () => { await Promise.resolve(); });
}
const stepButton = (label: string) => Array.from(container.querySelectorAll<HTMLButtonElement>('nav[aria-label="Bot oluşturma adımları"] button')).find((button) => button.textContent?.endsWith(label))!;
const goTo = async (label: string) => act(async () => { stepButton(label).click(); });
const current = () => container.querySelector('[aria-current="step"]')?.textContent?.replace(/^\d/, "");
async function save() {
  // A new bot is created from its last step only.
  if (container.querySelector('[aria-current="step"]')) await goTo("Özet");
  await act(async () => { container.querySelector<HTMLFormElement>("#agent-editor-form")!.requestSubmit(); await Promise.resolve(); await Promise.resolve(); });
}
const posted = () => mocks.apiJson.mock.calls.find((call) => call[1] === "POST" && call[2] === "/agents")?.[3] as Record<string, unknown>;

beforeEach(() => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  mocks.apiJson.mockReset().mockImplementation(async (_s: string, method: string, path: string, body?: Record<string, unknown>) => ({
    skill_ids: [], extra_args: [], delegation_allowed_agents: [], ...(method === "PUT" ? { id: decodeURIComponent(path.split("/")[2]) } : {}), ...body,
  }));
  mocks.invoke.mockReset().mockImplementation(async (command: string) => command === "avatar_library_list" ? [] : null);
  mocks.onDirtyChange.mockReset();
  mocks.refresh.mockReset().mockResolvedValue(true);
  mocks.agents = [];
  mocks.skills = SKILLS;
  mocks.models = MODELS;
  mocks.catalogState = "ready";
  mocks.agentsStatus = "ready";
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
});
afterEach(async () => { await act(async () => root.unmount()); document.body.innerHTML = ""; });

describe("editor in create mode", () => {
  it("fills a template, preselects connectors, notes the missing ones and prefills the newest opus", async () => {
    await mount({ mode: "create", template: "sales" });
    expect(field("Ad").value).toBe("Satış elemanı");
    expect(field("ID").value).toBe("satis-elemani");
    expect(container.querySelector("[data-template-missing]")).toBeNull();
    await goTo("Bağlantılar");
    expect(container.querySelector("[data-template-missing]")?.textContent).toBe("Bu bot şunlarla daha iyi çalışır: SearXNG. Özelleştir sayfasındaki Mağaza'dan ekleyebilirsin.");
    expect(container.textContent).toContain("Botlar");
    expect(mocks.onDirtyChange).not.toHaveBeenLastCalledWith(true);
    await save();
    expect(posted()).toMatchObject({ id: "satis-elemani", name: "Satış elemanı", brand: "claude", model: "claude-opus-5-5", approval_mode: "ask" });
    const assigned = mocks.apiJson.mock.calls.filter((call) => call[1] === "POST" && String(call[2]).includes("/skills/")).map((call) => call[2]);
    expect(assigned).toEqual(["/agents/satis-elemani/skills/gmail", "/agents/satis-elemani/skills/playwright"]);
  });

  it("saves nothing until the user saves", async () => {
    await mount({ mode: "create", template: "developer" });
    expect(mocks.apiJson.mock.calls.filter((call) => call[1] !== "GET")).toHaveLength(0);
  });

  it("adds -2 when the template's id is taken", async () => {
    mocks.agents = [{ id: "satis-elemani", name: "Satış elemanı", skill_ids: [] }];
    await mount({ mode: "create", template: "sales" });
    expect(field("ID").value).toBe("satis-elemani-2");
  });

  it("waits for the bot list before it offers a form, and can retry a failed list", async () => {
    mocks.agentsStatus = "loading";
    await mount({ mode: "create" });
    expect(container.querySelector("form")).toBeNull();
    mocks.agentsStatus = "error";
    await mount({ mode: "create" });
    expect(container.querySelector("form")).toBeNull();
    await act(async () => { Array.from(container.querySelectorAll("button")).find((button) => button.textContent === "Tekrar dene")!.click(); });
    expect(mocks.refresh).toHaveBeenCalled();
    mocks.agents = [{ id: "satis", name: "x", skill_ids: [] }];
    mocks.agentsStatus = "ready";
    await mount({ mode: "create" });
    await type(field("Ad"), "Satış");
    expect(field("ID").value).toBe("satis-2");
    mocks.agentsStatus = "error";
    await mount({ mode: "create" });
    expect(field("Ad").value).toBe("Satış");
  });

  it("lets the id follow the name until the id is edited by hand", async () => {
    await mount({ mode: "create" });
    await type(field("Ad"), "Çağrı Merkezi");
    expect(field("ID").value).toBe("cagri-merkezi");
    await type(field("Ad"), "Çağrı Merkezi 2");
    expect(field("ID").value).toBe("cagri-merkezi-2");
    await type(field("ID"), "kendi-id");
    await type(field("Ad"), "Başka Ad");
    expect(field("ID").value).toBe("kendi-id");
  });

  it("keeps a unique id while following the name", async () => {
    mocks.agents = [{ id: "satis", name: "x", skill_ids: [] }];
    await mount({ mode: "create" });
    await type(field("Ad"), "Satış");
    expect(field("ID").value).toBe("satis-2");
  });

  it("does not overwrite a model the user picked", async () => {
    await mount({ mode: "create", template: "hr" });
    const select = Array.from(container.querySelectorAll("select")).find((item) => item.textContent?.includes("Hesabın varsayılan modeli"));
    expect(select).toBeUndefined();
    await goTo("Model");
    const model = Array.from(container.querySelectorAll("select")).find((item) => item.textContent?.includes("Hesabın varsayılan modeli"))!;
    expect(model.value).toBe("claude-opus-5-5");
    expect(Array.from(model.querySelectorAll("optgroup")).map((group) => group.label)).toEqual(["En güncel", "Diğer modeller"]);
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, "value")!.set!.call(model, "claude-sonnet-5-5");
      model.dispatchEvent(new Event("change", { bubbles: true }));
    });
    mocks.models = [...MODELS];
    await mount({ mode: "create", template: "hr" });
    await save();
    expect(posted()).toMatchObject({ model: "claude-sonnet-5-5" });
  });

  it("leaves the model empty when the catalog has no opus", async () => {
    mocks.models = [{ id: "claude-sonnet-5-5", label: "Sonnet 5.5" }];
    await mount({ mode: "create", template: "assistant" });
    await save();
    expect(posted()).toMatchObject({ model: "" });
  });
});

describe("step by step", () => {
  const next = async () => act(async () => { container.querySelector<HTMLFormElement>("#agent-editor-form")!.requestSubmit(); await Promise.resolve(); });
  const press = async (text: string) => act(async () => { Array.from(container.querySelectorAll("button")).find((button) => button.textContent === text)!.click(); await Promise.resolve(); });

  it("walks through every step and creates the bot only on the last one", async () => {
    await mount({ mode: "create", template: "sales" });
    for (const label of ["Kimlik", "Görünüm", "Model", "Bağlantılar", "İzinler"]) {
      expect(current()).toBe(label);
      expect(Array.from(container.querySelectorAll("button")).some((button) => button.textContent === "Botu oluştur")).toBe(false);
      await next();
    }
    expect(current()).toBe("Özet");
    expect(mocks.apiJson.mock.calls.filter((call) => call[1] !== "GET")).toHaveLength(0);
    expect(container.querySelector("[data-create-summary]")?.textContent).toContain("Satış elemanı");
    await press("Geri");
    expect(current()).toBe("İzinler");
    await next();
    await next();
    expect(posted()).toMatchObject({ id: "satis-elemani" });
  });

  it("does not go past a step that misses something, also when a later step is pressed", async () => {
    await mount({ mode: "create" });
    await next();
    expect(current()).toBe("Kimlik");
    expect(container.querySelector('[role="alert"]')?.textContent).toBe("Bir ad yaz.");
    await type(field("Ad"), "Ayşe");
    await goTo("Özet");
    expect(current()).toBe("Kimlik");
    expect(container.querySelector('[role="alert"]')?.textContent).toBe("Botun ne yapacağını yaz.");
  });

  it("opens the folded settings when the missing field is in there", async () => {
    await mount({ mode: "create", template: "sales" });
    await type(field("Ad"), "!!!");
    expect(field("ID").value).toBe("");
    await next();
    await act(async () => { await new Promise((done) => requestAnimationFrame(done)); });
    expect(container.querySelector('[role="alert"]')?.textContent).toBe("Bir ID yaz.");
    expect(field("ID").closest("details")!.open).toBe(true);
  });

  it("opens the step of the line pressed in the summary", async () => {
    await mount({ mode: "create", template: "sales" });
    await goTo("Özet");
    await act(async () => { Array.from(container.querySelectorAll<HTMLButtonElement>("[data-create-summary] button")).find((row) => row.textContent?.startsWith("Dosya erişimi"))!.click(); });
    expect(current()).toBe("İzinler");
  });

  it("becomes an edit once the bot exists, so a retry does not create it twice", async () => {
    mocks.apiJson.mockImplementation(async (_s: string, method: string, path: string, body?: Record<string, unknown>) => {
      if (path.includes("/skills/")) throw new Error("bağlanamadı");
      return { skill_ids: [], extra_args: [], delegation_allowed_agents: [], ...(method === "PUT" ? { id: "satis-elemani" } : {}), ...body };
    });
    await mount({ mode: "create", template: "sales" });
    await save();
    expect(container.querySelector('[aria-current="step"]')).toBeNull();
    expect(container.querySelector('[role="tab"][aria-selected="true"]')?.textContent).toBe("Bağlantılar ve beceriler");
    expect(container.querySelector('[role="alert"]')?.textContent).toContain("beceri atamaları tamamlanmadı");
    await press("Kaydet");
    expect(mocks.apiJson.mock.calls.filter((call) => call[1] === "POST" && call[2] === "/agents")).toHaveLength(1);
    expect(mocks.apiJson.mock.calls.some((call) => call[1] === "PUT")).toBe(true);
  });

  it("stays on the summary with the reason when creating fails", async () => {
    mocks.apiJson.mockRejectedValue(new Error("sunucu yok"));
    await mount({ mode: "create", template: "sales" });
    await save();
    expect(current()).toBe("Özet");
    expect(container.querySelector('[role="alert"]')?.textContent).toBe("sunucu yok");
  });
});

describe("editor opened from the short form or a profile", () => {
  const detailed = { id: "satis-elemani", name: "Ayşe", persona: "Özel persona", task: "Yalnız teklif yaz.", skillIds: ["playwright"] };

  it("carries what the short form collected, starts dirty, and does not bring back an unchecked template app", async () => {
    await mount({ mode: "create", template: "sales", detailed });
    expect(field("Ad").value).toBe("Ayşe");
    expect(field("ID").value).toBe("satis-elemani");
    expect(mocks.onDirtyChange).toHaveBeenLastCalledWith(true);
    await save();
    expect(posted()).toMatchObject({ id: "satis-elemani", name: "Ayşe", persona: "Özel persona", task: "Yalnız teklif yaz.", approval_mode: "ask", model: "claude-opus-5-5" });
    expect(mocks.apiJson.mock.calls.filter((call) => call[1] === "POST" && String(call[2]).includes("/skills/")).map((call) => call[2]))
      .toEqual(["/agents/satis-elemani/skills/playwright"]);
    expect(mocks.onNavigateToList).toHaveBeenLastCalledWith({ saved: true, id: "satis-elemani" });
  });

  it("keeps the template's id when the name is edited afterwards", async () => {
    await mount({ mode: "create", template: "sales", detailed });
    await type(field("Ad"), "Başka");
    expect(field("ID").value).toBe("satis-elemani");
  });

  it("carries a blank bot and lets its id keep following the name", async () => {
    await mount({ mode: "create", detailed: { id: "yeni", name: "Yeni", persona: "P", task: "T", skillIds: [] } });
    expect(field("Ad").value).toBe("Yeni");
    await type(field("Ad"), "Daha Yeni");
    expect(field("ID").value).toBe("daha-yeni");
  });

  it("reports how it was left: Vazgeç goes where it came from, the breadcrumb to the list", async () => {
    mocks.agents = [{ id: "coder", name: "Coder", persona: "p", task: "t", brand: "claude", skill_ids: [], extra_args: [], delegation_allowed_agents: [], disabled: false }];
    await mount({ mode: "edit", id: "coder", from: "profile" });
    const press = async (text: string) => act(async () => { Array.from(container.querySelectorAll("button")).find((button) => button.textContent === text)!.click(); await Promise.resolve(); });
    await press("Vazgeç");
    expect(mocks.onNavigateToList).toHaveBeenLastCalledWith(undefined);
    await press("Botlar");
    expect(mocks.onNavigateToList).toHaveBeenLastCalledWith({ toList: true });
    await save();
    expect(mocks.onNavigateToList).toHaveBeenLastCalledWith({ saved: true, id: "coder" });
  });
});
