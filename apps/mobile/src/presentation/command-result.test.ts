// Ported from dashboard-v2/tests/command-result.test.tsx:14-104.
import assert from 'node:assert/strict';
import { describe, it } from 'node:test';
import { commandResultLabel, describeCommandResult } from './command-result.ts';

const label = (command: string, output: string, code: number | null = 0) => {
  const result = describeCommandResult(command, output, code);
  return result ? commandResultLabel(result) : null;
};

describe("describeCommandResult: commits", () => {
  const output = "[main a1b2c3d] fix the thing\n 3 files changed, 10 insertions(+), 2 deletions(-)\n";
  it("reads the short sha and the change stat", () => {
    assert.equal(label('git commit -m "fix the thing"', output), "a1b2c3d · 3 dosya · +10 −2");
  });
  it("handles a root commit, a single file and a missing side of the stat", () => {
    assert.equal(label("git commit -m x", "[main (root-commit) 0123456789abcdef] first\n 1 file changed, 4 insertions(+)\n"), "0123456 · 1 dosya · +4 −0");
    assert.equal(label("git -C ../repo commit -am y", "[feature/x 9f8e7d6] y\n 2 files changed, 1 deletion(-)\n"), "9f8e7d6 · 2 dosya · +0 −1");
  });
  it("takes the stat that follows the commit header, not an earlier diff --stat", () => {
    const out = " a.ts | 9 +++++++++\n 1 file changed, 9 insertions(+)\n[main abc1234] split\n 4 files changed, 2 insertions(+), 7 deletions(-)\n";
    assert.equal(label("git diff --stat && git commit -m split", out), "abc1234 · 4 dosya · +2 −7");
    assert.equal(label("git diff --stat && git commit -m split", " 1 file changed, 9 insertions(+)\n[main abc1234] split\n"), "abc1234");
  });
  it("accepts a commit with no exit code unless the result is flagged as an error", () => {
    assert.equal(label("git commit -m x", output, null), "a1b2c3d · 3 dosya · +10 −2");
    assert.equal(describeCommandResult("git commit -m x", output, null, true), null);
  });
  it("still names the commit when the stat is absent", () => {
    assert.equal(label("git commit --allow-empty -m e", "[main aaaaaaa] e\n"), "aaaaaaa");
  });
  it("ignores failed commits, other git commands and look-alike output", () => {
    assert.equal(label("git commit -m x", output, 1), null);
    assert.equal(label("git status", output), null);
    assert.equal(label("echo done", output), null);
    assert.equal(label("git commit -m x", "nothing to commit, working tree clean\n"), null);
  });
});

describe("describeCommandResult: test runs", () => {
  it("adds skipped and todo tests together", () => {
    assert.equal(label("npx vitest run", "      Tests  3 passed | 2 skipped | 4 todo (9)\n"), "3 geçti · 6 atlandı");
    assert.equal(label("npx jest", "Tests:       2 skipped, 4 todo, 3 passed, 9 total\n"), "3 geçti · 6 atlandı");
  });
  it("still reports the tests when `tests && git commit` stopped before the commit", () => {
    assert.equal(label("npx vitest run && git commit -m update", "      Tests  2 failed | 3 passed (5)\n", 1), "2 test başarısız · 3 geçti");
    assert.equal(label("npx vitest run && git commit -m update", "      Tests  5 passed (5)\n[main abc1234] update\n 1 file changed, 1 insertion(+)\n"), "abc1234 · 1 dosya · +1 −0");
  });
  it("vitest", () => {
    assert.equal(label("npx vitest run", " Test Files  1 failed | 78 passed (79)\n      Tests  2 failed | 817 passed | 1 skipped (820)\n", 1), "2 test başarısız · 817 geçti · 1 atlandı");
    assert.equal(label("npx vitest run", "      Tests  819 passed (819)\n"), "819 geçti");
  });
  it("jest", () => {
    assert.equal(label("npx jest", "Tests:       1 failed, 12 passed, 13 total\nTime: 2s\n", 1), "1 test başarısız · 12 geçti");
  });
  it("node --test", () => {
    assert.equal(label("node --test tests/*.test.mjs", "ℹ tests 183\nℹ pass 183\nℹ fail 0\nℹ skipped 0\n"), "183 geçti");
    assert.equal(label("npm test", "ℹ pass 39\nℹ fail 3\n", 1), "3 test başarısız · 39 geçti");
  });
  it("node --test counts skipped, todo and cancelled tests", () => {
    const out = "ℹ tests 12\nℹ suites 0\nℹ pass 8\nℹ fail 1\nℹ cancelled 1\nℹ skipped 1\nℹ todo 1\nℹ duration_ms 52\n";
    assert.equal(label("node --test", out, 1), "2 test başarısız · 8 geçti · 2 atlandı");
  });
  it("pytest", () => {
    assert.equal(label("pytest -q", "=========== 1 failed, 10 passed, 2 skipped in 1.20s ===========\n", 1), "1 test başarısız · 10 geçti · 2 atlandı");
    assert.equal(label("python -m pytest", "10 passed in 0.50s\n"), "10 geçti");
  });
  it("cargo sums every test binary", () => {
    const out = "test result: ok. 12 passed; 0 failed; 1 ignored; 0 measured\ntest result: FAILED. 3 passed; 2 failed; 0 ignored; 0 measured\n";
    assert.equal(label("cargo test", out, 101), "2 test başarısız · 15 geçti · 1 atlandı");
  });
  it("go counts packages", () => {
    const out = "ok  \texample.test/a\t0.312s\nok  \texample.test/b\t(cached)\nFAIL\texample.test/c\t1.020s\nFAIL\n";
    assert.equal(label("go test ./...", out, 1), "1 paket başarısız · 2 geçti");
  });
  it("adds up chained runs, as `npm test` does with vitest and then node --test", () => {
    const out = "      Tests  16 passed (16)\nℹ tests 4\nℹ pass 3\nℹ fail 1\nℹ cancelled 0\n";
    assert.equal(label("npx vitest run && node --test tests/*.test.mjs", out, 1), "1 test başarısız · 19 geçti");
  });
  it("keeps a failure from the start of a long output", () => {
    const out = `FAIL\texample.test/a\t0.5s\n${"ok  \texample.test/b\t0.1s\n".repeat(2000)}`;
    assert.equal(label("go test ./...", out, 1), "1 paket başarısız · 2000 geçti");
  });
  it("shows nothing for an output too large to total reliably", () => {
    assert.equal(label("npx vitest run", `${"x".repeat(1_000_001)}\n      Tests  5 passed (5)\n`), null);
  });
  it("scans a very blank output in linear time", () => {
    const started = performance.now();
    assert.equal(label("npx vitest run", `${"\n".repeat(150_000)}      Tests  5 passed (5)\n`), "5 geçti");
    assert.ok(performance.now() - started < 1000);
  });
  it("strips terminal colours", () => {
    assert.equal(label("npx vitest run", "\u001b[32m      Tests  5 passed\u001b[39m (5)\n"), "5 geçti");
  });
  it("needs both a test command and a runner summary", () => {
    assert.equal(label("cat log.txt", "      Tests  5 passed (5)\n"), null);
    assert.equal(label("npx vitest run", "no summary here\n"), null);
    assert.equal(label("npm test", ""), null);
  });
});
