import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { PluginConnections } from "@/components/app/customize/plugin-connections";
import { PluginUpdate } from "@/components/app/customize/plugin-update";
import type { DashboardPlugin, PluginConnection, PluginUpdateCheck } from "@/lib/api";

const mocks = vi.hoisted(() => ({ apiJson: vi.fn() }));
vi.mock("@/lib/api", () => ({
  apiJson: mocks.apiJson,
  onBackendReady: () => () => {},
  ApiError: class extends Error {
    body = "";
  },
}));

const PLUGIN: DashboardPlugin = {
  id: "demo-abc123", name: "demo", description: "", version: "1.0.0", source: "https://example.com/a.git", commit: "aaaaaaa",
  trust: "talimat", skill_count: 2, connections: { total: 2, added: 1 }, active: true, cleanup_failed: false, created_at: "2026-12-22T10:00:00Z",
};

const CHANGED: PluginUpdateCheck = {
  status: "degisti",
  update_id: "i-123",
  from: { commit: "aaaaaaa", version: "1.0.0" },
  to: { commit: "bbbbbbb", version: "1.1.0" },
  trust_from: "talimat",
  trust_to: "program",
  changed: [
    {
      kind: "skill", name: "greet", edited_locally: true, truncated: true, more_lines: 12, not_fully_shown: true,
      diff: [{ op: " ", text: "# greet" }, { op: "-", text: "Selam ver." }, { op: "+", text: "Selam ver, yeni." }, { op: "+", text: "uzun satır başı", cut: true, chars: 464 }],
    },
    { kind: "command", name: "big", edited_locally: false, truncated: false, more_lines: 0, not_fully_shown: true, diff: [], note: "Fark gösterilemiyor, 2100 → 2200 satır" },
    { kind: "skill", name: "small", edited_locally: false, truncated: false, more_lines: 0, not_fully_shown: false, diff: [{ op: "+", text: "kısa" }] },
  ],
  added: [
    {
      kind: "skill", name: "fresh", description: "Yeni skill", body_truncated: true, more_lines: 40, not_fully_shown: true,
      body_lines: [{ text: "# fresh" }, { text: "Yeni talimat." }, { text: "kesilmiş satır", cut: true, chars: 301 }],
    },
    { kind: "command", name: "tiny", description: "Küçük", body_truncated: false, more_lines: 0, not_fully_shown: false, body_lines: [{ text: "Kısa komut." }] },
  ],
  not_fully_shown_count: 3,
  removed: [{ kind: "skill", name: "other", assigned_to: ["Hera", "Atlas"] }],
  connections: [
    {
      server: "moved", change: "degisti", has_connection: true, keeps_secrets: false,
      old: { transport: "stdio", supported: true, command_line: "npx -y @x/y@1.0.0", env_names: ["API_KEY"] },
      new: { transport: "stdio", supported: true, command_line: "npx -y @x/y@2.0.0", env_names: ["API_KEY", "NEW_TOKEN"] },
    },
    { server: "added", change: "yeni", has_connection: false, new: { transport: "stdio", supported: true, command_line: "npx -y z@1.0.0", env_names: [] } },
    { server: "gone", change: "kaldirildi", has_connection: true, old: { transport: "stdio", supported: true, command_line: "npx -y q@1.0.0", env_names: [] } },
  ],
  skipped_changes: [{ change: "yeni", kind: "hook", name: "Stop", detail: "matcher: * · echo hi", reason: "çalıştırılmaz" }],
  warnings: ["Hook (Stop, *): echo hi"],
};

const flush = () => act(async () => { await Promise.resolve(); });
const buttons = (label: string) => [...document.body.querySelectorAll<HTMLButtonElement>("button")].filter((b) => b.textContent?.includes(label));
const dialog = () => document.body.querySelector<HTMLElement>("[data-plugin-update-dialog]");

describe("plugin update", () => {
  let root: Root;
  let container: HTMLDivElement;
  beforeEach(() => {
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    mocks.apiJson.mockReset();
    globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  });
  afterEach(() => { act(() => root.unmount()); container.remove(); });

  async function show(onChanged = vi.fn().mockResolvedValue(undefined)) {
    act(() => root.render(<PluginUpdate onChanged={onChanged} plugin={PLUGIN} />));
    await flush();
    return onChanged;
  }
  async function check() {
    await act(async () => { buttons("Güncellemeyi denetle")[0].click(); });
    await flush();
  }

  it("makes no request until the button is clicked", async () => {
    await show();
    expect(mocks.apiJson).not.toHaveBeenCalled();
  });

  it("says \"Güncel.\" and opens no window when nothing changed", async () => {
    mocks.apiJson.mockResolvedValue({ status: "guncel", message: "Güncel.", from: { commit: "aaaaaaa", version: null }, trust_from: "talimat" });
    await show();
    await check();
    expect(mocks.apiJson.mock.calls[0].slice(0, 3)).toEqual(["backend", "POST", "/plugins/demo-abc123/check-update"]);
    expect(container.textContent).toContain("Güncel.");
    expect(dialog()).toBeNull();
  });

  it("shows the pinned-version sentence for a plugin installed at a sha", async () => {
    const message = "Bu eklenti sabit bir sürüme kurulu; güncellemek için kaldırıp yeni sürümü kur.";
    mocks.apiJson.mockResolvedValue({ status: "sabit", message, from: { commit: "aaaaaaa", version: null }, trust_from: "talimat" });
    await show();
    await check();
    expect(container.textContent).toContain(message);
    expect(dialog()).toBeNull();
  });

  it("shows a failed check as an alert", async () => {
    mocks.apiJson.mockRejectedValue(new Error("Depo alınamadı: adresi kontrol et."));
    await show();
    await check();
    expect(container.querySelector('[role="alert"]')?.textContent).toBe("Depo alınamadı: adresi kontrol et.");
  });

  it("shows the difference: versions, trust change, line diff, notes, bots, connections, skipped parts, warnings", async () => {
    mocks.apiJson.mockResolvedValue(CHANGED);
    await show();
    await check();
    const body = dialog()!;
    expect(body).not.toBeNull();
    const text = body.textContent ?? "";
    expect(body.querySelector("[data-versions]")?.textContent).toContain("aaaaaaa → bbbbbbb");
    expect(body.querySelector("[data-versions]")?.textContent).toContain("sürüm 1.0.0 → 1.1.0");
    const trust = body.querySelector("[data-trust-changed]")!;
    expect(trust.textContent).toBe("Güven düzeyi değişti: Yalnız talimat → Program çalıştıran parçalar var");
    expect(trust.className).toContain("text-warning");

    const diff = body.querySelector('[aria-label="greet farkı"]')!;
    expect([...diff.querySelectorAll("[data-op]")].map((l) => [l.getAttribute("data-op"), l.textContent])).toEqual([
      [" ", "  # greet"], ["-", "- Selam ver."], ["+", "+ Selam ver, yeni."], ["+", "+ uzun satır başı… (satır kısaltıldı, 464 karakter)"],
    ]);
    expect(diff.textContent).toContain("… 12 satır daha");
    expect(text).toContain("Elle yaptığın değişiklik silinecek.");
    expect(text).toContain("Fark gösterilemiyor, 2100 → 2200 satır");

    expect(body.querySelector('[aria-label="Yeni talimatlar"]')?.textContent).toContain("hiçbir bota atanmaz");
    expect(body.querySelector('[aria-label="Kaldırılacak talimatlar"]')?.textContent).toContain("Atalı olduğu botlardan da gider: Hera, Atlas");

    const connections = body.querySelector('[aria-label="Bağlantılar"]')!.textContent ?? "";
    expect(connections).toContain("Bağlantı durdurulacak; yeni tanımı ayrıca onaylaman gerekir.");
    expect(connections).toContain("eklenmeyecek; güncellemeden sonra ayrı onayla ekleyebilirsin.");
    expect(connections).toContain("Eklenmiş bağlantısı silinecek");
    const defs = [...body.querySelectorAll("pre[aria-label='Eski'], pre[aria-label='Yeni']")].map((p) => p.textContent);
    expect(defs).toEqual(["npx -y @x/y@1.0.0", "npx -y @x/y@2.0.0", "npx -y z@1.0.0", "npx -y q@1.0.0"]);
    expect(connections).toContain("Değer adları: API_KEY, NEW_TOKEN");

    expect(body.querySelector('[aria-label="Kurulmayan parçalar"]')?.textContent).toContain("Stop · hook · yeni");
    expect(body.querySelector('[aria-label="Yeni uyarılar"]')?.textContent).toContain("Hook (Stop, *): echo hi");
    expect(buttons("Güncelle").some((b) => b.textContent === "Güncelle")).toBe(true);
    expect(buttons("Vazgeç")).toHaveLength(1);
  });

  it("marks a cut line with its length, and says what was not shown in full: one line on top, one note per item", async () => {
    mocks.apiJson.mockResolvedValue(CHANGED);
    await show();
    await check();
    const body = dialog()!;
    expect(body.querySelector("[data-not-fully-shown-summary]")?.textContent).toBe("3 parçanın tamamı gösterilmedi");
    const cutLine = [...body.querySelectorAll('[aria-label="greet farkı"] [data-op]')].find((l) => l.hasAttribute("data-cut"))!;
    expect(cutLine.textContent).toBe("+ uzun satır başı… (satır kısaltıldı, 464 karakter)");
    const notes = [...body.querySelectorAll("[data-not-fully-shown]")];
    expect(notes.map((n) => n.textContent)).toEqual(Array(3).fill("Bu parçanın tamamı burada gösterilmedi."));
    // The item that was shown whole has no note.
    expect(body.querySelector('[data-item="skill:small"] [data-not-fully-shown]')).toBeNull();
    expect(body.querySelector('[data-item="command:tiny"] [data-not-fully-shown]')).toBeNull();
  });

  it("shows no summary and no note when everything was shown", async () => {
    mocks.apiJson.mockResolvedValue({
      ...CHANGED,
      not_fully_shown_count: 0,
      changed: [CHANGED.changed[2]],
      added: [CHANGED.added[1]],
    });
    await show();
    await check();
    expect(dialog()!.querySelector("[data-not-fully-shown-summary]")).toBeNull();
    expect(dialog()!.querySelector("[data-not-fully-shown]")).toBeNull();
  });

  it("a new skill's text that would be installed opens and closes, and says how many lines are left", async () => {
    mocks.apiJson.mockResolvedValue(CHANGED);
    await show();
    await check();
    const details = dialog()!.querySelector<HTMLDetailsElement>('[data-item="skill:fresh"] details')!;
    expect(details.open).toBe(false);
    expect(details.querySelector("summary")?.textContent).toBe("Kurulacak metni göster");
    const lines = details.querySelector('pre[aria-label="fresh kurulacak metin"]')!;
    expect(lines.textContent).toContain("Yeni talimat.");
    expect(lines.textContent).toContain("… (satır kısaltıldı, 301 karakter)");
    expect(lines.textContent).toContain("… 40 satır daha");
    act(() => { details.open = true; });
    expect(details.open).toBe(true);
  });

  it("says the target changed and the keys must be entered again, only where the backend says so", async () => {
    mocks.apiJson.mockResolvedValue({
      ...CHANGED,
      connections: [
        CHANGED.connections[0],
        { ...CHANGED.connections[0], server: "same-target", keeps_secrets: true },
      ],
    });
    await show();
    await check();
    const rows = [...dialog()!.querySelectorAll('[aria-label="Bağlantılar"] li')];
    expect(rows[0].textContent).toContain("Hedef değişti; anahtarları yeniden girmen gerekiyor.");
    expect(rows[1].textContent).not.toContain("Hedef değişti");
  });

  it("does not highlight the trust line when it did not change", async () => {
    mocks.apiJson.mockResolvedValue({ ...CHANGED, trust_to: "talimat" });
    await show();
    await check();
    expect(dialog()!.querySelector("[data-trust-changed]")).toBeNull();
    expect(dialog()!.textContent).toContain("Yalnız talimat");
  });

  it("Vazgeç closes without applying", async () => {
    mocks.apiJson.mockResolvedValue(CHANGED);
    await show();
    await check();
    act(() => buttons("Vazgeç")[0].click());
    expect(dialog()).toBeNull();
    expect(mocks.apiJson.mock.calls.filter(([, , path]) => String(path).endsWith("/update"))).toEqual([]);
  });

  it("Güncelle sends only the update id, then shows what was done and refreshes the list", async () => {
    const done = { skills_updated: 2, skills_added: 1, skills_removed: 1, connections_removed: 1, connections_reapproval: 1, unsynced: 0, cleanup_failed: 0 };
    mocks.apiJson.mockImplementation(async (_t: string, _m: string, path: string) => (path.endsWith("/update") ? done : CHANGED));
    const onChanged = await show();
    await check();
    await act(async () => { buttons("Güncelle").find((b) => b.textContent === "Güncelle")!.click(); });
    await flush();
    const post = mocks.apiJson.mock.calls.find(([, , path]) => String(path).endsWith("/update"))!;
    expect(post.slice(0, 4)).toEqual(["backend", "POST", "/plugins/demo-abc123/update", { update_id: "i-123" }]);
    expect(dialog()!.querySelector('[role="status"]')?.textContent).toBe(
      "Güncellendi: 2 güncellendi, 1 eklendi, 1 kaldırıldı. 1 bağlantı yeniden onay bekliyor; 1 bağlantı silindi.",
    );
    expect(onChanged).toHaveBeenCalledTimes(1);
    expect(buttons("Kapat")).toHaveLength(1);
    act(() => buttons("Kapat")[0].click());
    expect(dialog()).toBeNull();
  });

  it("keeps the window open with the backend's error, and the button stays off until a new check", async () => {
    mocks.apiJson.mockImplementation(async (_t: string, _m: string, path: string) => {
      if (path.endsWith("/update")) throw new Error("Paket denetimden sonra değişmiş; yeniden denetle.");
      return CHANGED;
    });
    await show();
    await check();
    await act(async () => { buttons("Güncelle").find((b) => b.textContent === "Güncelle")!.click(); });
    await flush();
    const alert = dialog()!.querySelector('[role="alert"]')!;
    expect(alert.textContent).toBe("Paket denetimden sonra değişmiş; yeniden denetle. Güncellemeyi yeniden denetle.");
    expect(buttons("Güncelle").find((b) => b.textContent === "Güncelle")!.disabled).toBe(true);
  });
});

describe("plugin connection waiting for re-approval", () => {
  let root: Root;
  let container: HTMLDivElement;
  let list: PluginConnection[];
  const MOVED: PluginConnection = {
    server: "moved", transport: "stdio", status: "yeniden_onay", supported: true, command_line: "npx -y @x/y@2.0.0",
    fields: [{ name: "API_KEY", secret: true }, { name: "NEW_TOKEN", secret: true }], warnings: [],
  };
  const BROKEN: PluginConnection = {
    server: "broken", transport: "stdio", status: "yeniden_onay", supported: false, reason: "komut bir kabuk", command_line: "bash -c ls", fields: [], warnings: [],
  };
  beforeEach(() => {
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    list = [MOVED, BROKEN];
    mocks.apiJson.mockReset().mockImplementation(async (_t: string, method: string) => (method === "GET" ? list : {}));
    globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  });
  afterEach(() => { act(() => root.unmount()); container.remove(); });

  async function show(onChanged = vi.fn().mockResolvedValue(undefined)) {
    act(() => root.render(<PluginConnections onChanged={onChanged} plugin={PLUGIN} />));
    await flush();
    return onChanged;
  }

  it("shows \"yeniden onay gerekli\"; a supported one can be re-approved, an unsupported one only removed", async () => {
    await show();
    const text = container.textContent ?? "";
    expect(text).toContain("moved · stdio · yeniden onay gerekli");
    expect(text).toContain("broken · stdio · yeniden onay gerekli: komut bir kabuk");
    expect(buttons("Yeniden onayla…")).toHaveLength(1);
    expect(buttons("Bağlantıyı kaldır")).toHaveLength(1);
    expect(buttons("Bağlantıyı ekle…")).toHaveLength(0);
  });

  it("opens the window with the NEW command line and sends the values to the re-approval route", async () => {
    const onChanged = await show();
    act(() => buttons("Yeniden onayla…")[0].click());
    const body = document.body.querySelector<HTMLElement>("[data-plugin-connection-dialog]")!;
    expect(body.querySelector("pre")?.textContent).toBe("npx -y @x/y@2.0.0");
    expect(body.textContent).toContain("Bağlantıyı yeniden onayla");
    const inputs = [...body.querySelectorAll<HTMLInputElement>("input")];
    expect(inputs.map((i) => i.placeholder)).toEqual(Array(2).fill("Boş bırakırsan aynı adlı eski değer korunur"));
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
    act(() => { setter.call(inputs[1], "new-value"); inputs[1].dispatchEvent(new Event("input", { bubbles: true })); });
    list = [{ ...MOVED, status: "eklendi" }, BROKEN];
    await act(async () => { buttons("Onayla").find((b) => b.textContent === "Onayla")!.click(); });
    await flush();
    const post = mocks.apiJson.mock.calls.find(([, method]) => method === "POST")!;
    expect(post.slice(0, 4)).toEqual(["backend", "POST", "/plugins/demo-abc123/connections/moved/reapprove", { values: { API_KEY: "", NEW_TOKEN: "new-value" } }]);
    expect(document.body.querySelector("[data-plugin-connection-dialog]")).toBeNull();
    expect(onChanged).toHaveBeenCalledTimes(1);
    expect(container.textContent).toContain("moved · stdio · eklendi");
  });

  it("a changed target: the window says the keys must be entered again and does not promise to keep the old ones", async () => {
    list = [{ ...MOVED, keeps_secrets: false }];
    await show();
    act(() => buttons("Yeniden onayla…")[0].click());
    const body = document.body.querySelector<HTMLElement>("[data-plugin-connection-dialog]")!;
    expect(body.querySelector("[data-target-changed]")?.textContent).toBe("Hedef değişti; anahtarları yeniden girmen gerekiyor.");
    const inputs = [...body.querySelectorAll<HTMLInputElement>("input")];
    expect(inputs.map((i) => i.placeholder)).toEqual(Array(2).fill("Boş bırakılabilir"));
  });

  it("the same target keeps the promise about old values and shows no such note", async () => {
    list = [{ ...MOVED, keeps_secrets: true }];
    await show();
    act(() => buttons("Yeniden onayla…")[0].click());
    const body = document.body.querySelector<HTMLElement>("[data-plugin-connection-dialog]")!;
    expect(body.querySelector("[data-target-changed]")).toBeNull();
    expect([...body.querySelectorAll<HTMLInputElement>("input")].map((i) => i.placeholder)).toEqual(Array(2).fill("Boş bırakırsan aynı adlı eski değer korunur"));
  });

  it("shows the backend's refusal and keeps the window open", async () => {
    await show();
    act(() => buttons("Yeniden onayla…")[0].click());
    mocks.apiJson.mockImplementation(async (_t: string, method: string) => {
      if (method === "POST") throw new Error("Bu sunucu eklenemez: komut bir kabuk.");
      return list;
    });
    await act(async () => { buttons("Onayla").find((b) => b.textContent === "Onayla")!.click(); });
    await flush();
    expect(document.body.querySelector("[data-plugin-connection-dialog] [role='alert']")?.textContent).toBe("Bu sunucu eklenemez: komut bir kabuk.");
  });

  it("\"Bağlantıyı kaldır\" deletes the connection and reads the list again", async () => {
    const onChanged = await show();
    list = [MOVED];
    await act(async () => { buttons("Bağlantıyı kaldır")[0].click(); });
    await flush();
    const call = mocks.apiJson.mock.calls.find(([, method]) => method === "DELETE")!;
    expect(call.slice(0, 3)).toEqual(["backend", "DELETE", "/plugins/demo-abc123/connections/broken"]);
    expect(onChanged).toHaveBeenCalledTimes(1);
    expect(container.textContent).not.toContain("broken");
  });
});
