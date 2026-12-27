const MIN_SPEED_MULTIPLIER = 0.16;
const MAX_SPEED_MULTIPLIER = 2.4;
const SPEED_CURVE_STEEPNESS = 3.5;
const LEVEL_SMOOTHING_SECONDS = 0.18;
const MAX_FRAME_DELTA_SECONDS = 0.1;

/** @typedef {{ elapsedSeconds: number, smoothedLevel: number, lastTimestampMs: number | null }} OrbClock */

/** @returns {OrbClock} */
export function createOrbClock() {
  return { elapsedSeconds: 0, smoothedLevel: 0, lastTimestampMs: null };
}

export function voiceOrbSpeedMultiplier(level) {
  const normalized = Number.isFinite(level) ? Math.min(1, Math.max(0, level)) : 0;
  const curve = (1 - Math.exp(-SPEED_CURVE_STEEPNESS * normalized))
    / (1 - Math.exp(-SPEED_CURVE_STEEPNESS));
  return MIN_SPEED_MULTIPLIER + (MAX_SPEED_MULTIPLIER - MIN_SPEED_MULTIPLIER) * curve;
}

/** @param {OrbClock} clock @param {number} timestampMs @param {number} targetLevel @param {number} baseSpeed */
export function advanceOrbClock(clock, timestampMs, targetLevel, baseSpeed) {
  const deltaSeconds = clock.lastTimestampMs === null ? 0 : Math.min(
    MAX_FRAME_DELTA_SECONDS,
    Math.max(0, (timestampMs - clock.lastTimestampMs) / 1000),
  );
  const normalizedLevel = Number.isFinite(targetLevel) ? Math.min(1, Math.max(0, targetLevel)) : 0;
  const smoothing = 1 - Math.exp(-deltaSeconds / LEVEL_SMOOTHING_SECONDS);
  const smoothedLevel = clock.smoothedLevel + (normalizedLevel - clock.smoothedLevel) * smoothing;

  return {
    elapsedSeconds: clock.elapsedSeconds
      + deltaSeconds * baseSpeed * voiceOrbSpeedMultiplier(smoothedLevel),
    smoothedLevel,
    lastTimestampMs: timestampMs,
  };
}

/** @param {OrbClock} clock */
export function pauseOrbClock(clock) {
  return { ...clock, lastTimestampMs: null };
}
