import { useServers, LOCAL_ENV } from "@/lib/connection-client";
import { apiTargetOf, bodylessTargetTail, targetTail } from "@/lib/session-ref";
import { AutomationEnvironment } from "./automation-environment";
import type { AdminAgent } from "@/hooks/use-agents-admin";
import type { DashboardSkill } from "@/lib/api";
import { useCallback, useEffect, useRef, useState } from "react";
import { apiJson, apiStream, type Project, type Rule, type RuleDraft, type RuleRunSummary } from "@/lib/api";
import { useModelPickerCatalog } from "@/components/app/model-picker";
import { useConfirm } from "@/components/app/confirm-dialog";
import { AutomationEditor } from "./automation-editor";
import { AutomationList } from "./automation-list";
import { subscribeToAutomationChanges } from "./automation-change-stream";
import {
  beginAutomationRequest,
  applyAutomationRuleListResponse,
  beginAutomationRuleListRequest,
  createAutomationRequestSequenceGate,
  createAutomationRuleListRequestGate,
  isCurrentAutomationRequestResponse,
  isCurrentAutomationRuleListResponse,
  recordAutomationRuleListMutation,
  upsertAutomationRule,
} from "./automation-list-request";
import { automationRuleLoadState, draftAutomationRoute, newAutomationRoute } from "./automation-route";
import { runAutomationNow } from "./automation-actions";
import type { AutomationTarget, AutomationsRoute } from "./automation-types";
import { t, tServer } from "@amadeus/chat-core/i18n";

const RUN_SUMMARY_DAYS = 14;

function localDayStarts(days: number, now = new Date()): number[] {
  return Array.from({ length: days + 1 }, (_, index) =>
    new Date(now.getFullYear(), now.getMonth(), now.getDate() - days + 1 + index).getTime(),
  );
}

function localDateLabel(timestamp: number): string {
  const date = new Date(timestamp);
  const month = String(date.getMonth() + 1).padStart(2, "0");
  const day = String(date.getDate()).padStart(2, "0");
  return `${date.getFullYear()}-${month}-${day}`;
}

function applyLocalDayLabels(summary: RuleRunSummary, dayStarts: number[]): RuleRunSummary {
  const labels = dayStarts.slice(0, -1).map(localDateLabel);
  return {
    days: summary.days.map((day, index) => ({ ...day, date: labels[index] ?? day.date })),
    rules: Object.fromEntries(Object.entries(summary.rules).map(([id, rule]) => [id, {
      ...rule,
      daily: rule.daily.map((day, index) => ({ ...day, date: labels[index] ?? day.date })),
    }])),
  };
}

function apiErrorText(error: unknown): string {
  if (error instanceof Error && "body" in error && typeof error.body === "string") {
    try {
      const body = JSON.parse(error.body) as { message?: unknown; error?: unknown };
      if (typeof body.message === "string") return body.message;
      if (typeof body.error === "string") return body.error;
    } catch {
      return error.body || error.message;
    }
  }
  return tServer(error instanceof Error ? error.message : String(error));
}

function resultMessage(result: Awaited<ReturnType<typeof runAutomationNow>>): string {
  if (result.run.outcome === "created" && result.task) return t("Görev #{taskId} oluşturuldu · {status}.", { taskId: result.task.id, status: result.task.status });
  if (result.run.outcome === "created") return t("Görev oluşturuldu.");
  if (result.run.outcome === "skipped") return t("Çalışma atlandı.");
  return t("Çalışma hatası.");
}

type AutomationsPageProps = {
  route: AutomationsRoute;
  sidebarCollapsed?: boolean;
  projects: Project[];
  onNavigate: (route: AutomationsRoute) => boolean | Promise<boolean>;
  onCreated: (id: number) => void;
  onDirtyChange: (dirty: boolean) => void;
  openAccountSettings: () => void;
  onOpenTask: (env: string, taskId: number) => unknown;
  onOpenResult: (env: string, sessionId: number) => unknown;
};

export function AutomationsPage(props: AutomationsPageProps) {
  const { list } = useServers();
  const [env, setEnv] = useState(LOCAL_ENV);
  const generation = useRef(0);
  const [switching, setSwitching] = useState(false);
  const changeEnvironment = async (next: string) => {
    if (next === env || switching) return;
    setSwitching(true);
    try {
      if (props.route.automationId !== undefined && !(await props.onNavigate({ page: "automations" }))) return;
      generation.current += 1;
      props.onDirtyChange(false);
      setEnv(next);
    } finally { setSwitching(false); }
  };
  const ownGeneration = generation.current;
  const guardedNavigate = useCallback((route: AutomationsRoute) => {
    if (generation.current !== ownGeneration) return false;
    return props.onNavigate(route);
  }, [ownGeneration, props.onNavigate]);
  const guardedCreated = useCallback((id: number) => {
    if (generation.current === ownGeneration) props.onCreated(id);
  }, [ownGeneration, props.onCreated]);
  const guardedDirty = useCallback((dirty: boolean) => {
    if (generation.current === ownGeneration) props.onDirtyChange(dirty);
  }, [ownGeneration, props.onDirtyChange]);
  return <div className="flex min-h-0 flex-1 flex-col">
    <div className="mx-auto w-full max-w-[1040px] px-10 flex shrink-0 items-center gap-4 pt-6 pb-4 text-[13px] text-muted-foreground">
      {props.route.automationId === undefined && <div className="min-w-0"><h1 className="text-[20px] font-semibold leading-7 text-foreground">{t("Otomasyonlar")}</h1><p className="mt-0.5 text-[13px] leading-5 text-muted-foreground">{t("Belirli saatte ya da bir şey olduğunda, sen yokken de yapılan işler.")}</p></div>}
      {/* With this computer alone there is nothing to choose. */}
      {(env !== LOCAL_ENV || Boolean(list?.servers.some((server) => server.signed_in))) && <label className="ml-auto shrink-0" title={t("Otomasyonların çalışması için seçilen ortamda uygun otomasyon yürütücüsü çalışıyor olmalı.")}>{t("Ortam")}{" "}<select aria-label={t("Otomasyon ortamı")} aria-describedby="automation-environment-hint" className="ml-2 h-8 rounded-lg border border-[var(--customize-border)] bg-[var(--bg-panel)] px-2 text-foreground" value={env} disabled={switching} onChange={(event) => { void changeEnvironment(event.target.value); }}>
        <option value={LOCAL_ENV}>{t("Bu bilgisayar")}</option>
        {list?.servers.filter((server) => server.signed_in || server.id === env).map((server) => <option key={server.id} value={server.id}>{server.name}{server.signed_in ? "" : t(" (giriş gerekli)")}</option>)}
        {env !== LOCAL_ENV && !list?.servers.some((server) => server.id === env) && <option value={env}>{t("Sunucu (kullanılamıyor)")}</option>}
      </select></label>}
      <span className="sr-only" id="automation-environment-hint">{t("Otomasyonların çalışması için seçilen ortamda uygun otomasyon yürütücüsü çalışıyor olmalı.")}</span>
    </div>
    <AutomationEnvironment.Provider value={env}><ScopedAutomationsPage key={env} {...props} env={env} isCurrent={() => generation.current === ownGeneration} onNavigate={guardedNavigate} onCreated={guardedCreated} onDirtyChange={guardedDirty} /></AutomationEnvironment.Provider>
  </div>;
}

function ScopedAutomationsPage({ route, projects: localProjects, onNavigate, onCreated, onDirtyChange, openAccountSettings, onOpenTask, onOpenResult, sidebarCollapsed = false, env, isCurrent }: AutomationsPageProps & { env: string; isCurrent: () => boolean }) {
  const confirm = useConfirm();
  const [agents, setAgents] = useState<AdminAgent[]>([]);
  const [skills, setSkills] = useState<DashboardSkill[]>([]);
  const [projects, setProjects] = useState<Project[]>(env === LOCAL_ENV ? localProjects : []);
  const [dependenciesError, setDependenciesError] = useState(false);
  const active = useRef(true);
  const dependenciesSequence = useRef(0);
  const refreshDependencies = useCallback(async () => {
    const sequence = ++dependenciesSequence.current;
    const [agentResult, skillResult, projectResult] = await Promise.allSettled([
      apiJson<AdminAgent[]>("backend", "GET", "/agents", ...bodylessTargetTail(env)),
      apiJson<DashboardSkill[]>("backend", "GET", "/skills", ...bodylessTargetTail(env)),
      env === LOCAL_ENV ? Promise.resolve(null) : apiJson<Project[]>("backend", "GET", "/projects", ...bodylessTargetTail(env)),
    ]);
    if (!active.current || sequence !== dependenciesSequence.current) return;
    if (agentResult.status === "fulfilled") setAgents(agentResult.value);
    if (skillResult.status === "fulfilled") setSkills(skillResult.value);
    if (projectResult.status === "fulfilled" && projectResult.value) setProjects(projectResult.value);
    setDependenciesError([agentResult, skillResult, projectResult].some((result) => result.status === "rejected"));
  }, [env]);
  useEffect(() => {
    active.current = true;
    void refreshDependencies();
    const onFocus = () => { void refreshDependencies(); };
    window.addEventListener("focus", onFocus);
    return () => { active.current = false; window.removeEventListener("focus", onFocus); };
  }, [refreshDependencies]);
  useEffect(() => { if (env === LOCAL_ENV) setProjects(localProjects); }, [env, localProjects]);
  const catalog = useModelPickerCatalog(env);
  const [rules, setRules] = useState<Rule[] | null>(null);
  const ruleListRequestGate = useRef(createAutomationRuleListRequestGate());
  const runSummaryRequestGate = useRef(createAutomationRequestSequenceGate());
  const [runSummary, setRunSummary] = useState<RuleRunSummary | null>(null);
  const [rulesError, setRulesError] = useState<string | null>(null);
  const [runsError, setRunsError] = useState<string | null>(null);
  const [notices, setNotices] = useState<Record<number, string>>({});
  const [busyRuleIds, setBusyRuleIds] = useState<number[]>([]);
  const [historyRefreshKey, setHistoryRefreshKey] = useState(0);

  const refreshRules = useCallback(async () => {
    const sequence = beginAutomationRuleListRequest(ruleListRequestGate.current);
    setRulesError(null);
    try {
      const rows = await apiJson<Rule[]>("backend", "GET", "/rules", ...bodylessTargetTail(env));
      setRules((current) => applyAutomationRuleListResponse(ruleListRequestGate.current, sequence, current, rows));
    } catch (error) {
      if (isCurrentAutomationRuleListResponse(ruleListRequestGate.current, sequence)) {
        setRulesError(apiErrorText(error));
      }
    }
  }, [env]);

  const refreshRuns = useCallback(async () => {
    const sequence = beginAutomationRequest(runSummaryRequestGate.current);
    setRunsError(null);
    try {
      const dayStarts = localDayStarts(RUN_SUMMARY_DAYS);
      const params = new URLSearchParams({ day_starts: dayStarts.join(",") });
      const result = await apiJson<RuleRunSummary>("backend", "GET", `/rules/runs/summary?${params.toString()}`, ...bodylessTargetTail(env));
      if (isCurrentAutomationRequestResponse(runSummaryRequestGate.current, sequence)) {
        setRunSummary(applyLocalDayLabels(result, dayStarts));
      }
    } catch (error) {
      if (isCurrentAutomationRequestResponse(runSummaryRequestGate.current, sequence)) {
        setRunsError(apiErrorText(error));
      }
    }
  }, [env]);

  const refreshData = useCallback(async () => {
    await Promise.all([refreshRules(), refreshRuns()]);
  }, [refreshRules, refreshRuns]);

  useEffect(() => { void refreshData(); }, [refreshData]);

  useEffect(() => subscribeToAutomationChanges((service, method, path, body, onLine) => apiStream(service, method, path, body, onLine, undefined, apiTargetOf(env)), () => {
    void refreshData();
    void refreshDependencies();
    setHistoryRefreshKey((key) => key + 1);
  }), [env, refreshData, refreshDependencies]);

  const openNew = useCallback((target: AutomationTarget | null) => {
    onNavigate(newAutomationRoute(target));
  }, [onNavigate]);

  const openRule = useCallback((rule: Rule) => {
    onNavigate({ page: "automations", automationId: rule.id });
  }, [onNavigate]);

  const requestDraft = useCallback(async (text: string, target: AutomationTarget) => {
    const contextAgent = target.kind === "agent"
      ? agents.find((agent) => agent.id === target.agentId && !agent.disabled)
      : agents.find((agent) => agent.brand === target.brand && !agent.disabled);
    if (!contextAgent) throw new Error(t("Seçilen hedef için etkin bir bot bulunamadı."));
    const draft = await apiJson<RuleDraft>("backend", "POST", "/rules/draft-from-text", {
      text,
      agent_id: contextAgent.id,
      time_zone: Intl.DateTimeFormat().resolvedOptions().timeZone,
    }, ...targetTail(env));
    if (!active.current) return;
    onNavigate(draftAutomationRoute(target, draft, text));
  }, [agents, env, onNavigate]);

  const runRule = useCallback(async (rule: Rule): Promise<string> => {
    setBusyRuleIds((current) => current.includes(rule.id) ? current : [...current, rule.id]);
    try {
      const result = await runAutomationNow(rule.id, env);
      const notice = resultMessage(result);
      setNotices((current) => ({ ...current, [rule.id]: notice }));
      await Promise.all([refreshRules(), refreshRuns()]);
      return notice;
    } catch (error) {
      const message = t("Hata: {apiErrorText}", { apiErrorText: apiErrorText(error) });
      setNotices((current) => ({ ...current, [rule.id]: message }));
      throw new Error(message);
    } finally {
      setBusyRuleIds((current) => current.filter((id) => id !== rule.id));
    }
  }, [env, refreshRules, refreshRuns]);

  const toggleRule = useCallback(async (rule: Rule) => {
    setBusyRuleIds((current) => [...new Set([...current, rule.id])]);
    try {
      const updated = await apiJson<Rule>("backend", "PATCH", `/rules/${rule.id}`, { enabled: !rule.enabled }, ...targetTail(env));
      recordAutomationRuleListMutation(ruleListRequestGate.current);
      setRules((current) => upsertAutomationRule(current, updated));
      setNotices((current) => ({ ...current, [rule.id]: updated.enabled ? t("Otomasyon etkinleştirildi.") : t("Otomasyon devre dışı bırakıldı.") }));
      await refreshRules();
    } catch (error) {
      setNotices((current) => ({ ...current, [rule.id]: t("Hata: {apiErrorText}", { apiErrorText: apiErrorText(error) }) }));
    } finally {
      setBusyRuleIds((current) => current.filter((id) => id !== rule.id));
    }
  }, [env, refreshRules]);

  const deleteRule = useCallback(async (rule: Rule) => {
    const confirmed = await confirm({
      title: t("Otomasyonu sil"),
      description: t("“{ruleName}” otomasyonu ve çalışma geçmişi silinsin mi?", { ruleName: rule.name }),
      confirmLabel: t("Sil"),
    });
    if (!confirmed || !active.current || !isCurrent()) return;
    setBusyRuleIds((current) => [...new Set([...current, rule.id])]);
    try {
      await apiJson<{ deleted: true }>("backend", "DELETE", `/rules/${rule.id}`, ...bodylessTargetTail(env));
      recordAutomationRuleListMutation(ruleListRequestGate.current);
      setRules((current) => current?.filter((row) => row.id !== rule.id) ?? []);
      void refreshRuns();
    } catch (error) {
      setNotices((current) => ({ ...current, [rule.id]: t("Hata: {apiErrorText}", { apiErrorText: apiErrorText(error) }) }));
    } finally {
      setBusyRuleIds((current) => current.filter((id) => id !== rule.id));
    }
  }, [confirm, env, isCurrent, refreshRuns]);

  const saveRule = useCallback((rule: Rule, created: boolean) => {
    recordAutomationRuleListMutation(ruleListRequestGate.current);
    setRules((current) => upsertAutomationRule(current, rule));
    if (created) onCreated(rule.id);
    void refreshRuns();
  }, [onCreated, refreshRuns]);

  const ruleId = route.automationId;
  const currentRule = typeof ruleId === "number" ? rules?.find((rule) => rule.id === ruleId) : undefined;
  const ruleLoadState = ruleId === undefined
    ? "ready"
    : automationRuleLoadState(ruleId, rules !== null, Boolean(currentRule), rulesError);
  const dependencyNotice = dependenciesError && <p role="alert" className="mx-auto my-0 w-full max-w-[1040px] px-10 py-1 text-[12px] text-error">{t("Botlar, beceriler veya projeler seçilen ortamdan alınamadı.")}</p>;
  if (ruleId === undefined) {
    return <>{dependencyNotice}<AutomationList accounts={catalog.accounts} agents={agents} busyRuleIds={busyRuleIds} catalog={catalog} notices={notices} onDelete={(rule) => { void deleteRule(rule); }} onDraft={requestDraft} onOpen={openRule} onOpenNew={openNew} onRun={(rule) => { void runRule(rule).catch(() => undefined); }} onToggle={(rule) => { void toggleRule(rule); }} openAccountSettings={openAccountSettings} providers={catalog.providers} rules={rules} rulesError={rulesError} summary={runSummary} runsError={runsError} skills={skills} /></>;
  }
  return <>{dependencyNotice}<AutomationEditor onOpenResult={(id) => onOpenResult(env, id)} onOpenTask={(taskId) => onOpenTask(env, taskId)} accounts={catalog.accounts} agents={agents} catalog={catalog} sidebarCollapsed={sidebarCollapsed} historyRefreshKey={historyRefreshKey} onDirtyChange={onDirtyChange} onLeave={() => onNavigate({ page: "automations" })} onRun={runRule} onSaved={saveRule} openAccountSettings={openAccountSettings} projects={projects} localFolders={env === LOCAL_ENV} providers={catalog.providers} runSummary={runsError ? null : runSummary} rule={currentRule} ruleError={rulesError} ruleId={ruleId} ruleLoadState={ruleLoadState} seed={route.seed} skills={skills} /></>;
}
