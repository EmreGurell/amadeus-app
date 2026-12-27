import assert from "node:assert/strict";
import test from "node:test";
import {
  draftAnswer, emptyQuestionDraft, isQuestionApproval, isQuestionTool, parseQuestionResult, parseQuestions,
  questionAnswerBody, questionSummary, toggleQuestionOption, toggleQuestionOther, type Question,
} from "./question.ts";
import { emptyTranscript, fromWire, toWire, transcriptReducer, type StreamEvent, type TranscriptState } from "./transcript.ts";

const event = (state: TranscriptState, id: string, e: StreamEvent) => transcriptReducer(state, { type: "event", id, event: e });

const input = {
  questions: [
    { question: "Hangi veritabanı?", header: "Veritabanı", multiSelect: false,
      options: [{ label: "SQLite (Önerilen)", description: "Tek dosya" }, { label: "Postgres", description: "Sunucu" }] },
    { question: "Hangi testler?", header: "Testler", multiSelect: true,
      options: [{ label: "Birim", description: "" }, { label: "Uçtan uca", description: "" }] },
  ],
};
const questions = parseQuestions(input)!;

const asked: StreamEvent = {
  type: "approval_request", approval_id: "ap-q", tool: "AskUserQuestion", kind: "question", call_id: "toolu_q",
  input, once_only: true,
};

test("a question event becomes a question card and its answer updates it", () => {
  let state = event(emptyTranscript, "t:1", { type: "tool_use", tool: "mcp__amadeus__AskUserQuestion", call_id: "toolu_q", input });
  state = event(state, "t:2", asked);
  const card = state.items[1]!;
  assert.equal(isQuestionApproval(card), true);
  assert.equal(isQuestionApproval(state.items[0]!), false);
  assert.deepEqual(questionSummary(card), { questions, outcome: null });

  const answers = { "Hangi veritabanı?": "Postgres", "Hangi testler?": ["Birim", "Kendi metnim"] };
  state = event(state, "t:3", { type: "approval.decided", approval_id: "ap-q", decision: "answered", answers });
  assert.equal(state.items[1]!.decision, "answered");
  assert.deepEqual(questionSummary(state.items[1]!)?.outcome, { answers, dismissed: false });

  // The card is live state; what is saved is the tool call with its result, and it reads the same.
  state = event(state, "t:4", { type: "tool_result", tool: "mcp__amadeus__AskUserQuestion", call_id: "toolu_q",
    output: JSON.stringify({ answers }) });
  const saved = fromWire(JSON.parse(JSON.stringify(toWire(state.items))));
  assert.equal(saved.length, 1);
  assert.deepEqual(questionSummary(saved[0]!), { questions, outcome: { answers, dismissed: false } });
});

// H3.1f-2: a native main chat turn asks with the loop's bare tool name; the events are otherwise the bridge's.
test("a native turn's question (bare AskUserQuestion) is the same card and saved call", () => {
  let state = event(emptyTranscript, "t:1", { type: "session", cli_session_id: "11111111-2222-4333-8444-555555555555", session_id: "chat-1" });
  state = event(state, "t:2", { type: "tool_use", tool: "AskUserQuestion", call_id: "call_q", input });
  state = event(state, "t:3", { ...asked, call_id: "call_q" });
  const card = state.items.find(isQuestionApproval)!;
  assert.deepEqual(questionSummary(card), { questions, outcome: null });
  const answers = { "Hangi veritabanı?": "Postgres", "Hangi testler?": ["Birim"] };
  state = event(state, "t:4", { type: "approval.decided", approval_id: "ap-q", decision: "answered", answers });
  state = event(state, "t:5", { type: "tool_result", tool: "AskUserQuestion", call_id: "call_q", output: JSON.stringify({ answers }) });
  state = event(state, "t:6", { type: "done" });
  const saved = fromWire(JSON.parse(JSON.stringify(toWire(state.items))));
  const call = saved.find((item) => item.kind === "tool")!;
  assert.equal(isQuestionTool(call.tool), true);
  assert.deepEqual(questionSummary(call), { questions, outcome: { answers, dismissed: false } });
});

test("a dismissed or withdrawn question closes without answers", () => {
  let state = event(emptyTranscript, "t:1", asked);
  state = event(state, "t:2", { type: "approval.decided", approval_id: "ap-q", decision: "dismissed" });
  assert.deepEqual(questionSummary(state.items[0]!)?.outcome, { answers: {}, dismissed: true });
  let other = event(emptyTranscript, "t:1", asked);
  other = event(other, "t:2", { type: "approval.decided", approval_id: "ap-q", decision: "canceled" });
  assert.equal(other.items[0]!.decision, "canceled");
  assert.equal(questionSummary(other.items[0]!)?.outcome, null);
  // An approval's decision never carries answers.
  let approval = event(emptyTranscript, "t:1", { type: "approval_request", approval_id: "ap-a", tool: "Bash" });
  approval = event(approval, "t:2", { type: "approval.decided", approval_id: "ap-a", decision: "once", answers: { x: "y" } });
  assert.equal(approval.items[0]!.answers, undefined);
});

test("a replayed question adds no second card", () => {
  // Replay and recovery address events by turn:<id>:<seq>; the same event twice is the same id.
  let state = event(emptyTranscript, "turn:x:2", asked);
  const replayedIds = new Set(state.items.map((item) => item.id));
  if (!replayedIds.has("turn:x:2")) state = event(state, "turn:x:2", asked);
  assert.equal(state.items.filter(isQuestionApproval).length, 1);
});

test("the same question event applied twice leaves one question card", () => {
  let state = event(emptyTranscript, "turn:x:2", asked);
  state = event(state, "turn:x:2", asked);
  assert.equal(state.items.filter(isQuestionApproval).length, 1);
  // Delivered again under another id (a second stream), it is still one card.
  state = event(state, "turn:x:9", asked);
  assert.equal(state.items.filter(isQuestionApproval).length, 1);
});

test("question tool names and malformed inputs", () => {
  assert.equal(isQuestionTool("AskUserQuestion"), true);
  assert.equal(isQuestionTool("mcp__amadeus__AskUserQuestion"), true);
  assert.equal(isQuestionTool("ExitPlanMode"), false);
  assert.equal(parseQuestions({ questions: [] }), null);
  assert.equal(parseQuestions({ questions: [{ question: "x", options: [{}] }] }), null);
  assert.equal(parseQuestions("x"), null);
  assert.equal(parseQuestionResult("not json"), null);
  assert.equal(parseQuestionResult(JSON.stringify({ answers: {} }), true), null);
  assert.deepEqual(parseQuestionResult(JSON.stringify({ answers: {}, note: "kapattı" })), { answers: {}, dismissed: true });
});

test("drafts: single and multi select, Diğer, and the answer body", () => {
  const [single, multi] = questions as [Question, Question];
  let a = toggleQuestionOption(single, emptyQuestionDraft(), "Postgres");
  a = toggleQuestionOption(single, a, "SQLite (Önerilen)");
  assert.equal(draftAnswer(single, a), "SQLite (Önerilen)");
  a = toggleQuestionOther(single, a);
  assert.equal(draftAnswer(single, a), null, "an empty Diğer is not an answer");
  a = { ...a, other: "  MySQL " };
  assert.equal(draftAnswer(single, a), "MySQL");
  assert.deepEqual(a.picked, [], "Diğer replaces the single pick");

  let b = toggleQuestionOption(multi, emptyQuestionDraft(), "Birim");
  b = toggleQuestionOption(multi, b, "Uçtan uca");
  b = toggleQuestionOption(multi, b, "Birim");
  assert.deepEqual(draftAnswer(multi, b), ["Uçtan uca"]);
  b = { ...toggleQuestionOther(multi, b), other: "Yük" };
  assert.deepEqual(draftAnswer(multi, b), ["Uçtan uca", "Yük"]);

  assert.equal(questionAnswerBody(questions, [a, emptyQuestionDraft()]), null);
  assert.deepEqual(questionAnswerBody(questions, [a, b]), { answers: { "Hangi veritabanı?": "MySQL", "Hangi testler?": ["Uçtan uca", "Yük"] } });
  assert.equal(draftAnswer(single, { picked: [], other: "x".repeat(2001), otherOn: true }), null);
});
