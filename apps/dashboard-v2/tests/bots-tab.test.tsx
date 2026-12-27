import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { AgentsTab } from "@/components/app/customize/agents-tab";
import type { AdminAgent } from "@/hooks/use-agents-admin";
import type { DashboardSkill } from "@/lib/api";

const mocks = vi.hoisted(() => ({
  agents: [] as unknown[],
  skills: [] as unknown[],
  setDisabled: vi.fn(),
  remove: vi.fn(),
}));
vi.mock("@/hooks/use-agents-admin", () => ({
  useAgentsAdmin: () => ({ agents: mocks.agents, status: "ready", setDisabled: mocks.setDisabled, remove: mocks.remove, refresh: vi.fn() }),
}));
vi.mock("@/hooks/use-skills", () => ({ useSkills: () => ({ skills: mocks.skills, status: "ready" }) }));
vi.mock("@/components/app/agent-avatar", () => ({ AgentAvatar: ({ size }: { size: number }) => <span data-avatar={size}>avatar</span> }));

const bot = (id: string, over: Partial<AdminAgent> = {}) => ({
  id, name: id.toUpperCase(), persona: "Kendi işini yapar. İkinci cümle.", brand: "claude", disabled: false, model: null, skill_ids: [], ...over,
}) as unknown as AdminAgent;
const skill = (id: string, name: string, type = "mcp") => ({ id, name, type, active: true, connection: null }) as unknown as DashboardSkill;

let root: Root, container: HTMLDivElement, onOpen: ReturnType<typeof vi.fn>, onTalk: ReturnType<typeof vi.fn>;
const card = (id: string) => container.querySelector<HTMLElement>(`[data-bot-card="${id}"]`)!;
const group = (id: string) => container.querySelector<HTMLElement>(`[data-bot-group="${id}"]`);
const byLabel = (label: string) => container.querySelector<HTMLElement>(`[aria-label="${label}"]`)!;
const buttonIn = (el: Element, text: string) => Array.from(el.querySelectorAll("button")).find((button) => button.textContent === text)!;
async function click(el: Element | null) { await act(async () => { (el as HTMLElement).click(); await Promise.resolve(); await Promise.resolve(); }); }
async function mount(query = "") {
  await act(async () => { root.render(<AgentsTab onOpenAgent={onOpen as never} onTalk={onTalk as never} query={query} />); });
}
async function openMenu(label: string) {
  const trigger = byLabel(label);
  await act(async () => {
    trigger.dispatchEvent(new MouseEvent("pointerdown", { bubbles: true, button: 0 }));
    trigger.dispatchEvent(new MouseEvent("pointerup", { bubbles: true, button: 0 }));
    trigger.dispatchEvent(new MouseEvent("click", { bubbles: true, button: 0 }));
  });
}
const menuItems = () => Array.from(document.querySelectorAll<HTMLElement>('[role="menuitem"]'));

beforeEach(() => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  mocks.setDisabled.mockReset().mockResolvedValue(undefined);
  mocks.remove.mockReset().mockResolvedValue(undefined);
  mocks.agents = [];
  mocks.skills = [];
  onOpen = vi.fn();
  onTalk = vi.fn();
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
});
afterEach(async () => { await act(async () => root.unmount()); document.body.innerHTML = ""; });

describe("Botlar tab sections", () => {
  it("shows every bot as a card inside the Botlar section", async () => {
    mocks.agents = ["a", "b", "c", "d", "e"].map((id) => bot(id));
    await mount();
    expect(container.querySelectorAll("[data-bot-card]")).toHaveLength(5);
    expect(container.textContent).not.toContain("daha göster");
    expect(container.querySelector("section")?.getAttribute("aria-label")).toBe("Tüm botlar");
  });

  it("groups bots with a heading and one muted line each, built-ins in their fixed order", async () => {
    mocks.agents = [bot("qa"), bot("researcher"), bot("my-bot"), bot("coder"), bot("amadeus"), bot("satis-elemani"), bot("architect"), bot("influencer")];
    await mount();
    const order = (id: string) => Array.from(group(id)!.querySelectorAll("[data-bot-card]")).map((el) => el.getAttribute("data-bot-card"));
    expect(order("software")).toEqual(["amadeus", "architect", "coder", "qa"]);
    expect(order("daily")).toEqual(["researcher", "influencer"]);
    expect(order("mine")).toEqual(["my-bot", "satis-elemani"]);
    expect(Array.from(container.querySelectorAll("[data-bot-group] h3")).map((el) => el.textContent)).toEqual(["Senin botların", "Günlük işler", "Yazılım ekibi"]);
    for (const id of ["mine", "daily", "software"]) {
      expect(group(id)!.querySelector("h3 + p")?.className).toContain("text-muted-foreground");
      expect(group(id)!.querySelector("h3 + p")?.textContent?.length).toBeGreaterThan(10);
    }
  });

  it("does not show an empty section, except Senin botların with an inviting tile", async () => {
    mocks.agents = [bot("coder")];
    await mount();
    expect(group("daily")).toBeNull();
    expect(group("software")).not.toBeNull();
    const tile = buttonIn(group("mine")!, "İlk botunu ekle" + "Hazır bir rolle başla ya da boş bir bot oluştur.");
    expect(tile.className).toContain("border-dashed");
    await click(tile);
    expect(document.querySelector('[role="dialog"]')?.textContent).toContain("Bot ekle");
  });

  it("shows the tile and nothing else when there are no bots, and hides an empty own section while searching", async () => {
    await mount();
    expect(container.querySelectorAll("[data-bot-group]")).toHaveLength(1);
    expect(container.textContent).toContain("İlk botunu ekle");
    mocks.agents = [bot("coder")];
    await mount("yazılımcı");
    expect(group("mine")).toBeNull();
    expect(container.querySelectorAll("[data-bot-card]")).toHaveLength(1);
    await mount("hiçbir şey");
    expect(container.textContent).toContain("Sonuç yok");
  });
});

describe("Botlar card", () => {
  it("titles a built-in bot by its Turkish role and hides a name that only repeats it or the id", async () => {
    mocks.agents = [bot("coder"), bot("architect", { name: "ARCHİTECT" }), bot("reviewer", { name: "Kod Gözcüsü" })];
    await mount();
    expect(card("coder").querySelector("button")?.textContent).toBe("Yazılımcı");
    expect(card("coder").textContent).not.toContain("CODER");
    expect(card("architect").querySelector("button")?.textContent).toBe("Yazılım mimarı");
    expect(card("architect").textContent).not.toContain("ARCH");
    expect(card("reviewer").textContent).toContain("Kod denetçisi");
    expect(card("reviewer").textContent).toContain("Kod Gözcüsü");
    expect(card("coder").textContent).toContain("İstediğin özelliği yazar");
  });

  it("titles a template or custom bot by its stored name with the role below", async () => {
    mocks.agents = [bot("my-bot", { name: "Muhasebeci" }), bot("satis-elemani-2", { name: "Ayşe" })];
    await mount();
    expect(card("my-bot").querySelector("button")?.textContent).toBe("Muhasebeci");
    expect(card("my-bot").textContent).toContain("Özel bot");
    expect(card("my-bot").textContent).toContain("Kendi işini yapar.");
    expect(card("my-bot").textContent).not.toContain("İkinci cümle");
    expect(card("satis-elemani-2").querySelector("button")?.textContent).toBe("Ayşe");
    expect(card("satis-elemani-2").textContent).toContain("Satış elemanı");
  });

  it("shows a 64px portrait and no model name", async () => {
    mocks.agents = [bot("coder", { model: "claude-opus-5-5" })];
    await mount();
    expect(card("coder").querySelector("[data-avatar]")?.getAttribute("data-avatar")).toBe("64");
    expect(card("coder").textContent).not.toContain("Opus");
    expect(card("coder").textContent).not.toContain("Varsayılan model");
  });

  it("lists only mcp skills as connected apps, five at most, then +N", async () => {
    const names = ["GitHub", "Gmail", "Figma", "Playwright", "Context7", "Penpot"];
    mocks.skills = [...names.map((name, index) => skill(`s${index}`, name)), skill("plain", "Beceri", "prompt")];
    mocks.agents = [bot("coder", { skill_ids: [...names.map((_, index) => `s${index}`), "plain"] }), bot("qa", { skill_ids: ["plain"] }), bot("devops", { skill_ids: ["s0"] })];
    await mount();
    expect(Array.from(card("coder").querySelectorAll('[role="img"]')).map((el) => el.getAttribute("aria-label"))).toEqual(["GitHub", "Gmail", "Figma", "Tarayıcı", "Context7"]);
    expect(card("coder").textContent).toContain("+1");
    expect(card("qa").textContent).toContain("Bağlı uygulama yok");
    expect(card("devops").querySelectorAll('[role="img"]')).toHaveLength(1);
    expect(card("devops").textContent).not.toContain("+");
  });

  it("opens the profile on a card click; Konuş talks to that bot and opens nothing else", async () => {
    mocks.agents = [bot("coder"), bot("qa")];
    await mount();
    await click(buttonIn(card("qa"), "Konuş"));
    expect(onTalk).toHaveBeenCalledTimes(1);
    expect(onTalk).toHaveBeenLastCalledWith("qa");
    expect(onOpen).not.toHaveBeenCalled();
    await click(card("coder"));
    expect(onOpen).toHaveBeenCalledTimes(1);
    expect(onOpen).toHaveBeenLastCalledWith({ mode: "profile", id: "coder" });
  });

  it("has no switch; the menu offers Konuş, Ayarlar, Kapat and Sil without opening the profile", async () => {
    mocks.agents = [bot("coder")];
    await mount();
    expect(card("coder").querySelector('[role="switch"]')).toBeNull();
    await openMenu("Yazılımcı menüsü");
    expect(menuItems().map((item) => item.textContent)).toEqual(["Konuş", "Ayarlar", "Kapat", "Sil"]);
    expect(onOpen).not.toHaveBeenCalled();
    await click(menuItems().find((item) => item.textContent === "Ayarlar")!);
    expect(onOpen).toHaveBeenCalledTimes(1);
    expect(onOpen).toHaveBeenLastCalledWith({ mode: "edit", id: "coder" });
    await openMenu("Yazılımcı menüsü");
    await click(menuItems().find((item) => item.textContent === "Konuş")!);
    expect(onTalk).toHaveBeenLastCalledWith("coder");
    await openMenu("Yazılımcı menüsü");
    await click(menuItems().find((item) => item.textContent === "Kapat")!);
    expect(mocks.setDisabled).toHaveBeenCalledWith(expect.objectContaining({ id: "coder" }), true);
  });

  it("dims a switched-off bot, badges it Kapalı and offers Aç instead of Konuş", async () => {
    mocks.agents = [bot("coder", { disabled: true })];
    await mount();
    expect(card("coder").hasAttribute("data-bot-off")).toBe(true);
    expect(card("coder").textContent).toContain("Kapalı");
    expect(card("coder").querySelector(".opacity-50, .opacity-60")).not.toBeNull();
    expect(Array.from(card("coder").querySelectorAll("button")).some((button) => button.textContent === "Konuş")).toBe(false);
    await click(buttonIn(card("coder"), "Aç"));
    expect(mocks.setDisabled).toHaveBeenCalledWith(expect.objectContaining({ id: "coder" }), false);
    expect(onTalk).not.toHaveBeenCalled();
    await openMenu("Yazılımcı menüsü");
    expect(menuItems().map((item) => item.textContent)).toEqual(["Ayarlar", "Aç", "Sil"]);
  });

  it("Sil asks first and then removes, without opening the profile", async () => {
    mocks.agents = [bot("coder")];
    await mount();
    await openMenu("Yazılımcı menüsü");
    await click(menuItems().find((item) => item.textContent === "Sil")!);
    expect(document.body.textContent).toContain("“Yazılımcı” kaldırılsın mı? Bu işlem geri alınamaz.");
    expect(mocks.remove).not.toHaveBeenCalled();
    const confirm = Array.from(document.querySelectorAll<HTMLElement>("button")).find((button) => button.textContent === "Sil" && button.closest('[role="dialog"], [role="alertdialog"]'))!;
    await click(confirm);
    expect(mocks.remove).toHaveBeenCalledWith(expect.objectContaining({ id: "coder" }));
    expect(onOpen).not.toHaveBeenCalled();
  });

  it("shows a failed toggle on the card without opening anything", async () => {
    mocks.setDisabled.mockRejectedValue(new Error("Sunucu yanıt vermedi"));
    mocks.agents = [bot("coder", { disabled: true })];
    await mount();
    await click(buttonIn(card("coder"), "Aç"));
    expect(card("coder").querySelector('[role="status"]')?.textContent).toBe("Sunucu yanıt vermedi");
    expect(onOpen).not.toHaveBeenCalled();
  });

  it("keeps cards reachable: the title and every action are buttons, none inside another", async () => {
    mocks.agents = [bot("coder")];
    await mount();
    const buttons = Array.from(card("coder").querySelectorAll("button"));
    expect(buttons.length).toBeGreaterThanOrEqual(3);
    for (const button of buttons) {
      expect(button.querySelector("button")).toBeNull();
      expect(button.parentElement?.closest("button")).toBeNull();
      expect(button.hasAttribute("tabindex") && button.getAttribute("tabindex") === "-1").toBe(false);
    }
    expect(buttons[0].className).toContain("focus-visible");
  });
});

describe("Botlar search and chooser", () => {
  it("matches the stored name, role, persona and id", async () => {
    mocks.agents = [bot("coder", { name: "Kod Ustası" }), bot("qa"), bot("zzz-id", { persona: "Fatura keser." })];
    await mount("test uzmanı");
    expect(container.querySelectorAll("[data-bot-card]")).toHaveLength(1);
    await mount("kod ustası");
    expect(card("coder")).not.toBeNull();
    await mount("fatura");
    expect(card("zzz-id")).not.toBeNull();
    await mount("ZZZ-ID");
    expect(container.querySelectorAll("[data-bot-card]")).toHaveLength(1);
    await mount("");
    expect(container.querySelectorAll("[data-bot-card]")).toHaveLength(3);
  });

  it("offers the chooser from Bot ekle with a portrait on every card", async () => {
    mocks.agents = [bot("coder"), bot("qa")];
    await mount();
    await click(Array.from(container.querySelectorAll("button")).find((button) => button.textContent === "Bot ekle")!);
    const dialog = document.querySelector('[role="dialog"]')!;
    const titles = ["Satış elemanı", "Yazılımcı", "İK uzmanı", "Kişisel asistan", "Boş bot"];
    for (const title of titles) {
      expect(Array.from(dialog.querySelectorAll("button")).some((button) => button.textContent?.includes(title))).toBe(true);
    }
    const sources = Array.from(dialog.querySelectorAll("button img")).map((img) => img.getAttribute("src") ?? "");
    expect(sources).toHaveLength(5);
    expect(sources[0]).toContain("/satis.webp");
    expect(sources[1]).toContain("/yazilimci.webp");
    expect(sources[2]).toContain("/ik.webp");
    expect(sources[3]).toContain("/asistan.webp");
    expect(sources[4]).toContain("/yildiz.webp");
    await click(Array.from(dialog.querySelectorAll("button")).find((button) => button.textContent?.includes("Satış elemanı"))!);
    expect(onOpen).toHaveBeenLastCalledWith({ mode: "create", template: "sales" });
  });

  it("Boş bot opens a plain create route", async () => {
    mocks.agents = [bot("coder")];
    await mount();
    await click(Array.from(container.querySelectorAll("button")).find((button) => button.textContent === "Bot ekle")!);
    await click(Array.from(document.querySelectorAll("button")).find((button) => button.textContent?.includes("Boş bot"))!);
    expect(onOpen).toHaveBeenLastCalledWith({ mode: "create" });
  });
});
