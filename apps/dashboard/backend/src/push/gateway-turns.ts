import { realScheduler, type FetchLike, type Scheduler } from './push.types';

// PUSH-2: reading the gateway's GET /v1/chat/turns (PUSH-1 contract). Only
// the fields the decision needs are kept; nothing else from an entry is
// carried forward, so no gateway text can reach a notification.

export interface ListedTurn {
  turnId: string;
  running: boolean;
  conversationId?: string;
  // undefined: the gateway predates PUSH-1 (or sent garbage) - unknown.
  watchers?: number;
  count: number;
  // ms since epoch of the oldest open request; undefined when missing/invalid.
  since?: number;
  // Open approval ids, oldest first. Empty when missing or not trustworthy.
  ids: string[];
  // The turn's last NotifyUser notice: id and time only (the text never
  // leaves the gateway). `at` is undefined when missing / not RFC3339.
  lastNotice?: { id: string; at?: number };
}

export type TurnsReadResult =
  | { ok: true; turns: ListedTurn[] }
  | {
      ok: false;
      reason:
        | 'network'
        | 'timeout'
        | 'http'
        | 'too_large'
        | 'invalid_json'
        | 'invalid_shape';
    };

// A turn list longer than this is not plausible for one person's gateway;
// the rest is ignored rather than processed.
export const MAX_LISTED_TURNS = 500;
const MAX_IDS = 64;
const SAFE_ID = /^[A-Za-z0-9_.:-]{1,128}$/;
// RFC3339 as the gateway writes it (UTC 'Z', up to nanoseconds). JS Date
// handles milliseconds, so the fraction is cut to three digits.
const RFC3339 =
  /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2}):(\d{2})(?:\.(\d{1,9}))?(?:(Z)|([+-])(\d{2}):(\d{2}))$/;

function daysInMonth(year: number, month: number): number {
  if (month === 2) {
    const leap = year % 4 === 0 && (year % 100 !== 0 || year % 400 === 0);
    return leap ? 29 : 28;
  }
  return [4, 6, 9, 11].includes(month) ? 30 : 31;
}

// Every component is checked against the calendar first: Date.parse would
// quietly roll '2026-02-30' into March, which is not what the gateway meant.
// An impossible date is treated like a missing `since` (the turn is not
// notified), the same as any other value that is not RFC3339. Leap seconds
// (:60) are rejected; Go's RFC3339 writer never produces them.
export function parseRfc3339(value: unknown): number | undefined {
  if (typeof value !== 'string') return undefined;
  const match = RFC3339.exec(value);
  if (!match) return undefined;
  const [year, month, day, hour, minute, second] = match
    .slice(1, 7)
    .map(Number);
  if (month < 1 || month > 12) return undefined;
  if (day < 1 || day > daysInMonth(year, month)) return undefined;
  if (hour > 23 || minute > 59 || second > 59) return undefined;
  let offsetMinutes = 0;
  if (!match[8]) {
    const offsetHour = Number(match[10]);
    const offsetMinute = Number(match[11]);
    if (offsetHour > 23 || offsetMinute > 59) return undefined;
    offsetMinutes =
      (match[9] === '-' ? -1 : 1) * (offsetHour * 60 + offsetMinute);
  }
  const millis = match[7] ? Number(match[7].slice(0, 3).padEnd(3, '0')) : 0;
  const date = new Date(0);
  // setUTCFullYear, not Date.UTC: years 0..99 must not become 19xx.
  date.setUTCFullYear(year, month - 1, day);
  date.setUTCHours(hour, minute, second, millis);
  const ms = date.getTime() - offsetMinutes * 60_000;
  return Number.isFinite(ms) ? ms : undefined;
}

function parseIds(value: unknown): string[] {
  if (!Array.isArray(value) || value.length > MAX_IDS) return [];
  // One bad id makes the order untrustworthy: drop all, skip the turn.
  return value.every((id) => typeof id === 'string' && SAFE_ID.test(id))
    ? (value as string[])
    : [];
}

function parseTurn(raw: unknown): ListedTurn | undefined {
  if (typeof raw !== 'object' || raw === null || Array.isArray(raw)) {
    return undefined;
  }
  const entry = raw as Record<string, unknown>;
  if (typeof entry.turn_id !== 'string' || !SAFE_ID.test(entry.turn_id)) {
    return undefined;
  }
  const awaiting =
    typeof entry.awaiting_approval === 'object' &&
    entry.awaiting_approval !== null
      ? (entry.awaiting_approval as Record<string, unknown>)
      : {};
  const count =
    typeof awaiting.count === 'number' && Number.isInteger(awaiting.count)
      ? awaiting.count
      : 0;
  const watchers =
    typeof entry.watchers === 'number' &&
    Number.isInteger(entry.watchers) &&
    entry.watchers >= 0
      ? entry.watchers
      : undefined;
  const notice =
    typeof entry.last_notice === 'object' &&
    entry.last_notice !== null &&
    !Array.isArray(entry.last_notice)
      ? (entry.last_notice as Record<string, unknown>)
      : undefined;
  const lastNotice =
    notice && typeof notice.id === 'string' && SAFE_ID.test(notice.id)
      ? { id: notice.id, at: parseRfc3339(notice.at) }
      : undefined;
  return {
    turnId: entry.turn_id,
    lastNotice,
    running: entry.state === 'running',
    conversationId:
      typeof entry.conversation_id === 'string' && entry.conversation_id
        ? entry.conversation_id
        : undefined,
    watchers,
    count,
    since: parseRfc3339(awaiting.since),
    ids: parseIds(awaiting.ids),
  };
}

// A turn_id appears at most once in the result: the first VALID entry for
// an id wins and later entries with the same id are dropped. (A malformed
// first entry does not claim the id.) The gateway keys turns by id, so a
// repeat is a gateway bug; keeping one deterministic copy means one turn
// can never yield two notifications in one poll.
export function parseTurns(json: unknown): ListedTurn[] | undefined {
  if (!Array.isArray(json)) return undefined;
  const turns: ListedTurn[] = [];
  const seen = new Set<string>();
  for (const raw of json.slice(0, MAX_LISTED_TURNS)) {
    const turn = parseTurn(raw);
    if (!turn || seen.has(turn.turnId)) continue;
    seen.add(turn.turnId);
    turns.push(turn);
  }
  return turns;
}

async function readBounded(
  response: Response,
  maxBytes: number,
): Promise<string | undefined> {
  const declared = Number(response.headers.get('content-length') ?? NaN);
  if (Number.isFinite(declared) && declared > maxBytes) {
    await response.body?.cancel().catch(() => undefined);
    return undefined;
  }
  if (!response.body) return '';
  const reader = response.body.getReader();
  const chunks: Uint8Array[] = [];
  let total = 0;
  for (;;) {
    const { done, value } = await reader.read();
    if (done) break;
    total += value.byteLength;
    if (total > maxBytes) {
      await reader.cancel().catch(() => undefined);
      return undefined;
    }
    chunks.push(value);
  }
  return Buffer.concat(chunks).toString('utf8');
}

export async function readGatewayTurns(
  fetchImpl: FetchLike,
  url: string,
  headers: Record<string, string>,
  options: { maxBytes: number; timeoutMs: number; scheduler?: Scheduler },
): Promise<TurnsReadResult> {
  // The timeout covers the request AND the body read. It runs on the
  // injected scheduler (not AbortSignal.timeout) so tests can fire it.
  const scheduler = options.scheduler ?? realScheduler;
  const controller = new AbortController();
  const timer = scheduler.schedule(() => controller.abort(), options.timeoutMs);
  const failed = (): TurnsReadResult => ({
    ok: false,
    reason: controller.signal.aborted ? 'timeout' : 'network',
  });
  let text: string | undefined;
  try {
    let response: Response;
    try {
      response = await fetchImpl(url, {
        method: 'GET',
        headers: { Accept: 'application/json', ...headers },
        signal: controller.signal,
      });
    } catch {
      return failed();
    }
    if (!response.ok) {
      await response.body?.cancel().catch(() => undefined);
      return { ok: false, reason: 'http' };
    }
    try {
      text = await readBounded(response, options.maxBytes);
    } catch {
      return failed();
    }
  } finally {
    scheduler.cancel(timer);
  }
  if (text === undefined) return { ok: false, reason: 'too_large' };
  let json: unknown;
  try {
    json = JSON.parse(text);
  } catch {
    return { ok: false, reason: 'invalid_json' };
  }
  const turns = parseTurns(json);
  return turns ? { ok: true, turns } : { ok: false, reason: 'invalid_shape' };
}
