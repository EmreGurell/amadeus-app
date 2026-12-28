import type { Rule, RuleRun, RuleTriggerConfig, RoutineSource, TaskStatus } from "@/lib/api";
import type { AutomationTarget } from "./automation-types";
import { automationTaskErrorLabel, classifyAutomationRun, isCancelledTaskError } from "./automation-run-stats.ts";
import { locale, t } from "@amadeus/chat-core/i18n";

const WEEKDAY_LABELS: Record<string, string> = {
  mon: t("Pzt"), tue: t("Sal"), wed: t("Çar"), thu: t("Per"), fri: t("Cum"), sat: t("Cmt"), sun: t("Paz"),
};
const MEMORY_LABELS: Record<string, string> = {
  user: t("Kullanıcı"), projects: t("Projeler"), decisions: t("Kararlar"), conversations: t("Konuşmalar"),
};
const SKIP_REASON_LABELS: Record<string, string> = {
  disabled: t("Otomasyon devre dışı"),
  chain_depth_limit: t("Otomasyon zinciri sınırına ulaştı"),
  routine_source_permission_changed: t("Kaynak izni değişti"),
  routine_delivery_permission_changed: t("Teslimat izni değişti"),
  routine_agent_required: t("Sabit bot hedefi gerekli"),
  routine_agent_unavailable: t("Bot bulunamadı veya devre dışı"),
  open_work_unavailable: t("Açık işler okunamadı"),
  no_agent_for_brand: t("Marka için etkin bot yok"),
  scheduler_error: t("Zamanlayıcı hatası"),
  // H7.2b: an agent's rule closes after 30 days, and agents share an hourly ceiling.
  expired: t("Süresi doldu, kapandı"),
  agent_rate_limited: t("Bot işleri için saatlik koşu sınırı doldu"),
};
const RUN_ORIGIN_LABELS: Record<string, string> = {
  schedule: t("Zamanlama"),
  status: t("Durum"),
  legacy: t("Elle"),
  manual: t("Elle"),
};

export function memoryScopeLabel(scope: string): string {
  const key = scope.replace(/^vault:/u, "");
  return MEMORY_LABELS[key] ?? key;
}

export function describeAutomationTrigger(
  config: RuleTriggerConfig,
  skillName: (skillId: string) => string,
): string {
  if (config.type === "interval") {
    return config.every_minutes % 60 === 0
      ? t("Her {everyminutes} saatte", { everyminutes: config.every_minutes / 60 })
      : t("Her {everyminutes} dakikada", { everyminutes: config.every_minutes });
  }
  if (config.type === "daily") return t("Her gün {at}", { at: config.at });
  if (config.type === "weekly") return `${config.days.map((day) => WEEKDAY_LABELS[day] ?? day).join(", ")} ${config.at}`;
  if (config.type === "once") return t("Tek sefer · {at}", { at: formatAutomationDate(config.at) });
  if (config.type === "status") return t("Okunmamış e-posta · {skillName}", { skillName: skillName(config.source_skill_id) });
  if (config.name === "email.received") return t("{skillName}: yeni posta", { skillName: skillName(config.source_skill_id ?? "") });
  return config.source_skill_id ? `${skillName(config.source_skill_id)}: ${config.name}` : t("Olay: {name}", { name: config.name });
}

export function automationTriggerKind(config: RuleTriggerConfig): Rule["trigger_kind"] {
  if (config.type === "event") return "event";
  if (config.type === "status") return "status";
  return "schedule";
}

export function formatAutomationDate(value: string | Date): string {
  const date = value instanceof Date ? value : new Date(value);
  if (Number.isNaN(date.getTime())) return "—";
  return new Intl.DateTimeFormat(locale(), { day: "numeric", month: "short", hour: "2-digit", minute: "2-digit" }).format(date);
}

// What an agent's rule says of itself beyond its name (H7.2b): where it runs
// and when it closes. Nothing for the person's own rules.
export function agentRuleNotes(rule: Pick<Rule, "created_via" | "runner" | "expires_at" | "expired" | "delivers_to">): { runsOn?: string; ends?: string; delivers?: string } {
  if (rule.created_via !== "agent") return {};
  const notes: { runsOn?: string; ends?: string; delivers?: string } = {};
  // H7.2d: where the accepted result is written.
  if (rule.delivers_to === "origin_chat") notes.delivers = t("Sonuç: kuran sohbete");
  else if (rule.delivers_to === "result_chat") notes.delivers = t("Sonuç: ayrı sohbete");
  if (rule.runner === "desktop") notes.runsOn = t("Yalnız bilgisayar açıkken koşar");
  else if (rule.runner === "server") notes.runsOn = t("Sunucuda koşar");
  if (rule.expired) notes.ends = t("Süresi doldu, kapandı");
  else if (rule.expires_at) {
    const date = new Date(rule.expires_at);
    if (!Number.isNaN(date.getTime())) {
      notes.ends = t("{value} tarihinde kapanır", { value: new Intl.DateTimeFormat(locale(), { day: "numeric", month: "short", year: "numeric" }).format(date) });
    }
  }
  return notes;
}

export function formatRelativeAutomationTime(value: string | null, now = new Date()): string {
  if (!value) return "—";
  const timestamp = new Date(value).getTime();
  if (!Number.isFinite(timestamp)) return "—";
  const minutes = Math.max(0, Math.floor((now.getTime() - timestamp) / 60_000));
  if (minutes < 1) return t("şimdi");
  if (minutes < 60) return t("{minutes} dk önce", { minutes });
  const hours = Math.floor(minutes / 60);
  if (hours < 24) return t("{hours} sa önce", { hours });
  const days = Math.floor(hours / 24);
  if (days < 30) return t("{days} g önce", { days });
  return formatAutomationDate(value);
}

export function runOriginLabel(run: Pick<RuleRun, "origin" | "event_name">): string {
  if (run.origin === "event") {
    return run.event_name ? t("Olay · {name}", { name: run.event_name }) : t("Olay");
  }
  return RUN_ORIGIN_LABELS[run.origin] ?? t("Elle");
}

// H7.2d: the run had nothing new to report and wrote nothing to any chat.
export function deliverySilent(detail: RuleRun["detail"] | null): boolean {
  return Array.isArray(detail?.delivery) && detail.delivery.some((item) => typeof item === "object" && item !== null && "status" in item && item.status === "silent");
}

export function runOutcomeLabel(run: {
  outcome: RuleRun["outcome"];
  detail?: RuleRun["detail"];
  task_status?: TaskStatus | null;
  task_error?: string | null;
  task_review_pending?: boolean;
  task_cancelled?: boolean;
  classification?: "success" | "failure" | "pending" | "neutral";
}): string {
  if (run.task_cancelled || isCancelledTaskError(run.task_error)) return t("İptal edildi");
  if (run.task_status === "pending") return t("Çalıştırıcı bekleniyor");
  const state = run.classification ?? classifyAutomationRun({
    outcome: run.outcome,
    detail: run.detail ?? null,
    task_status: run.task_status,
    task_error: run.task_error,
  });
  if (state === "success") return deliverySilent(run.detail ?? null) ? t("Tamamlandı · sessiz") : t("Tamamlandı");
  if (state === "failure") {
    const label = run.outcome === "error" || run.task_status === "error" ? t("Hata") : t("Teslimat hatası");
    const reason = runDetailReason(run.detail ?? null) || automationTaskErrorLabel(run.task_error);
    return reason ? `${label} · ${reason}` : label;
  }
  if (state === "pending") return t("Teslim bekleniyor");
  if (run.task_status === "paused") {
    if (run.task_review_pending || automationTaskErrorLabel(run.task_error) === t("İnceleme bekliyor")) return t("İnceleme bekliyor");
    return t("Duraklatıldı");
  }
  if (run.outcome === "skipped") return t("Atlandı{reasonSuffix}", { reasonSuffix: reasonSuffix(run.detail ?? null) });
  if (run.task_status === "running") return t("Görev sürüyor");
  return run.outcome === "created" ? t("Görev oluşturuldu") : t("Hata");
}

export function automationRunDotTone(run: {
  outcome: RuleRun["outcome"];
  detail?: RuleRun["detail"];
  task_status?: TaskStatus | null;
  task_error?: string | null;
  classification?: "success" | "failure" | "pending" | "neutral";
} | undefined): string {
  if (!run || run.task_status === "pending") return "bg-text-dim";
  const state = run.classification ?? classifyAutomationRun({
    outcome: run.outcome,
    detail: run.detail ?? null,
    task_status: run.task_status,
    task_error: run.task_error,
  });
  return state === "success" ? "bg-success" : state === "failure" ? "bg-error" : "bg-text-dim";
}

export function runDetailReason(detail: Record<string, unknown> | null): string {
  const error = typeof detail?.error === "string" ? detail.error : null;
  if (error) return error;
  const reason = typeof detail?.reason === "string" ? detail.reason : null;
  if (reason === "missed_tolerance") {
    const scheduledFor = typeof detail?.scheduled_for === "string" ? new Date(detail.scheduled_for) : null;
    const time = scheduledFor && Number.isFinite(scheduledFor.getTime())
      ? new Intl.DateTimeFormat(locale(), { hour: "2-digit", minute: "2-digit" }).format(scheduledFor)
      : t("Zamanlama");
    return t("{time} kaçırıldı — o saatte bilgisayar ya da uygulama kapalıydı", { time });
  }
  if (reason === "target_agent_missing" || reason === "target_agent_disabled") {
    const agentId = typeof detail?.agent_id === "string" ? detail.agent_id : "bot";
    return reason === "target_agent_missing" ? t("Bot bulunamadı: {agentId}", { agentId }) : t("Bot devre dışı: {agentId}", { agentId });
  }
  return reason ? SKIP_REASON_LABELS[reason] ?? reason : "";
}

function reasonSuffix(detail: Record<string, unknown> | null): string {
  const reason = runDetailReason(detail);
  return reason ? ` · ${reason}` : "";
}

export function describeAutomationSource(source: RoutineSource, skillName: (skillId: string) => string): string {
  if (source.type === "open_work") return t("Açık işler");
  if (source.type === "memory") return memoryScopeLabel(source.scope);
  return skillName(source.skill_id);
}

export function automationTargetLabel(target: AutomationTarget | null, agents: readonly { id: string; name: string }[], providers: readonly { id: string; label: string }[]): string {
  if (!target) return t("Bot seçilmedi");
  if (target.kind === "agent") return agents.find((agent) => agent.id === target.agentId)?.name ?? target.agentId;
  const brandLabel = providers.find((provider) => provider.id === target.brand)?.label ?? target.brand;
  if (!target.model) return t("{brandLabel} (rastgele {brandLabel} botu)", { brandLabel });
  return [brandLabel, target.model, target.effort ? t("efor {effort}", { effort: target.effort }) : "", target.fast ? t("hızlı mod") : ""]
    .filter(Boolean).join(" · ");
}

export function nextAutomationRunLabel(rule: Pick<Rule, "trigger_config" | "next_run_at">): string {
  if (rule.trigger_config.type === "event") return t("Olay gelince");
  if (rule.trigger_config.type === "status") return t("Durum kontrolünde");
  return rule.next_run_at ? formatAutomationDate(rule.next_run_at) : "—";
}
