import assert from "node:assert/strict";
import test from "node:test";
import { isWorkflowResult, isWorkflowTool, workflowActivity, workflowDetailLines } from "./workflow-activity.ts";

const result = (over: Record<string, unknown> = {}) => JSON.stringify({
  status: "ok", result: [{ file: "a.go", n: 9 }], logs: ["3 dosya", "bitti"], calls: 31, tool_errors: 0, duration_ms: 1200, ...over,
});
const input = { title: "  TODO\n sayımı ", script: "return 1" };

test("only our own Workflow tool is recognised, bare and on the Amadeus bridge", () => {
  assert.equal(isWorkflowTool("Workflow"), true);
  assert.equal(isWorkflowTool("mcp__amadeus__Workflow"), true);
  assert.equal(isWorkflowTool("mcp__other__Workflow"), false);
  assert.equal(isWorkflowTool(undefined), false);
});

test("the row says running, ran or fell short, and how many calls", () => {
  assert.deepEqual(workflowActivity({ input }), { label: "İş akışı çalışıyor: TODO sayımı" });
  assert.deepEqual(workflowActivity({ input, completed: true, output: result() }),
    { label: "İş akışı çalıştı: TODO sayımı", description: "31 araç çağrısı" });
  for (const status of ["error", "timeout", "limit", "cancelled"]) {
    assert.deepEqual(workflowActivity({ input, completed: true, isError: true, output: result({ status, calls: 2 }) }),
      { label: "İş akışı yarım kaldı: TODO sayımı", description: "2 araç çağrısı" });
  }
  assert.equal(workflowActivity({ completed: true, output: result() }).label, "İş akışı çalıştı");
  // A refusal of the gateway is plain text.
  assert.deepEqual(workflowActivity({ input, completed: true, isError: true, output: "invalid_input: Workflow meşgul" }),
    { label: "İş akışı yarım kaldı: TODO sayımı" });
});

test("a run that searched says how many searches; none or a bad count keeps the old words", () => {
  assert.equal(workflowActivity({ input, completed: true, output: result({ calls: 4, explores: 2 }) }).description, "4 araç çağrısı, 2 arama");
  for (const explores of [0, -1, 1.5, "2", null]) {
    assert.equal(workflowActivity({ input, completed: true, output: result({ explores }) }).description, "31 araç çağrısı");
  }
});

test("a run that gave jobs to helper bots says how many", () => {
  assert.equal(workflowActivity({ input, completed: true, output: result({ calls: 5, agents: 3 }) }).description, "5 araç çağrısı, 3 yardımcı bot işi");
  assert.equal(workflowActivity({ input, completed: true, output: result({ calls: 5, explores: 1, agents: 3 }) }).description, "5 araç çağrısı, 1 arama, 3 yardımcı bot işi");
  assert.equal(workflowActivity({ input, completed: true, output: result({ agents: "3" }) }).description, "31 araç çağrısı");
});

test("a run that goes on in the background is neither done nor failed", () => {
  const output = JSON.stringify({ status: "running", run_id: "wf-1", note: "sürüyor" });
  assert.deepEqual(workflowActivity({ input, completed: true, output }), { label: "İş akışı arka planda sürüyor: TODO sayımı" });
});

test("broken, status-less and oversized outputs stay plain text", () => {
  for (const output of ["{", "[]", "{}", JSON.stringify({ calls: 1 }), 5, undefined, result({ logs: ["x".repeat(70_000)] })]) {
    assert.equal(isWorkflowResult(output), false);
    assert.deepEqual(workflowDetailLines(output), []);
    assert.deepEqual(workflowActivity({ input, completed: true, output }), { label: "İş akışı çalıştı: TODO sayımı" });
  }
});

test("the opened row shows the result, the log and the note as text", () => {
  assert.deepEqual(workflowDetailLines(result()), [JSON.stringify([{ file: "a.go", n: 9 }], null, 2), "Günlük:", "3 dosya", "bitti"]);
  assert.deepEqual(workflowDetailLines(result({ result: "düz metin", logs: [] })), ["düz metin"]);
  assert.deepEqual(workflowDetailLines(result({ status: "timeout", result: null, logs: [], note: "süre doldu" })), ["süre doldu"]);
  assert.deepEqual(workflowDetailLines(result({ result: null, logs: [] })), ["Sonuç yok"]);
});
