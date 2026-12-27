import { ApiError, apiJson } from "@/lib/api";
import { targetTail } from "@/lib/session-ref";
import type { QuestionAnswers } from "@amadeus/chat-core/question";

// The model's question (AskUserQuestion, H2.9b) is answered at its own endpoint, next to the approval decision:
// {"answers": {...}} or {"dismissed": true}.

export type QuestionReplyBody = { answers: QuestionAnswers } | { dismissed: true };
export type QuestionAnswerResult = "sent" | "gone";

// 404: the question was answered elsewhere, withdrawn, or its turn ended; the card stops asking.
// `env` is where the chat runs ("local", or a server id): the answer goes to the gateway that asked.
export async function answerQuestion(approvalId: string, body: QuestionReplyBody, env?: string): Promise<QuestionAnswerResult> {
  try {
    await apiJson<void>("gateway", "POST", `/v1/harness/approvals/${encodeURIComponent(approvalId)}/answer`, body, ...targetTail(env));
    return "sent";
  } catch (error) {
    if (error instanceof ApiError && error.status === 404) return "gone";
    throw error;
  }
}

export type QuestionSent = { answers: QuestionAnswers } | { dismissed: true } | { gone: true };

// Answers this window already gave, so a card that remounts before the stream's approval.decided arrives does not
// ask again (the plan card keeps the same memory).
const settled = new Map<string, QuestionSent>();
export const settledQuestion = (approvalId: string): QuestionSent | null => settled.get(approvalId) ?? null;
export const rememberQuestion = (approvalId: string, sent: QuestionSent) => { settled.set(approvalId, sent); };
/** For tests. */
export const forgetQuestions = () => { settled.clear(); };
