import { writeWorkspaceDraft } from "@/lib/chat-workspace";
import * as composerTransfers from "@/lib/composer-transfer";
import * as chatWindows from "@/lib/chat-window-client";
import * as attachmentScopes from "@/hooks/use-attachments";
import { act, useEffect, StrictMode } from "react";
import { createRoot } from "react-dom/client";
import App from "@/App";
const mocks = vi.hoisted(() => ({ chatMount: vi.fn(), chatUnmount: vi.fn(), confirm: vi.fn(), customize: vi.fn(), terminalPanel: vi.fn(), terminalUnmount: vi.fn(), chat: vi.fn(), sidebar: vi.fn(), chatProjects: [] as any[], reload: vi.fn(), auth: { user: { id: "viewer-fixture", name: "Sen" } } }));
vi.mock("@tauri-apps/api/core", () => ({ invoke: vi.fn().mockResolvedValue(undefined) }));
vi.mock("@/components/app/auth-boundary", () => ({ useDesktopAuth: () => mocks.auth }));
vi.mock("@/components/app/terminal-panel", () => ({ TERMINAL_MIN_WIDTH: 320, TerminalPanel: (props: any) => { mocks.terminalPanel(props); useEffect(() => () => mocks.terminalUnmount(), []); return <section hidden={!props.open} aria-label="Terminal paneli" />; } }));
vi.mock("@/components/app/app-sidebar", () => ({ AppSidebar: (props: any) => { mocks.sidebar(props); return <aside />; }, sidebarReposForSessions: () => [] }));
vi.mock("@/components/app/confirm-dialog", () => ({ useConfirm: () => mocks.confirm }));
vi.mock("@/components/app/chat-change-stream", () => ({ subscribeToChatChanges: () => () => {} }));
vi.mock("@/components/app/chat-screen", () => ({ ChatScreen: (props: any) => { mocks.chat(props); useEffect(() => { mocks.chatMount(props.sessionId ?? `draft:${props.draftId}`); return () => mocks.chatUnmount(props.sessionId ?? `draft:${props.draftId}`); }, []); return <main aria-label="Sohbet" data-scope={props.sessionId ?? `draft:${props.draftId}`} data-focused={props.paneFocused} data-frozen={props.transferFrozen} />; } }));
vi.mock("@/components/app/search-dialog", () => ({ SearchDialog: () => null, useSearchShortcut: () => {} }));
vi.mock("@/components/app/chat-projects", () => ({
  ChatProjectSessionLink: () => null, ChatProjectPage: () => null, CreateChatProjectDialog: () => null, AddRepoPage: () => null,
  useChatProjects: () => ({ chatProjects: mocks.chatProjects, reloadChatProjects: mocks.reload, removeMissingChatProject: mocks.reload }),
}));
vi.mock("@/components/app/group-chat-screen", () => ({ GroupChatScreen: () => null }));
vi.mock("@/components/app/group-new-screen", () => ({ GroupNewScreen: () => null }));
vi.mock("@/components/app/customize/customize-page", () => ({ CustomizePage: (props: any) => { mocks.customize(props); return <main aria-label="Bot düzenleyici" />; } }));
vi.mock("@/components/app/automations/automations-page", () => ({ AutomationsPage: () => null }));
vi.mock("@/components/app/settings-dialog", () => ({ SettingsDialog: () => null }));
vi.mock("@/hooks/use-sidebar-data", () => ({ useSidebarData: () => ({ repos: [], projects: [], sessions: [], rooms: [], homeDir: "/home/test", status: "ready", reload: mocks.reload, reloadSessions: mocks.reload, serverNames: {}, unreachable: [], unreachableTargets: () => new Set() }) }));
vi.mock("@/hooks/use-gateway-agents", () => ({ useGatewayAgents: () => ({ agents: [], loading: false, error: null, retry: () => {}, refresh: async () => [] }) }));
vi.mock("@/lib/api", () => ({ apiJson: vi.fn().mockResolvedValue({ ids: [] }), apiStream: vi.fn(), updateChatSessionChatProject: vi.fn() }));
vi.mock("@/lib/quick-chat-events", () => ({ listenForQuickChatEvents: vi.fn().mockResolvedValue(() => {}), runQuickChatSettingsHandoff: vi.fn() }));

beforeEach(() => {
  localStorage.clear(); vi.clearAllMocks();
  vi.stubGlobal("ResizeObserver", class { observe() {} disconnect() {} });
});
afterEach(() => vi.unstubAllGlobals());

it("gives the sidebar the current viewer and keeps nothing beneath the main window", async () => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  const container = document.createElement("div"); document.body.append(container); const root = createRoot(container);
  try {
    await act(async () => root.render(<App />));
    expect(container.querySelector('main[aria-label="Sohbet"]')).not.toBeNull();
    expect(container.querySelector("footer")).toBeNull();
    expect(mocks.sidebar.mock.lastCall![0].viewerKey).toBe(mocks.auth.user.id);
  } finally { await act(async () => root.unmount()); container.remove(); }
}, 5000);

it("toggles the persistent terminal from Ctrl+Backquote and title bar, with chat workdir or home fallback", async () => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  const container = document.createElement("div"); document.body.append(container); const root = createRoot(container);
  try {
    await act(async () => root.render(<App />));
    expect(mocks.terminalPanel.mock.lastCall?.[0]).toMatchObject({ open: false, cwd: "/home/test" });
    await act(async () => window.dispatchEvent(new KeyboardEvent("keydown", { code: "Backquote", key: "`", ctrlKey: true, cancelable: true })));
    expect(mocks.terminalPanel.mock.lastCall?.[0].open).toBe(true);
    await act(async () => mocks.chat.mock.lastCall?.[0].onWorkdirChange("/workspace/selected"));
    expect(mocks.terminalPanel.mock.lastCall?.[0].cwd).toBe("/workspace/selected");
    const terminalToggle = container.querySelector<HTMLButtonElement>('[aria-label="Terminali gizle"]');
    expect(terminalToggle).not.toBeNull();
    await act(async () => terminalToggle!.click());
    expect(mocks.terminalPanel.mock.lastCall?.[0].open).toBe(false);
    await act(async () => mocks.chat.mock.lastCall?.[0].onWorkdirChange(null));
    expect(mocks.terminalPanel.mock.lastCall?.[0].cwd).toBe("/home/test");
    mocks.chatProjects = [{ id: 3, repo: { repo_path: "/workspace/linked" } }];
    await act(async () => mocks.chat.mock.lastCall?.[0].onChatProjectChange(null, 0, 3));
    expect(mocks.terminalPanel.mock.lastCall?.[0].cwd).toBe("/workspace/linked");
    await act(async () => mocks.chat.mock.lastCall?.[0].onWorkdirChange("/workspace/selected"));
    await act(async () => mocks.sidebar.mock.lastCall?.[0].onNavigate({ page: "automations" }));
    expect(mocks.terminalPanel.mock.lastCall?.[0].cwd).toBe("/home/test");
    expect(container.querySelector('[aria-label="Terminali göster"]')).not.toBeNull();
    expect(mocks.terminalUnmount).not.toHaveBeenCalled();
  } finally { await act(async () => root.unmount()); container.remove(); mocks.chatProjects = []; }
}, 5000);

it("places the terminal toggle immediately left of PanelRight and opens a full-height right column", async () => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  const container = document.createElement("div"); document.body.append(container); const root = createRoot(container);
  try {
    await act(async () => root.render(<App />));
    const toggle = container.querySelector<HTMLButtonElement>('[aria-label="Terminali göster"]');
    const rightToggle = container.querySelector<HTMLButtonElement>('[aria-label="Sağ paneli gizle"]');
    expect(toggle).not.toBeNull();
    expect(toggle!.nextElementSibling).toBe(rightToggle);
    expect(toggle!.getAttribute("aria-pressed")).toBe("false");
    expect(toggle!.title).toContain("Ctrl+`");
    const glyph = toggle!.querySelector("svg.icon-terminal")!;
    expect(glyph).not.toBeNull();
    expect(glyph.getAttribute("width")).toBe("14");
    expect(glyph.getAttribute("aria-hidden")).toBe("true");
    expect(toggle!.querySelector("rect")).toBeNull();
    await act(async () => toggle!.click());
    expect(toggle!.getAttribute("aria-pressed")).toBe("true");
    expect(toggle!.classList.contains("bg-accent")).toBe(true);
    expect(toggle!.classList.contains("rounded-sm")).toBe(true);
    expect(toggle!.hasAttribute("data-tauri-drag-region")).toBe(false);
    const terminal = container.querySelector<HTMLElement>('[aria-label="Terminal paneli"]')!;
    const row = terminal.parentElement!;
    expect(row.classList.contains("flex-row")).toBe(true);
    expect(row.previousElementSibling?.hasAttribute("data-tauri-drag-region")).toBe(true);
    expect(row.firstElementChild?.contains(container.querySelector('main[aria-label="Sohbet"]'))).toBe(true);
    await act(async () => rightToggle!.click());
    expect(mocks.chat.mock.lastCall?.[0].rightPanelOpen).toBe(false);
    expect(mocks.terminalPanel.mock.lastCall?.[0].open).toBe(true);
  } finally { await act(async () => root.unmount()); container.remove(); }
}, 3000);

it.each([
  { page: "customize", tab: "skills" },
  { page: "customize", tab: "agents", editor: { mode: "create" } },
  { page: "automations", automationId: "new" },
  { page: "group-new" },
  { page: "add-repo" },
] as const)("keeps the title-bar terminal reachable on $page, including editors", async (route) => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  const container = document.createElement("div"); document.body.append(container); const root = createRoot(container);
  try {
    await act(async () => root.render(<App />));
    await act(async () => mocks.sidebar.mock.lastCall?.[0].onNavigate(route));
    const toggle = container.querySelector<HTMLButtonElement>('[aria-label="Terminali göster"]');
    expect(toggle).not.toBeNull();
    await act(async () => toggle!.click());
    expect(mocks.terminalPanel.mock.lastCall?.[0].open).toBe(true);
    expect(mocks.terminalUnmount).not.toHaveBeenCalled();
  } finally { await act(async () => root.unmount()); container.remove(); }
}, 3000);

it("toggles the sidebar and starts a new chat from the default shortcuts, the same way the sidebar does", async () => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  const container = document.createElement("div"); document.body.append(container); const root = createRoot(container);
  const press = (key: string, code: string) => act(async () => { window.dispatchEvent(new KeyboardEvent("keydown", { key, code, metaKey: true, cancelable: true })); });
  try {
    await act(async () => root.render(<App />));
    expect(container.querySelector("aside")).not.toBeNull();
    await press("b", "KeyB");
    await vi.waitFor(() => expect(container.querySelector("aside")).toBeNull());
    expect(container.querySelector('[aria-label="Kenar çubuğunu aç"]')).not.toBeNull();
    await press("b", "KeyB");
    expect(container.querySelector("aside")).not.toBeNull();

    const draftBefore = mocks.chat.mock.lastCall?.[0].draftId;
    await press("n", "KeyN");
    const draftAfterShortcut = mocks.chat.mock.lastCall?.[0].draftId;
    expect(draftAfterShortcut).toBeGreaterThan(draftBefore);
    await act(async () => mocks.sidebar.mock.lastCall?.[0].onNavigate({ page: "chat", sessionId: null }));
    expect(mocks.chat.mock.lastCall?.[0].draftId).toBe(draftAfterShortcut + 1);
  } finally { await act(async () => root.unmount()); container.remove(); }
}, 5000);

it("keeps project drafts in distinct tabs and promotes a background draft without changing the active chat", async () => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  const container = document.createElement("div"); document.body.append(container); const root = createRoot(container);
  try {
    await act(async () => root.render(<App />));
    const first = mocks.chat.mock.lastCall![0];
    await act(async () => first.onChatProjectChange(null, first.draftId, 9));
    await act(async () => container.querySelector<HTMLButtonElement>('[aria-label="Yeni sohbet sekmesi"]')!.click());
    const secondId = mocks.chat.mock.lastCall![0].draftId;
    expect(secondId).not.toBe(first.draftId);
    expect(mocks.chat.mock.lastCall![0].chatProjectId).toBeUndefined();
    expect(container.querySelectorAll('[role="tab"]')).toHaveLength(2);
    await act(async () => first.onSessionCreated({ id: 4242 }, { sessionId: null, draftId: first.draftId }));
    expect(mocks.chat.mock.lastCall![0].draftId).toBe(secondId);
    expect(mocks.chat.mock.lastCall![0].sessionId).toBeNull();
    expect(container.querySelectorAll('[role="tab"]')).toHaveLength(2);
    await act(async () => (container.querySelectorAll('[role="tab"]')[0] as HTMLButtonElement).click());
    expect(mocks.chat.mock.lastCall![0].sessionId).toBe(4242);
    await act(async () => mocks.sidebar.mock.lastCall![0].onBack());
    expect(mocks.chat.mock.lastCall![0].draftId).toBe(secondId);
    expect(container.querySelectorAll('[role="tab"]')).toHaveLength(2);
    await act(async () => (container.querySelectorAll('[title="Sekmeyi kapat"]')[0] as HTMLButtonElement).click());
    expect(mocks.chat.mock.lastCall![0].draftId).toBe(secondId);
    expect(container.querySelectorAll('[role="tab"]')).toHaveLength(1);
  } finally { await act(async () => root.unmount()); container.remove(); }
}, 5000);

it("restores a new tab's own project after visiting another draft", async () => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  const container = document.createElement("div"); document.body.append(container); const root = createRoot(container);
  try {
    await act(async () => root.render(<App />));
    await act(async () => mocks.chat.mock.lastCall![0].onChatProjectChange(null, 0, 9));
    await act(async () => container.querySelector<HTMLButtonElement>('[aria-label="Yeni sohbet sekmesi"]')!.click());
    await act(async () => (container.querySelectorAll('[role="tab"]')[0] as HTMLButtonElement).click());
    expect(mocks.chat.mock.lastCall![0].chatProjectId).toBe(9);
    expect(mocks.chat.mock.lastCall![0].draftId).toBe(0);
  } finally { await act(async () => root.unmount()); container.remove(); }
}, 5000);

it("does not release the active attachment scope during StrictMode replay", async () => {
 globalThis.IS_REACT_ACT_ENVIRONMENT = true;
 const release = vi.spyOn(attachmentScopes, "releaseAllAttachmentsScopes");
 const container = document.createElement("div"); document.body.append(container); const root = createRoot(container);
 try {
  await act(async () => root.render(<StrictMode><App /></StrictMode>));
  expect(release).not.toHaveBeenCalled();
  await act(async () => root.unmount());
  expect(release).toHaveBeenCalledOnce();
 } finally { container.remove(); release.mockRestore(); }
}, 5000);

it("guards the titlebar new-tab action when an agent editor has unsaved changes", async () => {
 globalThis.IS_REACT_ACT_ENVIRONMENT = true;
 const container = document.createElement("div"); document.body.append(container); const root = createRoot(container);
 try {
  await act(async () => root.render(<App />));
  await act(async () => mocks.sidebar.mock.lastCall![0].onNavigate({ page: "customize", tab: "agents", editor: { mode: "create" } }));
  await act(async () => mocks.customize.mock.lastCall![0].onAgentDirtyChange(true));
  mocks.confirm.mockResolvedValue(false);
  await act(async () => container.querySelector<HTMLButtonElement>('[aria-label="Yeni sohbet sekmesi"]')!.click());
  expect(mocks.confirm).toHaveBeenCalledOnce();
  expect(container.querySelector('[aria-label="Bot düzenleyici"]')).not.toBeNull();
  expect(container.querySelectorAll('[role="tab"]')).toHaveLength(1);
  mocks.confirm.mockResolvedValue(true);
  await act(async () => container.querySelector<HTMLButtonElement>('[aria-label="Yeni sohbet sekmesi"]')!.click());
  expect(container.querySelector('[aria-label="Sohbet"]')).not.toBeNull();
  expect(container.querySelectorAll('[role="tab"]')).toHaveLength(2);
 } finally { await act(async () => root.unmount()); container.remove(); }
}, 5000);

it("splits into two unique panes without remounting the moved chat and changes focus without losing either pane", async () => {
 globalThis.IS_REACT_ACT_ENVIRONMENT = true;
 const container = document.createElement("div"); document.body.append(container); const root = createRoot(container);
 try {
  await act(async () => root.render(<App />));
  await act(async () => container.querySelector<HTMLButtonElement>('[aria-label="Yeni sohbet sekmesi"]')!.click());
  await act(async () => (container.querySelectorAll('[role="tab"]')[0] as HTMLElement).click());
  const mounts = mocks.chatMount.mock.calls.filter(([key]) => key === "draft:0").length;
  await act(async () => container.querySelector<HTMLButtonElement>('[aria-label="Sohbeti sağ panele böl"]')!.click());
  expect(container.querySelectorAll(".workspace-chat-frame")).toHaveLength(2);
  expect(container.querySelectorAll('[data-scope="draft:0"]')).toHaveLength(1);
  expect(mocks.chatMount.mock.calls.filter(([key]) => key === "draft:0")).toHaveLength(mounts);
  const panes = container.querySelectorAll<HTMLElement>(".workspace-chat-frame");
  await act(async () => panes[0].dispatchEvent(new Event("pointerdown", { bubbles: true })));
  expect(panes[0].getAttribute("data-pane-focused")).toBe("true");
  expect(panes[1].getAttribute("data-pane-focused")).toBe("false");
  expect(container.querySelectorAll('[aria-label="Sohbet"]')).toHaveLength(2);
  await act(async () => container.querySelector<HTMLButtonElement>('[aria-label="Panelleri birleştir"]')!.click());
  expect(container.querySelectorAll(".workspace-chat-frame")).toHaveLength(1);
  expect(container.querySelectorAll('[role="tab"]')).toHaveLength(2);
 } finally { await act(async () => root.unmount()); container.remove(); }
}, 5000);

it("keeps the source tab during queued detach and removes it only after the child ACK", async () => {
 globalThis.IS_REACT_ACT_ENVIRONMENT = true;
 let transition: (event: any) => void = () => {};
 const focus = vi.spyOn(chatWindows, "focusChatWindowScope").mockResolvedValue(false);
 const listen = vi.spyOn(chatWindows, "onChatWindowTransition").mockImplementation(async (handler) => { transition = handler; return () => {}; });
 let resolveRequest!: (event: { kind: "queued"; scopeKey: string }) => void;
 const request = vi.spyOn(chatWindows, "requestChatWindowDetach").mockImplementation(() => new Promise((resolve) => { resolveRequest = resolve; }));
 const prepare = vi.spyOn(chatWindows, "prepareChatWindowDetach").mockResolvedValue({ kind: "openChild", label: "chat-test" });
 const rollback = vi.spyOn(chatWindows, "rollbackChatWindowDetach").mockResolvedValue(false);
 const snapshot = vi.spyOn(chatWindows, "readChatWindowSnapshot").mockReturnValue({ version: 1, scopeKey: "session:101", scopeRevision: 1, route: { page: "chat", sessionId: 101 }, composer: { text: "Preserved draft", skillIds: [], projectId: null, target: null, env: "local", approvalMode: "ask", planMode: false }, attachments: [] });
 Object.defineProperty(window, "__TAURI_INTERNALS__", { value: {}, configurable: true });
 const container = document.createElement("div"); document.body.append(container); const root = createRoot(container);
 try {
  await act(async () => root.render(<App />));
  await act(async () => mocks.sidebar.mock.lastCall![0].onNavigate({ page: "chat", sessionId: 101 }));
  await act(async () => container.querySelector<HTMLButtonElement>('[aria-label="Sohbeti ayrı pencerede aç"]')!.click());
  expect(request).toHaveBeenCalledWith("session:101");
  const initialRelease = vi.spyOn(attachmentScopes, "releaseAttachmentsScope");
  const initialTab = container.querySelector('[role="tab"][aria-selected="true"]')!.parentElement!;
  await act(async () => initialTab.querySelector<HTMLButtonElement>(".workspace-tabs__close")!.click());
  expect(initialRelease).not.toHaveBeenCalled();
  expect(container.querySelector('[data-scope="101"]')).not.toBeNull();
  initialRelease.mockRestore();
  await act(async () => resolveRequest({ kind: "queued", scopeKey: "session:101" }));
  expect(container.querySelector('[data-scope="101"]')).not.toBeNull();
  expect(container.textContent).toContain("Tur tamamlanınca");
  expect(prepare).not.toHaveBeenCalled();
  await act(async () => transition({ kind: "freezeSnapshot", scopeKey: "session:101" }));
  expect(prepare).toHaveBeenCalledOnce();
  expect(container.querySelector('[data-scope="101"]')).not.toBeNull();
  const transferId = prepare.mock.calls[0][1];
  const release = vi.spyOn(attachmentScopes, "releaseAttachmentsScope");
  const sourceTab = container.querySelector('[role="tab"][aria-selected="true"]')!.parentElement!;
  await act(async () => sourceTab.querySelector<HTMLButtonElement>(".workspace-tabs__close")!.click());
  expect(container.querySelector('[data-scope="101"]')).not.toBeNull();
  expect(release).not.toHaveBeenCalled();
  release.mockRestore();
  await act(async () => container.querySelector<HTMLButtonElement>(".workspace-transfer-notice button")!.click());
  expect(rollback).toHaveBeenCalledWith("session:101");
  expect(container.querySelector('[data-scope="101"]')?.getAttribute("data-frozen")).toBe("true");
  await act(async () => transition({ kind: "committed", scopeKey: "session:101", transferId, child: "chat-test", epoch: 2 }));
  expect(container.querySelector('[data-scope="101"]')).toBeNull();
  expect(container.querySelectorAll('[role="tab"]')).toHaveLength(1);
 } finally {
  await act(async () => root.unmount()); container.remove(); delete (window as any).__TAURI_INTERNALS__;
  focus.mockRestore(); listen.mockRestore(); request.mockRestore(); prepare.mockRestore(); rollback.mockRestore(); snapshot.mockRestore();
 }
}, 5000);

it("preserves the visible composer DOM and component identity when its first turn creates a session", async () => {
 globalThis.IS_REACT_ACT_ENVIRONMENT = true;
 const container = document.createElement("div"); document.body.append(container); const root = createRoot(container);
 try {
  await act(async () => root.render(<App />));
  const first = mocks.chat.mock.lastCall![0];
  const composer = container.querySelector('[data-scope="draft:0"]')!;
  const pendingText = document.createElement("textarea"); pendingText.value = "Next unsent message"; composer.append(pendingText);
  const mounts = mocks.chatMount.mock.calls.length;
  await act(async () => first.onSessionCreated({ id: 4243 }, { sessionId: null, draftId: 0 }));
  expect(container.querySelector('[data-scope="4243"]')).toBe(composer);
  expect(pendingText.isConnected).toBe(true); expect(pendingText.value).toBe("Next unsent message");
  expect(mocks.chatMount.mock.calls).toHaveLength(mounts);
  expect(mocks.chatUnmount).not.toHaveBeenCalled();
 } finally { await act(async () => root.unmount()); container.remove(); }
});

it("keeps a returned seed unacknowledged on restore failure and retries with its original epoch", async () => {
 globalThis.IS_REACT_ACT_ENVIRONMENT = true;
 let transition: (event: any) => void = () => {};
 const listen = vi.spyOn(chatWindows, "onChatWindowTransition").mockImplementation(async (handler) => { transition = handler; return () => {}; });
 const claim = vi.spyOn(chatWindows, "claimReturnedChatWindowSeed").mockResolvedValue({ version: 1, scopeKey: "session:702", scopeRevision: 22, route: { page: "chat", sessionId: 702 }, composer: { text: "Child unsent message", skillIds: [], projectId: null, target: null, env: "local", approvalMode: "ask", planMode: false }, attachments: [] });
 const ack = vi.spyOn(chatWindows, "acknowledgeReturnedChatWindowSeed").mockResolvedValue(undefined);
 const restore = vi.spyOn(composerTransfers, "restoreComposerTransferSeed").mockImplementationOnce(() => { throw new Error("composer_transfer_scope_busy"); });
 const container = document.createElement("div"); document.body.append(container); const root = createRoot(container);
 try {
  await act(async () => root.render(<App />));
  await act(async () => transition({ kind: "returnedToMain", scopeKey: "session:702", epoch: 17 }));
  expect(ack).not.toHaveBeenCalled();
  expect(claim).toHaveBeenCalledWith("session:702", 17);
  await act(async () => mocks.sidebar.mock.lastCall![0].onNavigate({ page: "chat", sessionId: 703 }));
  const retry = Array.from(container.querySelectorAll<HTMLButtonElement>("button")).find((button) => button.textContent === "Geri almayı tekrar dene");
  expect(retry).toBeDefined();
  await act(async () => retry!.click());
  expect(claim).toHaveBeenCalledTimes(2); expect(restore).toHaveBeenCalledTimes(2);
  expect(ack).toHaveBeenCalledOnce(); expect(ack).toHaveBeenCalledWith("session:702", 17);
  expect(container.querySelector('[data-scope="702"]')).not.toBeNull();
  expect(container.textContent).not.toContain("Geri almayı tekrar dene");
 } finally { await act(async () => root.unmount()); container.remove(); listen.mockRestore(); claim.mockRestore(); ack.mockRestore(); restore.mockRestore(); }
});

it("waits for managed session creation before applying its main-owner native promotion", async () => {
 globalThis.IS_REACT_ACT_ENVIRONMENT = true;
 let transition: (event: any) => void = () => {};
 const listen = vi.spyOn(chatWindows, "onChatWindowTransition").mockImplementation(async (handler) => { transition = handler; return () => {}; });
 const container = document.createElement("div"); document.body.append(container); const root = createRoot(container);
 try {
  await act(async () => root.render(<App />));
  const first = mocks.chat.mock.lastCall![0];
  const frame = container.querySelector('[data-scope="draft:0"]');
  await act(async () => transition({ kind: "promoted", from: "draft:0", to: "session:811", child: "main", epoch: 4 }));
  expect(container.querySelector('[data-scope="draft:0"]')).toBe(frame);
  expect(mocks.chat.mock.lastCall![0].sessionId).toBeNull();
  await act(async () => first.onSessionCreated({ id: 811 }, { sessionId: null, draftId: 0 }));
  expect(container.querySelector('[data-scope="811"]')).toBe(frame);
  expect(mocks.chatMount).toHaveBeenCalledOnce(); expect(mocks.chatUnmount).not.toHaveBeenCalled();
 } finally { await act(async () => root.unmount()); container.remove(); listen.mockRestore(); }
});

it("shows a decorative split target without directional instruction text", async () => {
 globalThis.IS_REACT_ACT_ENVIRONMENT = true;
 const container = document.createElement("div"); document.body.append(container); const root = createRoot(container);
 try {
  await act(async () => root.render(<App />));
  const drag = new Event("dragstart", { bubbles: true });
  Object.defineProperty(drag, "dataTransfer", { value: { setData: vi.fn(), effectAllowed: "move" } });
  await act(async () => container.querySelector('.workspace-tabs__item')!.dispatchEvent(drag));
  const hint = container.querySelector('.workspace-split-hint');
  expect(hint).not.toBeNull(); expect(hint?.textContent).toBe(""); expect(hint?.getAttribute("aria-hidden")).toBe("true");
 } finally { await act(async () => root.unmount()); container.remove(); }
});

it("Konuş opens a new chat tab with that bot as its own target and the text prefilled, without touching the remembered target", async () => {
 globalThis.IS_REACT_ACT_ENVIRONMENT = true;
 const { readWorkspaceDraft } = await import("@/lib/chat-workspace");
 const container = document.createElement("div"); document.body.append(container); const root = createRoot(container);
 try {
  await act(async () => root.render(<App />));
  await act(async () => mocks.sidebar.mock.lastCall![0].onNavigate({ page: "customize", tab: "agents" }));
  await act(async () => mocks.customize.mock.lastCall![0].onTalk("coder", "Şu hatayı bul."));
  const first = mocks.chat.mock.lastCall![0];
  expect(first.sessionId).toBeNull();
  expect(readWorkspaceDraft(`draft:${first.draftId}`)).toMatchObject({ text: "Şu hatayı bul.", target: { kind: "agent", agentId: "coder" } });
  expect(localStorage.getItem("amadeus:chat-target")).toBeNull();
  expect(container.querySelector('[aria-label="Sohbet"]')).not.toBeNull();
  expect(container.querySelectorAll('[role="tab"]')).toHaveLength(2);
  // A second bot gets its own draft in its own tab; the first keeps its target.
  await act(async () => mocks.sidebar.mock.lastCall![0].onNavigate({ page: "customize", tab: "agents" }));
  await act(async () => mocks.customize.mock.lastCall![0].onTalk("qa"));
  const second = mocks.chat.mock.lastCall![0];
  expect(second.draftId).not.toBe(first.draftId);
  expect(readWorkspaceDraft(`draft:${second.draftId}`)).toMatchObject({ text: "", target: { kind: "agent", agentId: "qa" } });
  expect(readWorkspaceDraft(`draft:${first.draftId}`)).toMatchObject({ target: { agentId: "coder" } });
  expect(container.querySelectorAll('[role="tab"]')).toHaveLength(3);
  expect(mocks.confirm).not.toHaveBeenCalled();
 } finally { await act(async () => root.unmount()); container.remove(); }
}, 5000);

it("moves between a bot's list, profile and editor and back, asking only when a dirty editor is left from outside", async () => {
 globalThis.IS_REACT_ACT_ENVIRONMENT = true;
 const container = document.createElement("div"); document.body.append(container); const root = createRoot(container);
 const props = () => mocks.customize.mock.lastCall![0];
 try {
  await act(async () => root.render(<App />));
  await act(async () => mocks.sidebar.mock.lastCall![0].onNavigate({ page: "customize", tab: "agents" }));
  expect(props().editor).toBeUndefined();
  await act(async () => props().onAgentRoute({ mode: "profile", id: "coder" }));
  expect(props().editor).toEqual({ mode: "profile", id: "coder" });
  await act(async () => props().onAgentRoute({ mode: "edit", id: "coder", from: "profile" }));
  expect(props().editor).toEqual({ mode: "edit", id: "coder", from: "profile" });
  await act(async () => props().onAgentLeave(undefined));
  expect(props().editor).toEqual({ mode: "profile", id: "coder" });
  await act(async () => props().onAgentRoute({ mode: "edit", id: "coder", from: "profile" }));
  await act(async () => props().onAgentLeave({ saved: true, id: "coder" }));
  expect(props().editor).toEqual({ mode: "profile", id: "coder" });
  await act(async () => props().onAgentLeave({ toList: true }));
  expect(props().editor).toBeUndefined();
  // A new bot ends on its profile, in place of the form.
  await act(async () => props().onAgentRoute({ mode: "create", template: "sales" }));
  await act(async () => props().onAgentLeave({ saved: true, id: "satis-elemani" }));
  expect(props().editor).toEqual({ mode: "profile", id: "satis-elemani" });
  expect(mocks.confirm).not.toHaveBeenCalled();
  // The profile never asks, a dirty editor asks before it is left for the profile of another bot.
  await act(async () => props().onAgentRoute({ mode: "edit", id: "satis-elemani", from: "profile" }));
  await act(async () => props().onAgentDirtyChange(true));
  mocks.confirm.mockResolvedValue(false);
  await act(async () => props().onAgentRoute({ mode: "profile", id: "coder" }));
  expect(mocks.confirm).toHaveBeenCalledOnce();
  expect(props().editor).toEqual({ mode: "edit", id: "satis-elemani", from: "profile" });
 } finally { await act(async () => root.unmount()); container.remove(); }
}, 5000);

it("closes the unused start tab when another chat opens, and keeps one with text or one only looked away from", async () => {
 globalThis.IS_REACT_ACT_ENVIRONMENT = true;
 const container = document.createElement("div"); document.body.append(container); const root = createRoot(container);
 const tabs = () => container.querySelectorAll('[role="tab"]').length;
 const go = (route: object) => act(async () => mocks.sidebar.mock.lastCall![0].onNavigate(route));
 const leave = (text: string) => writeWorkspaceDraft(`draft:${mocks.chat.mock.lastCall![0].draftId}`, { text, skillIds: [], skills: [] });
 try {
  await act(async () => root.render(<App />));
  leave("");
  await go({ page: "chat", sessionId: 71 });
  expect(tabs()).toBe(1);
  expect(mocks.chat.mock.lastCall![0].sessionId).toBe(71);
  await go({ page: "chat", sessionId: null });
  leave("yarım kalan yazı");
  await go({ page: "chat", sessionId: null });
  expect(tabs()).toBe(3);
  leave("  ");
  await act(async () => (container.querySelectorAll('[role="tab"]')[0] as HTMLElement).click());
  expect(tabs()).toBe(3);
  await go({ page: "chat", sessionId: 72 });
  expect(tabs()).toBe(3);
  expect([...container.querySelectorAll('[role="tab"]')].map((tab) => tab.textContent)).toEqual(["Sohbet", "Yeni sohbet", "Sohbet"]);
 } finally { await act(async () => root.unmount()); container.remove(); }
}, 5000);
