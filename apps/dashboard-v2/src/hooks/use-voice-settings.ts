import { useCallback, useEffect, useMemo, useState } from "react";
import { invoke } from "@tauri-apps/api/core";
import { apiJson } from "@/lib/api";
import {
  defaultVoiceSettings,
  languagesOf,
  normalizeVoiceSettings,
  setAgentOverride,
  voiceSettingsEqual,
  voicesForLanguage,
  type AgentVoiceOverride,
  type ListedVoice,
  type VoiceSettings,
} from "@/lib/voice-settings.mjs";
import { t } from "@amadeus/chat-core/i18n";

const RESULT_MESSAGE_DURATION_MS = 3500;

function errorText(error: unknown, fallback: string): string {
  return error instanceof Error ? error.message : fallback;
}

function isListedVoice(value: unknown): value is ListedVoice {
  if (!value || typeof value !== "object") return false;
  const voice = value as Partial<ListedVoice>;
  return typeof voice.id === "string" && typeof voice.name === "string" && typeof voice.language === "string";
}

function voiceList(value: unknown): ListedVoice[] {
  if (!Array.isArray(value) || !value.every(isListedVoice)) {
    throw new Error(t("Ses listesi okunamadı."));
  }
  return value;
}

function availableGeneralChoice(settings: VoiceSettings, voices: ListedVoice[]): VoiceSettings {
  if (voices.length === 0) return settings;
  const savedVoice = voices.find((voice) => voice.id === settings.general.voiceId);
  const languages = languagesOf(voices);
  const language = savedVoice?.language
    ?? (languages.includes(settings.general.language) ? settings.general.language : languages[0]);
  const voiceId = voicesForLanguage(voices, language).some((voice) => voice.id === settings.general.voiceId)
    ? settings.general.voiceId
    : "";
  return { ...settings, general: { ...settings.general, language, voiceId } };
}

export function useVoiceSettings() {
  const [voices, setVoices] = useState<ListedVoice[]>([]);
  const [voicesReady, setVoicesReady] = useState(false);
  const [settingsReady, setSettingsReady] = useState(false);
  const [saving, setSaving] = useState(false);
  const [draft, setDraft] = useState<VoiceSettings>(defaultVoiceSettings);
  const [saved, setSaved] = useState<VoiceSettings>(defaultVoiceSettings);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [message, setMessage] = useState<string | null>(null);
  const languages = useMemo(() => languagesOf(voices), [voices]);
  const voiceChoices = useMemo(
    () => voicesForLanguage(voices, draft.general.language),
    [draft.general.language, voices],
  );
  const changed = !voiceSettingsEqual(draft, saved);
  const controlsDisabled = !settingsReady || !voicesReady || Boolean(loadError) || saving
    || (voicesReady && voices.length === 0);

  useEffect(() => {
    let mounted = true;
    const loadSettings = apiJson<unknown>("backend", "GET", "/voice-settings");
    const loadVoices = invoke<unknown>("voice_list_voices");

    void Promise.allSettled([loadSettings, loadVoices]).then(([settingsResult, voicesResult]) => {
      if (!mounted) return;
      if (settingsResult.status === "rejected") {
        setLoadError(errorText(settingsResult.reason, t("Ses ayarları okunamadı.")));
      } else {
        setSettingsReady(true);
      }
      if (voicesResult.status === "rejected") {
        setLoadError((current) => current ?? errorText(voicesResult.reason, t("Bu bilgisayarın ses listesi alınamadı.")));
        return;
      }
      try {
        const installedVoices = voiceList(voicesResult.value);
        setVoices(installedVoices);
        setVoicesReady(true);
        if (settingsResult.status === "fulfilled") {
          const initial = availableGeneralChoice(normalizeVoiceSettings(settingsResult.value), installedVoices);
          setDraft(initial);
          setSaved(initial);
        }
      } catch (voiceError) {
        setLoadError((current) => current ?? errorText(voiceError, t("Ses listesi okunamadı.")));
      }
    });

    return () => { mounted = false; };
  }, []);

  useEffect(() => {
    if (!message) return;
    const timeout = window.setTimeout(() => setMessage(null), RESULT_MESSAGE_DURATION_MS);
    return () => window.clearTimeout(timeout);
  }, [message]);

  const changeGeneralLanguage = useCallback((language: string) => {
    setDraft((current) => ({ ...current, general: { ...current.general, language, voiceId: "" } }));
    setMessage(null);
  }, []);

  const changeGeneralVoice = useCallback((voiceId: string) => {
    setDraft((current) => ({ ...current, general: { ...current.general, voiceId } }));
    setMessage(null);
  }, []);

  const changeGeneralRate = useCallback((rate: number) => {
    setDraft((current) => ({ ...current, general: { ...current.general, rate } }));
    setMessage(null);
  }, []);

  const changeAgentVoice = useCallback((agentId: string, voiceId: string) => {
    if (voiceId === "__general_voice__") {
      setDraft((current) => setAgentOverride(current, agentId, null));
    } else {
      const voice = voices.find((candidate) => candidate.id === voiceId);
      if (!voice) return;
      setDraft((current) => {
        const prior = current.agents[agentId];
        const override: AgentVoiceOverride = {
          language: voice.language,
          voiceId: voice.id,
          rate: prior?.rate ?? null,
        };
        return setAgentOverride(current, agentId, override);
      });
    }
    setMessage(null);
  }, [voices]);

  const changeAgentRate = useCallback((agentId: string, rate: number | null) => {
    setDraft((current) => {
      const prior = current.agents[agentId] ?? { language: null, voiceId: null, rate: null };
      return setAgentOverride(current, agentId, { ...prior, rate });
    });
    setMessage(null);
  }, []);

  const save = useCallback(async () => {
    setMessage(null);
    setSaving(true);
    try {
      const response = await apiJson<unknown>("backend", "PUT", "/voice-settings", normalizeVoiceSettings(draft));
      const next = normalizeVoiceSettings(response);
      setDraft(next);
      setSaved(next);
      setMessage(t("Kaydedildi."));
    } catch (saveError) {
      setMessage(errorText(saveError, t("Kaydedilemedi.")));
    } finally {
      setSaving(false);
    }
  }, [draft]);

  return {
    voices,
    voicesReady,
    settingsReady,
    saving,
    draft,
    languages,
    voiceChoices,
    changed,
    controlsDisabled,
    loadError,
    message,
    setMessage,
    changeGeneralLanguage,
    changeGeneralVoice,
    changeGeneralRate,
    changeAgentVoice,
    changeAgentRate,
    save,
  };
}
