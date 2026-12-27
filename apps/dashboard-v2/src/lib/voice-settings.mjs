import { t } from "@amadeus/chat-core/i18n";
export const SPEECH_RATE_MIN = 0.35;
export const SPEECH_RATE_MAX = 0.6;
export const SPEECH_RATE_DEFAULT = 0.5;
export const MAX_SPOKEN_CHARS = 2000;

export const SPEECH_RATES = [
  { value: 0.4, label: t("Yavaş") },
  { value: SPEECH_RATE_DEFAULT, label: t("Normal") },
  { value: 0.58, label: t("Hızlı") },
];

const SPOKEN_TERMS = ["branch", "failover", "regression"];

export function defaultVoiceSettings() {
  return {
    general: { language: "tr-TR", voiceId: "", rate: SPEECH_RATE_DEFAULT },
    agents: {},
  };
}

export function clampSpeechRate(value) {
  if (!Number.isFinite(value)) return SPEECH_RATE_DEFAULT;
  return Math.min(SPEECH_RATE_MAX, Math.max(SPEECH_RATE_MIN, value));
}

export function normalizeVoiceSettings(input) {
  const body = input && typeof input === "object" ? input : {};
  const rawGeneral = body.general && typeof body.general === "object" ? body.general : {};
  const agents = {};

  if (body.agents && typeof body.agents === "object" && !Array.isArray(body.agents)) {
    for (const [agentId, rawOverride] of Object.entries(body.agents)) {
      if (!rawOverride || typeof rawOverride !== "object" || Array.isArray(rawOverride)) continue;
      agents[agentId] = {
        language: typeof rawOverride.language === "string" ? rawOverride.language : null,
        voiceId: typeof rawOverride.voiceId === "string" ? rawOverride.voiceId : null,
        rate: rawOverride.rate == null ? null : clampSpeechRate(Number(rawOverride.rate)),
      };
    }
  }

  return {
    general: {
      language: typeof rawGeneral.language === "string" ? rawGeneral.language : "tr-TR",
      voiceId: typeof rawGeneral.voiceId === "string" ? rawGeneral.voiceId : "",
      rate: clampSpeechRate(Number(rawGeneral.rate)),
    },
    agents,
  };
}

export function languagesOf(voices) {
  return [...new Set(voices.map((voice) => voice.language))].sort((left, right) => left.localeCompare(right));
}

export function voicesForLanguage(voices, language) {
  return voices.filter((voice) => voice.language === language);
}

export function resolveVoice(settings, agentId) {
  const general = settings.general;
  const override = agentId ? settings.agents[agentId] : undefined;
  if (!override) return general;
  return {
    language: override.language || general.language,
    voiceId: override.voiceId || general.voiceId,
    rate: override.rate == null ? general.rate : clampSpeechRate(override.rate),
  };
}

export function setAgentOverride(settings, agentId, override) {
  const agents = { ...settings.agents };
  if (override === null) {
    delete agents[agentId];
  } else {
    agents[agentId] = {
      language: typeof override.language === "string" ? override.language : null,
      voiceId: typeof override.voiceId === "string" ? override.voiceId : null,
      rate: override.rate == null ? null : clampSpeechRate(Number(override.rate)),
    };
  }
  return { ...settings, agents };
}

export function voiceSettingsEqual(left, right) {
  const a = normalizeVoiceSettings(left);
  const b = normalizeVoiceSettings(right);
  const sortedAgents = (agents) => Object.fromEntries(
    Object.keys(agents).sort().map((agentId) => [agentId, agents[agentId]]),
  );
  return JSON.stringify({ ...a, agents: sortedAgents(a.agents) })
    === JSON.stringify({ ...b, agents: sortedAgents(b.agents) });
}

export function previewSentence(language) {
  if (language.toLowerCase().startsWith("tr")) {
    return "Bu branch'te failover için regression test yaz.";
  }
  return "Write a regression test for failover on this branch.";
}

export function canStartVoicePreview(ready, liveVoiceActive) {
  return ready && !liveVoiceActive;
}

export function textForSpeech(raw) {
  const withoutCode = raw.replace(/```[\s\S]*?```/g, " ");
  const plain = withoutCode.replace(/[#*_`>[\]()]/g, " ").replace(/\s+/g, " ").trim();
  return plain.slice(0, MAX_SPOKEN_CHARS);
}

export function speechSegments(raw, choice) {
  const plain = textForSpeech(raw);
  if (!plain) return [];
  if (choice.language.toLowerCase().startsWith("en")) {
    return [{ text: plain, voiceId: choice.voiceId, language: choice.language }];
  }

  const pattern = new RegExp(`\\b(${SPOKEN_TERMS.join("|")})\\b`, "gi");
  const segments = [];
  let last = 0;
  for (const match of plain.matchAll(pattern)) {
    const index = match.index ?? 0;
    if (index > last) {
      segments.push({ text: plain.slice(last, index), voiceId: choice.voiceId, language: choice.language });
    }
    segments.push({ text: match[0], voiceId: "", language: "en-US" });
    last = index + match[0].length;
  }
  if (last < plain.length) {
    segments.push({ text: plain.slice(last), voiceId: choice.voiceId, language: choice.language });
  }
  return segments;
}
