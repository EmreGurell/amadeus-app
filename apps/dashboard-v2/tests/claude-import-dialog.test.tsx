import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { ClaudeImportDialog } from "@/components/app/claude-import-dialog";
import type { Project } from "@/lib/api";
import type { ClaudeImportResult, ClaudeSessionRow } from "@/lib/claude-import";

const mocks = vi.hoisted(() => {
  class ApiError extends Error {
    constructor(public status: number, public body: string) { super(body); }
  }
  return { apiJson: vi.fn(), pickFolder: vi.fn(), ApiError };
});
vi.mock("@/lib/api", () => ({ apiJson: mocks.apiJson, apiJsonWithTimeout: vi.fn(), ApiError: mocks.ApiError }));
vi.mock("@/lib/folder-picker", () => ({ pickFolder: mocks.pickFolder }));
vi.mock("@/components/app/model-picker", () => ({ readModelCatalog: () => null }));
vi.mock("@/hooks/use-voice-dictation-support", () => ({ useVoiceDictationSupported: () => false }));

const HOME = "/Users/dev";
const gatewayError = (status: number, code: string) => new mocks.ApiError(status, JSON.stringify({ error: "x", code }));

function row(n: number, extra: Partial<ClaudeSessionRow> = {}): ClaudeSessionRow {
  return { id: `00000000-0000-4000-8000-00000000000${n}`, title: `Sohbet ${n}`, workdir: `${HOME}/app${n}`, workdir_ok: true,
    updated_at: "2026-12-01T10:00:00.000Z", size_bytes: 2048, too_large: false, ...extra };
}

function imported(extra: Partial<ClaudeImportResult> = {}): ClaudeImportResult {
  return { cli_session_id: "new-uuid", workdir: `${HOME}/app1`, title: "İçe alınan", model: "", items: [
    { id: "cc-1", kind: "user", text: "merhaba", tool: null, input: null, output: null, is_error: null, cost_usd: null, input_tokens: null, output_tokens: null }],
  items_truncated: false, skipped_lines: 0, ...extra };
}

interface Server {
  pages: { sessions: ClaudeSessionRow[]; next_cursor: string }[];
  accounts: object[];
  importResult: () => Promise<ClaudeImportResult>;
  putFails: boolean;
}
let server: Server;
let root: Root | undefined;
const calls = () => mocks.apiJson.mock.calls.map(([service, method, path, body]) => ({ service, method, path: String(path), body }));
const callsTo = (method: string, path: RegExp) => calls().filter((call) => call.method === method && path.test(call.path));

function install() {
  mocks.apiJson.mockImplementation((service: string, method: string, path: string) => {
    if (service === "gateway" && method === "GET" && path.startsWith("/v1/claude-sessions")) {
      const cursor = new URL(path, "http://x").searchParams.get("cursor");
      const index = cursor ? Number(cursor) : 0;
      const page = server.pages[index] ?? { sessions: [], next_cursor: "" };
      return Promise.resolve({ ...page, truncated: false });
    }
    if (service === "gateway" && method === "POST") return server.importResult();
    if (service === "backend" && method === "GET" && path === "/accounts") return Promise.resolve(server.accounts);
    if (service === "backend" && method === "POST" && path === "/chat/sessions") return Promise.resolve({ id: 77 });
    if (service === "backend" && method === "PUT") return server.putFails ? Promise.reject(new mocks.ApiError(500, "disk")) : Promise.resolve({ status: "ok" });
    if (service === "backend" && method === "DELETE") return Promise.resolve({ status: "deleted" });
    return Promise.reject(new Error(`unexpected ${method} ${path}`));
  });
}

const claudeAccount = (id: string, extra: object = {}) => ({ id, brand: "claude", active: true, model: null, in_cooldown: false, cooldown_until: null, ...extra });

beforeEach(() => {
  server = { pages: [{ sessions: [row(1), row(2)], next_cursor: "" }], accounts: [claudeAccount("claude-1")], importResult: () => Promise.resolve(imported()), putFails: false };
  mocks.apiJson.mockReset();
  mocks.pickFolder.mockReset();
  install();
  Element.prototype.scrollIntoView = vi.fn();
});

afterEach(async () => {
  if (root) await act(async () => root?.unmount());
  root = undefined;
  document.body.innerHTML = "";
});

async function settle() {
  await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });
  await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });
}

async function mount(props: { projects?: Project[] } = {}) {
  const onClose = vi.fn();
  const onOpenChat = vi.fn();
  const container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  await act(async () => root?.render(<ClaudeImportDialog homeDir={HOME} onClose={onClose} onOpenChat={onOpenChat} pickFolder={mocks.pickFolder} projects={props.projects ?? []} />));
  await settle();
  return { onClose, onOpenChat };
}

const q = <T extends Element = HTMLElement>(selector: string) => document.body.querySelector<T>(selector);
const button = (name: string) => [...document.body.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.includes(name) || b.getAttribute("aria-label") === name);
const click = async (target: Element | undefined | null) => { await act(async () => { target?.dispatchEvent(new MouseEvent("click", { bubbles: true })); }); await settle(); };
const rowButton = (title: string) => [...document.body.querySelectorAll<HTMLButtonElement>("ul[aria-label='Claude Code sohbetleri'] button")].find((b) => b.textContent?.includes(title));

describe("list step", () => {
  it("shows the title, the folder with ~ and the date, and the plain note", async () => {
    await mount();
    expect(document.body.textContent).toContain("Claude Code sohbetini sürdür");
    expect(document.body.textContent).toContain("Sohbet 1");
    expect(document.body.textContent).toContain("~/app1");
    expect(document.body.textContent).not.toContain(`${HOME}/app1`);
    expect(document.body.textContent).toContain("Kopyası sürdürülür; terminaldeki sohbet değişmez.");
  });

  it("loads more with the cursor and does not repeat a row", async () => {
    server.pages = [{ sessions: [row(1), row(2)], next_cursor: "1" }, { sessions: [row(2), row(3)], next_cursor: "" }];
    await mount();
    await click(button("Daha fazla"));
    const titles = [...document.body.querySelectorAll("ul[aria-label='Claude Code sohbetleri'] li")].map((li) => li.textContent);
    expect(titles).toHaveLength(3);
    expect(button("Daha fazla")).toBeUndefined();
    expect(callsTo("GET", /cursor=1/)).toHaveLength(1);
  });

  it("goes on by itself over pages without a match, so an old chat is still found", async () => {
    server.pages = [{ sessions: [], next_cursor: "1" }, { sessions: [], next_cursor: "2" }, { sessions: [row(3)], next_cursor: "" }];
    await mount();
    expect(rowButton("Sohbet 3")).toBeDefined();
    expect(document.body.textContent).not.toContain("bulunamadı");
  });

  it("disables a too large chat and says why; a missing folder is noted but the row still opens", async () => {
    server.pages = [{ sessions: [row(1, { too_large: true }), row(2, { workdir_ok: false })], next_cursor: "" }];
    await mount();
    const big = rowButton("Sohbet 1")!;
    expect(big.disabled).toBe(true);
    expect(document.getElementById(big.getAttribute("aria-describedby")!)?.textContent).toContain("64 MB");
    expect(rowButton("Sohbet 2")!.disabled).toBe(false);
    expect(document.body.textContent).toContain("klasör yok ya da izinli değil");
  });

  it("searches after a pause, from the first page", async () => {
    await mount();
    const input = q<HTMLInputElement>("input[aria-label='Sohbet ya da klasör ara']")!;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")?.set?.call(input, "fatura");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    // two 250 ms pauses, each one started by the render the other one's end caused
    for (let step = 0; step < 3; step += 1) await act(async () => { await new Promise((resolve) => setTimeout(resolve, 300)); });
    expect(callsTo("GET", /q=fatura/)).toHaveLength(1);
    expect(callsTo("GET", /q=fatura.*cursor|cursor.*q=fatura/)).toHaveLength(0);
  });

  it("says when there is nothing, and when the list cannot be read (with a retry)", async () => {
    server.pages = [{ sessions: [], next_cursor: "" }];
    await mount();
    expect(document.body.textContent).toContain("bulunamadı");
    await act(async () => root?.unmount());
    root = undefined;
    document.body.innerHTML = "";
    mocks.apiJson.mockImplementationOnce(() => Promise.reject(new mocks.ApiError(500, "{}")));
    await mount();
    expect(q("[role='alert']")?.textContent).toContain("Sohbetler listelenemedi.");
    server.pages = [{ sessions: [row(1)], next_cursor: "" }];
    await click(button("Tekrar dene"));
    expect(document.body.textContent).toContain("Sohbet 1");
  });
});

describe("account and folder step", () => {
  async function pick(title = "Sohbet 1") { await click(rowButton(title)); }

  it("preselects the only account and continues: import, new row, history, then opens the chat", async () => {
    const { onClose, onOpenChat } = await mount();
    await pick();
    expect(document.body.textContent).toContain("Hesabı ve klasörü seç.");
    expect(q<HTMLInputElement>("input[type=radio]")?.checked).toBe(true);
    expect(button("Sürdür")!.disabled).toBe(false);
    await click(button("Sürdür"));
    const imports = callsTo("POST", /\/import$/);
    expect(imports).toHaveLength(1);
    expect(imports[0].service).toBe("gateway");
    expect(imports[0].body).toEqual({ account_id: "claude-1" }); // the file's own folder: the gateway uses it
    const [created] = callsTo("POST", /^\/chat\/sessions$/);
    expect(created.body).toMatchObject({ brand: "claude", account_id: "claude-1", cli_session_id: "new-uuid", adhoc_workdir: `${HOME}/app1`, title: "İçe alınan" });
    expect(callsTo("PUT", /^\/chat\/sessions\/77\/messages$/)).toHaveLength(1);
    expect(onOpenChat).toHaveBeenCalledWith(77);
    expect(onClose).toHaveBeenCalled();
  });

  it("offers only enabled Claude accounts of their own, and makes the person choose among several", async () => {
    server.accounts = [claudeAccount("claude-1"), claudeAccount("claude-2"), claudeAccount("off", { active: false }),
      { ...claudeAccount("key"), auth: "api-key" }, { ...claudeAccount("codex-1"), brand: "codex" }];
    await mount();
    await pick();
    const radios = [...document.body.querySelectorAll<HTMLInputElement>("input[type=radio]")];
    expect(radios.map((r) => r.value)).toEqual(["claude-1", "claude-2"]);
    expect(radios.some((r) => r.checked)).toBe(false);
    expect(button("Sürdür")!.disabled).toBe(true);
    await click(radios[1]);
    expect(button("Sürdür")!.disabled).toBe(false);
    await click(button("Sürdür"));
    expect(callsTo("POST", /\/import$/)[0].body).toEqual({ account_id: "claude-2" });
  });

  it("says so when there is no usable account", async () => {
    server.accounts = [claudeAccount("off", { active: false })];
    await mount();
    await pick();
    expect(q("[role='alert']")?.textContent).toContain("Etkin bir Claude hesabı yok");
    expect(button("Sürdür")!.disabled).toBe(true);
  });

  it("asks for a folder when the chat's own is gone, and sends the chosen one", async () => {
    server.pages = [{ sessions: [row(1, { workdir_ok: false })], next_cursor: "" }];
    server.importResult = () => Promise.resolve(imported({ workdir: "/Users/dev/yeni" }));
    mocks.pickFolder.mockResolvedValue("/Users/dev/yeni");
    await mount();
    await pick();
    expect(button("Sürdür")!.disabled).toBe(true);
    expect(document.body.textContent).toContain("bir klasör seç");
    await click(button("Klasör seç"));
    expect(button("Sürdür")!.disabled).toBe(false);
    await click(button("Sürdür"));
    expect(callsTo("POST", /\/import$/)[0].body).toEqual({ account_id: "claude-1", workdir: "/Users/dev/yeni" });
    expect(callsTo("POST", /^\/chat\/sessions$/)[0].body.adhoc_workdir).toBe("/Users/dev/yeni"); // what the gateway returned
  });

  it("uses the project of a matching repository, as a normal chat in it would", async () => {
    await mount({ projects: [{ id: 9, name: "app", repo_path: `${HOME}/app1`, vault_note: "" }] });
    await pick();
    await click(button("Sürdür"));
    expect(callsTo("POST", /^\/chat\/sessions$/)[0].body).toMatchObject({ project_id: 9, adhoc_workdir: null });
  });

  it("asks for a folder again when the gateway refuses the one in use", async () => {
    server.importResult = () => Promise.reject(gatewayError(422, "workdir_outside_roots"));
    await mount();
    await pick();
    await click(button("Sürdür"));
    expect(q("[role='alert']")?.textContent).toContain("izin verilen köklerin dışında");
    expect(button("Sürdür")!.disabled).toBe(true);
    expect(button("Klasör seç")).toBeDefined();
    expect(callsTo("POST", /^\/chat\/sessions$/)).toHaveLength(0);
  });

  it("does not send twice while one is running", async () => {
    let finish: (value: ClaudeImportResult) => void = () => undefined;
    server.importResult = () => new Promise((resolve) => { finish = resolve; });
    await mount();
    await pick();
    const go = button("Sürdür")!;
    await click(go);
    await click(go);
    await click(button("Sürdür"));
    expect(callsTo("POST", /\/import$/)).toHaveLength(1);
    expect(button("Sürdür")!.disabled).toBe(true);
    expect(button("Geri")!.disabled).toBe(true);
    await act(async () => finish(imported()));
    await settle();
    expect(callsTo("POST", /^\/chat\/sessions$/)).toHaveLength(1);
  });

  it("removes the new row and shows the error when the history cannot be saved", async () => {
    server.putFails = true;
    const { onClose, onOpenChat } = await mount();
    await pick();
    await click(button("Sürdür"));
    expect(callsTo("DELETE", /^\/chat\/sessions\/77$/)).toHaveLength(1);
    expect(q("[role='alert']")?.textContent).toContain("Sohbet sürdürülemedi.");
    expect(onOpenChat).not.toHaveBeenCalled();
    expect(onClose).not.toHaveBeenCalled();
    expect(button("Sürdür")!.disabled).toBe(false); // can be tried again
  });

  it("shows a message from the error's code, not the gateway's text", async () => {
    server.importResult = () => Promise.reject(new mocks.ApiError(413, JSON.stringify({ error: "/Users/dev/gizli-musteri/x", code: "session_too_large" })));
    await mount();
    await pick();
    await click(button("Sürdür"));
    expect(q("[role='alert']")?.textContent).toContain("64 MB");
    expect(document.body.textContent).not.toContain("gizli-musteri");
  });

  it("does not set up or open a chat once the window was closed during the copy", async () => {
    let finish: (value: ClaudeImportResult) => void = () => {};
    server.importResult = () => new Promise((resolve) => { finish = resolve; });
    const { onOpenChat } = await mount();
    await pick();
    await click(button("Sürdür"));
    await act(async () => root?.unmount());
    root = undefined;
    finish(imported());
    await settle();
    expect(callsTo("POST", /^\/chat\/sessions$/)).toHaveLength(0);
    expect(onOpenChat).not.toHaveBeenCalled();
  });

  it("goes back to the list", async () => {
    await mount();
    await pick();
    await click(button("Geri"));
    expect(rowButton("Sohbet 2")).toBeDefined();
  });
});
