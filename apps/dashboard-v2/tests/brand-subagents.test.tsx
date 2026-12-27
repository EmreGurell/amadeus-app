import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { renderToStaticMarkup } from "react-dom/server";
import { agentFor, rawBrandForAgent } from "@/lib/brand-agent";
import type { Agent } from "@/lib/api";
import { useSubagents, type ChatSubagent, type ChatSubagentsResponse } from "@/hooks/use-subagents";
import { AgentAvatar } from "@/components/app/agent-avatar";
import { ClaudeLogoIcon, CodexBrandLogoIcon } from "@/components/app/icons";
import { SubagentsView } from "@/components/app/subagents-view";
import { ChatRightPanel } from "@/components/app/chat-right-panel";
import { SubagentApprovals } from "@/components/app/subagent-approvals";
import { SubagentApprovalStrip } from "@/components/app/subagent-approval-strip";
import { ChatMessages } from "@/components/app/chat-messages";
import { UserMessage } from "@/components/app/message-parts";
import { approvalWaitingLabel } from "@/lib/subagent-status";

const mocks = vi.hoisted(() => ({ invoke: vi.fn(), request: vi.fn(), action: vi.fn() }));
vi.mock("@tauri-apps/api/core", () => ({ invoke: mocks.invoke }));
vi.mock("@tauri-apps/plugin-opener", () => ({ openUrl: vi.fn() }));
vi.mock("@/lib/api", async (original) => ({ ...await original<object>(),
  apiJsonWithTimeout: mocks.request, apiJson: mocks.action }));
vi.mock("@/lib/desktop-bridge", () => ({ notifySubagentApproval: vi.fn().mockResolvedValue(undefined),
  setSubagentApprovalBadge: vi.fn().mockResolvedValue(undefined) }));
vi.mock("use-stick-to-bottom", () => ({ useStickToBottomContext: () => ({ isAtBottom: true }) }));
vi.mock("@/components/ai-elements/conversation", () => ({
  Conversation: ({ children }: { children: ReactNode }) => <div>{children}</div>,
  ConversationContent: ({ children }: { children: ReactNode }) => <div>{children}</div>,
  ConversationEmptyState: () => null,
}));

const agent: Agent = { id: "coder", name: "Custom Coder", brand: "codex", engine: null, disabled: false };
const NOW = "2026-10-15T00:00:00Z";
function subagent(id: string): ChatSubagent {
  return { agent_id: id, session_id: `rm-brand-test.~${id.replace(":", "-")}`, task: "", state: "working",
    awaiting_approval: false, active_turn_id: "brand-active", joined_at: NOW, last_message: "", queued: [] };
}
function data(...ids: string[]): ChatSubagentsResponse {
  return { room: { id: "rm-brand-test", workdir: "/tmp/brand-test", status: "open", created_at: NOW },
    root_agent_id: "brand:claude", delivered_seq: 0, pending: [], subagents: ids.map(subagent) };
}
function events(sessionID: string) {
  return { events: [
    { event_id: "start", seq: 1, type: "turn.started", payload: {}, turn_id: "brand-active" },
    { event_id: "tool", seq: 2, type: "tool.called", item_id: "brand-tool", payload: { tool: "bash", input: { command: "go test ./..." } } },
    { event_id: "permission", seq: 3, type: "approval.asked", item_id: "brand-permission",
      payload: { tool: "bash", summary: "go test ./...", input: { command: "go test ./..." } } },
  ].map((event) => ({ ...event, session_id: sessionID, created_at: NOW })) };
}

let container: HTMLDivElement;
let root: Root;
async function render(node: ReactNode) {
  await act(async () => root.render(node));
}
function expectLogo(name: string, Icon: typeof ClaudeLogoIcon) {
  const avatar = container.querySelector(`[aria-label="${name} marka avatarı"]`);
  const expected = document.createElement("div");
  expected.innerHTML = renderToStaticMarkup(<Icon />);
  expect(avatar?.querySelector("svg")?.innerHTML).toBe(expected.querySelector("svg")!.innerHTML);
}

beforeEach(() => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  mocks.invoke.mockReset().mockResolvedValue(null);
  mocks.action.mockReset().mockResolvedValue({});
  mocks.request.mockReset().mockImplementation((_service, _method, path: string) => {
    const sessionID = new URL(path, "http://localhost").searchParams.get("session_id");
    return Promise.resolve(sessionID ? events(sessionID) : { messages: [] });
  });
  container = document.createElement("div");
  document.body.append(container);
  root = createRoot(container);
});
afterEach(async () => {
  await act(async () => root.unmount());
  container.remove();
});

describe("brand subagent identity", () => {
  it.each([["claude", "Claude", ClaudeLogoIcon], ["codex", "Codex", CodexBrandLogoIcon]] as const)(
    "shows the existing %s logo without looking up an agent avatar", async (brand, name, Icon) => {
      const identity = agentFor([], `brand:${brand}`);
      expect(identity.name).toBe(name);
      expect(identity.brand).toBe(brand);
      await render(<AgentAvatar agent={identity} />);
      expectLogo(name, Icon);
      expect(mocks.invoke).not.toHaveBeenCalled();
    },
  );

  it("preserves registered agents, including an ID collision, and their custom avatars", async () => {
    const collision = { ...agent, id: "brand:codex" };
    expect(agentFor([collision], collision.id)).toBe(collision);
    expect(rawBrandForAgent(collision)).toBeNull();
    expect(agentFor([agent], agent.id)).toBe(agent);
    await render(<AgentAvatar agent={agentFor([collision], collision.id)}
      avatarOverride={{ kind: "image", dataUrl: "data:image/png;base64,test" }} />);
    expect(container.querySelector("img")?.alt).toBe("Custom Coder avatarı");
    expect(container.querySelector("svg")).toBeNull();
  });

  it("keeps unknown IDs as plain names and shows the star portrait instead of initials", async () => {
    const identity = agentFor([], "brand:other");
    expect(identity.name).toBe("brand:other");
    expect(identity.brand).toBe("");
    await render(<AgentAvatar agent={identity} avatarOverride={null} />);
    expect(container.textContent).toBe("");
    expect(container.querySelector("img")?.getAttribute("src")).toContain("/yildiz.webp");
    expect(container.querySelector("svg")).toBeNull();
  });

  it("shows brand names and logos in the list and opens the room session detail with tools", async () => {
    await render(<SubagentsView data={data("brand:claude", "brand:codex")} agents={[]} onClose={vi.fn()} onRefresh={vi.fn()} />);
    expect(container.textContent).toContain("Claude");
    expect(container.textContent).toContain("Codex");
    expectLogo("Claude", ClaudeLogoIcon);
    expectLogo("Codex", CodexBrandLogoIcon);
    const button = [...container.querySelectorAll("button")].find((candidate) => candidate.textContent?.includes("Codex"))!;
    await act(async () => button.click());
    expect(container.querySelector("h2")?.textContent).toBe("Codex");
    expect(container.textContent).toContain("go test ./...");
    expect(mocks.request.mock.calls.some((call) => call[2].includes("session_id=rm-brand-test.~brand-codex"))).toBe(true);
    expectLogo("Codex", CodexBrandLogoIcon);
    expect(mocks.invoke).not.toHaveBeenCalled();
  });

  it("keeps approval names and logos consistent in the strip, cards and waiting label", async () => {
    const waiting = { ...subagent("brand:codex"), awaiting_approval: true,
      approvals: [{ id: "brand-permission", tool: "bash", summary: "go test ./...", created_at: new Date().toISOString() }] };
    await render(<SubagentApprovalStrip subagents={[waiting]} agents={[]} onView={vi.fn()} />);
    expect(container.textContent).toContain("Codex izin bekliyor");
    expectLogo("Codex", CodexBrandLogoIcon);
    expect(approvalWaitingLabel([waiting], [])).toBe("Codex onay bekliyor");
    await render(<SubagentApprovals subagents={[waiting]} agents={[]} />);
    expect(container.textContent).toContain("Codex izin istiyor");
    expectLogo("Codex", CodexBrandLogoIcon);
  });

  it("opens the subagent panel from a raw brand chat without a root agent", async () => {
    const onExpandedChange = vi.fn();
    await render(<ChatRightPanel workdir={null} project={null} agentId={null} agents={[]}
      git={{ status: null, error: null, loading: false, refresh: vi.fn() }} subagents={data("brand:codex")}
      showSubagents={false} sources={{ agentId: null, kind: "idle", sources: [], connectivity: {} }}
      onOpenCustomize={vi.fn()} onExpandedChange={onExpandedChange} onSubagentsRefresh={vi.fn()}
      subagentsOpenAgentId={null} onSubagentOpenHandled={vi.fn()} />);
    expectLogo("Codex", CodexBrandLogoIcon);
    await act(async () => container.querySelector<HTMLButtonElement>('[aria-label="Yardımcı botlar görünümünü aç"]')!.click());
    expect(onExpandedChange).toHaveBeenCalledWith(true);
  });

  it("sends steer and stop requests for the selected raw brand session", async () => {
    await render(<SubagentsView data={data("brand:codex")} agents={[]} openAgentId="brand:codex"
      onClose={vi.fn()} onRefresh={vi.fn()} />);
    const textarea = container.querySelector<HTMLTextAreaElement>('[aria-label="Yardımcı bota mesaj"]')!;
    // The message joins the running turn when it can, and otherwise waits for it to end.
    expect(textarea.placeholder).toBe("Çalışan tura iletilir; giremezse tur bitince…");
    textarea.value = "Run focused tests";
    await act(async () => textarea.form!.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true })));
    expect(mocks.action).toHaveBeenCalledWith("gateway", "POST", "/v1/harness/turns/brand-active/steer",
      expect.objectContaining({ session_id: "rm-brand-test.~brand-codex", agent_id: "brand:codex", prompt: "Run focused tests" }));
    await act(async () => container.querySelector<HTMLButtonElement>('[aria-label="Durdur"]')!.click());
    expect(mocks.action).toHaveBeenCalledWith("gateway", "POST", "/v1/harness/turns/brand-active/interrupt?cancel_queued=1");
  });

  it("shows the brand name and logo in the room update card", async () => {
    await render(<UserMessage agents={[]} item={{ id: "update", kind: "room_update",
      input: { messages: [{ agent_id: "brand:claude", content: "Review finished" }] } }} />);
    expect(container.textContent).toContain("Yardımcı bot güncellemesi");
    expect(container.textContent).toContain("Claude");
    expect(container.textContent).not.toContain("brand:claude");
    expectLogo("Claude", ClaudeLogoIcon);
  });

  it("shows brand identities alongside real agents in the working strip", async () => {
    await render(<ChatMessages items={[]} loading={false} sending={false} approvalPending={[]}
      assistant={{ label: "Claude" }} canRetry={false} canEditMessages={false} decideApproval={vi.fn()} onRetry={vi.fn()}
      onForkEdit={vi.fn()} agents={[agent]} subagents={data("brand:claude", "brand:codex", "coder")}
      subagentEvents={[]} deliveryLimitReached={false} deliveryDisabled={false} onDeliverPending={vi.fn()}
      onOpenSubagents={vi.fn()} onEditingChange={vi.fn()} />);
    expect(container.textContent).toContain("Claude, Codex, Custom Coder çalışıyor");
    expectLogo("Claude", ClaudeLogoIcon);
    expectLogo("Codex", CodexBrandLogoIcon);
    expect(mocks.invoke).toHaveBeenCalledExactlyOnceWith("agent_avatar", { agentId: "coder" });
  });
});


it.each(["cli", "heartbeat"])("M10105 loads subagents and permissions without an agent catalog via %s", async (lookup) => {
  const response = data("brand:codex");
  response.subagents[0].awaiting_approval = true;
  response.subagents[0].approvals = [{ id: "catalog-free-permission", tool: "bash", summary: "go test", created_at: NOW }];
  const original = mocks.request.getMockImplementation()!;
  mocks.request.mockImplementation((...args) => args[2].startsWith("/v1/chat/subagents")
    ? Promise.resolve(response) : original(...args));
  function CatalogFreeHarness() {
    const { data: snapshot } = useSubagents({ agentId: null, agentBrand: null,
      cliSessionId: lookup === "cli" ? "provider-71" : null,
      heartbeatSessionId: "heartbeat-71", turnActive: false });
    return <>
      <SubagentsView data={snapshot} agents={[]} onClose={vi.fn()} onRefresh={vi.fn()} />
      <SubagentApprovals subagents={snapshot.subagents} agents={[]} />
      <SubagentApprovalStrip subagents={snapshot.subagents} agents={[]} onView={vi.fn()} />
    </>;
  }
  await render(<CatalogFreeHarness />);
  expect(mocks.request.mock.calls.some((call) => call[2] === (lookup === "cli"
    ? "/v1/chat/subagents?cli_session_id=provider-71" : "/v1/chat/subagents?session_id=heartbeat-71"))).toBe(true);
  // A working subagent that waits for a decision says so in its row.
  expect(container.textContent).toContain("Onay bekliyor");
  expect(container.textContent).toContain("Codex izin istiyor");
  expect(container.textContent).toContain("Codex izin bekliyor");
});

it("M10105 restores Stopped from durable events after closing and reopening the panel", async () => {
  const response = data("brand:codex");
  const stoppedEvents = { events: [...events(response.subagents[0].session_id).events,
    { event_id: "interrupted", session_id: response.subagents[0].session_id, seq: 4,
      type: "turn.interrupted", turn_id: "brand-active", payload: {}, created_at: NOW }] };
  await render(<SubagentsView data={response} agents={[]} onClose={vi.fn()} onRefresh={vi.fn()} />);
  await act(async () => container.querySelector<HTMLButtonElement>('[aria-label="Codex botunu durdur"]')!.click());
  expect(container.textContent).toContain("Durduruldu");
  await render(null);
  mocks.request.mockResolvedValue(stoppedEvents);
  response.subagents[0] = { ...response.subagents[0], state: "done", active_turn_id: undefined };
  await render(<SubagentsView data={response} agents={[]} onClose={vi.fn()} onRefresh={vi.fn()} />);
  const row = [...container.querySelectorAll("button")].find((button) => button.textContent?.includes("Codex"))!;
  expect(row.textContent).toContain("Durduruldu");
  expect(row.textContent).not.toContain("Bitti");
  await act(async () => row.click());
  expect(container.textContent).toContain("Durduruldu");
  // A later turn must not inherit the earlier interruption, in list or detail.
  await render(null);
  mocks.request.mockResolvedValue({ events: [...stoppedEvents.events,
    { event_id: "new-start", session_id: response.subagents[0].session_id, seq: 5,
      type: "turn.started", turn_id: "new-turn", payload: {}, created_at: NOW }] });
  response.subagents[0] = { ...response.subagents[0], state: "working", active_turn_id: "new-turn" };
  await render(<SubagentsView data={response} agents={[]} onClose={vi.fn()} onRefresh={vi.fn()} />);
  expect(container.textContent).toContain("Çalışıyor");
  expect(container.textContent).not.toContain("Durduruldu");
  expect(container.querySelector('[aria-label="Codex botunu durdur"]')).not.toBeNull();
});

it("M10105 lets durable natural completion override an optimistic Stop acknowledgement", async () => {
  const response = data("brand:codex");
  await render(<SubagentsView data={response} agents={[]} onClose={vi.fn()} onRefresh={vi.fn()} />);
  await act(async () => container.querySelector<HTMLButtonElement>('[aria-label="Codex botunu durdur"]')!.click());
  expect(container.textContent).toContain("Durduruldu");
  mocks.request.mockResolvedValue({ events: [...events(response.subagents[0].session_id).events,
    { event_id: "completed", session_id: response.subagents[0].session_id, seq: 4,
      type: "turn.completed", turn_id: "brand-active", payload: {}, created_at: NOW }] });
  response.subagents[0] = { ...response.subagents[0], state: "done", active_turn_id: undefined };
  await render(<SubagentsView data={response} agents={[]} onClose={vi.fn()} onRefresh={vi.fn()} />);
  const row = [...container.querySelectorAll("button")].find((button) => button.textContent?.includes("Codex"))!;
  expect(row.textContent).toContain("Bitti");
  expect(row.textContent).not.toContain("Durduruldu");
});

it("M10105 distinguishes loading, failed loading, stale data and a successful empty subagent list", async () => {
  const empty = data();
  const refresh = vi.fn();
  const view = (snapshot: ChatSubagentsResponse, loading: boolean, error: string | null, lastSuccessAt: number | null) =>
    <SubagentsView data={snapshot} status={{ loading, error, lastSuccessAt }} agents={[]} onClose={vi.fn()} onRefresh={refresh} />;
  await render(view(empty, true, null, null));
  expect(container.textContent).toContain("Yardımcı botlar yükleniyor");
  expect(container.textContent).not.toContain("Aktif yardımcı bot yok");
  await render(view(empty, false, "gateway unavailable", null));
  expect(container.querySelector('[role="alert"]')?.textContent).toContain("Yardımcı botlar yüklenemedi");
  expect(container.textContent).not.toContain("Aktif yardımcı bot yok");
  await act(async () => container.querySelector<HTMLButtonElement>('[aria-label="Yardımcı botları yeniden yükle"]')!.click());
  expect(refresh).toHaveBeenCalledOnce();
  await render(view(data("brand:codex"), false, "refresh failed", Date.parse(NOW)));
  expect(container.textContent).toContain("Çalışıyor");
  expect(container.querySelector('[role="alert"]')?.textContent).toContain("son bilgiler gösteriliyor");
  expect(container.textContent).toContain("Son güncelleme:");
  // The same stale marker must remain visible in detail.
  await act(async () => [...container.querySelectorAll("button")].find((button) => button.textContent?.includes("Codex"))!.click());
  expect(container.querySelector('[role="alert"]')?.textContent).toContain("son bilgiler gösteriliyor");
  await render(null);
  await render(view(empty, false, null, Date.now()));
  expect(container.textContent).toContain("Aktif yardımcı bot yok");
  expect(container.querySelector('[role="alert"]')).toBeNull();
});

it.each([false, true])("M10105 keeps query errors reachable in the right panel (expanded=%s)", async (expanded) => {
  const onExpandedChange = vi.fn();
  await render(<ChatRightPanel workdir={null} project={null} agentId={null} agents={[]}
    git={{ status: null, error: null, loading: false, refresh: vi.fn() }} subagents={data()}
    subagentsStatus={{ loading: false, error: "gateway unavailable", lastSuccessAt: null }}
    showSubagents={expanded} sources={{ agentId: null, kind: "idle", sources: [], connectivity: {} }}
    onOpenCustomize={vi.fn()} onExpandedChange={onExpandedChange} onSubagentsRefresh={vi.fn()}
    subagentsOpenAgentId={null} onSubagentOpenHandled={vi.fn()} />);
  expect(onExpandedChange).not.toHaveBeenCalled();
  expect(container.querySelector('[role="alert"]')?.textContent).toContain("Yardımcı botlar yüklenemedi");
  expect(container.textContent).not.toContain("Aktif yardımcı bot yok");
  if (!expanded) {
    await act(async () => container.querySelector<HTMLButtonElement>('[aria-label="Yardımcı botlar görünümünü aç"]')!.click());
    expect(onExpandedChange).toHaveBeenCalledWith(true);
  }
});

it("M10105 renders failed participants as Başarısız in the list and detail", async () => {
  const response = data("brand:codex");
  response.subagents[0] = { ...response.subagents[0], state: "failed", active_turn_id: undefined };
  mocks.request.mockResolvedValue({ events: [{ event_id: "failure", session_id: response.subagents[0].session_id,
    seq: 1, type: "turn.failed", turn_id: "brand-active", payload: { message: "Provider failed" }, created_at: NOW }] });
  await render(<SubagentsView data={response} agents={[]} onClose={vi.fn()} onRefresh={vi.fn()} />);
  const row = [...container.querySelectorAll("button")].find((button) => button.textContent?.includes("Codex"))!;
  expect(row.textContent).toContain("Başarısız");
  expect(row.textContent).not.toContain("Bitti");
  expect(container.textContent).not.toContain("Bitti ·");
  await act(async () => row.click());
  expect(container.textContent).toContain("Başarısız");
  expect(container.textContent).toContain("Provider failed");
  expect(container.querySelector('[aria-label="Durdur"]')).toBeNull();
});

it("draws subagents as Task Rows: avatar outside the Beautiful UI scope, starting and left states, stop on the row", async () => {
  const response = data("brand:codex", "brand:claude");
  response.subagents[0] = { ...response.subagents[0], active_turn_id: undefined, queued_turn_id: "brand-queued" };
  response.subagents[1] = { ...response.subagents[1], state: "left", active_turn_id: undefined };
  await render(<SubagentsView data={response} agents={[]} onClose={vi.fn()} onRefresh={vi.fn()} />);
  const rows = [...container.querySelectorAll<HTMLElement>("[data-task-row]")];
  expect(rows).toHaveLength(2);
  expect(rows[0]!.dataset.status).toBe("pending");
  expect(rows[0]!.querySelector("[data-task-pill]")!.textContent).toBe("Başlıyor…");
  expect(rows[1]!.querySelector("[data-task-pill]")!.textContent).toBe("Ayrıldı");
  const avatar = container.querySelector('[aria-label="Codex marka avatarı"]')!;
  expect(avatar.closest(".bui")).toBeNull();
  // A queued turn can be stopped from its row; the button lives beside the row's own button.
  const stop = rows[0]!.querySelector<HTMLButtonElement>('[aria-label="Codex botunu durdur"]')!;
  expect(stop.closest("[data-task-row] > div > button")).toBeNull();
});
