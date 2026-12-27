/** @vitest-environment jsdom */
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { AssistantTurn } from "@/components/app/message-parts";
import type { TranscriptItem } from "@/lib/transcript";

vi.mock("@tauri-apps/plugin-opener", () => ({ openUrl: vi.fn() }));

let root: Root | undefined;
let container: HTMLDivElement;

const glob = (extra: Partial<TranscriptItem> = {}): TranscriptItem => ({
  id: "t1", kind: "tool", tool: "mcp__amadeus__glob", input: { pattern: "**/*.log" },
  output: ".gstack/browse-console.log", completed: true, ...extra,
});
const bash = (extra: Partial<TranscriptItem> = {}): TranscriptItem => ({
  id: "b1", kind: "tool", tool: "bash", input: { command: "npm run build" },
  output: "build complete", completed: true, ...extra,
});

async function mount(items: TranscriptItem[]) {
  container = document.createElement("div");
  document.body.append(container);
  root = createRoot(container);
  await act(async () => {
    root!.render(<AssistantTurn turn={{ items }} assistant={{ label: "" }} sending={false} latest={false}
      canRetry={false} approvalPending={[]} decideApproval={vi.fn()} />);
  });
}

describe("a lone generic tool call", () => {
  beforeEach(() => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  });
  afterEach(async () => {
    await act(async () => { root?.unmount(); });
    root = undefined;
    document.body.innerHTML = "";
  });

  it.each([true, false])("shows a timed-out footer after an error event (done=%s)", async (withDone) => {
    await mount([
      { id: "err", kind: "error", text: "tur zaman aşımına uğradı: hareketsizlik süresi 10 dk" },
      ...(withDone ? [{ id: "done", kind: "done" } as TranscriptItem] : []),
    ]);
    expect(container.textContent).toContain("Tur zaman aşımına uğradı");
    expect(container.textContent).not.toContain("Tur tamamlandı");
  });

  it("shows a failed footer if an error is followed by done", async () => {
    await mount([{ id: "err", kind: "error", text: "provider failed" }, { id: "done", kind: "done" }]);
    expect(container.textContent).toContain("Tur başarısız");
    expect(container.textContent).not.toContain("Tur tamamlandı");
  });

  it("keeps a successful footer for a completed turn", async () => {
    await mount([{ id: "done", kind: "done" }]);
    expect(container.textContent).toContain("Tur tamamlandı");
  });

  it("opens an Explore answer as its summary and path:line list, never as raw data", async () => {
    const output = JSON.stringify({ status: "partial", summary: "Yarım kaldı <b>x</b>", findings: [
      { path: "internal/a.go", line: 12, quote: "q", note: "n", verified: true }], exit_reason: "timeout", model: "claude-haiku-5-5" });
    await mount([{ id: "e1", kind: "tool", tool: "mcp__amadeus__Explore", input: { query: "sınır nerede" }, output, completed: true, isError: true }]);
    const text = container.textContent ?? "";
    expect(text).toContain("Projede arandı: sınır nerede");
    expect(text).toContain("internal/a.go:12");
    expect(text).toContain("Yarım kaldı <b>x</b>");
    expect(text).not.toContain("findings");
    expect(container.querySelector("b")).toBeNull();
  });

  it("opens a Workflow answer as its result and log, never as raw data", async () => {
    const output = JSON.stringify({ status: "error", result: { total: 3, note: "<i>x</i>" }, logs: ["ilk adım"], calls: 4, tool_errors: 1, duration_ms: 900, note: "satır 2: hata" });
    await mount([{ id: "w1", kind: "tool", tool: "mcp__amadeus__Workflow", input: { title: "TODO sayımı", script: "return 1" }, output, completed: true, isError: true }]);
    const text = container.textContent ?? "";
    expect(text).toContain("TODO sayımı");
    expect(text).toContain("\"total\": 3");
    expect(text).toContain("ilk adım");
    expect(text).toContain("satır 2: hata");
    expect(text).not.toContain("duration_ms");
    expect(container.querySelector("i")).toBeNull();
  });

  it("keeps an Explore output it cannot read as plain text", async () => {
    await mount([{ id: "e2", kind: "tool", tool: "Explore", input: { query: "q" }, output: "Explore meşgul", completed: true, isError: true }]);
    expect(container.textContent).toContain("Explore meşgul");
  });

  it("renders as a flat collapsed row, not the bordered card with a status badge", async () => {
    await mount([glob()]);

    const text = container.textContent ?? "";
    expect(text).toContain("Dosyalarda ara");
    expect(text).not.toContain("mcp__amadeus__glob");
    // Tool Chips: the row's chip names what the call looked for.
    expect(text).toContain("**/*.log");
    expect(text).not.toContain("Tamamlandı");
    expect(text).not.toContain("Parametreler");
    expect(container.querySelector(".border")).toBeNull();
  });

  it("renders the provided purpose as text and keeps executable markup inert", async () => {
    await mount([bash({ input: { command: "echo ok", description: "<img src=x onerror=alert(1)>" } })]);
    expect(container.textContent).toContain("<img src=x onerror=alert(1)>");
    expect(container.querySelector("img")).toBeNull();
    expect(container.textContent).not.toContain("echo ok");
  });

  it("opens only its result on click, as plain text with no card, never the raw parameters", async () => {
    await mount([{ id: "m1", kind: "tool", tool: "mcp__github__search_issues", completed: true,
      input: { query: "is:open label:bug", sort_order: "created_desc", per_page: 25 }, output: "#12 Giriş ekranı donuyor" }]);

    const trigger = container.querySelector("button")!;
    expect(trigger.getAttribute("aria-expanded")).toBe("false");
    await act(async () => { trigger.click(); });

    expect(trigger.getAttribute("aria-expanded")).toBe("true");
    const output = container.querySelector("[data-tool-output]")!;
    expect(output.textContent).toBe("#12 Giriş ekranı donuyor");
    // No card around it: no title, label, copy button or code block lines.
    expect(container.textContent).not.toContain("Sonuç");
    expect(container.textContent).not.toContain("Kopyala");
    expect(container.querySelector("button[aria-label*='opyala'], code, .border")).toBeNull();
    expect(container.textContent).not.toContain("Parametreler");
    expect(container.textContent).not.toContain("mcp__github__search_issues");
    // No JSON of the input anywhere in the DOM, not even a field name or a value only the input carries.
    const html = container.innerHTML;
    expect(html).not.toContain("sort_order");
    expect(html).not.toContain("\"query\"");
    expect(html).not.toContain("created_desc");
  });

  it("keeps a long result to its line limit", async () => {
    const output = Array.from({ length: 60 }, (_, index) => `satır ${index + 1}`).join("\n");
    await mount([{ id: "m1", kind: "tool", tool: "mcp__github__search_issues", completed: true, input: { query: "x" }, output }]);
    await act(async () => { container.querySelector("button")!.click(); });
    const shown = container.querySelector("[data-tool-output]")!;
    expect(shown.textContent).toContain("satır 40");
    expect(shown.textContent).not.toContain("satır 41");
    expect(shown.textContent).toContain("… 20 satır daha");
    expect(shown.className).toContain("max-h-80");
  });

  it.each([
    ["Read", { file_path: "src/app.ts" }, "     1→export const app = 1;"],
    ["mcp__amadeus__Read", { path: "src/app.ts" }, "export const app = 1;"],
    ["Glob", { pattern: "**/*.ts" }, "src/app.ts"],
    ["Grep", { pattern: "app", path: "src" }, "src/app.ts:1:export const app"],
    ["LS", { path: "src" }, "app.ts"],
    ["mcp__amadeus__glob", { pattern: "**/*.log" }, ".gstack/browse-console.log"],
  ])("does not open a %s that went fine: its path or pattern is the chip and the content is never shown", async (tool, input, output) => {
    await mount([{ id: "r1", kind: "tool", tool, completed: true, input, output }]);
    const row = container.querySelector<HTMLElement>("[data-tool-step]")!;
    expect(row.querySelector("button, [tabindex], [aria-expanded]")).toBeNull();
    await act(async () => { row.querySelector<HTMLElement>(".bui > div")!.click(); });
    expect(container.textContent).not.toContain(output);
    expect(container.querySelector("[data-tool-output]")).toBeNull();
  });

  it("opens a failed read to its error text, plain and without a card", async () => {
    await mount([{ id: "r1", kind: "tool", tool: "Read", completed: true, isError: true,
      input: { file_path: "src/missing.ts" }, output: "File does not exist." }]);
    const trigger = container.querySelector("button")!;
    expect(trigger.getAttribute("aria-expanded")).toBe("true");
    const output = container.querySelector("[data-tool-output]")!;
    expect(output.textContent).toBe("File does not exist.");
    expect(output.className).toContain("text-error");
    expect(container.textContent).not.toContain("Sonuç");
    expect(container.querySelector("code, button[aria-label*='opyala']")).toBeNull();
  });

  it("keeps the full target in the chip's tooltip when the chip shortens it", async () => {
    const path = "/Users/someone/work/project/src/components/deep/file.tsx";
    await mount([{ id: "r1", kind: "tool", tool: "Read", completed: true, input: { file_path: path }, output: "x" }]);
    const chip = container.querySelector<HTMLElement>("[title]")!;
    expect(chip.textContent).toBe("…/deep/file.tsx");
    expect(chip.getAttribute("title")).toBe(path);
  });

  it.each([undefined, "", "  \n"])("cannot be opened when the call returned nothing (output=%j)", async (output) => {
    await mount([glob({ output })]);
    // Nothing to open: the row is plain content, not a button and not in the Tab order.
    const row = container.querySelector<HTMLElement>("[data-tool-step]")!;
    expect(row.querySelector("button, a[href], [tabindex], [aria-expanded]")).toBeNull();
    await act(async () => { row.querySelector<HTMLElement>(".bui > div")!.click(); });
    expect(container.textContent).not.toContain("Sonuç");
    expect(container.textContent).toContain("**/*.log");
  });

  it("starts open when the call failed and shows the error text without parameters", async () => {
    await mount([glob({ isError: true, output: "permission denied" })]);

    expect(container.textContent).toContain("Hata");
    expect(container.querySelector("button")?.getAttribute("aria-expanded")).toBe("true");
    expect(container.textContent).toContain("permission denied");
    expect(container.textContent).not.toContain("Parametreler");
  });

  it("keeps a failed call without output as a closed row that still says it failed", async () => {
    await mount([glob({ isError: true, output: undefined })]);
    expect(container.textContent).toContain("Hata");
    const row = container.querySelector<HTMLElement>("[data-tool-step]")!;
    expect(row.querySelector("button, [tabindex], [aria-expanded]")).toBeNull();
  });

  it("opens terminal output by clicking its row and keeps copy available on hover or focus", async () => {
    const output = "first line\nsecond line";
    await mount([bash({ output })]);

    const trigger = container.querySelector("button")!;
    expect(trigger.getAttribute("aria-expanded")).toBe("false");
    expect(container.textContent).not.toContain("first line");
    await act(async () => { trigger.click(); });
    expect(trigger.getAttribute("aria-expanded")).toBe("true");
    expect(container.textContent).toContain("first line");

    const copyButton = container.querySelector<HTMLButtonElement>("button[aria-label='Terminal çıktısını kopyala']");
    expect(copyButton).not.toBeNull();
    expect(copyButton?.className).toContain("opacity-0");
    expect(copyButton?.className).toContain("group-hover/tool-row:opacity-100");
    expect(copyButton?.closest(".bui")).toBeNull();

    const previousClipboard = Object.getOwnPropertyDescriptor(navigator, "clipboard");
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } });
    try {
      await act(async () => { copyButton!.click(); await Promise.resolve(); });
      expect(writeText).toHaveBeenCalledWith(output);
    } finally {
      if (previousClipboard) Object.defineProperty(navigator, "clipboard", previousClipboard);
      else Reflect.deleteProperty(navigator, "clipboard");
    }
  });

  it("shows a multiline command without a description on one line in the chip and the original on expansion", async () => {
    const command = "printf first\n  && printf second";
    await mount([bash({ input: { command } })]);
    const trigger = container.querySelector("button")!;
    expect(trigger.textContent).toContain("Komut çalıştır");
    const chip = trigger.querySelector<HTMLElement>("[title]")!;
    expect(chip.textContent).toBe("printf first && printf second");
    expect(chip.getAttribute("title")).toBe(command);
    expect(container.querySelector('[aria-label="Komut"]')).toBeNull();
    await act(async () => { trigger.click(); });
    expect(container.querySelector('[aria-label="Komut"]')?.textContent).toBe(command);
  });

  it("opens a command to the command and its output, with no tool or parameter blocks", async () => {
    await mount([bash({ input: { command: "npm run build", description: "Derle", timeout: 120000 } })]);
    const trigger = container.querySelector("button")!;
    expect(trigger.textContent).toContain("Derle");
    expect(trigger.textContent).not.toContain("npm run build");
    await act(async () => { trigger.click(); });
    expect(container.querySelector('[aria-label="Komut"]')?.textContent).toBe("npm run build");
    expect(container.textContent).toContain("build complete");
    expect(container.textContent).not.toContain("Parametreler");
    expect(container.textContent).not.toContain("Araç");
    expect(container.innerHTML).not.toContain("timeout");
    expect(container.innerHTML).not.toContain("120000");
  });

  it("copies the full command from its expanded row", async () => {
    const command = "printf first\n  && printf second";
    await mount([bash({ input: { command } })]);
    await act(async () => { container.querySelector("button")!.click(); });
    const copyButton = container.querySelector<HTMLButtonElement>("button[aria-label='Komutu kopyala']")!;
    const previousClipboard = Object.getOwnPropertyDescriptor(navigator, "clipboard");
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } });
    try {
      await act(async () => { copyButton.click(); await Promise.resolve(); });
      expect(writeText).toHaveBeenCalledWith(command);
    } finally {
      if (previousClipboard) Object.defineProperty(navigator, "clipboard", previousClipboard);
      else Reflect.deleteProperty(navigator, "clipboard");
    }
  });

  it("opens a running command without output to the command alone", async () => {
    await mount([bash({ completed: false, output: undefined })]);
    const trigger = container.querySelector("button")!;
    await act(async () => { trigger.click(); });
    const command = container.querySelector('[aria-label="Komut"]');
    expect(command?.textContent).toBe("npm run build");
    expect(command?.parentElement?.parentElement?.querySelectorAll("pre")).toHaveLength(1);
  });

  it("opens failed terminal output and shows its nonzero exit code in red", async () => {
    await mount([bash({ isError: true, code: "1", output: "command failed" })]);

    const trigger = container.querySelector("button")!;
    expect(trigger.getAttribute("aria-expanded")).toBe("true");
    expect(container.textContent).toContain("çıkış kodu 1");
    expect(container.textContent).toContain("command failed");
  });

  it("treats a nonzero exit code as a failure even when isError is absent", async () => {
    await mount([bash({ code: "2", output: "failed" })]);

    expect(container.querySelector("button")?.getAttribute("aria-expanded")).toBe("true");
    expect(container.textContent).toContain("çıkış kodu 2");
  });

  it("shows edit counts and colored diff lines without a bordered card", async () => {
    await mount([{
      id: "e1", kind: "tool", tool: "edit_file", completed: true,
      input: { file_path: "src/app.ts", old_string: "value = before", new_string: "value = after" },
    }]);

    expect(container.textContent).toContain("src/app.ts");
    expect(container.textContent).toContain("+1");
    expect(container.textContent).toContain("−1");
    await act(async () => { container.querySelector("button")!.click(); });
    expect(container.textContent).toContain("before");
    expect(container.textContent).toContain("after");
    expect(container.querySelector(".border")).toBeNull();
    // Flat +/− rows on a tinted ground, with the changed word marked; no card, title, label or copy button.
    expect(container.querySelector("[data-diff-row='del']")?.textContent).toContain("before");
    expect(container.querySelector("[data-diff-row='add']")?.textContent).toContain("after");
    expect(container.querySelector("[data-diff-row='add']")?.className).toContain("bg-added/15");
    expect(container.querySelector("[data-diff-row='add'] [data-diff-change='add']")?.textContent).toBe("after");
    expect(container.textContent).not.toContain("Sonuç");
    expect(container.textContent).not.toContain("Kopyala");
    expect(container.querySelector("code, button[aria-label*='opyala']")).toBeNull();
    // The sign column stays out of a selection, so selecting the rows copies only their text.
    const sign = container.querySelector("[data-diff-row='add'] > span")!;
    expect(sign.textContent).toBe("+");
    expect(sign.className).toContain("select-none");
  });

  it("opens a failed edit to its error text without a diff", async () => {
    await mount([{ id: "e1", kind: "tool", tool: "Edit", completed: true, isError: true, output: "old_string not found",
      input: { file_path: "src/app.ts", old_string: "before", new_string: "after" } }]);
    expect(container.querySelector("button")!.getAttribute("aria-expanded")).toBe("true");
    expect(container.querySelector("[data-tool-output]")?.textContent).toBe("old_string not found");
    expect(container.querySelector("[data-diff-row]")).toBeNull();
  });

  // H3.1f-2: a native main chat turn streams the loop's own names and input fields (path, not file_path).
  it("draws the native loop's Edit and Write calls as file change cards", async () => {
    await mount([{
      id: "e1", kind: "tool", tool: "Edit", callId: "call_e", completed: true, output: "ok",
      input: { path: "src/app.ts", old_string: "before", new_string: "after" },
    }]);
    expect(container.textContent).toContain("src/app.ts");
    expect(container.textContent).toContain("+1");
    expect(container.textContent).toContain("−1");
    await act(async () => { root?.unmount(); });
    document.body.innerHTML = "";
    await mount([{
      id: "w1", kind: "tool", tool: "Write", callId: "call_w", completed: true, output: "ok",
      input: { path: "notes/yeni.txt", content: "satır bir\nsatır iki" },
    }]);
    expect(container.textContent).toContain("notes/yeni.txt");
    expect(container.textContent).toContain("+2");
    await act(async () => { container.querySelector("button")!.click(); });
    // A write is its lines as added rows, with no heading over them.
    expect(container.textContent).not.toContain("Yazılan içerik");
    expect([...container.querySelectorAll("[data-diff-row='add']")].map((row) => row.textContent))
      .toEqual(["+satır bir", "+satır iki"]);
  });

  it("draws the native loop's Bash and Read calls as their quiet rows", async () => {
    await mount([
      { id: "b1", kind: "tool", tool: "Bash", callId: "c1", completed: true, input: { command: "ls" }, output: "a.txt" },
      { id: "r1", kind: "tool", tool: "Read", callId: "c2", completed: true, input: { path: "a.txt" }, output: "x" },
    ]);
    expect(container.textContent).toContain("2 araç tamamlandı");
    await act(async () => { container.querySelector("button")!.click(); });
    expect(container.textContent).toContain("Komut çalıştır");
    expect(container.textContent).toContain("Dosya oku");
    expect(container.textContent).not.toContain("Araç kullan");
  });
});
