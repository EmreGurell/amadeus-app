import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { StoreTab } from "@/components/app/customize/store-tab";
import { hasList, storeCategories, storeItems, SUGGESTED_LISTS } from "@/lib/plugin-store";
import type { PluginMarketplace, PluginMarketplaceEntry } from "@/lib/api";

const mocks = vi.hoisted(() => ({ apiJson: vi.fn() }));
vi.mock("@/lib/api", () => ({ apiJson: mocks.apiJson, onBackendReady: () => () => {}, ApiError: class extends Error { status = 0; body = ""; } }));

const entry = (name: string, rest: Partial<PluginMarketplaceEntry> = {}): PluginMarketplaceEntry => ({ name, description: "", version: null, status: "kurulabilir", extras: [], ...rest });
const list = (id: string, plugins: PluginMarketplaceEntry[], source_url = `https://example.test/${id}`): PluginMarketplace => ({
  id, name: id, source: source_url, source_url, source_ref: null, source_subdir: null, commit: "abc", plugin_count: plugins.length, omitted: 0, invalid: 0,
  created_at: "2026-12-27T00:00:00Z", refreshed_at: "2026-12-27T00:00:00Z", plugins,
});
const LISTS = [
  list("bir", [entry("Takvim", { category: "workflow" }), entry("Rapor", { category: "workflows", status: "kurulu" }), entry("Kapı", { category: "security" }), entry("Kanca", { status: "desteklenmiyor", reason: "yalnız hook" })]),
  list("iki", [entry("Sorgu", { category: "database", description: "Takvim tablosu" })]),
];
const all = { query: "", listId: null, category: null, unsupported: false };

describe("the store's lists", () => {
  it("counts the ones that cannot be installed instead of showing them", () => {
    expect(storeItems(LISTS, all).items.map((one) => one.entry.name)).toEqual(["Takvim", "Rapor", "Kapı", "Sorgu"]);
    expect(storeItems(LISTS, all).hidden).toBe(1);
    expect(storeItems(LISTS, { ...all, unsupported: true })).toMatchObject({ hidden: 0, items: { length: 5 } });
  });

  it("filters by list, category and words", () => {
    const names = (filter: object) => storeItems(LISTS, { ...all, ...filter }).items.map((one) => one.entry.name);
    expect(names({ listId: "iki" })).toEqual(["Sorgu"]);
    expect(names({ query: "takvim" })).toEqual(["Takvim", "Sorgu"]);
    expect(storeCategories(LISTS, null)[0]).toBe("İş akışları"); // both spellings together
    expect(names({ category: "İş akışları" })).toEqual(["Takvim", "Rapor"]);
  });

  it("knows a suggested list however its address was typed", () => {
    const { source } = SUGGESTED_LISTS[0]!;
    expect(hasList([list("x", [], `${source.toUpperCase()}.git/`.replace(/\/$/, ""))], source)).toBe(true);
    expect(hasList(LISTS, source)).toBe(false);
  });
});

describe("the store page", () => {
  let host: HTMLDivElement, root: Root;
  const button = (label: string) => [...host.querySelectorAll("button")].find((one) => one.textContent === label || one.getAttribute("aria-label") === label);
  const render = async (rows: unknown) => {
    mocks.apiJson.mockResolvedValue(rows);
    await act(async () => root.render(<StoreTab query="" />));
  };
  beforeEach(() => { mocks.apiJson.mockReset(); host = document.body.appendChild(document.createElement("div")); root = createRoot(host); });
  afterEach(async () => { await act(async () => root.unmount()); host.remove(); });

  it("offers known lists when there is none, and fetches one only when asked", async () => {
    await render([]);
    expect(host.textContent).toContain("Botlarına yeni yetenekler ekle");
    expect(mocks.apiJson.mock.calls.every(([, method]) => method === "GET")).toBe(true);
    const offer = SUGGESTED_LISTS[1]!;
    mocks.apiJson.mockResolvedValueOnce(list("belge", [entry("docx")], offer.source)).mockResolvedValue([list("belge", [entry("docx")], offer.source)]);
    await act(async () => button(`${offer.name}: Listeyi ekle`)!.click());
    expect(mocks.apiJson).toHaveBeenCalledWith("backend", "POST", "/plugins/marketplaces", { source: offer.source }, expect.any(Number));
    expect(button("docx: Kur…")).toBeTruthy();
    expect(button(`${offer.name}: Listeyi ekle`)).toBeUndefined();
  });

  it("shows what is installed, and why one cannot be", async () => {
    await render(LISTS);
    expect(button("Rapor: Kur…")).toBeUndefined();
    expect(host.textContent).not.toContain("Kanca");
    await act(async () => button("Burada kurulamayan 1 eklentiyi göster")!.click());
    expect(host.textContent).toContain("Burada kurulamaz: yalnız hook");
  });

  it("keeps the addresses folded away until they are asked for", async () => {
    await render(LISTS);
    expect(host.querySelector('[aria-label="Listeler"]')).toBeNull();
    await act(async () => button("Listeleri yönet")!.click());
    expect(button("bir: Listeyi yenile")).toBeTruthy();
  });

  it("draws a brand's logo only for the lists offered here", async () => {
    await render([list("resmî", [entry("stripe")], SUGGESTED_LISTS[0]!.source), list("başka", [entry("stripe")])]);
    const [official, other] = [...host.querySelectorAll("[data-list-entry]")];
    expect(official!.querySelector("svg path")).not.toBeNull();
    expect(other!.querySelector("svg")).toBeNull();
  });
});
