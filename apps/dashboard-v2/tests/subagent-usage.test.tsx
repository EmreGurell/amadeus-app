import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { useSubagents, type ChatSubagent, type ChatSubagentsResponse } from "@/hooks/use-subagents";
import { SubagentsView } from "@/components/app/subagents-view";
import { formatSubagentUsage, parseSubagentUsage, type SubagentUsage } from "@/lib/subagent-usage";

const mocks = vi.hoisted(() => ({ invoke: vi.fn(), request: vi.fn(), action: vi.fn() }));
vi.mock("@tauri-apps/api/core", () => ({ invoke: mocks.invoke }));
vi.mock("@tauri-apps/plugin-opener", () => ({ openUrl: vi.fn() }));
vi.mock("@/lib/api", async (original) => ({ ...await original<object>(),
  apiJsonWithTimeout: mocks.request, apiJson: mocks.action }));
vi.mock("@/lib/desktop-bridge", () => ({ notifySubagentApproval: vi.fn().mockResolvedValue(undefined),
  setSubagentApprovalBadge: vi.fn().mockResolvedValue(undefined) }));
vi.mock("use-stick-to-bottom", () => ({ useStickToBottomContext: () => ({ isAtBottom: true }) }));

const NOW = "2026-12-10T00:00:00Z";
function usage(over: Partial<SubagentUsage> = {}): SubagentUsage {
  return { turns: 3, input_tokens: 12_400, output_tokens: 1_800, cache_read_input_tokens: 0, cost_usd: 0.04, cost_estimated: false, ...over };
}
function sub(id: string, u?: SubagentUsage): ChatSubagent {
  return { agent_id: id, session_id: `rm-1.${id}`, task: id, state: "done", awaiting_approval: false,
    joined_at: NOW, last_message: "", queued: [], ...(u ? { usage: u } : {}) };
}
function response(subagents: ChatSubagent[], total?: SubagentUsage | null): ChatSubagentsResponse {
  return { room: { id: "rm-1", status: "open", created_at: NOW }, root_agent_id: "hera", delivered_seq: 0, pending: [],
    subagents, subagents_usage_total: total, usage_since: null };
}

describe("formatSubagentUsage", () => {
  it("shows turns, tokens and a cost", () => {
    expect(formatSubagentUsage(usage())).toBe("3 tur · 12,4K giriş · 1,8K çıkış · 0,04 $");
  });
  it("marks an estimated cost with ~", () => {
    expect(formatSubagentUsage(usage({ cost_estimated: true }))).toBe("3 tur · 12,4K giriş · 1,8K çıkış · ≥ 0,04 $");
  });
  it("leaves the cost part out when there is none", () => {
    expect(formatSubagentUsage(usage({ cost_usd: null }))).toBe("3 tur · 12,4K giriş · 1,8K çıkış");
  });
  it("shows nothing without data", () => {
    expect(formatSubagentUsage(undefined)).toBeNull();
    expect(formatSubagentUsage(usage({ turns: 0 }))).toBeNull();
  });
});

describe("parseSubagentUsage", () => {
  it("accepts the gateway's shape and refuses anything else", () => {
    expect(parseSubagentUsage(usage())).toEqual(usage());
    expect(parseSubagentUsage({ turns: 1, input_tokens: 5, output_tokens: 2 })).toMatchObject({ turns: 1, cost_usd: null, cost_estimated: false });
    expect(parseSubagentUsage(null)).toBeUndefined();
    expect(parseSubagentUsage("x")).toBeUndefined();
    expect(parseSubagentUsage({ turns: "3" })).toBeUndefined();
    expect(parseSubagentUsage({ turns: -1, input_tokens: 1, output_tokens: 1 })).toBeUndefined();
  });
});

let container: HTMLDivElement;
let root: Root;
async function render(node: ReactNode) {
  await act(async () => root.render(node));
}
beforeEach(() => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  mocks.invoke.mockReset().mockResolvedValue(null);
  mocks.request.mockReset().mockResolvedValue({ events: [], messages: [] });
  container = document.createElement("div");
  document.body.append(container);
  root = createRoot(container);
});
afterEach(async () => {
  await act(async () => root.unmount());
  container.remove();
});

function usageTitles(): string[] {
  return [...container.querySelectorAll("[title]")].map((el) => el.getAttribute("title") ?? "")
    .filter((title) => title.includes(" tur · ")).map((title) => title.split("\n").at(-1)!);
}

describe("sub-agent list usage", () => {
  it("says the usage per sub-agent in the row tooltip and shows the total under the list", async () => {
    const data = response([sub("a", usage()), sub("b", usage({ turns: 1, cost_usd: 0.01, cost_estimated: true })),
      sub("c", usage({ cost_usd: null })), sub("d")], usage({ turns: 7, cost_estimated: true }));
    await render(<SubagentsView data={data} agents={[]} onClose={vi.fn()} onRefresh={vi.fn()} />);
    // On this line the row is a one-line Task Row: the usage is in its tooltip.
    const lines = usageTitles();
    expect(lines).toEqual([
      "3 tur · 12,4K giriş · 1,8K çıkış · 0,04 $",
      "1 tur · 12,4K giriş · 1,8K çıkış · ≥ 0,01 $",
      "3 tur · 12,4K giriş · 1,8K çıkış",
    ]);
    expect(container.querySelector("[data-subagents-usage-total]")?.textContent)
      .toBe("Yardımcı botlar toplamı: 7 tur · 12,4K giriş · 1,8K çıkış · ≥ 0,04 $");
  });

  it("shows nothing when there is no data", async () => {
    await render(<SubagentsView data={response([sub("a")], null)} agents={[]} onClose={vi.fn()} onRefresh={vi.fn()} />);
    expect(usageTitles()).toEqual([]);
    expect(container.querySelector("[data-subagents-usage-total]")).toBeNull();
    await render(<SubagentsView data={response([sub("a")], usage({ turns: 0 }))} agents={[]} onClose={vi.fn()} onRefresh={vi.fn()} />);
    expect(container.querySelector("[data-subagents-usage-total]")).toBeNull();
  });
});

describe("useSubagents usage fields", () => {
  it("passes the gateway's usage through and drops what is not its shape", async () => {
    const raw = { ...response([sub("a", usage()), sub("b")], usage({ turns: 4 })), usage_since: "2026-12-10T09:00:00Z" };
    (raw.subagents[1] as unknown as { usage: unknown }).usage = { turns: "many" };
    mocks.request.mockImplementation((_s, _m, path: string) => Promise.resolve(path.startsWith("/v1/chat/subagents") ? raw : { events: [], messages: [] }));
    let seen: ChatSubagentsResponse | null = null;
    function Probe() {
      seen = useSubagents({ agentId: null, agentBrand: null, cliSessionId: "p1", heartbeatSessionId: null, turnActive: false }).data;
      return null;
    }
    await render(<Probe />);
    expect(seen!.subagents[0].usage).toEqual(usage());
    expect(seen!.subagents[1].usage).toBeUndefined();
    expect(seen!.subagents_usage_total?.turns).toBe(4);
    expect(seen!.usage_since).toBe("2026-12-10T09:00:00Z");
  });
});
