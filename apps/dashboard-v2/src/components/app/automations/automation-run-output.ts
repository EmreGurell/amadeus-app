import type { RuleRun, RuleRunOutputPreview, TaskStatus } from "@/lib/api";
import { t } from "@amadeus/chat-core/i18n";

const OUTPUT_TRUNCATION_SUFFIX = t("… (kısaltıldı)");

export type RuleRunOutputRequest = (path: string) => Promise<RuleRunOutputPreview>;

export function automationRunOutputCacheKey(run: Pick<RuleRun, "task_status" | "task_updated_at">): string {
  return JSON.stringify([run.task_status ?? null, run.task_updated_at ?? null]);
}

export function isAutomationTaskInProgress(status: TaskStatus | null | undefined): boolean {
  return status === "pending" || status === "running" || status === "paused";
}

export function requestRuleRunOutput(
  ruleId: number,
  runId: number,
  expanded: boolean,
  request: RuleRunOutputRequest,
): Promise<RuleRunOutputPreview> | null {
  if (!expanded) return null;
  return request(`/rules/${ruleId}/runs/${runId}/output`);
}

export function formatAutomationRunPreview(preview: string, truncated: boolean): string {
  return truncated ? `${preview}${OUTPUT_TRUNCATION_SUFFIX}` : preview;
}
