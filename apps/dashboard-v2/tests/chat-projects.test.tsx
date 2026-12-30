import { act, type ReactNode } from "react";
import { readFileSync } from "node:fs";
import { createRoot, type Root } from "react-dom/client";
import { AppSidebar, sidebarReposForSessions, type RepoGroup } from "@/components/app/app-sidebar";
import {
  AddRepoPage, ChatProjectPage, ChatProjectSessionLink, ChatProjectSettingsDialog, CreateChatProjectDialog,
  formatRepoPath, useChatProjects,
} from "@/components/app/chat-projects";
import { ApiError, type ChatProject, type ChatProjectSession, type ChatSession, type GroupRoom, type Project, withLinkedFolder } from "@/lib/api";
import { markChatTurnFinished, markChatTurnRead } from "@/lib/chat-session-runtime";
import { createManagedChatTurn, dispatchChatTurn, finishChatTurn, getChatTurnSidebarStatuses,
  moveChatTurn, subscribeToChatTurnSidebar } from "@/lib/chat-turn-manager";
import { emptyTranscript } from "@/lib/transcript";
import type { Route } from "@/app-route-history";

const mocks = vi.hoisted(() => ({ apiJson: vi.fn(), pickFolder: vi.fn(), streamOptions: [] as unknown[] }));
vi.mock("@/lib/api", async () => {
  const actual = await vi.importActual<typeof import("@/lib/api")>("@/lib/api");
  return {
    ...actual,
    apiJson: mocks.apiJson,
    apiStream: vi.fn(),
    listChatProjects: () => mocks.apiJson("backend", "GET", "/chat-projects"),
    getChatProject: (id: number) => mocks.apiJson("backend", "GET", `/chat-projects/${id}`),
    createChatProject: (input: unknown) => mocks.apiJson("backend", "POST", "/chat-projects", input),
    updateChatProject: (id: number, patch: unknown) => mocks.apiJson("backend", "PATCH", `/chat-projects/${id}`, patch),
    deleteChatProject: (id: number) => mocks.apiJson("backend", "DELETE", `/chat-projects/${id}`),
    listChatProjectSessions: (id: number) => mocks.apiJson("backend", "GET", `/chat-projects/${id}/sessions`),
  };
});
vi.mock("@/components/app/sidebar-footer/sidebar-footer", () => ({ SidebarFooter: () => null }));
vi.mock("@/components/app/change-stream", () => ({
  subscribeToChangeStream: (_api: unknown, options: unknown) => { mocks.streamOptions.push(options); return vi.fn(); },
}));
vi.mock("@/lib/folder-picker", () => ({ pickFolder: mocks.pickFolder }));

const createdAt = "2026-10-07T10:00:00.000Z";
const project = (overrides: Partial<ChatProject> = {}): ChatProject => ({
  id: 7, name: "Research", icon: "folder", color: "blue", instructions: "",
  created_at: createdAt, updated_at: createdAt, ...overrides,
});
const session: ChatProjectSession = {
  id: 12, agent_id: null, brand: "claude", model: null, account_id: null, effort: null,
  fast: null, project_id: null, adhoc_workdir: null, cli_session_id: "chat-12", title: "Research notes",
  created_at: createdAt, parent_session_id: null, chat_project_id: 7,
  last_message_preview: "Latest message preview",
};
const repository = (id = 51, name = "Source"): Project => ({
  id, name, repo_path: `/home/test/${name.toLowerCase()}`, vault_note: "",
  github_url: `https://github.com/example/${name.toLowerCase()}`, default_branch: "main",
});

let root: Root | undefined;
let container: HTMLDivElement;

function mount(element: ReactNode) {
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  act(() => root?.render(element));
}

async function settle() {
  await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });
}

function click(element: Element | null) {
  if (!element) throw new Error("Expected button was not rendered");
  act(() => {
    element.dispatchEvent(new MouseEvent("pointerdown", { bubbles: true, button: 0 }));
    element.dispatchEvent(new MouseEvent("pointerup", { bubbles: true, button: 0 }));
    element.dispatchEvent(new MouseEvent("click", { bubbles: true, button: 0 }));
  });
}

function setValue(element: HTMLInputElement | HTMLTextAreaElement, value: string) {
  const prototype = element instanceof HTMLInputElement ? HTMLInputElement.prototype : HTMLTextAreaElement.prototype;
  Object.getOwnPropertyDescriptor(prototype, "value")?.set?.call(element, value);
  element.dispatchEvent(new Event("input", { bubbles: true }));
}

function setSelectValue(element: HTMLSelectElement, value: string) {
  element.value = value;
  element.dispatchEvent(new Event("change", { bubbles: true }));
}

function getStreamOptions<T extends { collections: readonly string[] }>(collection: string): T {
  const options = mocks.streamOptions.find((value) =>
    (value as { collections?: readonly string[] }).collections?.includes(collection));
  if (!options) throw new Error(`Expected a ${collection} change stream`);
  return options as T;
}

function SidebarProjects({ projects, repos, sessions = [], activeProjectId, activeThreadId = null, streamingSessionIds = new Set<number>(), onNavigate, onNewProject, onChatProjectChange, activePage = "project" }: {
  projects: ChatProject[]; repos?: RepoGroup[]; activeProjectId: number | null; onNavigate: (route: Route) => void;
  sessions?: ChatSession[]; activeThreadId?: number | null; streamingSessionIds?: ReadonlySet<number>;
  onNewProject: () => void; onChatProjectChange?: (sessionId: number, projectId: number | null) => Promise<void>;
  activePage?: "project" | "project-chats";
}) {
  return <AppSidebar activeGroupId={null} activePage={activePage} activeProjectId={activeProjectId} activeThreadId={activeThreadId}
    canGoBack={false} canGoForward={false} chatProjects={projects} onBack={() => undefined} onDeleteThread={async () => undefined}
    onDeleteGroup={async () => undefined} onChatProjectChange={onChatProjectChange} onForward={() => undefined} onNewGroup={() => undefined} onNewProject={onNewProject}
    onNavigate={onNavigate} onOpenSearch={() => undefined} onOpenSettings={() => undefined} onToggle={() => undefined}
    reload={async () => undefined} repos={repos ?? []} sessions={sessions} status="ready" streamingSessionIds={streamingSessionIds} userName="Tester" />;
}

beforeEach(() => {
  mocks.apiJson.mockReset();
  mocks.pickFolder.mockReset();
  mocks.streamOptions = [];
  localStorage.removeItem("amadeus.v2.sidebar.collapsedProjects");
  vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
  Object.defineProperty(Element.prototype, "scrollIntoView", { configurable: true, value: vi.fn() });
  document.body.innerHTML = "";
});

afterEach(async () => {
  if (root) await act(async () => root?.unmount());
  root = undefined;
  document.body.innerHTML = "";
  vi.unstubAllGlobals();
  Reflect.deleteProperty(Element.prototype, "scrollIntoView");
});

describe("chat projects", () => {
  it("loads projects in the sidebar and refreshes them on chat_projects events", async () => {
    mocks.apiJson.mockResolvedValueOnce([project()]).mockResolvedValueOnce([project({ name: "Updated" })]);
    function Harness() {
      const { chatProjects } = useChatProjects();
      return <div>{chatProjects.map((row) => <span key={row.id}>{row.name}</span>)}</div>;
    }
    mount(<Harness />);
    await settle();
    expect(document.body.textContent).toContain("Research");
    const options = getStreamOptions<{ onRefresh: () => void }>("chat_projects");
    await act(async () => { options.onRefresh(); await Promise.resolve(); });
    await settle();
    expect(document.body.textContent).toContain("Updated");
    expect(mocks.apiJson).toHaveBeenCalledTimes(2);
    expect(mocks.apiJson).toHaveBeenNthCalledWith(1, "backend", "GET", "/chat-projects");
  });

  it("does not let an older project list response replace a newer one", async () => {
    let resolveOlder!: (projects: ChatProject[]) => void;
    let resolveNewer!: (projects: ChatProject[]) => void;
    const olderResponse = new Promise<ChatProject[]>((resolve) => { resolveOlder = resolve; });
    const newerResponse = new Promise<ChatProject[]>((resolve) => { resolveNewer = resolve; });
    mocks.apiJson.mockReturnValueOnce(olderResponse).mockReturnValueOnce(newerResponse);

    function Harness() {
      const { chatProjects, reloadChatProjects } = useChatProjects();
      return <><button onClick={() => void reloadChatProjects()}>Reload</button>
        <div>{chatProjects.map((row) => <span key={row.id}>{row.name}</span>)}</div></>;
    }

    mount(<Harness />);
    click(document.querySelector("button"));
    await act(async () => {
      resolveNewer([project({ name: "New list" })]);
      await newerResponse;
    });
    expect(document.body.textContent).toContain("New list");

    await act(async () => {
      resolveOlder([project({ name: "Old list" })]);
      await olderResponse;
    });
    expect(document.body.textContent).toContain("New list");
    expect(document.body.textContent).not.toContain("Old list");
  });

  it("shows project rows, highlights the current project, and navigates when selected", () => {
    const onNavigate = vi.fn();
    const onNewProject = vi.fn();
    mount(<SidebarProjects activeProjectId={7} onNavigate={onNavigate} onNewProject={onNewProject} projects={[project()]} />);
    const row = document.querySelector<HTMLButtonElement>('button[aria-current="page"]');
    expect(row?.textContent).toContain("Research");
    const rowContainer = row?.parentElement;
    expect(rowContainer?.tagName).toBe("DIV");
    expect(rowContainer?.className).not.toContain("hover:bg-surface");
    expect(rowContainer?.className).not.toMatch(/(?:hover|focus-visible):bg-/);
    expect(rowContainer?.classList.contains("sidebar-row-glow")).toBe(true);
    expect(rowContainer?.classList.contains("sidebar-project-row")).toBe(true);
    expect(row?.querySelector(".truncate")?.classList.contains("sidebar-row-title")).toBe(true);
    expect(rowContainer?.className).not.toMatch(/bg-/);
    expect(rowContainer?.getAttribute("data-active")).toBe("true");
    const disclosure = document.querySelector<HTMLButtonElement>('button[aria-label="Sohbetleri gizle: Research"]');
    expect(rowContainer?.contains(disclosure ?? null)).toBe(true);
    expect(disclosure?.className).not.toContain("hover:bg-surface");
    click(disclosure ?? null);
    expect(onNavigate).not.toHaveBeenCalled();
    expect(disclosure?.getAttribute("aria-expanded")).toBe("false");
    click(row);
    expect(onNavigate).toHaveBeenCalledWith({ page: "project", projectId: 7 });
    click(document.querySelector('button[aria-label="Proje ekle"]'));
    click(Array.from(document.querySelectorAll('[role="menuitem"]')).find((item) => item.textContent?.trim() === "Yeni proje") ?? null);
    expect(onNewProject).toHaveBeenCalledTimes(1);
  });

  it("opens repo addition from the project heading menu", () => {
    const onNavigate = vi.fn();
    mount(<SidebarProjects activeProjectId={null} onNavigate={onNavigate} onNewProject={() => undefined} projects={[]} />);
    click(document.querySelector('button[aria-label="Proje ekle"]'));
    click(Array.from(document.querySelectorAll('[role="menuitem"]')).find((item) => item.textContent?.trim() === "Klasör ekle") ?? null);
    expect(onNavigate).toHaveBeenCalledWith({ page: "add-repo" });
  });

  it("shows a running ring instead of a dot for streaming project and repository chats, then restores the time", () => {
    const repositorySession = { ...session, id: 13, title: "General chat", chat_project_id: null };
    const repos: RepoGroup[] = [{ key: "no-project", name: "Proje dışı", threads: [{
      id: 13, title: "General chat", updatedAt: createdAt, hasBranches: false, chat_project_id: null,
    }] }];
    const sidebar = (streamingSessionIds: ReadonlySet<number>) => <SidebarProjects activeProjectId={7}
      activeThreadId={null} onNavigate={() => undefined} onNewProject={() => undefined} projects={[project()]}
      repos={repos} sessions={[session, repositorySession]} streamingSessionIds={streamingSessionIds} />;
    mount(sidebar(new Set()));

    const projectRow = () => container.querySelector<HTMLButtonElement>('button[aria-label="Research notes"]');
    const repositoryRow = () => container.querySelector<HTMLButtonElement>('button[aria-label="General chat"]');
    const statusDot = (row: HTMLButtonElement | null) => row?.querySelector('svg[viewBox="0 0 6 6"]') ?? null;
    expect(statusDot(projectRow())).toBeNull();
    expect(statusDot(repositoryRow())).toBeNull();

    act(() => root?.render(sidebar(new Set([12, 13]))));
    for (const row of [projectRow(), repositoryRow()]) {
      expect(statusDot(row)).toBeNull();
      const ring = row?.querySelector('[data-chat-status-slot] svg[aria-label="Çalışıyor"]');
      expect(ring?.getAttribute("width")).toBe("12");
      expect(ring?.getAttribute("stroke-width")).toBe("1.5");
      expect(ring?.getAttribute("class")).toContain("motion-reduce:animate-none");
      expect(row?.querySelector("[data-thread-trailing] [aria-label=\"Çalışıyor\"]")).toBeNull();
      expect(row?.querySelector(".sidebar-row-title")?.textContent).toBe(row?.getAttribute("aria-label"));
      expect(row?.classList.contains("h-[30px]")).toBe(true);
      expect(row?.parentElement?.classList.contains("h-[30px]")).toBe(true);
      expect(row?.querySelector(".sidebar-row-title")?.classList.contains("text-foreground/90")).toBe(true);
    }
    act(() => root?.render(sidebar(new Set())));
    for (const row of [projectRow(), repositoryRow()]) {
      expect(row?.querySelector('[aria-label="Çalışıyor"]')).toBeNull();
      expect(row?.querySelector("[data-thread-time]")).not.toBeNull();
      expect(row?.textContent).not.toContain("Çalışıyor");
    }
  });

  it("shows standalone, folder-based, and group chats in one Sohbetler section", () => {
    const group: GroupRoom = {
      id: "group-1", kind: "group", title: "Planning room", status: "open", work_dir: "/workspace", max_turns: 0,
      max_cost_usd: 0, total_turns: 0, total_cost_usd: 0, created_at: createdAt, participants: [],
    };
    const repos: RepoGroup[] = [{ key: "repo-1", name: "workspace", threads: [{
      id: 13, title: "General chat", updatedAt: createdAt, hasBranches: false,
    }], groupChats: [group] }];
    mount(<SidebarProjects activeProjectId={null} activeThreadId={13} onNavigate={() => undefined}
      onNewProject={() => undefined} projects={[project()]} repos={repos} />);

    const headings = Array.from(container.querySelectorAll<HTMLElement>("section > div.h-5"));
    const projectsHeading = headings.find((heading) => heading.textContent?.includes("Projeler"));
    const chatsHeading = headings.find((heading) => heading.textContent?.includes("Sohbetler"));
    expect(projectsHeading?.className).toBe(chatsHeading?.className);
    for (const heading of [projectsHeading!, chatsHeading!]) {
      for (const token of ["h-5", "text-[12px]", "leading-[16px]", "font-medium", "text-muted-foreground", "pl-5", "pr-[19px]"]) {
        expect(heading.classList.contains(token)).toBe(true);
      }
      expect(heading.classList.contains("uppercase")).toBe(false);
      expect(heading.nextElementSibling?.classList.contains("mt-2")).toBe(true);
    }
    expect(container.querySelector('button[aria-label="Proje ekle"]')?.classList.contains("justify-end")).toBe(true);
    expect(projectsHeading?.parentElement?.className).toContain("mt-6");
    expect(chatsHeading?.parentElement?.className).toContain("mt-6");
    expect(document.body.textContent).toContain("General chat");
    expect(document.body.textContent).toContain("Planning room");
    expect(document.body.textContent).not.toContain("workspace");
    expect(document.body.textContent).not.toContain("Repositories");
    expect(document.body.textContent).not.toContain("Proje dışı");
  });

  it("preserves flat/project row insets and a shared right edge with leading brand marks", () => {
    const group: GroupRoom = {
      id: "alignment-group", kind: "group", title: "Planning room", status: "open", work_dir: "/workspace", max_turns: 0,
      max_cost_usd: 0, total_turns: 0, total_cost_usd: 0, created_at: createdAt, participants: [],
    };
    const repos: RepoGroup[] = [
      { key: "no-project", name: "Proje dışı", threads: [{ id: 13, title: "Flat chat", updatedAt: createdAt, hasBranches: false }] },
      { key: "repo-1", name: "workspace", threads: [{ id: 14, title: "Repository chat", updatedAt: createdAt, hasBranches: false }], groupChats: [group] },
    ];
    mount(<SidebarProjects activeProjectId={7} onNavigate={() => {}} onNewProject={() => {}}
      projects={[project()]} sessions={[session]} repos={repos} />);
    const row = (title: string) => container.querySelector<HTMLButtonElement>(`button[aria-label="${title}"]`)!;
    const flat = row("Flat chat");
    expect(flat.closest(".px-3")).not.toBeNull(); // 12px container + 8px row = 20px.
    for (const title of ["Flat chat", "Repository chat", "Planning room"]) {
      expect(row(title).classList.contains("pl-2")).toBe(true);
      expect(row(title).querySelector(".sidebar-row-title")?.textContent).toBe(title);
      expect(row(title).parentElement?.parentElement).toBe(flat.parentElement?.parentElement);
    }
    const projectRow = row(session.title);
    const chevron = container.querySelector('button[aria-controls="project-sessions-7"]')!;
    expect(chevron.classList.contains("size-7")).toBe(true);
    expect(chevron.querySelector("svg")?.getAttribute("width")).toBe("14"); // (28 - 14) / 2 = 7px inset.
    const projectName = container.querySelector('button[aria-current="page"]')!;
    for (const token of ["text-[14px]", "font-normal"]) expect(projectName.classList.contains(token)).toBe(true);
    const projectList = container.querySelector("#project-sessions-7")!;
    expect(projectRow.classList.contains("pl-[18px]")).toBe(true); // 12 + 18 + 12 slot + 4 gap = 46px avatar edge.
    expect(projectList.parentElement?.parentElement?.classList.contains("px-3")).toBe(true);
    expect(projectList.className).toBe("mt-0.5"); // No extra indentation that would also move the right edge.
    for (const chatRow of [flat, row("Repository chat"), row("Planning room"), projectRow]) {
      expect(chatRow.classList.contains("pr-[7px]")).toBe(true);
      expect(chatRow.classList.contains("pr-8")).toBe(false);
      const trailing = chatRow.querySelector<HTMLElement>("[data-thread-trailing]")!;
      for (const token of ["min-w-[22px]", "shrink-0", "justify-end", "group-hover:invisible", "group-focus-within:invisible", "group-data-[menu-open=true]:invisible"]) {
        expect(trailing.classList.contains(token)).toBe(true);
      }
      const options = chatRow.parentElement?.querySelector<HTMLButtonElement>('button[aria-label$="seçenekleri"]')!;
      expect(options.classList.contains("right-[7px]")).toBe(true);
      expect(options.classList.contains("size-[22px]")).toBe(true);
      expect(options.classList.contains("right-1")).toBe(false);
      expect(options.tabIndex).toBe(0);
      expect(options.className).toContain("data-[state=open]:opacity-100");
      const title = chatRow.querySelector<HTMLElement>(".truncate")!;
      for (const token of ["text-[14px]", "leading-[18px]", "font-normal"]) expect(title.classList.contains(token)).toBe(true);
      expect(chatRow.classList.contains("text-[var(--sidebar-thread-rest)]")).toBe(true);
      expect(chatRow.classList.contains("sidebar-row-glow")).toBe(true);
      expect(title.classList.contains("sidebar-row-title")).toBe(true);
      expect(chatRow.className).not.toMatch(/(?:hover|focus-visible):bg-/);
      expect(chatRow.classList.contains("w-full")).toBe(true);
      expect(chatRow.classList.contains("rounded-sm")).toBe(true);
      expect(chatRow.className).not.toMatch(/bg-/);
      expect(chatRow.className).toContain("data-[active=true]:text-foreground");
      expect(chatRow.className).toContain("data-[active=true]:text-foreground");
    }
  });

  it("keeps dimmer thread titles and timestamps readable on dark sidebar references, with informational white-backdrop contrast for headings", () => {
    const css = readFileSync("src/index.css", "utf8");
    const rootTokens = css.match(/:root\s*\{([^}]+)\}/)![1];
    const sidebarTokens = css.match(/\.sidebar-scroll-content\s*\{([^}]+)\}/)![1];
    const rgb = (hex: string) => hex.match(/\w{2}/g)!.map((channel) => parseInt(channel, 16));
    const luminance = (color: number[]) => color.map((channel) => {
      const value = channel / 255;
      return value <= 0.04045 ? value / 12.92 : ((value + 0.055) / 1.055) ** 2.4;
    }).reduce((sum, value, index) => sum + value * [0.2126, 0.7152, 0.0722][index], 0);
    const contrast = (foreground: number[], background: number[]) => {
      const [dark, light] = [luminance(foreground), luminance(background)].sort((a, b) => a - b);
      return (light + 0.05) / (dark + 0.05);
    };
    const alpha = Number(rootTokens.match(/--sidebar-alpha:\s*([\d.]+)/)![1]);
    const background = rootTokens.match(/--sidebar:\s*rgb\((\d+) (\d+) (\d+)/)!.slice(1).map(Number);
    const brightestBackdrop = background.map((channel) => channel * alpha + 255 * (1 - alpha));
    expect(sidebarTokens).toContain("--muted-foreground: #d6d6da;"); // Project names and headings stay unchanged.
    expect(sidebarTokens).toContain("--text-dim: #b6b7bd;"); // Times stay unchanged.
    expect(sidebarTokens).toContain("--sidebar-thread-rest: #a9aab1;");
    // Informational worst-case white native backdrop: project names/headings retain >= 4.5:1.
    expect(contrast(rgb("#d6d6da"), brightestBackdrop)).toBeGreaterThanOrEqual(4.5);
    for (const [token, minimum] of [["muted-foreground", 4.5], ["sidebar-thread-rest", 4.5], ["text-dim", 3]] as const) {
      const color = rgb(sidebarTokens.match(new RegExp(`--${token}:\\s*(#[a-f0-9]+)`))![1]);
      for (const background of ["#16171a", "#1d1e20"]) {
        expect(contrast(color, rgb(background))).toBeGreaterThanOrEqual(minimum);
      }
    }
    // Lightest realistic vibrancy rgb(60 61 66): thread 4.6803:1, times 5.4157:1.
    for (const token of ["sidebar-thread-rest", "text-dim"]) {
      const color = rgb(sidebarTokens.match(new RegExp(`--${token}:\\s*(#[a-f0-9]+)`))![1]);
      expect(contrast(color, [60, 61, 66])).toBeGreaterThanOrEqual(3);
    }
  });

  it("brightens only row titles on hover and keyboard focus, with no transition under reduced motion", () => {
    const css = readFileSync("src/index.css", "utf8");
    const titleRule = css.match(/\.sidebar-scroll-content \.sidebar-row-glow \.sidebar-row-title\s*\{([^}]+)\}/)![1];
    expect(titleRule).toMatch(/transition:\s*color 120ms ease;/);
    const glowRule = css.match(/\.sidebar-scroll-content \.sidebar-row-glow:is\(:hover, :focus-visible\) \.sidebar-row-title,\s*\.sidebar-scroll-content \.sidebar-project-row:has\(:focus-visible\) \.sidebar-row-title\s*\{([^}]+)\}/)![1];
    expect(glowRule).toContain("color: var(--foreground);");
    expect(glowRule).not.toMatch(/background|filter:|text-shadow/);
    expect(css).not.toMatch(/sidebar-row-glow:not\(\[data-active="true"\]\):hover/);
    expect(css).toMatch(/@media \(prefers-reduced-motion: reduce\)\s*\{\s*\.sidebar-scroll-content \.sidebar-row-glow \.sidebar-row-title\s*\{\s*transition: none;/);
    expect(css).toMatch(/html\[data-reduced-motion="true"\] \.sidebar-scroll-content \.sidebar-row-glow \.sidebar-row-title\s*\{\s*transition: none !important;/);
  });

  it("replaces trailing markers with keyboard and context menus, then restores them", () => {
    const repos: RepoGroup[] = [{ key: "chats", name: "Chats", threads: [
      { id: 913, title: "Idle chat", updatedAt: createdAt, hasBranches: false },
      { id: 914, title: "Unread chat", updatedAt: createdAt, hasBranches: false },
    ], groupChats: [{ id: "menu-group", kind: "group", title: "Group chat", status: "open", work_dir: "/workspace",
      max_turns: 0, max_cost_usd: 0, total_turns: 0, total_cost_usd: 0, created_at: createdAt, participants: [] }] }];
    markChatTurnFinished(914, false);
    const turn = createManagedChatTurn(`session:${session.id}`, emptyTranscript, session, null, null);
    try {
      mount(<SidebarProjects projects={[project()]} sessions={[session]} repos={repos} activeProjectId={7}
        activeThreadId={913} onNavigate={() => {}} onNewProject={() => {}} />);
      expect(container.querySelector('button[aria-label="Idle chat"] .truncate')?.classList.contains("text-foreground")).toBe(true);
      for (const [title, selector] of [
        [session.title, "[data-thread-time]"], ["Unread chat", '[aria-label="Okunmamış yanıt"]'],
        ["Idle chat", "[data-thread-time]"], ["Group chat", "[data-thread-time]"],
      ]) {
        const row = container.querySelector<HTMLButtonElement>(`button[aria-label="${title}"]`)!;
        const wrapper = row.parentElement!;
        const trailing = row.querySelector("[data-thread-trailing]")!;
        expect(trailing.querySelector(selector)).not.toBeNull();
        for (const token of ["group-hover:invisible", "group-focus-within:invisible", "group-data-[menu-open=true]:invisible"]) {
          expect(trailing.classList.contains(token)).toBe(true);
        }
        act(() => row.dispatchEvent(new KeyboardEvent("keydown", { bubbles: true, key: "F10", shiftKey: true })));
        expect(wrapper.getAttribute("data-menu-open")).toBe("true");
        expect(document.querySelector('[role="menu"]')).not.toBeNull();
        act(() => document.querySelector('[role="menu"]')!.dispatchEvent(new KeyboardEvent("keydown", { bubbles: true, key: "Escape" })));
        expect(wrapper.getAttribute("data-menu-open")).toBe("false");
        expect(trailing.querySelector(selector)).not.toBeNull();
        act(() => wrapper.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true })));
        expect(wrapper.getAttribute("data-menu-open")).toBe("true");
        act(() => document.querySelector('[role="menu"]')!.dispatchEvent(new KeyboardEvent("keydown", { bubbles: true, key: "Escape" })));
        expect(wrapper.getAttribute("data-menu-open")).toBe("false");
      }
      act(() => dispatchChatTurn(turn, { type: "event", id: "approval", event: {
        type: "approval_request", approval_id: "menu-approval", summary: "Run tests",
      } }));
      const trailing = container.querySelector('button[aria-label="Research notes"] [data-thread-trailing]')!;
      expect(trailing.querySelector('[aria-label="Onay bekliyor"]')).toBeNull();
      expect(container.querySelector('button[aria-label="Research notes"] [data-chat-status-slot] [aria-label="Onay bekliyor"]')).not.toBeNull();
      expect(trailing.classList.contains("group-hover:invisible")).toBe(true);
    } finally { act(() => { finishChatTurn(turn); markChatTurnRead(914); }); }
  });

  it("keeps project chats out of repositories and returns them when removed", () => {
    const repos: RepoGroup[] = [{ key: "no-project", name: "Proje dışı", threads: [
      { id: 12, title: "Research notes", updatedAt: createdAt, hasBranches: false },
      { id: 13, title: "General chat", updatedAt: createdAt, hasBranches: false },
    ] }];
    const sessions: ChatSession[] = [session, { ...session, id: 13, title: "General chat", chat_project_id: null }];

    const sidebarRepos = sidebarReposForSessions(repos, sessions);
    expect(sidebarRepos[0].threads.map((thread) => thread.id)).toEqual([13]);
    expect(sidebarRepos[0].threads[0].chat_project_id).toBeNull();
    expect(sidebarReposForSessions([{ ...repos[0], threads: [repos[0].threads[0]] }], [session])[0].threads).toEqual([]);

    const removedFromProject = sidebarReposForSessions(repos, [{ ...session, chat_project_id: null }, sessions[1]]);
    expect(removedFromProject[0].threads.map((thread) => thread.id)).toEqual([12, 13]);
  });

  it("marks only the 'Tümünü göster' button as current on the project chats page", () => {
    const many = Array.from({ length: 7 }, (_, index): ChatSession => ({ ...session, id: 20 + index, title: `Project chat ${index}`,
      created_at: `2026-10-07T10:0${index}:00.000Z` }));
    mount(<SidebarProjects activePage="project-chats" activeProjectId={7} onNavigate={() => undefined} onNewProject={() => undefined}
      projects={[project()]} sessions={many} />);
    const current = Array.from(container.querySelectorAll('button[aria-current="page"]'));
    expect(current.map((button) => button.textContent)).toEqual(["Tümünü göster (7)"]);
  });

  it("previews three newest project chats and sends 'Tümünü göster' to the project chats page", () => {
    const projectSessions = Array.from({ length: 7 }, (_, index): ChatSession => ({
      ...session,
      id: 20 + index,
      title: `Project chat ${index}`,
      created_at: `2026-10-07T10:0${index}:00.000Z`,
    })).reverse();
    const onNavigate = vi.fn();
    const sidebar = () => <SidebarProjects activeProjectId={null}
      activeThreadId={26} onNavigate={onNavigate} onNewProject={() => undefined} projects={[project()]}
      sessions={projectSessions} streamingSessionIds={new Set([26])} />;
    mount(sidebar());

    const chatRows = () => Array.from(container.querySelectorAll<HTMLButtonElement>(
      'button[aria-label^="Project chat"]:not([aria-label$=" seçenekleri"])'));
    const rows = chatRows();
    expect(rows.map((row) => row.getAttribute("aria-label"))).toEqual(["Project chat 6", "Project chat 5", "Project chat 4"]);
    expect(container.textContent).toContain("Tümünü göster (7)");
    click(Array.from(container.querySelectorAll("button")).find((button) => button.textContent === "Tümünü göster (7)") ?? null);
    expect(onNavigate).toHaveBeenCalledWith({ page: "project-chats", projectId: 7 });
    expect(chatRows()).toHaveLength(3);
    click(document.querySelector('button[aria-label="Sohbetleri gizle: Research"]'));
    expect(chatRows()).toHaveLength(0);
  });

  it("opens the project page composer handoff slot below the project title", async () => {
    mocks.apiJson.mockImplementation((_service: string, _method: string, path: string) => {
      if (path === "/chat-projects/7") return Promise.resolve(project());
      if (path === "/chat-projects/7/sessions") return Promise.resolve([]);
      if (path === "/chat-projects/7/sources") return Promise.resolve([]);
      return Promise.reject(new Error("Unexpected request"));
    });
    const send = vi.fn();
    mount(<ChatProjectPage onOpenSession={() => undefined} onProjectChanged={() => undefined}
      onProjectDeleted={() => undefined} onProjectMissing={() => undefined} projectId={7}>
      <button aria-label="Send project draft" onClick={send} type="button">Research içinde yeni sohbet</button>
    </ChatProjectPage>);
    await settle();

    expect(document.querySelector("h1")?.textContent).toBe("Research");
    click(document.querySelector('button[aria-label="Send project draft"]'));
    expect(send).toHaveBeenCalledOnce();
  });

  it("shows a shortened repo path and GitHub link and provides the loaded project to the composer", async () => {
    const linkedProject = project({ repo: {
      id: 51, name: "Source", repo_path: "/home/test/source", github_url: "https://github.com/example/source", default_branch: "main",
    } });
    mocks.apiJson.mockImplementation((_service: string, _method: string, path: string) => {
      if (path === "/chat-projects/7") return Promise.resolve(linkedProject);
      if (path === "/chat-projects/7/sessions") return Promise.resolve([]);
      if (path === "/chat-projects/7/sources") return Promise.resolve([]);
      return Promise.reject(new Error("Unexpected request"));
    });
    mount(<ChatProjectPage homeDir="/home/test" onOpenSession={() => undefined} onProjectChanged={() => undefined}
      onProjectDeleted={() => undefined} onProjectMissing={() => undefined} projectId={7}>
      {(loaded) => <span>Repo id: {loaded.repo?.id}</span>}
    </ChatProjectPage>);
    await settle();

    expect(document.body.textContent).toContain("~/source");
    expect(document.body.textContent).toContain("Repo id: 51");
    expect(document.querySelector('a[href="https://github.com/example/source"]')?.textContent).toBe("GitHub");
    expect(formatRepoPath("/home/test", "/home/test")).toBe("~");
  });

  it("navigates from a project session header link to that project", () => {
    const onOpen = vi.fn();
    mount(<ChatProjectSessionLink onOpen={onOpen} project={project()} />);

    click(document.querySelector('button[aria-label="Research projesine git"]'));
    expect(onOpen).toHaveBeenCalledOnce();
  });

  it("offers moving a sidebar chat to a project and marks its current project", async () => {
    const onChatProjectChange = vi.fn(async () => undefined);
    const repos: RepoGroup[] = [{ key: "no-project", name: "Proje dışı", threads: [{
      id: 12, title: "Research notes", updatedAt: createdAt, hasBranches: false, chat_project_id: null,
    }] }];
    mount(<SidebarProjects activeProjectId={null} onChatProjectChange={onChatProjectChange}
      onNavigate={() => undefined} onNewProject={() => undefined} projects={[project()]} repos={repos} />);

    click(document.querySelector('button[aria-label="Research notes seçenekleri"]'));
    const menu = document.querySelector<HTMLElement>('[role="menu"]');
    expect(menu?.className).toContain("rounded-lg");
    expect(menu?.className).toContain("border");
    expect(menu?.className).toContain("text-[13px]");
    const moveItem = Array.from(document.querySelectorAll<HTMLElement>('[role="menuitem"]'))
      .find((item) => item.textContent?.includes("Projeye taşı"));
    expect(moveItem?.className).toContain("h-8");
    expect(moveItem?.className).toContain("text-[13px]");
    expect(moveItem?.className).toContain("[&>svg:last-child]:size-3");
    expect(moveItem?.querySelector("svg")?.getAttribute("width")).toBe("16");
    click(moveItem ?? null);
    const projectMenu = Array.from(document.querySelectorAll<HTMLElement>('[role="menu"]'))
      .find((item) => item.textContent?.includes("Research"));
    expect(projectMenu?.className).toContain("rounded-lg");
    expect(projectMenu?.className).toContain("text-[13px]");
    await settle();
    click(Array.from(document.querySelectorAll('[role="menuitem"]')).find((item) => item.textContent?.trim() === "Research") ?? null);

    expect(onChatProjectChange).toHaveBeenCalledWith(12, 7);
  });

  it("removes a sidebar chat from its current project", async () => {
    const onChatProjectChange = vi.fn(async () => undefined);
    mount(<SidebarProjects activeProjectId={7} onChatProjectChange={onChatProjectChange}
      onNavigate={() => undefined} onNewProject={() => undefined} projects={[project()]} sessions={[session]} />);

    click(document.querySelector('button[aria-label="Research notes seçenekleri"]'));
    click(Array.from(document.querySelectorAll('[role="menuitem"]')).find((item) => item.textContent?.includes("Projeden çıkar")) ?? null);

    expect(onChatProjectChange).toHaveBeenCalledWith(12, null);
  });

  it("copies a deep link to the chat from its sidebar menu", async () => {
    const writeText = vi.fn(async () => undefined);
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } });
    mount(<SidebarProjects activeProjectId={7} onChatProjectChange={vi.fn(async () => undefined)}
      onNavigate={() => undefined} onNewProject={() => undefined} projects={[project()]} sessions={[session]} />);

    click(document.querySelector('button[aria-label="Research notes seçenekleri"]'));
    click(Array.from(document.querySelectorAll('[role="menuitem"]')).find((item) => item.textContent?.includes("Bağlantıyı kopyala")) ?? null);

    expect(writeText).toHaveBeenCalledWith("amadeus://chat/12");
  });

  it("keeps projects and standalone chats in one shared scroll area", () => {
    const repos: RepoGroup[] = [{ key: "no-project", name: "Proje dışı", threads: [{
      id: 13, title: "General chat", updatedAt: createdAt, hasBranches: false,
    }] }];
    mount(<SidebarProjects activeProjectId={7} onNavigate={() => undefined} onNewProject={() => undefined}
      projects={[project(), project({ id: 8, name: "Writing" })]} repos={repos} />);
    const scrollAreas = Array.from(container.querySelectorAll<HTMLElement>(".overflow-y-auto"));
    expect(scrollAreas).toHaveLength(1);
    expect(scrollAreas[0].textContent).toContain("Research");
    expect(scrollAreas[0].textContent).toContain("Writing");
    expect(scrollAreas[0].textContent).toContain("Sohbetler");
    expect(scrollAreas[0].textContent).toContain("General chat");
    expect(scrollAreas[0].textContent).not.toContain("Repositories");
    expect(scrollAreas[0].querySelector("footer")).toBeNull();
  });

  it("creates a project only after a name is entered and posts the selected icon and color", async () => {
    const created = project({ icon: "book", color: "purple" });
    mocks.apiJson.mockResolvedValue(created);
    const onCreated = vi.fn();
    const onOpenChange = vi.fn();
    mount(<CreateChatProjectDialog onCreated={onCreated} onOpenChange={onOpenChange} open />);
    const submit = document.querySelector<HTMLButtonElement>('button[type="submit"]')!;
    expect(submit.disabled).toBe(true);
    click(document.querySelector('button[aria-label="Proje simgesini ve rengini seç"]'));
    click(document.querySelector('button[aria-label="purple rengi"]'));
    click(document.querySelector('button[aria-label="Kitap simgesi"]'));
    const name = document.querySelector<HTMLInputElement>('input[aria-label="Proje adı"]')!;
    await act(async () => { setValue(name, "Research"); });
    expect(submit.disabled).toBe(false);
    await act(async () => { click(submit); await Promise.resolve(); });
    expect(mocks.apiJson).toHaveBeenCalledWith("backend", "POST", "/chat-projects", { name: "Research", icon: "book", color: "purple" });
    expect(onCreated).toHaveBeenCalledWith(created);
    expect(onOpenChange).toHaveBeenCalledWith(false);
  });

  it("loads project sessions with server previews without requesting full message histories", async () => {
    mocks.apiJson.mockImplementation((_service: string, _method: string, path: string) => {
      if (path === "/chat-projects/7") return Promise.resolve(project());
      if (path === "/chat-projects/7/sessions") return Promise.resolve([session]);
      if (path === "/chat-projects/7/sources") return Promise.resolve([]);
      return Promise.reject(new Error("Unexpected request"));
    });
    const onOpenSession = vi.fn();
    mount(<ChatProjectPage onOpenSession={onOpenSession} onProjectChanged={() => undefined} onProjectDeleted={() => undefined} onProjectMissing={() => undefined} projectId={7} />);
    await settle();
    expect(document.body.textContent).toContain("Research");
    expect(document.body.textContent).toContain("Latest message preview");
    expect(mocks.apiJson).toHaveBeenCalledWith("backend", "GET", "/chat-projects/7/sessions");
    expect(mocks.apiJson).not.toHaveBeenCalledWith("backend", "GET", "/chat/sessions/12/messages");
    click(Array.from(document.querySelectorAll("button")).find((button) => button.textContent?.includes("Research notes")) ?? null);
    expect(onOpenSession).toHaveBeenCalledWith(12);
  });

  it("shortens the project page chat list and links to the full page only when more chats exist", async () => {
    const many = Array.from({ length: 9 }, (_, index) => ({ ...session, id: 100 + index, title: `Sohbet ${index}` }));
    let rows: ChatProjectSession[] = many;
    mocks.apiJson.mockImplementation((_service: string, _method: string, path: string) => {
      if (path === "/chat-projects/7") return Promise.resolve(project());
      if (path === "/chat-projects/7/sessions") return Promise.resolve(rows);
      if (path === "/chat-projects/7/sources") return Promise.resolve([]);
      return Promise.reject(new Error("Unexpected request"));
    });
    const onShowAll = vi.fn();
    const element = <ChatProjectPage onOpenSession={() => undefined} onProjectChanged={() => undefined} onProjectDeleted={() => undefined}
      onProjectMissing={() => undefined} onShowAllSessions={onShowAll} projectId={7} />;
    mount(element);
    await settle();
    expect(document.querySelectorAll("#project-sessions-panel .chat-list-row")).toHaveLength(6);
    const all = Array.from(document.querySelectorAll("button")).find((button) => button.textContent === "Tümünü göster (9)") ?? null;
    expect(all).not.toBeNull();
    click(all);
    expect(onShowAll).toHaveBeenCalledTimes(1);
  });

  it("does not show the show-all link when every chat already fits", async () => {
    mocks.apiJson.mockImplementation((_service: string, _method: string, path: string) => {
      if (path === "/chat-projects/7") return Promise.resolve(project());
      if (path === "/chat-projects/7/sessions") return Promise.resolve([session]);
      if (path === "/chat-projects/7/sources") return Promise.resolve([]);
      return Promise.reject(new Error("Unexpected request"));
    });
    mount(<ChatProjectPage onOpenSession={() => undefined} onProjectChanged={() => undefined} onProjectDeleted={() => undefined}
      onProjectMissing={() => undefined} onShowAllSessions={() => undefined} projectId={7} />);
    await settle();
    expect(document.body.textContent).not.toContain("Tümünü göster");
    expect(document.querySelector(".chat-list-row")?.textContent).toContain("Claude");
  });

  it("removes a deleted chat from the open project's session list", async () => {
    let sessions = [session];
    mocks.apiJson.mockImplementation((_service: string, _method: string, path: string) => {
      if (path === "/chat-projects/7") return Promise.resolve(project());
      if (path === "/chat-projects/7/sessions") return Promise.resolve(sessions);
      if (path === "/chat-projects/7/sources") return Promise.resolve([]);
      return Promise.reject(new Error("Unexpected request"));
    });
    mount(<ChatProjectPage onOpenSession={() => undefined} onProjectChanged={() => undefined}
      onProjectDeleted={() => undefined} onProjectMissing={() => undefined} projectId={7} />);
    await settle();
    expect(document.body.textContent).toContain("Research notes");
    const streamOptions = getStreamOptions<{
      collections: readonly string[];
      onRefresh: () => void;
      onChange: (event: { cursor: number; collection: string; entityId: string; kind: "deleted" }, refresh: () => void) => void;
    }>("chat_sessions");
    expect(streamOptions.collections).toEqual(["chat_sessions"]);
    sessions = [];
    await act(async () => {
      streamOptions.onChange({ cursor: 10, collection: "chat_sessions", entityId: "12", kind: "deleted" }, streamOptions.onRefresh);
      await Promise.resolve();
    });
    await settle();
    expect(document.body.textContent).not.toContain("Research notes");
    expect(document.body.textContent).toContain("Bu projede henüz sohbet yok.");
  });

  it("reloads the open project after project events and shows not-found after deletion", async () => {
    let projectReads = 0;
    const onProjectMissing = vi.fn();
    mocks.apiJson.mockImplementation((_service: string, _method: string, path: string) => {
      if (path === "/chat-projects/7") {
        projectReads += 1;
        if (projectReads === 1) return Promise.resolve(project());
        if (projectReads === 2) return Promise.resolve(project({ name: "Remote update", icon: "book", color: "purple", instructions: "Updated instructions" }));
        return Promise.reject(new ApiError(404, "not found"));
      }
      if (path === "/chat-projects/7/sessions") return Promise.resolve([]);
      if (path === "/chat-projects/7/sources") return Promise.resolve([]);
      return Promise.reject(new Error("Unexpected request"));
    });
    mount(<ChatProjectPage onOpenSession={() => undefined} onProjectChanged={() => undefined} onProjectDeleted={() => undefined} onProjectMissing={onProjectMissing} projectId={7} />);
    await settle();
    expect(document.body.textContent).toContain("Research");

    const streamOptions = getStreamOptions<{
      collections: readonly string[];
      onRefresh: () => void;
      onChange: (event: { cursor: number; collection: string; entityId: string; kind: "updated" | "deleted" }, refresh: () => void) => void;
    }>("chat_projects");
    await act(async () => {
      streamOptions.onChange({ cursor: 11, collection: "chat_projects", entityId: "7", kind: "updated" }, streamOptions.onRefresh);
      await Promise.resolve();
    });
    await settle();
    expect(document.body.textContent).toContain("Remote update");
    expect(mocks.apiJson.mock.calls.filter(([, method, path]) => method === "GET" && path === "/chat-projects/7")).toHaveLength(2);

    await act(async () => {
      streamOptions.onChange({ cursor: 12, collection: "chat_projects", entityId: "7", kind: "deleted" }, streamOptions.onRefresh);
      await Promise.resolve();
    });
    await settle();
    expect(document.body.textContent).toContain("Bu proje bulunamadı.");
    expect(onProjectMissing).toHaveBeenCalledWith(7);
  });

  it("preserves open settings during an external project update and saves the current form", async () => {
    const remote = project({ name: "Remote update", icon: "book", color: "purple", instructions: "Remote instructions" });
    const saved = project({ name: "My draft", instructions: "My current instructions" });
    let projectReads = 0;
    mocks.apiJson.mockImplementation((_service: string, method: string, path: string) => {
      if (method === "GET" && path === "/chat-projects/7") {
        projectReads += 1;
        return Promise.resolve(projectReads === 1 ? project() : remote);
      }
      if (method === "GET" && path === "/chat-projects/7/sessions") return Promise.resolve([]);
      if (method === "GET" && path === "/chat-projects/7/sources") return Promise.resolve([]);
      if (method === "PATCH" && path === "/chat-projects/7") return Promise.resolve(saved);
      return Promise.reject(new Error("Unexpected request"));
    });
    mount(<ChatProjectPage onOpenSession={() => undefined} onProjectChanged={() => undefined} onProjectDeleted={() => undefined} onProjectMissing={() => undefined} projectId={7} />);
    await settle();
    click(document.querySelector('button[aria-label="Proje menüsü"]'));
    click(Array.from(document.querySelectorAll("[role=menuitem]" )).find((item) => item.textContent?.includes("Proje ayarları")) ?? null);

    const name = document.querySelector<HTMLInputElement>('input[aria-label="Proje adı"]')!;
    const instructions = document.querySelector<HTMLTextAreaElement>("#project-instructions")!;
    await act(async () => {
      setValue(name, "My draft");
      setValue(instructions, "My current instructions");
    });

    const streamOptions = getStreamOptions<{
      collections: readonly string[];
      onRefresh: () => void;
      onChange: (event: { cursor: number; collection: string; entityId: string; kind: "updated" }, refresh: () => void) => void;
    }>("chat_projects");
    await act(async () => {
      streamOptions.onChange({ cursor: 13, collection: "chat_projects", entityId: "7", kind: "updated" }, streamOptions.onRefresh);
      await Promise.resolve();
    });
    await settle();
    expect(document.body.textContent).toContain("Remote update");
    expect(name.value).toBe("My draft");
    expect(instructions.value).toBe("My current instructions");

    click(Array.from(document.querySelectorAll("button")).find((button) => button.textContent?.trim() === "Kaydet") ?? null);
    await settle();
    expect(mocks.apiJson).toHaveBeenCalledWith("backend", "PATCH", "/chat-projects/7", {
      name: "My draft", icon: "folder", color: "blue", instructions: "My current instructions", repo_id: null,
    });
  });

  it("shows a simple empty state and a not-found state", async () => {
    mocks.apiJson.mockImplementation((_service: string, _method: string, path: string) => path.endsWith("/sessions") || path.endsWith("/sources")
      ? Promise.resolve([]) : Promise.resolve(project()));
    mount(<ChatProjectPage onOpenSession={() => undefined} onProjectChanged={() => undefined} onProjectDeleted={() => undefined} onProjectMissing={() => undefined} projectId={7} />);
    await settle();
    expect(document.body.textContent).toContain("Bu projede henüz sohbet yok.");
    await act(async () => root?.unmount());
    root = undefined;
    document.body.innerHTML = "";

    const onProjectMissing = vi.fn();
    mocks.apiJson.mockRejectedValue(new ApiError(404, "not found"));
    mount(<ChatProjectPage onOpenSession={() => undefined} onProjectChanged={() => undefined} onProjectDeleted={() => undefined} onProjectMissing={onProjectMissing} projectId={99} />);
    await settle();
    expect(document.body.textContent).toContain("Bu proje bulunamadı.");
    expect(onProjectMissing).toHaveBeenCalledWith(99);
  });

  it("saves settings with PATCH and enforces the instruction limit", async () => {
    const updated = project({ name: "Updated", instructions: "Use short answers." });
    mocks.apiJson.mockResolvedValue(updated);
    const onSaved = vi.fn();
    mount(<ChatProjectSettingsDialog onOpenChange={() => undefined} onSaved={onSaved} open project={project()} />);
    const name = document.querySelector<HTMLInputElement>('input[aria-label="Proje adı"]')!;
    const instructions = document.querySelector<HTMLTextAreaElement>("#project-instructions")!;
    await act(async () => {
      setValue(name, "Updated");
      setValue(instructions, "x".repeat(8_001));
    });
    expect(Array.from(instructions.value)).toHaveLength(8_000);
    await act(async () => { setValue(instructions, "Use short answers."); });
    await act(async () => { click(Array.from(document.querySelectorAll("button")).find((button) => button.textContent === "Kaydet") ?? null); await Promise.resolve(); });
    expect(mocks.apiJson).toHaveBeenCalledWith("backend", "PATCH", "/chat-projects/7", {
      name: "Updated", icon: "folder", color: "blue", instructions: "Use short answers.", repo_id: null,
    });
    expect(onSaved).toHaveBeenCalledWith(updated);
  });

  it("binds an available repo and disables repos assigned to other projects", async () => {
    const saved = project({ repo: { ...repository(51) } });
    mocks.apiJson.mockResolvedValue(saved);
    mount(<ChatProjectSettingsDialog chatProjects={[project(), project({ id: 8, repo: { ...repository(52) } })]}
      onOpenChange={() => undefined} onSaved={() => undefined} open project={project()}
      repositories={[repository(51), repository(52)]} />);
    await settle();

    const selector = document.querySelector<HTMLSelectElement>('select[aria-label="Klasör"]')!;
    expect(selector.querySelector('option[value="52"]')?.disabled).toBe(true);
    await act(async () => { setSelectValue(selector, "51"); });
    click(Array.from(document.querySelectorAll("button")).find((button) => button.textContent?.trim() === "Kaydet") ?? null);
    await settle();

    expect(mocks.apiJson).toHaveBeenCalledWith("backend", "PATCH", "/chat-projects/7", {
      name: "Research", icon: "folder", color: "blue", instructions: "", repo_id: 51,
    });
  });

  describe("choosing a folder from the computer in the settings", () => {
    const home = "C:\\Users\\test";
    const button = (text: string) => Array.from(document.querySelectorAll("button")).find((item) => item.textContent?.trim() === text) ?? null;
    const open = async (props: Partial<Parameters<typeof ChatProjectSettingsDialog>[0]> = {}) => {
      mount(<ChatProjectSettingsDialog homeDir={home} onOpenChange={() => undefined} onSaved={() => undefined} open project={project()} {...props} />);
      await settle();
    };
    const pick = async (folder: string | null) => {
      mocks.pickFolder.mockResolvedValueOnce(folder);
      click(button("Bilgisayardan klasör seç"));
      await settle();
    };
    const posts = () => mocks.apiJson.mock.calls.filter((call) => call[1] === "POST");

    it("registers a new folder on save, and only once when linking fails", async () => {
      const repo = { ...repository(60, "site"), repo_path: "D:\\work\\site" };
      let failures = 1;
      mocks.apiJson.mockImplementation((_service: string, method: string) => {
        if (method === "POST") return Promise.resolve(repo);
        return failures-- > 0 ? Promise.reject(new ApiError(500, "down")) : Promise.resolve(project({ repo }));
      });
      const onSaved = vi.fn();
      await open({ onSaved });
      await pick("D:\\work\\site");
      expect(mocks.pickFolder).toHaveBeenCalledWith(home);
      expect(document.body.textContent).toContain("D:\\work\\site");
      expect(posts()).toHaveLength(0);
      click(button("Kaydet"));
      await settle();
      expect(document.body.textContent).toContain("Proje ayarları kaydedilemedi.");
      click(button("Kaydet"));
      await settle();
      expect(posts()).toEqual([["backend", "POST", "/projects", { name: "site", repo_path: "D:\\work\\site", vault_note: "site" }]]);
      expect(mocks.apiJson).toHaveBeenLastCalledWith("backend", "PATCH", "/chat-projects/7", expect.objectContaining({ repo_id: 60 }));
      expect(onSaved).toHaveBeenCalledTimes(1);
    });

    it("uses the registered folder with the same path", async () => {
      const repo = { ...repository(61, "site"), repo_path: "d:/Work/site" };
      mocks.apiJson.mockResolvedValue(project({ repo }));
      await open({ repositories: [repo] });
      await pick("D:\\work\\site");
      click(button("Kaydet"));
      await settle();
      expect(posts()).toHaveLength(0);
      expect(mocks.apiJson).toHaveBeenLastCalledWith("backend", "PATCH", "/chat-projects/7", expect.objectContaining({ repo_id: 61 }));
    });

    it("knows the project's own folder before the list of folders arrives", async () => {
      const repo = { ...repository(63, "site"), repo_path: "D:\\work\\site" };
      mocks.apiJson.mockResolvedValue(project({ repo }));
      await open({ project: project({ repo }) });
      mocks.pickFolder.mockResolvedValueOnce("D:\\work\\site");
      click(button("Değiştir"));
      await settle();
      click(button("Kaydet"));
      await settle();
      expect(posts()).toHaveLength(0);
      expect(withLinkedFolder([], repo).map((item) => item.id)).toEqual([63]);
      expect(withLinkedFolder([repo], repo)).toHaveLength(1);
    });

    it("refuses a folder of another project and one bots can't work in", async () => {
      const repo = { ...repository(62, "site"), repo_path: "D:\\work\\site" };
      await open({ repositories: [repo], chatProjects: [project({ id: 8, repo })] });
      await pick("D:\\work\\site");
      expect(document.body.textContent).toContain("Bu klasör başka bir projeye bağlı.");
      await pick("C:\\Windows");
      expect(document.body.textContent).toContain("Bu klasörde çalışılamaz.");
      await pick(null);
      expect(button("Bağlantıyı kaldır")).toBeNull();
    });
  });

  it("unlinks a repo and shows a Turkish conflict when a binding is rejected", async () => {
    const linked = project({ repo: { ...repository(51) } });
    mocks.apiJson.mockResolvedValue({ ...linked, repo: null });
    mount(<ChatProjectSettingsDialog onOpenChange={() => undefined} onSaved={() => undefined} open project={linked} />);
    await settle();
    click(Array.from(document.querySelectorAll("button")).find((button) => button.textContent?.trim() === "Bağlantıyı kaldır") ?? null);
    click(Array.from(document.querySelectorAll("button")).find((button) => button.textContent?.trim() === "Kaydet") ?? null);
    await settle();
    expect(mocks.apiJson).toHaveBeenCalledWith("backend", "PATCH", "/chat-projects/7", {
      name: "Research", icon: "folder", color: "blue", instructions: "", repo_id: null,
    });

    await act(async () => root?.unmount());
    root = undefined;
    document.body.innerHTML = "";
    mocks.apiJson.mockRejectedValue(new ApiError(409, "conflict"));
    mount(<ChatProjectSettingsDialog onOpenChange={() => undefined} onSaved={() => undefined} open project={project()}
      repositories={[repository(51)]} />);
    await settle();
    const selector = document.querySelector<HTMLSelectElement>('select[aria-label="Klasör"]')!;
    await act(async () => { setSelectValue(selector, "51"); });
    click(Array.from(document.querySelectorAll("button")).find((button) => button.textContent?.trim() === "Kaydet") ?? null);
    await settle();
    expect(document.body.textContent).toContain("Bu klasör başka bir projeye bağlı veya kullanılamıyor.");
  });

  it("selects a folder, fills its name, and creates a chat project with that repo", async () => {
    const repo = repository(51);
    const createdProject = project({ id: 15, repo: { ...repo } });
    mocks.pickFolder.mockResolvedValueOnce("/home/test/Documents/source");
    mocks.apiJson.mockImplementation((_service: string, method: string, path: string) => {
      if (method === "POST" && path === "/projects") return Promise.resolve(repo);
      if (method === "POST" && path === "/chat-projects") return Promise.resolve(createdProject);
      return Promise.reject(new Error("Unexpected request"));
    });
    const onCreated = vi.fn();
    mount(<AddRepoPage homeDir="/home/test" onCancel={() => undefined} onCreated={onCreated} />);
    const addButton = () => Array.from(document.querySelectorAll<HTMLButtonElement>("button"))
      .find((button) => button.textContent?.trim() === "Klasörü ekle") ?? null;
    expect(addButton()?.disabled).toBe(true);
    click(Array.from(document.querySelectorAll("button")).find((button) => button.getAttribute("aria-label") === "Klasör seç") ?? null);
    await settle();
    expect(mocks.pickFolder).toHaveBeenCalledWith("/home/test");
    expect(document.body.textContent).toContain("~/Documents/source");
    expect(document.querySelector<HTMLInputElement>("#new-repo-name")?.value).toBe("source");
    expect(addButton()?.disabled).toBe(false);
    click(Array.from(document.querySelectorAll("button")).find((button) => button.textContent?.trim() === "Klasörü ekle") ?? null);
    await settle();

    expect(mocks.apiJson).toHaveBeenNthCalledWith(1, "backend", "POST", "/projects", {
      name: "source", repo_path: "/home/test/Documents/source", vault_note: "source",
    });
    expect(mocks.apiJson).toHaveBeenNthCalledWith(2, "backend", "POST", "/chat-projects", {
      name: "Source", icon: "folder", color: "gray", repo_id: 51,
    });
    expect(onCreated).toHaveBeenCalledWith(createdProject);
  });

  it("leaves the current folder and name unchanged when the picker is cancelled", async () => {
    mocks.pickFolder.mockResolvedValueOnce("/home/test/Documents/selected").mockResolvedValueOnce(null);
    mount(<AddRepoPage homeDir="/home/test" onCancel={() => undefined} onCreated={() => undefined} />);
    const chooseButton = () => Array.from(document.querySelectorAll("button"))
      .find((button) => /^Klasör(ü)? (seç|değiştir)$/.test(button.getAttribute("aria-label") ?? "")) ?? null;
    click(chooseButton());
    await settle();
    const previousName = document.querySelector<HTMLInputElement>("#new-repo-name")?.value;
    const previousPath = document.body.textContent?.match(/~\/Documents\/selected/)?.[0];

    click(chooseButton());
    await settle();

    expect(document.querySelector<HTMLInputElement>("#new-repo-name")?.value).toBe(previousName);
    expect(document.body.textContent).toContain(previousPath);
  });

  const pickAndRead = async (folder: string, homeDir: string) => {
    mocks.pickFolder.mockResolvedValueOnce(folder);
    mount(<AddRepoPage homeDir={homeDir} onCancel={() => undefined} onCreated={() => undefined} />);
    click(Array.from(document.querySelectorAll("button")).find((button) => button.getAttribute("aria-label") === "Klasör seç") ?? null);
    await settle();
    return {
      alert: document.querySelector('[role="alert"]')?.textContent ?? null,
      disabled: Array.from(document.querySelectorAll<HTMLButtonElement>("button"))
        .find((button) => button.textContent?.trim() === "Klasörü ekle")?.disabled,
    };
  };

  it.each([
    ["/home/test/Projects/app", "/home/test"],
    ["/home/test/Desktop", "/home/test/"],
    ["/home/test/Documents", "/home/test"],
    ["/home/test/Projects/.dotfiles", "/home/test"],
    ["C:\\Users\\Test\\source\\app", "C:\\Users\\test"],
    ["C:\\Projeler\\app", "C:\\Users\\test"],
    ["D:\\Kod", "C:\\Users\\test"],
    ["D:\\Users\\x", "C:\\Users\\test"],
  ])("accepts %s with the home folder %s", async (folder, homeDir) => {
    expect(await pickAndRead(folder, homeDir)).toEqual({ alert: null, disabled: false });
  });

  it.each([
    ["/tmp/source", "/home/test"],
    ["/home/test", "/home/test"],
    ["/home/test-other/app", "/home/test"],
    ["/home/test/.ssh", "/home/test"],
    ["/home/test/Library/Mail", "/home/test"],
    ["C:\\Users\\test\\AppData\\Local", "C:\\Users\\test"],
    ["C:\\", "C:\\Users\\test"],
    ["D:\\", "C:\\Users\\test"],
    ["C:\\Users", "C:\\Users\\test"],
    ["C:\\Users\\test", "C:\\Users\\test"],
    ["C:\\Users\\other\\x", "C:\\Users\\test"],
    ["C:\\Windows\\x", "C:\\Users\\test"],
    ["C:\\Program Files (x86)\\x", "C:\\Users\\test"],
    ["C:\\$Recycle.Bin", "C:\\Users\\test"],
    ["D:\\.gizli", "C:\\Users\\test"],
    ["\\\\sunucu\\pay\\x", "C:\\Users\\test"],
    ["D:\\Ev", "D:\\Ev\\test"],
  ])("warns and disables repo creation for %s", async (folder, homeDir) => {
    const { alert, disabled } = await pickAndRead(folder, homeDir);
    expect(alert).toContain("Bu klasörde çalışılamaz.");
    expect(disabled).toBe(true);
    expect(mocks.apiJson).not.toHaveBeenCalled();
  });

  it("confirms project deletion, sends DELETE, and navigates away", async () => {
    mocks.apiJson.mockImplementation((_service: string, method: string, path: string) => {
      if (method === "DELETE" && path === "/chat-projects/7") return Promise.resolve({ status: "deleted" });
      if (path === "/chat-projects/7/sessions") return Promise.resolve([]);
      if (path === "/chat-projects/7/sources") return Promise.resolve([]);
      return Promise.resolve(project());
    });
    const onProjectDeleted = vi.fn();
    mount(<ChatProjectPage onOpenSession={() => undefined} onProjectChanged={() => undefined} onProjectDeleted={onProjectDeleted} onProjectMissing={() => undefined} projectId={7} />);
    await settle();
    click(document.querySelector('button[aria-label="Proje menüsü"]'));
    click(Array.from(document.querySelectorAll("[role=menuitem]")).find((item) => item.textContent?.includes("Projeyi sil")) ?? null);
    expect(document.body.textContent).toContain("Sohbetler silinmez; projeden çıkarılır.");
    click(Array.from(document.querySelectorAll("button")).find((button) => button.textContent?.trim() === "Sil") ?? null);
    await settle();
    expect(mocks.apiJson).toHaveBeenCalledWith("backend", "DELETE", "/chat-projects/7");
    expect(onProjectDeleted).toHaveBeenCalledTimes(1);
  });
});


it("uses the same running and unread markers on project conversation rows", () => {
  markChatTurnFinished(session.id, false);
  try {
    mount(<SidebarProjects projects={[project()]} sessions={[session]} activeProjectId={7}
      streamingSessionIds={new Set([session.id])} onNavigate={() => {}} onNewProject={() => {}} />);
    expect(container.querySelector('[aria-label="Çalışıyor"]')).not.toBeNull();
    expect(container.querySelector('[aria-label="Okunmamış yanıt"]')).toBeNull();
    act(() => root!.render(<SidebarProjects projects={[project()]} sessions={[session]} activeProjectId={7}
      onNavigate={() => {}} onNewProject={() => {}} />));
    expect(container.querySelector('[aria-label="Okunmamış yanıt"]')).not.toBeNull();
    act(() => root!.render(<SidebarProjects projects={[project()]} sessions={[session]} activeProjectId={7}
      activeThreadId={session.id} onNavigate={() => {}} onNewProject={() => {}} />));
    expect(container.querySelector('[aria-label="Okunmamış yanıt"]')).toBeNull();
  } finally { act(() => markChatTurnRead(session.id)); }
});

it("shows a bold unread title and a blue right-hand dot, then clears them when opened", () => {
  markChatTurnFinished(session.id, false);
  const sidebar = (activeThreadId: number | null) => <SidebarProjects projects={[project()]} sessions={[session]}
    activeProjectId={7} activeThreadId={activeThreadId} onNavigate={() => {}} onNewProject={() => {}} />;
  try {
    mount(sidebar(null));
    const row = () => container.querySelector('button[aria-label="Research notes"]');
    const title = row()?.querySelector(".truncate");
    expect(title?.className).toContain("font-medium");
    expect(title?.className).toContain("text-foreground");
    const dot = row()?.querySelector('[aria-label="Okunmamış yanıt"]');
    expect(dot?.className).toContain("size-[6px]");
    expect(dot?.className).toContain("bg-[var(--tone-60a5fa)]");
    expect(row()?.lastElementChild?.lastElementChild).toBe(dot);
    expect(row()?.textContent).toBe(session.title);
    expect(dot?.getAttribute("title")).toBe("Okunmamış yanıt");
    expect(row()?.classList.contains("h-[30px]")).toBe(true);
    expect(row()?.querySelector("[data-thread-time]")).toBeNull();
    act(() => { markChatTurnRead(session.id); root?.render(sidebar(session.id)); });
    expect(row()?.querySelector('[aria-label="Okunmamış yanıt"]')).toBeNull();
    expect(row()?.textContent).not.toContain("Okunmadı");
    expect(row()?.querySelector(".truncate")?.className).not.toContain("font-medium");
    expect(row()?.querySelector("[data-thread-time]")).not.toBeNull();
  } finally { act(() => markChatTurnRead(session.id)); }
});

it("reflects pending approval decisions without navigation or a sidebar data reload", () => {
  const turn = createManagedChatTurn(`session:${session.id}`, emptyTranscript, session, null, null);
  markChatTurnFinished(session.id, false);
  try {
    mount(<SidebarProjects projects={[project()]} sessions={[session]} activeProjectId={7}
      streamingSessionIds={new Set([session.id])} onNavigate={() => {}} onNewProject={() => {}} />);
    const row = () => container.querySelector('button[aria-label="Research notes"]');
    expect(row()?.querySelector('svg[aria-label="Çalışıyor"]')).not.toBeNull();
    act(() => dispatchChatTurn(turn, { type: "event", id: "approval", event: {
      type: "approval_request", approval_id: "sidebar-approval", summary: "Run tests",
    } }));
    const approval = row()?.querySelector('[data-chat-status-slot] [aria-label="Onay bekliyor"]');
    expect(approval?.className).toContain("size-[7px]");
    expect(approval?.className).toContain("bg-warning");
    expect(approval?.getAttribute("title")).toBe("Onay bekliyor");
    expect(row()?.querySelector("[data-thread-trailing] [aria-label]")).toBeNull();
    expect(row()?.querySelector(".sidebar-row-title")?.textContent).toBe(session.title);
    expect(row()?.classList.contains("h-[30px]")).toBe(true);
    expect(row()?.querySelector('svg[aria-label="Çalışıyor"]')).toBeNull();
    expect(row()?.querySelector('[aria-label="Okunmamış yanıt"]')).toBeNull();
    click(container.querySelector('button[aria-label="Sohbetleri gizle: Research"]'));
    expect(container.querySelector('.sidebar-project-row [data-project-activity]')?.getAttribute("aria-label")).toBe("1 onay bekliyor");
    expect(container.querySelector('[aria-label="Çalışıyor"]')).toBeNull();
    click(container.querySelector('button[aria-label="Sohbetleri göster: Research"]'));
    act(() => dispatchChatTurn(turn, { type: "approval", approvalId: "sidebar-approval", decision: "once" }));
    expect(row()?.querySelector('[aria-label="Onay bekliyor"]')).toBeNull();
    expect(row()?.querySelector('svg[aria-label="Çalışıyor"]')).not.toBeNull();
    expect(row()?.querySelector(".sidebar-row-title")?.textContent).toBe(session.title);
  } finally { act(() => { finishChatTurn(turn); markChatTurnRead(session.id); }); }
});

it("keeps running rows on one fixed line without an elapsed timer", () => {
  vi.useFakeTimers();
  const recurring = vi.spyOn(window, "setInterval");
  vi.setSystemTime(new Date("2026-10-19T10:00:00Z"));
  const turn = createManagedChatTurn(`session:${session.id}`, emptyTranscript, session, null, null);
  try {
    mount(<SidebarProjects projects={[project()]} sessions={[session]} activeProjectId={7}
      streamingSessionIds={new Set([session.id])} onNavigate={() => {}} onNewProject={() => {}} />);
    const row = container.querySelector('button[aria-label="Research notes"]');
    expect(row?.querySelector(".sidebar-row-title")?.textContent).toBe(session.title);
    expect(row?.classList.contains("h-[30px]")).toBe(true);
    expect(row?.parentElement?.classList.contains("h-[30px]")).toBe(true);
    expect(recurring.mock.calls.some(([, delay]) => Number(delay) >= 1_000)).toBe(false); // Motion may own a 60Hz frame scheduler; no elapsed-time polling.
    act(() => vi.advanceTimersByTime(60_000));
    expect(row?.querySelector(".sidebar-row-title")?.textContent).toBe(session.title);
    expect(container.querySelector('button[aria-label="Research notes"]')).toBe(row);
    expect(recurring.mock.calls.some(([, delay]) => Number(delay) >= 1_000)).toBe(false); // Motion may own a 60Hz frame scheduler; no elapsed-time polling.
    act(() => root?.unmount());
    root = undefined;
    expect(recurring.mock.calls.some(([, delay]) => Number(delay) >= 1_000)).toBe(false); // Motion may own a 60Hz frame scheduler; no elapsed-time polling.
  } finally { act(() => finishChatTurn(turn)); vi.useRealTimers(); }
});

it("keeps activity visible in collapsed folders, prioritizes running over unread, and includes hidden preview chats", () => {
  const hidden = { ...session, id: 18, title: "Older thread", created_at: "2026-10-01T00:00:00Z" };
  const sessions = [session, hidden, ...[14, 15, 16].map((id) => ({ ...session, id }))];
  const sidebar = (running: number[] = [], activeThreadId: number | null = null) => <SidebarProjects projects={[project()]} sessions={sessions}
    activeProjectId={7} activeThreadId={activeThreadId} streamingSessionIds={new Set(running)} onNavigate={() => {}} onNewProject={() => {}} />;
  try {
    markChatTurnFinished(hidden.id, false);
    mount(sidebar([session.id]));
    const folder = () => container.querySelector(".sidebar-project-row");
    expect(folder()?.querySelector('[aria-label="Çalışıyor"]')).toBeNull();
    // Open, the chats show their own state; the project row carries none.
    expect(folder()?.querySelector("[data-project-activity]")).toBeNull();
    click(container.querySelector('button[aria-label="Sohbetleri gizle: Research"]'));
    expect(folder()?.querySelector('[data-project-activity]')?.getAttribute("aria-label")).toBe("1 çalışıyor");
    expect(folder()?.querySelector("[data-project-activity]")?.nextElementSibling?.getAttribute("aria-label")).toBe("Sohbetleri göster: Research");
    expect(folder()?.querySelector('[aria-label="Okunmamış yanıt"]')).toBeNull();
    act(() => root?.render(sidebar()));
    expect(folder()?.querySelector("[data-project-activity]")?.getAttribute("aria-label") ?? "none").toBe("none");
    expect(folder()?.querySelector('[aria-label="Okunmamış yanıt"]')).not.toBeNull();
    act(() => root?.render(sidebar([], hidden.id)));
    expect(folder()?.querySelector('[aria-label="Okunmamış yanıt"]')).toBeNull();
    act(() => { markChatTurnRead(hidden.id); root?.render(sidebar()); });
    expect(folder()?.querySelector('[aria-label="Okunmamış yanıt"]')).toBeNull();
    act(() => root?.unmount()); root = undefined;
    mount(sidebar([hidden.id]));
    expect(folder()?.querySelector('[data-project-activity]')?.getAttribute("aria-label")).toBe("1 çalışıyor");
    click(container.querySelector('button[aria-label="Sohbetleri göster: Research"]'));
    expect(folder()?.querySelector('[aria-label="Çalışıyor"]')).toBeNull();
  } finally { act(() => markChatTurnRead(hidden.id)); }
});

it("publishes stable sidebar snapshots for text deltas when a draft becomes a session", () => {
  const changed = vi.fn();
  const unsubscribe = subscribeToChatTurnSidebar(changed);
  const turn = createManagedChatTurn("draft:sidebar", emptyTranscript, null, null, null);
  try {
    expect(changed).not.toHaveBeenCalled();
    turn.row = session;
    moveChatTurn(turn, session.id);
    expect(getChatTurnSidebarStatuses().get(session.id)).toEqual({ awaitingApproval: false, turnId: null, gatewaySessionId: null });
    const snapshot = getChatTurnSidebarStatuses();
    expect(changed).toHaveBeenCalledTimes(1);
    dispatchChatTurn(turn, { type: "event", id: "text", event: { type: "text", delta: "hello" } });
    expect(getChatTurnSidebarStatuses()).toBe(snapshot);
    expect(changed).toHaveBeenCalledTimes(1);
    finishChatTurn(turn);
    expect(getChatTurnSidebarStatuses().has(session.id)).toBe(false);
    expect(changed).toHaveBeenCalledTimes(2);
  } finally { unsubscribe(); finishChatTurn(turn); }
});

it("pins section headings with CSS sticky without any dark band", async () => {
  mount(<SidebarProjects projects={[]} activeProjectId={null} onNavigate={() => {}} onNewProject={() => {}} />);
  const headings = [...container.querySelectorAll<HTMLElement>(".sidebar-scroll .sidebar-section-heading")];
  expect(headings.map((heading) => heading.textContent)).toEqual(expect.arrayContaining([expect.stringContaining("Projeler"), expect.stringContaining("Sohbetler")]));
  for (const heading of headings) {
    expect(heading.className).toContain("sticky");
    expect(heading.className).toContain("top-0");
    expect(heading.parentElement!.tagName).toBe("SECTION");
  }
  const { readFileSync } = await import("node:fs");
  const css = readFileSync("src/index.css", "utf8");
  expect(css.match(/\.sidebar-scroll\s*\{([^}]+)\}/)![1]).toMatch(/mask-image: linear-gradient\(to bottom, #000 0,/);
  const headingRule = css.match(/\.sidebar-section-heading\s*\{([^}]+)\}/)![1];
  expect(headingRule).toMatch(/background: transparent/);
  expect(headingRule).not.toMatch(/backdrop-filter/);
  expect(headingRule).not.toMatch(/rgb|#[0-9a-f]{3}|gradient/i);
  expect(css).not.toMatch(/\.sidebar-section-heading::after/);
});

it("keeps the sidebar list scrollable and leaves the scrollbars to the system", async () => {
  mount(<SidebarProjects projects={[]} activeProjectId={null} onNavigate={() => {}} onNewProject={() => {}} />);
  const list = container.querySelector<HTMLElement>(".sidebar-scroll")!;
  expect(list.className).toContain("overflow-y-auto");
  expect(list.hasAttribute("data-scrolling")).toBe(false);
  const { readFileSync } = await import("node:fs");
  const css = readFileSync("src/index.css", "utf8");
  // Only ".no-scrollbar" strips go without one; a styled bar would lose the system's showing and hiding.
  expect(css).not.toMatch(/\*\s*\{\s*scrollbar-width/);
  expect(css).not.toMatch(/scrollbar-color/);
  expect(css).not.toMatch(/::-webkit-scrollbar-thumb/);
  expect(css).not.toMatch(/scrollbar-width: (thin|auto)/);
});

describe("local project photos", () => {
  const image = "data:image/webp;base64,aGVsbG8=";
  afterEach(() => localStorage.removeItem("amadeus.v2.projectPhoto:7"));
  it("shows the chosen photo on the project row", async () => {
    const { writeProjectPhoto } = await import("@/lib/project-photo");
    writeProjectPhoto(7, image);
    mount(<SidebarProjects projects={[project()]} activeProjectId={7} onNavigate={vi.fn()} onNewProject={vi.fn()} />);
    expect(container.querySelector('img[src="' + image + '"]')).not.toBeNull();
  });
  it("leaves the stored photo unchanged when settings are canceled", async () => {
    const { writeProjectPhoto, readProjectPhoto } = await import("@/lib/project-photo");
    writeProjectPhoto(7, image); const changed = vi.fn();
    mount(<ChatProjectSettingsDialog project={project()} open onOpenChange={changed} onSaved={vi.fn()} />);
    click(document.querySelector('[aria-label="Proje fotoğrafını kaldır"]'));
    click(Array.from(document.querySelectorAll("button")).find((button) => button.textContent?.trim() === "Vazgeç") ?? null);
    expect(readProjectPhoto(7)).toBe(image); expect(changed).toHaveBeenCalledWith(false); expect(mocks.apiJson).not.toHaveBeenCalled();
  });
  it("persists a removed photo only after the project settings are saved", async () => {
    const { writeProjectPhoto, readProjectPhoto } = await import("@/lib/project-photo");
    writeProjectPhoto(7, image); const saved = vi.fn(); mocks.apiJson.mockResolvedValue(project());
    mount(<ChatProjectSettingsDialog project={project()} open onOpenChange={vi.fn()} onSaved={saved} />);
    click(document.querySelector('[aria-label="Proje fotoğrafını kaldır"]'));
    expect(readProjectPhoto(7)).toBe(image);
    await act(async () => { click(Array.from(document.querySelectorAll("button")).find((button) => button.textContent?.trim() === "Kaydet") ?? null); await Promise.resolve(); });
    expect(readProjectPhoto(7)).toBeNull(); expect(saved).toHaveBeenCalledOnce();
  });
});

it("renders the saved provider for project and unassigned chats without inferring from the model", () => {
 const projectChat = { ...session, brand: "codex", model: "claude-sonnet" };
 const freeChat = { ...session, id: 90, title: "Unassigned chat", chat_project_id: null, brand: "openrouter", model: "gpt-model" };
 const unknownChat = { ...session, id: 91, title: "Unknown provider chat", chat_project_id: null, brand: "unrecognized", model: "claude-model" };
 const repos = sidebarReposForSessions([{ key: "no-project", name: "Chats", threads: [freeChat, unknownChat].map((chat) => ({ id: chat.id, title: chat.title, updatedAt: chat.created_at, hasBranches: false })) }], [projectChat, freeChat, unknownChat]);
 mount(<SidebarProjects projects={[project()]} repos={repos} sessions={[projectChat, freeChat, unknownChat]} activeProjectId={null} onNavigate={() => {}} onNewProject={() => {}} />);
 expect(container.querySelector(`button[aria-label="${projectChat.title}"] [data-chat-brand]`)?.getAttribute("data-chat-brand")).toBe("codex");
 expect(container.querySelector('button[aria-label="Unassigned chat"] [data-chat-brand]')?.getAttribute("data-chat-brand")).toBe("openrouter");
 expect(container.querySelector('button[aria-label="Unknown provider chat"] [data-chat-brand]')?.getAttribute("data-chat-brand")).toBe("unknown");
});
