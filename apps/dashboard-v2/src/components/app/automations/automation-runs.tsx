import { useAutomationEnvironment } from "./automation-environment";
import { bodylessTargetTail } from "@/lib/session-ref";
import { LoaderCircle } from "@/components/icons";
import TaskRows, { type TaskPillTone, type TaskRow } from "@/components/beautiful-ui/task-rows";
import { useEffect, useState } from "react";
import type { RuleRun, RuleRunOutputPreview } from "@/lib/api";
import { automationTaskErrorLabel } from "./automation-run-stats";
import { classifyAutomationRun, type AutomationRunState } from "./automation-run-classifier";
import { deliverySilent, formatAutomationDate, runDetailReason, runOriginLabel, runOutcomeLabel } from "./automation-format";
import { automationRunOutputCacheKey, formatAutomationRunPreview, isAutomationTaskInProgress, requestRuleRunOutput } from "./automation-run-output";
import { apiJson } from "@/lib/api";
import { t, tServer } from "@amadeus/chat-core/i18n";

function deliveryDetails(run: RuleRun): string[] {
  if (!Array.isArray(run.detail?.delivery)) return [];
  return run.detail.delivery.flatMap((item) => {
    if (typeof item !== "object" || item === null) return [];
    const status = "status" in item && typeof item.status === "string" ? item.status : "";
    const error = "error" in item && typeof item.error === "string" ? item.error : "";
    if (status !== "failed" && status !== "blocked_adapter_unavailable") return [];
    return [error || (status === "failed" ? t("Teslimat başarısız") : t("Bu hedefte gönderim adaptörü yok"))];
  });
}

// Runs while the run's detail is shown (mounted), so a collapsed run fetches nothing.
function useRunOutput(ruleId: number, run: RuleRun) {
  const env = useAutomationEnvironment();
  const [previewEntry, setPreviewEntry] = useState<{ cacheKey: string; preview: RuleRunOutputPreview } | null>(null);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const cacheKey = JSON.stringify([env, ruleId, run.id, automationRunOutputCacheKey(run)]);
  const preview = previewEntry?.cacheKey === cacheKey ? previewEntry.preview : null;
  useEffect(() => {
    if (run.task_id === null) {
      setPreviewEntry(null);
      setLoading(false);
      setError(null);
      return;
    }
    let active = true;
    setPreviewEntry(null);
    setLoading(true);
    setError(null);
    const request = requestRuleRunOutput(ruleId, run.id, true, (path) =>
      apiJson<RuleRunOutputPreview>("backend", "GET", path, ...bodylessTargetTail(env)),
    );
    if (!request) {
      setLoading(false);
      return;
    }
    void request.then((nextPreview) => {
      if (active) setPreviewEntry({ cacheKey, preview: nextPreview });
    }).catch((cause: unknown) => {
      if (active) setError(tServer(cause instanceof Error ? cause.message : String(cause)));
    }).finally(() => { if (active) setLoading(false); });
    return () => { active = false; };
  }, [cacheKey, env, ruleId, run.id, run.task_id]);
  return { preview, loading, error };
}

// The expanded body of a run: links, reasons and the task's output, fetched while it is shown.
function RunDetail({ run, onOpenTask, onOpenResult }: { run: RuleRun; onOpenTask: (taskId: number) => unknown; onOpenResult: (sessionId: number) => unknown }) {
  const taskOutput = useRunOutput(run.rule_id, run);
  const taskInProgress = isAutomationTaskInProgress(run.task_status);
  const detail = runDetailReason(run.detail);
  const taskError = taskOutput.preview?.error_preview || run.task_error;
  const taskErrorLabel = automationTaskErrorLabel(taskError);
  const taskErrorTruncated = taskOutput.preview?.error_truncated ?? run.task_error_truncated ?? false;
  const outputPreview = taskOutput.preview?.output_preview ?? "";
  const deliveryErrors = deliveryDetails(run);
  const resultId = runResultId(run);
  return <div className="grid gap-2 pb-1 text-[12px] text-muted-foreground">
    {typeof resultId === "number" && <button className="w-fit underline" onClick={() => onOpenResult(resultId)} type="button">{t("Sonuç sohbetini aç")}</button>}
    {run.detail?.origin_missing === true && <p className="m-0">{t("Kuran sohbet silinmiş; sonuç ayrı bir sonuç sohbetine yazıldı.")}</p>}
    {deliverySilent(run.detail) && <p className="m-0">{t("Bildirilecek yeni bir şey yoktu; hiçbir sohbete yazılmadı.")}</p>}
    {run.task_id !== null && <button className="w-fit underline" onClick={() => onOpenTask(run.task_id!)} type="button">{t("Görevi incele")}</button>}
    {detail && <p className="m-0">{detail}</p>}
    {taskErrorLabel && <p className="m-0 text-error">{taskErrorLabel}{taskErrorTruncated ? t("… (kısaltıldı)") : ""}</p>}
    {deliveryErrors.map((error) => <p className="m-0 text-error" key={error}>{error}</p>)}
    {taskInProgress && <p aria-live="polite" className="m-0">{t("Görev sürüyor…")}</p>}
    {taskOutput.loading && !taskInProgress && <p aria-live="polite" className="m-0">{t("Görev çıktısı yükleniyor…")}</p>}
    {taskOutput.error && <p className="m-0 text-error">{t("Görev çıktısı alınamadı: {error}", { error: taskOutput.error })}</p>}
    {outputPreview && <pre className="m-0 max-h-40 overflow-auto whitespace-pre-wrap rounded-md bg-[var(--customize-input)] p-2 font-sans text-[12px] leading-4 text-foreground">{formatAutomationRunPreview(outputPreview, taskOutput.preview?.output_truncated ?? false)}</pre>}
    {!detail && !taskErrorLabel && deliveryErrors.length === 0 && !outputPreview && !taskOutput.loading && !taskOutput.error && !taskInProgress && <p className="m-0">{t("Görev ayrıntısı yok.")}</p>}
  </div>;
}

function runResultId(run: RuleRun): number | null | undefined {
  return Array.isArray(run.detail?.delivery) ? run.detail.delivery.find((item) => item && typeof item === "object" && (item.type === "agent_chat" || item.type === "origin_chat") && item.status === "sent" && Number.isInteger(item.chat_session_id))?.chat_session_id : null;
}

const RUN_PILL_TONES: Record<AutomationRunState, TaskPillTone> = {
  success: "green", failure: "red", pending: "neutral", neutral: "neutral",
};

/** One run as a Task Rows row: when and why it fired, its outcome as badge and pill, the task number as meta. */
function runRow(run: RuleRun, onOpenTask: (taskId: number) => unknown, onOpenResult: (sessionId: number) => unknown): TaskRow {
  const state = runState(run);
  const inProgress = isAutomationTaskInProgress(run.task_status);
  const hasDetails = run.task_id !== null || Boolean(run.task_error || runDetailReason(run.detail) || deliveryDetails(run).length);
  const label = `${formatAutomationDate(run.fired_at)} · ${runOriginLabel(run)}`;
  return {
    id: String(run.id), label, title: label,
    status: inProgress ? (run.task_status === "running" ? "running" : "pending")
      : state === "success" ? "done" : state === "failure" ? "failed" : "stopped",
    // The outcome is the pill; the task number stays beside it (the reason is in the detail).
    meta: run.task_id !== null ? `#${run.task_id}` : undefined,
    pill: runOutcomeLabel(run), pillTone: RUN_PILL_TONES[state],
    detail: hasDetails ? <RunDetail run={run} onOpenTask={onOpenTask} onOpenResult={onOpenResult} /> : undefined,
  };
}

// The pill's tone follows the same classification as the dot the list used to draw.
function runState(run: RuleRun): AutomationRunState {
  if (run.task_status === "pending") return "pending";
  return classifyAutomationRun({ outcome: run.outcome, detail: run.detail ?? null, task_status: run.task_status, task_error: run.task_error });
}

export function AutomationRuns({ items, loading, hasMore, error, onLoadMore, onOpenTask, onOpenResult }: {
  onOpenResult: (sessionId: number) => unknown;
  onOpenTask: (taskId: number) => unknown;
  items: RuleRun[];
  loading: boolean;
  hasMore: boolean;
  error: string | null;
  onLoadMore: () => void;
}) {
  return <section aria-label={t("Çalışmalar")} className="min-w-0">
    <div className="mb-3 flex items-baseline gap-2"><h2 className="m-0 text-[13px] font-medium">{t("Çalışmalar")}</h2><span className="text-[12px] text-[var(--customize-hint)]">{t("son {itemsLength}", { itemsLength: items.length })}</span></div>
    {error && <p className="rounded-md border border-warning/30 bg-warning/10 px-3 py-2 text-[12px] text-warning">{error}</p>}
    {items.length === 0 && !loading && !error && <p className="text-[12px] text-muted-foreground">{t("Henüz çalışma yok.")}</p>}
    {items.length > 0 && <TaskRows rows={items.map((run) => runRow(run, onOpenTask, onOpenResult))} aria-label={t("Çalışma listesi")}
      labels={{ running: t("Görev sürüyor"), pending: t("Bekliyor") }} />}
    {loading && <div aria-live="polite" className="flex items-center gap-2 py-3 text-[12px] text-muted-foreground"><LoaderCircle aria-hidden="true" className="size-3.5 animate-spin" />{t("Çalışmalar yükleniyor…")}</div>}
    {hasMore && !loading && <button className="mt-3 rounded-lg border border-[var(--customize-border)] px-3 py-1.5 text-[12px] text-muted-foreground hover:text-foreground" onClick={onLoadMore} type="button">{t("Daha fazla")}</button>}
  </section>;
}
