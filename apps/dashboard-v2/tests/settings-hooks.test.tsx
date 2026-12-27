import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { HooksSection } from "@/components/app/settings-hooks";
import type { HooksList } from "@/lib/hooks-list";

const mocks = vi.hoisted(() => ({ apiJson: vi.fn() }));
vi.mock("@/lib/api", async (importOriginal) => ({ ...(await importOriginal<typeof import("@/lib/api")>()), apiJson: mocks.apiJson }));

const list = (extra: Partial<HooksList> = {}): HooksList => ({
  path: "~/state/hooks.json", exists: true, error: "", hooks: [], invalid: [], unsupported: [], ...extra,
});

describe("Ayarlar → Güvenlik → Hook'lar", () => {
  let root: Root;
  let container: HTMLDivElement;
  let current: HooksList;

  const render = async () => { await act(async () => { root.render(<HooksSection />); }); };
  const button = (name: string) => [...container.querySelectorAll("button")].find((b) => b.textContent === name)!;
  const rows = () => [...container.querySelectorAll('ul[aria-label="Komut listesi"] > li')];

  beforeEach(() => {
    current = list();
    mocks.apiJson.mockReset().mockImplementation(async (service: string, method: string, path: string) => {
      if (service !== "gateway" || method !== "GET" || path !== "/v1/harness/hooks") throw new Error(`unexpected ${service} ${method} ${path}`);
      return structuredClone(current);
    });
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  });
  afterEach(async () => { await act(async () => root.unmount()); document.body.innerHTML = ""; });

  it("folds away when there is no hook, saying where the file is and how to add one", async () => {
    current = list({ exists: false });
    await render();
    expect(container.querySelector("[data-fold-summary]")?.textContent).toBe("Yok");
    expect(container.querySelector("details")?.open).toBe(false);
    expect(container.textContent).toContain("Önce çalışan komut çağrıyı engelleyebilir; sonra çalışan komut bota ek bilgi verebilir.");
    expect(container.textContent).toContain("~/state/hooks.json");
    expect(container.textContent).toContain("Eklemek için bottan bir taslak iste ve bu dosyaya kendin kaydet; bot bu dosyaya yazamaz.");
    expect(container.textContent).not.toContain("—");
  });

  it("lists each hook with when, matcher, timeout, failure behaviour and command", async () => {
    current = list({ hooks: [
      { name: "guard", event: "PreToolUse", matcher: "Bash|Write", command: "./guard.sh --strict", timeout_seconds: 30, on_failure: "block" },
      { name: "note", event: "PostToolUse", matcher: "*", command: "./note.sh", timeout_seconds: 60, on_failure: "" },
    ] });
    await render();
    const [pre, post] = rows();
    expect(rows()).toHaveLength(2);
    expect(pre.textContent).toContain("guard");
    expect(pre.textContent).toContain("Araçtan önce · Bash|Write · 30 sn · bozulursa engeller");
    expect(pre.querySelector('[title="./guard.sh --strict"]')?.textContent).toBe("./guard.sh --strict");
    expect(post.textContent).toContain("Araçtan sonra · * · 60 sn");
    expect(post.textContent).not.toContain("bozulursa engeller");
    expect(container.textContent).not.toContain("Eklemek için bottan");
  });

  it("lists a turn's end hook as such, with no matcher", async () => {
    current = list({ hooks: [{ name: "test", event: "Stop", matcher: "", command: "npm test", timeout_seconds: 120, on_failure: "" }] });
    await render();
    expect(rows()[0].querySelectorAll("span")[1].textContent).toBe("Tur sonunda · 120 sn");
  });

  it("names the entries that did not load and the events not run yet", async () => {
    current = list({ invalid: ['"PreToolUse#1" yüklenmedi: command boş', "PostToolUse bir dizi değil"], unsupported: ["Notification", "Stop"] });
    await render();
    expect(container.textContent).toContain("Yüklenmeyen 2 giriş");
    expect(container.textContent).toContain("command boş");
    expect(container.textContent).toContain("PostToolUse bir dizi değil");
    expect(container.textContent).toContain("Henüz desteklenmeyen olaylar: Notification, Stop");
  });

  it("says why the file could not be read, without claiming there is no hook", async () => {
    current = list({ error: "JSON okunamadı: beklenmeyen karakter" });
    await render();
    expect(container.querySelector('[role="alert"]')?.textContent).toBe("Komut dosyası okunamadı: JSON okunamadı: beklenmeyen karakter");
    expect(container.textContent).not.toContain("Eklemek için bottan");
  });

  it("keeps the things to know in a fold", async () => {
    current = list({ hooks: [{ name: "bir", event: "PreToolUse", matcher: "*", command: "true", timeout_seconds: 30, on_failure: "" }] });
    await render();
    const fold = container.querySelector("[data-things-to-know]")!;
    expect(fold.querySelector("summary")?.textContent).toBe("Bilmen gerekenler");
    expect([...fold.querySelectorAll("li")].map((li) => li.textContent)).toEqual([
      "Bu komutlar senin yetkinle, onay kartı olmadan çalışır.",
      "Komutun çağırdığı betik proje içindeyse bot o betiği değiştirebilir.",
      "Bir projeyle gelen (depodaki) komutlar çalışmaz; yalnız bu dosyadakiler çalışır.",
      "Bozulan komut çağrıyı engellemez (\"bozulursa engeller\" yazanlar dışında); sohbette uyarı görürsün.",
      "Tur sonu komutu, botun yazdığı kodu (ör. testleri) onay kartı olmadan çalıştırabilir; devam en çok 3 kez istenir.",
    ]);
  });

  it("is absent when the gateway has no endpoint", async () => {
    mocks.apiJson.mockReset().mockRejectedValue(Object.assign(new Error("not found"), { status: 404 }));
    await render();
    expect(container.innerHTML).toBe("");
  });

  it("offers a retry when the list cannot be read", async () => {
    mocks.apiJson.mockReset().mockRejectedValueOnce(new Error("gateway kapalı")).mockResolvedValue(list());
    await render();
    expect(container.textContent).toContain("Komut listesi alınamadı");
    await act(async () => { button("Tekrar dene").click(); });
    expect(container.textContent).toContain("Eklemek için bottan bir taslak iste");
  });

  it("asks again on Yenile", async () => {
    await render();
    current = list({ hooks: [{ name: "yeni", event: "PreToolUse", matcher: "*", command: "true", timeout_seconds: 30, on_failure: "" }] });
    await act(async () => { button("Yenile").click(); });
    expect(mocks.apiJson).toHaveBeenCalledTimes(2);
    expect(rows()).toHaveLength(1);
  });
});
