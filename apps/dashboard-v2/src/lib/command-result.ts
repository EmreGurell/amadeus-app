import { t } from "@amadeus/chat-core/i18n";
// Reads the outcome of a finished shell command out of its output: a git commit, or a test run.
// Recognition needs both the command and an output shape that belongs to the runner, so a command that
// merely prints similar text is left alone; anything unrecognised returns null.

export type CommandResult =
  | { kind: "commit"; sha: string; files: number | null; insertions: number | null; deletions: number | null }
  | { kind: "test"; runner: string; passed: number; failed: number; skipped: number };

// Summaries of chained runs and per-package runners are spread over the whole output, so the whole output is
// scanned; past this size the totals would be a guess and nothing is shown.
const MAX_SCANNED_CHARS = 1_000_000;
const ANSI = /\u001b\[[0-9;]*[A-Za-z]/g;

const COMMIT_COMMAND = /\bgit\s+(?:-C\s+\S+\s+|-c\s+\S+\s+)*commit\b/;
const TEST_COMMAND = /\b(?:vitest|jest|pytest|go\s+test|cargo\s+(?:nextest\s+run|test)|node\s+(?:\S+\s+)*--test|(?:npm|pnpm|yarn)\s+(?:run\s+)?test)\b/;

function count(text: string, pattern: RegExp): number {
  const match = text.match(pattern);
  return match ? Number(match[1]) : 0;
}

function parseCommit(output: string): CommandResult | null {
  // "[main abc1234] message" or "[main (root-commit) abc1234] message"
  const head = output.match(/^\[(.+?) ([0-9a-f]{7,40})\] /m);
  if (!head || head.index === undefined) return null;
  // The stat belongs to the commit, so it is read after the header: `git diff --stat && git commit` prints another one before.
  const stat = output.slice(head.index + head[0].length).match(/(\d+) files? changed(?:, (\d+) insertions?\(\+\))?(?:, (\d+) deletions?\(-\))?/);
  return {
    kind: "commit", sha: head[2]!.slice(0, 7),
    files: stat ? Number(stat[1]) : null,
    insertions: stat ? Number(stat[2] ?? 0) : null,
    deletions: stat ? Number(stat[3] ?? 0) : null,
  };
}

type TestRun = { runner: string; passed: number; failed: number; skipped: number };

// Every summary the output holds, in order of appearance: `npm test` can run vitest and then node --test.
function testRuns(output: string): TestRun[] {
  const runs: TestRun[] = [];
  // vitest: "      Tests  1 failed | 12 passed | 2 skipped (15)"
  for (const [, line] of output.matchAll(/^[ \t]*Tests[ \t]+(?!:)(.*\b(?:passed|failed)\b.*)$/gm)) {
    runs.push({ runner: "vitest", passed: count(line!, /(\d+) passed/), failed: count(line!, /(\d+) failed/), skipped: count(line!, /(\d+) skipped/) + count(line!, /(\d+) todo/) });
  }
  // jest: "Tests:       1 failed, 12 passed, 13 total"
  for (const [, line] of output.matchAll(/^Tests:[ \t]+(.*\btotal\b.*)$/gm)) {
    runs.push({ runner: "jest", passed: count(line!, /(\d+) passed/), failed: count(line!, /(\d+) failed/), skipped: count(line!, /(\d+) skipped/) + count(line!, /(\d+) todo/) });
  }
  // node --test: "ℹ pass 183", "ℹ fail 0", then "ℹ cancelled/skipped/todo N" (also "# ..." in TAP)
  for (const match of output.matchAll(/^(?:ℹ|#) pass (\d+)\r?\n(?:ℹ|#) fail (\d+)\r?\n?((?:(?:ℹ|#) (?:cancelled|skipped|todo) \d+\r?\n?)*)/gm)) {
    const rest = match[3] ?? "";
    runs.push({ runner: "node", passed: Number(match[1]), failed: Number(match[2]) + count(rest, /cancelled (\d+)/),
      skipped: count(rest, /skipped (\d+)/) + count(rest, /todo (\d+)/) });
  }
  // pytest: "=== 1 failed, 10 passed, 2 skipped in 1.20s ===" or "10 passed in 0.50s"
  for (const [, line] of output.matchAll(/^(?:=+ )?((?:\d+ (?:failed|passed|skipped|errors?|xfailed|xpassed|deselected|warnings?)(?:, )?)+) in [\d.]+s/gm)) {
    runs.push({ runner: "pytest", passed: count(line!, /(\d+) passed/), failed: count(line!, /(\d+) failed/) + count(line!, /(\d+) errors?/), skipped: count(line!, /(\d+) skipped/) });
  }
  // cargo: one "test result: ok. 12 passed; 0 failed; 1 ignored; ..." line per test binary
  for (const [, passed, failed, ignored] of output.matchAll(/^test result: (?:ok|FAILED)\. (\d+) passed; (\d+) failed; (\d+) ignored/gm)) {
    runs.push({ runner: "cargo", passed: Number(passed), failed: Number(failed), skipped: Number(ignored) });
  }
  // go test: one "ok  \tpkg\t0.3s" or "FAIL\tpkg\t0.3s" line per package; counted in packages
  const goOk = [...output.matchAll(/^ok[ \t]+\S+[ \t]+(?:[\d.]+s|\(cached\))/gm)].length;
  const goFail = [...output.matchAll(/^FAIL[ \t]+\S+[ \t]+(?:[\d.]+s|\[build failed\]|\[setup failed\])/gm)].length;
  if (goOk + goFail > 0) runs.push({ runner: "go", passed: goOk, failed: goFail, skipped: 0 });
  return runs;
}

function parseTest(output: string): CommandResult | null {
  const runs = testRuns(output);
  if (runs.length === 0) return null;
  const runners = new Set(runs.map((run) => run.runner));
  return {
    kind: "test", runner: runners.size === 1 ? runs[0]!.runner : "mixed",
    passed: runs.reduce((sum, run) => sum + run.passed, 0),
    failed: runs.reduce((sum, run) => sum + run.failed, 0),
    skipped: runs.reduce((sum, run) => sum + run.skipped, 0),
  };
}

// `failed` is the tool result's own error flag. Some sessions carry no exit code at all, so a commit counts as
// done when the code is 0, or absent without an error.
export function describeCommandResult(command: string, output: string, exitCode: number | null, failed = false): CommandResult | null {
  if (output.length > MAX_SCANNED_CHARS) return null;
  const text = output.replace(ANSI, "");
  // "tests && git commit": when the commit never ran the test summary is still worth showing.
  if (COMMIT_COMMAND.test(command) && (exitCode === 0 || (exitCode === null && !failed))) {
    const commit = parseCommit(text);
    if (commit) return commit;
  }
  return TEST_COMMAND.test(command) ? parseTest(text) : null;
}


// One short line for the command row; null when there is nothing worth saying.
export function commandResultLabel(result: CommandResult): string {
  if (result.kind === "commit") {
    const parts = [result.sha];
    if (result.files !== null) parts.push(t("{n} dosya", { n: result.files }));
    if (result.insertions !== null && result.deletions !== null) parts.push(`+${result.insertions} −${result.deletions}`);
    return parts.join(" · ");
  }
  const unit = result.runner === "go" ? t("paket") : t("test");
  const parts: string[] = [];
  if (result.failed > 0) parts.push(t("{failed} {unit} başarısız", { failed: result.failed, unit }));
  parts.push(t("{passed} geçti", { passed: result.passed }));
  if (result.skipped > 0) parts.push(t("{skipped} atlandı", { skipped: result.skipped }));
  return parts.join(" · ");
}

export function commandResultFailed(result: CommandResult): boolean {
  return result.kind === "test" && result.failed > 0;
}
