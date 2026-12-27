// PUSH-2 settings. Everything is read once at start; out-of-range values are
// clamped, unparseable ones fall back to the default.

export interface PushConfig {
  // AMADEUS_PUSH_APPROVALS on. A configured Telegram channel also turns
  // approvals on unless approvalsOff (AMADEUS_PUSH_APPROVALS=0).
  enabled: boolean;
  approvalsOff: boolean;
  // Same pair for agent notices (AMADEUS_PUSH_NOTICES).
  noticesEnabled: boolean;
  noticesOff: boolean;
  // A notice must have been unseen this long (nobody watching) before it
  // buzzes the phone.
  noticeDelayMs: number;
  // A notice older than this is not news any more (also bounds the repeat
  // after a backend restart, which forgets what it sent).
  noticeMaxAgeMs: number;
  pollIntervalMs: number;
  unwatchedMs: number;
  watchedMs: number;
  // Between two DELIVERED notifications for the same turn.
  turnMinGapMs: number;
  // Delivered notifications one turn may cause while it is remembered (see
  // forgetAfterMs; a turn absent longer than that starts over).
  turnMaxNotifications: number;
  // Send attempts (approvals, not devices) per poll, delivered or not.
  pollMaxNotifications: number;
  // Delivered notifications per sliding window, across all turns. What does
  // not fit waits for a later poll, oldest first. Failures never count here.
  windowMaxNotifications: number;
  windowMs: number;
  // A failed send is retried per approval: at most approvalMaxAttempts
  // tries, waiting approvalRetryDelaysMs[n - 1] after the n-th failure.
  approvalMaxAttempts: number;
  approvalRetryDelaysMs: readonly number[];
  // Failed attempts per sliding window (separate counter). Past it, at most
  // one attempt per failureProbeMs until a delivery clears the counter.
  windowMaxFailures: number;
  failureProbeMs: number;
  // How long a turn / approval id that left the list is still remembered
  // (notified ids, attempts, first sighting). The policy uses at least
  // turnMinGapMs × turnMaxNotifications.
  forgetAfterMs: number;
  // Consecutive gateway failures back off up to this.
  maxBackoffMs: number;
  // `since` further back than this is not believed (clock jump, bad data).
  maxSinceAgeMs: number;
  // `since` ahead of the backend clock by more than this is not believed.
  futureToleranceMs: number;
  // The gateway answer is read up to this many bytes.
  maxResponseBytes: number;
  requestTimeoutMs: number;
}

const SECOND = 1000;
const MINUTE = 60 * SECOND;

export const PUSH_DEFAULTS: PushConfig = {
  enabled: false,
  approvalsOff: false,
  noticesEnabled: false,
  noticesOff: false,
  noticeDelayMs: 20 * SECOND,
  noticeMaxAgeMs: 60 * MINUTE,
  pollIntervalMs: 15 * SECOND,
  unwatchedMs: 60 * SECOND,
  watchedMs: 300 * SECOND,
  turnMinGapMs: 5 * MINUTE,
  turnMaxNotifications: 3,
  // One person, one phone: three buzzes in one poll is already a burst, and
  // twenty in an hour is well past what anyone reads one by one; past that
  // the app itself is the better view. Not env-tunable on purpose.
  pollMaxNotifications: 3,
  windowMaxNotifications: 20,
  windowMs: 60 * MINUTE,
  // An approval notice is only worth something while the approval is fresh:
  // three tries over about six minutes covers a short APNs or network blip;
  // a longer outage is the failure throttle's business, not this approval's.
  approvalMaxAttempts: 3,
  approvalRetryDelaysMs: [1 * MINUTE, 5 * MINUTE],
  // Ten failures in an hour means the sender is broken, not unlucky; then one
  // probe a minute is enough to notice it is back (at most a minute late)
  // without hammering the provider.
  windowMaxFailures: 10,
  failureProbeMs: 1 * MINUTE,
  forgetAfterMs: 30 * MINUTE,
  maxBackoffMs: 5 * MINUTE,
  maxSinceAgeMs: 7 * 24 * 60 * MINUTE,
  futureToleranceMs: 5 * SECOND,
  maxResponseBytes: 512 * 1024,
  requestTimeoutMs: 10 * SECOND,
};

function seconds(
  raw: string | undefined,
  fallbackMs: number,
  minSec: number,
  maxSec: number,
): number {
  if (raw === undefined || raw.trim() === '') return fallbackMs;
  const value = Number(raw);
  if (!Number.isFinite(value)) return fallbackMs;
  return Math.round(Math.min(maxSec, Math.max(minSec, value)) * SECOND);
}

const ON = ['1', 'true', 'on', 'yes'];
const OFF = ['0', 'false', 'off', 'no'];

function flagOf(raw: string | undefined): { on: boolean; off: boolean } {
  const flag = (raw ?? '').trim().toLowerCase();
  return { on: ON.includes(flag), off: OFF.includes(flag) };
}

export function pushConfigFromEnv(env: NodeJS.ProcessEnv): PushConfig {
  const approvals = flagOf(env.AMADEUS_PUSH_APPROVALS);
  const notices = flagOf(env.AMADEUS_PUSH_NOTICES);
  const unwatchedMs = seconds(
    env.AMADEUS_PUSH_UNWATCHED_SEC,
    PUSH_DEFAULTS.unwatchedMs,
    15,
    3600,
  );
  const watchedMs = seconds(
    env.AMADEUS_PUSH_WATCHED_SEC,
    PUSH_DEFAULTS.watchedMs,
    60,
    24 * 3600,
  );
  return {
    ...PUSH_DEFAULTS,
    enabled: approvals.on,
    approvalsOff: approvals.off,
    noticesEnabled: notices.on,
    noticesOff: notices.off,
    noticeDelayMs: seconds(
      env.AMADEUS_PUSH_NOTICE_DELAY_SEC,
      PUSH_DEFAULTS.noticeDelayMs,
      0,
      3600,
    ),
    pollIntervalMs: seconds(
      env.AMADEUS_PUSH_POLL_SEC,
      PUSH_DEFAULTS.pollIntervalMs,
      5,
      300,
    ),
    unwatchedMs,
    // Someone watching never makes the wait shorter.
    watchedMs: Math.max(watchedMs, unwatchedMs),
  };
}
