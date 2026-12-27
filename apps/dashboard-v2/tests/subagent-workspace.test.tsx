import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { renderToStaticMarkup } from "react-dom/server";
import { SubagentsView } from "@/components/app/subagents-view";
import type { ChatSubagent, ChatSubagentsResponse } from "@/hooks/use-subagents";
import { parseSubagentWorkspace, type SubagentWorkspace } from "@/lib/subagent-workspace";

const mocks = vi.hoisted(() => ({ invoke: vi.fn(), request: vi.fn(), action: vi.fn() }));
vi.mock("@tauri-apps/api/core", () => ({ invoke: mocks.invoke }));
vi.mock("@tauri-apps/plugin-opener", () => ({ openUrl: vi.fn() }));
vi.mock("@/lib/api", async (original) => ({ ...await original<object>(),
  apiJsonWithTimeout: mocks.request, apiJson: mocks.action }));
vi.mock("@/lib/desktop-bridge", () => ({ notifySubagentApproval: vi.fn().mockResolvedValue(undefined),
  setSubagentApprovalBadge: vi.fn().mockResolvedValue(undefined) }));
vi.mock("use-stick-to-bottom", () => ({ useStickToBottomContext: () => ({ isAtBottom: true }) }));

const NOW = "2026-12-16T00:00:00Z";
function ws(over: Partial<SubagentWorkspace> = {}): SubagentWorkspace {
  return { branch: "amadeus/sub-a", state: "finished", commits_ahead: 2, files_changed: 3, merged: false, ...over };
}
function sub(workspace?: unknown): ChatSubagent {
  return { agent_id: "a", session_id: "rm-1.a", task: "a", state: "done", awaiting_approval: false,
    joined_at: NOW, last_message: "", queued: [], ...(workspace === undefined ? {} : { workspace: workspace as SubagentWorkspace }) };
}
function response(subagent: ChatSubagent): ChatSubagentsResponse {
  return { room: { id: "rm-1", status: "open", created_at: NOW }, root_agent_id: "hera", delivered_seq: 0, pending: [],
    subagents: [subagent], subagents_usage_total: null, usage_since: null };
}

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

const view = (s: ChatSubagent) => <SubagentsView data={response(s)} agents={[]} onClose={vi.fn()} onRefresh={vi.fn()} />;
// On this line the row is a one-line Task Row: the copy is told in its tooltip.
const line = () => {
  const title = [...container.querySelectorAll("[title]")].map((el) => el.getAttribute("title") ?? "")
    .find((value) => value.includes("Ayrı kopya"));
  if (!title) return null;
  return { textContent: title.split("\n").find((part) => part.startsWith("Ayrı kopya")), getAttribute: () => title };
};

describe("sub-agent workspace line", () => {
  it.each([
    [ws(), "Ayrı kopya · 2 commit · birleştirilmedi"],
    [ws({ commits_ahead: 1 }), "Ayrı kopya · 1 commit · birleştirilmedi"],
    [ws({ commits_ahead: null }), "Ayrı kopya · birleştirilmedi"],
    [ws({ state: "active" }), "Ayrı kopya · 2 commit · birleştirilmedi"],
    [ws({ merged: true }), "Ayrı kopya · 2 commit · birleştirildi"],
    [ws({ merged: true, commits_ahead: null }), "Ayrı kopya · birleştirildi"],
    [ws({ merged: null }), "Ayrı kopya · 2 commit"],
    [ws({ merged: null, commits_ahead: null }), "Ayrı kopya"],
    [ws({ state: "removed" }), "Ayrı kopya · temizlendi"],
    [ws({ state: "broken", commit_error: "bad ref" }), "Ayrı kopya · kopyada sorun var"],
  ])("renders %j as %s", async (workspace, text) => {
    await render(view(sub(workspace)));
    expect(line()?.textContent).toBe(text);
    expect(line()?.getAttribute("title")).toContain("amadeus/sub-a");
  });

  it("adds the commit error to the title of a broken copy", async () => {
    await render(view(sub(ws({ state: "broken", commit_error: "bad ref" }))));
    expect(line()?.getAttribute("title")).toContain("bad ref");
  });

  it("leaves the row's DOM untouched without a workspace", async () => {
    await render(view(sub()));
    const without = container.innerHTML;
    expect(line()).toBeNull();
    expect(without).not.toContain("Ayrı kopya");
    expect(renderToStaticMarkup(view(sub()))).not.toContain("data-subagent-workspace");
  });
});

describe("parseSubagentWorkspace", () => {
  it("accepts the gateway's shape and nulls what is missing", () => {
    expect(parseSubagentWorkspace(ws())).toEqual(ws());
    expect(parseSubagentWorkspace({ branch: "b", state: "active" }))
      .toEqual({ branch: "b", state: "active", commits_ahead: null, files_changed: null, merged: null });
  });
  it("refuses anything that is not a workspace", () => {
    expect(parseSubagentWorkspace(undefined)).toBeUndefined();
    expect(parseSubagentWorkspace(null)).toBeUndefined();
    expect(parseSubagentWorkspace("x")).toBeUndefined();
    expect(parseSubagentWorkspace({ branch: "b", state: "weird" })).toBeUndefined();
    expect(parseSubagentWorkspace({ state: "active" })).toBeUndefined();
  });
});
