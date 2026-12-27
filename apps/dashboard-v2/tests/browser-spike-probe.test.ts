import { describe, expect, it, vi } from "vitest";
import { runBrowserProbe, type ProbeDependencies } from "../src/lib/browser-spike-probe";
function setup(fail = false) {
  const order: string[] = [];
  let version = 0;
  let dropdown = false, manual = false;
  let count = 1, hidden = false, present = false, url = "http://localhost:8765/page", disposed = false;
  const spike = {
    status: vi.fn(async () => ({ count, legacyMainAvailable: disposed, lastError: false, layoutRoundTripP95Ms: 2 })),
    loaded: () => true, loadVersion: vi.fn(() => ++version),
    urlIs: async (expected: string) => url === expected, addressIs: () => true, titleIs: () => true, menuClosed: () => true,
    fixtureReport: () => ({ ready: true, bridgePresent: true, appInvokeAllowed: false, eventInvokeAllowed: false, storagePresent: present, cookiePresent: present }),
    fixture: vi.fn(async (step: string) => {
      order.push(step);
      if (fail && step === "link") throw new Error("private error must not escape");
      if (step === "link" || step === "redirect") url = "http://localhost:8765/next";
      if (step === "spa") url = "http://localhost:8765/spa";
      if (step === "storage-set") present = true;
    }),
    navigate: async (next: string) => { url = next; },
    back: async () => { url = "http://localhost:8765/page"; },
    forward: async () => { url = "http://localhost:8765/next"; }, reload: async () => {},
    overlay: async (value: boolean) => { manual = value; hidden = manual || dropdown; },
    snapshot: async () => ({ hidden, count, legacyMainAvailable: disposed }),
    add: async () => { count++; }, activate: async () => {}, close: async () => { count--; present = false; },
    menu: async () => { order.push("native-menu-open"); },
    dispose: vi.fn(async () => { count = 0; disposed = true; order.push("dispose"); }),
  };
  const deps = {
    mount: async () => spike, url, sleep: vi.fn(async (ms: number) => { order.push(`sleep:${ms}`); }),
    wait: async (fn: () => boolean | Promise<boolean>) => Boolean(await fn()),
    checkpoint: vi.fn(async (name: string) => { order.push(name); }), commands: async () => ({ terminalCommandsSucceed: true, voiceCommandSucceeds: true, previewOpenSucceeds: true }),
    downloads: async () => 5,
    dropdown: vi.fn(async (open: boolean) => { dropdown = open; hidden = manual || dropdown; order.push(`dropdown:${open}`); return true; }),
    resize: vi.fn(async (checkpoint: () => Promise<void>) => { await checkpoint(); return ({ resized: true, restored: true, childX: 10, childY: 80, childWidth: 320, childHeight: 600, slotX: 10, slotY: 80, slotWidth: 320, slotHeight: 600 }); }),
    write: vi.fn(async () => {}),
  } as unknown as ProbeDependencies;
  return { deps, spike, order };
}
describe("automatic browser live probe", () => {
  it("runs the scenario, holds screenshot checkpoints, and persists only finite booleans/numbers after cleanup", async () => {
    const { deps, order } = setup();
    const result = await runBrowserProbe(deps);
    expect(result.completed).toBe(true);
    for (const [key, value] of Object.entries(result)) {
      if (typeof value === "boolean") expect(value, key).toBe(!["legacyMainAvailable", "layoutError"].includes(key));
    }
    expect(result.disposedCount).toBe(0);
    expect(result.commandsAfterDispose).toBe(true);
    expect(deps.write).toHaveBeenCalledExactlyOnceWith(result);
    expect(Object.values(result).every(value => typeof value === "boolean" || (typeof value === "number" && Number.isFinite(value)))).toBe(true);
    for (const name of ["child-visible", "overlay-on", "two-tabs", "after-resize", "disposed"]) {
      expect(order.filter(value => value === name)).toHaveLength(1);
      expect(order[order.indexOf(name) + 1]).toBe("sleep:4000");
    }
    expect(order.indexOf("dropdown:true")).toBeLessThan(order.indexOf("overlay-on"));
    expect(order.indexOf("overlay-on")).toBeLessThan(order.indexOf("dropdown:false"));
    expect(order.indexOf("dispose")).toBeLessThan(order.indexOf("disposed"));
    expect(order).toContain("native-menu-open");
  });
  it("requires a new completed load even when link and back addresses already match", async () => {
    const { deps, spike } = setup();
    let version = 1, complete = true, pending = false, delayedChecks = 0;
    spike.loadVersion = vi.fn(() => version); spike.loaded = () => complete;
    const fixture = spike.fixture.getMockImplementation()!;
    spike.fixture.mockImplementation(async (step: string) => {
      await fixture(step);
      if (step === "link") { complete = false; pending = true; }
      if (step === "redirect") version++;
    });
    const back = spike.back;
    spike.back = async () => { await back(); complete = false; pending = true; };
    const navigate = spike.navigate, forward = spike.forward, reload = spike.reload, add = spike.add;
    spike.navigate = async next => { await navigate(next); version++; };
    spike.forward = async () => { await forward(); version++; };
    spike.reload = async () => { await reload(); version++; };
    spike.add = async () => { await add(); version++; };
    deps.wait = async predicate => {
      if (pending) {
        expect(await predicate()).toBe(false);
        expect(await predicate()).toBe(false);
        complete = true; version++; pending = false; delayedChecks++;
      }
      return Boolean(await predicate());
    };
    const result = await runBrowserProbe(deps);
    expect(delayedChecks).toBe(2);
    expect(result.linkUrlIs).toBe(true); expect(result.backUrlIs).toBe(true);
    expect(result.completed).toBe(true);
  });
  it("requires completion for the expected document as well as a real address match", async () => {
    const { deps, spike } = setup();
    const expected = new URL("/next", deps.url).href;
    // The real address has changed, but the latest finish still belongs to
    // the old document. A stale completion must not satisfy link acceptance.
    spike.loaded = (address?: string) => address !== expected;
    const result = await runBrowserProbe(deps);
    expect(result.linkUrlIs).toBe(false);
    expect(result.backUrlIs).toBe(true);
    expect(result.forwardUrlIs).toBe(false);
    expect(result.reloadUrlIs).toBe(false);
    expect(result.redirectUrlIs).toBe(false);
  });
  it("does not resize while native tracking is still open", async () => {
    const { deps, spike } = setup();
    spike.menuClosed = () => false;
    const result = await runBrowserProbe(deps);
    expect(result.nativeMenuCompleted).toBe(false);
    expect(result.completed).toBe(false);
    expect(result.failureStep).toBe(8);
    expect(deps.resize).not.toHaveBeenCalled();
    expect(spike.dispose).toHaveBeenCalledOnce();
  });
  it("always disposes and records a numeric failure stage without persisting error text", async () => {
    const { deps, spike } = setup(true);
    const result = await runBrowserProbe(deps);
    expect(result.completed).toBe(false);
    expect(result.failureStep).toBeGreaterThan(0);
    expect(spike.dispose).toHaveBeenCalledOnce();
    expect(deps.write).toHaveBeenCalledOnce();
    expect(JSON.stringify(result)).not.toContain("private");
  });
});
