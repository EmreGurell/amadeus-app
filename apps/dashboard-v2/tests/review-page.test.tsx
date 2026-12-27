import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { ReviewPage } from "@/components/app/review/review-page";
import { ApiError } from "@/lib/api";
const mocks = vi.hoisted(() => ({ json: vi.fn(), servers: [{ id: "remote", name: "Sunucu", signed_in: true }] }));
vi.mock("@/lib/api", async () => ({ ...await vi.importActual<typeof import("@/lib/api")>("@/lib/api"), apiJson: mocks.json }));
vi.mock("@/lib/connection-client", async () => ({ ...await vi.importActual<typeof import("@/lib/connection-client")>("@/lib/connection-client"), useServers: () => ({ list: { servers: mocks.servers } }) }));
vi.mock("@/components/app/confirm-dialog", () => ({ useConfirm: () => async () => true }));
const task = { id: 7, prompt: "Görev", status: "paused", output: "Sonuç", error_message: "verification_pending: Sonuç bağımsız inceleme bekliyor", updated_at: "2026-01-01T00:00:00.000Z", verification_profile: null, verification_worktree_cleaned_at: null, verification_worktree_cleanup_error: null, worktree_path: null, start_commit_sha: null, branch_name: null, project_id: null };
let host: HTMLDivElement; let root: Root;
const render = async (route: {page: "review"; env?: string; taskId?: number}) => act(async () => { root.render(<ReviewPage route={route} onNavigate={() => {}} />); });
const button = (label: string) => [...host.querySelectorAll("button")].find((item) => item.textContent === label)!;
beforeEach(() => { globalThis.IS_REACT_ACT_ENVIRONMENT = true; host = document.createElement("div"); document.body.append(host); root = createRoot(host); mocks.servers[0].signed_in = true; mocks.json.mockReset(); });
afterEach(async () => { await act(async () => root.unmount()); host.remove(); });
it("requires evidence and sends the exact version to the chosen environment; conflict refreshes state", async () => {
  let reviewed = false;
  mocks.json.mockImplementation((_s, method, path) => {
    if (method === "POST") { reviewed = true; return Promise.reject(new ApiError(409, "conflict")); }
    const row = reviewed ? { ...task, status: "done", error_message: "verification_accepted: kanıt" } : task;
    return Promise.resolve(path === "/tasks" ? [row] : row);
  });
  await render({ page: "review", env: "remote", taskId: 7 });
  expect(button("Kabul et").disabled).toBe(true);
  const textarea = host.querySelector("textarea")!;
  await act(async () => { const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!; setter.call(textarea, "  kanıt  "); textarea.dispatchEvent(new Event("input", { bubbles: true })); });
  await act(async () => { button("Kabul et").click(); });
  const call = mocks.json.mock.calls.find((args) => args[1] === "POST")!;
  expect(call[3]).toEqual({ accepted: true, evidence: "kanıt", expected_updated_at: task.updated_at }); expect(call[6]).toBe("remote");
  expect(host.textContent).toContain("zaten incelendi"); expect(button("Kabul et")).toBeUndefined();
});
it("keeps environments isolated when an old response arrives and blocks signed-out servers", async () => {
  let resolveLocal!: (value: unknown) => void;
  mocks.json.mockImplementation((_s, _m, path, _b, _t, _k, target) => target ? Promise.resolve(path === "/tasks" ? [{ ...task, prompt: "Uzak" }] : task) : new Promise((resolve) => { resolveLocal = resolve; }));
  await render({ page: "review" }); await render({ page: "review", env: "remote" });
  await act(async () => { resolveLocal([task]); });
  expect(host.textContent).toContain("Uzak"); expect(host.textContent).not.toContain("#7 · Görev");
  mocks.servers[0].signed_in = false; await render({ page: "review", env: "remote" });
  expect(host.textContent).toContain("giriş gerekli");
});
it("disables writes after a reviewer authorization failure", async () => {
  mocks.json.mockImplementation((_s, method, path) => method === "POST" ? Promise.reject(new ApiError(403, "forbidden")) : Promise.resolve(path === "/tasks" ? [task] : task));
  await render({ page: "review", taskId: 7 });
  const textarea = host.querySelector("textarea")!;
  await act(async () => { Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(textarea, "kanıt"); textarea.dispatchEvent(new Event("input", { bubbles: true })); });
  await act(async () => { button("Reddet").click(); });
  expect(host.textContent).toContain("Yetki hatası (403)"); expect(button("Reddet").disabled).toBe(true);
});
it("invalidates evidence and diff after the task version changes", async () => {
  let version = task.updated_at;
  const row = { ...task, worktree_path: "worktree", start_commit_sha: "start" };
  mocks.json.mockImplementation((_s, _method, path) => path.endsWith("/diff") ? Promise.resolve({ files: [], files_truncated: false, diff: "eski diff", diff_truncated: false }) : Promise.resolve(path === "/tasks" ? [{ ...row, updated_at: version }] : { ...row, updated_at: version }));
  await render({ page: "review", taskId: 7 });
  const textarea = host.querySelector("textarea")!;
  await act(async () => { Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(textarea, "eski kanıt"); textarea.dispatchEvent(new Event("input", { bubbles: true })); button("Değişiklikleri göster").click(); });
  expect(host.textContent).toContain("eski diff");
  version = "2026-01-02T00:00:00.000Z";
  await act(async () => { button("Yenile").click(); });
  expect((host.querySelector("textarea") as HTMLTextAreaElement).value).toBe("");
  expect(host.textContent).not.toContain("eski diff"); expect(button("Kabul et").disabled).toBe(true);
});
it("does not offer diff or push for a cleaned verification worktree", async () => {
  const row = { ...task, status: "done", error_message: "verification_accepted: kanıt", worktree_path: "worktree", start_commit_sha: "start", branch_name: "branch", project_id: 1, verification_worktree_cleaned_at: "2026-01-02" };
  mocks.json.mockImplementation((_s, _m, path) => Promise.resolve(path === "/tasks" ? [row] : row));
  await render({ page: "review", taskId: 7 });
  expect(button("Değişiklikleri göster")).toBeUndefined(); expect(button("GitHub'a gönder ve PR aç")).toBeUndefined();
});
it("offers all task statuses alongside the pending review queue", async () => {
  mocks.json.mockResolvedValue([task, { ...task, id: 8, status: "running", error_message: null, prompt: "Sürüyor" }]);
  await render({ page: "review" }); expect(host.textContent).not.toContain("Sürüyor");
  const select = host.querySelector('select[aria-label="Görev filtresi"]') as HTMLSelectElement;
  await act(async () => { select.value = "all"; select.dispatchEvent(new Event("change", { bubbles: true })); });
  expect(host.textContent).toContain("Sürüyor"); expect(host.textContent).toContain("Çalışıyor"); expect(host.textContent).not.toContain("running");
  mocks.json.mockImplementation((_s, _m, path) => Promise.resolve(path === "/tasks" ? [task] : task));
  await render({ page: "review", taskId: 7 });
  expect((host.querySelector('select[aria-label="Görev filtresi"]') as HTMLSelectElement).value).toBe("all");
});
it("discards a diff when an earlier refresh advances the version while the diff is in flight", async () => {
  let refreshResolve!: (value: unknown) => void; let diffResolve!: (value: unknown) => void; let refresh = false;
  const row = { ...task, worktree_path: "worktree", start_commit_sha: "start" };
  mocks.json.mockImplementation((_s, _m, path) => {
    if (path.endsWith("/diff")) return new Promise((resolve) => { diffResolve = resolve; });
    if (refresh) return new Promise((resolve) => { const previous = refreshResolve; refreshResolve = (value) => { previous?.(path === "/tasks" ? [value] : value); resolve(path === "/tasks" ? [value] : value); }; });
    return Promise.resolve(path === "/tasks" ? [row] : row);
  });
  await render({ page: "review", taskId: 7 });
  await act(async () => { refresh = true; button("Yenile").click(); button("Değişiklikleri göster").click(); });
  await act(async () => { refreshResolve({ ...row, updated_at: "2026-01-02" }); });
  await act(async () => { diffResolve({ files: [], files_truncated: false, diff: "bayat diff", diff_truncated: false }); });
  expect(host.textContent).not.toContain("bayat diff");
});
it("tells a silent result only when the backend counts the run as silent", async () => {
  let next = 20;
  const show = async (fields: Record<string, unknown>) => {
    const row = { ...fields, id: next += 1 };
    mocks.json.mockImplementation((_s, _m, path) => Promise.resolve(path === "/tasks" ? [row] : row));
    await render({ page: "review", taskId: row.id });
    return host.textContent ?? "";
  };
  // A user rule's [SILENT] is delivered as it is: no note.
  expect(await show({ ...task, output: "[SILENT]", silent_result: false })).not.toContain("Sonuç yok");
  // The backend's call, even with the runner's no-progress line after it.
  expect(await show({ ...task, output: "[SILENT]\n\n[no-progress] x", silent_result: true })).toContain("Sonuç yok");
  // An older backend with no field says nothing.
  expect(await show({ ...task, output: "[SILENT]" })).not.toContain("Sonuç yok");
});
