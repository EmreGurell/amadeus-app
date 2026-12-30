import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { CustomizePage } from "@/components/app/customize/customize-page";
import type { CustomizeTab } from "@/components/app/customize/types";
import { brandOf } from "@/lib/brand";
import { BRAND_MARKS } from "@/lib/brand-marks";
import { catalogConnection, CONNECTION_CATALOG, savedConnection } from "@/lib/connection-catalog";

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
    expect(savedConnection(one, [{ connection: catalogConnection(one, "k") }])).toBeDefined();
    expect(savedConnection(one, CONNECTION_CATALOG.filter((other) => other !== one))).toBeUndefined();
  });
  it("puts the key where the service reads it", () => {
    expect(catalogConnection(item("github"), " k ")).toEqual({ transport: "http", url: "https://api.githubcopilot.com/mcp", bearer_token_env: "k" });
    // With a key, Notion is another connection than the one signed in to; both are Notion.
    const withKey = catalogConnection(item("notion"), "k");
    expect(withKey).toMatchObject({ transport: "stdio", env: { NOTION_TOKEN: "k" } });
    expect(savedConnection(item("notion"), [{ connection: withKey }])).toBeDefined();
    expect(savedConnection(item("notion"), [{ connection: item("notion").connection }])).toBeDefined();
    expect(catalogConnection(item("huggingface"), "")).toEqual(item("huggingface").connection);
  });
  it("knows a pinned package and an address with a trailing slash", () => {
    expect(savedConnection(item("playwright"), [{ connection: { transport: "stdio", command: "npx", args: ["@playwright/mcp@0.0.88"] } }])).toBeDefined();
    expect(savedConnection(item("github"), [{ connection: { transport: "http", url: "https://api.githubcopilot.com/mcp/" } }])).toBeDefined();
  });
});

describe("the store page", () => {
  let host: HTMLDivElement, root: Root;
  let skills: object[];
  let gmailOn = false;
  let connected: boolean;
  let reason: string | undefined;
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
    reason = undefined;
    gmailOn = false;
    onTabChange.mockReset();
    mocks.invoke.mockReset().mockImplementation(async (_command: string, args?: { method: string; path: string; body?: object }) => {
      const answer = (body: unknown) => ({ status: 200, body: JSON.stringify(body) });
      if (args?.path === "/skills" && args.method === "POST") { const saved = row("new", "mcp", args.body); skills = [...skills, saved]; return answer(saved); }
      if (args?.path === "/skills") return answer(skills);
      if (args?.path === "/agents") return answer([{ id: "bot-1", name: "Ada", brand: "codex", approval_mode: "ask", skill_ids: [] }]);
      if (args?.path === "/v1/skills/test-connection") return answer(connected ? { connected } : { connected, reason });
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
    await click("Anahtarla bağla");
    const submit = () => dialog.querySelector<HTMLButtonElement>('button[type="submit"]')!;
    expect(submit().disabled).toBe(true);
    const input = dialog.querySelector("input")!;
    expect(input.type).toBe("password");
    await type(input, "key-1");
    connected = false;
    await act(async () => submit().click());
    expect(dialog.querySelector('[role="alert"]')?.textContent).toContain("yanıt vermedi");
    reason = "denied";
    await act(async () => submit().click());
    expect(dialog.querySelector('[role="alert"]')?.textContent).toContain("Linear anahtarı kabul etmedi");
    expect(calls("POST", "/skills")).toHaveLength(0);
    connected = true;
    await act(async () => submit().click());
    expect(calls("POST", "/skills")[0]![1].body).toMatchObject({ name: "Linear", type: "mcp", connection: { url: "https://mcp.linear.app/mcp", bearer_token_env: "key-1" } });
    expect(dialog.innerHTML).not.toContain("key-1");
    expect(dialog.textContent).not.toContain("Codex");
    await act(async () => dialog.querySelector<HTMLButtonElement>("[data-assign-installed] button")!.click());
    expect(calls("POST", "/agents/bot-1/skills/new")).toHaveLength(1);
    expect(dialog.textContent).toContain("Linear artık Ada adlı botta.");
    expect(button("Linear: Bağla")).toBeUndefined();
  });

  it.each([[true, "Linear artık botsuz sohbetlerde."], [undefined, "botsuz sohbetlere verilemedi"]])("gives a connection to the chats with no bot (kept: %s)", async (botless, said) => {
    const real = mocks.invoke.getMockImplementation()!;
    mocks.invoke.mockImplementation(async (command, args) => args?.method === "PUT" && args.path === "/skills/new" ? { status: 200, body: JSON.stringify({ botless }) } : real(command, args));
    await render("store");
    await click("Linear: Bağla");
    await click("Anahtarla bağla");
    const dialog = document.querySelector("[data-connect-dialog]")!;
    await type(dialog.querySelector("input")!, "key-1");
    await act(async () => dialog.querySelector<HTMLButtonElement>('button[type="submit"]')!.click());
    const select = dialog.querySelector("select")!;
    expect(select.value).toBe("bot-1");
    const none = [...select.options].find((one) => one.textContent === "Botsuz sohbetler")!;
    await act(async () => { select.value = none.value; select.dispatchEvent(new Event("change", { bubbles: true })); });
    await act(async () => dialog.querySelector<HTMLButtonElement>("[data-assign-installed] button")!.click());
    expect(calls("PUT", "/skills/new")[0]![1].body).toEqual({ botless: true });
    expect(mocks.invoke.mock.calls.some(([, args]) => args?.path?.startsWith("/agents/"))).toBe(false);
    expect(dialog.textContent).toContain(said);
  });

  it("really starts a program before it is added, and says when Node.js is missing", async () => {
    connected = false;
    reason = "missing";
    await render("store");
    await click("Tümünü gör");
    await click("Playwright: Bağla");
    const submit = () => act(async () => document.querySelector<HTMLButtonElement>('[data-connect-dialog] button[type="submit"]')!.click());
    await submit();
    expect(calls("POST", "/v1/skills/test-connection")[0]![1]).toMatchObject({ body: { start: true }, timeoutMs: 100_000 });
    expect(document.querySelector('[role="alert"]')?.textContent).toContain("Node.js kurulu olmalı");
    expect(button("Node.js'i indir")).toBeTruthy();
    reason = "failed";
    await submit();
    expect(document.querySelector('[role="alert"]')?.textContent).toContain("Playwright başlatılamadı");
    expect(button("Node.js'i indir")).toBeUndefined();
    expect(calls("POST", "/skills")).toHaveLength(0);
  });

  describe("signing in in the browser", () => {
    let outcome: (value: object) => void;
    const native = (command: string) => mocks.invoke.mock.calls.filter(([name]) => name === command);
    beforeEach(() => {
      const rest = mocks.invoke.getMockImplementation()!;
      mocks.invoke.mockImplementation(async (command: string, args?: { path: string; body?: { skill_id?: string } }) => {
        if (command === "connection_sign_in_listen") return { id: "L1", redirect_uri: "http://127.0.0.1:5000/callback" };
        if (command === "connection_sign_in_wait") return new Promise((done) => { outcome = done; });
        if (args?.path === "/skills/sign-in/start") return { status: 201, body: JSON.stringify({ flow_id: "F1", state: "S1", authorization_url: "https://mcp.linear.app/authorize?x=1" }) };
        if (args?.path === "/skills/sign-in/finish") {
          const saved = row(args.body?.skill_id ?? "new", "mcp", { name: "Linear", connection: { transport: "http", url: "https://mcp.linear.app/mcp", bearer_token_env: "$SECRET:bearer_token", oauth: "signed_in" } });
          skills = [...skills.filter((one) => (one as { id: string }).id !== saved.id), saved];
          return { status: 201, body: JSON.stringify(saved) };
        }
        return rest(command, args);
      });
    });

    it("connects without a key and offers a bot", async () => {
      await render("store");
      await click("Linear: Bağla");
      expect(document.querySelector("[data-connect-dialog] input")).toBeNull();
      await click("Tarayıcıda giriş yap");
      expect(calls("POST", "/skills/sign-in/start")[0]![1].body).toEqual({ url: "https://mcp.linear.app/mcp", redirect_uri: "http://127.0.0.1:5000/callback" });
      expect(native("connection_sign_in_wait")[0]![1]).toEqual({ id: "L1", url: "https://mcp.linear.app/authorize?x=1", state: "S1" });
      expect(button("Bekleniyor…")!.disabled).toBe(true);
      await act(async () => outcome({ status: "code", code: "C1" }));
      expect(calls("POST", "/skills/sign-in/finish")[0]![1].body).toMatchObject({ flow_id: "F1", code: "C1", name: "Linear" });
      expect(document.querySelector("[data-connect-dialog]")!.textContent).toContain("Linear eklendi.");
      expect(document.querySelector("[data-assign-installed]")).toBeTruthy();
      expect(button("Linear: Bağla")).toBeUndefined();
    });

    it("says when it was refused, and can be tried again", async () => {
      await render("store");
      await click("Linear: Bağla");
      await click("Tarayıcıda giriş yap");
      await act(async () => outcome({ status: "denied" }));
      expect(document.querySelector('[role="alert"]')?.textContent).toContain("Linear girişi iptal edildi.");
      expect(button("Tarayıcıda giriş yap")!.disabled).toBe(false);
      expect(calls("POST", "/skills/sign-in/finish")).toHaveLength(0);
    });

    it("stops listening when the window is closed, and saves nothing after that", async () => {
      await render("store");
      await click("Linear: Bağla");
      await click("Tarayıcıda giriş yap");
      await click("Vazgeç");
      expect(document.querySelector("[data-connect-dialog]")).toBeNull();
      expect(native("connection_sign_in_cancel")[0]![1]).toEqual({ id: "L1" });
      await act(async () => outcome({ status: "code", code: "C1" }));
      expect(calls("POST", "/skills/sign-in/finish")).toHaveLength(0);
    });

    it("cannot be cancelled once it is being saved", async () => {
      const rest = mocks.invoke.getMockImplementation()!;
      let release = () => {};
      mocks.invoke.mockImplementation(async (command, args) => { if (args?.path === "/skills/sign-in/finish") await new Promise<void>((done) => { release = done; }); return rest(command, args); });
      await render("store");
      await click("Linear: Bağla");
      await click("Tarayıcıda giriş yap");
      expect(button("Vazgeç")!.disabled).toBe(false);
      await act(async () => outcome({ status: "code", code: "C1" }));
      expect(button("Vazgeç")!.disabled).toBe(true);
      await act(async () => release());
      expect(document.querySelector("[data-connect-dialog]")!.textContent).toContain("Linear eklendi.");
    });

    it("asks for a new sign-in on the saved connection once the old one ended", async () => {
      skills = [row("linear-1", "mcp", { name: "Linear", connection: { transport: "http", url: "https://mcp.linear.app/mcp", bearer_token_env: "$SECRET:bearer_token", oauth: "expired" } })];
      await render("store");
      expect(host.textContent).toContain("Girişin süresi doldu");
      await click("Linear: Yeniden giriş yap");
      expect(button("Anahtarla bağla")).toBeUndefined();
      await click("Tarayıcıda giriş yap");
      await act(async () => outcome({ status: "code", code: "C2" }));
      expect(calls("POST", "/skills/sign-in/finish")[0]![1].body).toEqual({ flow_id: "F1", code: "C2", skill_id: "linear-1" });
      expect(document.querySelector("[data-connect-dialog]")!.textContent).toContain("Linear yeniden bağlandı.");
      expect(button("Linear: Yeniden giriş yap")).toBeUndefined();
    });

    it("offers it on a connection added by hand that asks for one", async () => {
      skills = [row("mine", "mcp", { name: "Bizim sunucu", description: "d", connection: { transport: "http", url: "https://mcp.example.com/mcp" } })];
      connected = false;
      reason = "denied";
      await render("connectors");
      expect(host.textContent).toContain("Giriş gerekiyor");
      await click("Giriş yap");
      const url = [...document.querySelectorAll<HTMLInputElement>("[data-customize-dialog] input")].find((input) => input.value.startsWith("https://"))!;
      await type(url, "https://other.example.com/mcp");
      expect(button("Tarayıcıda giriş yap")!.disabled).toBe(true);
      await type(url, "https://mcp.example.com/mcp");
      await click("Tarayıcıda giriş yap");
      expect(button("Kaydet")!.disabled).toBe(true);
      expect(calls("POST", "/skills/sign-in/start")[0]![1].body).toMatchObject({ url: "https://mcp.example.com/mcp" });
      connected = true;
      await act(async () => outcome({ status: "code", code: "C3" }));
      expect(calls("POST", "/skills/sign-in/finish")[0]![1].body).toEqual({ flow_id: "F1", code: "C3", skill_id: "mine" });
      expect(document.querySelector("[data-sign-in-row]")).toBeNull();
      expect(host.textContent).not.toContain("Giriş gerekiyor");
    });

    it("stops listening when that window is closed", async () => {
      skills = [row("mine", "mcp", { name: "Bizim sunucu", description: "d", connection: { transport: "http", url: "https://mcp.example.com/mcp" } })];
      connected = false;
      reason = "denied";
      await render("connectors");
      await click("Giriş yap");
      await click("Tarayıcıda giriş yap");
      await click("Vazgeç");
      expect(native("connection_sign_in_cancel")[0]![1]).toEqual({ id: "L1" });
    });
  });
});
