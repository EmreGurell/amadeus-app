import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import type { PendingSubagentApproval } from "@/lib/subagent-approval-status";

const desktop = vi.hoisted(() => ({ notify: vi.fn(), badge: vi.fn() }));
vi.mock("@/lib/desktop-bridge", () => ({ notifySubagentApproval: desktop.notify, setSubagentApprovalBadge: desktop.badge }));

const NOW = Date.parse("2026-10-12T00:00:00Z");
const POLL_MS = 15_000;
let useAlerts: typeof import("@/hooks/use-subagent-approval-alerts").useSubagentApprovalAlerts;
let storageKey: string;
let roots: Root[];

function pending(id: string): PendingSubagentApproval[] {
  return [{ id, agentId: "coder", agentName: "Coder", tool: "bash", summary: "private command",
    createdAt: new Date(NOW - 60_000).toISOString() }];
}

function Probe({ id, now }: { id: string; now: number }) {
  useAlerts(pending(id), now);
  return null;
}

async function mount(id: string, now = NOW): Promise<Root> {
  const container = document.createElement("div");
  document.body.append(container);
  const root = createRoot(container);
  roots.push(root);
  await act(async () => { root.render(<Probe id={id} now={now} />); });
  return root;
}

function remembered(): string[] {
  return JSON.parse(window.localStorage.getItem(storageKey) ?? "[]");
}

describe("useSubagentApprovalAlerts delivery and retries", () => {
  beforeEach(async () => {
    vi.resetModules();
    window.localStorage.clear();
    desktop.notify.mockReset().mockResolvedValue(undefined);
    desktop.badge.mockReset().mockResolvedValue(undefined);
    vi.spyOn(document, "hasFocus").mockReturnValue(false);
    vi.spyOn(console, "warn").mockImplementation(() => {});
    globalThis.IS_REACT_ACT_ENVIRONMENT = true;
    roots = [];
    const hook = await import("@/hooks/use-subagent-approval-alerts");
    useAlerts = hook.useSubagentApprovalAlerts;
    storageKey = hook.APPROVAL_NOTIFICATION_STORAGE_KEY;
  });

  afterEach(async () => {
    await act(async () => { for (const root of roots) root.unmount(); });
    document.body.innerHTML = "";
    vi.restoreAllMocks();
  });

  it("leaves a failed delivery unrecorded and retries only on a later poll", async () => {
    desktop.notify.mockRejectedValueOnce(new Error("desktop unavailable"));
    const root = await mount("retry");
    expect(desktop.notify).toHaveBeenCalledTimes(1);
    expect(remembered()).toEqual([]);
    await act(async () => { await Promise.resolve(); });
    expect(desktop.notify).toHaveBeenCalledTimes(1);
    await act(async () => { root.render(<Probe id="retry" now={NOW} />); });
    expect(desktop.notify).toHaveBeenCalledTimes(1);

    await act(async () => { root.render(<Probe id="retry" now={NOW + POLL_MS} />); });
    expect(desktop.notify).toHaveBeenCalledTimes(2);
    expect(remembered()).toEqual(["retry"]);
    await act(async () => { root.render(<Probe id="retry" now={NOW + 2 * POLL_MS} />); });
    expect(desktop.notify).toHaveBeenCalledTimes(2);
  });

  it("persists a success and suppresses repeats after the hook module reloads", async () => {
    const root = await mount("success");
    expect(remembered()).toEqual(["success"]);
    await act(async () => { root.unmount(); });
    roots = [];
    vi.resetModules();
    useAlerts = (await import("@/hooks/use-subagent-approval-alerts")).useSubagentApprovalAlerts;
    await mount("success", NOW + POLL_MS);
    expect(desktop.notify).toHaveBeenCalledExactlyOnceWith("Coder", "bash", undefined);
    expect(JSON.stringify(remembered())).not.toContain("private command");
  });

  it("can retry an unrecorded failure after the hook module reloads", async () => {
    desktop.notify.mockRejectedValueOnce(new Error("desktop unavailable"));
    const root = await mount("restart");
    expect(remembered()).toEqual([]);
    await act(async () => { root.unmount(); });
    roots = [];
    vi.resetModules();
    useAlerts = (await import("@/hooks/use-subagent-approval-alerts")).useSubagentApprovalAlerts;
    await mount("restart", NOW + POLL_MS);
    expect(desktop.notify).toHaveBeenCalledTimes(2);
    expect(remembered()).toEqual(["restart"]);
  });

  it("stops after three failed polls without adding the id to successful history", async () => {
    desktop.notify.mockRejectedValue(new Error("desktop unavailable"));
    const root = await mount("exhausted");
    for (let poll = 1; poll <= 5; poll++) {
      await act(async () => { root.render(<Probe id="exhausted" now={NOW + poll * POLL_MS} />); });
      expect(desktop.notify).toHaveBeenCalledTimes(Math.min(poll + 1, 3));
    }
    expect(remembered()).toEqual([]);
  });

  it("keeps an in-flight id unrecorded and prevents concurrent sends across hook instances", async () => {
    let finish: () => void = () => {};
    desktop.notify.mockImplementation(() => new Promise<void>((resolve) => { finish = resolve; }));
    const first = await mount("in-flight");
    await mount("in-flight");
    await act(async () => { first.render(<Probe id="in-flight" now={NOW + POLL_MS} />); });
    expect(desktop.notify).toHaveBeenCalledTimes(1);
    expect(remembered()).toEqual([]);
    await act(async () => { finish(); });
    expect(remembered()).toEqual(["in-flight"]);
    await act(async () => { first.render(<Probe id="in-flight" now={NOW + 2 * POLL_MS} />); });
    expect(desktop.notify).toHaveBeenCalledTimes(1);
  });
});
