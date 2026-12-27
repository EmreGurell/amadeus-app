const SPEECH_RATE_MIN = 0.35;
const SPEECH_RATE_MAX = 0.6;
const SPEECH_RATE_DEFAULT = 0.5;

export interface VoiceSettingsDocument {
  general: { language: string; voiceId: string; rate: number };
  agents: Record<string, { language: string | null; voiceId: string | null; rate: number | null }>;
}

function clampRate(value: unknown): number {
  const rate = Number(value);
  if (!Number.isFinite(rate)) return SPEECH_RATE_DEFAULT;
  return Math.min(SPEECH_RATE_MAX, Math.max(SPEECH_RATE_MIN, rate));
}

export function defaultVoiceSettingsDocument(): VoiceSettingsDocument {
  return {
    general: { language: 'tr-TR', voiceId: '', rate: SPEECH_RATE_DEFAULT },
    agents: {},
  };
}

export function normalizeVoiceSettings(input: unknown): VoiceSettingsDocument {
  const body = input && typeof input === 'object' ? input as { general?: unknown; agents?: unknown } : {};
  const general = body.general && typeof body.general === 'object'
    ? body.general as { language?: unknown; voiceId?: unknown; rate?: unknown }
    : {};
  const agents: VoiceSettingsDocument['agents'] = {};
  if (body.agents && typeof body.agents === 'object') {
    for (const [agentId, override] of Object.entries(body.agents)) {
      if (!override || typeof override !== 'object') continue;
      const row = override as { language?: unknown; voiceId?: unknown; rate?: unknown };
      agents[agentId] = {
        language: typeof row.language === 'string' ? row.language : null,
        voiceId: typeof row.voiceId === 'string' ? row.voiceId : null,
        rate: row.rate == null ? null : clampRate(row.rate),
      };
    }
  }
  return {
    general: {
      language: typeof general.language === 'string' ? general.language : 'tr-TR',
      voiceId: typeof general.voiceId === 'string' ? general.voiceId : '',
      rate: clampRate(general.rate),
    },
    agents,
  };
}
