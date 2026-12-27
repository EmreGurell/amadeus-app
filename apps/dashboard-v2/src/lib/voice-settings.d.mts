export interface ListedVoice {
  id: string;
  name: string;
  language: string;
}

export interface VoiceChoice {
  language: string;
  voiceId: string;
  rate: number;
}

export interface AgentVoiceOverride {
  language: string | null;
  voiceId: string | null;
  rate: number | null;
}

export interface VoiceSettings {
  general: VoiceChoice;
  agents: Record<string, AgentVoiceOverride>;
}

export interface SpeechSegment {
  text: string;
  voiceId: string;
  language: string;
}

export const SPEECH_RATE_MIN: number;
export const SPEECH_RATE_MAX: number;
export const SPEECH_RATE_DEFAULT: number;
export const MAX_SPOKEN_CHARS: number;
export const SPEECH_RATES: readonly { value: number; label: string }[];

export function defaultVoiceSettings(): VoiceSettings;
export function clampSpeechRate(value: number): number;
export function normalizeVoiceSettings(input: unknown): VoiceSettings;
export function languagesOf(voices: ListedVoice[]): string[];
export function voicesForLanguage(voices: ListedVoice[], language: string): ListedVoice[];
export function resolveVoice(settings: VoiceSettings, agentId: string | null): VoiceChoice;
export function setAgentOverride(settings: VoiceSettings, agentId: string, override: AgentVoiceOverride | null): VoiceSettings;
export function voiceSettingsEqual(left: unknown, right: unknown): boolean;
export function previewSentence(language: string): string;
export function canStartVoicePreview(ready: boolean, liveVoiceActive: boolean): boolean;
export function textForSpeech(raw: string): string;
export function speechSegments(raw: string, choice: VoiceChoice): SpeechSegment[];
