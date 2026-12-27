import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { ClaudeSettingsDialog } from "@/components/app/customize/claude-settings-dialog";
import {
  claudeSettingsErrorText, importBody, initialChoice, summarize,
  type ClaudeConnectionRow, type ClaudeSettingsList,
} from "@/lib/claude-settings";
import { ApiError } from "@/lib/api";

const mocks = vi.hoisted(() => ({ invoke: vi.fn() }));
vi.mock("@tauri-apps/api/core", () => ({ invoke: mocks.invoke, Channel: class {} }));

const SECRET = "literal-secret-should-never-be-here";

const stdio: ClaudeConnectionRow = {
  id: "c1", server: "files", scope: "genel", transport: "stdio", supported: true, command_line: "npx -y @x/files@1.2.3",
  fields: [{ name: "API_KEY", secret: true }, { name: "LOG_LEVEL", secret: false }, { name: "REF", secret: true }],
  warnings: ["Sürümü sabitlenmemiş."], stored_fields: ["API_KEY", "LOG_LEVEL"], status: "yeni",
};
const http: ClaudeConnectionRow = {
  id: "c2", server: "remote", scope: "~/work/app", transport: "http", supported: true, url: "https://mcp.example.com/sse", host: "mcp.example.com",
  fields: [], warnings: [], stored_fields: [], status: "yeni",
};
const there: ClaudeConnectionRow = { ...http, id: "c3", server: "known", status: "var" };
const broken: ClaudeConnectionRow = {
  id: "c4", server: "broken", scope: "genel", transport: "stdio", supported: false, reason: "komut bir kabuk", command_line: "bash -c ls",
  fields: [], warnings: [], stored_fields: [], status: "yeni",
};

const LIST: ClaudeSettingsList = {
  skills: [
    { id: "alpha", name: "alpha", description: "Alpha açıklaması", chars: 80, has_extra_files: false, warnings: [], status: "yeni" },
    { id: "beta", name: "beta", description: "Beta açıklaması", chars: 90, has_extra_files: true, warnings: [], status: "yeni" },
    { id: "same", name: "same", description: "Aynısı", chars: 70, has_extra_files: false, warnings: [], status: "ayni" },
    { id: "clash", name: "clash", description: "Çakışan", chars: 70, has_extra_files: false, warnings: [], status: "ad_cakisiyor" },
  ],
  connections: [stdio, http, there, broken],
  skipped: [{ kind: "skill", name: "huge", reason: "çok büyük" }],
  truncated: false,
  digest: "digest-1",
};

describe("claude settings client", () => {
  it("says a plain sentence for 403 and 404 and never shows a raw body", () => {
    expect(claudeSettingsErrorText(new ApiError(403, "{}"))).toContain("yalnız bu bilgisayardaki uygulamadan");
    expect(claudeSettingsErrorText(new ApiError(404, "Cannot GET"))).toContain("desteklemiyor");
    expect(claudeSettingsErrorText(new ApiError(409, JSON.stringify({ message: "Dosyalar değişti; listeyi yenile." })))).toBe("Dosyalar değişti; listeyi yenile.");
    expect(claudeSettingsErrorText(new ApiError(500, "<html>boom</html>"))).toBe("İstek tamamlanamadı.");
  });

  it("builds nothing from an untouched list and keeps the stored choice by default", () => {
    expect(importBody(LIST, new Set(), new Set(), {})).toEqual({ digest: "digest-1", skills: [], connections: [] });
    const body = importBody(LIST, new Set(["alpha", "same"]), new Set(["c1", "c3", "c4"]), {});
    // Rows that are already there or unsupported never go out, even if they were in the set.
    expect(body).toEqual({ digest: "digest-1", skills: ["alpha"], connections: [{ id: "c1", use_stored: ["API_KEY", "LOG_LEVEL"] }] });
  });

  it("sends a typed value instead of the stored one, and nothing for an empty field", () => {
    const choice = { ...initialChoice(stdio), useStored: { API_KEY: false, LOG_LEVEL: false }, values: { API_KEY: "typed", LOG_LEVEL: "debug", REF: "" } };
    expect(importBody(LIST, new Set(), new Set(["c1"]), { c1: choice }).connections).toEqual([{ id: "c1", values: { API_KEY: "typed", LOG_LEVEL: "debug" } }]);
    expect(importBody(LIST, new Set(), new Set(["c1"]), { c1: { ...initialChoice(stdio), useStored: { API_KEY: false, LOG_LEVEL: false } } }).connections).toEqual([{ id: "c1" }]);
  });

  it("summarizes failures, empty secrets and connections without a token", () => {
    const body = importBody(LIST, new Set(["alpha", "clash"]), new Set(["c1", "c2"]), {});
    const summary = summarize(LIST, {
      skills: [{ id: "alpha", ok: true, skill_id: "alpha-1", name: "alpha" }, { id: "clash", ok: false, error: "Eklenemedi." }],
      connections: [{ id: "c1", ok: true, skill_id: "files-1", name: "files" }, { id: "c2", ok: true, skill_id: "remote-1", name: "remote" }],
    }, body);
    expect(summary.added).toBe(3);
    expect(summary.failed).toEqual([{ id: "clash", name: "clash", error: "Eklenemedi." }]);
    // files: REF is a secret field with nothing in it; remote asks for no token at all.
    expect(summary.needsValue).toEqual(["files"]);
    expect(summary.needsSignIn).toEqual(["remote"]);
  });
});

describe("Claude Code import window", () => {
  let root: Root;
  let container: HTMLDivElement;
  let routes: Record<string, () => Promise<unknown>>;
  let list: ClaudeSettingsList;
  let onImported: ReturnType<typeof vi.fn>;
  let onOpenChange: ReturnType<typeof vi.fn>;

  const reply = (body: unknown, status = 200) => Promise.resolve({ status, body: JSON.stringify(body) });
  const calls = (method: string, path: string) => mocks.invoke.mock.calls.filter(([, args]) => args.method === method && args.path === path);
  const text = () => document.body.textContent ?? "";
  const flush = () => act(async () => { await Promise.resolve(); await Promise.resolve(); });
  const button = (label: string) => {
    const found = [...document.querySelectorAll<HTMLButtonElement>("button")].find((item) => item.textContent?.startsWith(label));
    if (!found) throw new Error(`Button not found: ${label}`);
    return found;
  };
  const box = (label: string) => {
    const found = document.querySelector<HTMLInputElement>(`input[aria-label="${label}"]`);
    if (!found) throw new Error(`Control not found: ${label}`);
    return found;
  };
  const click = (element: HTMLElement) => act(async () => element.click());
  const type = (input: HTMLInputElement, value: string) => act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, value);
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
  const show = async (open = true) => {
    await act(async () => { root.render(<ClaudeSettingsDialog onImported={onImported as never} onOpenChange={onOpenChange as never} open={open} />); });
    await flush();
  };

  beforeEach(() => {
    list = LIST;
    routes = {};
    onImported = vi.fn().mockResolvedValue(undefined);
    onOpenChange = vi.fn();
    mocks.invoke.mockReset();
    mocks.invoke.mockImplementation((_command: string, args: { method: string; path: string }) => {
      const override = routes[`${args.method} ${args.path}`];
      if (override) return override();
      if (args.method === "GET" && args.path === "/claude-settings") return reply(list);
      if (args.method === "GET" && args.path === "/agents") return reply([{ id: "agent-1", name: "Kodcu" }]);
      return reply({});
    });
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  });
  afterEach(async () => {
    await act(async () => root.unmount());
    document.body.innerHTML = "";
  });

  it("opens with nothing ticked, counts both groups and disables rows that cannot be taken", async () => {
    await show();
    expect(text()).toContain("Kopyaları eklenir; Claude Code'daki ayarların değişmez.");
    expect(text()).toContain("İzinler, hook'lar ve botlar aktarılmaz.");
    expect(text()).toContain("Beceriler (4)");
    expect(text()).toContain("Bağlantılar (4)");
    expect([...document.querySelectorAll<HTMLInputElement>('input[type="checkbox"]')].some((input) => input.checked)).toBe(false);
    expect(box("same becerisini seç").disabled).toBe(true);
    expect(box("known bağlantısını seç (~/work/app)").disabled).toBe(true);
    expect(box("broken bağlantısını seç (genel)").disabled).toBe(true);
    expect(text()).toContain("Zaten var");
    expect(text()).toContain("Desteklenmiyor: komut bir kabuk");
    expect(text()).toContain("Okunamayanlar (1)");
    expect(button("Aktar").disabled).toBe(true);
  });

  it("select all takes only the rows that can be taken, and search narrows both lists", async () => {
    await show();
    await click(box("Becerilerin tümünü seç"));
    expect(["alpha", "beta", "clash"].map((name) => box(`${name} becerisini seç`).checked)).toEqual([true, true, true]);
    expect(box("same becerisini seç").checked).toBe(false);
    expect(button("Aktar").textContent).toBe("Aktar (3)");
    await click(box("Becerilerin tümünü seç"));
    expect(button("Aktar").disabled).toBe(true);
    await type(document.querySelector<HTMLInputElement>('input[aria-label="Ara"]')!, "beta");
    expect(text()).toContain("Beceriler (1)");
    expect(text()).toContain("Bağlantılar (0)");
  });

  it("shows a ticked connection's command line, warnings and fields; a stored secret is used unless another is typed", async () => {
    await show();
    expect(text()).not.toContain("npx -y @x/files");
    await click(box("files bağlantısını seç (genel)"));
    expect(text()).toContain("npx -y @x/files@1.2.3");
    expect(text()).toContain("Sürümü sabitlenmemiş.");
    expect(box("files · API_KEY: Claude Code'daki değer kullanılacak").checked).toBe(true);
    // The stored one has no input; the others do, secrets as password fields.
    expect(document.querySelector('input[aria-label="files · API_KEY"]')).toBeNull();
    expect(box("files · REF").type).toBe("password");
    await click(box("files · LOG_LEVEL: Claude Code'daki değer kullanılacak"));
    expect(box("files · LOG_LEVEL").type).toBe("text");
    expect(box("files · LOG_LEVEL").value).toBe("");
    await click(box("files · API_KEY: Claude Code'daki değer kullanılacak"));
    expect(box("files · API_KEY").type).toBe("password");
    await type(box("files · API_KEY"), "typed-key");
    await click(button("Aktar"));
    expect(calls("POST", "/claude-settings/import")[0][1].body).toEqual({
      digest: "digest-1", skills: [], connections: [{ id: "c1", values: { API_KEY: "typed-key" } }],
    });
  });

  it("imports, gives the added skills to the chosen bot, reports failures and needed values", async () => {
    routes["POST /claude-settings/import"] = () => reply({
      skills: [{ id: "alpha", ok: true, skill_id: "alpha-1", name: "alpha" }, { id: "beta", ok: false, error: "Eklenemedi." }],
      connections: [{ id: "c1", ok: true, skill_id: "files-1", name: "files" }],
    });
    await show();
    await click(box("alpha becerisini seç"));
    await click(box("beta becerisini seç"));
    await click(box("files bağlantısını seç (genel)"));
    expect(text()).toContain("Bir bota verilene kadar beceri çalışmaz.");
    const select = document.querySelector<HTMLSelectElement>("#claude-settings-agent")!;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, "value")!.set!.call(select, "agent-1");
      select.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await click(button("Aktar"));
    await flush();
    expect(calls("POST", "/claude-settings/import")[0][1].body).toEqual({
      digest: "digest-1", skills: ["alpha", "beta"], connections: [{ id: "c1", use_stored: ["API_KEY", "LOG_LEVEL"] }],
    });
    // Only what was added goes to the bot, through the single-assignment endpoint.
    expect(calls("POST", "/agents/agent-1/skills/alpha-1")).toHaveLength(1);
    expect(mocks.invoke.mock.calls.filter(([, args]) => String(args.path).startsWith("/agents/agent-1/skills/"))).toHaveLength(1);
    expect(onImported).toHaveBeenCalledTimes(1);
    expect(text()).toContain("2 öğe eklendi.");
    expect(text()).toContain("Beceriler Kodcu adlı bota verildi.");
    expect(text()).toContain("Eklenemeyenler");
    expect(text()).toContain("beta: Eklenemedi.");
    expect(text()).toContain("Değer girmen gereken bağlantılar: files");
    expect(button("Kapat")).toBeTruthy();
  });

  it("tells which skills the bot could not get", async () => {
    routes["POST /claude-settings/import"] = () => reply({ skills: [{ id: "alpha", ok: true, skill_id: "alpha-1", name: "alpha" }], connections: [] });
    routes["POST /agents/agent-1/skills/alpha-1"] = () => reply({ message: "yok" }, 404);
    await show();
    await click(box("alpha becerisini seç"));
    const select = document.querySelector<HTMLSelectElement>("#claude-settings-agent")!;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, "value")!.set!.call(select, "agent-1");
      select.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await click(button("Aktar"));
    await flush();
    expect(text()).toContain("Şu beceriler Kodcu adlı bota verilemedi: alpha");
  });

  it("does not submit twice while the first request runs", async () => {
    let finish: (value: unknown) => void = () => undefined;
    routes["POST /claude-settings/import"] = () => new Promise((resolve) => { finish = resolve; });
    await show();
    await click(box("alpha becerisini seç"));
    const submit = button("Aktar");
    await click(submit);
    await click(submit);
    expect(calls("POST", "/claude-settings/import")).toHaveLength(1);
    expect(button("Aktar").disabled).toBe(true);
    // The window cannot be closed under a running import.
    await click(button("Vazgeç"));
    expect(onOpenChange).not.toHaveBeenCalled();
    await act(async () => finish({ status: 200, body: JSON.stringify({ skills: [{ id: "alpha", ok: true, skill_id: "a-1", name: "alpha" }], connections: [] }) }));
    await flush();
    expect(text()).toContain("1 öğe eklendi.");
  });

  it("a changed file (409) shows the sentence and reads the list again on retry", async () => {
    routes["POST /claude-settings/import"] = () => reply({ message: "Dosyalar değişti; listeyi yenile." }, 409);
    await show();
    await click(box("alpha becerisini seç"));
    await click(button("Aktar"));
    await flush();
    expect(text()).toContain("Dosyalar değişti; listeyi yenile.");
    expect(onImported).not.toHaveBeenCalled();
    await click(button("Yeniden dene"));
    await flush();
    expect(calls("GET", "/claude-settings")).toHaveLength(2);
    expect(box("alpha becerisini seç").checked).toBe(false);
  });

  it("says a plain sentence on 403 and on 404", async () => {
    routes["GET /claude-settings"] = () => reply({ message: "Forbidden" }, 403);
    await show();
    expect(text()).toContain("Claude Code ayarları yalnız bu bilgisayardaki uygulamadan okunabilir.");
    expect(text()).not.toContain("Forbidden");
    await show(false);
    routes["GET /claude-settings"] = () => reply("Cannot GET /claude-settings", 404);
    await show(true);
    expect(text()).toContain("Bu sürüm Claude Code aktarımını desteklemiyor.");
  });

  it("shows an empty state for a computer without Claude Code files", async () => {
    list = { skills: [], connections: [], skipped: [], truncated: false, digest: "d" };
    await show();
    expect(text()).toContain("Beceriler (0)");
    expect(text()).toContain("Bağlantılar (0)");
    expect(text()).toContain("Bulunamadı.");
    expect(button("Aktar").disabled).toBe(true);
  });

  it("drops a late answer after the window closed, and forgets typed secrets", async () => {
    let finish: (value: unknown) => void = () => undefined;
    await show();
    await click(box("files bağlantısını seç (genel)"));
    await click(box("files · API_KEY: Claude Code'daki değer kullanılacak"));
    await type(box("files · API_KEY"), SECRET);
    await show(false);
    expect(document.body.textContent).not.toContain("Beceriler (");
    // Closed while the list is still being read: the answer arrives to nobody.
    routes["GET /claude-settings"] = () => new Promise((resolve) => { finish = resolve; });
    await show(true);
    await show(false);
    await act(async () => finish({ status: 200, body: JSON.stringify(list) }));
    await flush();
    expect(document.body.textContent).not.toContain("Beceriler (");
    routes["GET /claude-settings"] = () => reply(list);
    await show(true);
    await click(box("files bağlantısını seç (genel)"));
    await click(box("files · API_KEY: Claude Code'daki değer kullanılacak"));
    expect(box("files · API_KEY").value).toBe("");
  });

  it("gives its controls accessible names", async () => {
    await show();
    expect(document.querySelector('[role="dialog"]')?.getAttribute("aria-label")).toBe("Claude Code'dan aktar");
    for (const input of document.querySelectorAll<HTMLInputElement>("input")) {
      expect(input.getAttribute("aria-label") ?? input.closest("label")?.textContent).toBeTruthy();
    }
  });
});
