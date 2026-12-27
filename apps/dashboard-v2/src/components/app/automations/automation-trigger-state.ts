import type { RuleTriggerConfig } from "@/lib/api";
import {
  automationEventSourceOptions,
  automationTriggerSourceOptions,
  type AutomationGmailStatus,
} from "./automation-form.ts";
import type { AutomationTarget } from "./automation-types";

export type AutomationTriggerMode = "schedule" | "event" | "status";
export type AutomationScheduleTrigger = Extract<RuleTriggerConfig, { type: "daily" | "weekly" | "interval" | "once" }>;
export type AutomationScheduleKind = AutomationScheduleTrigger["type"];

export interface AutomationTriggerHistory {
  byMode: Partial<Record<AutomationTriggerMode, RuleTriggerConfig>>;
  byScheduleKind: Partial<Record<AutomationScheduleKind, AutomationScheduleTrigger>>;
}

export interface AutomationTriggerContext {
  skills: Array<{ id: string; name: string }>;
  targetKind: AutomationTarget["kind"] | null;
  gmailStatus: AutomationGmailStatus;
}

export function automationTriggerMode(trigger: RuleTriggerConfig): AutomationTriggerMode {
  if (trigger.type === "event") return "event";
  if (trigger.type === "status") return "status";
  return "schedule";
}

export function createAutomationTriggerHistory(trigger: RuleTriggerConfig): AutomationTriggerHistory {
  const history: AutomationTriggerHistory = { byMode: {}, byScheduleKind: {} };
  rememberAutomationTrigger(history, trigger);
  return history;
}

export function rememberAutomationTrigger(history: AutomationTriggerHistory, trigger: RuleTriggerConfig): void {
  history.byMode[automationTriggerMode(trigger)] = trigger;
  if (isScheduleTrigger(trigger)) history.byScheduleKind[trigger.type] = trigger;
}

export function selectAutomationTriggerMode(
  history: AutomationTriggerHistory,
  current: RuleTriggerConfig,
  mode: AutomationTriggerMode,
  context: AutomationTriggerContext,
): RuleTriggerConfig {
  if (automationTriggerMode(current) === mode) return current;
  rememberAutomationTrigger(history, current);
  const next = history.byMode[mode] ?? defaultTriggerForMode(mode, current, context);
  rememberAutomationTrigger(history, next);
  return next;
}

export function selectAutomationScheduleKind(
  history: AutomationTriggerHistory,
  current: AutomationScheduleTrigger,
  kind: AutomationScheduleKind,
  now = Date.now(),
): AutomationScheduleTrigger {
  if (current.type === kind) return current;
  history.byScheduleKind[current.type] = current;
  const next = history.byScheduleKind[kind] ?? defaultScheduleForKind(kind, current, now);
  history.byScheduleKind[kind] = next;
  history.byMode.schedule = next;
  return next;
}

function isScheduleTrigger(trigger: RuleTriggerConfig): trigger is AutomationScheduleTrigger {
  return trigger.type === "daily" || trigger.type === "weekly" || trigger.type === "interval" || trigger.type === "once";
}

function defaultTriggerForMode(
  mode: AutomationTriggerMode,
  current: RuleTriggerConfig,
  context: AutomationTriggerContext,
): RuleTriggerConfig {
  if (mode === "event") {
    const eventSources = automationEventSourceOptions(context.skills, context.targetKind, context.gmailStatus);
    return { type: "event", name: "email.received", ...(eventSources[0] ? { source_skill_id: eventSources[0].id } : {}) };
  }
  if (mode === "status") {
    const sources = automationTriggerSourceOptions(context.skills, context.targetKind, context.gmailStatus);
    return { type: "status", name: "email.unread", source_skill_id: sources[0]?.id ?? "", every_minutes: 60, remind_while_true: false };
  }
  return isScheduleTrigger(current) ? current : { type: "daily", at: "09:00" };
}

function defaultScheduleForKind(
  kind: AutomationScheduleKind,
  current: AutomationScheduleTrigger,
  now: number,
): AutomationScheduleTrigger {
  if (kind === "interval") return { type: kind, every_minutes: 60 };
  if (kind === "once") return { type: kind, at: new Date(now + 60 * 60_000).toISOString() };
  const at = current.type === "daily" || current.type === "weekly" ? current.at : "09:00";
  return kind === "weekly" ? { type: kind, at, days: ["mon"] } : { type: kind, at };
}
