import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { CustomizePage } from "@/components/app/customize/customize-page";

const mocks = vi.hoisted(() => ({ invoke: vi.fn() }));
vi.mock("@tauri-apps/api/core", () => ({ invoke: mocks.invoke, Channel: class {} }));

const skill = {
  id: "greet-1", name: "greet", description: "Selam ver", type: "prompt", source: "authored", repo_url: null, ref: null,
  source_path: null, tags: [], content: "x", connection: null, gateway_synced: true, cleanup_failed: false, active: true,
  created_at: "", updated_at: "", assigned_agent_count: 0, plugin_id: "demo-1",
};
const plugin = {
  id: "demo-1", name: "demo", description: "Deneme", version: "1.0.0", source: "https://example.com/acme/demo.git",
  commit: "bbbbbbb", trust: "talimat", skill_count: 1, active: true, cleanup_failed: false, created_at: "",
};
const inspection = {
  inspection_id: "i-abc", name: "demo", description: "Deneme eklentisi", version: "1.0.0",
  source: "https://example.com/acme/demo.git", commit: "b".repeat(40), trust: "desteklenmeyen",
  install: [{ kind: "skill", name: "greet", description: "Selam ver", path: "skills/greet/SKILL.md", chars: 42, missing_files: ["references/a.md"] }],
  skipped: [{ kind: "hook", name: "PreToolUse", detail: "matcher: Bash · touch x", reason: "çalıştırılmaz" }],
  warnings: ["Hook (PreToolUse, Bash): touch x"],
  sentences: ["Bu eklentinin program çalıştıran parçaları var. Bunlar KURULMAYACAK ve çalıştırılmayacak."],
};

const ok = (body: unknown) => Promise.resolve({ status: 200, body: JSON.stringify(body) });

describe("plugins in the Skills page", () => {
  let root: Root;
  let container: HTMLDivElement;
  let installed: boolean;
  let responses: Record<string, () => Promise<unknown>>;

  beforeEach(() => {
    installed = true;
    responses = {};
    mocks.invoke.mockReset();
    mocks.invoke.mockImplementation((_command: string, args: { method: string; path: string }) => {
      const override = responses[`${args.method} ${args.path}`];
      if (override) return override();
      if (args.path === "/skills") return ok(installed ? [skill] : []);
      if (args.path === "/plugins") return ok(installed ? [plugin] : []);
      return ok({});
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

  const text = () => document.body.textContent ?? "";
  const button = (label: string) => {
    const found = [...document.querySelectorAll<HTMLButtonElement>("button")].find((item) => item.textContent === label);
    if (!found) throw new Error(`Button not found: ${label}`);
    return found;
  };
  const render = async () => { await act(async () => { root.render(<CustomizePage onAgentDirtyChange={() => {}} onAgentLeave={() => {}} onAgentRoute={() => {}} onTabChange={() => {}} onTalk={() => {}} tab="skills" />); }); };
  const calls = (method: string, path: string) =>
    mocks.invoke.mock.calls.filter(([, args]) => args.method === method && args.path === path);

  async function inspect() {
    const add = button("Ekle");
    await act(async () => { add.dispatchEvent(new MouseEvent("pointerdown", { bubbles: true, button: 0 })); });
    await act(async () => [...document.querySelectorAll<HTMLElement>('[role="menuitem"]')].find((node) => node.textContent === "Adresten eklenti kur")!.click());
    const input = document.querySelector<HTMLInputElement>('[data-plugin-dialog] input')!;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, "https://example.com/acme/demo.git");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => button("İncele").click());
  }

  it("shows the summary before installing, then installs", async () => {
    installed = false;
    responses["POST /plugins/inspect"] = () => ok(inspection);
    responses["POST /plugins/install"] = () => { installed = true; return ok({ plugin, skills_installed: 1, commands_installed: 0, unsynced: 0 }); };
    await render();
    await inspect();
    expect(calls("POST", "/plugins/inspect")[0][1].body).toEqual({ source: "https://example.com/acme/demo.git" });
    expect(calls("POST", "/plugins/install")).toHaveLength(0);
    for (const part of [
      "Desteklenmeyen parçalar var (kurulmayacak)", "bbbbbbb", "Kurulacaklar", "greet", "42 karakter", "references/a.md",
      "Kurulmayacaklar", "PreToolUse", "çalıştırılmaz", "Uyarılar", "Hook (PreToolUse, Bash): touch x", "KURULMAYACAK",
    ]) expect(text()).toContain(part);

    await act(async () => button("Kur").click());
    expect(calls("POST", "/plugins/install")[0][1].body).toEqual({ inspection_id: "i-abc" });
    expect(text()).toContain("1 beceri kuruldu. Bir bota eklemedikçe çalışmaz.");
    expect(text()).toContain("eklenti: demo");
  });

  it("shows the text that would be installed, collapsed, with the same unseen notes as an update", async () => {
    installed = false;
    responses["POST /plugins/inspect"] = () => ok({
      ...inspection,
      install: [
        { ...inspection.install[0], body_lines: [{ text: "# greet" }, { text: "x".repeat(300), cut: true, chars: 450 }], body_truncated: true, more_lines: 40, not_fully_shown: true },
        { kind: "command", name: "kısa", description: "k", path: "commands/kisa.md", chars: 5, missing_files: [], body_lines: [{ text: "Merhaba." }], body_truncated: false, more_lines: 0, not_fully_shown: false },
      ],
    });
    await render();
    await inspect();
    const dialog = document.querySelector("[data-plugin-dialog]")!;
    expect(dialog.querySelector("[data-not-fully-shown-summary]")?.textContent).toBe("1 parçanın tamamı gösterilmedi");
    expect(dialog.querySelectorAll("[data-not-fully-shown]")).toHaveLength(1);
    expect(dialog.textContent).toContain("Kurulacak metni göster");
    const details = dialog.querySelectorAll("details");
    expect(details).toHaveLength(2);
    expect([...details].every((item) => !item.open)).toBe(true);
    expect(dialog.querySelector('pre[aria-label="greet kurulacak metin"]')?.textContent).toContain("# greet");
    expect(dialog.querySelector("[data-cut-mark]")?.textContent).toBe("… (satır kısaltıldı, 450 karakter)");
    expect(dialog.textContent).toContain("… 40 satır daha");
    expect(dialog.querySelector('pre[aria-label="kısa kurulacak metin"]')?.textContent).toBe("Merhaba.");
  });

  it("an older answer without the text still shows the summary", async () => {
    installed = false;
    responses["POST /plugins/inspect"] = () => ok(inspection);
    await render();
    await inspect();
    expect(document.querySelector("[data-plugin-dialog] details")).toBeNull();
    expect(text()).toContain("Kurulacaklar");
  });

  it("notes an unfinished update on the plugin row", async () => {
    responses["GET /plugins"] = () => ok([{ ...plugin, unfinished_update: true }]);
    await render();
    expect(text()).toContain("Yarım kalmış bir güncelleme var; 'Güncellemeyi denetle' ile tamamla.");
  });

  it("has no such note for a plugin that is fine", async () => {
    await render();
    expect(text()).not.toContain("Yarım kalmış");
  });

  it.each([
    [{ skills_installed: 2, commands_installed: 1, unsynced: 0 }, "2 beceri ve 1 komut kuruldu. Bir bota eklemedikçe çalışmaz."],
    [{ skills_installed: 0, commands_installed: 3, unsynced: 0 }, "3 komut kuruldu. Bir bota eklemedikçe çalışmaz."],
    [{ skills_installed: 1, commands_installed: 0, unsynced: 1 }, "1 parça eşitlenemedi; Amadeus servisi açılınca yeniden denenecek."],
  ])("counts what was installed: %j", async (counts, message) => {
    responses["POST /plugins/inspect"] = () => ok(inspection);
    responses["POST /plugins/install"] = () => ok({ plugin, ...counts });
    await render();
    await inspect();
    await act(async () => button("Kur").click());
    const status = document.querySelector('[data-plugin-dialog] [role="status"]')?.textContent ?? "";
    expect(status).toContain(message);
    expect(status).not.toContain("0 ");
    if (!counts.unsynced) expect(status).not.toContain("gateway");
  });

  it.each([["POST /plugins/inspect", "Depo alınamadı"], ["POST /plugins/install", "Bu eklenti zaten kurulu."]])(
    "shows the error from %s", async (route, message) => {
      responses["POST /plugins/inspect"] = () => ok(inspection);
      responses[route] = () => Promise.resolve({ status: 400, body: JSON.stringify({ message }) });
      await render();
      await inspect();
      if (route.endsWith("install")) await act(async () => button("Kur").click());
      expect(document.querySelector('[data-plugin-dialog] [role="alert"]')?.textContent).toBe(message);
      expect(text()).not.toContain("skill kuruldu");
    });

  it("lists plugins, notes their skills and disables one", async () => {
    await render();
    expect(text()).toContain("Eklentiler");
    expect(text()).toContain("eklenti: demo");
    expect(text()).toContain("bbbbbbb · 1 beceri");
    const toggle = document.querySelector<HTMLButtonElement>('[aria-label="demo: Devre dışı bırak"]')!;
    await act(async () => toggle.click());
    expect(calls("PATCH", "/plugins/demo-1")[0][1].body).toEqual({ active: false });
  });

  it("asks before removing a plugin", async () => {
    responses["DELETE /plugins/demo-1"] = () => { installed = false; return ok({ status: "deleted" }); };
    await render();
    const menu = document.querySelector<HTMLButtonElement>('[aria-label="demo menüsü"]')!;
    await act(async () => { menu.dispatchEvent(new MouseEvent("pointerdown", { bubbles: true, button: 0 })); menu.click(); });
    const item = [...document.querySelectorAll<HTMLElement>('[role="menuitem"]')].find((node) => node.textContent === "Kaldır")!;
    await act(async () => item.click());
    expect(text()).toContain("kaldırılsın mı?");
    expect(calls("DELETE", "/plugins/demo-1")).toHaveLength(0);
    await act(async () => button("Kaldır").click());
    expect(calls("DELETE", "/plugins/demo-1")).toHaveLength(1);
    expect(text()).not.toContain("Eklentiler");
  });
});
