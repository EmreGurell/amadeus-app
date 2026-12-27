import { act } from "react";
import { createRoot } from "react-dom/client";
import { useSubagents, type ChatSubagentsResponse } from "@/hooks/use-subagents";

const mocks = vi.hoisted(() => ({ request: vi.fn() }));
vi.mock("@/lib/api", () => ({ apiJsonWithTimeout: mocks.request }));

function PollHarness({ agentId, brand }: { agentId: string; brand: string }) {
  const { data } = useSubagents({ agentId, agentBrand: brand, cliSessionId: null,
    heartbeatSessionId: "chat-s", turnActive: false });
  return <div>{data.subagents[0]?.approvals?.[0]?.id}</div>;
}

describe("shared subagent polling", () => {
  beforeEach(() => {
    vi.useFakeTimers();
    mocks.request.mockReset();
    globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  });
  afterEach(() => { vi.useRealTimers(); });

  it.each([['coder', 'claude'], ['coder', 'codex'], ['coder', 'ollama'], ['brand:codex', 'codex'], ['brand:claude', 'claude']])(
    "keeps permissions visible for %s/%s with one existing polling request", async (agentId, brand) => {
      const response: ChatSubagentsResponse = { room: null, root_agent_id: agentId, delivered_seq: 0, pending: [], subagents: [
        { agent_id: "worker", session_id: "worker-s", state: "done", awaiting_approval: true, task: "work", queued: [],
          joined_at: new Date().toISOString(), last_message: "", approvals: [{ id: "pending", tool: "bash", summary: "go build", created_at: new Date().toISOString() }] },
      ] };
      mocks.request.mockResolvedValue(response);
      const container = document.createElement("div");
      const root = createRoot(container);
      try {
        await act(async () => root.render(<PollHarness agentId={agentId} brand={brand} />));
        expect(container.textContent).toBe("pending");
        expect(mocks.request).toHaveBeenCalledTimes(1);
        expect(mocks.request.mock.calls[0].slice(0, 3)).toEqual(["gateway", "GET", "/v1/chat/subagents?session_id=chat-s"]);
        await act(async () => { vi.advanceTimersByTime(3_000); });
        expect(mocks.request).toHaveBeenCalledTimes(2);
      } finally { act(() => root.unmount()); }
    },
  );
});

it("M10105 exposes initial loading, failure, last success and a stale snapshot until recovery", async () => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  mocks.request.mockReset();
  const warn = vi.spyOn(console, "warn").mockImplementation(() => undefined);
  let resolve!: (response: ChatSubagentsResponse) => void;
  let reject!: (error: Error) => void;
  mocks.request.mockImplementation(() => new Promise<ChatSubagentsResponse>((yes, no) => { resolve = yes; reject = no; }));
  let state!: ReturnType<typeof useSubagents>;
  function Harness({ session = "query-session" }: { session?: string }) {
    state = useSubagents({ agentId: null, agentBrand: null, cliSessionId: session,
      heartbeatSessionId: null, turnActive: false });
    return null;
  }
  const root = createRoot(document.createElement("div"));
  const empty: ChatSubagentsResponse = { room: null, root_agent_id: "", delivered_seq: 0, pending: [], subagents: [] };
  try {
    await act(async () => root.render(<Harness />));
    expect(state.loading).toBe(true);
    expect(state.error).toBeNull();
    expect(state.lastSuccessAt).toBeNull();
    await act(async () => reject(new Error("gateway unavailable")));
    expect(state.loading).toBe(false);
    expect(state.error).toBe("gateway unavailable");
    expect(state.lastSuccessAt).toBeNull();
    act(() => state.refresh());
    const before = Date.now();
    const response: ChatSubagentsResponse = { ...empty, subagents: [{ agent_id: "worker", session_id: "child-session",
      task: "work", state: "working", awaiting_approval: false, joined_at: "2026-10-19T00:00:00Z", last_message: "", queued: [] }] };
    await act(async () => resolve(response));
    expect(state.loading).toBe(false);
    expect(state.error).toBeNull();
    expect(state.lastSuccessAt).toBeGreaterThanOrEqual(before);
    const success = state.lastSuccessAt;
    act(() => state.refresh());
    await act(async () => reject(new Error("refresh failed")));
    expect(state.data.subagents[0].state).toBe("working");
    expect(state.error).toBe("refresh failed");
    expect(state.lastSuccessAt).toBe(success);
    act(() => state.refresh());
    await act(async () => resolve(empty));
    expect(state.data.subagents).toEqual([]);
    expect(state.error).toBeNull();
    // A different session cannot inherit a snapshot, an error or a success time.
    await act(async () => root.render(<Harness session="other-session" />));
    expect(state.data.subagents).toEqual([]);
    expect(state.loading).toBe(true);
    expect(state.error).toBeNull();
    expect(state.lastSuccessAt).toBeNull();
  } finally { act(() => root.unmount()); warn.mockRestore(); }
});
