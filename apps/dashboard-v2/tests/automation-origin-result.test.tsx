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
import { agentRuleNotes, deliverySilent, runOutcomeLabel } from "@/components/app/automations/automation-format";
import { formFromRule, patchAutomationPayload } from "@/components/app/automations/automation-form";
import type { Rule } from "@/lib/api";
import fixtures from "./fixtures/automation-review-rules.json";


// H7.2d: the accepted result of an agent's rule, as a text item of the chat that made the rule, and where it is shown.

const mocks = vi.hoisted(() => ({ apiJson: vi.fn(), notify: vi.fn() }));
vi.mock("@tauri-apps/api/core", () => ({ invoke: vi.fn(async () => null) }));
vi.mock("@tauri-apps/api/event", () => ({ listen: vi.fn(async () => () => {}) }));
vi.mock("@tauri-apps/plugin-opener", () => ({ openUrl: vi.fn() }));
vi.mock("use-stick-to-bottom", () => ({ useStickToBottomContext: () => ({ isAtBottom: true }) }));
vi.mock("@/components/ai-elements/conversation", () => ({
  Conversation: ({ children }: { children: ReactNode }) => <div>{children}</div>,
  ConversationContent: ({ children }: { children: ReactNode }) => <div>{children}</div>,
}));
vi.mock("voice-glow", () => ({ VoiceBeam: ({ children }: { children?: ReactNode }) => <>{children}</> }));
vi.mock("border-beam", () => ({ BorderBeam: ({ children }: { children?: ReactNode }) => <>{children}</> }));
vi.mock("@/components/app/workspace-scroll", () => ({ WorkspaceScroll: () => null }));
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


describe("the result in the chat that made the rule", () => {
  const sourced = (text: string, name = "Sabah derleme"): WireItem => ({ ...empty, id: "routine-result:34", kind: "text", text,
    input: { source: { kind: "automation", id: 7, name } } });
  const plain: WireItem = { ...empty, id: "a1", kind: "text", text: "Sıradan yanıt", input: null };
  const render = (rows: WireItem[]) => mount(<ChatMessages items={fromWire(rows)} loading={false} sending={false} waiting={false}
    approvalPending={[]} assistant={{ label: "Bot" } as AssistantIdentity} canRetry={false} canEditMessages={false} decideApproval={vi.fn()}
    onRetry={vi.fn()} onForkEdit={vi.fn()} agents={[]} subagentEvents={[]} deliveryLimitReached={false} deliveryDisabled={false}
    subagents={{ room: null, root_agent_id: "", delivered_seq: 0, pending: [], subagents: [] } as unknown as ChatSubagentsResponse}
    onDeliverPending={vi.fn()} onOpenSubagents={vi.fn()} onEditingChange={vi.fn()} />);

  it("is drawn as markdown, under the automation's source line", async () => {
    await render([sourced("Derleme **temiz**.\n\n- üç test geçti")]);
    const source = container.querySelector("[data-automation-result-source]");
    expect(source?.textContent).toBe("Otomasyon: Sabah derleme");
    // Markdown, not the one plain line a notice is: the markers are gone and the list is a list.
    expect(container.textContent).toContain("temiz");
    expect(container.textContent).not.toContain("**");
    expect(container.textContent).not.toContain("- üç");
  });

  it("leaves an ordinary reply without a source line", async () => {
    await render([plain]);
    expect(container.querySelector("[data-automation-result-source]")).toBeNull();
    expect(container.textContent).toContain("Sıradan yanıt");
  });
});

describe("where a rule's result goes, in the list and the history", () => {
  it("tells the list row, for an agent's rule only", () => {
    const base = { runner: "desktop" as const, expires_at: null, expired: false };
    expect(agentRuleNotes({ ...base, created_via: "agent", delivers_to: "origin_chat" }).delivers).toBe("Sonuç: kuran sohbete");
    expect(agentRuleNotes({ ...base, created_via: "agent", delivers_to: "result_chat" }).delivers).toBe("Sonuç: ayrı sohbete");
    expect(agentRuleNotes({ ...base, created_via: "agent", delivers_to: null }).delivers).toBeUndefined();
    expect(agentRuleNotes({ ...base, created_via: "user", delivers_to: "origin_chat" })).toEqual({});
  });

  it("says silent in the history, and a run that wrote to its chat is just done", () => {
    const run = (status: string) => ({ outcome: "created" as const, task_status: "done" as const,
      detail: { delivery: [{ type: "origin_chat", chat_session_id: 5, status }] } });
    expect(runOutcomeLabel(run("silent"))).toBe("Tamamlandı · sessiz");
    expect(runOutcomeLabel(run("sent"))).toBe("Tamamlandı");
    expect(deliverySilent(run("silent").detail)).toBe(true);
    expect(deliverySilent(null)).toBe(false);
  });

  it("does not turn the origin chat into a connector when an agent's rule is edited", () => {
    const rule = { ...(fixtures as unknown as Rule[])[0], created_via: "agent" as const, created_session_id: "chat-1", created_agent_id: "hera",
      delivery_targets: [{ type: "origin_chat" as const, chat_session_id: 5 }] };
    const form = formFromRule(rule);
    expect(form.connectorDestinations).toEqual({});
    expect(patchAutomationPayload(form, rule, rule.timezone)).not.toHaveProperty("delivery_targets");
  });
});

describe("the watch reads an ordinary chat only while it is open", () => {
  const ordinary = (id: number) => chat(id, "cli-ordinary");
  it("reads and publishes an open ordinary chat on any change, and no other", async () => {
    const read = vi.fn(async () => [result]);
    const onRead = vi.fn();
    const onNews = vi.fn();
    let open = false;
    const watch = automationNoticeWatch({ read, onRead, onNews, isOpen: (id) => open && id === 5 });
    watch.list([ordinary(5), ordinary(6)]);
    watch.touch(5, { kind: "updated" });
    await settle();
    expect(read).not.toHaveBeenCalled();
    open = true;
    watch.touch(6, { kind: "updated" });
    watch.touch(5, { kind: "updated" });
    await settle();
    expect(read).toHaveBeenCalledTimes(1);
    expect(onRead).toHaveBeenCalledWith(5, [result]);
    expect(onNews).not.toHaveBeenCalled();
  });

  it("reads once for an updated and delivered pair that arrive together", async () => {
    const read = vi.fn(async () => [result]);
    const watch = automationNoticeWatch({ read, onRead: vi.fn(), onNews: vi.fn(), isOpen: () => true });
    watch.list([ordinary(5)]);
    watch.touch(5, { kind: "updated" });
    watch.touch(5, { kind: "updated", delivered: true });
    await settle();
    expect(read).toHaveBeenCalledTimes(1);
  });
});
