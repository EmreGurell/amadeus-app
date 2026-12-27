/** @vitest-environment jsdom */
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import TaskRows, { type TaskRow } from "@/components/beautiful-ui/task-rows";
import { AssistantTurn } from "@/components/app/message-parts";
import { AutomationRuns } from "@/components/app/automations/automation-runs";
import type { RuleRun } from "@/lib/api";
import type { TranscriptItem } from "@/lib/transcript";

const apiJson = vi.hoisted(() => vi.fn());
vi.mock("@tauri-apps/plugin-opener", () => ({ openUrl: vi.fn() }));
vi.mock("@/lib/api", async (importOriginal) => ({ ...(await importOriginal<typeof import("@/lib/api")>()), apiJson }));

let root: Root | undefined;
let container: HTMLDivElement;

async function render(node: React.ReactNode) {
  await act(async () => { root!.render(node); });
}

const row = (id: string, extra: Partial<TaskRow> = {}): TaskRow => ({ id, label: `Görev ${id}`, status: "pending", ...extra });
const rowOf = (id: string) => container.querySelector<HTMLElement>(`[data-task-row='${id}']`)!;
const rowButton = (id: string) => rowOf(id).querySelector<HTMLButtonElement>("button")!;
const click = async (node: Element) => { await act(async () => { (node as HTMLElement).click(); }); };

beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  apiJson.mockReset();
  container = document.createElement("div");
  document.body.append(container);
  root = createRoot(container);
});
afterEach(async () => {
  await act(async () => { root?.unmount(); });
  root = undefined;
  document.body.innerHTML = "";
});

describe("Task Rows", () => {
  it("draws every status from props, with a real failed state and a pill override", async () => {
    await render(<TaskRows rows={[
      row("a", { status: "pending", step: 1 }),
      row("b", { status: "running", step: 2, meta: "12s" }),
      row("c", { status: "done" }),
      row("d", { status: "failed" }),
      row("e", { status: "stopped" }),
      row("f", { status: "running", pill: "Onay bekliyor", pillTone: "orange", still: true }),
    ]} />);
    expect(container.querySelectorAll("[data-task-row]")).toHaveLength(6);
    expect(rowOf("a").dataset.status).toBe("pending");
    expect(rowOf("a").textContent).toContain("1");
    // Pending and running have no pill: the ring shows them and a screen reader hears the word.
    expect(rowOf("a").querySelector("[data-task-pill]")).toBeNull();
    expect(rowOf("a").querySelector(".sr-only")!.textContent).toBe("Bekliyor");
    expect(rowOf("b").querySelector("[data-task-spinner]")).not.toBeNull();
    expect(rowOf("b").querySelector("[data-task-meta]")!.textContent).toBe("12s");
    expect(rowOf("c").querySelector("[data-task-pill]")!.textContent).toBe("Tamamlandı");
    expect(rowOf("d").querySelector("[data-task-pill]")!.textContent).toBe("Başarısız");
    expect(rowOf("d").querySelector("[data-task-pill]")!.className).toContain("text-red");
    expect(rowOf("e").querySelector("[data-task-pill]")!.textContent).toBe("Durduruldu");
    expect(rowOf("f").querySelector("[data-task-pill]")!.textContent).toBe("Onay bekliyor");
    expect(rowOf("f").querySelector("[data-task-spinner]")).toBeNull();
    // No demo script: nothing changes on its own.
    expect(container.textContent).not.toContain("vendor");
  });

  it("plays the entrance only for rows that arrive after mount", async () => {
    await render(<TaskRows rows={[row("a"), row("b")]} />);
    expect(rowOf("a").style.animation).toBe("");
    await render(<TaskRows rows={[row("a", { status: "done" }), row("b"), row("c")]} />);
    expect(rowOf("a").style.animation).toBe("");
    expect(rowOf("c").style.animation).toContain("fade-up");
    // A status that changed after mount pops its pill in; an unchanged one does not.
    expect(rowOf("a").querySelector<HTMLElement>("[data-task-pill]")!.style.animation).toContain("fade-in");
  });

  it("expands a row to its detail and keeps the reader's choice; a row without detail is no toggle", async () => {
    const onToggleRow = vi.fn();
    await render(<TaskRows onToggleRow={onToggleRow} rows={[
      row("a", { detail: <p>uygulama detayı</p> }),
      row("b", { details: [{ label: "Okundu", meta: "3 dosya" }], open: true }),
      row("c"),
    ]} />);
    expect(rowButton("a").getAttribute("aria-expanded")).toBe("false");
    expect(rowOf("a").textContent).not.toContain("uygulama detayı");
    await click(rowButton("a"));
    expect(rowButton("a").getAttribute("aria-expanded")).toBe("true");
    expect(rowOf("a").textContent).toContain("uygulama detayı");
    expect(onToggleRow).toHaveBeenCalledWith("a", true);
    expect(rowOf("b").textContent).toContain("3 dosya");
    // A row that neither opens nor navigates is plain content: no button, nothing in the Tab order.
    expect(rowOf("c").querySelector("button, a[href], [tabindex], [aria-expanded]")).toBeNull();
    expect(rowOf("c").textContent).toContain("Görev c");
    expect(rowOf("c").querySelector(".sr-only")!.textContent).toBe("Bekliyor");
  });

  it("a row can open something else, and carries an action and app content outside the scope", async () => {
    const onClick = vi.fn();
    const stop = vi.fn();
    await render(<TaskRows rows={[row("a", {
      status: "running", onClick, leading: <span data-avatar="">A</span>,
      action: <button type="button" aria-label="Durdur" onClick={stop}>■</button>,
    })]} />);
    await click(rowButton("a"));
    expect(onClick).toHaveBeenCalledTimes(1);
    expect(rowButton("a").hasAttribute("aria-expanded")).toBe(false);
    await click(container.querySelector('[aria-label="Durdur"]')!);
    expect(stop).toHaveBeenCalledTimes(1);
    expect(onClick).toHaveBeenCalledTimes(1);
    // The avatar and the action are app content: no `.bui` ancestor redefines their --surface / --accent.
    expect(container.querySelector("[data-avatar]")!.closest(".bui")).toBeNull();
    expect(container.querySelector('[aria-label="Durdur"]')!.closest(".bui")).toBeNull();
    expect(rowOf("a").querySelector(".bui")).not.toBeNull();
  });

  it("folds under its header", async () => {
    await render(<TaskRows header="Görevler · 1/2" headerMeta="Çalışıyor" rows={[row("a"), row("b")]} />);
    const header = [...container.querySelectorAll("button")].find((node) => node.textContent?.includes("Görevler · 1/2"))!;
    expect(header.textContent).toContain("Çalışıyor");
    expect(header.getAttribute("aria-expanded")).toBe("true");
    await click(header);
    expect(header.getAttribute("aria-expanded")).toBe("false");
  });
});

describe("todo list as Task Rows", () => {
  const todo = (extra: Partial<TranscriptItem> = {}): TranscriptItem => ({
    id: "todo-1", kind: "tool", tool: "TodoWrite", completed: true,
    input: { todos: [
      { content: "Şemayı oku", status: "completed", activeForm: "Şema okunuyor" },
      { content: "Testleri yaz", status: "in_progress", activeForm: "Testler yazılıyor" },
      { content: "Raporla", status: "pending", activeForm: "Raporlanıyor" },
    ] },
    ...extra,
  });
  const mountTurn = (items: TranscriptItem[], sending: boolean) => render(<AssistantTurn turn={{ items }}
    assistant={{ label: "" }} sending={sending} latest canRetry={false} approvalPending={[]} decideApproval={vi.fn()} />);

  it("draws Görevler · x/y with each item's state, the running one by its active form", async () => {
    await mountTurn([todo()], true);
    expect(container.textContent).toContain("Görevler · 1/3");
    expect(container.querySelector("[data-task-rows]")!.getAttribute("aria-label")).toBe("Görevler");
    const rows = [...container.querySelectorAll<HTMLElement>("[data-task-row]")];
    expect(rows.map((node) => node.dataset.status)).toEqual(["done", "running", "pending"]);
    expect(rows[1]!.textContent).toContain("Testler yazılıyor");
    expect(rows[2]!.textContent).toContain("Raporla");
    expect(rows[1]!.querySelector("[data-task-spinner]")).not.toBeNull();
  });

  it("marks a finished item by its check alone: no Tamamlandı pill, the word kept for screen readers", async () => {
    await mountTurn([todo()], true);
    const done = container.querySelector<HTMLElement>("[data-task-row][data-status='done']")!;
    expect(done.querySelector("[data-task-pill]")).toBeNull();
    expect(done.querySelector(".sr-only")!.textContent).toBe("Tamamlandı");
    expect(container.querySelectorAll("[data-task-pill]")).toHaveLength(0);
  });

  it("a todo left in progress by an earlier turn holds still, and a running call says so", async () => {
    await mountTurn([todo()], false);
    expect(container.querySelector("[data-task-spinner]")).toBeNull();
    await act(async () => { root?.unmount(); });
    root = createRoot(container);
    await mountTurn([todo({ completed: false })], true);
    expect(container.querySelector("[data-todo-status]")!.textContent).toBe("Çalışıyor");
  });
});

describe("automation runs as Task Rows", () => {
  const run = (extra: Partial<RuleRun> = {}) => ({
    id: 4, rule_id: 1, task_id: 7, task_status: "done", task_updated_at: "now", task_error: null, detail: null,
    fired_at: "2026-10-01T09:00:00Z", outcome: "created", origin: "manual", ...extra,
  }) as unknown as RuleRun;
  const mountRuns = (items: RuleRun[]) => render(<AutomationRuns items={items} loading={false} hasMore={false} error={null}
    onLoadMore={vi.fn()} onOpenTask={vi.fn()} onOpenResult={vi.fn()} />);

  it("shows the outcome as badge and pill, and the output when opened", async () => {
    apiJson.mockResolvedValue({ output_preview: "Rapor hazır", output_truncated: false, error_preview: "", error_truncated: false });
    await mountRuns([run(), run({ id: 5, task_status: "error", task_error: "patladı" })]);
    expect(rowOf("4").textContent).toContain("Elle");
    expect(rowOf("4").querySelector("[data-task-meta]")!.textContent).toBe("#7");
    expect(rowOf("5").dataset.status).toBe("failed");
    expect(rowOf("5").querySelector("[data-task-pill]")!.className).toContain("text-red");
    await click(rowButton("4"));
    expect(rowButton("4").getAttribute("aria-expanded")).toBe("true");
    expect(rowOf("4").textContent).toContain("Rapor hazır");
    expect(rowOf("4").textContent).toContain("Görevi incele");
  });

  it("a run still working spins and has nothing to fetch until opened", async () => {
    await mountRuns([run({ task_status: "running" })]);
    expect(rowOf("4").dataset.status).toBe("running");
    expect(apiJson).not.toHaveBeenCalled();
  });
});
