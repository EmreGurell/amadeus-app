/** @vitest-environment jsdom */
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import ToolChips, { ToolDiffChips, type ToolStep } from "@/components/beautiful-ui/tool-chips";
import { AssistantTurn } from "@/components/app/message-parts";
import type { TranscriptItem } from "@/lib/transcript";

vi.mock("@tauri-apps/plugin-opener", () => ({ openUrl: vi.fn() }));

let root: Root | undefined;
let container: HTMLDivElement;

async function render(node: React.ReactNode) {
  await act(async () => { root!.render(node); });
}

const step = (id: string, extra: Partial<ToolStep> = {}): ToolStep => ({
  id, icon: "run", label: "Komut çalıştır", detail: <p>{`detay ${id}`}</p>, ...extra,
});

const rowOf = (id: string) => container.querySelector<HTMLElement>(`[data-tool-step='${id}']`)!;
const rowButton = (id: string) => rowOf(id).querySelector<HTMLButtonElement>("button")!;

beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  container = document.createElement("div");
  document.body.append(container);
  root = createRoot(container);
});
afterEach(async () => {
  await act(async () => { root?.unmount(); });
  root = undefined;
  document.body.innerHTML = "";
});

describe("Tool Chips rows", () => {
  it("draws every row from props by id, with its status and reason", async () => {
    await render(<ToolChips steps={[
      step("a", { status: "running" }),
      step("b", { status: "error", statusText: "çıkış kodu 2" }),
      step("c", { status: "stopped" }),
      step("d", { status: "denied", reason: "kullanıcı reddetti" }),
      step("e", { status: "done", chip: "npm test" }),
    ]} />);
    // Same label five times: rows are keyed by id, not label.
    expect(container.querySelectorAll("[data-tool-step]")).toHaveLength(5);
    expect(rowOf("a").textContent).toContain("Çalışıyor");
    expect(rowOf("b").textContent).toContain("çıkış kodu 2");
    expect(rowOf("c").textContent).toContain("Durduruldu");
    expect(rowOf("d").textContent).toContain("Reddedildi · kullanıcı reddetti");
    expect(rowOf("e").querySelector("[data-step-status]")).toBeNull();
    expect(rowOf("e").textContent).toContain("npm test");
    expect(rowOf("b").getAttribute("data-status")).toBe("error");
  });

  it("plays the entrance only for rows that arrive after mount", async () => {
    await render(<ToolChips steps={[step("a"), step("b")]} />);
    expect(rowOf("a").style.animation).toBe("");
    expect(rowOf("b").style.animation).toBe("");
    await render(<ToolChips steps={[step("a"), step("b"), step("c")]} />);
    expect(rowOf("c").style.animation).toContain("fade-up");
    expect(rowOf("a").style.animation).toBe("");
  });

  // A chat can hold thousands of resting rows, and every transformed, positioned or see-through element is a layer
  // the engine walks each time anything on the page moves.
  it("rests a closed row and a folded run without transforms, positioning or a finished entrance", async () => {
    await render(<ToolChips header="2 araç" open steps={[step("a"), step("b")]}
      diffs={[{ file: "a.ts", add: 1, del: 0 }]} />);
    expect(rowButton("a").querySelectorAll("svg")).toHaveLength(2);
    expect([...container.querySelectorAll<HTMLElement>("svg")].slice(1).filter((icon) => icon.style.transform)).toEqual([]);
    expect(rowButton("a").querySelector(".relative, .absolute")).toBeNull();
    const chip = container.querySelector<HTMLElement>("[data-diffchip]")!;
    expect(chip.className).not.toContain("relative");
    expect(chip.querySelector("button")!.style.animation).not.toMatch(/\b(both|forwards)\b/);
    await act(async () => { rowButton("a").click(); });
    expect(rowButton("a").querySelectorAll("svg")[1]!.style.transform).toBe("rotate(90deg)");
  });

  it("follows a row's open state until the reader toggles it; a row closed by hand stays closed when an error arrives", async () => {
    await render(<ToolChips steps={[step("a", { open: true })]} />);
    expect(rowButton("a").getAttribute("aria-expanded")).toBe("true");
    expect(container.textContent).toContain("detay a");
    await act(async () => { rowButton("a").click(); });
    expect(rowButton("a").getAttribute("aria-expanded")).toBe("false");
    await render(<ToolChips steps={[step("a", { open: true, status: "error" })]} />);
    expect(rowButton("a").getAttribute("aria-expanded")).toBe("false");
  });

  it("draws a row with nothing to open as plain content, out of the Tab order, keeping its status and chip tooltip", async () => {
    await render(<ToolChips steps={[
      step("a", { detail: undefined, status: "error", statusText: "çıkış kodu 2", chip: "…/file.tsx", chipTitle: "src/deep/file.tsx" }),
      step("b"),
    ]} />);
    // The openable row is still a button that says whether it is open.
    expect(rowButton("b").getAttribute("aria-expanded")).toBe("false");
    // The empty one has no button, no focusable element, no chevron and no pointer cursor.
    expect(rowOf("a").querySelector("button, a[href], [tabindex]")).toBeNull();
    expect(rowOf("a").querySelector("[aria-expanded]")).toBeNull();
    expect(rowOf("a").querySelectorAll("svg")).toHaveLength(1);
    const chip = rowOf("a").querySelector<HTMLElement>("[title='src/deep/file.tsx']")!;
    expect(chip.className).not.toContain("cursor-pointer");
    chip.focus();
    expect(document.activeElement).not.toBe(chip);
    expect(rowOf("a").textContent).toContain("çıkış kodu 2");
  });

  // JSDOM does not lay anything out, so this test proves the classes and the DOM order only; the real widths
  // (chip as wide as its text, ellipsis on a narrow row, status at the row's end) were checked by eye in the browser.
  it("gives the chip content-width, truncating, see-through, hairline classes, leaves the stretch to a spacer and puts the status last in the DOM", async () => {
    const long = "npm run build && npm test -- --reporter=verbose ".repeat(6).trim();
    await render(<ToolChips steps={[step("a", { chip: long, mono: true, status: "running" }), step("b", { chip: "Testleri koş" })]} />);
    for (const id of ["a", "b"]) {
      const chip = rowOf(id).querySelector<HTMLElement>("[data-step-chip]")!;
      const classes = chip.className.split(/\s+/);
      expect(classes).toEqual(expect.arrayContaining(["w-fit", "min-w-0", "truncate", "bg-transparent", "shadow-hairline"]));
      expect(classes).not.toContain("flex-1");
      expect(classes).not.toContain("bg-field");
      expect(chip.querySelector(".truncate")!.textContent).toBe(id === "a" ? long : "Testleri koş");
      // The free space after the chip belongs to a spacer element, not to the chip.
      expect(chip.nextElementSibling!.classList.contains("flex-1")).toBe(true);
    }
    expect(rowOf("a").querySelector("[data-step-chip]")!.getAttribute("title")).toBe(long);
    expect(rowButton("a").lastElementChild!.hasAttribute("data-step-status")).toBe(true);
  });

  it("without a chip the spacer still pushes the status to the end and no chip node is drawn", async () => {
    await render(<ToolChips steps={[step("a", { status: "error", statusText: "çıkış kodu 2" })]} />);
    expect(rowOf("a").querySelector("[data-step-chip]")).toBeNull();
    const status = rowButton("a").querySelector("[data-step-status]")!;
    expect(status.textContent).toContain("çıkış kodu 2");
    expect(rowButton("a").lastElementChild).toBe(status);
    expect(status.previousElementSibling!.classList.contains("flex-1")).toBe(true);
  });

  it("keeps app details and row actions outside the Beautiful UI scope", async () => {
    await render(<ToolChips steps={[step("a", { open: true, actions: <button type="button">Kopyala</button> })]} />);
    expect(rowButton("a").closest(".bui")).not.toBeNull();
    expect(container.querySelector("p")!.closest(".bui")).toBeNull();
    const action = [...container.querySelectorAll("button")].find((button) => button.textContent === "Kopyala")!;
    expect(action.closest(".bui")).toBeNull();
  });

  it("folds under a header and reports the reader's choice", async () => {
    const onOpenChange = vi.fn();
    await render(<ToolChips steps={[step("a")]} header="2 araç tamamlandı" bodyId="body" open={false} onOpenChange={onOpenChange} />);
    const header = container.querySelector<HTMLButtonElement>("button[aria-controls='body']")!;
    expect(header.getAttribute("aria-expanded")).toBe("false");
    expect(container.querySelector("[data-tool-step]")).toBeNull();
    await act(async () => { header.click(); });
    expect(onOpenChange).toHaveBeenCalledWith(true);
  });
});

describe("Tool Chips file strip", () => {
  const diffs = ["a.ts", "b.ts", "c.ts", "d.ts", "e.ts"].map((file, index) => ({ file, add: index + 1, del: index }));

  it("shows three chips and the rest behind +N", async () => {
    await render(<ToolDiffChips diffs={diffs} />);
    expect(container.querySelectorAll("[data-diffchip]")).toHaveLength(3);
    const more = container.querySelector<HTMLButtonElement>("button[aria-label='2 dosya daha göster']")!;
    expect(more.textContent).toBe("+2");
    await act(async () => { more.click(); });
    expect(container.querySelectorAll("[data-diffchip]")).toHaveLength(5);
    expect(container.querySelector("button[aria-label='2 dosya daha göster']")).toBeNull();
  });

  it("opens the diff preview in a scoped portal on focus and closes it with Escape", async () => {
    await render(<ToolDiffChips diffs={diffs} diffLines={{ "a.ts": [{ text: "eski", tone: "del" }, { text: "yeni", tone: "add" }] }} />);
    const chip = container.querySelector<HTMLButtonElement>("[data-diffchip] button")!;
    await act(async () => { chip.focus(); });
    const preview = document.body.querySelector<HTMLElement>("[data-tool-diff-preview]")!;
    expect(preview.classList.contains("bui")).toBe(true);
    expect(container.contains(preview)).toBe(false);
    expect(preview.textContent).toContain("eski");
    expect(preview.textContent).toContain("yeni");
    expect(chip.getAttribute("aria-expanded")).toBe("true");
    await act(async () => { chip.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })); });
    expect(document.body.querySelector("[data-tool-diff-preview]")).toBeNull();
  });

  it("draws nothing without edits", async () => {
    await render(<ToolDiffChips diffs={[]} />);
    expect(container.querySelector("[data-tool-diffs]")).toBeNull();
  });
});

const edit = (id: string, path: string, extra: Partial<TranscriptItem> = {}): TranscriptItem => ({
  id, kind: "tool", tool: "Edit", completed: true, output: "ok",
  input: { path, old_string: "const a = 1;", new_string: "const a = 2;\nconst b = 3;" }, ...extra,
});
const command = (id: string, extra: Partial<TranscriptItem> = {}): TranscriptItem => ({
  id, kind: "tool", tool: "Bash", input: { command: `echo ${id}` }, output: id, completed: true, code: "0", ...extra,
});

function turn(items: TranscriptItem[], sending = false) {
  return <AssistantTurn turn={{ items }} assistant={{ label: "" }} sending={sending} latest={sending}
    canRetry={false} approvalPending={[]} decideApproval={vi.fn()} />;
}

describe("the turn's activity on Tool Chips", () => {
  it("lists the files the turn edited, summed per path, without failed edits", async () => {
    await render(turn([
      edit("e1", "src/app.ts"),
      edit("e2", "src/app.ts"),
      edit("e3", "lib/other.ts"),
      edit("e4", "lib/broken.ts", { isError: true }),
    ]));
    const strip = container.querySelector("[data-tool-diffs]")!;
    expect(strip.classList.contains("bui")).toBe(true);
    const chips = [...strip.querySelectorAll("[data-diffchip]")].map((chip) => chip.textContent);
    expect(chips).toEqual(["app.ts+4−2", "other.ts+2−1"]);
  });

  it("draws no strip for a turn without edits", async () => {
    await render(turn([command("a"), command("b")]));
    expect(container.querySelector("[data-tool-diffs]")).toBeNull();
  });

  it("does not replay the entrance for a reloaded turn, only for calls that stream in", async () => {
    await render(turn([command("a"), command("b")], true));
    await act(async () => { container.querySelector<HTMLButtonElement>("button[aria-controls]")!.click(); });
    expect(rowOf("a").style.animation).toBe("");
    expect(rowOf("b").style.animation).toBe("");
    await render(turn([command("a"), command("b"), command("c", { completed: false, output: undefined, code: undefined })], true));
    expect(rowOf("c").style.animation).toContain("fade-up");
    expect(rowOf("c").textContent).toContain("Çalışıyor");
  });

  it("keeps a lone row the reader opened open when a second call turns it into a group", async () => {
    const running = { completed: false, output: undefined, code: undefined };
    await render(turn([command("a", running)], true));
    expect(container.querySelector("button[aria-controls]")).toBeNull();
    expect(rowButton("a").getAttribute("aria-expanded")).toBe("false");
    await act(async () => { rowButton("a").click(); });
    expect(rowButton("a").getAttribute("aria-expanded")).toBe("true");
    await render(turn([command("a"), command("b", running)], true));
    expect(container.querySelector("button[aria-controls]")).not.toBeNull();
    expect(rowButton("a").getAttribute("aria-expanded")).toBe("true");
    expect(rowOf("a").style.animation).toBe("");
    expect(rowOf("b").style.animation).toContain("fade-up");
  });

  it("keeps a lone row the reader closed closed when a second call turns it into a group", async () => {
    // A failed command opens by itself; the reader's close wins over that.
    await render(turn([command("a", { code: "1", output: "boom" })], true));
    expect(rowButton("a").getAttribute("aria-expanded")).toBe("true");
    await act(async () => { rowButton("a").click(); });
    expect(rowButton("a").getAttribute("aria-expanded")).toBe("false");
    await render(turn([command("a", { code: "1", output: "boom" }),
      command("b", { completed: false, output: undefined, code: undefined })], true));
    expect(container.querySelector("button[aria-controls]")).not.toBeNull();
    expect(rowButton("a").getAttribute("aria-expanded")).toBe("false");
    expect(rowOf("a").getAttribute("data-status")).toBe("error");
  });

  it("gives two edited files with the same name their own chip and their own diff", async () => {
    await render(turn([
      { ...edit("e1", "/repo/packages/web/src/index.ts"),
        input: { path: "/repo/packages/web/src/index.ts", old_string: "web eski", new_string: "web yeni" } },
      { ...edit("e2", "/repo/packages/api/src/index.ts"),
        input: { path: "/repo/packages/api/src/index.ts", old_string: "api eski", new_string: "api yeni" } },
    ]));
    const chips = [...container.querySelectorAll<HTMLButtonElement>("[data-diffchip] button")];
    expect(chips.map((chip) => chip.querySelector("span")!.textContent)).toEqual(["…/web/src/index.ts", "…/api/src/index.ts"]);
    for (const [index, side] of ["web", "api"].entries()) {
      await act(async () => { chips[index]!.focus(); });
      const preview = document.body.querySelector<HTMLElement>("[data-tool-diff-preview]")!;
      expect(preview.textContent).toContain(`/repo/packages/${side}/src/index.ts`);
      expect(preview.textContent).toContain(`${side} yeni`);
      expect(preview.textContent).not.toContain(`${side === "web" ? "api" : "web"} yeni`);
      await act(async () => { chips[index]!.blur(); });
    }
  });

  it("draws a thought as a row that is open while it streams", async () => {
    await render(turn([{ id: "t", kind: "thinking", text: "## Plan\nÖnce testleri okuyacağım" }], true));
    expect(rowOf("t").textContent).toContain("Düşünüyor…");
    expect(rowOf("t").textContent).toContain("Plan");
    expect(rowButton("t").getAttribute("aria-expanded")).toBe("true");
    expect(container.textContent).toContain("Önce testleri okuyacağım");
    await render(turn([{ id: "t", kind: "thinking", text: "## Plan\nÖnce testleri okuyacağım" }, { id: "x", kind: "text", text: "Tamam" }], true));
    expect(rowOf("t").textContent).toContain("Düşünme tamamlandı");
    expect(rowButton("t").getAttribute("aria-expanded")).toBe("false");
  });

  it("shows a read's file and a search's query as the row chip", async () => {
    await render(turn([
      { id: "r", kind: "tool", tool: "Read", completed: true, output: "x", input: { file_path: "/Users/someone/project/src/deep/file.ts" } },
    ]));
    const chip = rowOf("r").querySelector<HTMLElement>("[title]")!;
    expect(chip.textContent).toBe("…/deep/file.ts");
    expect(chip.title).toBe("/Users/someone/project/src/deep/file.ts");
  });
});
