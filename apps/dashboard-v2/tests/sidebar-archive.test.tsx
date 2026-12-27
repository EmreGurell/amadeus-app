import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { AppSidebar, sidebarReposForSessions } from "@/components/app/app-sidebar";
import { archiveChatSession, type ChatProject, type ChatSession } from "@/lib/api";
const mocks = vi.hoisted(() => ({ invoke: vi.fn() }));
vi.mock("@tauri-apps/api/core", () => ({ invoke: mocks.invoke, Channel: class {} }));
vi.mock("@/components/app/sidebar-footer/sidebar-footer", () => ({ SidebarFooter: (props: any) => <button aria-label="archive" onClick={props.onToggleArchive}>{props.archivedCount}</button> }));

const session = (id: number, title: string, extra: Partial<ChatSession> = {}): ChatSession => ({
  id, agent_id: null, brand: "claude", model: null, account_id: null, effort: null, fast: null, project_id: null,
  adhoc_workdir: null, cli_session_id: null, title, created_at: "2026-10-25T10:00:00Z", parent_session_id: null, ...extra,
});
const sessions = [session(1, "Açık"), session(2, "Eski", { archived_at: "2026-10-26T10:00:00Z" }),
  session(3, "Projede açık", { chat_project_id: 7 }), session(4, "Projede eski", { chat_project_id: 7, archived_at: "2026-10-26T10:00:00Z" })];
const repos = sidebarReposForSessions([{ key: "r", name: "r", threads: sessions.map((row) => ({ id: row.id, title: row.title, updatedAt: row.created_at, hasBranches: false })) }], sessions);

let root: Root; let container: HTMLDivElement; let onArchive: ReturnType<typeof vi.fn>; let onNavigate: ReturnType<typeof vi.fn>;
beforeEach(async () => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true; localStorage.clear(); mocks.invoke.mockReset();
  onArchive = vi.fn(async () => undefined); onNavigate = vi.fn();
  container = document.createElement("div"); document.body.append(container); root = createRoot(container);
  await act(async () => root.render(<AppSidebar activeThreadId={null} activeGroupId={null} activePage="chat" activeProjectId={null}
    canGoBack={false} canGoForward={false} onBack={() => {}} onForward={() => {}} onArchiveThread={onArchive as any} onDeleteThread={async () => {}}
    onDeleteGroup={async () => {}} onNewGroup={() => {}} onNewProject={() => {}} onNavigate={onNavigate as any} onOpenSearch={() => {}} onOpenSettings={() => {}}
    onToggle={() => {}} reload={async () => {}} repos={repos} sessions={sessions} status="ready"
    chatProjects={[{ id: 7, name: "P", color: "blue", icon: "folder" } as unknown as ChatProject]} streamingSessionIds={new Set()} />));
});
afterEach(async () => { await act(async () => root.unmount()); document.body.innerHTML = ""; });
const row = (title: string) => document.querySelector<HTMLButtonElement>(`button[aria-label="${title}"]`);
const click = (label: string) => act(async () => row(label)!.click());

it("keeps archived chats off the lists and shows them in the archive", async () => {
  expect([row("Açık"), row("Projede açık")].every(Boolean)).toBe(true);
  expect([row("Eski"), row("Projede eski")]).toEqual([null, null]);
  expect(row("archive")!.textContent).toBe("2");
  await click("archive");
  expect([row("Eski"), row("Projede eski")].every(Boolean)).toBe(true); expect(row("Açık")).toBeNull();
  await click("Eski"); expect(onNavigate).toHaveBeenCalledWith({ page: "chat", sessionId: 2 });
  await click("Arşivden çıkar: Eski"); expect(onArchive).toHaveBeenCalledWith(2, false);
  await click("Arşivi kapat"); expect(row("Açık")).not.toBeNull();
});

it("archives from the chat's menu", async () => {
  await act(async () => { row("Açık")!.dispatchEvent(new KeyboardEvent("keydown", { key: "ContextMenu", bubbles: true })); });
  const item = [...document.querySelectorAll<HTMLElement>('[role="menuitem"]')].find((element) => element.textContent === "Arşivle")!;
  await act(async () => item.click());
  expect(onArchive).toHaveBeenCalledWith(1, true);
});

it("refuses to pretend when the backend has no archive", async () => {
  mocks.invoke.mockResolvedValue({ status: 200, body: JSON.stringify({ id: 1 }) });
  await expect(archiveChatSession(1, true)).rejects.toMatchObject({ status: 501 });
  mocks.invoke.mockResolvedValue({ status: 200, body: JSON.stringify({ id: 1, archived_at: null }) });
  await expect(archiveChatSession(1, false)).resolves.toBeUndefined();
});
