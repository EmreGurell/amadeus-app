import type {
  Rule,
  RuleDraft,
  RuleTriggerConfig,
  RoutineDeliveryTarget,
  RoutineSource,
} from "@/lib/api";
import type { AutomationEditorSeed, AutomationTarget } from "./automation-types";
import { automationTriggerKind } from "./automation-format.ts";
import { t } from "@amadeus/chat-core/i18n";

export const GMAIL_ACCOUNT_SKILL_ID = "gmail-account";
export const DISCORD_ACCOUNT_SKILL_ID = "discord-account";
// Mirrors CONNECTOR_DELIVERY_SKILL_IDS in backend/src/rules/rule-delivery.ts.
export const CONNECTOR_DELIVERY_SKILL_IDS = [DISCORD_ACCOUNT_SKILL_ID] as const;
export const MIN_INTERVAL_MINUTES = 5;
export const AUTOMATION_EVENT_OPTIONS = [
  { name: "task.finished", label: t("Görev tamamlandı"), sourceBacked: false },
  { name: "task.failed", label: t("Görev başarısız oldu"), sourceBacked: false },
  { name: "email.received", label: t("Yeni e-posta"), sourceBacked: true },
] as const;
export type AutomationGmailStatus = "loading" | "connected" | "disconnected" | "error";
export type AutomationDiscordStatus = AutomationGmailStatus;

export type AutomationForm = {
  name: string;
  enabled: boolean;
  target: AutomationTarget | null;
  projectId: number | null;
  prompt: string;
  trigger: RuleTriggerConfig;
  sources: RoutineSource[];
  agentChat: boolean;
  connectorDestinations: Record<string, string[]>;
};

export function automationRunDisabledReason(
  enabled: boolean,
  dirty = false,
  conflicted = false,
  running = false,
): string | null {
  if (!enabled) return t("Önce etkinleştir");
  if (conflicted) return t("Bu otomasyon başka yerde değişti; yeniden yükleyin");
  if (dirty) return t("Önce değişiklikleri kaydet");
  if (running) return t("Çalışma sürüyor");
  return null;
}

export function automationRuleVersionIsNewer(next: string, base: string | null): boolean {
  if (!base) return false;
  const nextTime = Date.parse(next);
  const baseTime = Date.parse(base);
  return Number.isFinite(nextTime) && Number.isFinite(baseTime) && nextTime > baseTime;
}

export function automationFormHasExternalUpdate(dirty: boolean, updatedAt: string, baseUpdatedAt: string | null): boolean {
  return dirty && automationRuleVersionIsNewer(updatedAt, baseUpdatedAt);
}

export function automationSaveDisabled(saving: boolean, conflicted: boolean, ruleMissing = false): boolean {
  return saving || conflicted || ruleMissing;
}

export type AutomationValidationTab = "general" | "trigger" | "resources";

export interface AutomationValidationError {
  tab: AutomationValidationTab;
  message: string;
}

export function automationServerValidationError(
  form: AutomationForm,
  currentTab: AutomationValidationTab | "runs",
  message: string,
): AutomationValidationError {
  const sourceSelected = form.sources.length > 0
    || form.trigger.type === "status"
    || (form.trigger.type === "event" && (form.trigger.name === "email.received" || Boolean(form.trigger.source_skill_id)));
  const deliverySelected = Object.values(form.connectorDestinations)
    .some((destinations) => destinations.some((destination) => destination.length > 0));
  const tab = sourceSelected || deliverySelected
    ? "resources"
    : currentTab === "runs" ? "general" : currentTab;
  return { tab, message };
}

export interface AutomationPayload {
  name: string;
  enabled: boolean;
  trigger_kind: Rule["trigger_kind"];
  trigger_config: RuleTriggerConfig;
  prompt: string;
  requested_agent_id: string | null;
  mode: Rule["mode"];
  project_id: number | null;
  target_agent_id: string | null;
  target_brand: string | null;
  target_model: string | null;
  target_account_id: string | null;
  target_effort: string | null;
  target_fast: boolean | null;
  runner: Rule["runner"];
  pre_approved: string[];
  sources: RoutineSource[];
  delivery_targets: RoutineDeliveryTarget[];
  timezone: string;
}

const EMPTY_SCHEDULE: RuleTriggerConfig = { type: "daily", at: "09:00" };

export function automationTargetFromRule(rule: Rule): AutomationTarget | null {
  if (rule.target_agent_id) return { kind: "agent", agentId: rule.target_agent_id };
  if (rule.target_brand) return {
    kind: "brand",
    brand: rule.target_brand,
    ...(rule.target_model ? { model: rule.target_model } : {}),
    ...(rule.target_account_id ? { accountId: rule.target_account_id } : {}),
    ...(rule.target_effort ? { effort: rule.target_effort } : {}),
    ...(rule.target_fast != null ? { fast: rule.target_fast } : {}),
  };
  if (rule.mode === "single" && rule.requested_agent_id) return { kind: "agent", agentId: rule.requested_agent_id };
  return null;
}

function deliveryForm(targets: RoutineDeliveryTarget[]) {
  let agentChat = false;
  const connectorDestinations: Record<string, string[]> = {};
  for (const target of targets) {
    if (target.type === "agent_chat") {
      agentChat = true;
      continue;
    }
    // The origin chat is the backend's to set; the form has no choice for it, so an edit leaves it as it is.
    if (target.type === "origin_chat") continue;
    connectorDestinations[target.skill_id] = [
      ...(connectorDestinations[target.skill_id] ?? []),
      target.destination,
    ];
  }
  return { agentChat, connectorDestinations };
}

export function emptyAutomationForm(target: AutomationTarget | null): AutomationForm {
  return {
    name: "",
    enabled: true,
    target,
    projectId: null,
    prompt: "",
    trigger: EMPTY_SCHEDULE,
    sources: [],
    agentChat: target?.kind === "agent",
    connectorDestinations: {},
  };
}

export function formFromRule(rule: Rule, seed?: AutomationEditorSeed): AutomationForm {
  const target = seed?.target ?? automationTargetFromRule(rule);
  const ruleDelivery = deliveryForm(rule.delivery_targets ?? []);
  const seedDelivery = seed?.draft ? deliveryForm(seed.draft.delivery_targets) : null;
  return {
    name: seed?.draft?.name ?? rule.name,
    enabled: rule.enabled,
    target,
    projectId: seed?.draft?.project_id ?? rule.project_id,
    prompt: seed?.draft?.prompt ?? rule.prompt,
    trigger: seed?.draft?.trigger_config ?? rule.trigger_config,
    sources: target?.kind === "agent" ? seed?.draft?.sources ?? rule.sources ?? [] : [],
    agentChat: target?.kind === "agent" ? seedDelivery?.agentChat ?? ruleDelivery.agentChat : false,
    connectorDestinations: seed?.draft ? seedDelivery?.connectorDestinations ?? {} : ruleDelivery.connectorDestinations,
  };
}

export function reconcileAutomationFormWithRule(
  current: AutomationForm,
  baseline: string,
  baseUpdatedAt: string | null,
  rule: Rule,
): { form: AutomationForm; baseline: string; baseUpdatedAt: string; reloaded: boolean; conflicted: boolean } {
  const dirty = JSON.stringify(current) !== baseline;
  if (dirty) {
    return {
      form: current,
      baseline,
      baseUpdatedAt: baseUpdatedAt ?? rule.updated_at,
      reloaded: false,
      conflicted: automationRuleVersionIsNewer(rule.updated_at, baseUpdatedAt),
    };
  }
  if (!automationRuleVersionIsNewer(rule.updated_at, baseUpdatedAt)) {
    return { form: current, baseline, baseUpdatedAt: rule.updated_at, reloaded: false, conflicted: false };
  }
  const form = formFromRule(rule);
  return {
    form,
    baseline: JSON.stringify(form),
    baseUpdatedAt: rule.updated_at,
    reloaded: true,
    conflicted: false,
  };
}

export function applyRuleDraft(form: AutomationForm, draft: RuleDraft): AutomationForm {
  const delivery = form.target?.kind === "agent" ? deliveryForm(draft.delivery_targets) : null;
  return {
    ...form,
    name: draft.name,
    prompt: draft.prompt,
    projectId: draft.project_id ?? form.projectId,
    trigger: draft.trigger_config,
    sources: form.target?.kind === "agent" ? draft.sources : [],
    agentChat: delivery?.agentChat ?? false,
    connectorDestinations: delivery?.connectorDestinations ?? {},
  };
}

export function gmailSourceAvailable(
  targetKind: AutomationTarget["kind"] | null,
  gmailStatus: AutomationGmailStatus,
): boolean {
  return targetKind === "agent" && gmailStatus === "connected";
}

export function automationTriggerSourceOptions(
  skills: Array<{ id: string; name: string }>,
  targetKind: AutomationTarget["kind"] | null,
  gmailStatus: AutomationGmailStatus,
): Array<{ id: string; name: string }> {
  if (targetKind !== "agent") return [];
  const otherSkills = skills.filter((skill) => skill.id !== GMAIL_ACCOUNT_SKILL_ID);
  return gmailSourceAvailable(targetKind, gmailStatus)
    ? [{ id: GMAIL_ACCOUNT_SKILL_ID, name: t("Gmail hesabı") }, ...otherSkills]
    : otherSkills;
}

export function automationEventOptions(currentName?: string, canUseSourcedEvents = true): Array<{
  name: string;
  label: string;
  sourceBacked: boolean;
  disabled: boolean;
}> {
  const options: Array<{ name: string; label: string; sourceBacked: boolean; disabled: boolean }> = AUTOMATION_EVENT_OPTIONS.map((option) => ({
    ...option,
    disabled: option.sourceBacked && !canUseSourcedEvents,
  }));
  if (currentName && !options.some((option) => option.name === currentName)) {
    options.push({
      name: currentName,
      label: t("Mevcut olay: {currentName}", { currentName }),
      sourceBacked: false,
      disabled: false,
    });
  }
  return options;
}

export function automationEventSourceOptions(
  skills: Array<{ id: string; name: string }>,
  targetKind: AutomationTarget["kind"] | null,
  gmailStatus: AutomationGmailStatus,
): Array<{ id: string; name: string }> {
  if (!gmailSourceAvailable(targetKind, gmailStatus)) return [];
  const gmail = skills.find((skill) => skill.id === GMAIL_ACCOUNT_SKILL_ID);
  return [{ id: GMAIL_ACCOUNT_SKILL_ID, name: gmail?.name ?? t("Gmail hesabı") }];
}

export function gmailSourceUnavailableReason(
  targetKind: AutomationTarget["kind"] | null,
  gmailStatus: AutomationGmailStatus,
): string | null {
  if (targetKind !== "agent") return t("Gmail kaynakları için sabit bir bot hedefi seçilmeli.");
  if (gmailStatus === "connected") return null;
  if (gmailStatus === "loading") return t("Gmail bağlantı durumu kontrol ediliyor.");
  if (gmailStatus === "error") return t("Gmail bağlantı durumu alınamadı.");
  return t("Gmail kaynağını kullanmak için önce Gmail'e bağlanın.");
}

export function normalizeAutomationTriggerSource(
  trigger: RuleTriggerConfig,
  targetKind: AutomationTarget["kind"] | null,
  gmailStatus: AutomationGmailStatus,
  allowedSkillIds?: readonly string[],
): RuleTriggerConfig {
  if (trigger.type !== "event" && trigger.type !== "status") return trigger;
  const mustClearForTarget = targetKind !== "agent" && Boolean(trigger.source_skill_id);
  const mustClearForGmail = trigger.source_skill_id === GMAIL_ACCOUNT_SKILL_ID
    && gmailStatus !== "connected" && gmailStatus !== "loading";
  const mustClearForPermission = Boolean(trigger.source_skill_id)
    && allowedSkillIds !== undefined
    && !allowedSkillIds.includes(trigger.source_skill_id ?? "");
  if (!mustClearForTarget && !mustClearForGmail && !mustClearForPermission) return trigger;
  if (trigger.type === "status") return { ...trigger, source_skill_id: "" };
  const { source_skill_id: _sourceSkillId, filters: _filters, ...withoutSource } = trigger;
  return withoutSource;
}

export function reconcileAutomationTarget(
  form: AutomationForm,
  target: AutomationTarget,
  memoryScopes: readonly string[],
  skillIds: readonly string[],
  gmailStatus: AutomationGmailStatus,
): {
  form: AutomationForm;
  triggerSourceUnavailable: boolean;
  removedSourceCount: number;
  removedDeliveryCount: number;
} {
  const allowedMemory = new Set(memoryScopes);
  const allowedSkills = new Set(skillIds);
  const previousTriggerSource = form.trigger.type === "event" || form.trigger.type === "status"
    ? form.trigger.source_skill_id
    : undefined;
  const triggerSourceUnavailable = Boolean(previousTriggerSource)
    && (target.kind !== "agent" || !allowedSkills.has(previousTriggerSource ?? ""));
  const trigger = normalizeAutomationTriggerSource(
    form.trigger,
    target.kind,
    gmailStatus,
    skillIds,
  );
  const triggerSourceWasCleared = Boolean(previousTriggerSource)
    && (trigger.type !== "event" && trigger.type !== "status"
      || trigger.source_skill_id !== previousTriggerSource);
  const sources = target.kind === "agent"
    ? form.sources.filter((source) => source.type === "open_work"
      || (source.type === "memory" && allowedMemory.has(source.scope))
      || (source.type === "skill" && allowedSkills.has(source.skill_id)))
    : [];
  const removedSourceCount = form.sources.length - sources.length;
  const connectorDestinations: Record<string, string[]> = {};
  let removedDeliveryCount = 0;
  for (const [skillId, destinations] of Object.entries(form.connectorDestinations)) {
    const canKeepSelection = target.kind === "agent" && allowedSkills.has(skillId);
    if (canKeepSelection) {
      connectorDestinations[skillId] = destinations;
    } else {
      const selectedDestinations = destinations.filter((destination) => destination.trim()).length;
      removedDeliveryCount += selectedDestinations || (destinations.some((destination) => destination.length > 0) ? 1 : 0);
    }
  }
  return {
    form: {
      ...form,
      target,
      trigger,
      sources,
      agentChat: target.kind === "agent"
        ? form.target?.kind === "agent" ? form.agentChat : true
        : false,
      connectorDestinations,
    },
    triggerSourceUnavailable: triggerSourceUnavailable || triggerSourceWasCleared,
    removedSourceCount,
    removedDeliveryCount,
  };
}

export function emptyCheckedDeliverySkill(form: AutomationForm): string | null {
  for (const [skillId, destinations] of Object.entries(form.connectorDestinations)) {
    const enabled = destinations.some((destination) => destination.length > 0);
    const hasDestination = destinations.some((destination) => destination.trim().length > 0);
    if (enabled && !hasDestination) return skillId;
  }
  return null;
}

export function deliveryValidationError(form: AutomationForm): AutomationValidationError | null {
  const skillId = emptyCheckedDeliverySkill(form);
  if (!skillId) return null;
  return {
    tab: "resources",
    message: skillId === DISCORD_ACCOUNT_SKILL_ID
      ? t("Discord teslimatı için kanal kimliği gerekli.")
      : t("İşaretli connector teslimatı için hedef gerekli."),
  };
}

export function discordDeliveryDisabled(status: AutomationDiscordStatus): boolean {
  return status !== "connected";
}

export function discordDeliveryUnavailableMessage(status: AutomationDiscordStatus): string | null {
  if (status === "connected") return null;
  if (status === "disconnected") return t("Discord bağlı değil — Özelleştir > Bağlantılar'dan bağla");
  if (status === "loading") return t("Discord bağlantı durumu kontrol ediliyor.");
  return t("Discord durumu alınamadı.");
}

function discordDeliveryValidationError(form: AutomationForm, status: AutomationDiscordStatus): string | null {
  const hasDiscordDestination = form.connectorDestinations[DISCORD_ACCOUNT_SKILL_ID]
    ?.some((destination) => destination.trim().length > 0) ?? false;
  return hasDiscordDestination ? discordDeliveryUnavailableMessage(status) : null;
}

export function sourcesForAutomation(form: AutomationForm): RoutineSource[] {
  if (form.target?.kind !== "agent") return [];
  const sources = [...form.sources];
  const sourceSkillId = form.trigger.type === "event" || form.trigger.type === "status"
    ? form.trigger.source_skill_id
    : undefined;
  if (sourceSkillId && !sources.some((source) => source.type === "skill" && source.skill_id === sourceSkillId)) {
    sources.unshift({ type: "skill", skill_id: sourceSkillId });
  }
  return sources;
}

export function deliveryTargetsForAutomation(form: AutomationForm): RoutineDeliveryTarget[] {
  const targets: RoutineDeliveryTarget[] = form.target?.kind === "agent" && form.agentChat
    ? [{ type: "agent_chat" }]
    : [];
  for (const [skillId, destinations] of Object.entries(form.connectorDestinations)) {
    for (const destination of destinations) {
      if (destination.trim()) targets.push({ type: "connector", skill_id: skillId, destination: destination.trim() });
    }
  }
  return targets;
}

export function selectableDeliverySkillIds(
  skills: Array<{ id: string }>,
  form: AutomationForm,
): string[] {
  return [...new Set([...skills.map((skill) => skill.id), ...Object.keys(form.connectorDestinations)])]
    .filter((id) => CONNECTOR_DELIVERY_SKILL_IDS.includes(id as typeof CONNECTOR_DELIVERY_SKILL_IDS[number]));
}

export function unsupportedDeliveryTargets(
  form: AutomationForm,
): Array<{ skill_id: string; destination: string }> {
  return Object.entries(form.connectorDestinations)
    .filter(([skillId]) => form.target?.kind !== "agent" || !CONNECTOR_DELIVERY_SKILL_IDS.includes(skillId as typeof CONNECTOR_DELIVERY_SKILL_IDS[number]))
    .flatMap(([skill_id, destinations]) => destinations.map((destination) => ({ skill_id, destination })));
}

export function removeConnectorDestination(
  form: AutomationForm,
  skillId: string,
  index: number,
): AutomationForm {
  const destinations = [...(form.connectorDestinations[skillId] ?? [])];
  if (index < 0 || index >= destinations.length) return form;
  destinations.splice(index, 1);
  const connectorDestinations = { ...form.connectorDestinations };
  if (destinations.length > 0) connectorDestinations[skillId] = destinations;
  else delete connectorDestinations[skillId];
  return { ...form, connectorDestinations };
}

function selectedTargetFields(target: AutomationTarget | null) {
  return {
    target_agent_id: target?.kind === "agent" ? target.agentId : null,
    target_brand: target?.kind === "brand" ? target.brand : null,
    target_model: target?.kind === "brand" ? target.model ?? null : null,
    target_account_id: target?.kind === "brand" ? target.accountId ?? null : null,
    target_effort: target?.kind === "brand" ? target.effort ?? null : null,
    target_fast: target?.kind === "brand" ? target.fast ?? null : null,
  };
}

function payloadForForm(form: AutomationForm, timezone: string, mode: Rule["mode"], runner: Rule["runner"] = "server"): AutomationPayload {
  return {
    name: form.name.trim(),
    enabled: form.enabled,
    trigger_kind: automationTriggerKind(form.trigger),
    trigger_config: form.trigger,
    prompt: form.prompt.trim(),
    requested_agent_id: null,
    mode,
    project_id: mode === "loop" ? form.projectId : null,
    ...selectedTargetFields(form.target),
    runner,
    pre_approved: [],
    sources: sourcesForAutomation(form),
    delivery_targets: deliveryTargetsForAutomation(form),
    timezone,
  };
}

export function createAutomationPayload(form: AutomationForm, timezone: string): AutomationPayload {
  return payloadForForm(form, timezone, "loop");
}

function sameValue(left: unknown, right: unknown): boolean {
  return JSON.stringify(left) === JSON.stringify(right);
}

export function automationModeForForm(form: AutomationForm, rule: Rule): Rule["mode"] {
  return sameValue(form.target, automationTargetFromRule(rule)) ? rule.mode : "loop";
}

function schedulingValue(trigger: RuleTriggerConfig): unknown {
  if (trigger.type === "daily") return { type: trigger.type, at: trigger.at };
  if (trigger.type === "weekly") return { type: trigger.type, at: trigger.at, days: [...trigger.days].sort() };
  if (trigger.type === "interval") return { type: trigger.type, every_minutes: trigger.every_minutes };
  if (trigger.type === "once") return { type: trigger.type, at: trigger.at };
  if (trigger.type === "status") return { type: trigger.type, every_minutes: trigger.every_minutes, remind_while_true: trigger.remind_while_true };
  return { type: trigger.type };
}

export function automationScheduleChanged(current: RuleTriggerConfig, previous: RuleTriggerConfig): boolean {
  return !sameValue(schedulingValue(current), schedulingValue(previous));
}

function addIfChanged<T extends Record<string, unknown>, K extends keyof T>(
  patch: Partial<T>,
  key: K,
  next: T[K],
  current: T[K],
): void {
  if (!sameValue(next, current)) patch[key] = next;
}

export function patchAutomationPayload(form: AutomationForm, rule: Rule, timezone: string): Partial<AutomationPayload> {
  const targetChanged = !sameValue(form.target, automationTargetFromRule(rule));
  const mode = automationModeForForm(form, rule);
  const isSourcedTrigger = form.trigger.type === "status"
    || (form.trigger.type === "event" && Boolean(form.trigger.source_skill_id));
  const runner = isSourcedTrigger && !sameValue(form.trigger, rule.trigger_config) ? "server" : rule.runner;
  const payload = payloadForForm(form, timezone, mode, runner);
  const patch: Partial<AutomationPayload> = {};
  addIfChanged(patch, "name", payload.name, rule.name);
  addIfChanged(patch, "enabled", payload.enabled, rule.enabled);
  addIfChanged(patch, "trigger_kind", payload.trigger_kind, rule.trigger_kind);
  addIfChanged(patch, "trigger_config", payload.trigger_config, rule.trigger_config);
  if (form.prompt !== rule.prompt) addIfChanged(patch, "prompt", payload.prompt, rule.prompt);
  addIfChanged(patch, "mode", mode, rule.mode);
  addIfChanged(patch, "project_id", payload.project_id, rule.project_id);
  addIfChanged(patch, "runner", payload.runner, rule.runner);
  if (automationScheduleChanged(form.trigger, rule.trigger_config)) patch.timezone = timezone;
  addIfChanged(patch, "sources", payload.sources, rule.sources);
  const savedDelivery = deliveryForm(rule.delivery_targets ?? []);
  if (form.agentChat !== savedDelivery.agentChat || !sameValue(form.connectorDestinations, savedDelivery.connectorDestinations)) {
    addIfChanged(patch, "delivery_targets", payload.delivery_targets, rule.delivery_targets);
  }
  if (targetChanged) {
    patch.requested_agent_id = null;
    patch.target_agent_id = payload.target_agent_id;
    patch.target_brand = payload.target_brand;
    patch.target_model = payload.target_model;
    patch.target_account_id = payload.target_account_id;
    patch.target_effort = payload.target_effort;
    patch.target_fast = payload.target_fast;
  }
  return patch;
}

export function validateAutomationForm(
  form: AutomationForm,
  mode: Rule["mode"] = "loop",
  gmailStatus: AutomationGmailStatus = "loading",
  previousTrigger?: RuleTriggerConfig,
  discordStatus: AutomationDiscordStatus = "connected",
  targetAgents?: readonly { id: string; name: string; disabled: boolean }[],
  savedRule?: Rule,
): AutomationValidationError | null {
  if (!form.name.trim()) return { tab: "general", message: t("Otomasyon adı gerekli.") };
  if (!form.prompt.trim()) return { tab: "general", message: t("Görev metni gerekli.") };
  if (mode === "loop" && !form.target) return { tab: "general", message: t("Çalıştıran bot veya marka seçilmeli.") };
  const canKeepUnavailableTarget = Boolean(
    savedRule
      && sameValue(form.target, automationTargetFromRule(savedRule))
      && (!form.enabled || savedRule.enabled),
  );
  if (form.target?.kind === "agent" && targetAgents && !canKeepUnavailableTarget) {
    const targetAgentId = form.target.agentId;
    const agent = targetAgents.find((row) => row.id === targetAgentId);
    if (!agent) return { tab: "general", message: t("Bot bulunamadı: {targetAgentId} — başka bir bot seç", { targetAgentId }) };
    if (agent.disabled) return { tab: "general", message: t("Bot devre dışı: {agentName} — başka bir bot seç", { agentName: agent.name }) };
  }
  const sourceSkillId = "source_skill_id" in form.trigger ? form.trigger.source_skill_id : undefined;
  const sourcedTrigger = form.trigger.type === "status" || Boolean(sourceSkillId);
  const wasUnsourcedEmailReceived = previousTrigger?.type === "event"
    && previousTrigger.name === "email.received"
    && previousTrigger.source_skill_id === undefined
    && previousTrigger.filters === undefined;
  if (sourcedTrigger && form.target?.kind !== "agent") return { tab: "resources", message: t("Kaynaklı olay ve durum için sabit bir bot hedefi seçilmeli.") };
  const previousSourceId = previousTrigger && "source_skill_id" in previousTrigger ? previousTrigger.source_skill_id : undefined;
  if (sourceSkillId === GMAIL_ACCOUNT_SKILL_ID && sourceSkillId !== previousSourceId && !gmailSourceAvailable(form.target?.kind ?? null, gmailStatus)) return { tab: "resources", message: gmailSourceUnavailableReason(form.target?.kind ?? null, gmailStatus) ?? t("Gmail kaynağı kullanılamıyor.") };
  if (mode === "loop" && form.projectId == null) return { tab: "general", message: t("Bu otomasyon için bir proje seçilmeli.") };
  if (form.trigger.type === "daily" && !/^(?:[01]\d|2[0-3]):[0-5]\d$/.test(form.trigger.at)) return { tab: "trigger", message: t("Saat HH:MM biçiminde olmalı.") };
  if (form.trigger.type === "weekly" && !/^(?:[01]\d|2[0-3]):[0-5]\d$/.test(form.trigger.at)) return { tab: "trigger", message: t("Saat HH:MM biçiminde olmalı.") };
  if (form.trigger.type === "interval" && (!Number.isSafeInteger(form.trigger.every_minutes) || form.trigger.every_minutes < MIN_INTERVAL_MINUTES)) return { tab: "trigger", message: t("Aralık en az {MININTERVALMINUTES} dakika olmalı.", { MININTERVALMINUTES: MIN_INTERVAL_MINUTES }) };
  if (form.trigger.type === "weekly" && (form.trigger.days.length === 0 || new Set(form.trigger.days).size !== form.trigger.days.length || form.trigger.days.some((day) => !["sun", "mon", "tue", "wed", "thu", "fri", "sat"].includes(day)))) return { tab: "trigger", message: t("En az bir geçerli gün seçilmeli.") };
  if (form.trigger.type === "status" && !form.trigger.source_skill_id.trim()) return { tab: "resources", message: t("Kaynak seçilmeli.") };
  if (form.trigger.type === "status" && (!Number.isSafeInteger(form.trigger.every_minutes) || form.trigger.every_minutes < MIN_INTERVAL_MINUTES)) return { tab: "trigger", message: t("Aralık en az {MININTERVALMINUTES} dakika olmalı.", { MININTERVALMINUTES: MIN_INTERVAL_MINUTES }) };
  if (form.trigger.type === "event" && form.trigger.name === "email.received" && !form.trigger.source_skill_id && !wasUnsourcedEmailReceived) return { tab: "resources", message: t("Kaynak seçilmeli.") };
  if (form.trigger.type === "event" && form.trigger.source_skill_id !== undefined && !form.trigger.source_skill_id.trim()) return { tab: "resources", message: t("Kaynak seçilmeli.") };
  if (form.trigger.type === "once" && (typeof form.trigger.at !== "string" || !/(?:Z|[+-]\d{2}:\d{2})$/.test(form.trigger.at) || Number.isNaN(Date.parse(form.trigger.at)))) return { tab: "trigger", message: t("Tek sefer zamanı geçerli olmalı.") };
  const deliveryError = deliveryValidationError(form);
  if (deliveryError) return deliveryError;
  const discordError = discordDeliveryValidationError(form, discordStatus);
  return discordError ? { tab: "resources", message: discordError } : null;
}

export async function submitAutomationSave<T>(
  form: AutomationForm,
  rule: Rule | undefined,
  timezone: string,
  gmailStatus: AutomationGmailStatus,
  submit: (payload: AutomationPayload | Partial<AutomationPayload>) => Promise<T | null>,
  discordStatus: AutomationDiscordStatus = "connected",
  targetAgents?: readonly { id: string; name: string; disabled: boolean }[],
): Promise<{
  payload: AutomationPayload | Partial<AutomationPayload>;
  validation: AutomationValidationError | null;
  saved: T | null;
}> {
  const payload = rule
    ? patchAutomationPayload(form, rule, timezone)
    : createAutomationPayload(form, timezone);
  const mode = payload.mode ?? rule?.mode ?? "loop";
  const validation = validateAutomationForm(form, mode, gmailStatus, rule?.trigger_config, discordStatus, targetAgents, rule);
  if (validation) return { payload, validation, saved: null };
  return { payload, validation: null, saved: await submit(payload) };
}
