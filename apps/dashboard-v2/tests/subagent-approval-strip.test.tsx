import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { SubagentApprovalStrip } from "@/components/app/subagent-approval-strip";
import type { ChatSubagent } from "@/hooks/use-subagents";
import type { Agent } from "@/lib/api";
import { pendingSubagentApprovals, revealSubagentApproval } from "@/lib/subagent-approval-status";
import { APPROVAL_NOTIFICATION_STORAGE_KEY } from "@/hooks/use-subagent-approval-alerts";

const desktop = vi.hoisted(() => ({ notify: vi.fn(), badge: vi.fn() }));
vi.mock("@/lib/desktop-bridge", () => ({ notifySubagentApproval: desktop.notify, setSubagentApprovalBadge: desktop.badge }));
const NOW = Date.parse("2026-10-12T00:00:00Z");
const agents: Agent[] = [{ id: "coder", name: "Coder", brand: "claude", engine: null, disabled: false },
  { id: "reviewer", name: "Reviewer", brand: "codex", engine: null, disabled: false }];

function waiting(id: string, minutes: number, agentId = "coder"): ChatSubagent {
  return { agent_id: agentId, session_id: `${agentId}-s`, task: "work", state: "working", awaiting_approval: true,
    joined_at: new Date(NOW).toISOString(), last_message: "", queued: [], approvals: [
      { id, tool: "bash", summary: "go build", created_at: new Date(NOW - minutes * 60_000).toISOString() },
    ] };
}

describe("subagent approval strip and desktop alerts", () => {
  let root: Root;
  let container: HTMLDivElement;
  beforeEach(() => {
    vi.useFakeTimers();
    vi.setSystemTime(NOW);
    vi.spyOn(document, "hasFocus").mockReturnValue(true);
    vi.spyOn(document, "visibilityState", "get").mockReturnValue("visible");
    desktop.notify.mockReset().mockResolvedValue(undefined);
    desktop.badge.mockReset().mockResolvedValue(undefined);
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  });
  afterEach(() => {
    act(() => root.unmount());
    container.remove();
    vi.restoreAllMocks();
    vi.useRealTimers();
  });

  it("shows one permission with the real agent name, tool, summary and minute age", () => {
    const onView = vi.fn();
    act(() => root.render(<SubagentApprovalStrip agents={agents} subagents={[waiting("single", 2)]} onView={onView} />));
    expect(container.textContent).toContain("Coder izin bekliyor");
    expect(container.textContent).toContain("bash · go build");
    expect(container.textContent).toContain("2 dk");
    expect(container.querySelector('[role="status"]')?.className).toContain("border-warning");
    act(() => container.querySelector("button")!.click());
    expect(onView).toHaveBeenCalledWith(expect.objectContaining({ id: "single", agentId: "coder" }));
    expect(desktop.badge).toHaveBeenLastCalledWith(1);
  });

  it("counts permissions and lists names and the oldest wait; red starts after ten minutes", () => {
    act(() => root.render(<SubagentApprovalStrip agents={agents} subagents={[waiting("multi-new", 5, "reviewer"), waiting("multi-old", 47)]} onView={vi.fn()} />));
    expect(container.textContent).toContain("2 izin bekliyor");
    expect(container.textContent).toContain("Coder, Reviewer · en eski 47 dk");
    expect(container.querySelector('[role="status"]')?.className).toContain("border-error");
    expect(desktop.badge).toHaveBeenLastCalledWith(2);
    act(() => root.render(<SubagentApprovalStrip agents={agents} subagents={[waiting("threshold", 10)]} onView={vi.fn()} />));
    expect(container.querySelector('[role="status"]')?.getAttribute("data-overdue")).toBe("false");
    act(() => vi.advanceTimersByTime(15_000));
    expect(container.querySelector('[role="status"]')?.getAttribute("data-overdue")).toBe("true");
  });

  it("only shows pending permissions, counts several on the same agent, and clears the badge", () => {
    const agent = waiting("several-one", 1);
    agent.approvals!.push({ ...agent.approvals![0], id: "several-two" });
    act(() => root.render(<SubagentApprovalStrip agents={agents} subagents={[agent]} onView={vi.fn()} />));
    expect(container.textContent).toContain("2 izin bekliyor");
    act(() => root.render(<SubagentApprovalStrip agents={agents} subagents={[{ ...agent, awaiting_approval: false }]} onView={vi.fn()} />));
    expect(container.querySelector('[role="status"]')).toBeNull();
    expect(desktop.badge).toHaveBeenLastCalledWith(0);
    expect(pendingSubagentApprovals([{ ...agent, state: "left" }], agents)).toEqual([]);
    const replayed = waiting("same-id", 1);
    replayed.approvals!.push({ ...replayed.approvals![0] });
    expect(pendingSubagentApprovals([replayed], agents)).toHaveLength(1);
  });

  it("notifies once on focus loss, once for a new id, and never includes command content", async () => {
    const agent = waiting("focus-one", 1);
    agent.approvals![0].summary = "private command example";
    act(() => root.render(<SubagentApprovalStrip agents={agents} subagents={[agent]} onView={vi.fn()} />));
    expect(desktop.notify).not.toHaveBeenCalled();
    vi.mocked(document.hasFocus).mockReturnValue(false);
    await act(async () => { window.dispatchEvent(new Event("blur")); });
    expect(desktop.notify).toHaveBeenCalledExactlyOnceWith("Coder", "bash", undefined);
    act(() => vi.advanceTimersByTime(180_000));
    expect(desktop.notify).toHaveBeenCalledTimes(1);
    await act(async () => { root.render(<SubagentApprovalStrip agents={agents} subagents={[waiting("focus-two", 1)]} onView={vi.fn()} />); });
    expect(desktop.notify).toHaveBeenCalledTimes(2);
    expect(JSON.stringify(desktop.notify.mock.calls)).not.toContain("private command example");
    const remembered = JSON.parse(window.localStorage.getItem(APPROVAL_NOTIFICATION_STORAGE_KEY)!);
    expect(remembered).toContain("focus-one");
    expect(JSON.stringify(remembered)).not.toContain("private command example");
    act(() => root.unmount());
    expect(desktop.badge).toHaveBeenLastCalledWith(0);
    root = createRoot(container);
    act(() => root.render(<SubagentApprovalStrip agents={agents} subagents={[waiting("focus-one", 1)]} onView={vi.fn()} />));
    expect(desktop.notify).toHaveBeenCalledTimes(2);
  });

  it("notifies after three minutes even while focused", () => {
    act(() => root.render(<SubagentApprovalStrip agents={agents} subagents={[waiting("focused-age", 2)]} onView={vi.fn()} />));
    expect(desktop.notify).not.toHaveBeenCalled();
    act(() => vi.advanceTimersByTime(60_000));
    expect(desktop.notify).toHaveBeenCalledExactlyOnceWith("Coder", "bash", undefined);
  });

  it("scrolls to the matching approval card and opens the subagent panel if the card is absent", () => {
    const approval = pendingSubagentApprovals([waiting("scroll", 1)], agents)[0];
    const card = document.createElement("div");
    card.dataset.subagentApprovalId = "scroll";
    card.scrollIntoView = vi.fn();
    container.append(card);
    const open = vi.fn();
    revealSubagentApproval(approval, container, open);
    expect(card.scrollIntoView).toHaveBeenCalledWith({ behavior: "smooth", block: "center" });
    expect(open).not.toHaveBeenCalled();
    card.remove();
    revealSubagentApproval(approval, container, open);
    expect(open).toHaveBeenCalledWith("coder");
  });
});
