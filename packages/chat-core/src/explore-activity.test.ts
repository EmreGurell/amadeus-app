import assert from "node:assert/strict";
import test from "node:test";
import {
  EXPLORE_WORKER_NAME, exploreActivity, exploreFindingLines, exploreModelName, isExploreResult, isExploreTool, isExploreWorkerId,
} from "./explore-activity.ts";

const result = (over: Record<string, unknown> = {}) => JSON.stringify({
  status: "ok", summary: "s", findings: [
    { path: "internal/a.go", line: 12, quote: "x", note: "n", verified: true },
    { path: "internal/b.go", line: 40, quote: "y", note: "n", verified: false },
    { path: "README.md", line: 0, quote: "", note: "", verified: true },
  ], not_found: [], searched: "", verified: 2, unverified: 1, dropped: 0,
  model: "claude-sonnet-5-5", account_brand: "claude", attempts: 1, exit_reason: "completed", duration_ms: 12_400, ...over,
});

test("only our own Explore tool is recognised, bare and on the Amadeus bridge", () => {
  assert.equal(isExploreTool("Explore"), true);
  assert.equal(isExploreTool("explore"), true);
  assert.equal(isExploreTool("mcp__amadeus__Explore"), true);
  assert.equal(isExploreTool("mcp__other__Explore"), false);
  assert.equal(isExploreTool("ExploreX"), false);
  assert.equal(isExploreTool(undefined), false);
});

test("a running search names its query, a finished one says it was searched", () => {
  const input = { query: "  nerede\n tur bütçesi  " };
  assert.deepEqual(exploreActivity({ input }), { label: "Projede aranıyor: nerede tur bütçesi", description: "Orta" });
  assert.equal(exploreActivity({ input, completed: true, output: result() }).label, "Projede arandı: nerede tur bütçesi");
  assert.equal(exploreActivity({}).label, "Projede aranıyor");
  assert.equal(exploreActivity({ completed: true }).label, "Projede arandı");
});

test("a long query is cut", () => {
  const label = exploreActivity({ input: { query: "a".repeat(300) } }).label;
  assert.ok(label.length <= "Projede aranıyor: ".length + 61, label);
  assert.ok(label.endsWith("…"));
});

test("depth names", () => {
  for (const [depth, name] of [["quick", "Hızlı"], ["medium", "Orta"], ["thorough", "Derin"], [undefined, "Orta"], ["weird", "Orta"]]) {
    assert.equal(exploreActivity({ input: { query: "q", depth } }).description, name, String(depth));
  }
});

test("a finished search shows depth, model, time and finding counts", () => {
  const a = exploreActivity({ input: { query: "q", depth: "thorough" }, completed: true, output: result() });
  assert.equal(a.description, "Derin · Sonnet 5.5 · 12 sn · 3 bulgu, 1 doğrulanamadı");
});

test("no unverified findings: only the count; no findings: says so", () => {
  assert.equal(exploreActivity({ completed: true, output: result({ unverified: 0 }) }).description,
    "Orta · Sonnet 5.5 · 12 sn · 3 bulgu");
  assert.equal(exploreActivity({ completed: true, output: result({ findings: [], unverified: 0 }) }).description,
    "Orta · Sonnet 5.5 · 12 sn · bulgu yok");
});

test("a partial or failed search says why, in plain Turkish", () => {
  const cases: [string, string, string][] = [
    ["partial", "timeout", "Eksik: süre doldu"],
    ["partial", "turn_limit", "Eksik: adım sınırı"],
    ["partial", "interrupted", "Eksik: durduruldu"],
    ["failed", "no_model", "Başarısız: uygun model yok"],
    ["failed", "error", "Başarısız: hata"],
    ["failed", "something_new", "Başarısız: hata"],
  ];
  for (const [status, exit, text] of cases) {
    const description = exploreActivity({ completed: true, output: result({ status, exit_reason: exit, findings: [], unverified: 0 }) }).description ?? "";
    assert.ok(description.endsWith(text), `${exit}: ${description}`);
  }
  for (const word of ["exit_reason", "JSON", "timeout", "turn_limit", "partial", "failed"]) {
    assert.ok(!(exploreActivity({ completed: true, output: result({ status: "partial", exit_reason: "timeout" }) }).description ?? "").includes(word), word);
  }
});

test("minutes, and an empty model name is left out", () => {
  assert.equal(exploreActivity({ completed: true, output: result({ duration_ms: 125_000, model: "" }) }).description,
    "Orta · 2 dk 05 sn · 3 bulgu, 1 doğrulanamadı");
  assert.equal(exploreActivity({ completed: true, output: result({ duration_ms: 0 }) }).description?.includes("sn"), false);
});

test("broken, missing or foreign output falls back to plain: the label only, no throw", () => {
  for (const output of ["", "not json", "{", "null", "[]", "12", '{"status": 5}', '{"findings": "x"}', undefined]) {
    const a = exploreActivity({ input: { query: "q" }, completed: true, output });
    assert.equal(a.label, "Projede arandı: q", String(output));
    assert.ok(a.description === undefined || a.description === "Orta", `${output}: ${a.description}`);
  }
  assert.equal(exploreActivity({ input: "oops", completed: true, output: 5 as never }).label, "Projede arandı");
});

test("a failed call without a readable result says the search could not be done", () => {
  assert.equal(exploreActivity({ completed: true, isError: true, output: "boom" }).description, "Orta · arama yapılamadı");
});

test("text from the model is data: control characters and line breaks are gone, length is bounded", () => {
  const a = exploreActivity({ completed: true, output: result({ model: "<b>x</b>\n\u0007evil".repeat(20) }) });
  assert.ok(!/[\n\u0007]/.test(a.description ?? ""));
  assert.ok((a.description ?? "").length < 200);
});

test("model names are readable", () => {
  assert.equal(exploreModelName("claude-sonnet-5-5"), "Sonnet 5.5");
  assert.equal(exploreModelName("claude-haiku-5"), "Haiku 5");
  assert.equal(exploreModelName("claude-opus-4-1-20250805"), "Opus 4.1");
  assert.equal(exploreModelName("gpt-5.2"), "GPT-5.2");
  assert.equal(exploreModelName("qwen3:8b"), "qwen3:8b");
  assert.equal(exploreModelName(""), "");
});

test("finding lines are path:line, without the line when the model gave none, never the quote", () => {
  assert.deepEqual(exploreFindingLines(result()), ["internal/a.go:12", "internal/b.go:40", "README.md"]);
  assert.deepEqual(exploreFindingLines("not json"), []);
  assert.deepEqual(exploreFindingLines(undefined), []);
  assert.deepEqual(exploreFindingLines(JSON.stringify({ status: "ok", findings: [{ path: 5 }, null, { path: "a\nb.go", line: 3 }] })), ["a b.go:3"]);
});

test("a readable answer is told from raw text", () => {
  assert.equal(isExploreResult(result()), true);
  assert.equal(isExploreResult(JSON.stringify({ status: "failed", findings: [] })), true);
  for (const output of ["", "x", "{", "[]", "null", '{"findings": 1}', undefined, 5]) assert.equal(isExploreResult(output), false, String(output));
});

test("search workers are told by their id shape", () => {
  assert.equal(EXPLORE_WORKER_NAME, "Arama");
  assert.equal(isExploreWorkerId("explore-0123456789"), true);
  assert.equal(isExploreWorkerId("explore-0123456789ab"), false);
  assert.equal(isExploreWorkerId("explore-nope"), false);
  assert.equal(isExploreWorkerId("explore"), false);
  assert.equal(isExploreWorkerId("my-explore-0123456789"), false);
});

test("an answer without a status, or far too large, is not read as one", async () => {
  const { exploreDetailLines } = await import("./explore-activity.ts");
  assert.equal(isExploreResult(JSON.stringify({ findings: [] })), false);
  assert.deepEqual(exploreDetailLines(JSON.stringify({ findings: [] })), []);
  const huge = JSON.stringify({ status: "ok", findings: [], summary: "x".repeat(70_000) });
  assert.equal(isExploreResult(huge), false);
  assert.equal(exploreActivity({ input: { query: "q" }, output: huge, completed: true }).description, "Orta");
});

test("the opened row shows the summary and the findings, never raw JSON, and says how many were left out", async () => {
  const { exploreDetailLines } = await import("./explore-activity.ts");
  assert.deepEqual(exploreDetailLines(result()), ["s", "internal/a.go:12", "internal/b.go:40", "README.md"]);
  assert.deepEqual(exploreDetailLines(result({ findings: [], summary: "" })), ["Bulgu yok"]);
  const many = Array.from({ length: 70 }, (_, i) => ({ path: `f${i}.go`, line: i + 1 }));
  const lines = exploreDetailLines(result({ findings: many, summary: "" }));
  assert.equal(lines.length, 51);
  assert.equal(lines.at(-1), "ve 20 bulgu daha");
  assert.match(exploreActivity({ input: { query: "q" }, output: result({ findings: many }), completed: true }).description ?? "", /70 bulgu/);
});
