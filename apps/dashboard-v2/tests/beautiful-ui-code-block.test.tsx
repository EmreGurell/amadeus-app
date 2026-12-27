/** @vitest-environment jsdom */
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import CodeBlock from "@/components/beautiful-ui/code-block";
import { UnifiedDiffView } from "@/components/app/code-view";
import { excerptDiffRows, parseUnifiedDiff, withWordChanges } from "@/lib/diff-rows";
import { createLineDiff } from "@/components/app/message-parts";

vi.mock("@tauri-apps/plugin-opener", () => ({ openUrl: vi.fn() }));

let root: Root | undefined;
let container: HTMLDivElement;
let writeText: ReturnType<typeof vi.fn>;
let previousClipboard: PropertyDescriptor | undefined;

async function render(node: React.ReactNode) {
  await act(async () => { root!.render(node); });
}

beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  container = document.createElement("div");
  document.body.append(container);
  root = createRoot(container);
  previousClipboard = Object.getOwnPropertyDescriptor(navigator, "clipboard");
  writeText = vi.fn().mockResolvedValue(undefined);
  Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } });
});
afterEach(async () => {
  await act(async () => { root?.unmount(); });
  root = undefined;
  document.body.innerHTML = "";
  if (previousClipboard) Object.defineProperty(navigator, "clipboard", previousClipboard);
  else Reflect.deleteProperty(navigator, "clipboard");
});

const copyButton = () => container.querySelector<HTMLButtonElement>("button")!;

describe("Code Block", () => {
  it("lists numbered lines under the file name and copies with feedback", async () => {
    await render(<CodeBlock filename="Parametreler" language="json" lines={["{", "  \"a\": 1", "}"]} code="tam metin" />);
    expect(container.textContent).toContain("Parametreler");
    expect(container.textContent).toContain("json");
    expect([...container.querySelectorAll("span.select-none")].map((cell) => cell.textContent)).toEqual(["1", "2", "3"]);
    expect(copyButton().textContent).toBe("Kopyala");
    await act(async () => { copyButton().click(); await Promise.resolve(); });
    expect(writeText).toHaveBeenCalledWith("tam metin");
    expect(copyButton().textContent).toBe("Kopyalandı");
  });

  it("uses the given highlighter and keeps the same text", async () => {
    await render(<CodeBlock filename="x" lines={["alpha"]} highlight={(text) => <b data-painted="">{text}</b>} />);
    expect(container.querySelector("[data-painted]")?.textContent).toBe("alpha");
  });

  it("puts truncation notices after the lines without a number", async () => {
    await render(<CodeBlock filename="x" lines={["a", "b"]} notices={["… 3 satır daha"]} highlight={false} />);
    expect(container.textContent).toContain("… 3 satır daha");
    expect(container.textContent).not.toContain("3… 3");
  });

  it("draws a diff with its counter, word-level marks and copy", async () => {
    const rows = excerptDiffRows(createLineDiff("const a = 1;\nkeep", "const a = 2;\nkeep"));
    await render(<CodeBlock variant="Diff" filename="src/a.ts" diff={rows} stats={{ add: 7, del: 4 }} highlight={false} />);
    expect(container.textContent).toContain("+7");
    expect(container.textContent).toContain("-4");
    const del = container.querySelector("[data-diff-row='del']")!;
    const add = container.querySelector("[data-diff-row='add']")!;
    expect(del.textContent).toContain("−");
    expect(add.querySelector("span.rounded-\\[3px\\]")?.textContent).toBe("2");
    await act(async () => { copyButton().click(); await Promise.resolve(); });
    expect(writeText).toHaveBeenCalledWith("-const a = 1;\n+const a = 2;\n keep");
  });
});

describe("diff rows", () => {
  it("marks changed words only when the lines share enough", () => {
    const rows = withWordChanges([
      { old: 1, cur: null, type: "del", pieces: [{ text: "return total + tax;" }] },
      { old: null, cur: 1, type: "add", pieces: [{ text: "return total + shipping;" }] },
      { old: 2, cur: null, type: "del", pieces: [{ text: "abc" }] },
      { old: null, cur: 2, type: "add", pieces: [{ text: "xyz" }] },
    ]);
    expect(rows[0]!.pieces).toEqual([{ text: "return total + " }, { text: "tax", change: "del" }, { text: ";" }]);
    expect(rows[1]!.pieces).toEqual([{ text: "return total + " }, { text: "shipping", change: "add" }, { text: ";" }]);
    expect(rows[2]!.pieces).toEqual([{ text: "abc" }]);
  });

  it("reads files, hunks and line numbers from a git diff", () => {
    const files = parseUnifiedDiff([
      "diff --git a/src/a.ts b/src/a.ts",
      "index 111..222 100644",
      "--- a/src/a.ts",
      "+++ b/src/a.ts",
      "@@ -10,3 +10,3 @@ export function a() {",
      " one",
      "-two",
      "+deux",
      " three",
      "diff --git a/b.bin b/b.bin",
      "Binary files a/b.bin and b/b.bin differ",
    ].join("\n"));
    expect(files.map((file) => [file.path, file.add, file.del])).toEqual([["src/a.ts", 1, 1], ["b.bin", 0, 0]]);
    expect(files[0]!.rows.map((row) => [row.type, row.old, row.cur])).toEqual([
      ["meta", null, null], ["ctx", 10, 10], ["del", 11, null], ["add", null, 11], ["ctx", 12, 12],
    ]);
    expect(files[1]!.rows[0]!.type).toBe("meta");
    expect(parseUnifiedDiff("not a diff")).toEqual([]);
  });

  it("splits CRLF and lone CR edits into clean lines with the same counts as LF", () => {
    const lf = createLineDiff("one\ntwo\nthree", "one\nTWO\nthree\nfour");
    expect(createLineDiff("one\r\ntwo\r\nthree", "one\r\nTWO\r\nthree\r\nfour")).toEqual(lf);
    expect(createLineDiff("one\rtwo\rthree", "one\rTWO\rthree\rfour")).toEqual(lf);
    expect(lf).toEqual(["  one", "- two", "+ TWO", "  three", "+ four"]);
    for (const line of createLineDiff("a\r\nb\r\n", "a\r\nc\r\n")) expect(line).not.toMatch(/\r/);
  });

  it("shows a change of line endings alone as marked removed and added lines, not as no change", () => {
    const lines = createLineDiff("a\nb\n", "a\r\nb\r\n");
    expect(lines.filter((line) => line.startsWith("- "))).toEqual(["- a␊", "- b␊"]);
    expect(lines.filter((line) => line.startsWith("+ "))).toEqual(["+ a␍␊", "+ b␍␊"]);
    // the added carriage return is the changed part of the pair
    const rows = excerptDiffRows(lines);
    expect(rows.find((row) => row.type === "add")!.pieces).toEqual([{ text: "a" }, { text: "␍", change: "add" }, { text: "␊" }]);
    // an edit that keeps CRLF throughout shows no marks
    expect(createLineDiff("x\r\ny\r\n", "x\r\nz\r\n")).toEqual(["  x", "- y", "+ z", "  "]);
  });

  it("reads a CRLF git diff without stray carriage returns and marks an ending-only change", () => {
    const [same] = parseUnifiedDiff("diff --git a/w.txt b/w.txt\r\n--- a/w.txt\r\n+++ b/w.txt\r\n@@ -1,2 +1,2 @@\r\n one\r\n-two\r\n+deux\r\n");
    expect(same!.path).toBe("w.txt");
    expect([same!.add, same!.del]).toEqual([1, 1]);
    const texts = same!.rows.map((row) => row.pieces.map((piece) => piece.text).join(""));
    expect(texts).toEqual(["@@ -1,2 +1,2 @@", "one", "two", "deux"]);
    expect(same!.rows.map((row) => row.cur)).toEqual([null, 1, null, 2]);
    expect(same!.text).toContain("\r\n");

    const [endings] = parseUnifiedDiff("diff --git a/e.txt b/e.txt\n--- a/e.txt\n+++ b/e.txt\n@@ -1 +1 @@\n-line\n+line\r\n");
    const changed = endings!.rows.filter((row) => row.type !== "meta").map((row) => row.pieces.map((piece) => piece.text).join(""));
    expect(changed).toEqual(["line", "line␍"]);
  });

  it("lists CRLF text that is not a git diff without carriage returns in its lines", async () => {
    await render(<UnifiedDiffView text={"alpha\r\nbeta\rgamma"} />);
    const lines = [...container.querySelectorAll("code")].map((code) => code.textContent);
    expect(lines).toEqual(["alpha", "beta", "gamma"]);
  });

  it("draws each file of a review diff as its own block", async () => {
    await render(<UnifiedDiffView text={"diff --git a/x.ts b/x.ts\n--- a/x.ts\n+++ b/x.ts\n@@ -1 +1 @@\n-a\n+b\n"} />);
    expect(container.querySelector(".bui")).not.toBeNull();
    expect(container.textContent).toContain("x.ts");
    expect(container.querySelectorAll("[data-diff-row='add']")).toHaveLength(1);
    await render(<UnifiedDiffView text="düz metin" />);
    expect(container.textContent).toContain("düz metin");
  });
});
