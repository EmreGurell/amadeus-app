import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { SkillSuggestions } from "@/components/app/customize/skill-suggestions";
import type { SkillSuggestion } from "@/lib/memory-review";

const mocks = vi.hoisted(() => ({ apiJson: vi.fn() }));
vi.mock("@/lib/api", async (importOriginal) => ({ ...(await importOriginal<typeof import("@/lib/api")>()), apiJson: mocks.apiJson }));

const row: SkillSuggestion = { id: "s1", title: "Haftalık rapor", steps: "Topla, karşılaştır, özetle.", times: 3, last_at: "2026-12-25T10:00:00Z" };

describe("Skills → Öneriler", () => {
  let root: Root;
  let container: HTMLDivElement;
  let rows: SkillSuggestion[] | undefined;
  let fail: boolean;
  const onSkillSaved = vi.fn(async () => {});
  const render = async () => { await act(async () => { root.render(<SkillSuggestions onSkillSaved={onSkillSaved} />); }); };
  const click = async (label: string) => { await act(async () => { [...document.querySelectorAll("button")].find((b) => b.textContent === label)!.click(); }); };
  const posts = () => mocks.apiJson.mock.calls.filter((c) => c[1] === "POST").map((c) => c[2]);

  beforeEach(() => {
    rows = [row];
    fail = false;
    onSkillSaved.mockClear();
    mocks.apiJson.mockReset().mockImplementation(async (_s: string, method: string, path: string) => {
      if (path === "/skills/draft-from-text") return { name: "Rapor", description: "Haftalık rapor yazar.", content: "## Amaç" };
      if (path === "/skills") return { id: "k1" };
      if (method === "POST") {
        if (fail) throw { status: 500, body: "" };
        rows = [];
      }
      return { enabled: true, last: null, changes: [], suggestions: rows };
    });
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  });
  afterEach(async () => { await act(async () => root.unmount()); document.body.innerHTML = ""; });

  it("shows nothing without suggestions or on an older gateway", async () => {
    rows = undefined;
    await render();
    expect(container.textContent).toBe("");
  });

  it("drops a suggestion the person does not want", async () => {
    await render();
    expect(container.textContent).toContain("3 kez istedin");
    await click("İstemiyorum");
    expect(posts()).toEqual(["/v1/harness/memory-review/suggestions/s1/dismiss"]);
    expect(container.textContent).toBe("");
  });

  it("keeps the row and says so when the answer is not saved", async () => {
    fail = true;
    await render();
    await click("İstemiyorum");
    expect(container.querySelector('[role="alert"]')?.textContent).toBe("Kaydedilemedi, tekrar dene.");
    expect(container.textContent).toContain("Haftalık rapor");
  });

  it("opens the draft form filled in and settles the suggestion only after saving", async () => {
    await render();
    await click("Beceri yap");
    expect(document.querySelector("textarea")!.value).toBe("Haftalık rapor\n\nTopla, karşılaştır, özetle.");
    expect(posts()).toEqual([]);
    await click("Taslak oluştur");
    expect(posts()).toEqual(["/skills/draft-from-text"]);
    await act(async () => { document.querySelector("form")!.requestSubmit(); });
    expect(posts()).toEqual(["/skills/draft-from-text", "/skills", "/v1/harness/memory-review/suggestions/s1/done"]);
    expect(onSkillSaved).toHaveBeenCalledTimes(1);
  });
});
