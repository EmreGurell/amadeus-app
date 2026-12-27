import type { TranscriptItem } from '@amadeus/chat-core';
import { approvalDecision } from '../application/chat-activity.ts';
import type { PlanContinueMode } from '../domain/chat-transport.ts';

// Plan approval card model. Mirrors desktop lib/plan-approval.ts (planApprovalOf, PLAN_CONTINUE_MODES) and
// components/app/plan-approval-card.tsx (outcomeOf, OUTCOME_TEXT). In plan mode the gateway turns Claude's
// ExitPlanMode into an ordinary approval request whose input carries the plan.

export type { PlanContinueMode };

// Desktop plan-approval.ts:11-14: order and labels; the first is the default.
export const PLAN_CONTINUE_MODES: readonly { id: PlanContinueMode; label: string }[] = [
  { id: 'default', label: 'Normal' },
  { id: 'acceptEdits', label: 'Düzenlemeleri kabul et' },
];
export const DEFAULT_PLAN_CONTINUE_MODE: PlanContinueMode = 'default';
// Desktop plan-approval-card.tsx:89: the note field is capped at 2000 characters.
export const PLAN_NOTE_LIMIT = 2000;

export type PlanOutcome = 'approved' | 'rejected' | 'gone';

// Desktop plan-approval-card.tsx:27-29.
export const PLAN_OUTCOME_TEXT: Record<PlanOutcome, string> = {
  approved: 'Onaylandı', rejected: 'Reddedildi', gone: 'Plan artık beklemiyor',
};

export interface PlanApprovalModel {
  approvalId: string;
  // The stream's own ExitPlanMode tool call carries the same id; the card replaces that row.
  callId: string | null;
  // null when the request carried no usable plan text; the card still shows, but cannot be approved.
  plan: string | null;
  outcome: PlanOutcome | null;
  outcomeText: string | null;
  // No decision yet: the "bekleyen" strip counts the card like an ordinary approval.
  decision: TranscriptItem['decision'] | null;
  error: string | null;
}

export function isExitPlanMode(tool: string | undefined): boolean {
  return (tool ?? '').split('__').at(-1)?.toLowerCase() === 'exitplanmode';
}

// Desktop plan-approval-card.tsx:20-25.
function outcomeOf(decision: TranscriptItem['decision'] | null): PlanOutcome | null {
  if (!decision) return null;
  if (decision === 'deny') return 'rejected';
  if (decision === 'canceled') return 'gone';
  return 'approved';
}

export function planApprovalModel(item: TranscriptItem): PlanApprovalModel | null {
  if (item.kind !== 'approval' || !item.approvalId || !isExitPlanMode(item.tool)) return null;
  const input = typeof item.input === 'object' && item.input !== null && !Array.isArray(item.input)
    ? item.input as Record<string, unknown> : null;
  const plan = input?.plan;
  const decision = approvalDecision(item);
  const outcome = outcomeOf(decision);
  return {
    approvalId: item.approvalId, callId: item.callId ?? null,
    plan: typeof plan === 'string' && plan.trim() ? plan : null,
    outcome, outcomeText: outcome ? PLAN_OUTCOME_TEXT[outcome] : null, decision,
    error: item.approvalError ?? null,
  };
}

// Desktop message-parts.tsx:1210-1211: ids of ExitPlanMode tool calls whose approval card already shows the plan.
export function planCallIds(items: TranscriptItem[]): Set<string> {
  const ids = new Set<string>();
  for (const item of items) {
    const callId = planApprovalModel(item)?.callId;
    if (callId) ids.add(callId);
  }
  return ids;
}
