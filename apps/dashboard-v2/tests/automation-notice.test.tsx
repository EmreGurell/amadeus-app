// @vitest-environment jsdom
import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { subscribeToChatChanges } from "@/components/app/chat-change-stream";
import { ChatMessages } from "@/components/app/chat-messages";
import { ChatScreen } from "@/components/app/chat-screen";
import { useAutomationNotices } from "@/hooks/use-automation-notices";
import type { AssistantIdentity } from "@/components/app/message-parts";
import { ResultReviewNote } from "@/components/app/result-review-note";
import type { ChatSubagentsResponse } from "@/hooks/use-subagents";
import { useChatSession } from "@/hooks/use-chat-session";
import { alertAutomationNotices } from "@/lib/agent-notice-alerts";
import type { ApprovalMode, ChatSession, RuleRun } from "@/lib/api";
import { automationNoticeWatch, automationRunId, publishResultChat, type ChatTouch } from "@/lib/automation-notices";
import { updateNotificationPreferences } from "@/lib/notification-preferences";
import { fromWire, type WireItem } from "@/lib/transcript";

// H7.3e-3: what a running automation tells the person, in its result chat, before the result is accepted.

const mocks = vi.hoisted(() => ({ apiJson: vi.fn(), notify: vi.fn() }));
vi.mock("@tauri-apps/api/core", () => ({ invoke: vi.fn(async () => null) }));
vi.mock("@tauri-apps/api/event", () => ({ listen: vi.fn(async () => () => {}) }));
vi.mock("@tauri-apps/plugin-opener", () => ({ openUrl: vi.fn() }));
vi.mock("use-stick-to-bottom", () => ({ useStickToBottomContext: () => ({ isAtBottom: true }) }));
vi.mock("@/components/ai-elements/conversation", () => ({
  Conversation: ({ children }: { children: ReactNode }) => <div>{children}</div>,
  ConversationContent: ({ children }: { children: ReactNode }) => <div>{children}</div>,
}));
vi.mock("voice-glow", () => ({ VoiceBeam: ({ children }: { children?: ReactNode }) => <>{children}</> }));vi.mock("@/components/app/workspace-scroll", () => ({ WorkspaceScroll: () => null }));
vi.mock("@/lib/api", async (original) => ({ ...await original<object>(), apiJson: mocks.apiJson, apiStream: vi.fn(),
  apiJsonWithTimeout: async () => [] }));
vi.mock("@/lib/desktop-bridge", async (original) => ({ ...await original<object>(), notifyAgentNotice: mocks.notify }));

const AT = "2026-12-10T09:00:00.000Z";
const empty = { tool: null, output: null, is_error: null, cost_usd: null, input_tokens: null, output_tokens: null };
// The rows as the backend writes them (rules.service.ts: recordNotice, deliverAgentChat).
const notice = (id: string, text: string, { at = AT, name = "Sabah özeti" } = {}): WireItem => ({ ...empty, id: `routine-notice:34:${id}`,
  kind: "user_notice", text, input: { notice_id: id, title: "Durum", at, source: { kind: "automation", id: 7, name } } });
const result: WireItem = { ...empty, id: "routine-result:34", kind: "text", text: "Sonuç metni", input: null };
const chat = (id: number, cli = "routine-result:34"): ChatSession => ({ id, agent_id: null, brand: "claude", model: null, account_id: null,
  effort: null, fast: null, project_id: null, adhoc_workdir: null, cli_session_id: cli, title: "Otomasyon sonucu #34", created_at: AT,
  parent_session_id: null });

let root: Root | undefined;
let container: HTMLDivElement;
async function mount(node: ReactNode) {
  if (!root) {
    container = document.createElement("div");
    document.body.append(container);
    root = createRoot(container);
  }
  await act(async () => root!.render(node));
}
const settle = () => act(async () => { await new Promise((resolve) => setTimeout(resolve)); });
beforeEach(() => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  localStorage.clear();
  mocks.apiJson.mockReset().mockResolvedValue([]);
  mocks.notify.mockReset().mockResolvedValue(true);
  vi.spyOn(console, "warn").mockImplementation(() => {});
});
afterEach(async () => {
  if (root) await act(async () => root!.unmount());
  root = undefined;
  document.body.innerHTML = "";
  vi.restoreAllMocks();
});

describe("the line in the result chat", () => {
  const render = (rows: WireItem[]) => mount(<ChatMessages items={fromWire(rows)} loading={false} sending={false} waiting={false}
    approvalPending={[]} assistant={{ label: "Bot" } as AssistantIdentity} canRetry={false} canEditMessages={false} decideApproval={vi.fn()}
    onRetry={vi.fn()} onForkEdit={vi.fn()} agents={[]} subagentEvents={[]} deliveryLimitReached={false} deliveryDisabled={false}
    subagents={{ room: null, root_agent_id: "", delivered_seq: 0, pending: [], subagents: [] } as unknown as ChatSubagentsResponse}
    onDeliverPending={vi.fn()} onOpenSubagents={vi.fn()} onEditingChange={vi.fn()} />);

  it("says which automation sent it, as one line of plain text", async () => {
    await render([notice("ntc_1", "Yarısı bitti", { name: "**Sabah**\n\u{202E}özeti" })]);
    const line = container.querySelector("[data-user-notice]")!;
    expect(line.querySelector("[data-user-source]")?.textContent).toBe("Otomasyon: **Sabah** özeti");
    expect(line.textContent).toContain("Yarısı bitti");
  });

  it("keeps the order they came in: notices first, the accepted result after them", async () => {
    await render([notice("ntc_1", "Başladı"), notice("ntc_2", "Yarısı bitti"), result]);
    const text = container.textContent!;
    expect(text.indexOf("Başladı")).toBeLessThan(text.indexOf("Yarısı bitti"));
    expect(text.indexOf("Yarısı bitti")).toBeLessThan(text.indexOf("Sonuç metni"));
    expect(container.querySelectorAll("[data-user-notice]")).toHaveLength(2);
  });
});

describe("what counts as a new notice", () => {
  let stored: WireItem[];
  let read: ReturnType<typeof vi.fn<(id: number) => Promise<WireItem[]>>>;
  let news: string[][];
  let watch: ReturnType<typeof automationNoticeWatch>;
  const updated: ChatTouch = { kind: "updated", at: AT };
  beforeEach(() => {
    stored = []; news = [];
    read = vi.fn(async () => stored);
    watch = automationNoticeWatch({ read, onRead: vi.fn(), onNews: (_chat, ids) => { news.push(ids); } });
  });

  it("the first list, and refreshing it, announces and reads nothing", async () => {
    stored = [notice("ntc_1", "Eski")];
    watch.list([chat(5)]);
    watch.list([chat(5)]);
    await settle();
    expect(read).not.toHaveBeenCalled();
    expect(news).toEqual([]);
  });

  it("a chat a notice opened is announced once the list has it", async () => {
    stored = [notice("ntc_1", "Başladı")];
    watch.list([]);
    watch.touch(5, { kind: "created", at: AT });
    await settle();
    expect(read).not.toHaveBeenCalled();
    watch.list([chat(5)]);
    await settle();
    expect(news).toEqual([["ntc_1"]]);
  });

  it("a later notice is announced alone, the accepted result not at all", async () => {
    watch.list([chat(5)]);
    stored = [notice("ntc_1", "Başladı")];
    watch.touch(5, updated);
    await settle();
    stored = [...stored, notice("ntc_2", "Yarısı bitti")];
    watch.touch(5, updated);
    await settle();
    stored = [...stored, result];
    watch.touch(5, updated);
    await settle();
    expect(news).toEqual([["ntc_1"], ["ntc_2"]]);
  });

  it("another change to a chat with notices from before the app started announces nothing", async () => {
    stored = [notice("ntc_1", "Dünkü", { at: "2026-12-09T09:00:00.000Z" })];
    watch.list([chat(5)]);
    watch.touch(5, updated);
    await settle();
    expect(read).toHaveBeenCalledTimes(1);
    expect(news).toEqual([]);
  });

  it("an ordinary chat is never read", async () => {
    watch.list([chat(5, "cli-1")]);
    watch.touch(5, updated);
    await settle();
    expect(read).not.toHaveBeenCalled();
  });

  it("a failed read is tried again with the next list", async () => {
    stored = [notice("ntc_1", "Başladı")];
    read.mockRejectedValueOnce(new Error("kapalı"));
    watch.list([chat(5)]);
    watch.touch(5, updated);
    await settle();
    expect(news).toEqual([]);
    watch.list([chat(5)]);
    await settle();
    expect(news).toEqual([["ntc_1"]]);
  });

  it("the change stream names the chat, the kind of change and when it was", () => {
    let onLine!: (line: string) => void;
    const touched = vi.fn();
    const stop = subscribeToChatChanges((_service, _method, _path, _body, listener) => {
      onLine = listener;
      return { done: new Promise(() => {}), cancel: async () => undefined };
    }, vi.fn(), vi.fn(), touched);
    const change = (kind: string, entity = "5") => {
      onLine("event: change");
      onLine(`data: {"id":9,"collection":"chat_sessions","entity_id":"${entity}","kind":"${kind}","created_at":"${AT}"}`);
    };
    change("created"); change("updated"); change("deleted"); change("updated", "x");
    stop();
    expect(touched.mock.calls).toEqual([[5, { kind: "created", at: AT }], [5, { kind: "updated", at: AT }]]);
  });
});

describe("the system notification", () => {
  it("has a fixed text, never the rule's name or the notice, and comes once for an id", () => {
    vi.spyOn(document, "hasFocus").mockReturnValue(false);
    alertAutomationNotices(["ntc_a1"], "Otomasyon sonucu #34", 5);
    alertAutomationNotices(["ntc_a1"], "Otomasyon sonucu #34", 5);
    expect(mocks.notify.mock.calls).toEqual([["ntc_a1", "Otomasyon sonucu #34", "Bir otomasyon haber verdi", 5]]);
  });

  it("is one for notices read together", () => {
    vi.spyOn(document, "hasFocus").mockReturnValue(false);
    alertAutomationNotices(["ntc_b1", "ntc_b2"], "Sohbet");
    alertAutomationNotices(["ntc_b1"], "Sohbet");
    expect(mocks.notify.mock.calls.map(([id]) => id)).toEqual(["ntc_b2"]);
  });

  it("stays away while the window is in front or the preference is off, also afterwards", () => {
    const focus = vi.spyOn(document, "hasFocus").mockReturnValue(true);
    alertAutomationNotices(["ntc_c1"], "Sohbet");
    focus.mockReturnValue(false);
    updateNotificationPreferences({ agentNotice: false });
    alertAutomationNotices(["ntc_c2"], "Sohbet");
    updateNotificationPreferences({ agentNotice: true });
    alertAutomationNotices(["ntc_c1", "ntc_c2"], "Sohbet");
    expect(mocks.notify).not.toHaveBeenCalled();
    alertAutomationNotices(["ntc_c3"], "Sohbet");
    expect(mocks.notify).toHaveBeenCalledTimes(1);
  });
});

it("an open result chat shows what was added to it", async () => {
  const approvalModeRef: { current: ApprovalMode } = { current: "ask" };
  const sessions = [chat(5)];
  let state: ReturnType<typeof useChatSession> | undefined;
  function Harness() {
    state = useChatSession({ approvalModeRef, sessionId: 5, draftId: 1, sessions, projects: [], onSessionCreated: vi.fn(), onSessionsChanged: vi.fn() });
    return null;
  }
  mocks.apiJson.mockImplementation(async (_service: string, _method: string, path: string) => path === "/chat/sessions/5/messages" ? [notice("ntc_1", "Başladı")] : []);
  await mount(<Harness />);
  await settle(); await settle();
  expect(state!.items.map((item) => item.text)).toEqual(["Başladı"]);
  act(() => publishResultChat(6, [result]));
  expect(state!.items).toHaveLength(1);
  act(() => publishResultChat(5, [notice("ntc_1", "Başladı"), result]));
  expect(state!.items.map((item) => item.text)).toEqual(["Başladı", "Sonuç metni"]);
  // An answer older than what is on screen does not take anything back.
  act(() => publishResultChat(5, [notice("ntc_1", "Başladı")]));
  expect(state!.items).toHaveLength(2);
});

// The change event, the open chat, the note and the notification together, as App connects them.
it("a notice and then the result arrive in the open result chat", async () => {
  vi.stubGlobal("matchMedia", (query: string) => ({ matches: false, media: query, addEventListener() {}, removeEventListener() {} }));
  vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
  vi.spyOn(document, "hasFocus").mockReturnValue(false);
  let rows = [notice("ntc_d1", "Başladı")];
  mocks.apiJson.mockImplementation(async (_service: string, _method: string, path: string) => path === "/chat/sessions/5/messages" ? rows
    : path.startsWith("/rules/7/runs?") ? { items: [{ id: 34, rule_id: 7, task_id: 81, outcome: "created", detail: null, task_status: "running" }] } : []);
  const noop = vi.fn();
  const sessions = [chat(5)];
  let touch!: ReturnType<typeof useAutomationNotices>;
  function Harness() {
    touch = useAutomationNotices(sessions);
    return <ChatScreen sessionId={5} draftId={1} sessions={sessions} projects={[]} onSessionCreated={noop}
      onTranscriptAttachmentIdsChanged={noop} onSessionsChanged={noop} onForkEdit={noop} onForkBranch={noop} onForkAutoSendStarted={() => false}
      openSettings={noop} rightPanelOpen={false} onOpenRightPanel={noop} onOpenCustomize={noop} onOpenReview={noop} />;
  }
  const start = () => [...container.querySelectorAll("button")].find((button) => button.textContent === "Bu sonuçla sohbet başlat")!;
  await mount(<Harness />);
  await vi.waitFor(() => expect(container.textContent).toContain("Otomasyon sürüyor, sonuç henüz yok"));
  expect(container.querySelector("[data-user-notice]")?.textContent).toContain("Otomasyon: Sabah özeti");
  expect(start().disabled).toBe(true);
  expect(mocks.notify).not.toHaveBeenCalled();

  const now = new Date().toISOString();
  rows = [...rows, notice("ntc_d2", "Yarısı bitti", { at: now })];
  act(() => touch(5, { kind: "updated", at: now }));
  await vi.waitFor(() => expect(container.querySelectorAll("[data-user-notice]")).toHaveLength(2));
  expect(mocks.notify.mock.calls).toEqual([["ntc_d2", "Otomasyon sonucu #34", "Bir otomasyon haber verdi", 5]]);

  rows = [...rows, result];
  act(() => touch(5, { kind: "updated", at: now }));
  await vi.waitFor(() => expect(container.textContent).toContain("Sonuç metni"));
  expect(container.textContent).not.toContain("sonuç henüz yok");
  expect(start().disabled).toBe(false);
  expect(mocks.notify).toHaveBeenCalledTimes(1);
  vi.unstubAllGlobals();
});

describe("the note that the result is not here yet", () => {
  const REVIEW = "verification_pending: Sonuç bağımsız inceleme bekliyor";
  const run = (fields: Partial<RuleRun>): RuleRun => ({ id: 34, rule_id: 7, fired_at: AT, origin: "schedule", event_name: null, task_id: 81,
    outcome: "created", detail: null, task_status: "running", task_error: null, ...fields });
  const runs = (...items: RuleRun[]) => mocks.apiJson.mockResolvedValue({ items, next_cursor: null });
  const open = vi.fn();
  const render = async (rows: WireItem[], env = "local") => {
    await mount(<ResultReviewNote cliSessionId="routine-result:34" items={fromWire(rows)} env={env} onOpenReview={open} />);
    await settle();
  };
  const note = () => container.querySelector('[role="status"]');
  beforeEach(() => open.mockReset());

  it("reads the run's number from the chat's id", () => {
    expect([automationRunId("routine-result:34"), automationRunId("routine-result:x"), automationRunId("cli-1"), automationRunId(null)])
      .toEqual([34, null, null, null]);
  });

  it("says the result waits for a review and opens that task, on the chat's own server", async () => {
    runs(run({ id: 35, task_id: 90 }), run({ task_status: "paused", task_error: REVIEW }));
    await render([notice("ntc_1", "Bitti")], "srv1");
    expect(note()?.textContent).toContain("Sonuç incelemeni bekliyor");
    expect(mocks.apiJson.mock.calls[0]).toEqual(["backend", "GET", "/rules/7/runs?limit=100", undefined, undefined, undefined, "srv1"]);
    act(() => note()!.querySelector("button")!.click());
    expect(open).toHaveBeenCalledWith({ page: "review", env: "srv1", taskId: 81 });
  });

  it("does not ask for a review while the automation still runs", async () => {
    runs(run({}));
    await render([notice("ntc_1", "Başladı")]);
    expect(note()?.textContent).toBe("Otomasyon sürüyor, sonuç henüz yok");
  });

  it("says so when the run ended without a result", async () => {
    runs(run({ task_status: "error", task_error: "verification_rejected: eksik" }));
    await render([notice("ntc_1", "Bitti")]);
    expect(note()?.textContent).toBe("Sonuç gelmedi: Hata · İncelendi, reddedildi");
  });

  it("falls back to the review note, without a task, when the run cannot be read", async () => {
    mocks.apiJson.mockRejectedValue(new Error("kapalı"));
    await render([notice("ntc_1", "Bitti")]);
    expect(note()?.textContent).toContain("Sonuç incelemeni bekliyor");
    act(() => note()!.querySelector("button")!.click());
    expect(open).toHaveBeenCalledWith({ page: "review", env: "local" });
  });

  it("is gone once the result is in the chat, and asks nothing then", async () => {
    await render([notice("ntc_1", "Bitti"), result]);
    expect(note()).toBeNull();
    expect(mocks.apiJson).not.toHaveBeenCalled();
  });
});
