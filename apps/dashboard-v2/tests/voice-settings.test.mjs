import assert from "node:assert/strict";
import test from "node:test";
import {
  canStartVoicePreview,
  SPEECH_RATES,
  defaultVoiceSettings,
  languagesOf,
  normalizeVoiceSettings,
  resolveVoice,
  setAgentOverride,
  speechSegments,
  voiceSettingsEqual,
} from "../src/lib/voice-settings.mjs";

const settings = {
  general: { language: "tr-TR", voiceId: "yelda", rate: 0.5 },
  agents: {
    architect: { language: null, voiceId: null, rate: null },
    reviewer: { language: "en-US", voiceId: "samantha", rate: 0.4 },
    "removed-agent": { language: "en-GB", voiceId: "legacy.voice", rate: null },
  },
};

test("agent overrides resolve ahead of the general voice and inherited agents keep it", () => {
  assert.deepEqual(resolveVoice(settings, "architect"), settings.general);
  assert.deepEqual(resolveVoice(settings, "reviewer"), {
    language: "en-US", voiceId: "samantha", rate: 0.4,
  });
  assert.deepEqual(resolveVoice(settings, null), settings.general);
});

test("language choices only include unique installed voice languages", () => {
  assert.deepEqual(languagesOf([
    { id: "tr-1", name: "Yelda", language: "tr-TR" },
    { id: "en-1", name: "Samantha", language: "en-US" },
    { id: "tr-2", name: "Seda", language: "tr-TR" },
  ]), ["en-US", "tr-TR"]);
});

test("speech speed choices match the settings labels and supported rate values", () => {
  assert.deepEqual(SPEECH_RATES, [
    { value: 0.4, label: "Yavaş" },
    { value: 0.5, label: "Normal" },
    { value: 0.58, label: "Hızlı" },
  ]);
});

test("preview buttons are unavailable while live voice is active", () => {
  assert.equal(canStartVoicePreview(true, false), true);
  assert.equal(canStartVoicePreview(true, true), false);
  assert.equal(canStartVoicePreview(false, false), false);
});

test("save document matches the backend shape and keeps removed agent ids", () => {
  const changed = setAgentOverride(settings, "architect", {
    language: "tr-TR", voiceId: "yelda", rate: null,
  });
  const document = normalizeVoiceSettings(changed);

  assert.deepEqual(document, {
    general: { language: "tr-TR", voiceId: "yelda", rate: 0.5 },
    agents: {
      architect: { language: "tr-TR", voiceId: "yelda", rate: null },
      reviewer: { language: "en-US", voiceId: "samantha", rate: 0.4 },
      "removed-agent": { language: "en-GB", voiceId: "legacy.voice", rate: null },
    },
  });
  assert.equal(voiceSettingsEqual(document, changed), true);
  assert.deepEqual(normalizeVoiceSettings(defaultVoiceSettings()), defaultVoiceSettings());
});

test("Turkish preview uses the English system voice for technical terms", () => {
  const segments = speechSegments("Bu branch'te failover için regression test yaz.", settings.general);
  assert.equal(segments.filter((segment) => segment.language === "en-US").length, 3);
  assert.equal(segments[0].language, "tr-TR");
});
