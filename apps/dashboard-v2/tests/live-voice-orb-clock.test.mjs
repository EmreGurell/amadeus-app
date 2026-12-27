import assert from "node:assert/strict";
import test from "node:test";
import {
  advanceOrbClock,
  createOrbClock,
  pauseOrbClock,
  voiceOrbSpeedMultiplier,
} from "../src/lib/live-voice-orb-clock.mjs";

test("silence keeps the orb moving slowly and louder audio speeds it up", () => {
  const silenceSpeed = voiceOrbSpeedMultiplier(0);
  assert.ok(silenceSpeed > 0);
  assert.ok(voiceOrbSpeedMultiplier(0.8) > silenceSpeed);
  assert.equal(voiceOrbSpeedMultiplier(0), voiceOrbSpeedMultiplier(-1));
  assert.equal(voiceOrbSpeedMultiplier(1), voiceOrbSpeedMultiplier(2));
});

test("audio levels are smoothed before they change the orb speed", () => {
  const first = advanceOrbClock(createOrbClock(), 1000, 1, 1);
  const next = advanceOrbClock(first, 1060, 1, 1);

  assert.ok(next.smoothedLevel > 0);
  assert.ok(next.smoothedLevel < 1);
  assert.ok(next.elapsedSeconds > first.elapsedSeconds);
});

test("switching from listening to composing preserves the accumulated clock", () => {
  const listening = advanceOrbClock(createOrbClock(), 1000, 0, 1);
  const pausedForModeChange = pauseOrbClock(listening);

  assert.equal(pausedForModeChange.elapsedSeconds, listening.elapsedSeconds);

  const composingStart = advanceOrbClock(pausedForModeChange, 2000, 0.8, 0.85);
  const composingFrame = advanceOrbClock(composingStart, 2060, 0.8, 0.85);

  assert.equal(composingStart.elapsedSeconds, listening.elapsedSeconds);
  assert.ok(composingFrame.elapsedSeconds > composingStart.elapsedSeconds);
});
