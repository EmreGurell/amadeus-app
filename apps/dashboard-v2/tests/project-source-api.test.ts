const mocks = vi.hoisted(() => ({ invoke: vi.fn() }));
vi.mock("@tauri-apps/api/core", () => ({ Channel: class {}, invoke: mocks.invoke }));

import { addProjectSourceUrl, addProjectSourceVault, browseVault, refreshProjectSource } from "@/lib/api";

beforeEach(() => {
  mocks.invoke.mockReset();
  mocks.invoke.mockResolvedValue({ status: 201, body: JSON.stringify({ id: 12, url: null, vault_ref: null, ref_kind: null, ref_count: null, updated_at: "2026-10-12T10:00:00.000Z" }) });
});

describe("project source API", () => {
  it("sends the URL and vault bodies through the backend transport and preserves nullable fields and dates", async () => {
    const link = await addProjectSourceUrl(7, { url: "https://go.dev/doc" });
    expect(mocks.invoke).toHaveBeenLastCalledWith("api_request", { service: "backend", method: "POST", path: "/chat-projects/7/sources/url", body: { url: "https://go.dev/doc" } });
    expect(link.ref_kind).toBeNull();
    expect(link.ref_count).toBeNull();
    expect(link.updated_at).toBe("2026-10-12T10:00:00.000Z");
    await addProjectSourceVault(7, { ref: "projects/Research" });
    expect(mocks.invoke).toHaveBeenLastCalledWith("api_request", { service: "backend", method: "POST", path: "/chat-projects/7/sources/vault", body: { ref: "projects/Research" } });
    await refreshProjectSource(7, 12);
    expect(mocks.invoke).toHaveBeenLastCalledWith("api_request", { service: "backend", method: "POST", path: "/chat-projects/7/sources/12/refresh", body: undefined });
  });

  it("encodes gateway browse paths and queries and unwraps the entries response", async () => {
    const entries = [{ path: "Projects/Research.md", name: "Research.md", type: "note" }];
    mocks.invoke.mockResolvedValue({ status: 200, body: JSON.stringify({ entries }) });
    expect(await browseVault("Projects/Design & Notes", "plan + tasarım")).toEqual(entries);
    expect(mocks.invoke).toHaveBeenCalledWith("api_request", { service: "gateway", method: "GET", path: "/v1/vault/browse?path=Projects%2FDesign+%26+Notes&q=plan+%2B+tasar%C4%B1m", body: undefined });
    mocks.invoke.mockResolvedValue({ status: 200, body: JSON.stringify({ entries: null }) });
    expect(await browseVault()).toEqual([]);
    expect(mocks.invoke).toHaveBeenLastCalledWith("api_request", { service: "gateway", method: "GET", path: "/v1/vault/browse?path=&q=", body: undefined });
  });

  it("preserves backend and gateway failures as ApiError for the dialogs and refresh banner", async () => {
    const body = JSON.stringify({ message: "Bu adres zaten ekli" });
    mocks.invoke.mockResolvedValue({ status: 409, body });
    await expect(addProjectSourceUrl(7, { url: "https://go.dev/doc" })).rejects.toMatchObject({ name: "ApiError", status: 409, body });
    mocks.invoke.mockResolvedValue({ status: 503, body: JSON.stringify({ error: "Vault yapılandırılmadı" }) });
    await expect(browseVault()).rejects.toMatchObject({ name: "ApiError", status: 503 });
    mocks.invoke.mockResolvedValue({ status: 502, body: "Zaman aşımı" });
    await expect(refreshProjectSource(7, 12)).rejects.toMatchObject({ name: "ApiError", status: 502, body: "Zaman aşımı" });
  });

  it("resolves missing folder counts in global search results and preserves capped counts and result order", async () => {
    const folder = { path: "Projects/Design & Notes", name: "Design & Notes", type: "folder" };
    const note = { path: "Guides/Design.md", name: "Design.md", type: "note" };
    mocks.invoke.mockImplementation((_command: string, args: { path: string }) => {
      if (args.path.startsWith("/v1/vault/browse?")) return Promise.resolve({ status: 200, body: JSON.stringify({ entries: [folder, note] }) });
      return Promise.resolve({ status: 200, body: JSON.stringify({ ref: folder.path, type: "folder", name: folder.name, notes: 1000, notes_capped: true }) });
    });
    expect(await browseVault("", "Design")).toEqual([{ ...folder, notes: 1000, notes_capped: true }, note]);
    expect(mocks.invoke).toHaveBeenCalledWith("api_request", { service: "gateway", method: "GET", path: "/v1/vault/resolve?ref=Projects%2FDesign+%26+Notes", body: undefined });
    expect(mocks.invoke).toHaveBeenCalledTimes(2);
  });
});
