import { BadRequestException } from '@nestjs/common';
import {
  EMAIL_RECEIVED_EVENT,
  EMAIL_UNREAD_STATUS,
  isValidTimezone,
  MIN_INTERVAL_MINUTES,
  type EmailEventFilters,
  type EventTriggerConfig,
  type ScheduleTriggerConfig,
  type StatusTriggerConfig,
  type TriggerConfig,
  WEEKDAYS,
  type Weekday,
} from './rule-schedule';

export type TriggerKind = 'schedule' | 'event' | 'status';

function badConfig(message: string): never {
  throw new BadRequestException(`Geçersiz trigger_config: ${message}`);
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

function assertOnlyKeys(
  value: Record<string, unknown>,
  keys: readonly string[],
): void {
  const unexpected = Object.keys(value).find((key) => !keys.includes(key));
  if (unexpected) badConfig(`beklenmeyen alan: ${unexpected}`);
}

function assertClock(value: unknown): asserts value is string {
  if (typeof value !== 'string' || !/^(?:[01]\d|2[0-3]):[0-5]\d$/.test(value)) {
    badConfig('at HH:MM biçiminde olmalı');
  }
}

function parseSchedule(value: Record<string, unknown>): ScheduleTriggerConfig {
  if (value.type === 'interval') {
    assertOnlyKeys(value, ['type', 'every_minutes']);
    if (
      !Number.isSafeInteger(value.every_minutes) ||
      (value.every_minutes as number) < MIN_INTERVAL_MINUTES
    ) {
      badConfig(`every_minutes en az ${MIN_INTERVAL_MINUTES} olmalı`);
    }
    return { type: 'interval', every_minutes: value.every_minutes as number };
  }
  if (value.type === 'daily') {
    assertOnlyKeys(value, ['type', 'at']);
    assertClock(value.at);
    return { type: 'daily', at: value.at };
  }
  if (value.type === 'weekly') {
    assertOnlyKeys(value, ['type', 'days', 'at']);
    assertClock(value.at);
    if (
      !Array.isArray(value.days) ||
      value.days.length === 0 ||
      value.days.some(
        (day) =>
          typeof day !== 'string' ||
          !(WEEKDAYS as readonly string[]).includes(day),
      ) ||
      new Set(value.days).size !== value.days.length
    ) {
      badConfig('days benzersiz geçerli günlerden oluşmalı');
    }
    return { type: 'weekly', days: value.days as Weekday[], at: value.at };
  }
  if (value.type === 'once') {
    assertOnlyKeys(value, ['type', 'at']);
    if (
      typeof value.at !== 'string' ||
      !/(?:Z|[+-]\d{2}:\d{2})$/.test(value.at) ||
      Number.isNaN(Date.parse(value.at))
    ) {
      badConfig('once.at saat dilimi/offset içeren ISO 8601 olmalı');
    }
    return { type: 'once', at: value.at };
  }
  badConfig('schedule türü interval, daily, weekly veya once olmalı');
}

function parseEvent(value: Record<string, unknown>): EventTriggerConfig {
  if ('source_skill_id' in value || 'filters' in value) {
    return parseSourcedEvent(value);
  }
  assertOnlyKeys(value, ['type', 'name']);
  if (
    value.type !== 'event' ||
    typeof value.name !== 'string' ||
    value.name.trim().length === 0
  ) {
    badConfig('event için type=event ve boş olmayan name gerekli');
  }
  return { type: 'event', name: value.name.trim() };
}

function parseSourcedEvent(value: Record<string, unknown>): EventTriggerConfig {
  assertOnlyKeys(value, ['type', 'name', 'source_skill_id', 'filters']);
  if (value.type !== 'event') {
    badConfig('event için type=event ve boş olmayan name gerekli');
  }
  if (value.name !== EMAIL_RECEIVED_EVENT) {
    badConfig('desteklenmeyen kaynak olayı');
  }
  if (
    typeof value.source_skill_id !== 'string' ||
    value.source_skill_id.trim().length === 0
  ) {
    badConfig('source_skill_id boş olamaz');
  }
  const filters = parseEmailFilters(value.filters);
  return {
    type: 'event',
    name: EMAIL_RECEIVED_EVENT,
    source_skill_id: value.source_skill_id.trim(),
    ...(filters ? { filters } : {}),
  };
}

function parseEmailFilters(value: unknown): EmailEventFilters | undefined {
  if (value === undefined) return undefined;
  if (!isRecord(value)) badConfig('filters nesne olmalı');
  assertOnlyKeys(value, ['sender', 'subject_contains']);
  const filters: EmailEventFilters = {};
  assignFilter(filters, 'sender', value.sender);
  assignFilter(filters, 'subject_contains', value.subject_contains);
  return Object.keys(filters).length > 0 ? filters : undefined;
}

function assignFilter(
  filters: EmailEventFilters,
  key: keyof EmailEventFilters,
  value: unknown,
): void {
  if (value === undefined) return;
  if (typeof value !== 'string' || value.trim().length === 0) {
    badConfig(`${key} boş olamaz`);
  }
  filters[key] = value.trim();
}

export function parseTriggerConfig(
  kind: TriggerKind,
  value: unknown,
): TriggerConfig {
  if (!isRecord(value)) badConfig('JSON nesnesi olmalı');
  if (kind === 'schedule') return parseSchedule(value);
  if (kind === 'event') return parseEvent(value);
  return parseStatus(value);
}

function parseStatus(value: Record<string, unknown>): StatusTriggerConfig {
  assertOnlyKeys(value, [
    'type',
    'name',
    'source_skill_id',
    'filters',
    'every_minutes',
    'remind_while_true',
  ]);
  if (value.type !== 'status' || value.name !== EMAIL_UNREAD_STATUS) {
    badConfig('status için type=status ve name=email.unread gerekli');
  }
  if (
    typeof value.source_skill_id !== 'string' ||
    value.source_skill_id.trim().length === 0
  ) {
    badConfig('source_skill_id boş olamaz');
  }
  if (
    !Number.isSafeInteger(value.every_minutes) ||
    (value.every_minutes as number) < MIN_INTERVAL_MINUTES
  ) {
    badConfig(`every_minutes en az ${MIN_INTERVAL_MINUTES} olmalı`);
  }
  if (
    value.remind_while_true !== undefined &&
    typeof value.remind_while_true !== 'boolean'
  ) {
    badConfig('remind_while_true boolean olmalı');
  }
  const filters = parseEmailFilters(value.filters);
  return {
    type: 'status',
    name: EMAIL_UNREAD_STATUS,
    source_skill_id: value.source_skill_id.trim(),
    every_minutes: value.every_minutes as number,
    remind_while_true: value.remind_while_true === true,
    ...(filters ? { filters } : {}),
  };
}

export function assertTriggerKind(
  value: unknown,
): asserts value is TriggerKind {
  if (value !== 'schedule' && value !== 'event' && value !== 'status') {
    throw new BadRequestException(
      'trigger_kind schedule, event veya status olmalı',
    );
  }
}

export function assertTimezone(value: unknown): asserts value is string {
  if (
    typeof value !== 'string' ||
    value.trim().length === 0 ||
    !isValidTimezone(value)
  ) {
    throw new BadRequestException('timezone geçerli bir IANA adı olmalı');
  }
}

export function assertNonEmpty(
  value: unknown,
  field: string,
): asserts value is string {
  if (typeof value !== 'string' || value.trim().length === 0) {
    throw new BadRequestException(`${field} boş olamaz`);
  }
}
