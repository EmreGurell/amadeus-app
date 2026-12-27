import { useEffect, useMemo, useRef, useState, type KeyboardEvent, type ReactNode } from "react";
import { ArrowUp, CalendarDays, GitPullRequest, Mail, MoreHorizontal, Search, Sparkles, TextSearch, Clock3 } from "@/components/icons";
import { EMPTY_PRIMARY, EmptyState } from "@/components/app/empty-state";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import { AgentAvatar } from "@/components/app/agent-avatar";
import { ProviderLogo } from "@/components/app/settings-accounts";
import { DiscordLogoIcon, GmailLogoIcon } from "@/components/app/icons";
import { AutomationTargetSelect } from "./automation-target-select";
import { AutomationSkillIcon } from "./automation-resources";
import { automationRunDisabledReason, automationTargetFromRule } from "./automation-form";
import { agentRuleNotes, automationRunDotTone, automationTargetLabel, describeAutomationTrigger, formatRelativeAutomationTime, runOutcomeLabel } from "./automation-format";
import { AutomationListTableBody, stopAutomationActionClickPropagation, stopAutomationActionKeyPropagation } from "./automation-list-table";
import type { AdminAgent } from "@/hooks/use-agents-admin";
import type { AccountStatus, DashboardSkill, Provider, RecentRuleRun, Rule, RuleRunSummary, RuleRunSummaryDay } from "@/lib/api";
import type { ModelPickerCatalog } from "@/components/app/model-picker";
import type { AutomationTarget } from "./automation-types";
import { automationAgentTargetStatus } from "./automation-target-health";
import { locale, t } from "@amadeus/chat-core/i18n";

const RECOMMENDATIONS = [
  { title: t("PR'ları güvenlik açısından incele"), description: t("Her yeni PR'da riskli değişiklikleri işaretle ve özet yorum yaz."), icon: GitPullRequest },
  { title: t("Günlük değişiklik özeti"), description: t("Depolardaki önemli değişiklikleri her akşam Discord'a gönder."), icon: TextSearch },
  { title: t("Okunmamış postaları özetle"), description: t("Gün içinde biriken postaları gruplayıp tek mesajda özetle."), icon: Mail },
  { title: t("Toplantı hazırlığı"), description: t("Takvimdeki toplantıdan 30 dk önce ilgili notları topla."), icon: CalendarDays },
];

function formatPercent(value: number | null): string {
  return value === null ? "" : t("%{percent}", { percent: value.toLocaleString(locale(), { maximumFractionDigits: 1 }) });
}

function MetricCard({ label, value, extra, children }: { label: string; value: string | number; extra?: string; children?: ReactNode }) {
  return <section className="flex min-h-[72px] min-w-0 flex-col justify-center rounded-lg border border-[var(--customize-border)] glass-surface px-4 py-3"><span className="text-[12px] text-muted-foreground">{label}</span>{children ?? <span className="mt-1 flex items-baseline gap-2"><strong className="text-[18px] tabular-nums font-medium text-foreground">{value}</strong>{extra && <span className="text-[12px] tabular-nums text-success">{extra}</span>}</span>}</section>;
}

function dayColor(day: RuleRunSummaryDay): string {
  return day.failed > 0 ? "var(--error)" : day.success > 0 ? "var(--success)" : "var(--panel-border)";
}

function HistoryBars({ summary }: { summary: RuleRunSummary | null }) {
  if (!summary) return <span className="mt-2 font-mono text-[14px] text-muted-foreground">—</span>;
  const days = summary.days.slice(-14);
  if (!days.some((day) => day.total > 0)) return <span className="mt-1 text-[13px] leading-[22px] text-muted-foreground">{t("Henüz çalışma yok")}</span>;
  const maxCount = Math.max(1, ...days.map((day) => day.total));
  return <div aria-label={t("Son 14 günün günlük çalışma sayıları")} className="mt-2 flex h-7 items-end gap-1" role="img">{days.map((day) => {
    const height = day.total ? Math.max(4, Math.round(day.total / maxCount * 25)) : 4;
    return <span aria-label={t("{date}: {total} çalışma", { date: day.date, total: day.total })} className="min-w-1 flex-1 rounded-[2px]" key={day.date} style={{ height, backgroundColor: dayColor(day) }} />;
  })}</div>;
}

function Metrics({ rules, summary }: { rules: Rule[] | null; summary: RuleRunSummary | null }) {
  const sevenDays = summary?.days.slice(-7) ?? [];
  const successCount = sevenDays.reduce((sum, day) => sum + day.success, 0);
  const failureCount = sevenDays.reduce((sum, day) => sum + day.failed, 0);
  const classified = successCount + failureCount;
  const successPercent = classified > 0 ? Math.round((successCount / classified) * 1000) / 10 : null;
  const failurePercent = classified > 0 ? Math.round((failureCount / classified) * 1000) / 10 : null;
  const hasSummary = summary !== null;
  return <div className="grid grid-cols-2 gap-2 xl:grid-cols-4">
    <MetricCard label={t("Toplam otomasyon")} value={rules?.length ?? "—"} />
    <MetricCard label={t("Başarılı · son 7 gün")} value={hasSummary ? successCount : "—"} extra={formatPercent(successPercent)} />
    <MetricCard label={t("Başarısız · son 7 gün")} value={hasSummary ? failureCount : "—"} extra={classified > 0 ? formatPercent(failurePercent) : undefined}>
      {hasSummary && <span className="mt-1 flex items-baseline gap-2"><strong className="text-[18px] tabular-nums font-medium text-foreground">{failureCount}</strong>{classified > 0 && <span className="text-[12px] tabular-nums text-error">{formatPercent(failurePercent)}</span>}</span>}
    </MetricCard>
    <MetricCard label={t("Son 14 gün")} value="" extra={undefined}><HistoryBars summary={summary} /></MetricCard>
  </div>;
}

function ruleTargetIcon(rule: Rule, agents: AdminAgent[], providers: Provider[]) {
  const target = automationTargetFromRule(rule);
  if (target?.kind === "agent") {
    const agent = agents.find((row) => row.id === target.agentId);
    return agent ? <AgentAvatar agent={agent} size={20} /> : <span className="size-5 rounded-sm bg-surface" />;
  }
  if (target?.kind === "brand") {
    const provider = providers.find((row) => row.id === target.brand);
    return provider ? <ProviderLogo provider={provider} size={18} /> : <span className="size-5 rounded-sm bg-surface" />;
  }
  return <span className="size-5 rounded-sm bg-surface" />;
}

function ruleTools(rule: Rule, skills: DashboardSkill[]) {
  const ids = [
    ...(rule.sources ?? []).flatMap((source) => source.type === "skill" ? [source.skill_id] : []),
    ...(rule.delivery_targets ?? []).flatMap((target) => target.type === "connector" ? [target.skill_id] : []),
  ];
  return [...new Set(ids)].flatMap((id) => {
    if (id === "discord-account") return [<DiscordLogoIcon key={id} size={17} />];
    if (id === "gmail-account") return [<GmailLogoIcon key={id} size={17} />];
    const skill = skills.find((row) => row.id === id);
    return skill ? [<AutomationSkillIcon key={id} skill={skill} size={17} />] : [];
  });
}

function latestRun(rule: Rule, summary: RuleRunSummary | null): RecentRuleRun | undefined {
  return summary?.rules[rule.id]?.last_run ?? undefined;
}

function RuleActions({ rule, busy, onRun, onToggle, onDelete, onEdit }: {
  rule: Rule;
  busy: boolean;
  onRun: (rule: Rule) => void;
  onToggle: (rule: Rule) => void;
  onDelete: (rule: Rule) => void;
  onEdit: (rule: Rule) => void;
}) {
  const runDisabledReason = automationRunDisabledReason(rule.enabled, false, false, busy);
  return <DropdownMenu><DropdownMenuTrigger asChild><button aria-label={t("{ruleName} eylemleri", { ruleName: rule.name })} className="flex size-7 items-center justify-center rounded-sm text-muted-foreground hover:bg-white/5 hover:text-foreground disabled:opacity-40" disabled={busy} onClick={stopAutomationActionClickPropagation} onKeyDown={stopAutomationActionKeyPropagation} type="button"><MoreHorizontal aria-hidden="true" className="size-4" /></button></DropdownMenuTrigger><DropdownMenuContent align="end" className="border border-panel-border bg-surface-raised text-[12px] text-foreground"><DropdownMenuItem aria-disabled={runDisabledReason !== null} className="aria-disabled:cursor-not-allowed aria-disabled:opacity-50" title={runDisabledReason ?? undefined} onClick={stopAutomationActionClickPropagation} onKeyDown={stopAutomationActionKeyPropagation} onSelect={(event) => { if (runDisabledReason) { event.preventDefault(); return; } onRun(rule); }}>{t("Şimdi çalıştır")}</DropdownMenuItem><DropdownMenuItem disabled={busy} onClick={stopAutomationActionClickPropagation} onKeyDown={stopAutomationActionKeyPropagation} onSelect={() => onToggle(rule)}>{rule.enabled ? t("Devre dışı bırak") : t("Etkinleştir")}</DropdownMenuItem><DropdownMenuSeparator className="bg-panel-border" /><DropdownMenuItem onClick={stopAutomationActionClickPropagation} onKeyDown={stopAutomationActionKeyPropagation} onSelect={() => onEdit(rule)}>{t("Düzenle")}</DropdownMenuItem><DropdownMenuItem className="text-error" disabled={busy} onClick={stopAutomationActionClickPropagation} onKeyDown={stopAutomationActionKeyPropagation} onSelect={() => onDelete(rule)}>{t("Sil")}</DropdownMenuItem></DropdownMenuContent></DropdownMenu>;
}

function RuleTable({ rules, summary, agents, providers, skills, notices, busyRuleIds, onOpen, onRun, onToggle, onDelete }: {
  rules: Rule[];
  summary: RuleRunSummary | null;
  agents: AdminAgent[];
  providers: Provider[];
  skills: DashboardSkill[];
  notices: Record<number, string>;
  busyRuleIds: number[];
  onOpen: (rule: Rule) => void;
  onRun: (rule: Rule) => void;
  onToggle: (rule: Rule) => void;
  onDelete: (rule: Rule) => void;
}) {
  const byId = new Map(rules.map((rule) => [rule.id, rule]));
  const rows = rules.map((rule) => {
    const run = latestRun(rule, summary);
    const target = automationTargetFromRule(rule);
    const targetStatus = automationAgentTargetStatus(target, agents);
    return {
      id: rule.id,
      name: rule.name,
      targetIcon: ruleTargetIcon(rule, agents, providers),
      targetLabel: targetStatus?.label ?? automationTargetLabel(target, agents, providers),
      targetTone: targetStatus ? "text-warning" : undefined,
      trigger: describeAutomationTrigger(rule.trigger_config, (id) => skills.find((skill) => skill.id === id)?.name ?? id),
      tools: ruleTools(rule, skills),
      lastRun: run ? `${formatRelativeAutomationTime(run.fired_at)} · ${runOutcomeLabel(run)}` : "—",
      dotTone: automationRunDotTone(run),
      enabled: rule.enabled,
      notice: notices[rule.id],
      agentCreated: rule.created_via === "agent",
      agentRunsOn: agentRuleNotes(rule).runsOn,
      agentEnds: agentRuleNotes(rule).ends,
      agentDelivers: agentRuleNotes(rule).delivers,
    };
  });
  return <div className="glass-surface overflow-x-auto rounded-lg border border-[var(--customize-border)]"><table className="w-full min-w-[850px] border-collapse text-left"><thead><tr className="border-b border-[var(--customize-divider)] text-[12px] text-[var(--customize-hint)]"><th className="w-[33%] py-2 pl-3 font-normal">{t("Otomasyon")}</th><th className="w-[18%] py-2 font-normal">{t("Bot")}</th><th className="w-[18%] py-2 font-normal">{t("Tetikleyici")}</th><th className="w-[13%] py-2 font-normal">{t("Araçlar")}</th><th className="w-[15%] py-2 font-normal">{t("Son çalışma")}</th><th className="w-8" /></tr></thead>
    <AutomationListTableBody onOpen={(id) => { const rule = byId.get(id); if (rule) onOpen(rule); }} renderActions={(id) => { const rule = byId.get(id); return rule ? <RuleActions busy={busyRuleIds.includes(id)} onDelete={onDelete} onEdit={onOpen} onRun={onRun} onToggle={onToggle} rule={rule} /> : null; }} rows={rows} /></table></div>;
}

function Recommendations({ onSelect }: { onSelect: (description: string) => void }) {
  return <section className="mt-8"><h2 className="mb-2 text-[14px] font-semibold leading-5 text-foreground">{t("Önerilen")}</h2><div className="grid grid-cols-[repeat(auto-fill,minmax(min(100%,280px),1fr))] gap-2">{RECOMMENDATIONS.map(({ title, description, icon: Icon }) => <button className="flex min-h-[70px] items-start gap-3 rounded-lg border border-[var(--customize-border)] glass-surface p-3 text-left hover:border-[var(--customize-accent)]" key={title} onClick={() => onSelect(description)} type="button"><span className="mt-0.5 flex size-7 shrink-0 items-center justify-center rounded-md bg-white/[0.05] text-muted-foreground"><Icon aria-hidden="true" className="size-4" /></span><span className="min-w-0"><span className="block text-[13px] font-medium text-foreground">{title}</span><span className="mt-1 block text-[12px] leading-4 text-[var(--customize-hint)]">{description}</span></span></button>)}</div></section>;
}

export function AutomationList({ rules, rulesError, summary, runsError, agents, providers, accounts, catalog, openAccountSettings, skills, notices, busyRuleIds, onDraft, onOpenNew, onOpen, onRun, onToggle, onDelete }: {
  rules: Rule[] | null;
  rulesError: string | null;
  summary: RuleRunSummary | null;
  runsError: string | null;
  agents: AdminAgent[];
  providers: Provider[];
  accounts: AccountStatus[];
  catalog: ModelPickerCatalog;
  openAccountSettings: () => void;
  skills: DashboardSkill[];
  notices: Record<number, string>;
  busyRuleIds: number[];
  onDraft: (text: string, target: AutomationTarget) => Promise<void>;
  onOpenNew: (target: AutomationTarget | null) => void;
  onOpen: (rule: Rule) => void;
  onRun: (rule: Rule) => void;
  onToggle: (rule: Rule) => void;
  onDelete: (rule: Rule) => void;
}) {
  const firstAgent = agents.find((agent) => !agent.disabled);
  const firstProvider = providers.find((provider) => (provider.kind === "cloud_cli" || provider.kind === "local") && accounts.some((account) => account.brand === provider.id && account.active));
  const [target, setTarget] = useState<AutomationTarget | null>(() => firstAgent ? { kind: "agent", agentId: firstAgent.id } : firstProvider ? { kind: "brand", brand: firstProvider.id } : null);
  const [description, setDescription] = useState("");
  const [draftError, setDraftError] = useState<string | null>(null);
  const [drafting, setDrafting] = useState(false);
  const inputRef = useRef<HTMLTextAreaElement>(null);
  const [query, setQuery] = useState("");
  useEffect(() => { if (target || (!firstAgent && !firstProvider)) return; setTarget(firstAgent ? { kind: "agent", agentId: firstAgent.id } : { kind: "brand", brand: firstProvider!.id }); }, [firstAgent, firstProvider, target]);
  const filteredRules = useMemo(() => (rules ?? []).filter((rule) => `${rule.name}\n${rule.prompt}`.toLocaleLowerCase("tr-TR").includes(query.trim().toLocaleLowerCase("tr-TR"))), [query, rules]);
  const submitDraft = async () => {
    if (!target || !description.trim() || drafting) return;
    setDrafting(true); setDraftError(null);
    try { await onDraft(description.trim(), target); }
    catch (error) { setDraftError(error instanceof Error ? error.message : t("Taslak hazırlanamadı.")); }
    finally { setDrafting(false); }
  };
  const selectRecommendation = (text: string) => { setDescription(text); requestAnimationFrame(() => inputRef.current?.focus()); };
  const submitKey = (event: KeyboardEvent<HTMLTextAreaElement>) => { if ((event.metaKey || event.ctrlKey) && event.key === "Enter") { event.preventDefault(); void submitDraft(); } };
  const usableSummary = runsError ? null : summary;
  return <main className="min-h-0 flex-1 overflow-y-auto" data-automations-list=""><div className="mx-auto w-full max-w-[1040px] px-10 pb-10">
    <Metrics rules={rules} summary={usableSummary} />
    <section aria-label={t("Doğal dille otomasyon oluştur")} className="mt-3 rounded-lg border border-[var(--customize-border)] glass-surface p-3">
      <div className="flex min-h-10 items-start gap-2"><Sparkles aria-hidden="true" className="mt-1 size-4 shrink-0 text-muted-foreground" /><textarea aria-label={t("Otomasyon tarifi")} className="min-h-10 min-w-0 flex-1 resize-none bg-transparent pt-1 text-[13px] text-foreground outline-none placeholder:text-[var(--customize-hint)]" onChange={(event) => setDescription(event.target.value)} onKeyDown={submitKey} placeholder={t("Her sabah 09:00'da açık işleri tara ve Amadeus sohbetine kısa bir brifing yaz…")} ref={inputRef} rows={1} value={description} /><button aria-label={t("Tariften otomasyon oluştur")} className="flex size-8 shrink-0 items-center justify-center rounded-full bg-white text-[color:var(--tone-15171a)] disabled:cursor-not-allowed disabled:opacity-40" disabled={!description.trim() || !target || drafting} onClick={() => void submitDraft()} title={t("Taslak hazırla")} type="button"><ArrowUp aria-hidden="true" className="size-4" /></button></div>
      <div className="mt-1 flex flex-wrap items-center justify-between gap-2"><AutomationTargetSelect accounts={accounts} agents={agents} ariaLabel={t("Taslağı çalıştıran bot veya marka")} catalog={catalog} onChange={setTarget} onOpenSettings={openAccountSettings} providers={providers} value={target} /><span className="text-[12px] text-[var(--customize-hint)]">{t("Taslak kaydedilmez; düzenleyip onaylarsın.")}</span></div>
    </section>
    {drafting && <p className="m-0 mt-2 text-[12px] text-muted-foreground">{t("Taslak hazırlanıyor…")}</p>}
    {draftError && <p className="m-0 mt-2 rounded-md border border-error/30 bg-error/10 px-3 py-2 text-[12px] text-error" role="alert">{draftError}</p>}
    <div className="mt-4 mb-2 flex items-center justify-end gap-2">
      <label className="relative flex h-8 w-56 items-center gap-2 rounded-lg border border-[var(--customize-border)] glass-surface px-3"><Search aria-hidden="true" className="size-3.5 shrink-0 text-muted-foreground" /><input aria-label={t("Otomasyon ara")} className="min-w-0 flex-1 bg-transparent text-[12px] text-foreground outline-none placeholder:text-[var(--customize-hint)]" onChange={(event) => setQuery(event.target.value)} placeholder={t("Ara")} value={query} /></label>
      <button className="h-8 shrink-0 whitespace-nowrap rounded-lg bg-white px-4 text-[12px] font-semibold text-[color:var(--tone-15171a)] hover:bg-white/90" onClick={() => onOpenNew(target)} type="button">{t("+ Yeni")}</button>
    </div>
    {rules === null ? <p className={`py-5 text-[12px] ${rulesError ? "text-error" : "text-muted-foreground"}`}>{rulesError ?? t("Otomasyonlar yükleniyor…")}</p> : filteredRules.length === 0 ? query ? <p className="px-1 py-4 text-[13px] text-muted-foreground">{t("Aramayla eşleşen otomasyon yok.")}</p> : <EmptyState icon={Clock3} title={t("Henüz otomasyon yok")} action={<button className={EMPTY_PRIMARY} onClick={() => inputRef.current?.focus()} type="button">{t("Ne yapacağını yaz")}</button>}>{t("Otomasyon, bir işi senin yerine belirli saatte ya da bir şey olduğunda yapar. Yukarıya “her sabah 9’da takvimimi özetle” gibi yaz, biz kuralım.")}</EmptyState> : <RuleTable agents={agents} busyRuleIds={busyRuleIds} notices={notices} onDelete={onDelete} onOpen={onOpen} onRun={onRun} onToggle={onToggle} providers={providers} rules={filteredRules} summary={usableSummary} skills={skills} />}
    {runsError && <p className="m-0 mt-2 text-[12px] text-warning" role="status">{t("Çalışma istatistikleri alınamadı.")}</p>}
    {busyRuleIds.length > 0 && <span className="sr-only" aria-live="polite">{t("İşlem sürüyor.")}</span>}
    <Recommendations onSelect={selectRecommendation} />
  </div></main>;
}
