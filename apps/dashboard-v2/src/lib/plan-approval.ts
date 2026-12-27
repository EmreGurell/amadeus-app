import { ApiError, apiJson } from "@/lib/api";
import { targetTail } from "@/lib/session-ref";
import type { TranscriptItem } from "@/lib/transcript";
import { t } from "@amadeus/chat-core/i18n";

// Draft contract (plan-onay.md): in plan mode the gateway turns Claude's ExitPlanMode into an ordinary
// approval request whose input carries the plan. The answer is the usual decision plus an optional
// continue mode (approve) or a rejection note (deny). Everything that depends on that shape lives here.

export type PlanContinueMode = "default" | "acceptEdits";

export const PLAN_CONTINUE_MODES: readonly { id: PlanContinueMode; label: string }[] = [
  { id: "default", label: t("Normal") },
  { id: "acceptEdits", label: t("Düzenlemeleri kabul et") },
];

export type PlanAnswer =
  | { decision: "once"; mode: PlanContinueMode }
  | { decision: "deny"; message?: string };

export interface PlanApproval {
  approvalId: string;
  // The stream's own ExitPlanMode tool_use carries the same id; the card replaces that read-only panel.
  callId?: string;
  // null when the request carried no usable plan text; the card still shows, but cannot be approved.
  plan: string | null;
}

export function planApprovalOf(item: TranscriptItem): PlanApproval | null {
  if (item.kind !== "approval" || !item.approvalId) return null;
  if ((item.tool ?? "").split("__").at(-1)?.toLowerCase() !== "exitplanmode") return null;
  const input = item.input;
  const plan = typeof input === "object" && input !== null && !Array.isArray(input)
    ? (input as Record<string, unknown>).plan : undefined;
  return {
    approvalId: item.approvalId,
    ...(item.callId ? { callId: item.callId } : {}),
    plan: typeof plan === "string" && plan.trim() ? plan : null,
  };
}

export function planAnswerBody(answer: PlanAnswer): Record<string, string> {
  if (answer.decision === "once") return { decision: "once", mode: answer.mode };
  const message = answer.message?.trim();
  return message ? { decision: "deny", message } : { decision: "deny" };
}

export type PlanAnswerResult = "sent" | "gone";

// 404 means the waiting call is already answered elsewhere or went away; the card then stops asking.
// `env` is where the chat runs ("local", or a server id): the answer goes to the gateway that asked.
export async function answerPlanApproval(approvalId: string, answer: PlanAnswer, env?: string): Promise<PlanAnswerResult> {
  try {
    await apiJson<void>("gateway", "POST", `/v1/harness/approvals/${encodeURIComponent(approvalId)}`, planAnswerBody(answer), ...targetTail(env));
    return "sent";
  } catch (error) {
    if (error instanceof ApiError && error.status === 404) return "gone";
    throw error;
  }
}

export type PlanOutcome = "approved" | "rejected" | "gone";

// Answers this window already gave, so a card that remounts (scrolled away, chat switched back) does not ask
// again before the stream's approval.decided has reached the transcript. A 404 never produces that event.
const settled = new Map<string, PlanOutcome>();
export const settledPlanOutcome = (approvalId: string): PlanOutcome | null => settled.get(approvalId) ?? null;
export const rememberPlanOutcome = (approvalId: string, outcome: PlanOutcome) => { settled.set(approvalId, outcome); };
/** For tests. */
export const forgetPlanOutcomes = () => { settled.clear(); };
