import { Brain, CalendarClock, Clock3, Link2, UserRound } from "@/components/icons";
import type { ReactNode } from "react";
import type { DashboardSkill, Provider, Rule, RuleRun, RuleRunSummary, RuleRunSummaryDay } from "@/lib/api";
import type { AdminAgent } from "@/hooks/use-agents-admin";
import { AgentAvatar } from "@/components/app/agent-avatar";
import { ProviderLogo } from "@/components/app/settings-accounts";
import { AgentNotice } from "@/components/app/customize/agent-dialog-ui";
import { Switch } from "@/components/ui/switch";
import { DiscordLogoIcon, GmailLogoIcon } from "@/components/app/icons";
import { automationRunDotTone, automationTargetLabel, describeAutomationSource, describeAutomationTrigger, formatRelativeAutomationTime, nextAutomationRunLabel, runOutcomeLabel } from "./automation-format";
import { deliveryTargetsForAutomation, GMAIL_ACCOUNT_SKILL_ID, DISCORD_ACCOUNT_SKILL_ID, sourcesForAutomation, type AutomationForm } from "./automation-form";
import type { AutomationTarget } from "./automation-types";
import { AutomationSkillIcon } from "./automation-resources";
import { automationAgentTargetStatus } from "./automation-target-health";
import { t } from "@amadeus/chat-core/i18n";

function PreviewToggle({ enabled, onChange }: { enabled: boolean; onChange: (enabled: boolean) => void }) {
  return <Switch aria-label={t("Etkin")} checked={enabled} onCheckedChange={onChange} />;
}

function Row({ icon, label, value }: { icon: ReactNode; label: string; value: ReactNode }) {
  return <div className="grid min-w-0 grid-cols-[16px_84px_minmax(0,1fr)] items-center gap-2 text-[12px]"><span className="flex justify-center text-muted-foreground">{icon}</span><span className="text-muted-foreground">{label}</span><span className="min-w-0 text-right text-foreground">{typeof value === "string" ? <span className="block truncate" title={value}>{value}</span> : value}</span></div>;
}

function targetIcon(target: AutomationTarget | null, agents: AdminAgent[], providers: Provider[]) {
  if (target?.kind === "agent") {
    const agent = agents.find((row) => row.id === target.agentId);
    return agent ? <AgentAvatar agent={agent} size={16} /> : <UserRound aria-hidden="true" className="size-4" />;
  }
  if (target?.kind === "brand") {
    const provider = providers.find((row) => row.id === target.brand);
    return provider ? <ProviderLogo provider={provider} size={16} /> : <span aria-hidden="true" className="size-4" />;
  }
  return <UserRound aria-hidden="true" className="size-4" />;
}

function toolIcons(form: AutomationForm, skills: DashboardSkill[]) {
  const ids = [
    ...sourcesForAutomation(form).flatMap((source) => source.type === "skill" ? [source.skill_id] : []),
    ...deliveryTargetsForAutomation(form).flatMap((target) => target.type === "connector" ? [target.skill_id] : []),
  ];
  const uniqueIds = [...new Set(ids)];
  return uniqueIds.flatMap((id) => {
    if (id === DISCORD_ACCOUNT_SKILL_ID) return [<DiscordLogoIcon key={id} size={17} />];
    if (id === GMAIL_ACCOUNT_SKILL_ID) return [<GmailLogoIcon key={id} size={17} />];
    const skill = skills.find((row) => row.id === id);
    return skill ? [<AutomationSkillIcon key={id} skill={skill} size={17} />] : [];
  });
}

function sourcesLabel(form: AutomationForm, skills: DashboardSkill[]): string {
  const sources = sourcesForAutomation(form);
  if (sources.length === 0) return "—";
  return sources.map((source) => describeAutomationSource(source, (id) => skills.find((skill) => skill.id === id)?.name ?? id)).join(", ");
}

function deliveryLabel(form: AutomationForm, skills: DashboardSkill[]): string {
  const targets = deliveryTargetsForAutomation(form);
  if (targets.length === 0) return "—";
  return targets.map((target) => target.type === "agent_chat" ? t("Bot sohbeti") : target.type === "origin_chat" ? t("Kuran sohbet") : target.skill_id === DISCORD_ACCOUNT_SKILL_ID ? "Discord" : skills.find((skill) => skill.id === target.skill_id)?.name ?? target.skill_id).join(", ");
}

function MiniBars({ summaryDays, count }: { summaryDays: RuleRunSummaryDay[] | null; count: number }) {
  if (!summaryDays) return <span aria-label={t("Çalışma istatistiği alınamadı")} className="font-mono text-[14px] text-muted-foreground">—</span>;
  const days = summaryDays.slice(-count);
  const maxCount = Math.max(1, ...days.map((day) => day.total));
  return <div aria-label={t("{count} günlük çalışma grafiği", { count })} className="flex h-7 w-[80px] shrink-0 items-end justify-end gap-1" role="img">{days.map((day) => {
    const height = day.total ? Math.max(4, Math.round((day.total / maxCount) * 24)) : 4;
    const color = day.failed > 0 ? "var(--error)" : day.success > 0 ? "var(--success)" : "var(--panel-border)";
    return <span aria-label={t("{date}: {total} çalışma", { date: day.date, total: day.total })} className="w-2 shrink-0 rounded-[2px]" key={day.date} style={{ height, backgroundColor: color }} />;
  })}</div>;
}

function WorkHistory({ rule, summary, latestRun }: { rule?: Rule; summary: RuleRunSummary | null; latestRun?: RuleRun }) {
  if (!rule) return null;
  const ruleSummary = summary?.rules[rule.id];
  const days = ruleSummary?.daily.slice(-7) ?? null;
  const runCount = days?.reduce((sum, day) => sum + day.total, 0) ?? 0;
  const successCount = days?.reduce((sum, day) => sum + day.success, 0) ?? 0;
  const recent = latestRun ?? ruleSummary?.last_run ?? undefined;
  const latestText = recent ? `${formatRelativeAutomationTime(recent.fired_at)} · ${runOutcomeLabel(recent)}` : formatRelativeAutomationTime(null);
  return <section className="grid min-w-0 w-full gap-3 overflow-hidden border-t border-[var(--customize-divider)] pt-4">
    <div className="min-w-0"><p className="m-0 text-[12px] text-[var(--customize-hint)]">{t("Son çalışma")}</p><div className="mt-1 flex min-w-0 items-start gap-2 text-[12px] text-muted-foreground"><span aria-hidden="true" className={`mt-1 size-1.5 shrink-0 rounded-full ${automationRunDotTone(recent)}`} /><span className="line-clamp-2 min-w-0 flex-1 break-words [overflow-wrap:anywhere]" title={latestText}>{latestText}</span></div></div>
    <div className="grid min-w-0 grid-cols-[minmax(0,1fr)_80px] items-end gap-3"><div className="min-w-0"><p className="m-0 text-[12px] text-[var(--customize-hint)]">{t("Son 7 gün")}</p><p className="m-0 mt-1 break-words text-[12px] text-muted-foreground">{summary ? t("{runCount} çalışma · {successCount} başarılı", { runCount, successCount }) : t("Çalışma istatistiği alınamadı.")}</p></div><MiniBars count={7} summaryDays={days} /></div>
  </section>;
}

export function AutomationPreview({ form, rule, runSummary, latestRun, agents, providers, skills, saving, onEnabledChange }: {
  form: AutomationForm;
  rule?: Rule;
  runSummary: RuleRunSummary | null;
  latestRun?: RuleRun;
  agents: AdminAgent[];
  providers: Provider[];
  skills: DashboardSkill[];
  saving: boolean;
  onEnabledChange: (enabled: boolean) => void;
}) {
  const selectedAgentId = form.target?.kind === "agent" ? form.target.agentId : null;
  const selectedBrand = form.target?.kind === "brand" ? form.target.brand : null;
  const selectedAgent = selectedAgentId ? agents.find((agent) => agent.id === selectedAgentId) : undefined;
  const selectedProvider = selectedBrand ? providers.find((provider) => provider.id === selectedBrand) : undefined;
  const canRenderTargetLogo = form.target?.kind === "agent" ? Boolean(selectedAgent) : Boolean(selectedProvider);
  const previewSkills = form.target?.kind === "agent" ? skills : [];
  const taskSummary = form.prompt.trim() || t("Görev açıklaması eklendiğinde burada görünür.");
  const targetStatus = automationAgentTargetStatus(form.target, agents);
  const tools = toolIcons(form, previewSkills);
  const currentRule = rule ? { ...rule, trigger_config: form.trigger } : undefined;
  const nextRun = !rule || JSON.stringify(form.trigger) !== JSON.stringify(rule.trigger_config)
    ? form.trigger.type === "event" ? t("Olay gelince") : form.trigger.type === "status" ? t("Durum kontrolünde") : t("Kaydedince hesaplanır")
    : nextAutomationRunLabel(rule);
  return <aside aria-label={t("Otomasyon önizlemesi")} className="h-fit min-w-0 max-w-full overflow-hidden rounded-lg border border-[var(--customize-border)] glass-surface p-5 xl:sticky xl:top-2">
    <div className="flex items-center justify-between"><span className="text-[12px] text-[var(--customize-hint)]">{t("Önizleme")}</span><PreviewToggle enabled={form.enabled} onChange={onEnabledChange} /></div>
    <h2 className="mt-3 mb-0 truncate text-[16px] font-semibold text-foreground">{form.name.trim() || t("Yeni otomasyon")}</h2>
    <p className="mt-2 mb-0 line-clamp-2 min-h-8 break-words text-[12px] leading-4 text-muted-foreground [overflow-wrap:anywhere]">{taskSummary}</p>
    <div className="my-4 h-px bg-[var(--customize-divider)]" />
    <div className="grid gap-3">
      <Row icon={canRenderTargetLogo ? targetIcon(form.target, agents, providers) : <UserRound aria-hidden="true" className="size-4" />} label={t("Bot")} value={targetStatus ? <span className="block min-w-0 truncate text-warning">{targetStatus.label}</span> : form.target?.kind === "brand" && !form.target.model
        ? <span className="block min-w-0"><span className="block truncate" title={automationTargetLabel(form.target, agents, providers)}>{automationTargetLabel(form.target, agents, providers)}</span><span className="block break-words text-[12px] text-warning [overflow-wrap:anywhere]">{t("model seçilmemiş — bir model seç")}</span></span>
        : <span className="block min-w-0 truncate" title={automationTargetLabel(form.target, agents, providers)}>{automationTargetLabel(form.target, agents, providers)}</span>} />
      <Row icon={<Clock3 aria-hidden="true" className="size-3.5" />} label={t("Tetikleyici")} value={describeAutomationTrigger(form.trigger, (id) => skills.find((skill) => skill.id === id)?.name ?? (id === GMAIL_ACCOUNT_SKILL_ID ? "Gmail" : id))} />
      <Row icon={<Brain aria-hidden="true" className="size-3.5" />} label={t("Kaynaklar")} value={<span className="flex min-w-0 items-center justify-end gap-1.5"><span className="truncate">{sourcesLabel(form, previewSkills)}</span>{tools.length > 0 && <span aria-label={t("Kaynak ve teslim logoları")} className="flex shrink-0 items-center gap-1">{tools}</span>}</span>} />
      <div className="grid grid-cols-[16px_84px_minmax(0,1fr)] items-start gap-2 text-[12px]"><span className="flex justify-center pt-0.5 text-muted-foreground"><Link2 aria-hidden="true" className="size-3.5" /></span><span className="text-muted-foreground">{t("Teslim")}</span><span className="truncate text-right text-foreground">{deliveryLabel(form, previewSkills)}</span></div>
      <Row icon={<CalendarClock aria-hidden="true" className="size-3.5" />} label={t("Sonraki çalışma")} value={nextRun} />
    </div>
    {rule && <><div className="my-4 h-px bg-[var(--customize-divider)]" /><WorkHistory latestRun={latestRun} rule={currentRule} summary={runSummary} /></>}
    {saving && <AgentNotice>{t("Kaydediliyor…")}</AgentNotice>}
  </aside>;
}
