export type AutomationRunState = "success" | "failure" | "pending" | "neutral";
export const TASK_CANCELLED = "cancelled: Kullanıcı tarafından çalıştırılmadan iptal edildi";

export function isCancelledTaskError(value: string | null | undefined): boolean {
  return value?.startsWith(TASK_CANCELLED) ?? false;
}

export interface AutomationRunLike {
  outcome: "created" | "skipped" | "error";
  detail: Record<string, unknown> | null;
  task_status?: "pending" | "running" | "paused" | "done" | "error" | null;
  task_error?: string | null;
}

function deliveryFailed(detail: Record<string, unknown> | null): boolean {
  if (!Array.isArray(detail?.delivery)) return false;
  return detail.delivery.some(
    (attempt) => typeof attempt === "object" && attempt !== null && "status" in attempt
      && (attempt.status === "failed" || attempt.status === "blocked_adapter_unavailable"),
  );
}

function connectorDeliveryPending(detail: Record<string, unknown> | null): boolean {
  if (!Array.isArray(detail?.delivery)) return false;
  return detail.delivery.some(
    (attempt) => typeof attempt === "object" && attempt !== null
      && "type" in attempt && attempt.type === "connector"
      && "status" in attempt && attempt.status === "pending_result",
  );
}

function connectorDeliverySucceeded(detail: Record<string, unknown> | null): boolean {
  if (!Array.isArray(detail?.delivery)) return true;
  return detail.delivery.every(
    (attempt) => typeof attempt !== "object" || attempt === null || !("type" in attempt)
      || attempt.type !== "connector"
      || ("status" in attempt && attempt.status === "sent"),
  );
}

export function classifyAutomationRun(run: AutomationRunLike): AutomationRunState {
  const cancelled = run.task_status === "error" && isCancelledTaskError(run.task_error);
  if (cancelled) return "neutral";
  if (run.outcome === "error" || run.task_status === "error" || deliveryFailed(run.detail)) {
    return "failure";
  }
  if (connectorDeliveryPending(run.detail)) return "pending";
  if (run.outcome === "created" && run.task_status === "done" && connectorDeliverySucceeded(run.detail)) {
    return "success";
  }
  return "neutral";
}
