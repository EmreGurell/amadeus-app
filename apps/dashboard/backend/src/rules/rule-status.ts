import { BadRequestException } from '@nestjs/common';
import {
  EMAIL_UNREAD_STATUS,
  emailMessageMatches,
  type EmailMessage,
  type StatusTriggerConfig,
} from './rule-schedule';

export const MAX_UNREAD_MESSAGES = 100;

export type UnreadSnapshot = {
  messages: EmailMessage[];
};

export type RuleStatusState = {
  condition_true: boolean;
  last_checked_at: string;
  last_fired_at: string | null;
  last_item_keys: string[];
};

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

function parseUnreadMessage(value: unknown, index: number): EmailMessage {
  if (!isRecord(value)) {
    throw new BadRequestException(`messages[${index}] nesne olmalı`);
  }
  if (typeof value.sender !== 'string' || value.sender.trim().length === 0) {
    throw new BadRequestException(`messages[${index}].sender boş olamaz`);
  }
  if (typeof value.subject !== 'string') {
    throw new BadRequestException(`messages[${index}].subject metni taşımalı`);
  }
  return { sender: value.sender.trim(), subject: value.subject.trim() };
}

export function parseUnreadSnapshot(payload: unknown): UnreadSnapshot {
  if (!isRecord(payload)) {
    throw new BadRequestException('payload JSON nesnesi olmalı');
  }
  if (!Array.isArray(payload.messages)) {
    throw new BadRequestException('payload.messages dizi olmalı');
  }
  if (payload.messages.length > MAX_UNREAD_MESSAGES) {
    throw new BadRequestException(
      `payload.messages en fazla ${MAX_UNREAD_MESSAGES} öğe olabilir`,
    );
  }
  return { messages: payload.messages.map(parseUnreadMessage) };
}

export function matchingUnreadMessages(
  config: StatusTriggerConfig,
  snapshot: UnreadSnapshot,
): EmailMessage[] {
  return snapshot.messages.filter((message) =>
    emailMessageMatches(config.filters, message),
  );
}

export function statusTriggerMatches(
  config: unknown,
  sourceSkillId: string,
  name: string,
): config is StatusTriggerConfig {
  if (!isRecord(config) || config.type !== 'status') return false;
  if (config.name !== EMAIL_UNREAD_STATUS || name !== EMAIL_UNREAD_STATUS) {
    return false;
  }
  return config.source_skill_id === sourceSkillId;
}

function withinCooldown(
  lastFiredAt: string | null | undefined,
  now: Date,
  everyMinutes: number,
): boolean {
  if (!lastFiredAt) return false;
  const last = Date.parse(lastFiredAt);
  if (Number.isNaN(last)) return false;
  return now.getTime() - last < everyMinutes * 60_000;
}

export function shouldRemind(input: {
  conditionTrue: boolean;
  previous: RuleStatusState | null;
  now: Date;
  everyMinutes: number;
  remindWhileTrue: boolean;
}): boolean {
  if (!input.conditionTrue) return false;
  // Rising edge (false/null → true) is not an interval reminder.
  if (!input.previous?.condition_true) return true;
  if (!input.remindWhileTrue) return false;
  return !withinCooldown(
    input.previous.last_fired_at,
    input.now,
    input.everyMinutes,
  );
}

export function nextStatusState(
  previous: RuleStatusState | null,
  conditionTrue: boolean,
  fired: boolean,
  now: Date,
  attemptedFire = false,
  itemKeys: string[] = [],
): RuleStatusState {
  const previousKeys = previous?.last_item_keys ?? [];
  if (!conditionTrue) {
    return {
      condition_true: false,
      last_checked_at: now.toISOString(),
      last_fired_at: previous?.last_fired_at ?? null,
      last_item_keys: [],
    };
  }
  if (attemptedFire && !fired) {
    return {
      condition_true: previous?.condition_true ?? false,
      last_checked_at: now.toISOString(),
      last_fired_at: previous?.last_fired_at ?? null,
      last_item_keys: previousKeys,
    };
  }
  return {
    condition_true: true,
    last_checked_at: now.toISOString(),
    last_fired_at: fired
      ? now.toISOString()
      : (previous?.last_fired_at ?? null),
    last_item_keys: fired ? itemKeys : previousKeys,
  };
}

export function publicUnreadPayload(messages: EmailMessage[]): {
  matching_count: number;
  messages: EmailMessage[];
} {
  return { matching_count: messages.length, messages };
}
