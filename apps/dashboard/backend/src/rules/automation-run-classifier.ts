import { TASK_CANCELLED } from '../tasks/task-review-markers';

export type AutomationRunState = 'success' | 'failure' | 'pending' | 'neutral';

export interface AutomationRunLike {
  outcome: 'created' | 'skipped' | 'error';
  detail: Record<string, unknown> | null;
  task_status?: 'pending' | 'running' | 'paused' | 'done' | 'error' | null;
  task_error?: string | null;
}

function deliveryFailed(detail: Record<string, unknown> | null): boolean {
  if (!Array.isArray(detail?.delivery)) return false;
  return detail.delivery.some((attempt) =>
    typeof attempt === 'object' && attempt !== null && 'status' in attempt
      && (attempt.status === 'failed' || attempt.status === 'blocked_adapter_unavailable'),
  );
}

function connectorDeliveryPending(detail: Record<string, unknown> | null): boolean {
  if (!Array.isArray(detail?.delivery)) return false;
  return detail.delivery.some((attempt) =>
    typeof attempt === 'object' && attempt !== null
      && 'type' in attempt && attempt.type === 'connector'
      && 'status' in attempt && attempt.status === 'pending_result',
  );
}

function connectorDeliverySucceeded(detail: Record<string, unknown> | null): boolean {
  if (!Array.isArray(detail?.delivery)) return true;
  return detail.delivery.every((attempt) =>
    typeof attempt !== 'object' || attempt === null || !('type' in attempt)
      || attempt.type !== 'connector'
      || ('status' in attempt && attempt.status === 'sent'),
  );
}

export function classifyAutomationRun(run: AutomationRunLike): AutomationRunState {
  const cancelled = run.task_status === 'error'
    && (run.task_error?.startsWith(TASK_CANCELLED) ?? false);
  if (cancelled) return 'neutral';
  if (run.outcome === 'error' || run.task_status === 'error' || deliveryFailed(run.detail)) {
    return 'failure';
  }
  if (connectorDeliveryPending(run.detail)) return 'pending';
  if (run.outcome === 'created' && run.task_status === 'done' && connectorDeliverySucceeded(run.detail)) {
    return 'success';
  }
  return 'neutral';
}
