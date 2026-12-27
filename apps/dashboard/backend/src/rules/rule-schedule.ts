export const MIN_INTERVAL_MINUTES = 5;

export const WEEKDAYS = [
  'sun',
  'mon',
  'tue',
  'wed',
  'thu',
  'fri',
  'sat',
] as const;

export type Weekday = (typeof WEEKDAYS)[number];

export type ScheduleTriggerConfig =
  | { type: 'interval'; every_minutes: number }
  | { type: 'daily'; at: string }
  | { type: 'weekly'; days: Weekday[]; at: string }
  | { type: 'once'; at: string };

export const EMAIL_RECEIVED_EVENT = 'email.received';
export const EMAIL_UNREAD_STATUS = 'email.unread';

export type EmailEventFilters = {
  sender?: string;
  subject_contains?: string;
};

export type EmailMessage = {
  sender: string;
  subject: string;
};

export type EventTriggerConfig = {
  type: 'event';
  name: string;
  source_skill_id?: string;
  filters?: EmailEventFilters;
};

export type StatusTriggerConfig = {
  type: 'status';
  name: typeof EMAIL_UNREAD_STATUS;
  source_skill_id: string;
  every_minutes: number;
  remind_while_true: boolean;
  filters?: EmailEventFilters;
};

export type SourcedEventTriggerConfig = EventTriggerConfig & {
  name: typeof EMAIL_RECEIVED_EVENT;
  source_skill_id: string;
};

export type TriggerConfig =
  | ScheduleTriggerConfig
  | EventTriggerConfig
  | StatusTriggerConfig;

export function isSourcedEventTrigger(
  config: TriggerConfig,
): config is SourcedEventTriggerConfig {
  return (
    config.type === 'event' &&
    typeof config.source_skill_id === 'string' &&
    config.source_skill_id.length > 0
  );
}

export function isStatusTrigger(
  config: unknown,
): config is StatusTriggerConfig {
  return (
    typeof config === 'object' &&
    config !== null &&
    !Array.isArray(config) &&
    (config as { type?: unknown }).type === 'status'
  );
}

export function emailMessageMatches(
  filters: EmailEventFilters | undefined,
  message: EmailMessage,
): boolean {
  if (!filters) return true;
  if (
    filters.sender &&
    filters.sender.trim().toLowerCase() !== message.sender.trim().toLowerCase()
  ) {
    return false;
  }
  if (
    filters.subject_contains &&
    !message.subject
      .trim()
      .toLowerCase()
      .includes(filters.subject_contains.trim().toLowerCase())
  ) {
    return false;
  }
  return true;
}

interface LocalDateTime {
  year: number;
  month: number;
  day: number;
  hour: number;
  minute: number;
}

const formatterCache = new Map<string, Intl.DateTimeFormat>();

function formatter(timezone: string): Intl.DateTimeFormat {
  let value = formatterCache.get(timezone);
  if (!value) {
    value = new Intl.DateTimeFormat('en-CA', {
      timeZone: timezone,
      year: 'numeric',
      month: '2-digit',
      day: '2-digit',
      hour: '2-digit',
      minute: '2-digit',
      hourCycle: 'h23',
    });
    formatterCache.set(timezone, value);
  }
  return value;
}

export function isValidTimezone(timezone: string): boolean {
  try {
    formatter(timezone).format(new Date());
    return true;
  } catch {
    formatterCache.delete(timezone);
    return false;
  }
}

function localParts(instant: Date, timezone: string): LocalDateTime {
  const values = Object.fromEntries(
    formatter(timezone)
      .formatToParts(instant)
      .filter((part) => part.type !== 'literal')
      .map((part) => [part.type, Number(part.value)]),
  );
  return {
    year: values.year,
    month: values.month,
    day: values.day,
    hour: values.hour,
    minute: values.minute,
  };
}

function shiftLocalDate(
  date: Pick<LocalDateTime, 'year' | 'month' | 'day'>,
  days: number,
): Pick<LocalDateTime, 'year' | 'month' | 'day'> {
  const shifted = new Date(
    Date.UTC(date.year, date.month - 1, date.day + days),
  );
  return {
    year: shifted.getUTCFullYear(),
    month: shifted.getUTCMonth() + 1,
    day: shifted.getUTCDate(),
  };
}

function sameLocalDate(a: LocalDateTime, b: LocalDateTime): boolean {
  return a.year === b.year && a.month === b.month && a.day === b.day;
}

function resolveLocalTime(target: LocalDateTime, timezone: string): Date {
  // DST policy: a nonexistent wall time moves to that date's next valid
  // minute; an ambiguous repeated wall time resolves to its first instant.
  // Recomputing strictly after that first instant therefore fires it once.
  const roughUtc = Date.UTC(
    target.year,
    target.month - 1,
    target.day,
    target.hour,
    target.minute,
  );
  const scanStart = roughUtc - 18 * 60 * 60_000;
  const scanEnd = roughUtc + 18 * 60 * 60_000;
  let exact: number | undefined;
  let nextValid: { instant: number; localMinute: number } | undefined;
  const targetMinute = target.hour * 60 + target.minute;

  for (let instant = scanStart; instant <= scanEnd; instant += 60_000) {
    const local = localParts(new Date(instant), timezone);
    if (!sameLocalDate(local, target)) continue;
    const localMinute = local.hour * 60 + local.minute;
    if (localMinute === targetMinute) {
      exact = exact === undefined ? instant : Math.min(exact, instant);
      continue;
    }
    if (
      localMinute > targetMinute &&
      (!nextValid ||
        localMinute < nextValid.localMinute ||
        (localMinute === nextValid.localMinute && instant < nextValid.instant))
    ) {
      nextValid = { instant, localMinute };
    }
  }

  if (exact !== undefined) return new Date(exact);
  if (nextValid) return new Date(nextValid.instant);
  throw new Error(`Yerel tarih/saat çözülemedi: ${timezone}`);
}

function parseClock(at: string): { hour: number; minute: number } {
  const [hour, minute] = at.split(':').map(Number);
  return { hour, minute };
}

function localWeekday(
  date: Pick<LocalDateTime, 'year' | 'month' | 'day'>,
): Weekday {
  return WEEKDAYS[
    new Date(Date.UTC(date.year, date.month - 1, date.day)).getUTCDay()
  ];
}

function nextWallClockRun(
  config: Exclude<ScheduleTriggerConfig, { type: 'interval' | 'once' }>,
  timezone: string,
  after: Date,
): Date {
  const current = localParts(after, timezone);
  const clock = parseClock(config.at);

  for (let offset = 0; offset <= 14; offset += 1) {
    const date = shiftLocalDate(current, offset);
    if (config.type === 'weekly' && !config.days.includes(localWeekday(date))) {
      continue;
    }
    const candidate = resolveLocalTime({ ...date, ...clock }, timezone);
    if (candidate.getTime() > after.getTime()) return candidate;
  }
  throw new Error('Sonraki duvar saati tetiklemesi hesaplanamadı');
}

export function computeNextRunAt(
  config: ScheduleTriggerConfig,
  timezone: string,
  after: Date,
  preservePastOnce = false,
): Date | null {
  if (config.type === 'interval') {
    return new Date(after.getTime() + config.every_minutes * 60_000);
  }
  if (config.type === 'once') {
    const instant = new Date(config.at);
    return preservePastOnce || instant.getTime() > after.getTime()
      ? instant
      : null;
  }
  return nextWallClockRun(config, timezone, after);
}

export function computeNextRunAfterDue(
  config: ScheduleTriggerConfig,
  timezone: string,
  scheduledFor: Date,
  now: Date,
): Date | null {
  if (config.type === 'once') return null;
  if (config.type !== 'interval') {
    return computeNextRunAt(config, timezone, now);
  }

  const intervalMs = config.every_minutes * 60_000;
  const elapsed = Math.max(0, now.getTime() - scheduledFor.getTime());
  const intervals = Math.floor(elapsed / intervalMs) + 1;
  return new Date(scheduledFor.getTime() + intervals * intervalMs);
}
