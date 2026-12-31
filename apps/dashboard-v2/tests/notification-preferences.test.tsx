import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import type { PendingSubagentApproval } from "@/lib/subagent-approval-status";

const desktop = vi.hoisted(() => ({ notify: vi.fn(), badge: vi.fn(), access: vi.fn(), settings: vi.fn() }));
vi.mock("@/lib/desktop-bridge", () => ({ notifySubagentApproval: desktop.notify, setSubagentApprovalBadge: desktop.badge,
  notificationAccess: desktop.access, openNotificationSettings: desktop.settings }));

const NOW = Date.parse("2026-10-12T00:00:00Z");
const ALL_ON = { subagentApproval: true, agentNotice: true, dockBadge: true };
let prefs: typeof import("@/lib/notification-preferences");
let useAlerts: typeof import("@/hooks/use-subagent-approval-alerts").useSubagentApprovalAlerts;
let Settings: typeof import("@/components/app/settings-notifications").SettingsNotifications;
let roots: Root[];

const pending = (id: string): PendingSubagentApproval[] => [{ id, agentId: "coder", agentName: "Coder", tool: "bash", summary: "private command",
  createdAt: new Date(NOW - 60_000).toISOString() }];

function Probe({ id }: { id: string }) {
  useAlerts(pending(id), NOW);
  return null;
}

async function mount(node: React.ReactNode): Promise<HTMLDivElement> {
  const container = document.createElement("div");
  document.body.append(container);
  const root = createRoot(container);
  roots.push(root);
  await act(async () => { root.render(node); });
  return container;
}

function memoryStorage(initial?: string) {
  const data = new Map<string, string>(initial === undefined ? [] : [[prefs.NOTIFICATION_STORAGE_KEY, initial]]);
  return { getItem: (key: string) => data.get(key) ?? null, setItem: (key: string, value: string) => { data.set(key, value); }, data };
}

describe("notification preferences", () => {
  beforeEach(async () => {
    vi.resetModules();
    window.localStorage.clear();
    desktop.notify.mockReset().mockResolvedValue(undefined);
    desktop.badge.mockReset().mockResolvedValue(undefined);
    desktop.access.mockReset().mockResolvedValue("allowed");
    desktop.settings.mockReset().mockResolvedValue(undefined);
    vi.spyOn(document, "hasFocus").mockReturnValue(false);
    vi.spyOn(console, "warn").mockImplementation(() => {});
    globalThis.IS_REACT_ACT_ENVIRONMENT = true;
    roots = [];
    prefs = await import("@/lib/notification-preferences");
    useAlerts = (await import("@/hooks/use-subagent-approval-alerts")).useSubagentApprovalAlerts;
    Settings = (await import("@/components/app/settings-notifications")).SettingsNotifications;
  });
  afterEach(async () => {
    await act(async () => { for (const root of roots) root.unmount(); });
    document.body.innerHTML = "";
    vi.restoreAllMocks();
  });

  it("keeps today's behaviour by default", () => {
    expect(prefs.readNotificationPreferences(memoryStorage())).toEqual(ALL_ON);
  });

  it("round-trips, and falls back per field for unusable values", () => {
    const storage = memoryStorage();
    const changed = { subagentApproval: false, agentNotice: false, dockBadge: true };
    expect(prefs.writeNotificationPreferences(changed, storage)).toBe(true);
    expect(prefs.readNotificationPreferences(storage)).toEqual(changed);
    expect(prefs.sanitizeNotificationPreferences({ subagentApproval: "no", agentNotice: 0, dockBadge: false })).toEqual({ ...ALL_ON, dockBadge: false });
    expect(prefs.sanitizeNotificationPreferences([])).toEqual(ALL_ON);
    expect(prefs.readNotificationPreferences(memoryStorage("{broken"))).toEqual(ALL_ON);
    expect(prefs.readNotificationPreferences({ getItem: () => { throw new Error("blocked"); } })).toEqual(ALL_ON);
    expect(prefs.writeNotificationPreferences(ALL_ON, { setItem: () => { throw new Error("full"); } })).toBe(false);
    expect(prefs.writeNotificationPreferences(ALL_ON, null)).toBe(false);
  });

  it("a value saved before the notice preference existed keeps its choices and has notices on", () => {
    expect(prefs.readNotificationPreferences(memoryStorage('{"subagentApproval":false,"dockBadge":false}')))
      .toEqual({ subagentApproval: false, agentNotice: true, dockBadge: false });
  });

  it("sends the system notification and the badge by default", async () => {
    await mount(<Probe id="a" />);
    expect(desktop.notify).toHaveBeenCalledTimes(1);
    expect(desktop.badge).toHaveBeenLastCalledWith(1);
  });

  it("sends no notification while sub-agent permission notifications are off, but still badges", async () => {
    prefs.updateNotificationPreferences({ subagentApproval: false });
    await mount(<Probe id="a" />);
    expect(desktop.notify).not.toHaveBeenCalled();
    expect(desktop.badge).toHaveBeenLastCalledWith(1);
  });

  it("clears the badge while the Dock badge is off and notifies when switched back on", async () => {
    prefs.updateNotificationPreferences({ dockBadge: false, subagentApproval: false });
    await mount(<Probe id="a" />);
    expect(desktop.badge).toHaveBeenLastCalledWith(0);
    await act(async () => { prefs.updateNotificationPreferences({ dockBadge: true, subagentApproval: true }); });
    expect(desktop.badge).toHaveBeenLastCalledWith(1);
    expect(desktop.notify).toHaveBeenCalledTimes(1);
  });

  it("flips the switches in the settings tab and saves them", async () => {
    const container = await mount(<Settings />);
    const toggle = (label: string) => container.querySelector<HTMLButtonElement>(`[aria-label="${label}"]`)!;
    expect(toggle("Bot izin istediğinde").getAttribute("aria-checked")).toBe("true");
    await act(async () => { toggle("Bot izin istediğinde").click(); });
    expect(toggle("Bot izin istediğinde").getAttribute("aria-checked")).toBe("false");
    expect(toggle("Simgede izin sayısı").getAttribute("aria-checked")).toBe("true");
    expect(JSON.parse(window.localStorage.getItem(prefs.NOTIFICATION_STORAGE_KEY)!)).toEqual({ ...ALL_ON, subagentApproval: false });
    expect(toggle("Bot haber verdiğinde").getAttribute("aria-checked")).toBe("true");
    await act(async () => { toggle("Bot haber verdiğinde").click(); });
    expect(prefs.getNotificationPreferences()).toEqual({ subagentApproval: false, agentNotice: false, dockBadge: true });
    // The phone section (no backend in this test) may announce its own error; only the preferences count here.
    expect([...container.querySelectorAll('[role="alert"]')].filter((el) => !el.closest("[data-phone-card]"))).toEqual([]);
  });

  it("says so when a change cannot be saved", async () => {
    const container = await mount(<Settings />);
    vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => { throw new Error("full"); });
    await act(async () => { container.querySelector<HTMLButtonElement>('[aria-label="Simgede izin sayısı"]')!.click(); });
    expect(container.querySelector('[role="alert"]')!.textContent).toContain("kaydedilemedi");
    expect(container.querySelector('[aria-label="Simgede izin sayısı"]')!.getAttribute("aria-checked")).toBe("false");
  });

  it("says when the system hides the notifications, and asks where it never did", async () => {
    const button = (container: HTMLElement, label: string) => [...container.querySelectorAll("button")].find((el) => el.textContent === label);
    desktop.access.mockResolvedValue("denied");
    const denied = await mount(<Settings />);
    await act(async () => { button(denied, "Ayarları aç")!.click(); });
    expect(desktop.settings).toHaveBeenCalledTimes(1);
    // Allowed there: gone when the person comes back.
    desktop.access.mockResolvedValue("allowed");
    await act(async () => { window.dispatchEvent(new Event("focus")); });
    expect(button(denied, "Ayarları aç")).toBeUndefined();
    desktop.access.mockResolvedValue("unasked");
    const unasked = await mount(<Settings />);
    desktop.access.mockResolvedValue("allowed");
    await act(async () => { button(unasked, "İzin ver")!.click(); });
    expect(desktop.access).toHaveBeenLastCalledWith(true);
    expect(button(unasked, "İzin ver")).toBeUndefined();
  });

  it("follows a change made in another window", async () => {
    const container = await mount(<Settings />);
    window.localStorage.setItem(prefs.NOTIFICATION_STORAGE_KEY, JSON.stringify({ subagentApproval: true, dockBadge: false }));
    await act(async () => { window.dispatchEvent(new StorageEvent("storage", { key: prefs.NOTIFICATION_STORAGE_KEY })); });
    expect(container.querySelector('[aria-label="Simgede izin sayısı"]')!.getAttribute("aria-checked")).toBe("false");
  });
});
