import { useEffect, useState } from "react";
import { runOutcomeLabel } from "@/components/app/automations/automation-format";
import { automationTaskErrorLabel } from "@/components/app/automations/automation-run-stats";
import type { ReviewRoute } from "@/components/app/review/review-page";
import { apiJson, type RuleRun } from "@/lib/api";
import { automationRunId } from "@/lib/automation-notices";
import { bodylessTargetTail } from "@/lib/session-ref";
import type { TranscriptItem } from "@/lib/transcript";
import { oneLine } from "@amadeus/chat-core/plain-text";
import { t } from "@amadeus/chat-core/i18n";

const REFRESH_MS = 15_000;
const LABEL_LIMIT = 120;

// What to say about a run whose result is not in its chat. A run that could not be read (null) counts as waiting for the
// review: that is where the person finds it. Null: the result is on its way.
function noteOf(run: RuleRun | null): { text: string; review?: boolean } | null {
  if (!run) return { text: t("Sonuç incelemeni bekliyor"), review: true };
  if (run.task_status === "paused") {
    return automationTaskErrorLabel(run.task_error) === t("İnceleme bekliyor") ? { text: t("Sonuç incelemeni bekliyor"), review: true }
      : { text: t("Otomasyon duraklatıldı, sonuç henüz yok") };
  }
  if (run.task_status === "running" || run.task_status === "pending") return { text: t("Otomasyon sürüyor, sonuç henüz yok") };
  const label = runOutcomeLabel(run);
  return run.task_status === "done" && !label.startsWith(t("Teslimat hatası")) ? null
    : { text: t("Sonuç gelmedi: {oneLine}", { oneLine: oneLine(label, LABEL_LIMIT) }) };
}

// Under an automation's result chat while it holds only notices (H7.3e-3): where the result is. The chat does not say,
// so the run's state is read from the rule the notices name, and again while the note is on screen.
export function ResultReviewNote({ cliSessionId, items, env, onOpenReview }: {
  cliSessionId: string; items: TranscriptItem[]; env: string; onOpenReview?: (route: ReviewRoute) => void;
}) {
  const runId = automationRunId(cliSessionId);
  const ruleId = items.find((item) => item.source)?.source?.id;
  const waiting = runId !== null && items.some((item) => item.kind === "user_notice") && !items.some((item) => item.kind === "text");
  // Undefined until the first answer.
  const [run, setRun] = useState<RuleRun | null>();
  useEffect(() => {
    if (!waiting) return;
    if (ruleId === undefined) { setRun(null); return; }
    let active = true;
    const load = () => {
      if (document.hidden) return;
      void apiJson<{ items: RuleRun[] }>("backend", "GET", `/rules/${ruleId}/runs?limit=100`, ...bodylessTargetTail(env))
        .then((page) => page.items.find((candidate) => candidate.id === runId) ?? null)
        // A failed refresh keeps what was read before.
        .then((found) => { if (active) setRun(found); }, () => { if (active) setRun((known) => known ?? null); });
    };
    setRun(undefined);
    load();
    const timer = window.setInterval(load, REFRESH_MS);
    return () => { active = false; window.clearInterval(timer); };
  }, [waiting, ruleId, runId, env]);
  const note = waiting && run !== undefined ? noteOf(run) : null;
  if (!note) return null;
  return <p role="status" className="flex items-center gap-2 text-[12px] text-muted-foreground">
    {note.text}
    {note.review && onOpenReview && <button type="button" className="shrink-0 text-foreground hover:underline"
      onClick={() => onOpenReview({ page: "review", env, ...(run?.task_id ? { taskId: run.task_id } : {}) })}>{t("İncele")}</button>}
  </p>;
}
