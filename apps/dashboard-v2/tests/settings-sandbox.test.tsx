import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { SandboxSection } from "@/components/app/settings-sandbox";
import type { SandboxSetting } from "@/lib/sandbox-setting";

const mocks = vi.hoisted(() => ({ apiJson: vi.fn() }));
vi.mock("@/lib/api", async (importOriginal) => ({ ...(await importOriginal<typeof import("@/lib/api")>()), apiJson: mocks.apiJson }));

const setting = (extra: Partial<SandboxSetting> = {}): SandboxSetting => ({
  mode: "off", available: true, platform: "darwin", keychain: "deny", source: "default", ...extra,
});

describe("Ayarlar → Güvenlik kafesi", () => {
  let root: Root;
  let container: HTMLDivElement;
  let current: SandboxSetting;
  let onPut: (mode: string) => SandboxSetting | Promise<SandboxSetting>;

  const render = async () => { await act(async () => { root.render(<SandboxSection />); }); };
  const statusText = () => container.querySelector('[role="status"]')?.textContent ?? "";
  const choice = (label: string) => container.querySelector<HTMLInputElement>(`input[type="radio"][aria-label="${label}"]`)!;
  const puts = () => mocks.apiJson.mock.calls.filter((call) => call[1] === "PUT");

  beforeEach(() => {
    current = setting();
    onPut = (mode) => { current = setting({ mode: mode as SandboxSetting["mode"], source: "setting" }); return current; };
    mocks.apiJson.mockReset().mockImplementation(async (service: string, method: string, path: string, body?: { mode: string }) => {
      if (service !== "gateway" || path !== "/v1/harness/sandbox") throw new Error(`unexpected ${service} ${method} ${path}`);
      if (method === "GET") return structuredClone(current);
      if (method === "PUT") return structuredClone(await onPut(body!.mode));
      throw new Error(`unexpected ${method}`);
    });
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  });
  afterEach(async () => { await act(async () => root.unmount()); document.body.innerHTML = ""; });

  it("shows the title, the two sentences and the three choices, with the line of the chosen one", async () => {
    await render();
    expect(container.querySelector("h2")?.textContent).toBe("Güvenlik kafesi (deneme)");
    expect(container.textContent).toContain("Botun çalıştırdığı komutlar yalnız izin verdiğin klasörlere yazabilir; gizli dosyaları ve anahtarlığı okuyamaz.");
    expect(container.textContent).toContain("Kafesin engellediği bir komut için sana sorulur.");
    for (const label of ["Kapalı", "Açık", "Sıkı"]) expect(choice(label)).not.toBeNull();
    const line = () => container.querySelector("[data-sandbox-line]")?.textContent;
    expect(line()).toBe("Komutlar kısıtsız çalışır.");
    expect(choice("Sıkı").closest("label")?.title).toContain("kafes kurulamazsa komut hiç çalışmaz");
    await act(async () => { choice("Sıkı").click(); });
    expect(line()).toContain("kafes kurulamazsa komut hiç çalışmaz");
    expect(container.textContent).not.toContain("—");
  });

  it("does not promise a closed keychain when the gateway leaves it open", async () => {
    current = setting({ keychain: "allow" });
    await render();
    expect(container.textContent).toContain("anahtarlık bu kurulumda açık bırakılmış");
    expect(container.textContent).not.toContain("anahtarlığı okuyamaz");
  });

  it("says the state in its own words for off, on and strict", async () => {
    await render();
    expect(statusText()).toBe("Kapalı");
    expect(choice("Kapalı").checked).toBe(true);
    current = setting({ mode: "auto", source: "setting" });
    await render();
    root.unmount();
    root = createRoot(container);
    await render();
    expect(statusText()).toBe("Açık");
    expect(choice("Açık").checked).toBe(true);
    root.unmount();
    root = createRoot(container);
    current = setting({ mode: "strict", source: "setting" });
    await render();
    expect(statusText()).toBe("Açık (sıkı)");
    expect(choice("Sıkı").checked).toBe(true);
  });

  it("says why it cannot be used on this computer, and does not offer strict", async () => {
    current = setting({ available: false, unavailable_reason: "Bu işletim sisteminde henüz desteklenmiyor.", platform: "linux" });
    await render();
    expect(statusText()).toBe("Bu bilgisayarda kullanılamıyor: Bu işletim sisteminde henüz desteklenmiyor.");
    expect(choice("Sıkı").disabled).toBe(true);
  });

  it("saves the moment a choice is made, and shows the new state", async () => {
    await render();
    await act(async () => { choice("Açık").click(); });
    expect(puts()).toHaveLength(1);
    expect(puts()[0].slice(0, 4)).toEqual(["gateway", "PUT", "/v1/harness/sandbox", { mode: "auto" }]);
    expect(statusText()).toBe("Açık");
    expect(choice("Açık").checked).toBe(true);
  });

  it("locks the choices while it saves, and a second click does not send a second request", async () => {
    await render();
    let finish!: (value: SandboxSetting) => void;
    onPut = () => new Promise<SandboxSetting>((resolve) => { finish = resolve; });
    await act(async () => { choice("Açık").click(); });
    for (const label of ["Kapalı", "Açık", "Sıkı"]) expect(choice(label).disabled).toBe(true);
    expect(statusText()).toBe("Kaydediliyor…");
    await act(async () => { choice("Sıkı").click(); });
    expect(puts()).toHaveLength(1);
    await act(async () => { finish(setting({ mode: "auto", source: "setting" })); });
    expect(choice("Kapalı").disabled).toBe(false);
    expect(statusText()).toBe("Açık");
  });

  it("shows the gateway's plain refusal as one line and keeps the old state", async () => {
    await render();
    onPut = () => { throw Object.assign(new Error('{"error":"Bu bilgisayarda güvenlik kafesi kurulamıyor."}'), { status: 409, body: '{"error":"Bu bilgisayarda güvenlik kafesi kurulamıyor."}' }); };
    await act(async () => { choice("Açık").click(); });
    expect(container.querySelector('[role="alert"]')?.textContent).toBe("Bu bilgisayarda güvenlik kafesi kurulamıyor.");
    expect(statusText()).toBe("Kapalı");
    expect(choice("Kapalı").checked).toBe(true);
    expect(choice("Kapalı").disabled).toBe(false);
  });

  it("says a plain line for any other failure", async () => {
    await render();
    onPut = () => { throw new Error("bağlantı koptu"); };
    await act(async () => { choice("Sıkı").click(); });
    expect(container.querySelector('[role="alert"]')?.textContent).toBe("Kaydedilemedi, tekrar dene.");
  });

  it("says this version does not support it when the gateway has no endpoint", async () => {
    mocks.apiJson.mockReset().mockRejectedValue(Object.assign(new Error("not found"), { status: 404 }));
    await render();
    expect(container.textContent).toContain("Güvenlik kafesi");
    expect(container.textContent).toContain("Bu sürüm desteklemiyor.");
    expect(container.querySelector('input[type="radio"]')).toBeNull();
  });

  it("offers a retry when the setting cannot be read", async () => {
    mocks.apiJson.mockReset().mockRejectedValueOnce(new Error("gateway kapalı")).mockResolvedValue(setting());
    await render();
    expect(container.textContent).toContain("Güvenlik kafesi ayarı alınamadı");
    await act(async () => { [...container.querySelectorAll("button")].find((b) => /Tekrar dene/.test(b.textContent ?? ""))!.click(); });
    expect(statusText()).toBe("Kapalı");
  });

  it("shows nothing about the internet of commands when the gateway does not send it", async () => {
    await render();
    expect(container.textContent).not.toContain("Komutların interneti");
  });

  it("limits the commands to a list the person adds to and takes from", async () => {
    current = setting({ network: "open", sites: [], default_sites: ["github.com"] });
    mocks.apiJson.mockImplementation(async (_service: string, method: string, _path: string, body?: { network?: "open" | "sites"; site?: string; allowed?: boolean }) => {
      if (method === "PUT" && body?.network) current = { ...current, network: body.network };
      if (method === "PUT" && body?.site) {
        if (body.site === "yok") throw Object.assign(new Error("409"), { status: 409, body: '{"error":"Geçerli bir site yaz, örneğin ornek.com."}' });
        current = { ...current, sites: body.allowed ? [body.site] : [] };
      }
      return structuredClone(current);
    });
    await render();
    const networkLine = () => container.querySelector("[data-sandbox-network-line]")?.textContent;
    const field = () => container.querySelector<HTMLInputElement>('input[aria-label="Eklenecek site"]')!;
    const type = async (text: string) => {
      await act(async () => {
        Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(field(), text);
        field().dispatchEvent(new Event("input", { bubbles: true }));
      });
      await act(async () => { field().form!.requestSubmit(); });
    };
    expect(networkLine()).toBe("Komutlar her siteye bağlanabilir. Bu seçim kafes açıkken geçerlidir.");
    expect(field()).toBeNull();
    expect(container.textContent).toContain("İnternet serbest");
    await act(async () => { choice("Yalnız liste").click(); });
    expect(puts().at(-1)![3]).toEqual({ network: "sites" });
    expect(container.textContent).not.toContain("İnternet serbest");
    expect(container.textContent).toContain("Komutlar listedeki bir siteye veri gönderebilir.");
    expect(container.querySelector("details:not([data-things-to-know])")?.textContent).toContain("github.com");
    await type("ornek.com");
    expect(puts().at(-1)![3]).toEqual({ site: "ornek.com", allowed: true });
    expect(field().value).toBe("");
    await type("yok");
    expect(container.querySelector('[role="alert"]')?.textContent).toBe("Geçerli bir site yaz, örneğin ornek.com.");
    expect(field().value).toBe("yok");
    await act(async () => { container.querySelector<HTMLButtonElement>('button[aria-label="ornek.com sitesini listeden çıkar"]')!.click(); });
    expect(puts().at(-1)![3]).toEqual({ site: "ornek.com", allowed: false });
    expect(container.querySelector('button[aria-label^="ornek.com"]')).toBeNull();
  });

  it("keeps the five things to know in a fold, plainly worded", async () => {
    await render();
    const fold = container.querySelector("[data-things-to-know]")!;
    expect(fold.querySelector("summary")?.textContent).toBe("Bilmen gerekenler");
    const items = [...fold.querySelectorAll("li")].map((li) => li.textContent ?? "");
    expect(items).toHaveLength(5);
    expect(items[0]).toBe("Deneme aşamasında: kazaları ve dikkatsiz komutları durdurur; kararlı bir saldırıyı henüz tam durdurmaz.");
    expect(items[1]).toMatch(/İnternet serbest/);
    expect(items[2]).toMatch(/git init/);
    expect(items[2]).toMatch(/go install/);
    expect(items[2]).toMatch(/sorulur/);
    expect(items[3]).toMatch(/Amadeus'un kendi klasöründe/);
    expect(items[3]).toMatch(/tam koruma değildir/);
    expect(items[4]).toMatch(/API anahtarların/);
    expect(fold.textContent).not.toContain("—");
  });
});
