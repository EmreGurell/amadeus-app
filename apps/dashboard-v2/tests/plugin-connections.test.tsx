import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { PluginConnections } from "@/components/app/customize/plugin-connections";
import { PluginInstallDialog } from "@/components/app/customize/plugin-install-dialog";
import type { DashboardPlugin, PluginConnection } from "@/lib/api";

const mocks = vi.hoisted(() => ({ apiJson: vi.fn() }));
vi.mock("@/lib/api", () => ({
  apiJson: mocks.apiJson,
  onBackendReady: () => () => {},
  ApiError: class extends Error {
    body = "";
  },
}));

const PLUGIN: DashboardPlugin = {
  id: "demo-abc123", name: "demo", description: "", version: null, source: "https://example.com/a.git", commit: "ccccccc",
  trust: "program", skill_count: 1, connections: { total: 3, added: 0 }, active: true, cleanup_failed: false, created_at: "2026-12-21T10:00:00Z",
};

const STDIO: PluginConnection = {
  server: "local", transport: "stdio", status: "eklenmedi", command_line: "npx -y x",
  fields: [{ name: "API_KEY", secret: true }, { name: "LOG_LEVEL", secret: false, default: "info" }],
  warnings: ["Sürümü sabitlenmemiş paket çalıştırma: npx -y x. Her çalıştığında internetten en güncel sürümü indirir."],
};
const HTTP: PluginConnection = {
  server: "remote", transport: "http", status: "eklenmedi", url: "https://mcp.example.com/sse", host: "mcp.example.com",
  fields: [{ name: "Authorization", secret: true }], warnings: [],
};
const BAD: PluginConnection = {
  server: "broken", transport: "stdio", status: "desteklenmiyor", reason: "komut bir kabuk", command_line: "bash -c ls", fields: [], warnings: [],
};

function setValue(input: HTMLInputElement, value: string) {
  const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
  act(() => {
    setter.call(input, value);
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
}

const flush = () => act(async () => { await Promise.resolve(); });
const buttons = (label: string) => [...document.body.querySelectorAll<HTMLButtonElement>("button")].filter((b) => b.textContent?.includes(label));
const dialog = () => document.body.querySelector<HTMLElement>("[data-plugin-connection-dialog]");

describe("plugin connections", () => {
  let root: Root;
  let container: HTMLDivElement;
  let list: PluginConnection[];
  beforeEach(() => {
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    list = [STDIO, HTTP, BAD];
    mocks.apiJson.mockReset().mockImplementation(async (_target: string, method: string, path: string) => {
      if (method === "GET" && path.endsWith("/connections")) return list;
      return {};
    });
    globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  });
  afterEach(() => { act(() => root.unmount()); container.remove(); });

  async function show(plugin = PLUGIN, onChanged = vi.fn().mockResolvedValue(undefined)) {
    act(() => root.render(<PluginConnections onChanged={onChanged} plugin={plugin} />));
    await flush();
    return onChanged;
  }

  it("lists each server with its state; only a not-yet-added one can be added", async () => {
    list = [STDIO, HTTP, { ...BAD }, { ...HTTP, server: "done", status: "eklendi" }];
    await show();
    const text = container.textContent ?? "";
    expect(text).toContain("local · stdio · eklenmedi");
    expect(text).toContain("remote · http · eklenmedi");
    expect(text).toContain("broken · stdio · desteklenmiyor: komut bir kabuk");
    expect(text).toContain("done · http · eklendi");
    expect(buttons("Bağlantıyı ekle…").map((b) => b.disabled)).toEqual([false, false, true, true]);
  });

  it("disables adding while the plugin is off, and renders nothing without servers", async () => {
    await show({ ...PLUGIN, active: false });
    expect(buttons("Bağlantıyı ekle…").every((b) => b.disabled)).toBe(true);
    act(() => root.render(<PluginConnections onChanged={vi.fn()} plugin={{ ...PLUGIN, connections: { total: 0, added: 0 } }} />));
    await flush();
    expect(container.textContent).toBe("");
  });

  it("shows the exact command line, empty secret and filled constant fields, the fixed sentences and the warning", async () => {
    await show();
    act(() => buttons("Bağlantıyı ekle…")[0].click());
    const body = dialog()!;
    expect(body.querySelector("pre")?.textContent).toBe("npx -y x");
    expect(body.querySelector("pre")?.className).toContain("font-mono");
    const inputs = [...body.querySelectorAll<HTMLInputElement>("input")];
    expect(inputs.map((i) => [i.type, i.value])).toEqual([["password", ""], ["text", "info"]]);
    const text = body.textContent ?? "";
    expect(text).toContain("Bu program bilgisayarında, senin kullanıcı yetkinle ve kafes olmadan çalışır: dosyalarına ve ağa erişebilir. Bir bota atayana kadar başlatılmaz.");
    expect(text).toContain("Her çalıştığında internetten en güncel sürümü indirir");
    expect(text).toContain("onay moduna");
    expect(buttons("Ekle").some((b) => b.textContent === "Ekle")).toBe(true);
    expect(buttons("Vazgeç")).toHaveLength(1);
  });

  it("shows the full url with the host highlighted and the http sentence", async () => {
    await show();
    act(() => buttons("Bağlantıyı ekle…")[1].click());
    const body = dialog()!;
    expect(body.querySelector("pre")?.textContent).toBe("https://mcp.example.com/sse");
    expect(body.querySelector("[data-host]")?.textContent).toBe("mcp.example.com");
    expect(body.textContent).toContain("Botun bu araca gönderdiği veriler ve girdiğin anahtar mcp.example.com adresine gider.");
    expect(body.textContent).not.toContain("kafes olmadan");
  });

  it("sends only the server and the typed values, then shows the connection as added", async () => {
    const onChanged = await show();
    act(() => buttons("Bağlantıyı ekle…")[0].click());
    const [key, level] = [...dialog()!.querySelectorAll<HTMLInputElement>("input")];
    setValue(key, "my-key");
    setValue(level, "debug");
    mocks.apiJson.mockImplementation(async (_t: string, method: string, path: string) => {
      if (method === "POST") { list = [{ ...STDIO, status: "eklendi" }, HTTP, BAD]; return {}; }
      return list;
    });
    await act(async () => { buttons("Ekle").find((b) => b.textContent === "Ekle")!.click(); });
    await flush();
    const post = mocks.apiJson.mock.calls.find(([, method]) => method === "POST")!;
    expect(post.slice(0, 3)).toEqual(["backend", "POST", "/plugins/demo-abc123/connections"]);
    expect(post[3]).toEqual({ server: "local", values: { API_KEY: "my-key", LOG_LEVEL: "debug" } });
    expect(dialog()).toBeNull();
    expect(onChanged).toHaveBeenCalledTimes(1);
    expect(container.textContent).toContain("local · stdio · eklendi");
  });

  it("shows the backend's error and keeps the window open", async () => {
    await show();
    act(() => buttons("Bağlantıyı ekle…")[0].click());
    mocks.apiJson.mockImplementation(async (_t: string, method: string) => {
      if (method === "POST") throw new Error("Saklı paket değişmiş; eklentiyi kaldırıp yeniden kur.");
      return list;
    });
    await act(async () => { buttons("Ekle").find((b) => b.textContent === "Ekle")!.click(); });
    await flush();
    expect(dialog()?.querySelector('[role="alert"]')?.textContent).toBe("Saklı paket değişmiş; eklentiyi kaldırıp yeniden kur.");
  });

  it("Vazgeç closes without a request", async () => {
    await show();
    act(() => buttons("Bağlantıyı ekle…")[0].click());
    const calls = mocks.apiJson.mock.calls.length;
    act(() => buttons("Vazgeç")[0].click());
    expect(dialog()).toBeNull();
    expect(mocks.apiJson.mock.calls).toHaveLength(calls);
  });

  it("the install success text carries the connection line", async () => {
    mocks.apiJson.mockImplementation(async (_t: string, _m: string, path: string) => {
      if (path === "/plugins/inspect") {
        return { inspection_id: "i-1", name: "demo", description: "", version: null, source: "s", commit: null, trust: "program", install: [{ kind: "skill", name: "g", description: "d", path: "skills/g/SKILL.md", chars: 3, missing_files: [] }], skipped: [{ kind: "mcp", name: "local", detail: "npx -y x", reason: "kurulumdan sonra ayrı onayla eklenebilir" }], warnings: [], sentences: [] };
      }
      return { skills_installed: 1, commands_installed: 0, unsynced: 0, plugin: { ...PLUGIN, connections: { total: 2, added: 0 } } };
    });
    act(() => root.render(<PluginInstallDialog onInstalled={async () => {}} onOpenChange={() => {}} open />));
    setValue(document.body.querySelector<HTMLInputElement>("input")!, "https://example.com/a.git");
    await act(async () => { buttons("İncele")[0].click(); });
    await flush();
    expect(document.body.textContent).toContain("kurulumdan sonra ayrı onayla eklenebilir");
    await act(async () => { buttons("Kur").find((b) => b.textContent === "Kur")!.click(); });
    await flush();
    expect(document.body.querySelector('[role="status"]')?.textContent).toContain("Bu eklentide 2 bağlantı (araç sunucusu) var; Mağaza sayfasında, Kurulu altındaki Eklentiler listesinden ayrı ayrı ekleyebilirsin.");
  });
});
