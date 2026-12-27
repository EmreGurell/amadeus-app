/** @vitest-environment jsdom */
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { AssistantTurn } from "@/components/app/message-parts";
import { commandResultLabel, describeCommandResult } from "@/lib/command-result";
import type { TranscriptItem } from "@/lib/transcript";

vi.mock("@tauri-apps/plugin-opener", () => ({ openUrl: vi.fn() }));

const label = (command: string, output: string, code: number | null = 0) => {
  const result = describeCommandResult(command, output, code);
  return result ? commandResultLabel(result) : null;
};

describe("describeCommandResult: commits", () => {
  const output = "[main a1b2c3d] fix the thing\n 3 files changed, 10 insertions(+), 2 deletions(-)\n";
  it("reads the short sha and the change stat", () => {
    expect(label('git commit -m "fix the thing"', output)).toBe("a1b2c3d · 3 dosya · +10 −2");
  });
  it("handles a root commit, a single file and a missing side of the stat", () => {
    expect(label("git commit -m x", "[main (root-commit) 0123456789abcdef] first\n 1 file changed, 4 insertions(+)\n")).toBe("0123456 · 1 dosya · +4 −0");
    expect(label("git -C ../repo commit -am y", "[feature/x 9f8e7d6] y\n 2 files changed, 1 deletion(-)\n")).toBe("9f8e7d6 · 2 dosya · +0 −1");
  });
  it("takes the stat that follows the commit header, not an earlier diff --stat", () => {
    const out = " a.ts | 9 +++++++++\n 1 file changed, 9 insertions(+)\n[main abc1234] split\n 4 files changed, 2 insertions(+), 7 deletions(-)\n";
    expect(label("git diff --stat && git commit -m split", out)).toBe("abc1234 · 4 dosya · +2 −7");
    expect(label("git diff --stat && git commit -m split", " 1 file changed, 9 insertions(+)\n[main abc1234] split\n")).toBe("abc1234");
  });
  it("accepts a commit with no exit code unless the result is flagged as an error", () => {
    expect(label("git commit -m x", output, null)).toBe("a1b2c3d · 3 dosya · +10 −2");
    expect(describeCommandResult("git commit -m x", output, null, true)).toBeNull();
  });
  it("still names the commit when the stat is absent", () => {
    expect(label("git commit --allow-empty -m e", "[main aaaaaaa] e\n")).toBe("aaaaaaa");
  });
  it("ignores failed commits, other git commands and look-alike output", () => {
    expect(label("git commit -m x", output, 1)).toBeNull();
    expect(label("git status", output)).toBeNull();
    expect(label("echo done", output)).toBeNull();
    expect(label("git commit -m x", "nothing to commit, working tree clean\n")).toBeNull();
  });
});

describe("describeCommandResult: test runs", () => {
  it("adds skipped and todo tests together", () => {
    expect(label("npx vitest run", "      Tests  3 passed | 2 skipped | 4 todo (9)\n")).toBe("3 geçti · 6 atlandı");
    expect(label("npx jest", "Tests:       2 skipped, 4 todo, 3 passed, 9 total\n")).toBe("3 geçti · 6 atlandı");
  });
  it("still reports the tests when `tests && git commit` stopped before the commit", () => {
    expect(label("npx vitest run && git commit -m update", "      Tests  2 failed | 3 passed (5)\n", 1)).toBe("2 test başarısız · 3 geçti");
    expect(label("npx vitest run && git commit -m update", "      Tests  5 passed (5)\n[main abc1234] update\n 1 file changed, 1 insertion(+)\n")).toBe("abc1234 · 1 dosya · +1 −0");
  });
  it("vitest", () => {
    expect(label("npx vitest run", " Test Files  1 failed | 78 passed (79)\n      Tests  2 failed | 817 passed | 1 skipped (820)\n", 1)).toBe("2 test başarısız · 817 geçti · 1 atlandı");
    expect(label("npx vitest run", "      Tests  819 passed (819)\n")).toBe("819 geçti");
  });
  it("jest", () => {
    expect(label("npx jest", "Tests:       1 failed, 12 passed, 13 total\nTime: 2s\n", 1)).toBe("1 test başarısız · 12 geçti");
  });
  it("node --test", () => {
    expect(label("node --test tests/*.test.mjs", "ℹ tests 183\nℹ pass 183\nℹ fail 0\nℹ skipped 0\n")).toBe("183 geçti");
    expect(label("npm test", "ℹ pass 39\nℹ fail 3\n", 1)).toBe("3 test başarısız · 39 geçti");
  });
  it("node --test counts skipped, todo and cancelled tests", () => {
    const out = "ℹ tests 12\nℹ suites 0\nℹ pass 8\nℹ fail 1\nℹ cancelled 1\nℹ skipped 1\nℹ todo 1\nℹ duration_ms 52\n";
    expect(label("node --test", out, 1)).toBe("2 test başarısız · 8 geçti · 2 atlandı");
  });
  it("pytest", () => {
    expect(label("pytest -q", "=========== 1 failed, 10 passed, 2 skipped in 1.20s ===========\n", 1)).toBe("1 test başarısız · 10 geçti · 2 atlandı");
    expect(label("python -m pytest", "10 passed in 0.50s\n")).toBe("10 geçti");
  });
  it("cargo sums every test binary", () => {
    const out = "test result: ok. 12 passed; 0 failed; 1 ignored; 0 measured\ntest result: FAILED. 3 passed; 2 failed; 0 ignored; 0 measured\n";
    expect(label("cargo test", out, 101)).toBe("2 test başarısız · 15 geçti · 1 atlandı");
  });
  it("go counts packages", () => {
    const out = "ok  \texample.test/a\t0.312s\nok  \texample.test/b\t(cached)\nFAIL\texample.test/c\t1.020s\nFAIL\n";
    expect(label("go test ./...", out, 1)).toBe("1 paket başarısız · 2 geçti");
  });
  it("adds up chained runs, as `npm test` does with vitest and then node --test", () => {
    const out = "      Tests  16 passed (16)\nℹ tests 4\nℹ pass 3\nℹ fail 1\nℹ cancelled 0\n";
    expect(label("npx vitest run && node --test tests/*.test.mjs", out, 1)).toBe("1 test başarısız · 19 geçti");
  });
  it("keeps a failure from the start of a long output", () => {
    const out = `FAIL\texample.test/a\t0.5s\n${"ok  \texample.test/b\t0.1s\n".repeat(2000)}`;
    expect(label("go test ./...", out, 1)).toBe("1 paket başarısız · 2000 geçti");
  });
  it("shows nothing for an output too large to total reliably", () => {
    expect(label("npx vitest run", `${"x".repeat(1_000_001)}\n      Tests  5 passed (5)\n`)).toBeNull();
  });
  it("scans a very blank output in linear time", () => {
    const started = performance.now();
    expect(label("npx vitest run", `${"\n".repeat(150_000)}      Tests  5 passed (5)\n`)).toBe("5 geçti");
    expect(performance.now() - started).toBeLessThan(1000);
  });
  it("strips terminal colours", () => {
    expect(label("npx vitest run", "\u001b[32m      Tests  5 passed\u001b[39m (5)\n")).toBe("5 geçti");
  });
  it("needs both a test command and a runner summary", () => {
    expect(label("cat log.txt", "      Tests  5 passed (5)\n")).toBeNull();
    expect(label("npx vitest run", "no summary here\n")).toBeNull();
    expect(label("npm test", "")).toBeNull();
  });
});

let root: Root | undefined;
let container: HTMLDivElement;

const command = (extra: Partial<TranscriptItem>): TranscriptItem => ({
  id: "c1", kind: "tool", tool: "Bash", input: { command: "npx vitest run" }, completed: true, code: "0", output: "      Tests  5 passed (5)\n", ...extra,
});

async function render(items: TranscriptItem[]) {
  await act(async () => {
    root!.render(<AssistantTurn turn={{ items }} assistant={{ label: "" }} sending={false} latest={false}
      canRetry={false} approvalPending={[]} decideApproval={vi.fn()} />);
  });
}

describe("command result on the Bash row", () => {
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

  it("shows a one-line result next to a finished test run", async () => {
    await render([command({})]);
    expect(container.querySelector("[data-command-result='test']")!.textContent).toBe("5 geçti");
  });

  it("marks failing tests", async () => {
    await render([command({ code: "1", output: "      Tests  2 failed | 3 passed (5)\n" })]);
    const badge = container.querySelector("[data-command-result='test']")!;
    expect(badge.textContent).toBe("2 test başarısız · 3 geçti");
    expect(badge.className).toContain("text-error");
  });

  it("shows nothing while the command runs or when the output is not recognised", async () => {
    await render([command({ completed: false, code: undefined })]);
    expect(container.querySelector("[data-command-result]")).toBeNull();
    await render([command({ output: "hello\n" })]);
    expect(container.querySelector("[data-command-result]")).toBeNull();
  });

  it("also shows inside a folded command group", async () => {
    await render([command({ id: "a" }), command({ id: "b", input: { command: 'git commit -m "x"' }, output: "[main abc1234] x\n 1 file changed, 1 insertion(+)\n" })]);
    const toggle = container.querySelector<HTMLButtonElement>("button[aria-expanded][aria-controls]")!;
    await act(async () => { toggle.click(); });
    expect(container.querySelector("[data-command-result='commit']")!.textContent).toBe("abc1234 · 1 dosya · +1 −0");
  });
});
