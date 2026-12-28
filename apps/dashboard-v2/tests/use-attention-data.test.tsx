/** @vitest-environment jsdom */
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { useAttentionData } from "@/hooks/use-attention-data";

const api = vi.hoisted(() => ({ apiJson: vi.fn() }));
vi.mock("@/lib/api", () => ({ apiJson: api.apiJson }));

let root: Root | undefined;
let latest: ReturnType<typeof useAttentionData>;

function Probe({ open }: { open: boolean }) {
  latest = useAttentionData(open);
  return null;
}

async function mount(open: boolean) {
  const container = document.createElement("div");
  document.body.append(container);
  root = createRoot(container);
  await act(async () => { root!.render(<Probe open={open} />); });
}

describe("useAttentionData", () => {
  beforeEach(() => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    vi.useFakeTimers();
    api.apiJson.mockReset();
  });
  afterEach(async () => {
    await act(async () => { root?.unmount(); });
    root = undefined;
    document.body.innerHTML = "";
    vi.useRealTimers();
  });

  it("reads nothing while closed", async () => {
    await mount(false);
    expect(api.apiJson).not.toHaveBeenCalled();
    expect(latest.rules.kind).toBe("loading");
  });

  it("reads the sources when opened and keeps them fresh", async () => {
    api.apiJson.mockImplementation(async (_target: string, _method: string, path: string) => path.startsWith("/rules/runs") ? { days: [], rules: {} } : []);
    await mount(true);
    expect(api.apiJson.mock.calls.map((call) => `${call[0]} ${call[2].split("?")[0]}`).sort()).toEqual([
      "backend /rules", "backend /rules/runs/summary", "gateway /v1/chat/turns", "gateway /v1/memory/pending",
    ]);
    expect(latest.rules).toEqual({ kind: "ready", value: [] });
    await act(async () => { await vi.advanceTimersByTimeAsync(15_000); });
    expect(api.apiJson).toHaveBeenCalledTimes(8);
  });

  it("reports a source that failed as an error and still reads the others", async () => {
    api.apiJson.mockImplementation(async (target: string) => {
      if (target === "gateway") throw new Error("down");
      return [];
    });
    await mount(true);
    expect(latest.memoryProposals).toEqual({ kind: "error" });
    expect(latest.rules.kind).toBe("ready");
  });

  it("does not show the previous reading while a reopened list reads again", async () => {
    api.apiJson.mockResolvedValue([]);
    await mount(true);
    expect(latest.rules.kind).toBe("ready");
    await act(async () => { root!.render(<Probe open={false} />); });
    api.apiJson.mockImplementation(() => new Promise(() => {}));
    await act(async () => { root!.render(<Probe open />); });
    expect(latest.rules).toEqual({ kind: "loading" });
    expect(latest.memoryProposals).toEqual({ kind: "loading" });
  });

  it("keeps a newer reading when an older, slower one answers last", async () => {
    const pending: Array<(value: unknown) => void> = [];
    let call = 0;
    api.apiJson.mockImplementation((_target: string, _method: string, path: string) => {
      const generation = Math.floor(call++ / 4);
      if (generation === 0) return new Promise((resolve) => { pending.push(resolve); });
      return Promise.resolve(path.startsWith("/rules/runs") ? { days: [], rules: {} } : [{ id: generation }]);
    });
    await mount(true);
    expect(latest.rules.kind).toBe("loading");
    // The first read is still out when the next refresh starts and finishes.
    await act(async () => { await vi.advanceTimersByTimeAsync(15_000); });
    expect(latest.rules).toEqual({ kind: "ready", value: [{ id: 1 }] });
    await act(async () => { pending.forEach((resolve) => resolve([{ id: 0 }])); await Promise.resolve(); });
    expect(latest.rules).toEqual({ kind: "ready", value: [{ id: 1 }] });
    expect(latest.memoryProposals).toEqual({ kind: "ready", value: [{ id: 1 }] });
  });

  it("reads this Mac's turns and keeps only the ones that wait for a permission", async () => {
    api.apiJson.mockImplementation(async (_target: string, _method: string, path: string) => {
      if (path === "/v1/chat/turns") return [
        { turn_id: "a", session_id: "gs", cli_session_id: "cli-1", brand: "claude", awaiting_approval: { count: 2, kinds: ["bash"] } },
        { turn_id: "b", cli_session_id: "cli-2", brand: "claude", awaiting_approval: { count: 0, kinds: [] } },
        { turn_id: "c", cli_session_id: "cli-3", brand: "codex", awaiting_approval: { count: 0, kinds: [] } },
      ];
      return path.startsWith("/rules/runs") ? { days: [], rules: {} } : [];
    });
    await mount(true);
    expect(latest.remoteApprovals).toEqual({ kind: "ready", value: { unreachable: [], pending: [], turns: [
      { target: "local", targetName: "Bu bilgisayar", turnId: "a", sessionId: "gs", cliSessionId: "cli-1", brand: "claude", count: 2 }] } });
  });

  it("names a gateway that did not answer instead of reading it as nothing waiting", async () => {
    api.apiJson.mockImplementation(async (_target: string, _method: string, path: string) => {
      if (path === "/v1/chat/turns") throw new Error("down");
      return path.startsWith("/rules/runs") ? { days: [], rules: {} } : [];
    });
    await mount(true);
    expect(latest.remoteApprovals).toEqual({ kind: "ready", value: { turns: [], unreachable: ["Bu bilgisayar"], pending: [] } });
  });

  it("treats a gateway that reports turns without permission counts as unknown, not as nothing waiting", async () => {
    api.apiJson.mockImplementation(async (_target: string, _method: string, path: string) => {
      if (path === "/v1/chat/turns") return [{ turn_id: "old", cli_session_id: "c", brand: "claude" }];
      return path.startsWith("/rules/runs") ? { days: [], rules: {} } : [];
    });
    await mount(true);
    expect(latest.remoteApprovals).toEqual({ kind: "ready", value: { turns: [], unreachable: ["Bu bilgisayar"], pending: [] } });
  });

  it("publishes each source on its own: a gateway that never answers does not hold the others in loading", async () => {
    api.apiJson.mockImplementation((_target: string, _method: string, path: string) => {
      if (path === "/v1/chat/turns") return new Promise(() => {});
      return Promise.resolve(path.startsWith("/rules/runs") ? { days: [], rules: {} } : []);
    });
    await mount(true);
    expect(latest.rules).toEqual({ kind: "ready", value: [] });
    expect(latest.memoryProposals).toEqual({ kind: "ready", value: [] });
    expect(latest.remoteApprovals).toEqual({ kind: "loading" });
  });

  it("publishes one server's answer while another is still being read", async () => {
    const servers = await import("@/lib/connection-client");
    vi.spyOn(servers, "knownServers").mockReturnValue({ default_env: "local", servers: [
      { id: "srv", name: "Ofis", url: "https://x", signed_in: true }] });
    let releaseServer!: (value: unknown) => void;
    api.apiJson.mockImplementation((target: string, _method: string, path: string, _body?: unknown, _timeout?: number, _key?: string, remote?: string) => {
      if (path === "/v1/chat/turns") {
        if (remote === "srv") return new Promise((resolve) => { releaseServer = resolve; });
        return Promise.resolve([{ turn_id: "t", awaiting_approval: { count: 1, kinds: ["bash"] } }]);
      }
      return Promise.resolve(path.startsWith("/rules/runs") ? { days: [], rules: {} } : []);
    });
    await mount(true);
    expect(latest.remoteApprovals).toMatchObject({ kind: "ready", value: { pending: ["Ofis"], unreachable: [] } });
    expect((latest.remoteApprovals as { value: { turns: unknown[] } }).value.turns).toHaveLength(1);
    await act(async () => { releaseServer([]); });
    expect(latest.remoteApprovals).toMatchObject({ kind: "ready", value: { pending: [] } });
    vi.restoreAllMocks();
  });

  it("forgets a server that left the list, so coming back it waits for a fresh answer", async () => {
    const servers = await import("@/lib/connection-client");
    const known = vi.spyOn(servers, "knownServers");
    const office = { id: "srv", name: "Ofis", url: "https://x", signed_in: true };
    known.mockReturnValue({ default_env: "local", servers: [office] });
    let serverReads = 0;
    let localReads = 0;
    api.apiJson.mockImplementation((_target: string, _method: string, path: string, _body?: unknown, _timeout?: number, _key?: string, remote?: string) => {
      if (path === "/v1/chat/turns") {
        // After the first round every read is slow, so only the membership change can update what is shown.
        if (remote !== "srv") return ++localReads === 1 ? Promise.resolve([]) : new Promise(() => {});
        return ++serverReads === 1 ? Promise.resolve([{ turn_id: "old", awaiting_approval: { count: 2, kinds: ["bash"] } }]) : new Promise(() => {});
      }
      return Promise.resolve(path.startsWith("/rules/runs") ? { days: [], rules: {} } : []);
    });
    await mount(true);
    expect((latest.remoteApprovals as { value: { turns: unknown[] } }).value.turns).toHaveLength(1);
    known.mockReturnValue({ default_env: "local", servers: [] });
    await act(async () => { await vi.advanceTimersByTimeAsync(15_000); });
    expect(latest.remoteApprovals).toMatchObject({ kind: "ready", value: { turns: [], pending: [] } });
    known.mockReturnValue({ default_env: "local", servers: [office] });
    await act(async () => { await vi.advanceTimersByTimeAsync(15_000); });
    expect(latest.remoteApprovals).toMatchObject({ kind: "ready", value: { turns: [], pending: ["Ofis"] } });
    vi.restoreAllMocks();
  });

  it("stops polling when closed", async () => {
    api.apiJson.mockResolvedValue([]);
    await mount(true);
    await act(async () => { root!.render(<Probe open={false} />); });
    api.apiJson.mockClear();
    await act(async () => { await vi.advanceTimersByTimeAsync(60_000); });
    expect(api.apiJson).not.toHaveBeenCalled();
  });
});
