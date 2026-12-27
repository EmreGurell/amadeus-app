import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { AppSidebar } from "@/components/app/app-sidebar";
import { INITIAL_SIDEBAR_DATA_STATE, sidebarDataReducer } from "@/hooks/sidebar-data-state";
import { useSidebarData } from "@/hooks/use-sidebar-data";
import type { ChatSession } from "@/lib/api";
import { connectionClient, resetServersForTests, type ServerList } from "@/lib/connection-client";
import { encodeSessionId, resetSessionSlotsForTests } from "@/lib/session-ref";

const mocks = vi.hoisted(() => ({ json: vi.fn(), invoke: vi.fn() }));
vi.mock("@/lib/api", async () => ({
  ...await vi.importActual<typeof import("@/lib/api")>("@/lib/api"),
  apiJson: mocks.json,
  onBackendReady: vi.fn(async () => () => undefined), onGatewayReady: vi.fn(async () => () => undefined),
}));
vi.mock("@tauri-apps/api/core", () => ({ invoke: mocks.invoke, Channel: class {} }));
vi.mock("@/lib/chat-turn-recovery", () => ({ recoverChatTurns: vi.fn(async () => undefined) }));

const session = (id: number, title: string, created = "2026-10-25T10:00:00Z"): ChatSession => ({
  id, agent_id: null, brand: "claude", model: null, account_id: null, effort: null, fast: null, project_id: null,
  adhoc_workdir: null, cli_session_id: `cli-${id}`, title, created_at: created, parent_session_id: null,
});
const servers: ServerList = {
  servers: [
    { id: "a1", name: "Atölye", url: "https://amadeus.example.test", signed_in: true },
    { id: "b2", name: "Ev", url: "https://home.example.test", signed_in: true },
    { id: "c3", name: "Eski", url: "https://old.example.test", signed_in: false },
  ],
  default_env: "local",
};

let root: Root | undefined;
let data: ReturnType<typeof useSidebarData>;
let element: HTMLDivElement;
let failing: Set<string>;
function Sidebar() {
  data = useSidebarData();
  return <AppSidebar activeThreadId={null} activeGroupId={null} activePage="chat" activeProjectId={null}
    canGoBack={false} canGoForward={false} onBack={() => {}} onForward={() => {}} onDeleteThread={async () => {}}
    onDeleteGroup={async () => {}} onNewGroup={() => {}} onNewProject={() => {}} onNavigate={() => {}}
    onOpenSearch={() => {}} onOpenSettings={() => {}} onToggle={() => {}} reload={data.reload}
    repos={data.repos} sessions={data.sessions} serverNames={data.serverNames} unreachable={data.unreachable}
    status={data.status} chatProjects={[]} userName="Test" streamingSessionIds={new Set()} />;
}
beforeEach(() => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  localStorage.clear(); resetSessionSlotsForTests(); resetServersForTests();
  failing = new Set();
  mocks.json.mockReset(); mocks.invoke.mockReset().mockResolvedValue("");
  vi.spyOn(connectionClient, "list").mockResolvedValue(servers);
  mocks.json.mockImplementation(async (_service: string, _method: string, path: string, _body?: unknown, _timeout?: unknown, _key?: unknown, target?: string) => {
    if (path === "/projects") return [];
    if (path === "/v1/rooms") return [];
    if (path === "/chat/sessions") {
      if (target && failing.has(target)) throw new Error("down");
      if (target === "a1") return [session(3, "Atölye sohbeti", "2026-10-25T11:00:00Z")];
      if (target === "b2") return [session(3, "Ev sohbeti", "2026-10-25T12:00:00Z")];
      return [session(3, "Yerel sohbet", "2026-10-25T09:00:00Z")];
    }
    throw new Error(`Unexpected ${path}`);
  });
  element = document.createElement("div"); document.body.append(element); root = createRoot(element);
});
afterEach(async () => { if (root) await act(async () => root!.unmount()); root = undefined; element.remove(); vi.restoreAllMocks(); });

const tag = (title: string) => document.querySelector(`button[aria-label="${title}"] [data-thread-server]`)?.textContent ?? null;

it("lists this Mac's chats and every signed-in server's in one list, same numbers on different servers apart", async () => {
  await act(async () => { root!.render(<Sidebar />); });
  await vi.waitFor(() => expect(data.sessions).toHaveLength(3));
  const ids = data.sessions.map((row) => row.id);
  expect(new Set(ids).size).toBe(3);
  expect(ids).toContain(3);
  expect(ids).toContain(encodeSessionId("a1", 3));
  expect(ids).toContain(encodeSessionId("b2", 3));
  // A lapsed server (c3) is not read at all.
  expect(mocks.json.mock.calls.filter((call) => call[2] === "/chat/sessions").map((call) => call[6])).toEqual(expect.arrayContaining([undefined, "a1", "b2"]));
  expect(mocks.json.mock.calls.some((call) => call[6] === "c3")).toBe(false);
  expect(tag("Atölye sohbeti")).toBe("Atölye");
  expect(tag("Ev sohbeti")).toBe("Ev");
  expect(tag("Yerel sohbet")).toBeNull();
  expect(document.querySelector("[data-server-unreachable]")).toBeNull();
});

it("shows an unreachable server as one line and lists nothing of its chats, without touching the others", async () => {
  failing.add("b2");
  await act(async () => { root!.render(<Sidebar />); });
  await vi.waitFor(() => expect(data.status).toBe("ready"));
  expect(document.querySelector('button[aria-label="Ev sohbeti"]')).toBeNull();
  expect(document.querySelector('button[aria-label="Yerel sohbet"]')).not.toBeNull();
  expect(document.querySelector('button[aria-label="Atölye sohbeti"]')).not.toBeNull();
  const lines = document.querySelectorAll("[data-server-unreachable]");
  expect(lines).toHaveLength(1);
  expect(lines[0].textContent).toBe("Ev: erişilemiyor");
  expect(data.unreachable).toEqual([{ id: "b2", name: "Ev" }]);
});

it("keeps the last-known chats of a server that stops answering, so a route to one is not a deleted chat", async () => {
  await act(async () => { root!.render(<Sidebar />); });
  await vi.waitFor(() => expect(data.sessions).toHaveLength(3));
  failing.add("b2");
  await act(async () => { await data.reload(); });
  await vi.waitFor(() => expect(data.unreachable).toHaveLength(1));
  expect(data.sessions.map((row) => row.id)).toContain(encodeSessionId("b2", 3));
  expect(document.querySelector('button[aria-label="Ev sohbeti"]')).toBeNull();
  failing.delete("b2");
  await act(async () => { await data.reload(); });
  await vi.waitFor(() => expect(data.unreachable).toHaveLength(0));
  expect(document.querySelector('button[aria-label="Ev sohbeti"]')).not.toBeNull();
});

it("a server that is down does not fail the load of this Mac's chats", async () => {
  failing.add("a1"); failing.add("b2");
  await act(async () => { root!.render(<Sidebar />); });
  await vi.waitFor(() => expect(data.status).toBe("ready"));
  expect(document.querySelectorAll("[data-server-unreachable]")).toHaveLength(2);
  expect(document.querySelector('button[aria-label="Yerel sohbet"]')).not.toBeNull();
});

it("the reducer keeps unlisted chats known but off the list", () => {
  const listed = [session(1, "a")];
  const all = [...listed, session(encodeSessionId("b2", 3), "b")];
  const state = sidebarDataReducer(INITIAL_SIDEBAR_DATA_STATE, { type: "loadSucceeded", projects: [], sessions: all, listed,
    serverNames: { b2: "Ev" }, unreachable: [{ id: "b2", name: "Ev" }] });
  expect(state.sessions).toHaveLength(2);
  expect(state.repos.flatMap((repo) => repo.threads)).toHaveLength(1);
  expect(state.unreachable).toEqual([{ id: "b2", name: "Ev" }]);
  expect(sidebarDataReducer(state, { type: "homeDirLoaded", homeDir: "/h" }).repos.flatMap((repo) => repo.threads)).toHaveLength(1);
  const plain = sidebarDataReducer(INITIAL_SIDEBAR_DATA_STATE, { type: "loadSucceeded", projects: [], sessions: all });
  expect(plain.repos.flatMap((repo) => repo.threads)).toHaveLength(2);
  expect(plain.unreachable).toEqual([]);
});

it("an unreadable server list keeps the last known servers in charge instead of emptying them", async () => {
  await act(async () => { root!.render(<Sidebar />); });
  await vi.waitFor(() => expect(data.sessions).toHaveLength(3));
  failing.add("b2");
  vi.mocked(connectionClient.list).mockRejectedValue(new Error("keychain"));
  await act(async () => { await data.reload(); });
  // Both servers are still asked; the one that is down keeps its last-known chats and is named.
  expect(data.sessions.map((row) => row.id)).toEqual(expect.arrayContaining([encodeSessionId("a1", 3), encodeSessionId("b2", 3)]));
  expect(data.unreachableTargets().has("b2")).toBe(true);
  expect(data.unreachable).toEqual([{ id: "b2", name: "Ev" }]);
});

it("carries a server project's folder on its chats, so later turns and forks keep the working folder", async () => {
  const { listChatSessions } = await import("@/lib/chat-session-list");
  mocks.json.mockImplementation(async (_service: string, _method: string, path: string, ...rest: unknown[]) => {
    expect(rest[3]).toBe("a1");
    if (path === "/projects") return [{ id: 7, repo_path: "/srv/work/app" }, { id: 8, repo_path: null }];
    if (path === "/chat/sessions") return [
      { ...session(1, "in project"), project_id: 7 }, { ...session(2, "own folder"), project_id: 7, adhoc_workdir: "/tmp/x" },
      { ...session(3, "no folder"), project_id: 8 }, session(4, "plain"),
    ];
    throw new Error(`Unexpected ${path}`);
  });
  const rows = await listChatSessions("a1");
  expect(rows.map((row) => row.adhoc_workdir)).toEqual(["/srv/work/app", "/tmp/x", null, null]);
  // Project 8 exists without a folder; a project the server no longer lists is marked gone.
  expect(rows.map((row) => row.project_missing)).toEqual([undefined, undefined, undefined, undefined]);
  mocks.json.mockImplementation(async (_service: string, _method: string, path: string) =>
    path === "/projects" ? [{ id: 7, repo_path: "/srv/work/app" }] : [{ ...session(9, "deleted project"), project_id: 99 }, { ...session(10, "no project"), project_id: null }]);
  const gone = await listChatSessions("a1");
  expect(gone.map((row) => row.project_missing)).toEqual([true, undefined]);
  expect(rows.every((row) => row.project_id === null)).toBe(true);
  // Nothing is asked about projects when no chat needs a folder.
  mocks.json.mockClear();
  mocks.json.mockImplementation(async () => [session(5, "plain")]);
  await listChatSessions("a1");
  expect(mocks.json).toHaveBeenCalledTimes(1);
  // Its projects cannot be read this time: the folders last read stand in for them.
  mocks.json.mockImplementation(async (_service: string, _method: string, path: string) => {
    if (path === "/projects") throw new Error("down");
    return [{ ...session(6, "in project"), project_id: 7 }];
  });
  expect((await listChatSessions("a1")).map((row) => row.adhoc_workdir)).toEqual(["/srv/work/app"]);
  // A server never read before has no folders to stand in: it counts as not answering,
  // rather than listing a project chat that would run in the wrong folder.
  await expect(listChatSessions("z9")).rejects.toThrow("down");
});

it("a renamed server shows its new name on its chats and in its unreachable line at once", async () => {
  failing.add("b2");
  await act(async () => { root!.render(<Sidebar />); });
  await vi.waitFor(() => expect(data.unreachable).toHaveLength(1));
  expect(tag("Atölye sohbeti")).toBe("Atölye");
  const { refreshServers } = await import("@/lib/connection-client");
  vi.mocked(connectionClient.list).mockResolvedValue({
    ...servers, servers: servers.servers.map((server) => server.id === "a1" || server.id === "b2" ? { ...server, name: `${server.name} 2` } : server),
  });
  await act(async () => { await refreshServers(); });
  expect(tag("Atölye sohbeti")).toBe("Atölye 2");
  expect(document.querySelector("[data-server-unreachable]")?.textContent).toBe("Ev 2: erişilemiyor");
});
