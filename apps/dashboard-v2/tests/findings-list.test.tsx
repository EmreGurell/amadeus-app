// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { FindingsList, findingsText } from "@/components/app/findings-list";
import { splitUserNotices } from "@/components/app/user-notice-line";
import { findingsOf } from "@amadeus/chat-core/findings";
import type { TranscriptItem } from "@/lib/transcript";

vi.mock("@tauri-apps/api/core", () => ({ invoke: vi.fn() }));

// H8.6: ReportFindings is drawn from the call itself, under the turn's answer.
const call = (over: Partial<TranscriptItem> = {}, findings: unknown = [
  { severity: "high", title: "Sıfıra bölme", detail: "n = 0 iken çöker", file: "src/a.go", line: 12 },
  { severity: "low", title: "**Kalın** \u202Eters" },
]): TranscriptItem => ({ id: "t1", kind: "tool", tool: "mcp__amadeus__ReportFindings", completed: true, input: { findings }, ...over }) as TranscriptItem;

let root: Root | undefined;
afterEach(async () => { await act(async () => root?.unmount()); root = undefined; document.body.innerHTML = ""; });
function render(item: TranscriptItem) {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  const container = document.body.appendChild(document.createElement("div"));
  root = createRoot(container);
  act(() => root?.render(<FindingsList item={item} />));
  return container;
}

test("the list shows number, severity, place and plain text", () => {
  const rows = [...render(call()).querySelectorAll("li")].map((row) => row.textContent);
  expect(rows).toEqual(["1.YüksekSıfıra bölmen = 0 iken çökersrc/a.go:12", "2.Düşük**Kalın** ters"]);
});

test("copying gives the numbered list, and a refusal is said", async () => {
  const writeText = vi.fn().mockResolvedValueOnce(undefined).mockRejectedValueOnce(new Error("no"));
  Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } });
  const button = render(call()).querySelector("button")!;
  await act(async () => button.click());
  expect(writeText).toHaveBeenCalledWith("1. [Yüksek] Sıfıra bölme\n   src/a.go:12\n   n = 0 iken çöker\n2. [Düşük] **Kalın** ters");
  expect(button.textContent).toBe("Kopyalandı");
  await act(async () => button.click());
  expect(button.textContent).toBe("Kopyalanamadı");
});

test("only a finished, accepted call leaves the tool rows", () => {
  const text = { id: "x", kind: "text", text: "Bitti" } as TranscriptItem;
  const done = call();
  const split = splitUserNotices({ items: [done, text] } as never);
  expect(split.turn.items).toEqual([text]);
  expect(split.notices).toEqual([done]);
  for (const item of [call({ completed: false }), call({ isError: true }), call({ tool: "Read" }), call({}, "x"), call({}, [{ severity: "high" }, null])]) {
    expect(findingsOf(item)).toEqual([]);
    expect(splitUserNotices({ items: [item] } as never).notices).toEqual([]);
  }
});

test("odd stored data is read as far as it holds", () => {
  expect(findingsOf(call({}, [{ title: "a", severity: "x", line: "3", file: 4 }]))).toEqual([{ severity: "medium", title: "a", detail: "", file: "" }]);
  expect(findingsText([])).toBe("");
});
