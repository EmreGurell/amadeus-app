import { act, createRef } from "react";
import { createRoot, type Root } from "react-dom/client";
import { ModelPickerPanel, filterPickerRows, forgetModelCatalog, initialPickerTab, matchesQuery, type ChatTarget } from "@/components/app/model-picker";
import type { AccountStatus, Agent, ModelCatalogResponse, Provider } from "@/lib/api";

const mocks = vi.hoisted(() => ({ apiJson: vi.fn() }));
vi.mock("@/lib/api", () => ({
  apiJson: mocks.apiJson,
  onBackendReady: vi.fn(async () => () => {}),
  ApiError: class ApiError extends Error { status = 0; },
}));
vi.mock("@/components/app/settings-accounts", () => ({
  ProviderLogo: ({ provider }: { provider: { label: string } }) => <span>{`logo:${provider.label}`}</span>,
}));
vi.mock("@/components/app/agent-avatar", () => ({ AgentAvatar: () => <span>avatar</span> }));

const providers = [
  { id: "ollama", label: "Ollama", unit: "", kind: "local", logo_id: "ollama" },
  { id: "codex", label: "Codex", unit: "", kind: "cloud_cli", logo_id: "openai" },
  { id: "claude", label: "Claude", unit: "", kind: "cloud_cli", logo_id: "claude" },
] as Provider[];
const account = (id: string, brand: string, model: string | null = null): AccountStatus => ({
  id, brand, model, active: true, in_cooldown: false, cooldown_until: null,
}) as AccountStatus;
const accounts = [account("claude-1", "claude"), account("codex-1", "codex"), account("ollama-1", "ollama", "qwen3:8b"), account("ollama-2", "ollama", "Llama3")];
const agent = (id: string, name: string, brand: string) => ({ id, name, brand, disabled: false }) as unknown as Agent;
const agents = [agent("a1", "Marketer", "claude"), agent("a2", "İstanbul Planner", "ollama")];
const catalogs: Record<string, ModelCatalogResponse> = {
  "claude-1": { account_id: "claude-1", models: [{ id: "opus-9", label: "Opus 9", fast_supported: false }, { id: "haiku-9", label: "Haiku 9", fast_supported: false }] },
  "codex-1": { account_id: "codex-1", models: [{ id: "gpt-9", label: "GPT-9", fast_supported: false }] },
};

let root: Root, container: HTMLDivElement;
let selected: ChatTarget[];

async function mount(value: ChatTarget | null, extra: { requireExplicitModel?: boolean } = {}) {
  selected = [];
  await act(async () => {
    root.render(<ModelPickerPanel agents={agents} catalog={{ providers, accounts }} value={value}
      requireExplicitModel={extra.requireExplicitModel ?? false} searchRef={createRef<HTMLInputElement>()}
      onSelect={(target) => selected.push(target)} onOpenSettings={() => {}} onCatalogLoaded={() => {}} />);
  });
  await act(async () => { await Promise.resolve(); });
}
const tabs = () => Array.from(container.querySelectorAll<HTMLElement>("[role=tab]"));
const options = () => Array.from(container.querySelectorAll<HTMLElement>("[role=option]"));
const activeTab = () => tabs().find((tab) => tab.getAttribute("aria-selected") === "true")?.textContent ?? "";
async function click(el: Element) { await act(async () => { (el as HTMLElement).click(); await Promise.resolve(); await Promise.resolve(); }); }
async function type(text: string) {
  const input = container.querySelector("input") as HTMLInputElement;
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, text);
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
}

beforeEach(() => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  mocks.apiJson.mockReset().mockImplementation(async (_s: string, _m: string, path: string) => {
    const id = new URLSearchParams(path.split("?")[1]).get("account_id") ?? "";
    return catalogs[id];
  });
  container = document.createElement("div"); document.body.appendChild(container); root = createRoot(container);
});
afterEach(async () => { await act(async () => root.unmount()); document.body.innerHTML = ""; });

describe("pure helpers", () => {
  it("matches case-insensitively in Turkish and English casing", () => {
    expect(matchesQuery(["GPT-ID"], "id")).toBe(true);
    expect(matchesQuery(["İstanbul"], "istanbul")).toBe(true);
    expect(matchesQuery(["Istanbul"], "ıstanbul")).toBe(true);
    expect(matchesQuery(["Opus"], "sonnet")).toBe(false);
    expect(filterPickerRows([{ label: "A" }, { label: "B", search: ["xyz"] }], " xy ")).toEqual([{ label: "B", search: ["xyz"] }]);
  });
  it("starts on Agents for agents and no selection, on the provider for a model", () => {
    expect(initialPickerTab(null, ["claude"])).toBe("agents");
    expect(initialPickerTab({ kind: "agent", agent: agents[0] }, ["claude"])).toBe("agents");
    expect(initialPickerTab({ kind: "brand", brand: "codex" }, ["claude", "codex"])).toBe("codex");
    expect(initialPickerTab({ kind: "brand", brand: "codex" }, ["claude"])).toBe("agents");
  });
});

describe("ModelPickerPanel", () => {
  it("lists tabs in a fixed order with accessible roles and Agents last", async () => {
    await mount(null);
    expect(tabs().map((tab) => tab.textContent)).toEqual(["logo:ClaudeClaude", "logo:CodexCodex", "logo:OllamaOllama", "Botlar"]);
    expect(container.querySelector("[role=tablist]")).not.toBeNull();
    expect(container.querySelector("[role=listbox]")).not.toBeNull();
    expect(activeTab()).toBe("Botlar");
    expect(options().map((option) => option.textContent)).toEqual(
      expect.arrayContaining([expect.stringContaining("Marketer"), expect.stringContaining("İstanbul Planner")]));
  });

  it("opens on the selected model's provider with its models, Varsayılan and a marked selection", async () => {
    await mount({ kind: "brand", brand: "claude", accountId: "claude-1", model: "opus-9" });
    expect(activeTab()).toContain("Claude");
    expect(options().map((option) => option.textContent?.replace("Seçili", ""))).toEqual(["Varsayılan", "Opus 9", "Haiku 9"]);
    expect(options().map((option) => option.getAttribute("aria-selected"))).toEqual(["false", "true", "false"]);
  });

  it("selecting a model pins the catalog account; Varsayılan selects the bare provider", async () => {
    await mount({ kind: "brand", brand: "claude" });
    await click(options()[2]);
    expect(selected.at(-1)).toMatchObject({ kind: "brand", brand: "claude", accountId: "claude-1", model: "haiku-9" });
    await click(options()[0]);
    expect(selected.at(-1)).toMatchObject({ kind: "brand", brand: "claude" });
    expect(selected.at(-1)).not.toHaveProperty("model", "haiku-9");
    expect((selected.at(-1) as { accountId?: string }).accountId).toBeUndefined();
  });

  it("hides Varsayılan when an explicit model is required", async () => {
    await mount({ kind: "brand", brand: "codex", accountId: "codex-1", model: "gpt-9" }, { requireExplicitModel: true });
    expect(options().map((option) => option.textContent?.replace("Seçili", ""))).toEqual(["GPT-9"]);
  });

  it("filters the selected tab's list only, and shows a calm empty state", async () => {
    await mount({ kind: "brand", brand: "claude" });
    await type("OPUS");
    expect(options().map((option) => option.textContent)).toEqual(["Opus 9"]);
    await type("nope");
    expect(options()).toHaveLength(0);
    expect(container.querySelector("[role=status]")?.textContent).toBe("Sonuç yok");
    await click(tabs()[3]);
    expect(container.querySelector("[role=status]")?.textContent).toBe("Sonuç yok");
    await type("istanbul");
    expect(options().map((option) => option.textContent)).toEqual([expect.stringContaining("İstanbul Planner")]);
  });

  it("switching tabs changes the list; ollama lists local models and selects an account", async () => {
    await mount(null);
    await click(tabs()[2]);
    expect(tabs()[2].getAttribute("aria-selected")).toBe("true");
    expect(options().map((option) => option.textContent)).toEqual(["qwen3:8b", "Llama3"]);
    await click(options()[0]);
    expect(selected.at(-1)).toMatchObject({ kind: "brand", brand: "ollama", accountId: "ollama-1", model: "qwen3:8b" });
  });

  it("selecting an agent returns an agent target", async () => {
    await mount(null);
    await click(options()[0]);
    expect(selected.at(-1)).toMatchObject({ kind: "agent", agent: agents[0] });
  });

  it("keyboard: search focuses first, arrows move through options, Enter picks the first match", async () => {
    await mount(null);
    // The panel reclaims search focus on the next frame after Radix mounts.
    // act() flushes React work, but not that animation frame; finish the
    // autofocus lifecycle before exercising keyboard navigation.
    await act(async () => { await new Promise<void>((resolve) => requestAnimationFrame(() => resolve())); });
    const input = container.querySelector("input") as HTMLInputElement;
    expect(document.activeElement).toBe(input);
    await act(async () => { input.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true })); });
    expect(document.activeElement).toBe(options()[0]);
    await act(async () => { options()[0].dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true })); });
    expect(document.activeElement).toBe(options()[1]);
    await act(async () => { options()[1].dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowUp", bubbles: true })); });
    await act(async () => { options()[0].dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowUp", bubbles: true })); });
    expect(document.activeElement).toBe(input);
    await type("planner");
    await act(async () => { input.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true })); });
    expect(selected.at(-1)).toMatchObject({ kind: "agent", agent: agents[1] });
  });

  it("keyboard: arrow keys on a tab move and activate the neighbouring tab", async () => {
    await mount({ kind: "brand", brand: "claude" });
    await act(async () => { tabs()[0].dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true })); });
    expect(activeTab()).toContain("Codex");
    expect(tabs().map((tab) => tab.tabIndex)).toEqual([-1, 0, -1, -1]);
  });
});

describe("ModelPickerPanel latest-model groups", () => {
  const grouped: ModelCatalogResponse = {
    account_id: "claude-1",
    models: [
      { id: "default", label: "Varsayılan model", fast_supported: false },
      { id: "claude-opus-4-1", label: "Opus 4.1", fast_supported: false },
      { id: "claude-sonnet-5-5", label: "Sonnet 5.5", fast_supported: false },
      { id: "claude-opus-5-5", label: "Opus 5.5", fast_supported: false },
      { id: "legacy-model", label: "Legacy", fast_supported: false },
    ],
  };
  const headings = () => Array.from(container.querySelectorAll("[role=presentation]")).map((node) => node.textContent);
  const rowTexts = () => options().map((option) => option.textContent?.replace("Seçili", ""));
  beforeEach(() => { forgetModelCatalog("claude", "claude-1"); mocks.apiJson.mockImplementation(async () => grouped); });
  afterEach(() => { forgetModelCatalog("claude", "claude-1"); });

  it("puts Varsayılan first, then En güncel, then Diğer modeller, without making headings options", async () => {
    await mount({ kind: "brand", brand: "claude", accountId: "claude-1", model: "claude-opus-5-5" });
    expect(rowTexts()).toEqual(["Varsayılan", "Sonnet 5.5", "Opus 5.5", "Opus 4.1", "Legacy"]);
    expect(headings()).toEqual(["En güncel", "Diğer modeller"]);
    expect(Array.from(container.querySelector("[role=listbox]")!.children).map((node) => node.textContent?.replace("Seçili", ""))).toEqual(
      ["Varsayılan", "En güncel", "Sonnet 5.5", "Opus 5.5", "Diğer modeller", "Opus 4.1", "Legacy"]);
    expect(options().map((option) => option.tabIndex)).toEqual([-1, -1, 0, -1, -1]);
  });

  it("keyboard navigation skips the headings", async () => {
    await mount({ kind: "brand", brand: "claude", accountId: "claude-1" });
    await act(async () => { await new Promise<void>((resolve) => requestAnimationFrame(() => resolve())); });
    const key = async (el: Element, name: string) => act(async () => { (el as HTMLElement).focus(); el.dispatchEvent(new KeyboardEvent("keydown", { key: name, bubbles: true })); });
    await key(options()[0], "ArrowDown");
    expect(document.activeElement).toBe(options()[1]);
    await key(options()[2], "ArrowDown");
    expect(document.activeElement).toBe(options()[3]);
    await key(options()[3], "End");
    expect(document.activeElement).toBe(options()[4]);
    await key(options()[4], "Home");
    expect(document.activeElement).toBe(options()[0]);
  });

  it("shows a flat list without headings while searching", async () => {
    await mount({ kind: "brand", brand: "claude", accountId: "claude-1" });
    await type("opus");
    expect(rowTexts()).toEqual(["Opus 5.5", "Opus 4.1"]);
    expect(headings()).toEqual([]);
    await type("");
    expect(headings()).toEqual(["En güncel", "Diğer modeller"]);
  });

  it("shows no heading when one side is empty", async () => {
    mocks.apiJson.mockImplementation(async () => ({ ...grouped, models: grouped.models.filter((model) => model.id === "claude-opus-5-5" || model.id === "default") }));
    await mount({ kind: "brand", brand: "claude", accountId: "claude-1" });
    expect(rowTexts()).toEqual(["Varsayılan", "Opus 5.5"]);
    expect(headings()).toEqual([]);
  });

  it("picking a model from the latest group still pins the catalog account", async () => {
    await mount({ kind: "brand", brand: "claude" });
    await click(options()[1]);
    expect(selected.at(-1)).toMatchObject({ kind: "brand", brand: "claude", accountId: "claude-1", model: "claude-sonnet-5-5" });
  });
});
