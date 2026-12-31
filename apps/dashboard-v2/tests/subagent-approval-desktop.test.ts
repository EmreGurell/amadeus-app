import { notifySubagentApproval, setSubagentApprovalBadge } from "@/lib/desktop-bridge";
import { approvalNotificationsDue, type PendingSubagentApproval } from "@/lib/subagent-approval-status";

const mocks = vi.hoisted(() => ({ invoke: vi.fn() }));
vi.mock("@tauri-apps/api/core", () => ({ invoke: mocks.invoke }));

describe("subagent approval desktop bridge", () => {
  beforeEach(() => { mocks.invoke.mockReset().mockResolvedValue(undefined); });
  afterEach(() => { Reflect.deleteProperty(window, "__TAURI_INTERNALS__"); });

  it("passes only agent and tool identity to Rust and clears the Dock badge with zero", async () => {
    Object.defineProperty(window, "__TAURI_INTERNALS__", { value: {}, configurable: true });
    await notifySubagentApproval('Coder"\\', "bash", 7);
    expect(mocks.invoke).toHaveBeenLastCalledWith("notify_subagent_approval", { message: 'Coder"\\ izin bekliyor: bash', chat: 7 });
    await setSubagentApprovalBadge(3);
    expect(mocks.invoke).toHaveBeenLastCalledWith("set_subagent_approval_badge", { count: 3 });
    await setSubagentApprovalBadge(0);
    expect(mocks.invoke).toHaveBeenLastCalledWith("set_subagent_approval_badge", { count: 0 });
  });

  it("silently skips a browser-only preview", async () => {
    await notifySubagentApproval("Coder", "bash");
    await setSubagentApprovalBadge(1);
    expect(mocks.invoke).not.toHaveBeenCalled();
  });

  it("deduplicates per permission id and strips summaries from notification candidates", () => {
    const now = Date.parse("2026-10-12T00:00:00Z");
    const pending: PendingSubagentApproval[] = [{ id: "one", agentId: "coder", agentName: "Coder", tool: "bash",
      summary: "command must remain private", createdAt: new Date(now - 60_000).toISOString() }];
    const notified = new Set<string>();
    expect(approvalNotificationsDue(pending, notified, true, now)).toEqual([]);
    const due = approvalNotificationsDue(pending, notified, false, now);
    expect(due).toEqual([{ id: "one", agentName: "Coder", toolName: "bash" }]);
    expect(approvalNotificationsDue([...pending, ...pending], notified, false, now)).toHaveLength(1);
    expect(JSON.stringify(due)).not.toContain("command must remain private");
    notified.add("one");
    expect(approvalNotificationsDue(pending, notified, false, now + 180_000)).toEqual([]);
    expect(approvalNotificationsDue([{ ...pending[0], id: "two" }], notified, true, now + 180_000)).toHaveLength(1);
  });
});
