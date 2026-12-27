import { act, useState } from "react";
import { createRoot, type Root } from "react-dom/client";
import { NotesPage, type NotesRoute } from "@/components/app/notes/notes-page";
import { NotesLocationDialog } from "@/components/app/notes/notes-dialogs";
import { newNotePath, noteMarkdown, notesAvailable } from "@/lib/notes";

const mocks = vi.hoisted(() => {
  class ApiError extends Error { constructor(public status: number, public body: string) { super(body); } }
  return { ApiError, apiJson: vi.fn(), browseVault: vi.fn(), openUrl: vi.fn(() => Promise.resolve()) };
});
vi.mock("@/lib/api", () => ({ ApiError: mocks.ApiError, apiJson: mocks.apiJson, browseVault: mocks.browseVault }));
vi.mock("@tauri-apps/plugin-opener", () => ({ openUrl: mocks.openUrl }));

let files: Record<string, string>;
let changes: { id: string; at: string; action: string; path: string; by: string; after?: string; undone?: boolean; old?: string }[];
let root: Root | undefined;
const refuse = (status: number, error: string) => Promise.reject(new mocks.ApiError(status, JSON.stringify({ error })));
const digest = (text: string) => `d:${text}`;

function serve(_: string, method: string, address: string, body?: any): Promise<unknown> {
  const url = new URL(address, "http://x");
  const path = body?.path ?? url.searchParams.get("path");
  const record = (action: string) => {
    const change = { id: `c${changes.length}`, at: new Date().toISOString(), action, path, by: "sen", old: files[path] };
    changes.unshift(change);
    return change;
  };
  const undo = url.pathname.match(/changes\/(.+)\/undo$/);
  if (undo) {
    const change = changes.find((item) => item.id === undo[1])!;
    change.undone = true;
    if (change.old === undefined) delete files[change.path]; else files[change.path] = change.old;
    return Promise.resolve({ change });
  }
  if (url.pathname === "/v1/notes/changes") return Promise.resolve({ changes: [...changes] });
  if (url.pathname === "/v1/notes/search") return Promise.resolve({ hits: Object.keys(files).filter((name) => files[name].includes(url.searchParams.get("q")!)).map((name) => ({ path: name, snippet: files[name] })) });
  if (url.pathname === "/v1/notes/links") return Promise.resolve({ links: [{ target: "Plan", path: "Proje/Plan.md" }, { target: "Yok", path: "" }], backlinks: path === "Proje/Plan.md" ? ["Günlük.md"] : [] });
  if (method === "GET") return path in files ? Promise.resolve({ path, content: files[path], digest: digest(files[path]), modified_at: new Date().toISOString() }) : refuse(404, "Not bulunamadı");
  if (method === "POST") {
    if (path in files) return refuse(409, "Bu adda bir not var");
    const change = record("create"); files[path] = body.content; return Promise.resolve({ change });
  }
  if (!(path in files)) return refuse(404, "Not bulunamadı");
  if (body.digest !== digest(files[path])) return refuse(409, "Not bu arada değişti; yeniden açıp tekrar dene");
  const change = record(method === "PUT" ? "replace" : "delete");
  if (method === "PUT") { files[path] = body.content; Object.assign(change, { after: digest(body.content) }); } else delete files[path];
  return Promise.resolve({ change });
}

beforeEach(() => {
  files = { "Günlük.md": "---\ntag: x\n---\n# Bugün\n[[Plan|Planım]] ve [[Yok]] ve [site](https://example.com/a)", "Proje/Plan.md": "limon" };
  changes = [];
  mocks.apiJson.mockReset().mockImplementation(serve);
  mocks.browseVault.mockReset().mockImplementation((folder: string) => Promise.resolve(folder === "" ? [
    { path: "Proje", name: "Proje", type: "folder", notes: 1 },
    ...Object.keys(files).filter((name) => !name.includes("/")).map((name) => ({ path: name, name, type: "note" }))]
    : Object.keys(files).filter((name) => name.startsWith(`${folder}/`)).map((name) => ({ path: name, name: name.slice(folder.length + 1), type: "note" }))));
  mocks.openUrl.mockClear();
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
});
afterEach(async () => { await act(async () => root?.unmount()); root = undefined; document.body.innerHTML = ""; localStorage.clear(); });

const settle = async (ms = 0) => { for (let i = 0; i < 3; i += 1) await act(async () => { await new Promise((resolve) => setTimeout(resolve, i === 0 ? ms : 0)); }); };
const dirty = vi.fn();
const navigated = vi.fn();
let route: NotesRoute;
function App({ start }: { start: NotesRoute }) {
  const [at, setAt] = useState(start);
  route = at;
  return <NotesPage onDirtyChange={dirty} onNavigate={(next, approved) => { navigated(next, approved); setAt(next); }} route={at} />;
}
async function mount(node: React.ReactNode) {
  const container = document.body.appendChild(document.createElement("div"));
  root = createRoot(container);
  await act(async () => root?.render(node));
  await settle();
}
const button = (name: string, within: ParentNode = document.body) => [...within.querySelectorAll("button")].find((item) => item.getAttribute("aria-label") === name || item.textContent === name);
const click = async (target?: Element | null) => { expect(target).toBeTruthy(); await act(async () => { target!.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true })); }); await settle(); };
const type = async (field: Element | null, value: string) => {
  const proto = field instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
  await act(async () => { Object.getOwnPropertyDescriptor(proto, "value")!.set!.call(field, value); field!.dispatchEvent(new Event("input", { bubbles: true })); });
};
const text = () => document.body.textContent ?? "";
const editor = () => document.querySelector("textarea");

it("lists folders, opens a note and follows its links", async () => {
  await mount(<App start={{ page: "notes" }} />);
  await click(button("Günlük"));
  expect(text()).toContain("Bugün");
  expect(text()).not.toContain("tag: x");
  await click(button("Yok"));
  expect(text()).toContain("\"Yok\" adında bir not yok.");
  await click([...document.querySelectorAll("a")].find((item) => item.textContent === "site"));
  expect(mocks.openUrl).toHaveBeenCalledWith("https://example.com/a");
  await click(button("Planım"));
  expect(route.path).toBe("Proje/Plan.md");
  expect(text()).toContain("Bu nota bağlananlar");
});

it("searches the text of the notes", async () => {
  await mount(<App start={{ page: "notes" }} />);
  await type(document.querySelector("input[aria-label='Notlarda ara']"), "limon");
  await settle(300);
  const results = document.querySelector("ul[aria-label='Arama sonuçları']")!;
  expect(results.querySelectorAll("li")).toHaveLength(1);
  await click(results.querySelector("button"));
  expect(route.path).toBe("Proje/Plan.md");
});

it("saves an edit and takes it back from the list of changes", async () => {
  await mount(<App start={{ page: "notes", path: "Proje/Plan.md" }} />);
  await click(button("Düzenle"));
  await type(editor(), "elma");
  expect(dirty).toHaveBeenLastCalledWith(true);
  await click(button("Kaydet"));
  expect(files["Proje/Plan.md"]).toBe("elma");
  expect(editor()).toBeNull();
  expect(dirty).toHaveBeenLastCalledWith(false);
  await click(button("Değişiklikler"));
  await click(button("Plan: geri al"));
  expect(files["Proje/Plan.md"]).toBe("limon");
  expect(text()).toContain("geri alındı");
  expect(document.querySelector("section")!.textContent).toContain("limon");
});

it("keeps both versions when the note changed elsewhere", async () => {
  await mount(<App start={{ page: "notes", path: "Proje/Plan.md" }} />);
  await click(button("Düzenle"));
  await type(editor(), "benim");
  files["Proje/Plan.md"] = "onun";
  window.dispatchEvent(new Event("focus"));
  await settle();
  expect(editor()!.value).toBe("benim");
  await click(button("Kaydet"));
  expect(text()).toContain("Not bu arada değişti");
  expect(editor()!.value).toBe("benim");
  await click(button("Ayrı not olarak kaydet"));
  expect(files["Proje/Plan.md"]).toBe("onun");
  expect(route.path).toMatch(/^Proje\/Plan \(benim sürümüm .*\)\.md$/);
  expect(files[route.path!]).toBe("benim");
  expect(navigated).toHaveBeenLastCalledWith(route, true);
});

it("brings back what was typed when the app was closed", async () => {
  localStorage.setItem("amadeus.notes.draft", JSON.stringify({ path: "Proje/Plan.md", content: "yarım", digest: digest("limon") }));
  await mount(<App start={{ page: "notes" }} />);
  await click(button("Aç"));
  expect(editor()!.value).toBe("yarım");
  expect(text()).toContain("geri getirildi");
  expect(dirty).toHaveBeenLastCalledWith(true);
  await type(editor(), "yarım kaldı");
  await settle(320);
  expect(JSON.parse(localStorage.getItem("amadeus.notes.draft")!).content).toBe("yarım kaldı");
  await click(button("Kaydet"));
  expect(files["Proje/Plan.md"]).toBe("yarım kaldı");
  expect(localStorage.getItem("amadeus.notes.draft")).toBeNull();
  expect(document.querySelector("section")!.textContent).toContain("yarım kaldı");
  await click(button("Düzenle"));
  await type(editor(), "boşver");
  await settle(320);
  await click(button("Vazgeç"));
  expect(localStorage.getItem("amadeus.notes.draft")).toBeNull();
  expect(files["Proje/Plan.md"]).toBe("yarım kaldı");
});

it("creates a note ready to write, deletes one and brings it back", async () => {
  await mount(<App start={{ page: "notes" }} />);
  await click(button("Yeni not"));
  const field = document.querySelector("input[aria-label='Notun adı']");
  await type(field, "a/b");
  await click(button("Oluştur"));
  expect(text()).toContain("Bu ad kullanılamaz");
  await type(field, "Yeni");
  await click(button("Oluştur"));
  expect(files["Yeni.md"]).toBe("");
  expect(editor()).not.toBeNull();
  await click(button("Vazgeç"));
  await click(button("Sil"));
  expect("Yeni.md" in files).toBe(false);
  await click(button("Geri al"));
  expect(files["Yeni.md"]).toBe("");
});

it("chooses the folder and offers a restart", async () => {
  let at = { folder: "/Users/dev/A", next: "", found: true, synced: false };
  mocks.apiJson.mockImplementation((_: string, method: string, __: string, body?: any) => {
    if (method === "PUT") { if (body.folder.endsWith("kotu")) return refuse(400, "Gizli bir klasör not klasörü olamaz"); at = { ...at, next: body.folder }; }
    return Promise.resolve(at);
  });
  const pick = vi.fn().mockResolvedValueOnce("/kotu").mockResolvedValueOnce("/Users/dev/B");
  const relaunch = vi.fn(() => Promise.resolve());
  await mount(<NotesLocationDialog onClose={() => {}} pickFolder={pick} relaunch={relaunch} />);
  await click(button("Başka klasör seç"));
  expect(text()).toContain("Gizli bir klasör");
  expect(button("Yeniden başlat")).toBeUndefined();
  await click(button("Başka klasör seç"));
  expect(text()).toContain("Yeniden başlatınca kullanılacak: /Users/dev/B");
  await click(button("Yeniden başlat"));
  expect(relaunch).toHaveBeenCalledOnce();
  expect(text()).toContain("Kendi sunucum");
});

it("turns note syntax into Markdown outside code only", () => {
  expect(noteMarkdown("---\na: 1\n---\n[[A b#c|d]] `[[x]]`\n```\n[[y]]\n```\n~~~\n[[z]]\n~~~\n![[r.png]]")).toBe("[d](#not/A%20b) `[[x]]`\n```\n[[y]]\n```\n~~~\n[[z]]\n~~~\n[r.png](#not/r.png)");
  expect(noteMarkdown("metin\n---\nx\n---\n")).toBe("metin\n---\nx\n---\n");
  expect(noteMarkdown("[[f (1)]]")).toBe("[f (1)](#not/f%20%281%29)");
});

it("accepts only names a file can have, and hides without the capability", () => {
  expect(newNotePath("", " Fikir.md ")).toBe("Fikir.md");
  expect(newNotePath("Proje", "x")).toBe("Proje/x.md");
  for (const bad of ["", "  ", ".gizli", "a/b", "a:b", "x".repeat(121)]) expect(newNotePath("", bad)).toBeNull();
  expect(notesAvailable(null)).toBe(false);
});
