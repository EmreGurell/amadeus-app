import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { LongMemorySection } from "@/components/app/customize/long-memory-section";

const mocks = vi.hoisted(() => ({ apiJson: vi.fn() }));
vi.mock("@/lib/api", async (importOriginal) => ({ ...(await importOriginal<typeof import("@/lib/api")>()), apiJson: mocks.apiJson }));

describe("Bellek → Uzun süreli bellek", () => {
  let root: Root;
  let container: HTMLDivElement;
  let text: string;
  let fail: { status: number } | null;

  const render = async (query = "") => { await act(async () => { root.render(<LongMemorySection query={query} />); }); };
  const button = (label: string) => [...container.querySelectorAll("button")].find((b) => b.textContent === label)!;
  const click = async (label: string) => { await act(async () => { button(label).click(); }); };
  const files = () => ({ files: [
    { layer: "shared", file: "MEMORY", text: "- kısa bilgi" },
    { layer: "shared", file: "ARCHIVE", text },
    { layer: "agent", id: "b1", name: "Asistan", file: "ARCHIVE", text: "Bot kaydı" },
  ] });

  beforeEach(() => {
    text = "# Başlık\nEski kayıt\n\nYeni kayıt\n";
    fail = null;
    mocks.apiJson.mockReset().mockImplementation(async (_s: string, method: string, _path: string, body?: { text: string }) => {
      if (fail) throw fail;
      if (method === "POST") text = text.replace(`${body!.text}\n`, "");
      return files();
    });
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  });
  afterEach(async () => { await act(async () => root.unmount()); document.body.innerHTML = ""; });

  it("lists the entries, newest first, without headings or the short memory", async () => {
    await render();
    const rows = [...container.querySelectorAll("li")].map((li) => li.textContent);
    expect(rows).toHaveLength(3);
    expect(rows[0]).toContain("Yeni kayıt");
    expect(rows[1]).toContain("Eski kayıt");
    expect(rows[2]).toContain("Asistan");
    expect(container.textContent).not.toContain("kısa bilgi");
  });

  it("asks once more before it deletes", async () => {
    await render();
    await click("Sil");
    expect(mocks.apiJson.mock.calls.filter((c) => c[1] === "POST")).toHaveLength(0);
    await click("Evet, sil");
    expect(mocks.apiJson).toHaveBeenLastCalledWith("gateway", "POST", "/v1/harness/memory/forget", { layer: "shared", id: "", text: "Yeni kayıt" });
    expect(container.textContent).not.toContain("Yeni kayıt");
  });

  it("keeps the entry and says so when it could not be deleted", async () => {
    await render();
    await click("Sil");
    fail = { status: 500 };
    await click("Evet, sil");
    expect(container.querySelector('[role="alert"]')?.textContent).toBe("Silinemedi, tekrar dene.");
    expect(container.textContent).toContain("Yeni kayıt");
  });

  it("filters by the page's search and is absent on a gateway without the route", async () => {
    await render("eski");
    expect(container.querySelectorAll("li")).toHaveLength(1);
    await act(async () => root.unmount());
    root = createRoot(container);
    fail = { status: 404 };
    await render();
    expect(container.textContent).toBe("");
  });
});
