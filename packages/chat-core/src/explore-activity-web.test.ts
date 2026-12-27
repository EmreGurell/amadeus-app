import assert from "node:assert/strict";
import test from "node:test";
import { exploreActivity, exploreDetailLines, exploreFindingLines, isExploreResult } from "./explore-activity.ts";

// H3.5a: Explore's internet search (where: "web"). The result is a model's claim: everything read from it is data,
// cut and flattened, and an address is shown as text, never as a link.

const webResult = (over: Record<string, unknown> = {}) => JSON.stringify({
  status: "ok", where: "web", summary: "Go 1.24 şubatta çıktı.", sources: [
    { url: "https://go.dev/doc/go1.24", title: "Go 1.24 Release Notes", quote: "Go 1.24 is released", note: "resmi" },
    { url: "https://tip.golang.org/doc/go1.24?x=1#top", title: "Tip docs", quote: "q", note: "n" },
  ], not_found: [], searched: "go 1.24", dropped: 0, model: "claude-haiku-5-5", account_brand: "claude", attempts: 1,
  exit_reason: "completed", duration_ms: 12_400, ...over,
});

test("a web search says it searched the internet, running and finished", () => {
  const input = { query: "  go 1.24\n ne zaman çıktı ", where: "web" };
  assert.deepEqual(exploreActivity({ input }), { label: "İnternette aranıyor: go 1.24 ne zaman çıktı", description: "Orta" });
  assert.equal(exploreActivity({ input, completed: true, output: webResult() }).label, "İnternette arandı: go 1.24 ne zaman çıktı");
  assert.equal(exploreActivity({ input: { where: "web" } }).label, "İnternette aranıyor");
  assert.equal(exploreActivity({ input: { where: "web" }, completed: true }).label, "İnternette arandı");
});

test("a finished web search counts sources, not findings", () => {
  const a = exploreActivity({ input: { query: "q", where: "web", depth: "quick" }, completed: true, output: webResult() });
  assert.equal(a.description, "Hızlı · Haiku 5.5 · 12 sn · 2 kaynak");
  assert.equal(exploreActivity({ input: { where: "web" }, completed: true, output: webResult({ sources: [] }) }).description,
    "Orta · Haiku 5.5 · 12 sn · kaynak yok");
  assert.equal(exploreActivity({ input: { where: "web" }, completed: true, output: webResult({ sources: [{ url: "https://a.com", title: "A" }] }) }).description,
    "Orta · Haiku 5.5 · 12 sn · 1 kaynak");
});

test("the label follows the result's own where when the input is gone", () => {
  assert.equal(exploreActivity({ input: { query: "q" }, completed: true, output: webResult() }).label, "İnternette arandı: q");
});

test("a partial or failed web search says why", () => {
  const partial = exploreActivity({ input: { where: "web" }, completed: true, output: webResult({ status: "partial", exit_reason: "timeout" }) });
  assert.ok(partial.description?.endsWith("Eksik: süre doldu"), partial.description);
  const noModel = exploreActivity({ input: { where: "web" }, completed: true, isError: true,
    output: webResult({ status: "failed", exit_reason: "no_model", sources: [], summary: "" }) });
  assert.ok(noModel.description?.endsWith("Başarısız: uygun model yok"), noModel.description);
  // A broken answer falls back to the plain web row.
  assert.deepEqual(exploreActivity({ input: { query: "q", where: "web" }, completed: true, isError: true, output: "{" }),
    { label: "İnternette arandı: q", description: "Orta · arama yapılamadı" });
});

test("a web answer is a readable result; one without sources or findings is not", () => {
  assert.equal(isExploreResult(webResult()), true);
  assert.equal(isExploreResult(webResult({ sources: [] })), true);
  assert.equal(isExploreResult(JSON.stringify({ status: "ok", where: "web", summary: "s" })), false);
  assert.equal(isExploreResult(JSON.stringify({ status: "ok", where: "web", sources: "x" })), false);
  assert.equal(isExploreResult(JSON.stringify({ where: "web", sources: [] })), false);
});

test("the opened row shows the summary, then each source as title and domain with its address as plain text", () => {
  assert.deepEqual(exploreDetailLines(webResult()), [
    "Go 1.24 şubatta çıktı.",
    "Go 1.24 Release Notes · go.dev", "https://go.dev/doc/go1.24",
    "Tip docs · tip.golang.org", "https://tip.golang.org/doc/go1.24?x=1#top",
  ]);
  assert.deepEqual(exploreDetailLines(webResult({ summary: "", sources: [] })), ["Kaynak yok"]);
  assert.deepEqual(exploreDetailLines(webResult({ summary: "yalnız özet", sources: [] })), ["yalnız özet"]);
});

test("no source line is a markdown or html link, and nothing is interpreted", () => {
  const lines = exploreDetailLines(webResult({ sources: [
    { url: "https://x.com/a", title: "[tıkla](https://evil.test)\n<a href=x>", quote: "q", note: "n" }] }));
  for (const line of lines) assert.ok(!/<a\b/i.test(line) || line.includes("<a href=x>"), line); // shown as the text it is
  assert.ok(lines.every((line) => !line.includes("\n")));
});

test("a broken address never throws and still shows what it can", () => {
  const out = webResult({ sources: [
    { url: "http://[bozuk", title: "Bozuk", quote: "", note: "" },
    { url: "not a url at all", title: "Şemasız", quote: "", note: "" },
    { url: "file:///etc/passwd", title: "Dosya", quote: "", note: "" },
    { url: 42, title: "Sayı", quote: "", note: "" },
    { title: "Adressiz", quote: "", note: "" },
    null,
    { url: "https://ok.example.com/p", title: "", quote: "", note: "" },
  ] });
  let lines: string[] = [];
  assert.doesNotThrow(() => { lines = exploreDetailLines(out); });
  assert.ok(lines.includes("Bozuk"), lines.join("|"));
  assert.ok(lines.includes("http://[bozuk"));
  assert.ok(lines.includes("Şemasız"));
  assert.ok(lines.includes("Dosya"), "a non-http address has no domain: the title alone");
  assert.ok(!lines.some((l) => l.includes("Sayı") || l.includes("Adressiz")), "no address, no source line");
  assert.ok(lines.includes("ok.example.com"), "an empty title falls back to the domain");
  assert.doesNotThrow(() => exploreActivity({ input: { where: "web" }, completed: true, output: out }));
});

test("long fields and long lists are cut", () => {
  const many = Array.from({ length: 40 }, (_, i) => ({ url: `https://s${i}.example.com/${"p".repeat(400)}`, title: "T".repeat(500), quote: "", note: "" }));
  const lines = exploreDetailLines(webResult({ sources: many, summary: "s".repeat(5000) }));
  assert.ok(lines[0]!.length <= 1500);
  assert.ok(lines.every((l) => l.length <= 1500));
  assert.ok(lines.length <= 1 + 2 * 15 + 1, String(lines.length));
  assert.ok(lines.at(-1)!.startsWith("ve 25 kaynak daha"), lines.at(-1));
});

test("finding lines of a web answer are empty: it has sources, not files", () => {
  assert.deepEqual(exploreFindingLines(webResult()), []);
});

test("project results are exactly as before, with or without where", () => {
  const project = (over: Record<string, unknown> = {}) => JSON.stringify({
    status: "ok", summary: "s", findings: [{ path: "a.go", line: 3, quote: "x", note: "n", verified: true }], not_found: [], searched: "",
    verified: 1, unverified: 0, dropped: 0, model: "claude-haiku-5-5", account_brand: "claude", attempts: 1, exit_reason: "completed", duration_ms: 3000, ...over,
  });
  for (const input of [{ query: "q" }, { query: "q", where: "project" }, { query: "q", where: "mars" }]) {
    assert.equal(exploreActivity({ input }).label, "Projede aranıyor: q");
    assert.equal(exploreActivity({ input, completed: true, output: project() }).label, "Projede arandı: q");
    assert.equal(exploreActivity({ input, completed: true, output: project() }).description, "Orta · Haiku 5.5 · 3 sn · 1 bulgu");
  }
  assert.deepEqual(exploreDetailLines(project()), ["s", "a.go:3"]);
  // An old result that happens to say where: "project" is still a project result.
  assert.deepEqual(exploreDetailLines(project({ where: "project" })), ["s", "a.go:3"]);
});
