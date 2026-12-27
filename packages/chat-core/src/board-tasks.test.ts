import assert from "node:assert/strict";
import test from "node:test";
import { BOARD_TASK_LIMIT, blockedText, boardCounts, boardSummary, groupBoardTasks, parseBoardTasks, sameBoard } from "./board-tasks.ts";

const task = (fields: object = {}) => ({ id: "1", subject: "Testleri yaz", status: "pending", blockedBy: [], ...fields });

test("parses a well-formed board and keeps the optional fields only when present", () => {
  const tasks = parseBoardTasks([task(), task({ id: "2", status: "in_progress", activeForm: "Test yazıyor", owner: "coder", blockedBy: ["1"] })]);
  assert.deepEqual(tasks[0], { id: "1", subject: "Testleri yaz", status: "pending", blockedBy: [] });
  assert.deepEqual(tasks[1], { id: "2", subject: "Testleri yaz", status: "in_progress", activeForm: "Test yazıyor", owner: "coder", blockedBy: ["1"] });
});

test("anything that is not an array gives an empty board", () => {
  for (const raw of [undefined, null, "x", 3, {}, { 0: task() }]) assert.deepEqual(parseBoardTasks(raw), []);
});

test("drops a task with an unknown status, a missing or wrong id, or the wrong shape; keeps the rest", () => {
  const tasks = parseBoardTasks([task({ status: "weird" }), task({ id: 5 }), task({ id: "" }), null, "x", [], task({ id: "7" })]);
  assert.deepEqual(tasks.map((t) => t.id), ["7"]);
});

test("tolerates wrong field types", () => {
  const [parsed] = parseBoardTasks([task({ subject: 4, activeForm: {}, owner: 9, blockedBy: ["2", 3, null, ""] })]);
  assert.equal(parsed!.subject, "Görev 1");
  assert.equal(parsed!.activeForm, undefined);
  assert.equal(parsed!.owner, undefined);
  assert.deepEqual(parsed!.blockedBy, ["2"]);
  assert.deepEqual(parseBoardTasks([task({ blockedBy: "2" })])[0]!.blockedBy, []);
});

test("keeps at most 200 tasks and cuts a very long subject", () => {
  const many = Array.from({ length: 300 }, (_, index) => task({ id: String(index + 1) }));
  assert.equal(parseBoardTasks(many).length, BOARD_TASK_LIMIT);
  assert.ok([...parseBoardTasks([task({ subject: "a".repeat(5000) })])[0]!.subject].length <= 500);
});

test("a hostile subject stays text and loses its line breaks", () => {
  const [parsed] = parseBoardTasks([task({ subject: "<img src=x onerror=alert(1)>\n**kalın**" })]);
  assert.equal(parsed!.subject, "<img src=x onerror=alert(1)> **kalın**");
});

test("groups in progress, pending, completed and counts", () => {
  const tasks = parseBoardTasks([task({ id: "1", status: "completed" }), task({ id: "2" }), task({ id: "3", status: "in_progress" }), task({ id: "4", status: "completed" })]);
  const groups = groupBoardTasks(tasks);
  assert.deepEqual([groups.inProgress, groups.pending, groups.completed].map((g) => g.map((t) => t.id)), [["3"], ["2"], ["1", "4"]]);
  assert.deepEqual(boardCounts(tasks), { total: 4, done: 2, inProgress: 1 });
  assert.equal(boardSummary(tasks), "4 görev · 1 sürüyor");
  assert.equal(boardSummary(tasks.filter((t) => t.status !== "in_progress")), "3 görev");
});

test("blocked text only for a pending task with open blockers", () => {
  const [pending, running] = parseBoardTasks([task({ blockedBy: ["2", "3"] }), task({ id: "2", status: "in_progress", blockedBy: ["9"] })]);
  assert.equal(blockedText(pending!), "#2, #3 bekleniyor");
  assert.equal(blockedText(running!), null);
  assert.equal(blockedText(parseBoardTasks([task()])[0]!), null);
});

test("sameBoard compares field by field", () => {
  const a = parseBoardTasks([task({ owner: "x", blockedBy: ["2"] })]);
  assert.ok(sameBoard(a, parseBoardTasks([task({ owner: "x", blockedBy: ["2"] })])));
  assert.ok(!sameBoard(a, parseBoardTasks([task({ owner: "y", blockedBy: ["2"] })])));
  assert.ok(!sameBoard(a, parseBoardTasks([task({ owner: "x", blockedBy: [] })])));
  assert.ok(!sameBoard(a, []));
});
