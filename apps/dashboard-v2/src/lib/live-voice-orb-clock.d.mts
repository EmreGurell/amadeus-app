export interface OrbClock {
  elapsedSeconds: number;
  smoothedLevel: number;
  lastTimestampMs: number | null;
}

export function createOrbClock(): OrbClock;
export function voiceOrbSpeedMultiplier(level: number): number;
export function advanceOrbClock(
  clock: OrbClock,
  timestampMs: number,
  targetLevel: number,
  baseSpeed: number,
): OrbClock;
export function pauseOrbClock(clock: OrbClock): OrbClock;
