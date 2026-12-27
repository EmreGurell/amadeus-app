import type { Rule } from "@/lib/api";

export interface AutomationRequestSequenceGate {
  latestSequence: number;
}

export function createAutomationRequestSequenceGate(): AutomationRequestSequenceGate {
  return { latestSequence: 0 };
}

export function beginAutomationRequest(gate: AutomationRequestSequenceGate): number {
  gate.latestSequence += 1;
  return gate.latestSequence;
}

export function isCurrentAutomationRequestResponse(
  gate: AutomationRequestSequenceGate,
  sequence: number,
): boolean {
  return sequence === gate.latestSequence;
}

export interface AutomationRuleListRequestGate extends AutomationRequestSequenceGate {
  mutationSequence: number;
}

export function createAutomationRuleListRequestGate(): AutomationRuleListRequestGate {
  return { latestSequence: 0, mutationSequence: 0 };
}

export function beginAutomationRuleListRequest(gate: AutomationRuleListRequestGate): number {
  return beginAutomationRequest(gate);
}

export function recordAutomationRuleListMutation(gate: AutomationRuleListRequestGate): void {
  gate.mutationSequence = gate.latestSequence;
}

export function isCurrentAutomationRuleListResponse(
  gate: AutomationRuleListRequestGate,
  sequence: number,
): boolean {
  return isCurrentAutomationRequestResponse(gate, sequence) && sequence > gate.mutationSequence;
}

export function applyAutomationRuleListResponse<T>(
  gate: AutomationRuleListRequestGate,
  sequence: number,
  currentRows: T[] | null,
  responseRows: T[],
): T[] | null {
  return isCurrentAutomationRuleListResponse(gate, sequence) ? responseRows : currentRows;
}

export function upsertAutomationRule(rows: Rule[] | null, rule: Rule): Rule[] {
  const current = rows ?? [];
  return current.some((item) => item.id === rule.id)
    ? current.map((item) => item.id === rule.id ? rule : item)
    : [rule, ...current];
}
