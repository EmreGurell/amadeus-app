import type { Project } from "@/lib/api";
import {
  claudeImportAccounts, claudeImportAvailable, claudeImportErrorMessage, createContinuedChat, importClaudeSession,
  isFolderProblem, listClaudeSessions, matchingProject, type ClaudeImportResult,
} from "@/lib/claude-import";
import type { GatewayMeta } from "@/lib/gateway-compat";

const mocks = vi.hoisted(() => {
  class ApiError extends Error {
    constructor(public status: number, public body: string) { super(body); }
  }
  return { apiJson: vi.fn(), ApiError };
});
vi.mock("@/lib/api", () => ({ apiJson: mocks.apiJson, ApiError: mocks.ApiError }));

const meta = (capabilities: string[]): GatewayMeta => ({ apiVersion: 1, minClientApi: 1, capabilities, gatewayVersion: "x" });
const gatewayError = (status: number, code: string) => new mocks.ApiError(status, JSON.stringify({ error: "x", code }));
const project = (id: number, repo_path: string): Project => ({ id, name: `p${id}`, repo_path, vault_note: "" });

function result(extra: Partial<ClaudeImportResult> = {}): ClaudeImportResult {
  return {
    cli_session_id: "new-uuid", workdir: "/Users/dev/app", title: "Eski sohbet", model: "claude-opus-x",
    items: [{ id: "cc-1", kind: "user", text: "merhaba", tool: null, input: null, output: null, is_error: null, cost_usd: null, input_tokens: null, output_tokens: null }],
    items_truncated: false, skipped_lines: 0, ...extra,
  };
}

// mockReset would make a mock that throws fail the test that triggered it (vitest 5); clear and re-arm instead.
beforeEach(() => { mocks.apiJson.mockClear(); mocks.apiJson.mockImplementation(() => Promise.resolve(undefined)); });

describe("claudeImportAvailable", () => {
  it("is on only when the local gateway says so; an unknown gateway does not offer it", () => {
    expect(claudeImportAvailable(null)).toBe(false);
    expect(claudeImportAvailable(meta(["chat.stream", "chat.journal"]))).toBe(false);
    expect(claudeImportAvailable(meta(["chat.stream", "chat.claude_import"]))).toBe(true);
  });
});

describe("gateway client", () => {
  it("lists with the page size, the search and the cursor, on the gateway", async () => {
    mocks.apiJson.mockResolvedValue({ sessions: [], next_cursor: "", truncated: false });
    await listClaudeSessions({ query: "  fatura ", cursor: "c1" });
    const [service, method, path] = mocks.apiJson.mock.calls[0];
    expect([service, method]).toEqual(["gateway", "GET"]);
    expect(path).toBe("/v1/claude-sessions?limit=30&q=fatura&cursor=c1");
    await listClaudeSessions();
    expect(mocks.apiJson.mock.calls[1][2]).toBe("/v1/claude-sessions?limit=30");
  });

  it("imports with the account and the folder only when given", async () => {
    mocks.apiJson.mockResolvedValue(result());
    await importClaudeSession("11111111-1111-4111-8111-111111111111", { account_id: "claude-1" });
    const [service, method, path, body] = mocks.apiJson.mock.calls[0];
    expect([service, method, path, body]).toEqual(["gateway", "POST", "/v1/claude-sessions/11111111-1111-4111-8111-111111111111/import", { account_id: "claude-1" }]);
  });
});

describe("error messages", () => {
  it("come from the code, never from the server's text", () => {
    const withPath = new mocks.ApiError(422, JSON.stringify({ error: "/Users/dev/secret-client", code: "workdir_invalid" }));
    const text = claudeImportErrorMessage(withPath, "x");
    expect(text).toContain("Klasör bulunamadı");
    expect(text).not.toContain("secret-client");
    expect(claudeImportErrorMessage(gatewayError(413, "session_too_large"), "x")).toContain("64 MB");
    expect(claudeImportErrorMessage(gatewayError(422, "account_not_logged_in"), "x")).toContain("giriş");
    expect(claudeImportErrorMessage(gatewayError(500, "import_failed"), "Sohbet sürdürülemedi.")).toBe("Sohbet sürdürülemedi.");
    expect(claudeImportErrorMessage(new mocks.ApiError(0, "boom"), "x")).toBe("Amadeus servisine ulaşılamadı.");
    expect(claudeImportErrorMessage(new Error("kaçak"), "yedek")).toBe("yedek");
  });

  it("tells folder problems from the rest", () => {
    for (const code of ["workdir_required", "workdir_invalid", "workdir_outside_roots"]) expect(isFolderProblem(gatewayError(422, code))).toBe(true);
    expect(isFolderProblem(gatewayError(422, "account_invalid"))).toBe(false);
    expect(isFolderProblem(new Error("x"))).toBe(false);
  });
});

describe("helpers", () => {
  it("matches a repository only on the exact folder", () => {
    const projects = [project(1, "/Users/dev/app/"), project(2, "/Users/dev/other")];
    expect(matchingProject(projects, "/Users/dev/app")?.id).toBe(1);
    expect(matchingProject(projects, "/Users/dev/app/sub")).toBeUndefined();
    expect(matchingProject(projects, "/")).toBeUndefined();
  });

  it("offers only enabled Claude accounts with a login of their own", () => {
    const rows = [
      { id: "c1", brand: "claude", active: true }, { id: "c2", brand: "claude", active: false },
      { id: "k1", brand: "claude", active: true, auth: "api-key" }, { id: "x1", brand: "codex", active: true },
      { id: "l1", brand: "claude", active: true, local: true }, { id: "c3", brand: "claude", active: true, auth: "subscription-cli" },
    ];
    expect(claudeImportAccounts(rows).map((row) => row.id)).toEqual(["c1", "c3"]);
  });
});

describe("createContinuedChat", () => {
  it("makes the row with the id, account and folder the first turn will send, then saves the history", async () => {
    mocks.apiJson.mockImplementation((service: string, method: string, path: string) =>
      Promise.resolve(method === "POST" ? { id: 77, path } : { status: "ok" }));
    const created = await createContinuedChat({ result: result(), fallbackTitle: "yedek", accountId: "claude-1", model: "claude-opus-x", projects: [] });
    expect(created.id).toBe(77);
    const [post, put] = mocks.apiJson.mock.calls;
    expect(post.slice(0, 3)).toEqual(["backend", "POST", "/chat/sessions"]);
    expect(post[3]).toMatchObject({
      brand: "claude", account_id: "claude-1", model: "claude-opus-x", cli_session_id: "new-uuid",
      adhoc_workdir: "/Users/dev/app", project_id: null, title: "Eski sohbet", agent_id: null, parent_session_id: null,
    });
    expect(put.slice(0, 3)).toEqual(["backend", "PUT", "/chat/sessions/77/messages"]);
    expect(put[3]).toEqual(result().items);
  });

  it("uses the repository's project when the folder is one, and no model when none is known", async () => {
    mocks.apiJson.mockResolvedValue({ id: 5 });
    await createContinuedChat({ result: result(), fallbackTitle: "", accountId: "c", projects: [project(9, "/Users/dev/app")] });
    const body = mocks.apiJson.mock.calls[0][3];
    expect(body).toMatchObject({ project_id: 9, adhoc_workdir: null, model: null });
  });

  it("falls back to a title when the gateway sent none", async () => {
    mocks.apiJson.mockResolvedValue({ id: 5 });
    await createContinuedChat({ result: result({ title: "  " }), fallbackTitle: "Listedeki ad", accountId: "c", projects: [] });
    expect(mocks.apiJson.mock.calls[0][3].title).toBe("Listedeki ad");
  });

  it("deletes the new row when the history cannot be saved, and reports that failure", async () => {
    const failure = new mocks.ApiError(500, "disk");
    mocks.apiJson.mockImplementation((_s: string, method: string) =>
      method === "POST" ? Promise.resolve({ id: 77 }) : method === "PUT" ? Promise.reject(failure) : Promise.resolve({ status: "deleted" }));
    await expect(createContinuedChat({ result: result(), fallbackTitle: "", accountId: "c", projects: [] })).rejects.toBe(failure);
    const del = mocks.apiJson.mock.calls.find((call) => call[1] === "DELETE");
    expect(del?.slice(0, 3)).toEqual(["backend", "DELETE", "/chat/sessions/77"]);
  });

  it("still reports the save failure when the cleanup fails too", async () => {
    const failure = new mocks.ApiError(500, "disk");
    const warn = vi.spyOn(console, "warn").mockImplementation(() => undefined);
    const cleanupFailure = new mocks.ApiError(500, "again");
    mocks.apiJson.mockImplementation((_s: string, method: string) =>
      { if (method === "POST") return Promise.resolve({ id: 77 }); throw method === "PUT" ? failure : cleanupFailure; });
    const outcome = await createContinuedChat({ result: result(), fallbackTitle: "", accountId: "c", projects: [] }).then(() => null, (error: unknown) => error);
    expect(outcome).toBe(failure);
    warn.mockRestore();
  });

  it("makes nothing more when the row itself cannot be made", async () => {
    const refused = new mocks.ApiError(400, "bad");
    mocks.apiJson.mockImplementation(() => { throw refused; });
    const outcome = await createContinuedChat({ result: result(), fallbackTitle: "", accountId: "c", projects: [] }).then(() => null, (error: unknown) => error);
    expect(outcome).toMatchObject({ status: 400 });
    expect(mocks.apiJson).toHaveBeenCalledTimes(1);
  });
});
