import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { MemoryReviewSection } from "@/components/app/customize/memory-review-section";
import type { MemoryReviewChange, MemoryReviewView } from "@/lib/memory-review";

const mocks = vi.hoisted(() => ({ apiJson: vi.fn() }));
vi.mock("@/lib/api", async (importOriginal) => ({ ...(await importOriginal<typeof import("@/lib/api")>()), apiJson: mocks.apiJson }));

const change = (id: string, extra: Partial<MemoryReviewChange> = {}): MemoryReviewChange => ({
  id, at: "2026-12-20T10:00:00Z", scope: "shared", file: "MEMORY", action: "add", new_text: `bilgi ${id}`, status: "applied", ...extra,
});

describe("Bellek → Kendini geliştirme", () => {
  let root: Root;
  let container: HTMLDivElement;
  let view: MemoryReviewView;
  let fail: { status: number; body: string } | null;

  const render = async () => { await act(async () => { root.render(<MemoryReviewSection />); }); };
  const click = async (el: Element) => { await act(async () => { (el as HTMLElement).click(); }); };
  const button = (label: string) => [...container.querySelectorAll("button")].find((b) => b.textContent === label)!;
  const calls = (method: string) => mocks.apiJson.mock.calls.filter((c) => c[1] === method);

  beforeEach(() => {
    view = { enabled: true, last: null, changes: [] };
    fail = null;
    mocks.apiJson.mockReset().mockImplementation(async (_s: string, method: string, path: string, body?: { enabled: boolean }) => {
      if (fail && method !== "GET") throw fail;
      if (fail && fail.status === 404) throw fail;
      if (method === "PUT") view = { ...view, enabled: body!.enabled };
      if (method === "POST") view = { ...view, changes: view.changes.map((c) => (path.includes(`/${c.id}/`) ? { ...c, status: "undone" as const } : c)) };
      return structuredClone(view);
    });
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  });
  afterEach(async () => { await act(async () => root.unmount()); document.body.innerHTML = ""; });

  it("shows the switch row, the empty state and no status line before any review", async () => {
    await render();
    expect(container.textContent).toContain("Sohbetlerden öğren");
    expect(container.textContent).toContain("Bir sohbette 10 mesajdan sonra kalıcı bilgileri belleğe kendisi yazar, bellek dolarken benzer kayıtları birleştirir, eskileri uzun süreli belleğe taşır. Sık istediğin işleri beceri olarak önerir. Claude, Codex ve yerel modellerde çalışır.");
    expect(container.textContent).toContain("Henüz değişiklik yok.");
    expect(container.querySelector('[role="status"]')).toBeNull();
    expect(container.querySelector('[role="switch"]')?.getAttribute("aria-checked")).toBe("true");
  });

  it("renders nothing when the route is missing", async () => {
    fail = { status: 404, body: "" };
    await render();
    expect(container.textContent).toBe("");
  });

  it("says the limit wait in plain words", async () => {
    view.last = { at: "2026-12-20T10:00:00Z", result: "limit", applied: 0 };
    await render();
    expect(container.querySelector('[role="status"]')?.textContent).toBe("Limit azaldığı için bekliyor");
  });

  it("lists actions, layer names and replace as old → new", async () => {
    view.changes = [
      change("a"),
      change("b", { action: "replace", old_text: "eski", new_text: "yeni", scope: "agent" }),
      change("c", { action: "remove", old_text: "silinen", file: "USER" }),
      change("d", { scope: "project" }),
      change("e", { action: "merge", old_text: "bir\niki", new_text: "bir iki" }),
    ];
    await render();
    const text = container.textContent!;
    for (const part of ["eklendi", "değişti", "silindi", "eski → yeni", "birleştirildi", "bir + iki → bir iki", "silinen", "Bot belleği", "Kullanıcı bilgisi", "Proje belleği", "Ortak bellek"]) expect(text).toContain(part);
  });

  it("shows the first 10 and the rest after 'Tümünü göster'", async () => {
    view.changes = Array.from({ length: 12 }, (_, i) => change(`x${i}`));
    await render();
    expect(container.querySelectorAll("li")).toHaveLength(10);
    await click(button("Tümünü göster"));
    expect(container.querySelectorAll("li")).toHaveLength(12);
  });

  it("toggles the switch through PUT", async () => {
    await render();
    await click(container.querySelector('[role="switch"]')!);
    expect(calls("PUT")).toHaveLength(1);
    expect(calls("PUT")[0][3]).toEqual({ enabled: false });
    expect(container.querySelector('[role="switch"]')?.getAttribute("aria-checked")).toBe("false");
  });

  it("undoes one change and marks it undone", async () => {
    view.changes = [change("a"), change("b")];
    await render();
    await click(container.querySelectorAll("button")[1]);
    expect(calls("POST")).toHaveLength(1);
    expect(calls("POST")[0][2]).toBe("/v1/harness/memory-review/changes/a/undo");
    expect(container.textContent).toContain("geri alındı");
    expect(container.querySelectorAll("button")).toHaveLength(2);
  });

  it("shows the gateway's plain refusal inline", async () => {
    view.changes = [change("a")];
    await render();
    fail = { status: 409, body: JSON.stringify({ error: "Bu kayıt sonradan değişmiş; geri alınamadı." }) };
    await click(button("Geri al"));
    expect(container.querySelector('[role="alert"]')?.textContent).toBe("Bu kayıt sonradan değişmiş; geri alınamadı.");
  });

  it("falls back to a generic line for other failures", async () => {
    await render();
    fail = { status: 500, body: "boom" };
    await click(container.querySelector('[role="switch"]')!);
    expect(container.querySelector('[role="alert"]')?.textContent).toBe("Kaydedilemedi, tekrar dene.");
  });
});
