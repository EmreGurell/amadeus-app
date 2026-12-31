import { useAutomationEnvironment } from "./automation-environment";
import { bodylessTargetTail, targetTail } from "@/lib/session-ref";
import { useCallback, useEffect, useMemo, useRef, useState, type FormEvent } from "react";
import { LoaderCircle, Play } from "@/components/icons";
import { useConfirm } from "@/components/app/confirm-dialog";
import { AgentNotice } from "@/components/app/customize/agent-dialog-ui";
import { APP_TITLEBAR_CONTENT_INSET } from "@/components/app/app-titlebar-layout";
import type { ModelPickerCatalog } from "@/components/app/model-picker";
import { apiJson, ApiError, type AccountStatus, type DashboardSkill, type Project, type Provider, type Rule, type RuleDraft, type RuleRun, type RuleRunSummary } from "@/lib/api";
import type { AdminAgent } from "@/hooks/use-agents-admin";
import { useConnectors } from "@/hooks/use-connectors";
import { AutomationGeneralFields } from "./automation-general-fields";
import { AutomationPreview } from "./automation-preview";
import { AutomationResources } from "./automation-resources";
import { AutomationRuns } from "./automation-runs";
import { AutomationTriggerFields } from "./automation-trigger-fields";
import { selectIfChanged } from "./automation-selection";
import { applyRuleDraft, automationFormHasExternalUpdate, automationModeForForm, automationRunDisabledReason, automationSaveDisabled, automationServerValidationError, DISCORD_ACCOUNT_SKILL_ID, emptyCheckedDeliverySkill, emptyAutomationForm, formFromRule, GMAIL_ACCOUNT_SKILL_ID, normalizeAutomationTriggerSource, reconcileAutomationFormWithRule, reconcileAutomationTarget, submitAutomationSave, type AutomationForm } from "./automation-form";
import { createAutomationTriggerHistory, rememberAutomationTrigger } from "./automation-trigger-state";
import type { AutomationRuleLoadState } from "./automation-route";
import type { AutomationEditorSeed, AutomationTarget } from "./automation-types";
import { shouldShowAutomationHistoryLoading } from "./automation-history-state";
import { t, tServer } from "@amadeus/chat-core/i18n";

type EditorTab = "general" | "trigger" | "resources" | "runs";
const EDITOR_TABS: { id: EditorTab; label: string }[] = [
  { id: "general", label: t("Genel") }, { id: "trigger", label: t("Tetikleyici") },
  { id: "resources", label: t("Kaynak ve teslim") }, { id: "runs", label: t("Çalışmalar") },
];
const RUN_PAGE_SIZE = 20;

function initialEditorState(ruleId: number | "new", rule?: Rule, seed?: AutomationEditorSeed): { form: AutomationForm; baseline: string } {
  if (rule) {
    const form = formFromRule(rule);
    return { form, baseline: JSON.stringify(form) };
  }
  const empty = emptyAutomationForm(seed?.target ?? null);
  const form = seed?.draft ? applyRuleDraft(empty, seed.draft) : empty;
  return { form, baseline: ruleId === "new" ? JSON.stringify(empty) : JSON.stringify(form) };
}

function errorMessage(error: unknown): string {
  if (error instanceof ApiError) {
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

function errorIsValidation(error: unknown): boolean {
  return error instanceof ApiError && (error.status === 400 || error.status === 422);
}

function ToggleTab({ id, label, active, onClick }: { id: EditorTab; label: string; active: boolean; onClick: () => void }) {
  return <button aria-controls={`automation-panel-${id}`} aria-selected={active} className={`h-8 rounded-lg px-4 text-[12px] transition-colors ${active ? "bg-white/[0.08] text-foreground" : "text-muted-foreground hover:bg-white/[0.035] hover:text-foreground"}`} id={`automation-tab-${id}`} onClick={onClick} role="tab" type="button">{label}</button>;
}

function loadableSkills(agent: AdminAgent | undefined, skills: DashboardSkill[]): DashboardSkill[] {
  if (!agent) return [];
  const permittedIds = new Set(agent.skill_ids);
  return skills.filter((skill) => skill.type === "mcp" && skill.active && permittedIds.has(skill.id));
}

export function AutomationEditor({ ruleId, rule, ruleError, ruleLoadState, seed, projects, localFolders = true, agents, providers, accounts, catalog, openAccountSettings, skills, runSummary, historyRefreshKey, onLeave, onSaved, onRun, onDirtyChange, onOpenTask, onOpenResult, sidebarCollapsed = false }: {
  ruleId: number | "new";
  sidebarCollapsed?: boolean;
  rule?: Rule;
  ruleError: string | null;
  onOpenTask: (taskId: number) => unknown;
  onOpenResult: (sessionId: number) => unknown;
  ruleLoadState: AutomationRuleLoadState;
  seed?: AutomationEditorSeed;
  projects: Project[];
  localFolders?: boolean;
  agents: AdminAgent[];
  providers: Provider[];
  accounts: AccountStatus[];
  catalog: ModelPickerCatalog;
  openAccountSettings: () => void;
  skills: DashboardSkill[];
  runSummary: RuleRunSummary | null;
  historyRefreshKey: number;
  onLeave: () => void;
  onSaved: (rule: Rule, created: boolean) => void;
  onRun: (rule: Rule) => Promise<string>;
  onDirtyChange: (dirty: boolean) => void;
}) {
  const env = useAutomationEnvironment();
  const confirm = useConfirm();
  const initial = useMemo(() => initialEditorState(ruleId, rule, seed), [ruleId, rule?.id]);
  const { gmailStatus, discordStatus } = useConnectors(env);
  const [form, setForm] = useState(initial.form);
  const triggerHistory = useRef(createAutomationTriggerHistory(initial.form.trigger));
  const [triggerSourceUnavailable, setTriggerSourceUnavailable] = useState(false);
  const [targetPermissionNotice, setTargetPermissionNotice] = useState<string | null>(null);
  const baseline = useRef(initial.baseline);
  const baseUpdatedAt = useRef(rule?.updated_at ?? null);
  // The revision the form was loaded from. updated_at only has second resolution, so two edits in
  // one second look alike; the server refuses a save made from an older revision.
  const baseRevision = useRef(rule?.revision ?? null);
  const initializedRuleId = useRef<number | "new" | null>(rule ? ruleId : ruleId === "new" ? "new" : null);
  const [activeTab, setActiveTab] = useState<EditorTab>("general");
  const [draftDescription, setDraftDescription] = useState(seed?.draftText ?? "");
  const [draftWarning, setDraftWarning] = useState(seed?.warning ?? null);
  const [drafting, setDrafting] = useState(false);
  const [saving, setSaving] = useState(false);
  const [running, setRunning] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [validationError, setValidationError] = useState(false);
  const [showDeliveryErrors, setShowDeliveryErrors] = useState(false);
  const [runMessage, setRunMessage] = useState<string | null>(null);
  const [historyItems, setHistoryItems] = useState<RuleRun[]>([]);
  const [historyCursor, setHistoryCursor] = useState<string | null>(null);
  const [historyLoading, setHistoryLoading] = useState(false);
  const [historyError, setHistoryError] = useState<string | null>(null);
  const historyHasLoaded = useRef(false);
  const requestSequence = useRef(0);
  const formKey = JSON.stringify(form);
  const isDirty = formKey !== baseline.current;
  const isNew = ruleId === "new";
  const ruleMissing = !isNew && ruleLoadState === "missing";
  const hasExternalUpdate = Boolean(rule && automationFormHasExternalUpdate(isDirty, rule.updated_at, baseUpdatedAt.current));
  const selectedAgentId = form.target?.kind === "agent" ? form.target.agentId : null;
  const targetAgent = selectedAgentId ? agents.find((agent) => agent.id === selectedAgentId) : undefined;
  const permittedSkills = useMemo(() => loadableSkills(targetAgent, skills), [skills, targetAgent]);
  const targetPermissionSkillIds = useMemo(() => {
    const ids = new Set(permittedSkills.map((skill) => skill.id));
    if (gmailStatus === "connected" || gmailStatus === "loading") ids.add(GMAIL_ACCOUNT_SKILL_ID);
    if (discordStatus !== "disconnected") ids.add(DISCORD_ACCOUNT_SKILL_ID);
    return [...ids];
  }, [discordStatus, gmailStatus, permittedSkills]);

  useEffect(() => {
    if (ruleId === "new" || !rule) return;
    if (initializedRuleId.current !== ruleId) {
      const next = formFromRule(rule);
      baseline.current = JSON.stringify(next);
      baseUpdatedAt.current = rule.updated_at;
      baseRevision.current = rule.revision ?? null;
      setForm(next);
      triggerHistory.current = createAutomationTriggerHistory(next.trigger);
      initializedRuleId.current = ruleId;
      return;
    }
    const next = reconcileAutomationFormWithRule(form, baseline.current, baseUpdatedAt.current, rule);
    if (!next.reloaded) return;
    baseline.current = next.baseline;
    baseUpdatedAt.current = next.baseUpdatedAt;
    baseRevision.current = rule.revision ?? null;
    setForm(next.form);
    triggerHistory.current = createAutomationTriggerHistory(next.form.trigger);
  }, [form, isDirty, rule, ruleId]);

  useEffect(() => onDirtyChange(isDirty), [isDirty, onDirtyChange]);

  useEffect(() => {
    const trigger = normalizeAutomationTriggerSource(form.trigger, form.target?.kind ?? null, gmailStatus);
    if (trigger === form.trigger) return;
    if ((form.trigger.type === "event" || form.trigger.type === "status") && form.trigger.source_skill_id) {
      setTriggerSourceUnavailable(true);
    }
    setForm((current) => current.trigger === form.trigger ? { ...current, trigger } : current);
  }, [form.target?.kind, form.trigger, gmailStatus]);

  const loadHistoryPage = useCallback(async (id: number, cursor: string | null, append: boolean) => {
    const sequence = ++requestSequence.current;
    setHistoryLoading(shouldShowAutomationHistoryLoading(historyHasLoaded.current, append));
    setHistoryError(null);
    const params = new URLSearchParams({ limit: String(RUN_PAGE_SIZE) });
    if (cursor) params.set("cursor", cursor);
    try {
      const result = await apiJson<{ items: RuleRun[]; next_cursor: string | null }>("backend", "GET", `/rules/${id}/runs?${params.toString()}`, ...bodylessTargetTail(env));
      if (sequence !== requestSequence.current) return;
      historyHasLoaded.current = true;
      setHistoryItems((current) => append ? [...current, ...result.items] : result.items);
      setHistoryCursor(result.next_cursor);
    } catch (cause) {
      if (sequence === requestSequence.current) setHistoryError(errorMessage(cause));
    } finally {
      if (sequence === requestSequence.current) setHistoryLoading(false);
    }
  }, [env]);

  useEffect(() => {
    if (!rule) return;
    historyHasLoaded.current = false;
    setHistoryItems([]);
    setHistoryCursor(null);
    void loadHistoryPage(rule.id, null, false);
  }, [loadHistoryPage, rule?.id]);

  useEffect(() => {
    if (!rule || historyRefreshKey === 0) return;
    void loadHistoryPage(rule.id, null, false);
  }, [historyRefreshKey, loadHistoryPage, rule?.id]);

  function changeForm(next: AutomationForm) {
    setForm(next);
    setError(null);
    setValidationError(false);
    setRunMessage(null);
  }

  function changeTarget(target: AutomationTarget) {
    if (JSON.stringify(form.target) === JSON.stringify(target)) return;
    const nextAgent = target.kind === "agent" ? agents.find((agent) => agent.id === target.agentId) : undefined;
    const allowedSkillIds = new Set(loadableSkills(nextAgent, skills).map((skill) => skill.id));
    if (gmailStatus === "connected" || gmailStatus === "loading") allowedSkillIds.add(GMAIL_ACCOUNT_SKILL_ID);
    if (discordStatus !== "disconnected") allowedSkillIds.add(DISCORD_ACCOUNT_SKILL_ID);
    const reconciled = reconcileAutomationTarget(
      form,
      target,
      nextAgent?.memory_read_scopes ?? [],
      [...allowedSkillIds],
      gmailStatus,
    );
    changeForm(reconciled.form);
    setTriggerSourceUnavailable(reconciled.triggerSourceUnavailable);
    const removedCount = reconciled.removedSourceCount + reconciled.removedDeliveryCount;
    setTargetPermissionNotice(removedCount > 0
      ? t("Yeni hedefle uyumsuz {removedSourceCount} kaynak ve {removedDeliveryCount} teslim seçimi kaldırıldı.", { removedSourceCount: reconciled.removedSourceCount, removedDeliveryCount: reconciled.removedDeliveryCount })
      : null);
  }

  async function prepareDraft() {
    if (!draftDescription.trim() || drafting) return;
    if (isDirty && !await confirm({
      title: t("Taslağı uygula"),
      description: t("Taslak mevcut form alanlarını dolduracak. Devam edilsin mi?"),
      confirmLabel: t("Uygula"),
      destructive: false,
    })) return;
    const target = form.target;
    if (!target) {
      setError(t("Taslak hazırlamak için seçilen hedefe uygun etkin bir bot gerekli."));
      setValidationError(false);
      return;
    }
    const contextAgent = target.kind === "agent"
      ? agents.find((agent) => agent.id === target.agentId && !agent.disabled)
      : agents.find((agent) => agent.brand === target.brand && !agent.disabled);
    if (!contextAgent) {
      setError(t("Taslak hazırlamak için seçilen hedefe uygun etkin bir bot gerekli."));
      setValidationError(false);
      return;
    }
    setDrafting(true); setError(null);
    try {
      const draft = await apiJson<RuleDraft>("backend", "POST", "/rules/draft-from-text", {
        text: draftDescription.trim(),
        agent_id: contextAgent.id,
        time_zone: Intl.DateTimeFormat().resolvedOptions().timeZone,
      }, ...targetTail(env));
      const lossyBrandDraft = target.kind === "brand" && (draft.sources.length > 0 || draft.delivery_targets.length > 0);
      const warning = draft.warning ?? (lossyBrandDraft ? t("Marka hedefinde kaynak ve teslimat seçimleri desteklenmediği için bu alanlar boş bırakıldı.") : t("Taslak hazır. Kaydetmeden önce alanları kontrol et."));
      const draftedForm = applyRuleDraft(form, draft);
      triggerHistory.current = createAutomationTriggerHistory(draftedForm.trigger);
      changeForm(draftedForm);
      setDraftWarning(warning);
    } catch (cause) {
      setError(errorMessage(cause));
      setValidationError(errorIsValidation(cause));
    } finally {
      setDrafting(false);
    }
  }

  async function save(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (automationSaveDisabled(saving, hasExternalUpdate, ruleMissing)) return;
    setShowDeliveryErrors(false);
    setSaving(true); setError(null); setValidationError(false);
    try {
      const timezone = Intl.DateTimeFormat().resolvedOptions().timeZone;
      const prepared = await submitAutomationSave(form, rule, timezone, gmailStatus, (payload) =>
        rule && Object.keys(payload).length === 0
          ? Promise.resolve(null)
          : apiJson<Rule>("backend", rule ? "PATCH" : "POST", rule ? `/rules/${rule.id}` : "/rules",
            rule && baseRevision.current !== null ? { ...payload, expected_revision: baseRevision.current } : payload, ...targetTail(env)),
      discordStatus,
      agents,
      );
      if (prepared.validation) {
        const deliveryIssue = emptyCheckedDeliverySkill(form) !== null && prepared.validation.tab === "resources";
        setError(prepared.validation.message); setValidationError(true); setShowDeliveryErrors(deliveryIssue); setActiveTab(prepared.validation.tab);
        requestAnimationFrame(() => {
          if (deliveryIssue) document.querySelector<HTMLElement>('[data-delivery-error="true"]')?.focus();
          else document.querySelector<HTMLElement>("[data-automation-editor] :invalid")?.focus();
        });
        return;
      }
      if (rule && prepared.saved === null) {
        baseline.current = JSON.stringify(form); onDirtyChange(false); return;
      }
      const saved = prepared.saved as Rule;
      onSaved(saved, !rule);
      if (rule) {
        const next = formFromRule(saved);
        baseline.current = JSON.stringify(next);
        baseUpdatedAt.current = saved.updated_at;
        baseRevision.current = saved.revision ?? null;
        setForm(next);
        triggerHistory.current = createAutomationTriggerHistory(next.trigger);
        onDirtyChange(false);
      }
    } catch (cause) {
      const message = errorMessage(cause);
      if (errorIsValidation(cause)) {
        const validation = automationServerValidationError(form, activeTab, message);
        setError(validation.message);
        setValidationError(true);
        setActiveTab(validation.tab);
      } else {
        setError(message);
        setValidationError(false);
      }
    } finally {
      setSaving(false);
    }
  }

  async function runSavedRule() {
    if (!rule || ruleMissing || automationRunDisabledReason(rule.enabled, isDirty, hasExternalUpdate, running)) return;
    setRunning(true); setRunMessage(null); setError(null);
    try {
      const message = await onRun(rule);
      setRunMessage(message);
      await loadHistoryPage(rule.id, null, false);
    } catch (cause) {
      setError(errorMessage(cause));
      setValidationError(false);
    } finally {
      setRunning(false);
    }
  }

  if (!isNew && !rule && ruleLoadState === "loading") return <main className="flex min-h-0 flex-1 items-center justify-center px-6 text-[13px] text-muted-foreground">{t("Otomasyon yükleniyor…")}</main>;
  if (!isNew && !rule && ruleLoadState === "error") return <main className="flex min-h-0 flex-1 flex-col items-center justify-center gap-3 px-6 text-[13px] text-muted-foreground"><p className="m-0" role="alert">{ruleError ?? t("Otomasyon yüklenemedi.")}</p><button className="rounded-sm border border-[var(--customize-border)] px-3 py-1.5 text-[12px] text-foreground hover:bg-white/5" onClick={onLeave} type="button">{t("Otomasyonlara dön")}</button></main>;
  if (ruleMissing && initializedRuleId.current !== ruleId) return <main className="flex min-h-0 flex-1 flex-col items-center justify-center gap-3 px-6 text-[13px] text-muted-foreground"><p className="m-0" role="alert">{t("Bu otomasyon silinmiş.")}</p><button className="rounded-sm border border-[var(--customize-border)] px-3 py-1.5 text-[12px] text-foreground hover:bg-white/5" onClick={onLeave} type="button">{t("Otomasyonlara dön")}</button></main>;

  const selectedTargetTitle = form.name.trim() || (isNew ? t("Yeni otomasyon") : rule?.name ?? t("Otomasyon"));
  const editorMode = rule ? automationModeForForm(form, rule) : "loop";
  const runDisabledReason = ruleMissing ? t("Bu otomasyon silinmiş") : rule ? automationRunDisabledReason(rule.enabled, isDirty, hasExternalUpdate, running) : null;
  const showRunsTab = !isNew && Boolean(rule);
  const tabs = showRunsTab ? EDITOR_TABS : EDITOR_TABS.filter((tab) => tab.id !== "runs");

  return <main className="mx-auto min-h-0 w-full max-w-[1040px] flex-1 overflow-y-auto px-10 pb-10 pt-1" data-automation-editor="">
    <header className="mb-5 flex flex-wrap items-center justify-between gap-3"
      style={sidebarCollapsed ? { paddingLeft: APP_TITLEBAR_CONTENT_INSET } : undefined}>
      <div className="flex min-w-0 items-center gap-2 text-[13px]"><button className="text-muted-foreground hover:text-foreground" onClick={onLeave} type="button">{t("Otomasyonlar")}</button><span className="text-[var(--customize-hint)]">/</span><span className="truncate font-semibold text-foreground">{selectedTargetTitle}</span></div>
      <div className="flex shrink-0 items-center gap-2">
        {!isNew && <span className="inline-flex" title={runDisabledReason ?? undefined}><button className="inline-flex h-8 items-center gap-1.5 rounded-lg border border-[var(--customize-border)] px-3 text-[12px] text-foreground hover:bg-white/5 disabled:cursor-not-allowed disabled:opacity-40" disabled={runDisabledReason !== null} onClick={() => void runSavedRule()} type="button">{running ? <LoaderCircle aria-hidden="true" className="size-3 animate-spin" /> : <Play aria-hidden="true" className="size-3" />}{t("Şimdi çalıştır")}</button></span>}
        <button className="h-8 rounded-lg border border-[var(--customize-border)] px-4 text-[12px] text-foreground hover:bg-white/5" onClick={onLeave} type="button">{t("Vazgeç")}</button>
        <button className="h-8 rounded-lg bg-white px-4 text-[12px] font-semibold text-[color:var(--tone-15171a)] hover:bg-white/90 disabled:cursor-not-allowed disabled:opacity-50" disabled={automationSaveDisabled(saving, hasExternalUpdate, ruleMissing)} form="automation-editor-form" type="submit">{saving ? t("Kaydediliyor…") : t("Kaydet")}</button>
      </div>
    </header>
    {ruleMissing && <div className="mb-4 flex flex-wrap items-center justify-between gap-3 rounded-md border border-error/30 bg-error/10 px-3 py-2.5 text-[12px] text-error" role="alert"><span>{isDirty ? t("Bu otomasyon silinmiş. Kaydedilmemiş değişiklikler artık kaydedilemez.") : t("Bu otomasyon silinmiş.")}</span><button className="rounded-sm border border-error/40 px-2.5 py-1 text-[12px] text-error hover:bg-error/10" onClick={onLeave} type="button">{t("Otomasyonlara dön")}</button></div>}
    {draftWarning && <div className="mb-4"><AgentNotice warning>{draftWarning}</AgentNotice></div>}
    {targetPermissionNotice && <div className="mb-4"><AgentNotice warning>{targetPermissionNotice}</AgentNotice></div>}
    {hasExternalUpdate && rule && <div className="mb-4 flex flex-wrap items-center justify-between gap-3 rounded-md border border-warning/30 bg-warning/10 px-3 py-2.5 text-[12px] text-warning" role="alert"><span>{t("Bu otomasyon başka bir yerde değişti")}</span><button className="rounded-sm border border-warning/40 px-2.5 py-1 text-[12px] text-warning hover:bg-warning/10" onClick={() => { const next = formFromRule(rule); baseline.current = JSON.stringify(next); baseUpdatedAt.current = rule.updated_at; baseRevision.current = rule.revision ?? null; setForm(next); triggerHistory.current = createAutomationTriggerHistory(next.trigger); setError(null); setValidationError(false); setTriggerSourceUnavailable(false); setTargetPermissionNotice(null); }} type="button">{t("Yeniden yükle")}</button></div>}
    {error && <div className="mb-4">{validationError ? <AgentNotice warning>{error}</AgentNotice> : <p className="m-0 rounded-md border border-error/30 bg-error/10 px-3 py-2.5 text-[12px] text-error" role="alert">{error}</p>}</div>}
    {runMessage && <p aria-live="polite" className="mb-4 rounded-md border border-[var(--customize-border)] glass-surface px-3 py-2 text-[12px] text-success">{runMessage}</p>}
    <div className="grid items-start gap-5 xl:grid-cols-[minmax(0,1fr)_400px]">
      <div className="glass-surface min-w-0 rounded-lg border border-[var(--customize-border)] p-4">
        <nav aria-label={t("Otomasyon bölümleri")} className="mb-5 flex flex-wrap gap-1.5" role="tablist">{tabs.map(({ id, label }) => <ToggleTab active={activeTab === id} id={id} key={id} label={label} onClick={() => selectIfChanged(activeTab, id, () => setActiveTab(id))} />)}</nav>
        <form className="min-w-0" id="automation-editor-form" noValidate onSubmit={(event) => void save(event)}>
          <div aria-labelledby={`automation-tab-${activeTab}`} className="min-w-0" id={`automation-panel-${activeTab}`} role="tabpanel">
            {activeTab === "general" && <AutomationGeneralFields accounts={accounts} agents={agents} catalog={catalog} openAccountSettings={openAccountSettings} description={draftDescription} drafting={drafting} form={form} legacyNoTarget={Boolean(rule && rule.mode === "single" && !rule.requested_agent_id && !rule.target_agent_id && !rule.target_brand)} legacySingle={editorMode === "single"} onChange={changeForm} onDescriptionChange={setDraftDescription} onDraft={() => void prepareDraft()} onTargetChange={changeTarget} providers={providers} projects={projects} localFolders={localFolders} />}
            {activeTab === "trigger" && <AutomationTriggerFields gmailStatus={gmailStatus} history={triggerHistory.current} onChange={(trigger) => { rememberAutomationTrigger(triggerHistory.current, trigger); setTriggerSourceUnavailable(false); changeForm({ ...form, trigger }); }} savedTimezone={rule?.timezone} savedTrigger={rule?.trigger_config} skills={permittedSkills} sourceUnavailable={triggerSourceUnavailable} targetKind={form.target?.kind ?? null} trigger={form.trigger} />}
            {activeTab === "resources" && <AutomationResources agent={targetAgent} allowedSkillIds={targetPermissionSkillIds} discordStatus={discordStatus} form={form} knownSkills={skills} onChange={changeForm} showDeliveryErrors={showDeliveryErrors} skills={permittedSkills} />}
            {activeTab === "runs" && rule && <AutomationRuns onOpenResult={onOpenResult} onOpenTask={onOpenTask} error={historyError} hasMore={Boolean(historyCursor)} items={historyItems} loading={historyLoading} onLoadMore={() => { if (historyCursor) void loadHistoryPage(rule.id, historyCursor, true); }} />}
          </div>
        </form>
      </div>
      <AutomationPreview agents={agents} form={form} latestRun={historyItems[0]} onEnabledChange={(enabled) => changeForm({ ...form, enabled })} providers={providers} rule={rule} runSummary={runSummary} saving={saving} skills={skills} />
    </div>
  </main>;
}
