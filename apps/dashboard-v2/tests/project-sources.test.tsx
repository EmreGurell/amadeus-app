import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { ChatProjectPage } from "@/components/app/chat-projects";
import { ApiError, type ChatProject, type ProjectSource, type ProjectSourceDetail, type VaultEntry } from "@/lib/api";

const mocks = vi.hoisted(() => ({ apiJson: vi.fn(), openUrl: vi.fn(), streamOptions: [] as unknown[] }));
vi.mock("@tauri-apps/plugin-opener", () => ({ openUrl: mocks.openUrl }));
vi.mock("@/lib/api", async () => {
  const actual = await vi.importActual<typeof import("@/lib/api")>("@/lib/api");
  return {
    ...actual,
    apiJson: mocks.apiJson,
    apiStream: vi.fn(),
    getChatProject: (id: number) => mocks.apiJson("backend", "GET", `/chat-projects/${id}`),
    listChatProjectSessions: (id: number) => mocks.apiJson("backend", "GET", `/chat-projects/${id}/sessions`),
    listProjectSources: (id: number) => mocks.apiJson("backend", "GET", `/chat-projects/${id}/sources`),
    getProjectSource: (projectId: number, sourceId: number) => mocks.apiJson("backend", "GET", `/chat-projects/${projectId}/sources/${sourceId}`),
    addProjectSourceFile: (id: number, input: unknown) => mocks.apiJson("backend", "POST", `/chat-projects/${id}/sources/file`, input),
    addProjectSourceText: (id: number, input: unknown) => mocks.apiJson("backend", "POST", `/chat-projects/${id}/sources/text`, input),
    addProjectSourceUrl: (id: number, input: unknown) => mocks.apiJson("backend", "POST", `/chat-projects/${id}/sources/url`, input),
    addProjectSourceVault: (id: number, input: unknown) => mocks.apiJson("backend", "POST", `/chat-projects/${id}/sources/vault`, input),
    refreshProjectSource: (projectId: number, sourceId: number) => mocks.apiJson("backend", "POST", `/chat-projects/${projectId}/sources/${sourceId}/refresh`),
    browseVault: async (path: string, query: string) => {
      const result = await mocks.apiJson("gateway", "GET", `/v1/vault/browse?${new URLSearchParams({ path, q: query })}`) as { entries: VaultEntry[] };
      return result.entries;
    },
    deleteProjectSource: (projectId: number, sourceId: number) => mocks.apiJson("backend", "DELETE", `/chat-projects/${projectId}/sources/${sourceId}`),
  };
});
vi.mock("@/components/app/change-stream", () => ({
  subscribeToChangeStream: (_api: unknown, options: unknown) => { mocks.streamOptions.push(options); return vi.fn(); },
}));

const timestamp = "2026-10-10T10:00:00.000Z";
const project = (): ChatProject => ({
  id: 7, name: "Research", icon: "folder", color: "blue", instructions: "", created_at: timestamp, updated_at: timestamp,
});
const source = (overrides: Partial<ProjectSource> = {}): ProjectSource => ({
  id: 1, project_id: 7, kind: "file", title: "notes.md", mime: "text/markdown", size_bytes: 12_288,
  status: "ready", summary_status: "pending", error: null, summary: "", has_file: true,
  url: null, vault_ref: null, ref_kind: null, ref_count: null,
  created_at: timestamp, updated_at: timestamp, ...overrides,
});
const detail = (row: ProjectSource, content = "source contents"): ProjectSourceDetail => ({ ...row, content });

let rows: ProjectSource[];
let details: Map<number, ProjectSourceDetail>;
let nextId: number;
let vaultChildren: Map<string, VaultEntry[]>;
let root: Root | undefined;
let container: HTMLDivElement;

function defaultApi(service: string, method: string, path: string, body?: unknown): Promise<unknown> {
  if (service === "gateway" && method === "GET" && path.startsWith("/v1/vault/browse?")) {
    const params = new URL(path, "https://gateway.invalid").searchParams;
    const query = params.get("q") ?? "";
    const entries = query ? Array.from(vaultChildren.values()).flat().filter((entry) => entry.path.toLowerCase().includes(query.toLowerCase())) : vaultChildren.get(params.get("path") ?? "") ?? [];
    return Promise.resolve({ entries });
  }
  if (method === "GET" && path === "/chat-projects/7") return Promise.resolve(project());
  if (method === "GET" && path === "/chat-projects/7/sessions") return Promise.resolve([]);
  if (method === "GET" && path === "/chat-projects/7/sources") return Promise.resolve(rows);
  const sourceMatch = path.match(/^\/chat-projects\/7\/sources\/(\d+)$/u);
  if (method === "GET" && sourceMatch) return Promise.resolve(details.get(Number(sourceMatch[1])) ?? detail(source({ id: Number(sourceMatch[1]) })));
  if (method === "POST" && path === "/chat-projects/7/sources/text") {
    const input = body as { title: string; text: string };
    const row = source({ id: nextId++, kind: "text", title: input.title, size_bytes: new TextEncoder().encode(input.text).byteLength, has_file: false });
    const result = detail(row, input.text);
    rows = [...rows, row];
    details.set(row.id, result);
    return Promise.resolve(result);
  }
  if (method === "POST" && path === "/chat-projects/7/sources/file") {
    const input = body as { name: string; content_base64: string };
    const decoded = atob(input.content_base64);
    const row = source({ id: nextId++, title: input.name, size_bytes: decoded.length });
    const result = detail(row, decoded);
    rows = [...rows, row];
    details.set(row.id, result);
    return Promise.resolve(result);
  }
  if (method === "POST" && path === "/chat-projects/7/sources/url") {
    const input = body as { url: string };
    const row = source({ id: nextId++, kind: "url", title: "Effective Go", url: input.url, size_bytes: 1024, has_file: false });
    const result = detail(row);
    rows = [...rows, row];
    details.set(row.id, result);
    return Promise.resolve(result);
  }
  if (method === "POST" && path === "/chat-projects/7/sources/vault") {
    const input = body as { ref: string };
    const entry = Array.from(vaultChildren.values()).flat().find((item) => item.path === input.ref);
    const row = source({ id: nextId++, kind: "vault", title: entry?.name ?? input.ref, vault_ref: input.ref, ref_kind: entry?.type ?? "note", ref_count: entry?.type === "folder" ? entry.notes ?? 0 : null, size_bytes: 0, has_file: false });
    rows = [...rows, row];
    return Promise.resolve(detail(row, ""));
  }
  if (method === "DELETE" && sourceMatch) {
    const id = Number(sourceMatch[1]);
    rows = rows.filter((row) => row.id !== id);
    details.delete(id);
    return Promise.resolve({ status: "deleted" });
  }
  return Promise.reject(new Error("Unexpected request"));
}

function mount(element: ReactNode) {
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  act(() => root?.render(element));
}

async function settle() {
  await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });
  await act(async () => { await Promise.resolve(); });
}

function click(element: Element | null) {
  if (!element) throw new Error("Expected control was not rendered");
  act(() => {
    element.dispatchEvent(new MouseEvent("pointerdown", { bubbles: true, button: 0 }));
    element.dispatchEvent(new MouseEvent("pointerup", { bubbles: true, button: 0 }));
    element.dispatchEvent(new MouseEvent("click", { bubbles: true, button: 0, cancelable: true }));
  });
}

function setValue(element: HTMLInputElement | HTMLTextAreaElement, value: string) {
  const prototype = element instanceof HTMLInputElement ? HTMLInputElement.prototype : HTMLTextAreaElement.prototype;
  Object.getOwnPropertyDescriptor(prototype, "value")?.set?.call(element, value);
  element.dispatchEvent(new Event("input", { bubbles: true }));
}

function openSourcesTab() {
  click(document.querySelector('[role="tab"][id="project-sources-tab"]'));
}

function openAddMenu() {
  click(document.querySelector('button[aria-label="Kaynak ekle"]'));
}

function menuItem(label: string) {
  return Array.from(document.querySelectorAll<HTMLElement>('[role="menuitem"]')).find((item) => item.textContent?.includes(label)) ?? null;
}

function chooseFile(file: File) {
  const input = document.querySelector<HTMLInputElement>('input[type="file"]');
  if (!input) throw new Error("File input was not rendered");
  Object.defineProperty(input, "files", { configurable: true, value: [file] });
  act(() => input.dispatchEvent(new Event("change", { bubbles: true })));
}

async function mountSources() {
  mount(<ChatProjectPage onOpenSession={() => undefined} onProjectChanged={() => undefined} onProjectDeleted={() => undefined} onProjectMissing={() => undefined} projectId={7} />);
  await settle();
  openSourcesTab();
}

async function openSourceDialog(label: "Link ekle" | "Not klasöründen") {
  openAddMenu();
  click(menuItem(label));
  await settle();
}

function dialogButton(label: string) {
  return Array.from(document.querySelectorAll<HTMLButtonElement>('[role="dialog"] button')).find((button) => button.textContent?.trim() === label) ?? null;
}

function vaultCheckbox(path: string) {
  const input = Array.from(document.querySelectorAll<HTMLInputElement>('input[type="checkbox"]')).find((element) => element.getAttribute("aria-label") === `${path} seç`);
  if (!input) throw new Error(`Expected vault checkbox for ${path}`);
  return input;
}

function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason: unknown) => void;
  const promise = new Promise<T>((resolvePromise, rejectPromise) => { resolve = resolvePromise; reject = rejectPromise; });
  return { promise, resolve, reject };
}

function vaultPostRefs() {
  return mocks.apiJson.mock.calls.filter(([, method, path]) => method === "POST" && path === "/chat-projects/7/sources/vault").map(([, , , body]) => (body as { ref: string }).ref);
}

beforeEach(() => {
  rows = [];
  details = new Map();
  nextId = 20;
  vaultChildren = new Map([
    ["", [{ path: "projects", name: "projects", type: "folder", notes: 14 }, { path: "Start.md", name: "Start.md", type: "note" }, { path: "Guides", name: "Guides", type: "folder", notes: 1000, notes_capped: true }]],
    ["projects", [{ path: "projects/Research", name: "Research", type: "folder", notes: 3 }, { path: "projects/Overview.md", name: "Overview.md", type: "note" }]],
    ["projects/Research", [{ path: "projects/Research/Plan.md", name: "Plan.md", type: "note" }]],
    ["Guides", [{ path: "Guides/Research.md", name: "Research.md", type: "note" }]],
  ]);
  mocks.apiJson.mockReset();
  mocks.apiJson.mockImplementation(defaultApi);
  mocks.openUrl.mockReset();
  mocks.openUrl.mockResolvedValue(undefined);
  mocks.streamOptions = [];
  document.body.innerHTML = "";
  vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
});

afterEach(async () => {
  vi.useRealTimers();
  if (root) await act(async () => root?.unmount());
  root = undefined;
  document.body.innerHTML = "";
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("project sources", () => {
  it("defaults to Sohbetler, loads sources in the background, and subscribes to project_sources", async () => {
    mount(<ChatProjectPage onOpenSession={() => undefined} onProjectChanged={() => undefined} onProjectDeleted={() => undefined} onProjectMissing={() => undefined} projectId={7} />);
    await settle();

    expect(document.querySelector('[role="tab"][id="project-sessions-tab"]')?.getAttribute("aria-selected")).toBe("true");
    expect(document.querySelector('[role="tab"][id="project-sources-tab"]')?.getAttribute("aria-selected")).toBe("false");
    expect(mocks.apiJson).toHaveBeenCalledWith("backend", "GET", "/chat-projects/7/sources");
    const options = mocks.streamOptions.find((value) => (value as { collections?: string[] }).collections?.includes("project_sources")) as { collections: string[] } | undefined;
    expect(options?.collections).toEqual(["project_sources"]);

    openSourcesTab();
    expect(document.querySelector('[role="tab"][id="project-sources-tab"]')?.getAttribute("aria-selected")).toBe("true");
    expect(document.body.textContent).toContain("Bu projede kaynak yok");
  });

  it("renders source kinds, sizes, errors, and the aggregate size", async () => {
    rows = [
      source({ id: 1, title: "notes.md", size_bytes: 12 * 1024 }),
      source({ id: 2, kind: "text", title: "Meeting notes", size_bytes: 2 * 1024, has_file: false }),
      source({ id: 3, title: "archive.xlsx", status: "error", error: "Desteklenmeyen biçim", size_bytes: 0 }),
    ];
    mount(<ChatProjectPage onOpenSession={() => undefined} onProjectChanged={() => undefined} onProjectDeleted={() => undefined} onProjectMissing={() => undefined} projectId={7} />);
    await settle();
    openSourcesTab();

    expect(document.body.textContent).toContain("3 kaynak · 14 KB");
    expect(document.body.textContent).toContain("Dosya · 12 KB");
    expect(document.body.textContent).toContain("Metin · 2 KB");
    expect(document.querySelector('[role="alert"]')?.textContent).toBe("Desteklenmeyen biçim");
    expect(document.querySelector('button[aria-label="archive.xlsx kaynak menüsü"]')).not.toBeNull();
  });

  it("adds pasted text with its POST body and disables adding over 200 KB", async () => {
    mount(<ChatProjectPage onOpenSession={() => undefined} onProjectChanged={() => undefined} onProjectDeleted={() => undefined} onProjectMissing={() => undefined} projectId={7} />);
    await settle();
    openSourcesTab();
    openAddMenu();
    click(menuItem("Metin yapıştır"));
    await settle();

    expect(document.body.textContent).toContain("0 / 200 KB");
    const title = document.querySelector<HTMLInputElement>("#project-source-title")!;
    const text = document.querySelector<HTMLTextAreaElement>("#project-source-text")!;
    const addButton = Array.from(document.querySelectorAll<HTMLButtonElement>('[role="dialog"] button')).find((button) => button.textContent?.trim() === "Ekle");
    expect(addButton?.disabled).toBe(true);
    await act(async () => { setValue(title, "Meeting" ); setValue(text, "A short note"); });
    expect(addButton?.disabled).toBe(false);
    await act(async () => { setValue(text, "a".repeat(200 * 1024 + 500)); });
    expect(addButton?.disabled).toBe(true);
    expect(document.body.textContent).toContain("200,5 / 200 KB");

    await act(async () => { setValue(text, "A short note"); });
    click(addButton ?? null);
    await settle();
    expect(mocks.apiJson).toHaveBeenCalledWith("backend", "POST", "/chat-projects/7/sources/text", { title: "Meeting", text: "A short note" });
    expect(document.body.textContent).toContain("Meeting");
  });

  it("uploads a selected file as base64 without the data URL prefix", async () => {
    mount(<ChatProjectPage onOpenSession={() => undefined} onProjectChanged={() => undefined} onProjectDeleted={() => undefined} onProjectMissing={() => undefined} projectId={7} />);
    await settle();
    openSourcesTab();
    const file = new File(["hello"], "hello.txt", { type: "text/plain" });
    chooseFile(file);
    await settle();

    // The file is read by an I/O event, which a timer turn does not wait for.
    await vi.waitFor(() => expect(mocks.apiJson).toHaveBeenCalledWith("backend", "POST", "/chat-projects/7/sources/file", { name: "hello.txt", content_base64: "aGVsbG8=" }));
    await settle();
    expect(document.body.textContent).toContain("hello.txt");
  });

  it("rejects files over 10 MB before posting and displays 413 and 409 errors", async () => {
    // Hold FileReader completion: a timer turn does not guarantee an I/O event.
    const nativeRead = FileReader.prototype.readAsDataURL;
    const pendingReads: { reader: FileReader; blob: Blob }[] = [];
    const read = vi.spyOn(FileReader.prototype, "readAsDataURL").mockImplementation(function (this: FileReader, blob: Blob) {
      pendingReads.push({ reader: this, blob });
    });
    mount(<ChatProjectPage onOpenSession={() => undefined} onProjectChanged={() => undefined} onProjectDeleted={() => undefined} onProjectMissing={() => undefined} projectId={7} />);
    await settle();
    openSourcesTab();
    const oversized = new File([], "large.txt");
    Object.defineProperty(oversized, "size", { value: 10 * 1024 * 1024 + 1 });
    chooseFile(oversized);
    await settle();
    expect(mocks.apiJson.mock.calls.some(([, method, path]) => method === "POST" && path.endsWith("/sources/file"))).toBe(false);
    expect(document.querySelector('[role="alert"]')?.textContent).toBe('"large.txt" 10 MB sınırını aşıyor.');
    expect(read).not.toHaveBeenCalled();

    for (const [status, expected] of [[413, '"large.txt" 10 MB sınırını aşıyor.'], [409, "Bir projede en çok 200 kaynak olabilir."]] as const) {
      mocks.apiJson.mockImplementation((service: string, method: string, path: string, body?: unknown) => {
        if (method === "POST" && path.endsWith("/sources/file")) return Promise.reject(new ApiError(status, ""));
        return defaultApi(service, method, path, body);
      });
      const postsBefore = mocks.apiJson.mock.calls.filter(([, method]) => method === "POST").length;
      chooseFile(new File(["data"], "large.txt"));
      await settle();
      expect(mocks.apiJson.mock.calls.filter(([, method]) => method === "POST")).toHaveLength(postsBefore);
      expect(document.querySelector('[role="alert"]')).toBeNull();
      expect(pendingReads).toHaveLength(1);
      const { reader, blob } = pendingReads.shift()!;
      await act(async () => {
        await new Promise<void>((resolve, reject) => {
          reader.addEventListener("loadend", () => resolve(), { once: true });
          reader.addEventListener("error", () => reject(reader.error), { once: true });
          nativeRead.call(reader, blob);
        });
      });
      expect(mocks.apiJson.mock.calls.filter(([, method]) => method === "POST")).toHaveLength(postsBefore + 1);
      expect(mocks.apiJson).toHaveBeenLastCalledWith("backend", "POST", "/chat-projects/7/sources/file", { name: "large.txt", content_base64: "ZGF0YQ==" });
      expect(document.querySelector('[role="alert"]')?.textContent).toBe(expected);
    }
  });

  it("accepts files dropped on the panel", async () => {
    mount(<ChatProjectPage onOpenSession={() => undefined} onProjectChanged={() => undefined} onProjectDeleted={() => undefined} onProjectMissing={() => undefined} projectId={7} />);
    await settle();
    openSourcesTab();
    const panel = document.querySelector<HTMLElement>("#project-sources-panel")!;
    const event = new Event("drop", { bubbles: true, cancelable: true });
    Object.defineProperty(event, "dataTransfer", { value: { files: [new File(["dropped"], "drop.txt", { type: "text/plain" })] } });
    await act(async () => { panel.dispatchEvent(event); await new Promise((resolve) => setTimeout(resolve, 0)); });
    await settle();
    expect(mocks.apiJson).toHaveBeenCalledWith("backend", "POST", "/chat-projects/7/sources/file", { name: "drop.txt", content_base64: "ZHJvcHBlZA==" });
    expect(document.body.textContent).toContain("drop.txt");
  });

  it("confirms and deletes a source, keeping failures in the confirmation dialog", async () => {
    rows = [source()];
    details.set(1, detail(rows[0]));
    mount(<ChatProjectPage onOpenSession={() => undefined} onProjectChanged={() => undefined} onProjectDeleted={() => undefined} onProjectMissing={() => undefined} projectId={7} />);
    await settle();
    openSourcesTab();
    click(document.querySelector('button[aria-label="notes.md kaynak menüsü"]'));
    click(menuItem("Kaldır"));
    expect(document.body.textContent).toContain("Botlar artık bu kaynakta arama yapamaz. Bu işlem geri alınamaz.");
    mocks.apiJson.mockImplementation((service: string, method: string, path: string, body?: unknown) => {
      if (method === "DELETE" && path.endsWith("/sources/1")) return Promise.reject(new Error("failure"));
      return defaultApi(service, method, path, body);
    });
    click(Array.from(document.querySelectorAll<HTMLButtonElement>("button")).find((button) => button.textContent?.trim() === "Kaldır") ?? null);
    await settle();
    expect(document.querySelector('[role="alert"]')?.textContent).toBe("Kaynak kaldırılamadı.");

    mocks.apiJson.mockImplementation(defaultApi);
    click(Array.from(document.querySelectorAll<HTMLButtonElement>("button")).find((button) => button.textContent?.trim() === "Kaldır") ?? null);
    await settle();
    expect(mocks.apiJson).toHaveBeenCalledWith("backend", "DELETE", "/chat-projects/7/sources/1");
    expect(document.body.textContent).not.toContain("notes.md");
  });

  it("previews source text with the 20,000 character note and shows extraction errors", async () => {
    rows = [source()];
    const long = detail(rows[0], "x".repeat(20_005));
    details.set(1, long);
    mount(<ChatProjectPage onOpenSession={() => undefined} onProjectChanged={() => undefined} onProjectDeleted={() => undefined} onProjectMissing={() => undefined} projectId={7} />);
    await settle();
    openSourcesTab();
    click(document.querySelector('button[aria-label="notes.md kaynak menüsü"]'));
    click(menuItem("Önizle"));
    await settle();
    expect(document.body.textContent).toContain("Metnin ilk 20 000 karakteri gösteriliyor");
    expect(document.querySelector("pre")?.textContent).toHaveLength(20_000);

    await act(async () => root?.unmount());
    root = undefined;
    document.body.innerHTML = "";
    rows = [source({ status: "error", error: "Desteklenmeyen biçim" })];
    details.set(1, detail(rows[0], ""));
    mount(<ChatProjectPage onOpenSession={() => undefined} onProjectChanged={() => undefined} onProjectDeleted={() => undefined} onProjectMissing={() => undefined} projectId={7} />);
    await settle();
    openSourcesTab();
    click(document.querySelector('button[aria-label="notes.md kaynak menüsü"]'));
    click(menuItem("Önizle"));
    await settle();
    expect(document.querySelector('[role="alert"]')?.textContent).toBe("Desteklenmeyen biçim");
  });

  it("opens the sources tab and a requested source's preview (a context chunk's chip in a chat)", async () => {
    rows = [source(), source({ id: 2, title: "rapor.pdf", mime: "application/pdf" })];
    details.set(2, detail(rows[1], "rapor metni"));
    const handled = vi.fn();
    mount(<ChatProjectPage onOpenSession={() => undefined} onProjectChanged={() => undefined} onProjectDeleted={() => undefined} onProjectMissing={() => undefined} projectId={7}
      openSourceId={2} onOpenSourceHandled={handled} />);
    await settle();
    expect(document.querySelector("#project-sources-tab")?.getAttribute("aria-selected")).toBe("true");
    expect(handled).toHaveBeenCalledTimes(1);
    await settle();
    expect(document.body.textContent).toContain("rapor metni");

    await act(async () => root?.unmount());
    root = undefined;
    document.body.innerHTML = "";
    const missing = vi.fn();
    mount(<ChatProjectPage onOpenSession={() => undefined} onProjectChanged={() => undefined} onProjectDeleted={() => undefined} onProjectMissing={() => undefined} projectId={7}
      openSourceId={99} onOpenSourceHandled={missing} />);
    await settle();
    // A source no longer in the project opens nothing but the list.
    expect(missing).toHaveBeenCalledTimes(1);
    expect(document.querySelector("#project-sources-tab")?.getAttribute("aria-selected")).toBe("true");
    expect(document.querySelector('[role="dialog"]')).toBeNull();
  });

  it("reports a missing project from the source list endpoint", async () => {
    const onProjectMissing = vi.fn();
    mocks.apiJson.mockImplementation((service: string, method: string, path: string, body?: unknown) => {
      if (method === "GET" && path === "/chat-projects/7/sources") return Promise.reject(new ApiError(404, ""));
      return defaultApi(service, method, path, body);
    });
    mount(<ChatProjectPage onOpenSession={() => undefined} onProjectChanged={() => undefined} onProjectDeleted={() => undefined} onProjectMissing={onProjectMissing} projectId={7} />);
    await settle();
    expect(onProjectMissing).toHaveBeenCalledWith(7);
  });
});

describe("link project sources", () => {
  it("offers all four source types in design order with their descriptions", async () => {
    await mountSources();
    expect(document.body.textContent).toContain("Dosya, metin, link ya da not ekle.");
    openAddMenu();
    const items = Array.from(document.querySelectorAll('[role="menuitem"]'));
    expect(items.map((item) => item.querySelector("span > span")?.textContent)).toEqual(["Dosya yükle", "Metin yapıştır", "Link ekle", "Not klasöründen"]);
    expect(items[2].textContent).toContain("Sayfa metni alınır ve indekslenir");
    expect(items[3].textContent).toContain("Obsidian'dan, kopyalanmaz, canlı okunur");
    expect(items[2].querySelector("svg")?.classList.contains("icon-link")).toBe(true);
    expect(items[3].querySelector("svg")?.classList.contains("icon-brain")).toBe(true);
  });

  it("focuses the address, validates it, and posts a schemeless address with https", async () => {
    await mountSources();
    await openSourceDialog("Link ekle");
    const address = document.querySelector<HTMLInputElement>("#project-source-url")!;
    expect(document.activeElement).toBe(address);
    expect(address.placeholder).toBe("https://");
    expect(document.body.textContent).toContain("Sayfanın okunabilir metni kaynak olarak eklenir.");
    expect(document.body.textContent).toContain("Metin bir kez alınıp indekslenir. Sayfa değişirse kaynağın menüsünden Yenile ile güncellersin.");
    expect(document.body.textContent).toContain("Giriş gerektiren sayfalar alınamaz.");
    for (const invalid of ["", "  ", "ftp://go.dev/doc", "javascript:alert(1)", "https://", "not an address"]) {
      await act(async () => setValue(address, invalid));
      expect(dialogButton("Ekle")?.disabled).toBe(true);
    }
    await act(async () => setValue(address, " go.dev/doc/effective_go "));
    expect(dialogButton("Ekle")?.disabled).toBe(false);
    click(dialogButton("Ekle"));
    await settle();
    expect(mocks.apiJson).toHaveBeenCalledWith("backend", "POST", "/chat-projects/7/sources/url", { url: "https://go.dev/doc/effective_go" });
    expect(document.querySelector('[role="dialog"]')).toBeNull();
    expect(document.body.textContent).toContain("Effective Go");
  });

  it("posts a complete HTTP address and shows a spinner while saving", async () => {
    const request = deferred<unknown>();
    mocks.apiJson.mockImplementation((service: string, method: string, path: string, body?: unknown) => {
      if (method === "POST" && path.endsWith("/sources/url")) return request.promise;
      return defaultApi(service, method, path, body);
    });
    await mountSources();
    await openSourceDialog("Link ekle");
    await act(async () => setValue(document.querySelector<HTMLInputElement>("#project-source-url")!, "http://example.org/docs"));
    click(dialogButton("Ekle"));
    expect(document.querySelector('[aria-label="Link ekleniyor"]')).not.toBeNull();
    expect(dialogButton("Ekle")?.disabled).toBe(true);
    expect(dialogButton("Vazgeç")?.disabled).toBe(true);
    expect(mocks.apiJson).toHaveBeenCalledWith("backend", "POST", "/chat-projects/7/sources/url", { url: "http://example.org/docs" });
    await act(async () => request.resolve(detail(source({ kind: "url", url: "http://example.org/docs" }))));
    await settle();
    expect(document.querySelector('[role="dialog"]')).toBeNull();
  });

  it.each([[400, "Bu adres engellendi"], [400, "Geçersiz adres"], [409, "Bu adres zaten ekli"], [502, "Adres alınamadı"]])("keeps the dialog open with the server's Turkish message (%s, %s)", async (status, message) => {
    mocks.apiJson.mockImplementation((service: string, method: string, path: string, body?: unknown) => {
      if (method === "POST" && path.endsWith("/sources/url")) return Promise.reject(new ApiError(status, JSON.stringify({ statusCode: status, message, error: "Request failed" })));
      return defaultApi(service, method, path, body);
    });
    await mountSources();
    await openSourceDialog("Link ekle");
    await act(async () => setValue(document.querySelector<HTMLInputElement>("#project-source-url")!, "https://go.dev/doc"));
    click(dialogButton("Ekle"));
    await settle();
    const alert = document.querySelector('[role="dialog"] [role="alert"]');
    expect(alert?.textContent).toBe(message);
    expect(alert?.classList.contains("text-error")).toBe(true);
    expect(dialogButton("Ekle")?.disabled).toBe(false);
  });

  it("accepts a created error source and displays its fetch error in the list", async () => {
    mocks.apiJson.mockImplementation((service: string, method: string, path: string, body?: unknown) => {
      if (method === "POST" && path.endsWith("/sources/url")) {
        const row = source({ kind: "url", title: "https://go.dev/doc", url: "https://go.dev/doc", status: "error", error: "Adres alınamadı", has_file: false, size_bytes: 0 });
        rows = [row];
        return Promise.resolve(detail(row, ""));
      }
      return defaultApi(service, method, path, body);
    });
    await mountSources();
    await openSourceDialog("Link ekle");
    await act(async () => setValue(document.querySelector<HTMLInputElement>("#project-source-url")!, "go.dev/doc"));
    click(dialogButton("Ekle"));
    await settle();
    expect(document.querySelector('[role="dialog"]')).toBeNull();
    expect(document.querySelector('[role="alert"]')?.textContent).toBe("Adres alınamadı");
    expect(document.querySelector('[role="alert"]')?.classList.contains("text-error")).toBe(true);
    click(document.querySelector('button[aria-label="https://go.dev/doc kaynak menüsü"]'));
    expect(Array.from(document.querySelectorAll('[role="menuitem"]')).map((item) => item.textContent?.trim())).toEqual(["Önizle", "Yenile", "Kaldır"]);
  });

  it("spins and disables the row menu during refresh, then updates through the live stream", async () => {
    rows = [source({ kind: "url", title: "Effective Go", url: "https://go.dev/doc", status: "error", error: "Zaman aşımı", has_file: false })];
    const request = deferred<unknown>();
    mocks.apiJson.mockImplementation((service: string, method: string, path: string, body?: unknown) => {
      if (method === "POST" && path === "/chat-projects/7/sources/1/refresh") return request.promise;
      return defaultApi(service, method, path, body);
    });
    await mountSources();
    click(document.querySelector('button[aria-label="Effective Go kaynak menüsü"]'));
    click(menuItem("Yenile"));
    expect(document.querySelector('[aria-label="Effective Go yenileniyor"]')).not.toBeNull();
    expect(document.querySelector<HTMLButtonElement>('button[aria-label="Effective Go kaynak menüsü"]')?.disabled).toBe(true);
    expect(document.querySelector('[aria-busy="true"]')).not.toBeNull();
    expect(mocks.apiJson).toHaveBeenCalledWith("backend", "POST", "/chat-projects/7/sources/1/refresh");
    const updated = source({ kind: "url", title: "Updated Go", url: "https://go.dev/doc", size_bytes: 4096, has_file: false });
    rows = [updated];
    await act(async () => request.resolve(detail(updated)));
    await settle();
    expect(document.querySelector('[aria-label="Effective Go yenileniyor"]')).toBeNull();
    expect(document.body.textContent).toContain("Effective Go");
    const options = mocks.streamOptions.find((value) => (value as { collections?: string[] }).collections?.includes("project_sources")) as { onRefresh: () => void };
    act(() => options.onRefresh());
    await settle();
    expect(document.body.textContent).toContain("Updated Go");
    expect(document.body.textContent).toContain("1 kaynak · 4 KB");
    expect(document.querySelector('[role="alert"]')).toBeNull();
    expect(document.querySelector<HTMLButtonElement>('button[aria-label="Updated Go kaynak menüsü"]')?.disabled).toBe(false);
  });

  it("keeps old content after a 502 and displays a dismissible refresh error above the list", async () => {
    rows = [source({ kind: "url", title: "Effective Go", url: "https://go.dev/doc", has_file: false })];
    details.set(1, detail(rows[0], "old content"));
    mocks.apiJson.mockImplementation((service: string, method: string, path: string, body?: unknown) => {
      if (method === "POST" && path.endsWith("/refresh")) return Promise.reject(new ApiError(502, JSON.stringify({ message: "Zaman aşımı" })));
      return defaultApi(service, method, path, body);
    });
    await mountSources();
    click(document.querySelector('button[aria-label="Effective Go kaynak menüsü"]'));
    click(menuItem("Yenile"));
    await settle();
    const alert = document.querySelector('[role="alert"]');
    expect(alert?.textContent).toBe('"Effective Go" yenilenemedi: Zaman aşımı');
    expect(alert?.compareDocumentPosition(document.querySelector('button[aria-label="Effective Go kaynak menüsü"]')!) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(document.querySelector<HTMLButtonElement>('button[aria-label="Effective Go kaynak menüsü"]')?.disabled).toBe(false);
    click(document.querySelector('button[aria-label="Yenileme hatasını kapat"]'));
    expect(document.querySelector('[role="alert"]')).toBeNull();
    click(document.querySelector('button[aria-label="Effective Go kaynak menüsü"]'));
    click(menuItem("Önizle"));
    await settle();
    expect(document.querySelector("pre")?.textContent).toBe("old content");
  });

  it("previews the full address above summary and truncated contents and uses the existing opener", async () => {
    const url = "https://go.dev/doc/effective_go?lang=tr#introduction";
    rows = [source({ kind: "url", title: "Effective Go", url, has_file: false })];
    details.set(1, detail({ ...rows[0], summary: "Go documentation summary" }, "y".repeat(20_010)));
    await mountSources();
    click(document.querySelector('button[aria-label="Effective Go kaynak menüsü"]'));
    click(menuItem("Önizle"));
    await settle();
    const address = document.querySelector<HTMLAnchorElement>('[role="dialog"] a');
    expect(address?.textContent).toBe(url);
    expect(address?.href).toBe(url);
    expect(document.body.textContent).toContain("Go documentation summary");
    expect(document.querySelector("pre")?.textContent).toHaveLength(20_000);
    expect(document.body.textContent).toContain("Metnin ilk 20 000 karakteri gösteriliyor");
    click(address);
    await settle();
    expect(mocks.openUrl).toHaveBeenCalledWith(url);
  });
});

describe("vault project sources", () => {
  it("loads the root, shows folder counts and capped counts, and navigates clickable breadcrumbs", async () => {
    await mountSources();
    await openSourceDialog("Not klasöründen");
    expect(mocks.apiJson).toHaveBeenCalledWith("gateway", "GET", "/v1/vault/browse?path=&q=");
    expect(document.activeElement?.getAttribute("aria-label")).toBe("Not ya da klasör ara");
    expect(document.body.textContent).toContain("Seçtiklerin kopyalanmaz. Bot Obsidian'daki güncel halini okur.");
    expect(document.body.textContent).toContain("Klasör · 14 not");
    expect(document.body.textContent).toContain("Klasör · 1000+ not");
    expect(vaultCheckbox("Start.md").closest("li")?.textContent).toContain("Not");
    expect(dialogButton("Ekle (0)")?.disabled).toBe(true);
    click(document.querySelector('button[aria-label="projects klasörünü aç"]'));
    await settle();
    expect(mocks.apiJson).toHaveBeenCalledWith("gateway", "GET", "/v1/vault/browse?path=projects&q=");
    expect(document.querySelector('nav[aria-label="Klasör yolu"]')?.textContent).toBe("Notlar/projects");
    expect(document.querySelector('button[aria-label="projects klasörüne git"]')?.getAttribute("aria-current")).toBe("page");
    expect(document.querySelector('input[aria-label="Start.md seç"]')).toBeNull();
    click(document.querySelector('button[aria-label="projects/Research klasörünü aç"]'));
    await settle();
    expect(mocks.apiJson).toHaveBeenCalledWith("gateway", "GET", "/v1/vault/browse?path=projects%2FResearch&q=");
    expect(vaultCheckbox("projects/Research/Plan.md").checked).toBe(false);
    click(document.querySelector('button[aria-label="projects klasörüne git"]'));
    await settle();
    expect(vaultCheckbox("projects/Overview.md").checked).toBe(false);
    click(document.querySelector('button[aria-label="En üst klasöre git"]'));
    await settle();
    expect(vaultCheckbox("Start.md").checked).toBe(false);
    expect(vaultPostRefs()).toEqual([]);
  });

  it("selects folders with their checkbox, selects notes only with their checkbox, and retains selection while navigating", async () => {
    await mountSources();
    await openSourceDialog("Not klasöründen");
    click(vaultCheckbox("projects"));
    expect(dialogButton("Ekle (1)")?.disabled).toBe(false);
    expect(document.querySelector('nav[aria-label="Klasör yolu"]')?.textContent).toBe("Notlar");
    click(vaultCheckbox("Start.md").closest("li")?.querySelector("p") ?? null);
    expect(vaultCheckbox("Start.md").checked).toBe(false);
    click(document.querySelector('button[aria-label="projects klasörünü aç"]'));
    await settle();
    click(vaultCheckbox("projects/Overview.md"));
    expect(dialogButton("Ekle (2)")?.disabled).toBe(false);
    click(document.querySelector('button[aria-label="En üst klasöre git"]'));
    await settle();
    expect(vaultCheckbox("projects").checked).toBe(true);
    click(vaultCheckbox("projects"));
    expect(dialogButton("Ekle (1)")?.disabled).toBe(false);
    click(dialogButton("Ekle (1)"));
    await settle();
    expect(vaultPostRefs()).toEqual(["projects/Overview.md"]);
    expect(document.querySelector('[role="dialog"]')).toBeNull();
  });

  it("debounces search for 250 ms, searches the whole vault, shows result paths, and clears back to the current folder", async () => {
    await mountSources();
    await openSourceDialog("Not klasöründen");
    click(document.querySelector('button[aria-label="projects klasörünü aç"]'));
    await settle();
    vi.useFakeTimers();
    const search = document.querySelector<HTMLInputElement>('input[aria-label="Not ya da klasör ara"]')!;
    await act(async () => setValue(search, "Res"));
    await act(async () => vi.advanceTimersByTimeAsync(200));
    await act(async () => setValue(search, "Research"));
    await act(async () => vi.advanceTimersByTimeAsync(249));
    expect(mocks.apiJson.mock.calls.some(([, , path]) => path.includes("q=Res"))).toBe(false);
    await act(async () => vi.advanceTimersByTimeAsync(1));
    expect(mocks.apiJson).toHaveBeenCalledWith("gateway", "GET", "/v1/vault/browse?path=projects&q=Research");
    expect(document.body.textContent).toContain("Guides/Research.md");
    expect(document.body.textContent).toContain("projects/Research/Plan.md");
    expect(vaultCheckbox("Guides/Research.md").closest("li")?.textContent).toContain("Guides/Research.md");
    await act(async () => setValue(search, ""));
    await act(async () => vi.advanceTimersByTimeAsync(250));
    expect(vaultCheckbox("projects/Overview.md").checked).toBe(false);
    expect(document.querySelector('input[aria-label="Guides/Research.md seç"]')).toBeNull();
    expect(document.querySelector('nav[aria-label="Klasör yolu"]')?.textContent).toBe("Notlar/projects");
  });

  it("marks existing project paths checked and disabled with Ekli while allowing folder navigation", async () => {
    rows = [
      source({ kind: "vault", title: "projects", vault_ref: "projects", ref_kind: "folder", ref_count: 14, size_bytes: 0, has_file: false }),
      source({ id: 2, kind: "vault", title: "Start.md", vault_ref: "Start.md", ref_kind: "note", size_bytes: 0, has_file: false }),
    ];
    await mountSources();
    await openSourceDialog("Not klasöründen");
    for (const path of ["projects", "Start.md"]) {
      expect(vaultCheckbox(path).checked).toBe(true);
      expect(vaultCheckbox(path).disabled).toBe(true);
      expect(vaultCheckbox(path).closest("li")?.querySelector("p:last-child")?.textContent).toBe("Ekli");
    }
    expect(dialogButton("Ekle (0)")?.disabled).toBe(true);
    click(document.querySelector('button[aria-label="projects klasörünü aç"]'));
    await settle();
    expect(vaultCheckbox("projects/Overview.md").disabled).toBe(false);
  });

  it("adds multiple selections in selection order and closes only when all succeed", async () => {
    await mountSources();
    await openSourceDialog("Not klasöründen");
    click(vaultCheckbox("Start.md"));
    click(vaultCheckbox("projects"));
    click(dialogButton("Ekle (2)"));
    await settle();
    expect(vaultPostRefs()).toEqual(["Start.md", "projects"]);
    expect(mocks.apiJson).toHaveBeenCalledWith("backend", "POST", "/chat-projects/7/sources/vault", { ref: "projects" });
    expect(document.querySelector('[role="dialog"]')).toBeNull();
    expect(document.body.textContent).toContain("2 kaynak · 0 B");
    expect(document.body.textContent).toContain("Notlar · klasör · 14 not · canlı okunur");
    expect(document.body.textContent).toContain("Notlar · not · canlı okunur");
  });

  it("continues after a failed add, keeps only failed paths selected, and retries them without adding successes twice", async () => {
    const first = deferred<unknown>();
    mocks.apiJson.mockImplementation((service: string, method: string, path: string, body?: unknown) => {
      if (method === "POST" && path.endsWith("/sources/vault") && (body as { ref: string }).ref === "Start.md") return first.promise;
      return defaultApi(service, method, path, body);
    });
    await mountSources();
    await openSourceDialog("Not klasöründen");
    click(vaultCheckbox("Start.md"));
    click(vaultCheckbox("projects"));
    click(vaultCheckbox("Guides"));
    click(dialogButton("Ekle (3)"));
    expect(vaultPostRefs()).toEqual(["Start.md"]);
    expect(document.querySelector('[aria-label="Notlar ekleniyor"]')).not.toBeNull();
    expect(dialogButton("Vazgeç")?.disabled).toBe(true);
    expect(vaultCheckbox("projects").disabled).toBe(true);
    await act(async () => first.reject(new ApiError(502, JSON.stringify({ message: "Not klasörüne ulaşılamıyor" }))));
    await settle();
    expect(vaultPostRefs()).toEqual(["Start.md", "projects", "Guides"]);
    expect(document.querySelector('[role="dialog"] [role="alert"]')?.textContent).toBe("Start.md: Not klasörüne ulaşılamıyor");
    expect(vaultCheckbox("Start.md").checked).toBe(true);
    expect(vaultCheckbox("Start.md").disabled).toBe(false);
    for (const path of ["projects", "Guides"]) {
      expect(vaultCheckbox(path).checked).toBe(true);
      expect(vaultCheckbox(path).disabled).toBe(true);
      expect(vaultCheckbox(path).closest("li")?.textContent).toContain("Ekli");
    }
    expect(dialogButton("Ekle (1)")?.disabled).toBe(false);
    mocks.apiJson.mockImplementation(defaultApi);
    click(dialogButton("Ekle (1)"));
    await settle();
    expect(vaultPostRefs()).toEqual(["Start.md", "projects", "Guides", "Start.md"]);
    expect(document.querySelector('[role="dialog"]')).toBeNull();
    expect(document.body.textContent).toContain("3 kaynak · 0 B");
  });

  it("displays the duplicate-path server message beside the failed selection", async () => {
    mocks.apiJson.mockImplementation((service: string, method: string, path: string, body?: unknown) => {
      if (method === "POST" && path.endsWith("/sources/vault")) return Promise.reject(new ApiError(409, JSON.stringify({ message: "Bu vault yolu zaten ekli" })));
      return defaultApi(service, method, path, body);
    });
    await mountSources();
    await openSourceDialog("Not klasöründen");
    click(vaultCheckbox("Start.md"));
    click(dialogButton("Ekle (1)"));
    await settle();
    expect(document.querySelector('[role="dialog"] [role="alert"]')?.textContent).toBe("Start.md: Bu vault yolu zaten ekli");
    expect(vaultCheckbox("Start.md").checked).toBe(true);
    expect(dialogButton("Ekle (1)")?.disabled).toBe(false);
  });

  it("shows loading and an empty-folder state without closing the dialog", async () => {
    const request = deferred<unknown>();
    mocks.apiJson.mockImplementation((service: string, method: string, path: string, body?: unknown) => {
      if (service === "gateway") return request.promise;
      return defaultApi(service, method, path, body);
    });
    await mountSources();
    await openSourceDialog("Not klasöründen");
    expect(document.body.textContent).toContain("Notlar yükleniyor…");
    await act(async () => request.resolve({ entries: [] }));
    await settle();
    expect(document.body.textContent).toContain("Bu klasörde not yok");
    expect(dialogButton("Ekle (0)")?.disabled).toBe(true);
    expect(document.querySelector('[role="dialog"]')).not.toBeNull();
  });

  it.each([new ApiError(503, JSON.stringify({ error: "Vault yapılandırılmadı" })), new ApiError(0, "connection refused"), new Error("Network unavailable")])("keeps an unreachable vault open and retries the browse request", async (reason) => {
    mocks.apiJson.mockImplementation((service: string, method: string, path: string, body?: unknown) => {
      if (service === "gateway") return Promise.reject(reason);
      return defaultApi(service, method, path, body);
    });
    await mountSources();
    await openSourceDialog("Not klasöründen");
    expect(document.querySelector('[role="dialog"] [role="alert"]')?.textContent).toBe("Not klasörüne ulaşılamıyor");
    expect(dialogButton("Tekrar dene")).not.toBeNull();
    mocks.apiJson.mockImplementation(defaultApi);
    click(dialogButton("Tekrar dene"));
    await settle();
    expect(vaultCheckbox("Start.md").disabled).toBe(false);
    expect(document.querySelector('[role="dialog"] [role="alert"]')).toBeNull();
    expect(document.querySelector('[role="dialog"]')).not.toBeNull();
  });

  it("ignores a stale browse response after a newer search has completed", async () => {
    const initial = deferred<unknown>();
    mocks.apiJson.mockImplementation((service: string, method: string, path: string, body?: unknown) => {
      if (service === "gateway" && path === "/v1/vault/browse?path=&q=") return initial.promise;
      return defaultApi(service, method, path, body);
    });
    await mountSources();
    await openSourceDialog("Not klasöründen");
    vi.useFakeTimers();
    await act(async () => setValue(document.querySelector<HTMLInputElement>('input[aria-label="Not ya da klasör ara"]')!, "Research"));
    await act(async () => vi.advanceTimersByTimeAsync(250));
    expect(vaultCheckbox("Guides/Research.md")).not.toBeNull();
    await act(async () => initial.resolve({ entries: [{ path: "Old.md", name: "Old.md", type: "note" }] }));
    expect(document.querySelector('input[aria-label="Old.md seç"]')).toBeNull();
    expect(vaultCheckbox("Guides/Research.md")).not.toBeNull();
  });

  it("renders live vault metadata and paths, omits unknown counts, excludes vault bytes, and only offers removal", async () => {
    vi.useFakeTimers({ toFake: ["Date"] });
    vi.setSystemTime(new Date("2026-10-12T11:00:00.000Z"));
    rows = [
      source({ size_bytes: 12 * 1024 }),
      source({ id: 2, kind: "text", size_bytes: 2 * 1024, title: "Meeting", has_file: false }),
      source({ id: 3, kind: "url", title: "Effective Go", url: "https://go.dev/doc/effective_go", size_bytes: 1024, has_file: false, updated_at: "2026-10-12T10:58:00.000Z" }),
      source({ id: 4, kind: "vault", title: "Research", vault_ref: "projects/Research", ref_kind: "folder", ref_count: 3, size_bytes: 512 * 1024, has_file: false }),
      source({ id: 5, kind: "vault", title: "Plan.md", vault_ref: "projects/Research/Plan.md", ref_kind: "note", ref_count: null, size_bytes: 0, has_file: false }),
      source({ id: 6, kind: "vault", title: "Guides", vault_ref: "Guides", ref_kind: "folder", ref_count: null, size_bytes: 0, has_file: false }),
    ];
    await mountSources();
    expect(document.body.textContent).toContain("6 kaynak · 15 KB");
    expect(document.body.textContent).toContain("Link · go.dev · 2 dk önce alındı");
    expect(document.body.textContent).toContain("Notlar · klasör · 3 not · canlı okunur");
    expect(document.body.textContent).toContain("Notlar · not · canlı okunur");
    expect(document.body.textContent).toContain("Notlar · klasör · canlı okunur");
    expect(document.body.textContent).not.toContain("null not");
    expect(document.body.textContent).not.toContain("undefined not");
    expect(document.body.textContent).toContain("projects/Research/Plan.md");
    expect(document.querySelectorAll('[title="Guides"]')).toHaveLength(0);
    click(document.querySelector('button[aria-label="Research kaynak menüsü"]'));
    expect(Array.from(document.querySelectorAll('[role="menuitem"]')).map((item) => item.textContent?.trim())).toEqual(["Kaldır"]);
    expect(menuItem("Önizle")).toBeNull();
    expect(menuItem("Yenile")).toBeNull();
    click(menuItem("Kaldır"));
    click(dialogButton("Kaldır"));
    await settle();
    expect(mocks.apiJson).toHaveBeenCalledWith("backend", "DELETE", "/chat-projects/7/sources/4");
    expect(document.body.textContent).toContain("5 kaynak · 15 KB");
  });
});
