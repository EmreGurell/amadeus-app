import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { PhoneNotificationsSection } from "@/components/app/settings-phone-notifications";
import { ApiError } from "@/lib/api";

const mocks = vi.hoisted(() => ({ apiJson: vi.fn(), servers: [] as Array<{ id: string; name: string; signed_in: boolean }> }));
vi.mock("@/lib/connection-client", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@/lib/connection-client")>()),
  useServers: () => ({ list: { default_env: "local", servers: mocks.servers }, error: false }),
}));
vi.mock("@/lib/api", async (importOriginal) => ({ ...(await importOriginal<typeof import("@/lib/api")>()), apiJson: mocks.apiJson }));

const SECRET_KEY = "-----BEGIN PRIVATE KEY-----\nSECRETKEYBODY\n-----END PRIVATE KEY-----\n";
const BOT_TOKEN = "123456:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA";
const CHAT = "987654321";

describe("Settings → Telefon bildirimleri", () => {
  let root: Root;
  let container: HTMLDivElement;
  let telegram: unknown;
  let apns: unknown;
  let calls: Array<{ method: string; path: string; body?: unknown }>;
  let handler: (method: string, path: string, body?: unknown) => unknown;

  const card = (name: string) => container.querySelector(`[data-phone-card="${name}"]`) as HTMLElement;
  const APPLE = "Apple (iPhone uygulaması)";
  const show = async () => { await act(async () => { root.render(<PhoneNotificationsSection />); }); };
  // Each channel is one row until its button opens the form.
  const render = async () => {
    await show();
    await act(async () => { for (const toggle of container.querySelectorAll<HTMLElement>("[aria-expanded=false]")) toggle.click(); });
  };
  const button = (scope: HTMLElement, text: RegExp) => [...scope.querySelectorAll("button")].find((b) => text.test(b.textContent ?? ""))!;
  const field = (scope: HTMLElement, label: string) => scope.querySelector(`#${CSS.escape([...scope.querySelectorAll("label")].find((l) => l.textContent === label)!.htmlFor)}`) as HTMLInputElement;
  const type = async (input: HTMLInputElement, value: string) => {
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, value);
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
  };
  const click = async (el: HTMLElement) => { await act(async () => { el.click(); }); };

  beforeEach(() => {
    telegram = { configured: false };
    apns = { configured: false, source: null, devices: 0 };
    calls = [];
    handler = () => undefined;
    mocks.apiJson.mockReset().mockImplementation(async (_s: string, method: string, path: string, body?: unknown) => {
      calls.push({ method, path, body });
      const custom = handler(method, path, body);
      if (custom !== undefined) return custom;
      if (method === "GET" && path === "/push/telegram") return structuredClone(telegram);
      if (method === "GET" && path === "/push/apns") return structuredClone(apns);
      throw new Error(`unexpected ${method} ${path}`);
    });
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  });
  afterEach(async () => { await act(async () => root.unmount()); document.body.innerHTML = ""; });

  it("announces a backend that cannot be reached as an alert", async () => {
    handler = (method, path) => { if (method === "GET" && path === "/push/apns") throw new Error("ağ yok"); return undefined; };
    await render();
    const alert = card(APPLE).querySelector('[role="alert"]');
    expect(alert).not.toBeNull();
    expect(alert!.textContent).toContain("Tekrar dene");
  });

  it("is one row per channel until it is opened", async () => {
    telegram = { configured: true, chat_label: "Telegram sohbeti" };
    await show();
    expect(container.querySelector("input")).toBeNull();
    expect(button(card("Telegram"), /./).textContent).toBe("Ayarla");
    expect(button(card(APPLE), /./).textContent).toBe("Kur");
    await click(button(card(APPLE), /^Kur$/));
    expect(card(APPLE).querySelector("input")).not.toBeNull();
    expect(card("Telegram").querySelector("input")).toBeNull();
  });

  it("explains when notices go and that only a fixed sentence is sent", async () => {
    await render();
    expect(container.textContent).toContain("onay beklerken");
    expect(container.textContent).toContain("zamanlanmış işin sonucu");
    expect(container.textContent).toContain("yalnız sabit bir cümle");
  });

  it("words the states of both cards, with the phone count", async () => {
    await render();
    expect(card("Telegram").querySelector('[role="status"]')?.textContent).toBe("Kurulu değil");
    expect(card(APPLE).querySelector('[role="status"]')?.textContent).toBe("Kurulu değil");
    expect(card(APPLE).textContent).toContain("Kayıtlı telefon: 0");
    telegram = { configured: true, chat_label: "Telegram sohbeti" };
    apns = { configured: true, source: "settings", devices: 2, broken: true, reason: "Apple anahtarı reddetti" };
    await act(async () => { root.unmount(); });
    root = createRoot(container);
    await render();
    expect(card("Telegram").querySelector('[role="status"]')?.textContent).toBe("Kurulu");
    expect(card(APPLE).querySelector('[role="status"]')?.textContent).toBe("Sorun var: Apple anahtarı reddetti");
    expect(card(APPLE).textContent).toContain("Kayıtlı telefon: 2");
  });

  it("telegram: save sends the values, empties the fields, updates the status and leaves no secret in the DOM", async () => {
    handler = (method, path) => {
      if (method === "PUT" && path === "/push/telegram") { telegram = { configured: true, chat_label: "Telegram sohbeti" }; return structuredClone(telegram); }
      return undefined;
    };
    await render();
    const scope = card("Telegram");
    expect(button(scope, /^Kaydet$/).disabled).toBe(true);
    await type(field(scope, "Bot anahtarı"), BOT_TOKEN);
    await type(field(scope, "Sohbet numarası"), CHAT);
    await act(async () => { button(scope, /^Kaydet$/).click(); });
    expect(calls.find((c) => c.method === "PUT")?.body).toEqual({ bot_token: BOT_TOKEN, chat_id: CHAT });
    expect(field(scope, "Bot anahtarı").value).toBe("");
    expect(field(scope, "Sohbet numarası").value).toBe("");
    expect(scope.querySelector('[role="status"]')?.textContent).toBe("Kurulu");
    expect(container.innerHTML).not.toContain(BOT_TOKEN);
    expect(container.innerHTML).not.toContain(CHAT);
  });

  it("telegram: test shows the Turkish result; a failed save keeps the fields", async () => {
    telegram = { configured: true, chat_label: "Telegram sohbeti" };
    handler = (method, path) => {
      if (method === "POST" && path === "/push/telegram/test") return { ok: false, reason: "Bot token geçersiz." };
      if (method === "PUT") throw new ApiError(400, JSON.stringify({ message: "Bot token biçimi geçersiz." }));
      return undefined;
    };
    await render();
    const scope = card("Telegram");
    await act(async () => { button(scope, /Deneme bildirimi/).click(); });
    expect(scope.textContent).toContain("Bot token geçersiz.");
    await type(field(scope, "Bot anahtarı"), "bozuk");
    await type(field(scope, "Sohbet numarası"), CHAT);
    await act(async () => { button(scope, /^Kaydet$/).click(); });
    expect(scope.textContent).toContain("Bot token biçimi geçersiz.");
    expect(field(scope, "Sohbet numarası").value).toBe(CHAT);
  });

  it("buttons lock while an action runs", async () => {
    telegram = { configured: true, chat_label: "Telegram sohbeti" };
    let finish!: (value: unknown) => void;
    handler = (method, path) => {
      if (method === "POST" && path === "/push/telegram/test") return new Promise((resolve) => { finish = resolve; });
      return undefined;
    };
    await render();
    const scope = card("Telegram");
    await act(async () => { button(scope, /Deneme bildirimi/).click(); });
    for (const b of scope.querySelectorAll("button")) expect((b as HTMLButtonElement).disabled).toBe(true);
    await act(async () => { finish({ ok: true }); });
    expect(scope.textContent).toContain("Deneme bildirimi gönderildi.");
    expect(button(scope, /Deneme bildirimi/).disabled).toBe(false);
  });

  it("telegram: remove asks first", async () => {
    telegram = { configured: true, chat_label: "Telegram sohbeti" };
    handler = (method, path) => {
      if (method === "DELETE" && path === "/push/telegram") { telegram = { configured: false }; return { ok: true }; }
      return undefined;
    };
    await render();
    await click(button(card("Telegram"), /^Kaldır$/));
    expect(calls.some((c) => c.method === "DELETE")).toBe(false);
    const confirm = [...document.body.querySelectorAll("button")].filter((b) => /^Kaldır$/.test(b.textContent ?? "")).pop()!;
    await click(confirm);
    expect(calls.some((c) => c.method === "DELETE" && c.path === "/push/telegram")).toBe(true);
    expect(card("Telegram").querySelector('[role="status"]')?.textContent).toBe("Kurulu değil");
  });

  it("apple: the .p8 text is read, only the file name shows, and nothing stays after save", async () => {
    handler = (method, path) => {
      if (method === "PUT" && path === "/push/apns") { apns = { configured: true, source: "settings", devices: 1 }; return structuredClone(apns); }
      return undefined;
    };
    await render();
    const scope = card(APPLE);
    const input = scope.querySelector('input[type="file"]') as HTMLInputElement;
    const file = new File([SECRET_KEY], "AuthKey_ABC123DEFG.p8");
    Object.defineProperty(input, "files", { value: [file], configurable: true });
    await act(async () => { input.dispatchEvent(new Event("change", { bubbles: true })); });
    expect(scope.querySelector("[data-apns-file]")?.textContent).toBe("AuthKey_ABC123DEFG.p8");
    expect(container.innerHTML).not.toContain("SECRETKEYBODY");
    await type(field(scope, "Anahtar kimliği (Key ID)"), "ABC123DEFG");
    await type(field(scope, "Ekip kimliği (Team ID)"), "TEAM123456");
    await act(async () => { button(scope, /^Kaydet$/).click(); });
    expect(calls.find((c) => c.method === "PUT")?.body).toEqual({ key_p8: SECRET_KEY, key_id: "ABC123DEFG", team_id: "TEAM123456" });
    expect(scope.querySelector("[data-apns-file]")?.textContent).toBe("Dosya seçilmedi");
    expect((field(scope, "Anahtar kimliği (Key ID)")).value).toBe("");
    expect(container.innerHTML).not.toContain("SECRETKEYBODY");
    expect(scope.querySelector('[role="status"]')?.textContent).toBe("Kurulu");
  });

  it("apple: a huge file is refused before anything is read into state", async () => {
    await render();
    const scope = card(APPLE);
    const input = scope.querySelector('input[type="file"]') as HTMLInputElement;
    Object.defineProperty(input, "files", { value: [new File(["x".repeat(20000)], "big.p8")], configurable: true });
    await act(async () => { input.dispatchEvent(new Event("change", { bubbles: true })); });
    expect(scope.textContent).toContain("anahtar dosyasına benzemiyor");
    expect(scope.querySelector("[data-apns-file]")?.textContent).toBe("Dosya seçilmedi");
  });

  it("apple: test result says how many phones got it", async () => {
    apns = { configured: true, source: "settings", devices: 2 };
    handler = (method, path) => (method === "POST" && path === "/push/apns/test" ? { ok: true, sent: 2 } : undefined);
    await render();
    await act(async () => { button(card(APPLE), /Deneme bildirimi/).click(); });
    expect(card(APPLE).textContent).toContain("Deneme bildirimi 2 telefona gönderildi.");
  });

  it("apple: a server-set key locks the fields and says so", async () => {
    apns = { configured: true, source: "env", devices: 1 };
    await render();
    const scope = card(APPLE);
    expect(scope.textContent).toContain("Sunucu ayarından kurulmuş");
    for (const input of scope.querySelectorAll("input")) expect((input as HTMLInputElement).disabled).toBe(true);
    expect(button(scope, /^Kaydet$/).disabled).toBe(true);
    expect(button(scope, /^Kaldır$/).disabled).toBe(true);
    expect(button(scope, /Deneme bildirimi/).disabled).toBe(false);
  });

  it("an older backend (404) says it is not supported and does not throw", async () => {
    mocks.apiJson.mockReset().mockRejectedValue(new ApiError(404, "{}"));
    await render();
    expect(card("Telegram").textContent).toContain("Bu sunucu sürümü desteklemiyor.");
    expect(card(APPLE).textContent).toContain("Bu sunucu sürümü desteklemiyor.");
  });

  it("shows the setup steps in a collapsible", async () => {
    await render();
    const details = card("Telegram").querySelector("details")!;
    expect(details.querySelector("summary")?.textContent).toBe("Nasıl kurulur?");
    expect(details.querySelectorAll("li")).toHaveLength(4);
    expect(card(APPLE).querySelector("details summary")?.textContent).toBe("Nasıl kurulur?");
  });

  it("reads and writes the chosen server's channels, with nothing typed for this computer carried over", async () => {
    mocks.servers = [{ id: "remote", name: "Test sunucu", signed_in: true }];
    try {
      await render();
      await type(field(card("Telegram"), "Bot anahtarı"), BOT_TOKEN);
      const select = container.querySelector<HTMLSelectElement>('[aria-label="Bildirim ortamı"]')!;
      mocks.apiJson.mockClear();
      await act(async () => { select.value = "remote"; select.dispatchEvent(new Event("change", { bubbles: true })); });
      expect(mocks.apiJson.mock.calls.map((call) => call[call.length - 1])).toEqual(["remote", "remote"]);
      await render();
      expect(field(card("Telegram"), "Bot anahtarı").value).toBe("");
      await type(field(card("Telegram"), "Bot anahtarı"), BOT_TOKEN);
      await type(field(card("Telegram"), "Sohbet numarası"), CHAT);
      handler = (method) => method === "PUT" ? { configured: true, chat_label: "…321" } : undefined;
      await click(button(card("Telegram"), /Kaydet/));
      const put = mocks.apiJson.mock.calls.find((call) => call[1] === "PUT")!;
      expect(put[put.length - 1]).toBe("remote");
    } finally { mocks.servers = []; }
  });
});
