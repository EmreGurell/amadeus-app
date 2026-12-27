import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { BotProfilePage } from "@/components/app/customize/bot-profile-page";
import { CustomizePage } from "@/components/app/customize/customize-page";
import type { AdminAgent } from "@/hooks/use-agents-admin";
import type { DashboardSkill } from "@/lib/api";

const mocks = vi.hoisted(() => ({
  agents: [] as unknown[], skills: [] as unknown[], status: "ready", setDisabled: vi.fn(), refresh: vi.fn(),
}));
vi.mock("@/hooks/use-agents-admin", () => ({
  useAgentsAdmin: () => ({ agents: mocks.agents, status: mocks.status, setDisabled: mocks.setDisabled, remove: vi.fn(), refresh: mocks.refresh }),
}));
vi.mock("@/hooks/use-skills", () => ({ useSkills: () => ({ skills: mocks.skills, status: "ready", refresh: vi.fn() }) }));
vi.mock("@/components/app/agent-avatar", () => ({ AgentAvatar: ({ size }: { size: number }) => <span data-avatar={size}>avatar</span> }));
vi.mock("@/components/app/customize/agent-editor-page", () => ({ AgentEditorPage: () => <div data-editor="" /> }));
vi.mock("@/components/app/customize/bot-create-form", () => ({ BotCreateForm: () => <div data-create-form="" /> }));

const bot = (id: string, over: Partial<AdminAgent> = {}) => ({
  id, name: id.toUpperCase(), persona: "Kendi işini yapar. İkinci cümle.", brand: "claude", disabled: false, model: null, skill_ids: [],
  approval_mode: "ask", delegation_enabled: false, delegation_allowed_agents: [], memory_isolated: false, memory_write_policy: null, ...over,
}) as unknown as AdminAgent;
const skill = (id: string, name: string, over: Partial<DashboardSkill> = {}) => ({
  id, name, description: "Teknik açıklama. Ikinci.", type: "mcp", active: true, connection: null, ...over,
}) as unknown as DashboardSkill;

let root: Root, container: HTMLDivElement, onList: ReturnType<typeof vi.fn>, onSettings: ReturnType<typeof vi.fn>, onTalk: ReturnType<typeof vi.fn>;
const button = (text: string) => Array.from(container.querySelectorAll("button")).find((item) => item.textContent === text)!;
const section = (title: string) => container.querySelector<HTMLElement>(`section[aria-label="${title}"]`);
async function click(el: Element | null) { await act(async () => { (el as HTMLElement).click(); await Promise.resolve(); }); }
async function mount(id: string) {
  await act(async () => { root.render(<BotProfilePage id={id} onList={onList} onSettings={onSettings} onTalk={onTalk} />); });
}

beforeEach(() => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  mocks.agents = [];
  mocks.skills = [];
  mocks.status = "ready";
  mocks.setDisabled.mockReset().mockResolvedValue(undefined);
  mocks.refresh.mockReset().mockResolvedValue(true);
  onList = vi.fn(); onSettings = vi.fn(); onTalk = vi.fn();
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
});
afterEach(async () => { await act(async () => root.unmount()); document.body.innerHTML = ""; });

describe("bot profile", () => {
  it("shows a large portrait, the Turkish title, the role line, the summary and a Botlar / title breadcrumb", async () => {
    mocks.agents = [bot("coder", { name: "Kod Ustası" })];
    await mount("coder");
    expect(container.querySelector("[data-avatar]")?.getAttribute("data-avatar")).toBe("160");
    expect(container.querySelector("h1")?.textContent).toBe("Yazılımcı");
    expect(container.textContent).toContain("Kod Ustası");
    expect(container.textContent).toContain("İstediğin özelliği yazar, hataları bulup düzeltir.");
    const crumbs = container.querySelector('[aria-label="Konum"]')!;
    expect(crumbs.textContent).toBe("Botlar/Yazılımcı");
    await click(button("Botlar"));
    expect(onList).toHaveBeenCalledTimes(1);
  });

  it("titles a template bot by its stored name with the role under it", async () => {
    mocks.agents = [bot("satis-elemani", { name: "Ayşe" })];
    await mount("satis-elemani");
    expect(container.querySelector("h1")?.textContent).toBe("Ayşe");
    expect(container.textContent).toContain("Satış elemanı");
    expect(container.querySelector('[aria-label="Konum"]')?.textContent).toBe("Botlar/Ayşe");
  });

  it("has Konuş as the primary action and Ayarlar as the secondary one", async () => {
    mocks.agents = [bot("coder")];
    await mount("coder");
    const talk = button("Konuş"), settings = button("Ayarlar");
    expect(talk.className).toContain("customize-primary");
    expect(settings.className).not.toContain("customize-primary");
    await click(talk);
    expect(onTalk).toHaveBeenCalledWith("coder");
    await click(settings);
    expect(onSettings).toHaveBeenCalledWith("coder");
  });

  it("lists example requests that start a chat with that text", async () => {
    mocks.agents = [bot("researcher")];
    await mount("researcher");
    const prompts = Array.from(section("Ne isteyebilirsin?")!.querySelectorAll("button"));
    expect(prompts.map((item) => item.textContent)).toEqual([
      "Şu konuyu araştır ve bulduklarını kaynaklarıyla özetle.",
      "Rakiplerin bu konuda ne yaptığına bak.",
      "Bu iki seçeneği karşılaştıran kısa bir rapor hazırla.",
    ]);
    await click(prompts[2]);
    expect(onTalk).toHaveBeenLastCalledWith("researcher", "Bu iki seçeneği karşılaştıran kısa bir rapor hazırla.");
  });

  it("hides the examples for a custom bot", async () => {
    mocks.agents = [bot("my-bot", { name: "Muhasebeci" })];
    await mount("my-bot");
    expect(section("Ne isteyebilirsin?")).toBeNull();
    expect(section("Nasıl davranır")).not.toBeNull();
  });

  it("leaves out mail requests while the bot has no mail app", async () => {
    mocks.skills = [skill("gmail", "Gmail")];
    mocks.agents = [bot("satis-elemani")];
    await mount("satis-elemani");
    expect(section("Ne isteyebilirsin?")!.textContent).not.toContain("e-posta");
    mocks.agents = [bot("satis-elemani", { skill_ids: ["gmail"] })];
    await mount("satis-elemani");
    expect(section("Ne isteyebilirsin?")!.textContent).toContain("e-posta");
  });

  it("shows each reachable app with its logo, name and a short plain description, or how to add one", async () => {
    mocks.skills = [skill("gmail", "Gmail"), skill("off", "Penpot", { active: false }), skill("plain", "Beceri", { type: "prompt" as never })];
    mocks.agents = [bot("coder", { skill_ids: ["gmail", "off", "plain"] }), bot("qa")];
    await mount("coder");
    const items = Array.from(section("Ulaşabildiği uygulamalar")!.querySelectorAll("li"));
    expect(items).toHaveLength(2);
    expect(items[0].textContent).toContain("Gmail");
    expect(items[0].textContent).toContain("Maillerini okur, yanıtlar, yeni mail yazar (dosya ekleyebilir) ve çöp kutusuna taşır.");
    expect(items[0].querySelector("svg")).not.toBeNull();
    expect(items[1].textContent).toContain("Penpot");
    expect(items[1].textContent).toContain("Bu uygulama kapalı.");
    await mount("qa");
    expect(section("Ulaşabildiği uygulamalar")!.textContent).toContain("Henüz hiçbir uygulamaya ulaşamıyor.");
    expect([...section("Ulaşabildiği uygulamalar")!.querySelectorAll("button")].map((button) => button.textContent)).toEqual(["Uygulama seç"]);
  });

  it("describes how the bot behaves from its real settings", async () => {
    mocks.agents = [
      bot("coder", { model: "claude-opus-5-5", delegation_enabled: true, delegation_allowed_agents: ["qa"] }),
      bot("qa", { name: "Test uzmanı" }),
    ];
    await mount("coder");
    const text = section("Nasıl davranır")!.textContent!;
    expect(text).toContain("Bir şeyi değiştirmeden ya da göndermeden önce sana sorar. Kalıcı izin verdiğin işleri sormadan yapar.");
    expect(text).toContain("Model: Opus 5.5.");
    expect(text).toContain("Gerekirse şu botlara iş verebilir: Test uzmanı.");
    expect(section("Nasıl davranır")!.querySelector('[role="alert"]')).toBeNull();
  });

  it("warns that a full_auto bot acts without asking", async () => {
    mocks.agents = [bot("coder", { approval_mode: "full_auto" })];
    await mount("coder");
    const warning = section("Nasıl davranır")!.querySelector('[role="alert"]')!;
    expect(warning.textContent).toContain("Çoğu işi sormadan yapar");
    expect(section("Nasıl davranır")!.textContent).not.toContain("önce sana sorar");
  });

  it("shows a switched-off bot as Kapalı with Aç instead of Konuş", async () => {
    mocks.agents = [bot("coder", { disabled: true })];
    await mount("coder");
    expect(container.textContent).toContain("Kapalı");
    expect(Array.from(container.querySelectorAll("button")).some((item) => item.textContent === "Konuş")).toBe(false);
    expect(section("Ne isteyebilirsin?")).toBeNull();
    await click(button("Aç"));
    expect(mocks.setDisabled).toHaveBeenCalledWith(expect.objectContaining({ id: "coder" }), false);
  });

  it("says so when the bot is gone or the list failed", async () => {
    await mount("nobody");
    expect(container.textContent).toContain("Bot bulunamadı.");
    await click(button("Botlar listesine dön"));
    expect(onList).toHaveBeenCalled();
    mocks.status = "error";
    await mount("nobody");
    await click(button("Tekrar dene"));
    expect(mocks.refresh).toHaveBeenCalled();
  });

  it("keeps every action a button of its own, none inside another", async () => {
    mocks.agents = [bot("researcher")];
    await mount("researcher");
    for (const item of container.querySelectorAll("button")) expect(item.querySelector("button")).toBeNull();
  });
});

describe("customize page routes", () => {
  async function render(editor: Parameters<typeof CustomizePage>[0]["editor"], handlers: Partial<Parameters<typeof CustomizePage>[0]> = {}) {
    await act(async () => {
      root.render(<CustomizePage editor={editor} onAgentDirtyChange={vi.fn()} onAgentLeave={vi.fn()} onAgentRoute={vi.fn()} onTabChange={vi.fn()} onTalk={onTalk} tab="agents" {...handlers} />);
    });
  }

  it("opens the profile, the short form and the editor from their routes", async () => {
    mocks.agents = [bot("coder")];
    await render({ mode: "profile", id: "coder" });
    expect(container.querySelector("[data-bot-profile]")).not.toBeNull();
    await render({ mode: "create", template: "sales" });
    expect(container.querySelector("[data-create-form]")).not.toBeNull();
    await render({ mode: "create", template: "sales", detailed: { id: "x", name: "x", persona: "p", task: "t", skillIds: [] } });
    expect(container.querySelector("[data-editor]")).not.toBeNull();
    await render({ mode: "edit", id: "coder", from: "profile" });
    expect(container.querySelector("[data-editor]")).not.toBeNull();
    await render(undefined);
    expect(container.querySelector("[data-bot-card]")).not.toBeNull();
  });

  it("sends the profile's Ayarlar to the editor with a way back, and its Botlar to the list", async () => {
    mocks.agents = [bot("coder")];
    const onAgentRoute = vi.fn(), onAgentLeave = vi.fn();
    await render({ mode: "profile", id: "coder" }, { onAgentRoute, onAgentLeave });
    await click(button("Ayarlar"));
    expect(onAgentRoute).toHaveBeenCalledWith({ mode: "edit", id: "coder", from: "profile" });
    await click(button("Botlar"));
    expect(onAgentLeave).toHaveBeenCalledWith({ toList: true });
  });

  it("opens a card's profile and starts a chat from the list", async () => {
    mocks.agents = [bot("coder")];
    const onAgentRoute = vi.fn();
    await render(undefined, { onAgentRoute });
    await click(container.querySelector("[data-bot-card]"));
    expect(onAgentRoute).toHaveBeenCalledWith({ mode: "profile", id: "coder" });
    await click(button("Konuş"));
    expect(onTalk).toHaveBeenCalledWith("coder");
  });
});
