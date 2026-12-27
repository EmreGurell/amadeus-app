import {
  answerText, isQuestionApproval, isQuestionTool, questionSummary, type Question, type TranscriptItem,
} from '@amadeus/chat-core';

// The model's question card (AskUserQuestion, H2.9b). Mirrors desktop components/app/question-card.tsx: live, it is
// the approval item with kind "question" and answered on the card; finished, it is a read-only summary, read either
// from the card or, after a reload, from the saved AskUserQuestion tool call.

export type QuestionOutcomeKind = 'answered' | 'dismissed' | 'gone';

export interface QuestionCardModel {
  // Null for a summary read back from the saved tool call: nothing to answer there.
  approvalId: string | null;
  callId: string | null;
  questions: Question[];
  // Per question, the answer as one line (empty when unanswered).
  answers: string[];
  outcome: QuestionOutcomeKind | null;
  outcomeText: string | null;
  // No outcome yet: the pending strip counts the card like an approval.
  decision: TranscriptItem['decision'] | null;
  error: string | null;
}

const OUTCOME_TEXT: Record<QuestionOutcomeKind, string> = {
  answered: 'Yanıtlandı', dismissed: 'Yanıtlanmadan kapatıldı', gone: 'Soru iptal edildi',
};

export function questionCardModel(item: TranscriptItem): QuestionCardModel | null {
  const live = isQuestionApproval(item);
  const saved = item.kind === 'tool' && isQuestionTool(item.tool) && item.completed === true && !item.isError;
  if (!live && !saved) return null;
  const summary = questionSummary(item);
  if (!summary) return null;
  const outcome: QuestionOutcomeKind | null = live && item.decision === 'canceled' ? 'gone'
    : summary.outcome ? summary.outcome.dismissed ? 'dismissed' : 'answered' : null;
  // A saved call whose result is not an answer (another shape) stays an ordinary tool row.
  if (saved && outcome === null) return null;
  const answers = summary.questions.map((question) => outcome === 'answered' ? answerText(summary.outcome?.answers[question.question]) : '');
  return {
    approvalId: live ? item.approvalId! : null, callId: item.callId ?? null,
    questions: summary.questions, answers,
    outcome, outcomeText: outcome ? OUTCOME_TEXT[outcome] : null,
    decision: outcome === null ? null : outcome === 'gone' ? 'canceled' : outcome,
    error: item.approvalError ?? null,
  };
}

// Ids of AskUserQuestion calls whose card is in the transcript: the card stands for the call (desktop message-parts).
export function questionCallIds(items: TranscriptItem[]): Set<string> {
  const ids = new Set<string>();
  for (const item of items) if (isQuestionApproval(item) && item.callId) ids.add(item.callId);
  return ids;
}
