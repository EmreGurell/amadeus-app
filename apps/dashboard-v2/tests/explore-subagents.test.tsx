import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { agentFor, isSearchWorkerAgent } from "@/lib/brand-agent";
import type { Agent } from "@/lib/api";
import type { ChatSubagent, ChatSubagentsResponse } from "@/hooks/use-subagents";
import { SubagentsView } from "@/components/app/subagents-view";

const mocks = vi.hoisted(() => ({ invoke: vi.fn(), request: vi.fn(), action: vi.fn() }));
vi.mock("@tauri-apps/api/core", () => ({ invoke: mocks.invoke }));
vi.mock("@tauri-apps/plugin-opener", () => ({ openUrl: vi.fn() }));
vi.mock("@/lib/api", async (original) => ({ ...await original<object>(),
  apiJsonWithTimeout: mocks.request, apiJson: mocks.action }));
vi.mock("use-stick-to-bottom", () => ({ useStickToBottomContext: () => ({ isAtBottom: true }) }));

const NOW = "2026-10-15T00:00:00Z";
const WORKER = "explore-0123456789";
const real: Agent = { id: "explore-aaaaaaaaaa", name: "Gerçek Gezgin", brand: "claude", engine: null, disabled: false };

function subagent(id: string, state: ChatSubagent["state"], task = "tur bütçesi nerede"): ChatSubagent {
  return { agent_id: id, session_id: `rm-x.~${id}`, task, state, awaiting_approval: false,
    ...(state === "working" ? { active_turn_id: "t1" } : { left_at: NOW }), joined_at: NOW, last_message: "", queued: [] };
}
function data(...subagents: ChatSubagent[]): ChatSubagentsResponse {
  return { room: { id: "rm-x", workdir: "/tmp/x", status: "open", created_at: NOW }, root_agent_id: "brand:claude",
    delivered_seq: 0, pending: [], subagents };
}

let container: HTMLDivElement;
let root: Root;
const render = (node: ReactNode) => act(async () => root.render(node));

beforeEach(() => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  mocks.invoke.mockReset().mockResolvedValue(null);
  mocks.action.mockReset().mockResolvedValue({});
  mocks.request.mockReset().mockResolvedValue({ events: [], messages: [] });
  container = document.createElement("div");
  document.body.append(container);
  root = createRoot(container);
});
afterEach(async () => {
  await act(async () => root.unmount());
  container.remove();
});

describe("search workers in the sub-agent list", () => {
  it("names an unregistered explore- id Arama, and a registered one keeps its own name", () => {
    expect(agentFor([], WORKER).name).toBe("Arama");
    expect(isSearchWorkerAgent(agentFor([], WORKER))).toBe(true);
    expect(agentFor([real], real.id).name).toBe("Gerçek Gezgin");
    expect(isSearchWorkerAgent(agentFor([real], real.id))).toBe(false);
    expect(agentFor([], "explore-nope").name).toBe("explore-nope");
    expect(isSearchWorkerAgent(agentFor([], "explore-nope"))).toBe(false);
  });

  it("shows a running search with a neutral icon and a stop button, not a portrait", async () => {
    await render(<SubagentsView data={data(subagent(WORKER, "working"))} agents={[]} onClose={vi.fn()} onRefresh={vi.fn()} />);
    expect(container.textContent).toContain("Aktif · 1");
    expect(container.querySelector('[aria-label="Arama arama simgesi"]')).not.toBeNull();
    expect(container.querySelector("img")).toBeNull();
    expect(container.querySelector('button[aria-label="Arama botunu durdur"]')).not.toBeNull();
    expect(mocks.invoke).not.toHaveBeenCalled();
  });

  it("folds finished searches into one line and keeps real agents of the same prefix", async () => {
    const other = "explore-bbbbbbbbbb";
    await render(<SubagentsView agents={[real]} onClose={vi.fn()} onRefresh={vi.fn()}
      data={data(subagent(WORKER, "left"), subagent(other, "left"), subagent(real.id, "left", "gerçek iş"),
        subagent("explore-cccccccccc", "failed"))} />);
    const text = container.textContent ?? "";
    expect(text).toContain("2 arama");
    expect(text).toContain("gerçek iş");
    expect(text).toContain("Sonlanan · 2");
    // Only the failed one keeps its row (and so its icon).
    expect(container.querySelectorAll('[aria-label="Arama arama simgesi"]').length).toBe(1);
  });

  it("folds a single finished search too", async () => {
    await render(<SubagentsView agents={[]} onClose={vi.fn()} onRefresh={vi.fn()} data={data(subagent(WORKER, "left"))} />);
    expect(container.textContent).toContain("1 arama");
    expect(container.textContent).toContain("Sonlanan · 0");
  });
});
