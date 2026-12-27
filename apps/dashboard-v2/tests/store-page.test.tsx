import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { CustomizePage } from "@/components/app/customize/customize-page";
import type { CustomizeTab } from "@/components/app/customize/types";
import { brandOf } from "@/lib/brand";
import { BRAND_MARKS } from "@/lib/brand-marks";
import { catalogConnection, CONNECTION_CATALOG, isConnected } from "@/lib/connection-catalog";

const mocks = vi.hoisted(() => ({ invoke: vi.fn() }));
vi.mock("@tauri-apps/api/core", () => ({ invoke: mocks.invoke, Channel: class {} }));
vi.mock("@/components/app/customize/memory-tab", () => ({ MemoryTab: () => <p>memory</p> }));

const row = (id: string, type: "prompt" | "mcp", rest: object = {}) => ({
  id, name: id, description: "", type, source: "authored", repo_url: null, ref: null, source_path: null, tags: [], content: "x", connection: null,
  gateway_synced: true, cleanup_failed: false, active: true, created_at: "", updated_at: "", assigned_agent_count: 0, plugin_id: null, ...rest,
});
const item = (id: string) => CONNECTION_CATALOG.find((one) => one.id === id)!;

describe("brandOf", () => {
  it("reads the name first, then the address", () => {
    expect(brandOf("GitHub MCP")).toBe("github");
    expect(brandOf("Hugging Face")).toBe("huggingface");
    expect(brandOf("İşlerim", "https://mcp.linear.app/mcp")).toBe("linear");
    expect(brandOf("Ajanda", "https://example.com/mcp")).toBeNull();
  });
  it("does not lend a logo to a lookalike address or an ordinary word", () => {
    expect(brandOf("x", "https://github.example.com/mcp")).toBeNull();
    expect(brandOf("x", "https://someone.github.io/mcp")).toBeNull();
    expect(brandOf("video render")).toBeNull();
    expect(brandOf("constructor")).toBeNull();
  });
});

describe("the connection catalog", () => {
  const drawn = ["context7", "exa", "excalidraw", "figma", "github", "microsoft", "playwright"];
  it.each(CONNECTION_CATALOG.map((one) => [one.id, one] as const))("%s has a logo, a safe address and is found again once saved", (_, one) => {
    expect(drawn.includes(one.brand) || Object.hasOwn(BRAND_MARKS, one.brand)).toBe(true);
    // The logo stays after it is saved, too.
    expect(brandOf(one.name, one.connection.url)).toBe(one.brand);
    if (one.connection.url) expect(one.connection.url).toMatch(/^(https:\/\/|http:\/\/127\.0\.0\.1:)/);
    if (one.key) expect(one.key.url).toMatch(/^https:\/\//);
    expect(isConnected(one, [{ connection: catalogConnection(one, "k") }])).toBe(true);
    expect(isConnected(one, CONNECTION_CATALOG.filter((other) => other !== one))).toBe(false);
  });
  it("puts the key where the service reads it", () => {
    expect(catalogConnection(item("github"), " k ")).toEqual({ transport: "http", url: "https://api.githubcopilot.com/mcp", bearer_token_env: "k" });
    expect(catalogConnection(item("notion"), "k").env).toEqual({ NOTION_TOKEN: "k" });
    expect(catalogConnection(item("huggingface"), "")).toEqual(item("huggingface").connection);
  });
  it("knows a pinned package and an address with a trailing slash", () => {
    expect(isConnected(item("playwright"), [{ connection: { transport: "stdio", command: "npx", args: ["@playwright/mcp@0.0.88"] } }])).toBe(true);
    expect(isConnected(item("github"), [{ connection: { transport: "http", url: "https://api.githubcopilot.com/mcp/" } }])).toBe(true);
  });
});

describe("the store page", () => {
  let host: HTMLDivElement, root: Root;
  let skills: object[];
  let gmailOn = false;
  let connected: boolean;
  const onTabChange = vi.fn();
  const calls = (method: string, path: string) => mocks.invoke.mock.calls.filter(([, args]) => args?.method === method && args.path === path);
  const button = (label: string) => [...document.querySelectorAll("button")].find((one) => one.textContent === label || one.getAttribute("aria-label") === label);
  const click = (label: string) => act(async () => button(label)!.click());
  const headings = () => [...host.querySelectorAll("section")].map((one) => one.getAttribute("aria-label"));
  const noop = () => {};
  const render = (tab: CustomizeTab) => act(async () => root.render(<CustomizePage onAgentDirtyChange={noop} onAgentLeave={noop} onAgentRoute={noop} onTabChange={onTabChange} onTalk={noop} tab={tab} />));
  const type = (input: HTMLInputElement, value: string) => act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, value);
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });

  beforeEach(() => {
    skills = [...Array.from({ length: 8 }, (_, n) => row(`tarif-${n}`, "prompt")), row("GitHub MCP", "mcp", { connection: { transport: "http", url: "https://api.githubcopilot.com/mcp" } })];
    connected = true;
    gmailOn = false;
    onTabChange.mockReset();
    mocks.invoke.mockReset().mockImplementation(async (_command: string, args?: { method: string; path: string; body?: object }) => {
      const answer = (body: unknown) => ({ status: 200, body: JSON.stringify(body) });
      if (args?.path === "/skills" && args.method === "POST") { const saved = row("new", "mcp", args.body); skills = [...skills, saved]; return answer(saved); }
      if (args?.path === "/skills") return answer(skills);
      if (args?.path === "/agents") return answer([{ id: "bot-1", name: "Ada", brand: "codex", approval_mode: "ask", skill_ids: [] }]);
      if (args?.path === "/v1/skills/test-connection") return answer({ connected });
      if (args?.path === "/gmail/status") return answer({ client_ready: true, connected: gmailOn });
      if (args?.path === "/plugins" || args?.path === "/plugins/marketplaces") return answer([]);
      return answer({});
    });
    host = document.body.appendChild(document.createElement("div"));
    root = createRoot(host);
  });
  afterEach(async () => { await act(async () => root.unmount()); document.body.innerHTML = ""; });

  it("opens on what can be added, and tries no connection for it", async () => {
    await render("store");
    expect(button("Keşfet")!.getAttribute("aria-pressed")).toBe("true");
    expect(host.querySelectorAll("[data-connection-card]")).toHaveLength(6);
    expect(calls("POST", "/v1/skills/test-connection")).toHaveLength(0);
    await click("Tümünü gör");
    expect(host.querySelectorAll("[data-connection-card]")).toHaveLength(CONNECTION_CATALOG.length + 1); // and Gmail
    expect(button("GitHub: Bağla")).toBeUndefined();
    expect(button("Linear: Bağla")).toBeTruthy();
  });

  it("filters what is here by kind", async () => {
    await render("store");
    await click("Kurulu");
    expect(headings()).toEqual(["Bağlantılar", "Beceriler"]);
    expect(host.textContent).not.toContain("tarif-7");
    await click("Beceriler");
    expect(headings()).toEqual(["Beceriler"]);
    expect(host.textContent).toContain("tarif-7");
    await click("Bağlantılar");
    expect(headings()).toEqual(["Bağlantılar"]);
  });

  it("shows what is here as cards, and Gmail only once it is connected", async () => {
    const cards = () => [...host.querySelectorAll("[data-installed-card]")].map((card) => card.querySelector("span[title]")?.textContent);
    await render("connectors");
    expect(cards()).toEqual(["GitHub MCP"]);
    await act(async () => root.unmount());
    root = createRoot(host);
    gmailOn = true;
    await render("connectors");
    expect(cards()).toEqual(["Gmail", "GitHub MCP"]);
    expect(host.querySelector('[role="switch"][aria-label="Gmail bağlantısı"]')?.getAttribute("aria-checked")).toBe("true");
  });

  it("keeps the old addresses, each opening its own filter", async () => {
    await render("connectors");
    expect(headings()).toEqual(["Bağlantılar"]);
    await render("skills");
    expect(headings()).toEqual(["Beceriler"]);
    await click("Tümü");
    expect(onTabChange).toHaveBeenCalledWith("store");
    await render("store");
    expect(headings()).toEqual(["Bağlantılar", "Beceriler"]);
  });

  it("is as it was left after a look at the memory tab", async () => {
    await render("store");
    await click("Kurulu");
    await click("Bağlantılar");
    await render("memory");
    expect(headings()).not.toContain("Bağlantılar");
    await render("store");
    expect(headings()).toEqual(["Bağlantılar"]);
  });

  it("offers nothing to connect before it knows what is connected", async () => {
    const real = mocks.invoke.getMockImplementation()!;
    let release = () => {};
    mocks.invoke.mockImplementation(async (command, args) => { if (args?.path === "/skills") await new Promise<void>((done) => { release = done; }); return real(command, args); });
    await render("store");
    expect(button("GitHub: Bağla")!.disabled).toBe(true);
    await act(async () => release());
    expect(button("GitHub: Bağla")).toBeUndefined();
    expect(button("Linear: Bağla")!.disabled).toBe(false);
  });

  it("connects a service with a pasted key, then gives it to a bot", async () => {
    await render("store");
    await type(host.querySelector<HTMLInputElement>("#customize-search")!, "linear");
    expect(host.querySelectorAll("[data-connection-card]")).toHaveLength(1);
    await click("Linear: Bağla");
    const dialog = document.querySelector("[data-connect-dialog]")!;
    const submit = () => dialog.querySelector<HTMLButtonElement>('button[type="submit"]')!;
    expect(submit().disabled).toBe(true);
    const input = dialog.querySelector("input")!;
    expect(input.type).toBe("password");
    await type(input, "key-1");
    connected = false;
    await act(async () => submit().click());
    expect(dialog.querySelector('[role="alert"]')?.textContent).toContain("yanıt vermedi");
    expect(calls("POST", "/skills")).toHaveLength(0);
    connected = true;
    await act(async () => submit().click());
    expect(calls("POST", "/skills")[0]![1].body).toMatchObject({ name: "Linear", type: "mcp", connection: { url: "https://mcp.linear.app/mcp", bearer_token_env: "key-1" } });
    expect(dialog.innerHTML).not.toContain("key-1");
    expect(dialog.textContent).toContain("Ada Codex ile çalışıyor");
    await act(async () => dialog.querySelector<HTMLButtonElement>("[data-assign-installed] button")!.click());
    expect(calls("POST", "/agents/bot-1/skills/new")).toHaveLength(1);
    expect(dialog.textContent).toContain("Linear artık Ada adlı botta.");
    expect(button("Linear: Bağla")).toBeUndefined();
  });
});
