import type { TranscriptItem } from "./transcript.ts";

// AskUserQuestion (H2.9b): the model asks the person a question. Live, the gateway raises it as an
// approval_request with kind "question" whose input holds the questions; it is answered at
// POST /v1/harness/approvals/{id}/answer. Saved, it is the AskUserQuestion tool item: the questions are its
// input, the answers its output ({"answers": {...}} or, dismissed, {"answers": {}, "note": ...}).

export interface QuestionOption { label: string; description: string }
export interface Question { question: string; header: string; options: QuestionOption[]; multiSelect: boolean }
export type QuestionAnswerValue = string | string[];
export type QuestionAnswers = Record<string, QuestionAnswerValue>;

export const QUESTION_TOOL = "AskUserQuestion";
// The gateway's free-text limit per answer.
export const QUESTION_MAX_ANSWER_CHARS = 2000;

const isRecord = (value: unknown): value is Record<string, unknown> =>
  typeof value === "object" && value !== null && !Array.isArray(value);

/** Whether a tool name (bare or as the bridge's mcp__amadeus__ alias) is AskUserQuestion. */
export function isQuestionTool(tool: string | undefined): boolean {
  return (tool ?? "").split("__").at(-1)?.toLowerCase() === "askuserquestion";
}

/** Whether an item is the live question card (an approval the model raised to ask). */
export function isQuestionApproval(item: TranscriptItem): boolean {
  return item.kind === "approval" && Boolean(item.approvalId) && isQuestionTool(item.tool);
}

/** The questions of a card's or a tool item's input; null when the input is not a usable question list. */
export function parseQuestions(input: unknown): Question[] | null {
  if (!isRecord(input) || !Array.isArray(input.questions) || input.questions.length === 0) return null;
  const out: Question[] = [];
  for (const raw of input.questions) {
    if (!isRecord(raw) || typeof raw.question !== "string" || !raw.question.trim() || !Array.isArray(raw.options)) return null;
    const options: QuestionOption[] = [];
    for (const option of raw.options) {
      if (!isRecord(option) || typeof option.label !== "string" || !option.label.trim()) return null;
      options.push({ label: option.label, description: typeof option.description === "string" ? option.description : "" });
    }
    out.push({
      question: raw.question, header: typeof raw.header === "string" ? raw.header : "",
      options, multiSelect: raw.multiSelect === true,
    });
  }
  return out;
}

/** Keeps only well-formed answers: a string, or a list of strings. */
export function parseQuestionAnswers(raw: unknown): QuestionAnswers | null {
  if (!isRecord(raw)) return null;
  const out: QuestionAnswers = {};
  for (const [question, value] of Object.entries(raw)) {
    if (typeof value === "string") out[question] = value;
    else if (Array.isArray(value) && value.every((entry) => typeof entry === "string")) out[question] = value as string[];
  }
  return out;
}

export interface QuestionOutcome { answers: QuestionAnswers; dismissed: boolean }

/** What a finished AskUserQuestion tool item's output says the person did; null for an error or another shape. */
export function parseQuestionResult(output: string | undefined, isError?: boolean): QuestionOutcome | null {
  if (!output || isError) return null;
  let parsed: unknown;
  try { parsed = JSON.parse(output); } catch { return null; }
  if (!isRecord(parsed)) return null;
  const answers = parseQuestionAnswers(parsed.answers);
  if (!answers) return null;
  return { answers, dismissed: Object.keys(answers).length === 0 };
}

/** One answer as a line of text. */
export function answerText(value: QuestionAnswerValue | undefined): string {
  if (value === undefined) return "";
  return Array.isArray(value) ? value.join(", ") : value;
}

/** A draft of one question's answer on a card: the options picked, and the free text ("Diğer"). */
export interface QuestionDraft { picked: string[]; other: string; otherOn: boolean }

export const emptyQuestionDraft = (): QuestionDraft => ({ picked: [], other: "", otherOn: false });

/** Toggles an option: a single-select question keeps one pick (and leaves "Diğer"), a multi-select one adds or removes it. */
export function toggleQuestionOption(question: Question, draft: QuestionDraft, label: string): QuestionDraft {
  if (!question.multiSelect) return { ...draft, picked: [label], otherOn: false };
  return draft.picked.includes(label)
    ? { ...draft, picked: draft.picked.filter((entry) => entry !== label) }
    : { ...draft, picked: [...draft.picked, label] };
}

/** Turns "Diğer" on or off; on a single-select question it replaces the picked option. */
export function toggleQuestionOther(question: Question, draft: QuestionDraft): QuestionDraft {
  const otherOn = !draft.otherOn;
  return question.multiSelect ? { ...draft, otherOn } : { ...draft, otherOn, picked: otherOn ? [] : draft.picked };
}

/** The draft's answer, or null while it is not a complete one (nothing picked, or an empty or too long "Diğer"). */
export function draftAnswer(question: Question, draft: QuestionDraft): QuestionAnswerValue | null {
  const other = draft.other.trim();
  if (draft.otherOn && (!other || [...other].length > QUESTION_MAX_ANSWER_CHARS)) return null;
  const values = [...draft.picked.filter((label) => question.options.some((option) => option.label === label)),
    ...(draft.otherOn ? [other] : [])];
  if (values.length === 0) return null;
  if (!question.multiSelect) return values.length === 1 ? values[0]! : null;
  return [...new Set(values)];
}

/** The body of the answer endpoint for a full set of drafts; null until every question has an answer. */
export function questionAnswerBody(questions: Question[], drafts: QuestionDraft[]): { answers: QuestionAnswers } | null {
  const answers: QuestionAnswers = {};
  for (const [index, question] of questions.entries()) {
    const value = draftAnswer(question, drafts[index] ?? emptyQuestionDraft());
    if (value === null) return null;
    answers[question.question] = value;
  }
  return { answers };
}

/** The questions and answers a finished question shows, from the card (live) or the saved tool item. */
export function questionSummary(item: TranscriptItem): { questions: Question[]; outcome: QuestionOutcome | null } | null {
  const questions = parseQuestions(item.input);
  if (!questions) return null;
  if (item.kind === "approval") {
    if (item.decision === "dismissed") return { questions, outcome: { answers: {}, dismissed: true } };
    if (item.decision === "answered") return { questions, outcome: { answers: item.answers ?? {}, dismissed: false } };
    return { questions, outcome: null };
  }
  return { questions, outcome: parseQuestionResult(item.output, item.isError) };
}
