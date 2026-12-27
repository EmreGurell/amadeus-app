import { BadRequestException } from '@nestjs/common';
import { MIN_INTERVAL_MINUTES, type ScheduleTriggerConfig } from './rule-schedule';

// H7.2b: the limits of a rule an agent set up (created_via 'agent'). They live
// here and not only in the gateway, which any /rules caller can skip. A rule
// the user makes or edits is never held to them.
export const AGENT_RULE_MAX_RUNS_PER_HOUR = 20;
export const AGENT_RULE_MIN_INTERVAL_MINUTES = 15;
export const AGENT_RULE_LIFETIME_DAYS = 30;
export const AGENT_RULE_PROMPT_MAX = 4000;
export const AGENT_RULE_NAME_MAX = 120;
export const AGENT_RULE_WINDOW_MS = 60 * 60_000;
export const AGENT_RULE_LIFETIME_MS = AGENT_RULE_LIFETIME_DAYS * 24 * 60 * 60_000;

export type AgentRuleCode =
  | 'agent_rule_schedule_only'
  | 'agent_rule_min_interval'
  | 'agent_rule_pre_approved'
  | 'agent_rule_sources'
  | 'agent_rule_delivery_targets'
  | 'agent_rule_delivery_unavailable'
  | 'agent_rule_name_length'
  | 'agent_rule_prompt_length';

// A 400 the gateway tells apart by `code`; the message is for people.
function refuse(code: AgentRuleCode, message: string): never {
  throw new BadRequestException({ statusCode: 400, error: 'Bad Request', code, message });
}

// The rule's agent cannot take the result chat the backend adds for it (gone
// or switched off), so the rule is not made.
export function refuseAgentDelivery(): never {
  refuse('agent_rule_delivery_unavailable', 'Botun sonuç sohbeti açılamıyor (bot bulunamadı ya da devre dışı)');
}

interface AgentRuleShape {
  name: string;
  prompt: string;
  trigger_kind: string;
  trigger_config: unknown;
  pre_approved: unknown[];
  sources: unknown[];
  delivery_targets: unknown[];
}

const length = (text: string) => Array.from(text).length;

// Throws a coded 400 for a validated rule an agent may not set up.
export function assertAgentRule(rule: AgentRuleShape): void {
  if (rule.trigger_kind !== 'schedule') {
    refuse('agent_rule_schedule_only', 'Bot yalnız zamanlanmış (schedule) iş kurabilir');
  }
  const config = rule.trigger_config as ScheduleTriggerConfig;
  if (config.type === 'interval' && config.every_minutes < AGENT_RULE_MIN_INTERVAL_MINUTES) {
    refuse(
      'agent_rule_min_interval',
      `Botun kurduğu işin aralığı en az ${AGENT_RULE_MIN_INTERVAL_MINUTES} dakika olmalı`,
    );
  }
  if (rule.pre_approved.length > 0) {
    refuse('agent_rule_pre_approved', 'Bot bir işe önceden izin veremez (pre_approved boş olmalı)');
  }
  if (rule.sources.length > 0) {
    refuse('agent_rule_sources', 'Botun kurduğu işte kaynak (sources) olamaz');
  }
  if (rule.delivery_targets.length > 0) {
    refuse('agent_rule_delivery_targets', 'Botun kurduğu işte teslim hedefi (delivery_targets) olamaz');
  }
  if (length(rule.name) > AGENT_RULE_NAME_MAX) {
    refuse('agent_rule_name_length', `Ad en çok ${AGENT_RULE_NAME_MAX} karakter olabilir`);
  }
  if (length(rule.prompt) > AGENT_RULE_PROMPT_MAX) {
    refuse('agent_rule_prompt_length', `Görev metni en çok ${AGENT_RULE_PROMPT_MAX} karakter olabilir`);
  }
}

// Where the user's own floor stays, for tests and docs: not 15.
export const USER_RULE_MIN_INTERVAL_MINUTES = MIN_INTERVAL_MINUTES;

// What an agent's raw input must not carry, judged before the general
// validation so a refusal says which limit it is (the parser would only say the
// field is malformed).
export function assertAgentInput(input: {
  trigger_kind?: unknown;
  pre_approved?: unknown;
  sources?: unknown;
  delivery_targets?: unknown;
}): void {
  if (input.trigger_kind !== 'schedule') {
    refuse('agent_rule_schedule_only', 'Bot yalnız zamanlanmış (schedule) iş kurabilir');
  }
  const filled = (value: unknown) =>
    value !== undefined && value !== null && !(Array.isArray(value) && value.length === 0);
  if (filled(input.pre_approved)) {
    refuse('agent_rule_pre_approved', 'Bot bir işe önceden izin veremez (pre_approved boş olmalı)');
  }
  if (filled(input.sources)) {
    refuse('agent_rule_sources', 'Botun kurduğu işte kaynak (sources) olamaz');
  }
  if (filled(input.delivery_targets)) {
    refuse('agent_rule_delivery_targets', 'Botun kurduğu işte teslim hedefi (delivery_targets) olamaz');
  }
}
