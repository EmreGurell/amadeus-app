import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { StoreTab } from "@/components/app/customize/store-tab";

const mocks = vi.hoisted(() => ({ invoke: vi.fn() }));
vi.mock("@tauri-apps/api/core", () => ({ invoke: mocks.invoke, Channel: class {} }));

const entry = (name: string, status: string, extra: Record<string, unknown> = {}) => ({
  name, description: `${name} açıklaması`, version: null, status, extras: [], ...extra,
});
const list = (extra: Record<string, unknown> = {}) => ({
  id: "my-list-1", name: "my-list", source: "https://example.com/acme/skills.git", source_url: "https://example.com/acme/skills.git",
  source_ref: null, source_subdir: null, commit: "ddddddd", plugin_count: 3, omitted: 0, invalid: 0,
  created_at: "", refreshed_at: "",
  plugins: [entry("office", "kurulabilir"), entry("pdf-only", "kurulu", { installed_plugin_id: "pdf-only-1" }), entry("from-npm", "desteklenmiyor", { reason: "\"npm\" kaynağı desteklenmiyor." })],
  ...extra,
});
const inspection = {
  inspection_id: "i-list", name: "office", description: "Docs", version: null,
  source: "https://example.com/acme/skills.git", commit: "d".repeat(40), trust: "talimat",
  install: [{ kind: "skill", name: "docx", description: "docx skill", path: "skills/docx/SKILL.md", chars: 40, missing_files: [] }],
  skipped: [{ kind: "skill", name: "pdf", detail: "skills/pdf/SKILL.md", reason: "bu eklentinin parçası değil" }],
  warnings: [], sentences: ["Bu eklenti yalnız talimat metni ekler."],
};

const ok = (body: unknown) => Promise.resolve({ status: 200, body: JSON.stringify(body) });
const fail = (status: number, message: string) => Promise.resolve({ status, body: JSON.stringify({ message }) });

describe("the plugin store", () => {
  let root: Root;
  let container: HTMLDivElement;
  let lists: ReturnType<typeof list>[];
  let responses: Record<string, () => Promise<unknown>>;

  beforeEach(() => {
    lists = [];
    responses = {};
    mocks.invoke.mockReset();
    mocks.invoke.mockImplementation((_command: string, args: { method: string; path: string }) => {
      const override = responses[`${args.method} ${args.path}`];
      if (override) return override();
      if (args.method === "GET" && args.path === "/plugins/marketplaces") return ok(lists);
      if (args.path === "/skills" || args.path === "/plugins") return ok([]);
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
    const found = [...document.querySelectorAll<HTMLButtonElement>("button")].find((item) => item.textContent === label || item.getAttribute("aria-label") === label);
    if (!found) throw new Error(`Button not found: ${label}`);
    return found;
  };
  const render = async (query = "") => {
    await act(async () => { root.render(<StoreTab query={query} />); });
    const folded = document.querySelector<HTMLButtonElement>('button[aria-expanded="false"]');
    if (folded) await act(async () => folded.click());
  };
  const calls = (method: string, path: string) => mocks.invoke.mock.calls.filter(([, args]) => args.method === method && args.path === path);
  const type = async (input: HTMLInputElement, value: string) => {
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, value);
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
  };
  const section = () => document.querySelector<HTMLElement>('section[aria-label="Listeler"]')!;

  it("starts with no lists and no network: only local reads happen", async () => {
    await render();
    expect(section().textContent).toContain("Listeler");
    expect(section().textContent).toContain("Henüz liste yok.");
    expect(button("Liste ekle…")).toBeTruthy();
    expect(mocks.invoke.mock.calls.every(([, args]) => args.method === "GET")).toBe(true);
  });

  it("adds a list by address, says the person added it, and installs nothing", async () => {
    responses["POST /plugins/marketplaces"] = () => { lists = [list()]; return ok(list()); };
    await render();
    await act(async () => button("Liste ekle…").click());
    expect(document.body.textContent).toContain("Listeyi sen ekledin; içindekileri Amadeus incelemedi.");
    expect(calls("POST", "/plugins/marketplaces")).toHaveLength(0);
    await type(document.querySelector<HTMLInputElement>('[data-list-dialog] input')!, " https://example.com/acme/skills.git ");
    await act(async () => button("Ekle").click());
    expect(calls("POST", "/plugins/marketplaces")[0][1].body).toEqual({ source: "https://example.com/acme/skills.git" });
    expect(section().textContent).toContain("my-list");
    expect(section().textContent).toContain("3 eklenti");
    expect(section().textContent).toContain("https://example.com/acme/skills.git");
    expect(section().textContent).toContain("Listeyi sen ekledin; içindekileri Amadeus incelemedi.");
    expect(calls("POST", "/plugins/inspect")).toHaveLength(0);
    expect(calls("POST", "/plugins/install")).toHaveLength(0);
  });

  it("shows a plain error and keeps the dialog open when adding fails", async () => {
    responses["POST /plugins/marketplaces"] = () => fail(400, "Bu adreste .claude-plugin/marketplace.json yok; bu bir eklenti listesi değil.");
    await render();
    await act(async () => button("Liste ekle…").click());
    await type(document.querySelector<HTMLInputElement>('[data-list-dialog] input')!, "https://example.com/acme/none.git");
    await act(async () => button("Ekle").click());
    expect(document.querySelector('[data-list-dialog] [role="alert"]')?.textContent).toContain("bu bir eklenti listesi değil");
    expect(section().textContent).toContain("Henüz liste yok.");
  });

  it("an entry another installed plugin already holds says which, and has no Kur… button", async () => {
    lists = [list({ plugins: [entry("xlsx-only", "kurulu", { covered_by: "office" }), entry("pdf-only", "kurulu", { installed_plugin_id: "p1" })] })];
    await render();
    const rows = [...document.querySelectorAll("[data-list-entry]")].map((row) => row.textContent ?? "");
    expect(rows[0]).toContain("Kurulu (office ile)");
    expect(rows[0]).not.toContain("Kur…");
    expect(rows[1]).toContain("Kurulu");
    expect(rows[1]).not.toContain("ile)");
  });

  const names = () => [...document.querySelectorAll("[data-list-entry] span[title]")].map((row) => row.textContent);

  it("lists the entries with their state; what cannot be installed here waits behind a button, with its reason", async () => {
    lists = [list()];
    await render();
    const rows = () => [...document.querySelectorAll("[data-list-entry]")].map((row) => row.textContent ?? "");
    expect(rows()).toHaveLength(2);
    expect(rows()[0]).toContain("office açıklaması");
    expect(rows()[0]).toContain("Kur…");
    expect(rows()[1]).toContain("Kurulu");
    expect(rows()[1]).not.toContain("Kur…");
    await act(async () => button("Burada kurulamayan 1 eklentiyi göster").click());
    expect(rows()[2]).toContain('Burada kurulamaz: "npm" kaynağı desteklenmiyor.');
    expect(rows()[2]).not.toContain("Kur…");
  });

  it("searches every list by name and description, and shows a long list a page at a time", async () => {
    const many = Array.from({ length: 40 }, (_, n) => entry(`tool-${n}`, "kurulabilir", { description: n === 7 ? "özel nokta" : "genel" }));
    lists = [list({ plugin_count: 40, plugins: many }), list({ id: "other-1", name: "other", source_url: "https://example.com/other", plugins: [entry("tool-ek", "kurulabilir", { description: "özel" })] })];
    await render();
    expect(names()).toHaveLength(24);
    await act(async () => button("17 eklenti daha göster").click());
    expect(names()).toHaveLength(41);
    await render("ÖZEL");
    expect(names()).toEqual(["tool-7", "tool-ek"]);
    await render("yok böyle");
    expect(text()).toContain("Sonuç yok");
  });

  it("narrows by category when the lists know them", async () => {
    lists = [list({ plugins: [entry("a", "kurulabilir", { category: "design" }), entry("b", "kurulabilir", { category: "security" }), entry("c", "kurulabilir")] })];
    await render();
    const topic = document.querySelector<HTMLSelectElement>('select[aria-label="Konu"]')!;
    const choose = (value: string) => act(async () => { topic.value = value; topic.dispatchEvent(new Event("change", { bubbles: true })); });
    await choose("Güvenlik");
    expect(names()).toEqual(["b"]);
    await choose("");
    expect(names()).toEqual(["a", "b", "c"]);
  });

  it("offers well-known lists; one is fetched only when it is added, and then leaves the offers", async () => {
    responses["POST /plugins/marketplaces"] = () => { lists = [list({ source_url: "https://github.com/anthropics/skills.git" })]; return ok(lists[0]); };
    await render();
    expect(text()).toContain("Botlarına yeni yetenekler ekle");
    expect(mocks.invoke.mock.calls.every(([, args]) => args.method === "GET")).toBe(true);
    await act(async () => button("Belge becerileri: Listeyi ekle").click());
    expect(calls("POST", "/plugins/marketplaces")[0][1].body).toEqual({ source: "https://github.com/anthropics/skills" });
    expect(document.querySelector('[aria-label="Belge becerileri: Listeyi ekle"]')).toBeNull();
    expect(document.querySelector('[aria-label="Superpowers: Listeyi ekle"]')).not.toBeNull();
  });

  it("says so when the store could not be read, and asks again", async () => {
    responses["GET /plugins/marketplaces"] = () => fail(500, "kapalı");
    await render();
    expect(text()).toContain("Mağaza yüklenemedi.");
    delete responses["GET /plugins/marketplaces"];
    lists = [list()];
    await act(async () => button("Yeniden dene").click());
    expect(names()).toContain("office");
  });

  it("asks which bot should have what was installed", async () => {
    lists = [list()];
    responses["POST /plugins/inspect"] = () => ok(inspection);
    responses["POST /plugins/install"] = () => ok({ plugin: { id: "office-1", connections: { total: 0 } }, skills_installed: 1, commands_installed: 0, unsynced: 0 });
    responses["GET /agents"] = () => ok([{ id: "hera", name: "Hera", skill_ids: [] }, { id: "ares", name: "Ares", skill_ids: [] }]);
    responses["GET /plugins/office-1/summary"] = () => ok({ id: "office-1", name: "office", skills: [{ id: "s1", name: "docx", kind: "skill" }] });
    await render();
    await act(async () => button("office: Kur…").click());
    await act(async () => button("Kur").click());
    const select = document.querySelector<HTMLSelectElement>("[data-assign-installed] select")!;
    await act(async () => { select.value = "ares"; select.dispatchEvent(new Event("change", { bubbles: true })); });
    await act(async () => document.querySelector<HTMLButtonElement>("[data-assign-installed] button")!.click());
    expect(calls("POST", "/agents/ares/skills/s1")).toHaveLength(1);
    expect(text()).toContain("Beceriler Ares adlı bota eklendi.");
    expect(document.querySelector("[data-assign-installed]")).toBeNull();
  });

  it("says how many entries were left out", async () => {
    lists = [list({ plugin_count: 500, omitted: 20 })];
    await render();
    expect(section().textContent).toContain("20 eklenti daha var, gösterilmedi");
  });

  it("opens the install window filled and read only; the client sends the list and the name, nothing else", async () => {
    lists = [list()];
    responses["POST /plugins/inspect"] = () => ok(inspection);
    responses["POST /plugins/install"] = () => {
      lists = [list({ plugins: [entry("office", "kurulu", { installed_plugin_id: "office-1" }), ...list().plugins.slice(1)] })];
      return ok({ plugin: { id: "office-1", connections: { total: 0 } }, skills_installed: 1, commands_installed: 0, unsynced: 0 });
    };
    await render();
    await act(async () => button("office: Kur…").click());
    expect(calls("POST", "/plugins/inspect")[0][1].body).toEqual({ marketplace_id: "my-list-1", plugin: "office" });
    const dialog = document.querySelector("[data-plugin-dialog]")!;
    expect(dialog.querySelector("input")).toBeNull();
    for (const part of ["Kurulacaklar", "docx", "Kurulmayacaklar", "bu eklentinin parçası değil"]) expect(dialog.textContent).toContain(part);
    await act(async () => button("Kur").click());
    expect(calls("POST", "/plugins/install")[0][1].body).toEqual({ inspection_id: "i-list" });
    expect(dialog.textContent).toContain("1 beceri kuruldu.");
    await act(async () => button("Kapat").click());
    // The list is read again: the entry is installed now.
    expect(calls("GET", "/plugins/marketplaces").length).toBeGreaterThan(1);
    const rows = [...document.querySelectorAll("[data-list-entry]")].map((row) => row.textContent ?? "");
    expect(rows[0]).toContain("Kurulu");
  });

  it("shows the reason when the review fails", async () => {
    lists = [list()];
    responses["POST /plugins/inspect"] = () => fail(400, "Depo alınamadı: adresi kontrol et.");
    await render();
    await act(async () => button("office: Kur…").click());
    expect(document.querySelector('[data-plugin-dialog] [role="alert"]')?.textContent).toContain("Depo alınamadı");
  });

  it("refreshes a list only on the click and shows the new snapshot", async () => {
    lists = [list()];
    responses["POST /plugins/marketplaces/my-list-1/refresh"] = () => {
      lists = [list({ plugin_count: 4, plugins: [...list().plugins, entry("brand-new", "kurulabilir")] })];
      return ok(lists[0]);
    };
    await render();
    expect(calls("POST", "/plugins/marketplaces/my-list-1/refresh")).toHaveLength(0);
    await act(async () => button("my-list: Listeyi yenile").click());
    expect(calls("POST", "/plugins/marketplaces/my-list-1/refresh")).toHaveLength(1);
    expect(section().textContent).toContain("4 eklenti");
  });

  it("keeps the old snapshot and says so when a refresh fails", async () => {
    lists = [list()];
    responses["POST /plugins/marketplaces/my-list-1/refresh"] = () => fail(400, "Depo alınamadı: adresi kontrol et.");
    await render();
    await act(async () => button("my-list: Listeyi yenile").click());
    expect(section().querySelector('[role="alert"]')?.textContent).toContain("Depo alınamadı");
    expect(section().textContent).toContain("3 eklenti");
    expect(section().textContent).toContain("my-list");
  });

  it("removes a list only after a confirmation, and touches no plugin", async () => {
    lists = [list()];
    responses["DELETE /plugins/marketplaces/my-list-1"] = () => { lists = []; return ok({ status: "deleted" }); };
    await render();
    await act(async () => button("my-list: Kaldır").click());
    expect(calls("DELETE", "/plugins/marketplaces/my-list-1")).toHaveLength(0);
    expect(document.body.textContent).toContain("Bu listeden kurulan eklentiler kurulu kalır.");
    await act(async () => button("Listeyi kaldır").click());
    expect(calls("DELETE", "/plugins/marketplaces/my-list-1")).toHaveLength(1);
    expect(mocks.invoke.mock.calls.filter(([, args]) => args.method === "DELETE" && !args.path.startsWith("/plugins/marketplaces"))).toHaveLength(0);
    expect(section().textContent).toContain("Henüz liste yok.");
  });

  it("an older backend without the route leaves the section empty, not broken", async () => {
    responses["GET /plugins/marketplaces"] = () => fail(404, "Eklenti bulunamadı: marketplaces");
    await render();
    expect(section().textContent).toContain("Henüz liste yok.");
  });

  describe("the review window", () => {
    const openEntry = async () => {
        await act(async () => button("office: Kur…").click());
    };
    const dialog = () => document.querySelector("[data-plugin-dialog]");
    const pending = () => {
      let release!: (value: unknown) => void;
      const promise = new Promise((resolve) => { release = resolve; });
      return { promise, release };
    };

    it("shows progress while the review runs and lets the person close it; the late result is ignored", async () => {
      lists = [list()];
      const gate = pending();
      responses["POST /plugins/inspect"] = () => gate.promise;
      await render();
      await openEntry();
      expect(dialog()!.textContent).toContain("İnceleniyor…");
      const cancel = button("Vazgeç");
      expect(cancel.disabled).toBe(false);
      await act(async () => cancel.click());
      expect(dialog()).toBeNull();
      await act(async () => { gate.release(await ok(inspection)); });
      expect(dialog()).toBeNull();
      // Opened again, the window starts a fresh review and shows nothing of the old one.
      responses["POST /plugins/inspect"] = () => new Promise(() => {});
      await act(async () => button("office: Kur…").click());
      expect(dialog()!.textContent).toContain("İnceleniyor…");
      expect(dialog()!.textContent).not.toContain("docx");
    });

    it("offers a retry when the first review fails", async () => {
      lists = [list()];
      responses["POST /plugins/inspect"] = () => fail(400, "Depo alınamadı: adresi kontrol et.");
      await render();
      await openEntry();
      expect(dialog()!.textContent).not.toContain("İnceleniyor…");
      responses["POST /plugins/inspect"] = () => ok(inspection);
      await act(async () => button("Yeniden dene").click());
      expect(calls("POST", "/plugins/inspect")).toHaveLength(2);
      expect(dialog()!.textContent).toContain("Kurulacaklar");
      expect(dialog()!.querySelector('[role="alert"]')).toBeNull();
    });

    it("cannot be closed while the install runs", async () => {
      lists = [list()];
      const gate = pending();
      responses["POST /plugins/inspect"] = () => ok(inspection);
      responses["POST /plugins/install"] = () => gate.promise;
      await render();
      await openEntry();
      await act(async () => button("Kur").click());
      expect(button("Vazgeç").disabled).toBe(true);
      await act(async () => { document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })); });
      expect(dialog()).not.toBeNull();
      await act(async () => { gate.release(await ok({ plugin: { id: "office-1" }, skills_installed: 1, commands_installed: 0, unsynced: 0 })); });
      expect(dialog()!.textContent).toContain("1 beceri kuruldu.");
    });
  });

  describe("a list change succeeds but the list read after it fails", () => {
    const getFails = () => { responses["GET /plugins/marketplaces"] = () => fail(500, "Okunamadı"); };
    const alert = () => section().querySelector('[data-list-sync-error]');

    it("removes the row anyway and says the list could not be read", async () => {
      lists = [list()];
      responses["DELETE /plugins/marketplaces/my-list-1"] = () => { getFails(); return ok({ status: "deleted" }); };
      await render();
      await act(async () => button("my-list: Kaldır").click());
      await act(async () => button("Listeyi kaldır").click());
      expect(section().textContent).toContain("Henüz liste yok.");
      expect(section().textContent).not.toContain("my-list");
      expect(alert()?.textContent).toContain("okunamadı");
      // Retry reads again and the notice goes away.
      delete responses["GET /plugins/marketplaces"];
      lists = [];
      await act(async () => button("Yeniden dene").click());
      expect(alert()).toBeNull();
    });

    it("shows the new snapshot of a refreshed list from the answer", async () => {
      lists = [list()];
      responses["POST /plugins/marketplaces/my-list-1/refresh"] = () => { getFails(); return ok(list({ plugin_count: 4, plugins: [...list().plugins, entry("brand-new", "kurulabilir")] })); };
      await render();
      await act(async () => button("my-list: Listeyi yenile").click());
      expect(section().textContent).toContain("4 eklenti");
      expect(alert()).not.toBeNull();
    });

    it("shows a list that was added", async () => {
      responses["POST /plugins/marketplaces"] = () => { getFails(); return ok(list()); };
      await render();
      await act(async () => button("Liste ekle…").click());
      await type(document.querySelector<HTMLInputElement>('[data-list-dialog] input')!, "https://example.com/acme/skills.git");
      await act(async () => button("Ekle").click());
      expect(section().textContent).toContain("my-list");
      expect(alert()).not.toBeNull();
    });
  });
});
