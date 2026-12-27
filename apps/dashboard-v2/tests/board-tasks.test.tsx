import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { BoardTasksSection } from "@/components/app/board-tasks-section";
import { ChatRightPanel } from "@/components/app/chat-right-panel";
import { useSubagents, type ChatSubagentsResponse } from "@/hooks/use-subagents";
import type { Agent } from "@/lib/api";
import { parseBoardTasks } from "@amadeus/chat-core/board-tasks";

const mocks = vi.hoisted(() => ({ invoke: vi.fn(), request: vi.fn() }));
vi.mock("@tauri-apps/api/core", () => ({ invoke: mocks.invoke }));
vi.mock("@tauri-apps/plugin-opener", () => ({ openUrl: vi.fn() }));
vi.mock("@/lib/api", async (original) => ({ ...await original<object>(),
  apiJsonWithTimeout: mocks.request, apiJson: vi.fn() }));
vi.mock("@/lib/desktop-bridge", () => ({ notifySubagentApproval: vi.fn().mockResolvedValue(undefined),
  setSubagentApprovalBadge: vi.fn().mockResolvedValue(undefined) }));
vi.mock("use-stick-to-bottom", () => ({ useStickToBottomContext: () => ({ isAtBottom: true }) }));

const NOW = "2026-12-16T00:00:00Z";
const agents = [{ id: "coder", name: "Kodcu", brand: "", engine: null, disabled: false }] as unknown as Agent[];
const raw = (id: string, status: string, over: object = {}) => ({ id, subject: `Görev ${id}`, status, blockedBy: [], ...over });
const board = (...tasks: object[]) => parseBoardTasks(tasks);

let container: HTMLDivElement;
let root: Root;
async function render(node: ReactNode) { await act(async () => root.render(node)); }
beforeEach(() => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  mocks.invoke.mockReset().mockResolvedValue(null);
  mocks.request.mockReset().mockResolvedValue({ events: [], messages: [] });
  container = document.createElement("div");
  document.body.append(container);
  root = createRoot(container);
});
afterEach(async () => { await act(async () => root.unmount()); container.remove(); });

const rows = () => [...container.querySelectorAll("[data-board-task]")].map((row) => row.getAttribute("data-board-task"));

describe("Görevler section", () => {
  it("renders nothing without tasks", async () => {
    await render(<BoardTasksSection tasks={undefined} agents={agents} />);
    expect(container.innerHTML).toBe("");
    await render(<BoardTasksSection tasks={[]} agents={agents} />);
    expect(container.innerHTML).toBe("");
  });

  it("heading counts done/total and rows go in progress, pending, completed", async () => {
    await render(<BoardTasksSection agents={agents} tasks={board(raw("1", "completed"), raw("2", "pending"), raw("3", "in_progress"), raw("4", "pending"))} />);
    expect(container.querySelector("h3")!.textContent).toBe("Görevler · 1/4");
    expect(container.querySelector("section")!.getAttribute("aria-labelledby")).toBe(container.querySelector("h3")!.id);
    expect(rows()).toEqual(["3", "2", "4", "1"]);
    expect(container.querySelector("ul")).not.toBeNull();
  });

  it("marks each status with text, not colour alone", async () => {
    await render(<BoardTasksSection agents={agents} tasks={board(raw("1", "completed"), raw("2", "pending"), raw("3", "in_progress"))} />);
    const text = (id: string) => container.querySelector(`[data-board-task="${id}"] .sr-only`)!.textContent;
    expect([text("1"), text("2"), text("3")]).toEqual(["Tamamlandı: ", "Bekliyor: ", "Sürüyor: "]);
  });

  it("shows the owner's agent name, nothing for an ownerless task, and the full subject in title", async () => {
    const subject = "Çok uzun bir görev başlığı ".repeat(5).trim();
    await render(<BoardTasksSection agents={agents} tasks={board(raw("1", "pending", { owner: "coder", subject }), raw("2", "pending"))} />);
    const first = container.querySelector('[data-board-task="1"]')!;
    expect(first.textContent).toContain("Kodcu");
    expect(first.querySelector(`[title="${subject}"]`)?.className).toContain("truncate");
    expect(container.querySelector('[data-board-task="2"]')!.querySelectorAll("[title]").length).toBe(1);
  });

  it("an unknown owner id falls back to the id itself", async () => {
    await render(<BoardTasksSection agents={agents} tasks={board(raw("1", "pending", { owner: "ghost" }))} />);
    expect(container.textContent).toContain("ghost");
  });

  it("says what a pending task waits for, and shows activeForm only while in progress", async () => {
    await render(<BoardTasksSection agents={agents} tasks={board(
      raw("1", "pending", { blockedBy: ["2"] }), raw("2", "in_progress", { activeForm: "Test yazıyor", blockedBy: ["9"] }),
      raw("3", "completed", { activeForm: "bitti", blockedBy: ["1"] }))} />);
    expect(container.querySelector('[data-board-task="1"]')!.textContent).toContain("#2 bekleniyor");
    expect(container.querySelector('[data-board-task="2"]')!.textContent).toContain("Test yazıyor");
    expect(container.querySelector('[data-board-task="2"]')!.textContent).not.toContain("bekleniyor");
    expect(container.querySelector('[data-board-task="3"]')!.textContent).not.toContain("bitti");
    expect(container.querySelector('[data-board-task="3"]')!.textContent).not.toContain("bekleniyor");
  });

  it("keeps up to 3 completed tasks open and collapses more behind a keyboard-operable button", async () => {
    await render(<BoardTasksSection agents={agents} tasks={board(raw("1", "completed"), raw("2", "completed"), raw("3", "completed"))} />);
    expect(container.querySelector("button")).toBeNull();
    expect(rows()).toEqual(["1", "2", "3"]);
    await render(<BoardTasksSection agents={agents} tasks={board(raw("1", "completed"), raw("2", "completed"), raw("3", "completed"), raw("4", "completed"), raw("5", "pending"))} />);
    const button = container.querySelector("button")!;
    expect(button.textContent).toBe("Tamamlananlar · 4");
    expect(button.getAttribute("aria-expanded")).toBe("false");
    expect(button.getAttribute("aria-controls")).toBe(container.querySelector("ul")!.id);
    expect(rows()).toEqual(["5"]);
    await act(async () => button.click());
    expect(button.getAttribute("aria-expanded")).toBe("true");
    expect(rows()).toEqual(["5", "1", "2", "3", "4"]);
    await act(async () => button.click());
    expect(rows()).toEqual(["5"]);
  });

  it("long lists scroll inside their own box", async () => {
    await render(<BoardTasksSection agents={agents} tasks={board(...Array.from({ length: 40 }, (_, i) => raw(String(i + 1), "pending")))} />);
    expect(container.querySelector("ul")!.parentElement!.className).toContain("overflow-y-auto");
  });

  it("shows a hostile subject as text only", async () => {
    const hostile = '<img src=x onerror="alert(1)"> **kalın** [a](javascript:alert(1))';
    await render(<BoardTasksSection agents={agents} tasks={board(raw("1", "pending", { subject: hostile }))} />);
    const row = container.querySelector('[data-board-task="1"]')!;
    expect(row.querySelector("img, a, strong, script")).toBeNull();
    expect(row.textContent).toContain(hostile);
  });
});

function panel(subagents: ChatSubagentsResponse, status?: { loading: boolean; error: string | null; lastSuccessAt: number | null }, expanded = false) {
  return <ChatRightPanel workdir={null} project={null} agentId={null} agents={agents}
    git={{ status: null, error: null, loading: false, refresh: vi.fn() }}
    subagents={subagents} subagentsStatus={status} showSubagents={expanded}
    sources={{ agentId: null, kind: "idle", sources: [], connectivity: {} }}
    onOpenCustomize={vi.fn()} onExpandedChange={vi.fn()} onSubagentsRefresh={vi.fn()}
    subagentsOpenAgentId={null} onSubagentOpenHandled={vi.fn()} />;
}
const empty: ChatSubagentsResponse = { room: null, root_agent_id: "", delivered_seq: 0, pending: [], subagents: [] };
const sub = { agent_id: "coder", session_id: "r.coder", task: "iş", state: "working" as const, awaiting_approval: false,
  joined_at: NOW, last_message: "", queued: [] };

describe("right panel with tasks", () => {
  it("a chat without tasks and without sub-agents has no sub-agents card", async () => {
    await render(panel(empty));
    expect(container.textContent).not.toContain("Yardımcı bot");
    expect(container.textContent).not.toContain("görev");
  });

  it("reading the state again moves nothing: the panel and the list look the same while a poll runs", async () => {
    for (const open of [false, true]) for (const data of [empty, { ...empty, subagents: [sub] }]) {
      const shown = async (loading: boolean) => {
        await render(panel(data, { loading, error: null, lastSuccessAt: 1 }, open));
        return container.textContent;
      };
      const rest = await shown(false);
      expect(await shown(true)).toBe(rest);
    }
  });

  it("tasks alone are a reason to show the card, with the one-line summary", async () => {
    await render(panel({ ...empty, tasks: board(raw("1", "in_progress"), raw("2", "pending"), raw("3", "completed")) }));
    expect(container.textContent).toContain("Yardımcı botlar");
    expect(container.querySelector('button[aria-label="Yardımcı botlar görünümünü aç"]')!.textContent).toContain("3 görev · 1 sürüyor");
  });

  it("with sub-agents the card keeps its own text and the summary is a second line", async () => {
    await render(panel({ ...empty, subagents: [sub], tasks: board(raw("1", "pending")) }));
    expect(container.querySelector('button[aria-label="Yardımcı botlar görünümünü aç"]')!.textContent).toContain("1 çalışıyor");
    expect(container.querySelector("[data-board-summary]")!.textContent).toBe("1 görev");
  });

  it("without tasks the card is as before", async () => {
    await render(panel({ ...empty, subagents: [sub] }));
    expect(container.querySelector("[data-board-summary]")).toBeNull();
  });

  it("the list view shows the board above Aktif, also with no sub-agent", async () => {
    await render(panel({ ...empty, tasks: board(raw("1", "pending")) }, undefined, true));
    const html = container.innerHTML;
    expect(container.querySelector("[data-board-tasks]")).not.toBeNull();
    expect(html.indexOf("Görevler")).toBeLessThan(html.indexOf("Aktif"));
  });

  it("the list view without tasks has no board section", async () => {
    await render(panel({ ...empty, subagents: [sub] }, undefined, true));
    expect(container.querySelector("[data-board-tasks]")).toBeNull();
  });
});

describe("polling the board", () => {
  function Harness({ onData }: { onData: (data: ChatSubagentsResponse) => void }) {
    const { data } = useSubagents({ agentId: null, agentBrand: null, cliSessionId: null, heartbeatSessionId: "s", turnActive: false });
    onData(data);
    return null;
  }

  it("passes tasks through, keeps the same list for the same board and the last board when a poll fails", async () => {
    vi.useFakeTimers();
    const warn = vi.spyOn(console, "warn").mockImplementation(() => undefined);
    const seen: ChatSubagentsResponse[] = [];
    try {
      const wire = { ...empty, tasks: [raw("1", "pending", { owner: "coder" }), { bad: true }] };
      mocks.request.mockResolvedValueOnce(wire).mockResolvedValueOnce(JSON.parse(JSON.stringify(wire))).mockRejectedValueOnce(new Error("down"))
        .mockResolvedValueOnce({ ...empty });
      await render(<Harness onData={(data) => seen.push(data)} />);
      const first = seen.at(-1)!.tasks!;
      expect(first).toHaveLength(1);
      expect(first[0]).toMatchObject({ id: "1", owner: "coder" });
      await act(async () => { vi.advanceTimersByTime(20_000); });
      expect(seen.at(-1)!.tasks).toBe(first);
      await act(async () => { vi.advanceTimersByTime(20_000); });
      expect(seen.at(-1)!.tasks).toBe(first);
      await act(async () => { vi.advanceTimersByTime(20_000); });
      expect("tasks" in seen.at(-1)!).toBe(false);
    } finally { vi.useRealTimers(); warn.mockRestore(); }
  });
});
