import { SettingRow, SettingSelect, SETTINGS_BUTTON, SettingsSection } from "@/components/app/settings-controls";
import { AgentAvatar } from "@/components/app/agent-avatar";
import type { Agent } from "@/lib/api";
import {
  canStartVoicePreview,
  SPEECH_RATES,
  type ListedVoice,
  type VoiceSettings,
} from "@/lib/voice-settings.mjs";
import { locale, t } from "@amadeus/chat-core/i18n";

const GENERAL_VOICE = "__general_voice__";
const GENERAL_RATE = "__general_rate__";
const MISSING_VOICE = "__missing_voice__";

function PreviewButton({
  active,
  disabled,
  onClick,
}: {
  active: boolean;
  disabled: boolean;
  onClick: () => void;
}) {
  return (
    <button
      aria-label={active ? t("Önizlemeyi durdur") : t("Dinle")}
      className={SETTINGS_BUTTON}
      disabled={disabled}
      onClick={onClick}
      type="button"
    >
      {active ? t("Durdur") : t("Dinle")}
    </button>
  );
}

const LANGUAGE_NAMES = new Intl.DisplayNames([locale()], { type: "language", fallback: "code" });

/** "tr-TR" as a person says it: "Türkçe (Türkiye)". */
function languageName(code: string): string {
  try { return LANGUAGE_NAMES.of(code) ?? code; } catch { return code; }
}

export function SettingsVoiceGeneralSection({
  draft,
  languages,
  voices,
  voiceChoices,
  controlsDisabled,
  canPreview,
  changed,
  saving,
  voicesReady,
  message,
  previewing,
  onLanguageChange,
  onVoiceChange,
  onRateChange,
  onPreview,
  onSave,
}: {
  draft: VoiceSettings;
  languages: string[];
  voices: ListedVoice[];
  voiceChoices: ListedVoice[];
  controlsDisabled: boolean;
  canPreview: boolean;
  changed: boolean;
  saving: boolean;
  voicesReady: boolean;
  message: string | null;
  previewing: boolean;
  onLanguageChange: (language: string) => void;
  onVoiceChange: (voiceId: string) => void;
  onRateChange: (rate: number) => void;
  onPreview: () => void;
  onSave: () => void;
}) {
  const selectedLanguage = languages.includes(draft.general.language) ? draft.general.language : "";
  return (
    <SettingsSection headingId="voice-general-heading" title={t("Genel ayar")}>
      <SettingRow title={t("Dil")} description={t("Bu bilgisayarda sesi olan diller.")}>
        <SettingSelect
          disabled={controlsDisabled || languages.length === 0}
          label={t("Yanıt dili")}
          onChange={onLanguageChange}
          value={selectedLanguage}
        >
          {languages.length === 0
            ? <option value="">{voicesReady ? t("Bu bilgisayarda kullanılabilir ses yok") : t("Sesler yükleniyor…")}</option>
            : languages.map((language) => <option key={language} value={language}>{languageName(language)}</option>)}
        </SettingSelect>
      </SettingRow>
      <SettingRow title={t("Ses")} description={t("Boş bırakılırsa cihazın o dildeki varsayılanı.")}>
        <SettingSelect
          disabled={controlsDisabled || !selectedLanguage}
          label={t("Genel ses")}
          onChange={onVoiceChange}
          value={draft.general.voiceId}
        >
          <option value="">{t("Cihaz varsayılanı")}</option>
          {voiceChoices.map((voice) => <option key={voice.id} value={voice.id}>{voice.name}</option>)}
        </SettingSelect>
      </SettingRow>
      <SettingRow title={t("Hız")}>
        <SettingSelect
          disabled={controlsDisabled}
          label={t("Konuşma hızı")}
          onChange={(rate) => onRateChange(Number(rate))}
          value={String(draft.general.rate)}
        >
          {SPEECH_RATES.map((rate) => <option key={rate.label} value={rate.value}>{rate.label}</option>)}
        </SettingSelect>
      </SettingRow>
      <div className="flex min-h-12 items-center justify-end gap-2 px-4 py-3">
        {message && <span aria-live="polite" className="mr-auto min-w-0 text-[12px] text-muted-foreground" role="status">{message}</span>}
        <PreviewButton active={previewing} disabled={!canPreview} onClick={onPreview} />
        <button
          className="h-8 rounded-lg bg-foreground px-4 text-[13px] font-medium text-background hover:opacity-90 disabled:cursor-not-allowed disabled:opacity-50"
          disabled={controlsDisabled || !changed || voices.length === 0 || saving}
          onClick={onSave}
          type="button"
        >
          {t("Kaydet")}
        </button>
      </div>
    </SettingsSection>
  );
}

function AgentVoiceRow({
  agent,
  voices,
  draft,
  speaking,
  liveVoiceActive,
  controlsDisabled,
  onVoiceChange,
  onRateChange,
  onPreview,
}: {
  agent: Agent;
  voices: ListedVoice[];
  draft: VoiceSettings;
  speaking: boolean;
  liveVoiceActive: boolean;
  controlsDisabled: boolean;
  onVoiceChange: (agentId: string, voiceId: string) => void;
  onRateChange: (agentId: string, rate: string) => void;
  onPreview: (agentId: string) => void;
}) {
  const override = draft.agents[agent.id];
  const customized = override !== undefined;
  const voiceIsMissing = Boolean(override?.voiceId && !voices.some((voice) => voice.id === override.voiceId));
  const voiceValue = voiceIsMissing ? MISSING_VOICE : (override?.voiceId || GENERAL_VOICE);

  return (
    <div className="flex min-h-[56px] items-center gap-3 px-4 py-2">
      <AgentAvatar agent={agent} size={24} />
      <div className="min-w-[150px] flex-1">
        <div className="truncate text-[13px] leading-4 text-foreground">{agent.name || agent.id}</div>
        <div className="mt-0.5 text-[12px] leading-4 text-muted-foreground">
          {customized ? t("Bu bota özel.") : t("Genel ayarı kullanır.")}
        </div>
      </div>
      {!customized && (
        <SettingSelect
          disabled={controlsDisabled || voices.length === 0}
          label={t("{agentName} ses ayarı", { agentName: agent.name || agent.id })}
          onChange={(voiceId) => onVoiceChange(agent.id, voiceId)}
          value={GENERAL_VOICE}
        >
          <option value={GENERAL_VOICE}>{t("Genel ayar")}</option>
          {voices.map((voice) => <option key={voice.id} value={voice.id}>{voice.name} · {languageName(voice.language)}</option>)}
        </SettingSelect>
      )}
      {customized && <>
        <SettingSelect
          className="w-[170px]"
          disabled={controlsDisabled || voices.length === 0}
          label={t("{agentName} sesi", { agentName: agent.name || agent.id })}
          onChange={(voiceId) => onVoiceChange(agent.id, voiceId)}
          value={voiceValue}
        >
          <option value={GENERAL_VOICE}>{t("Genel ayar")}</option>
          {voiceIsMissing && <option disabled value={MISSING_VOICE}>{t("Bu bilgisayarda yüklü değil")}</option>}
          {voices.map((voice) => <option key={voice.id} value={voice.id}>{voice.name} · {languageName(voice.language)}</option>)}
        </SettingSelect>
        <SettingSelect
          className="w-[110px]"
          disabled={controlsDisabled}
          label={t("{agentName} hızı", { agentName: agent.name || agent.id })}
          onChange={(rate) => onRateChange(agent.id, rate)}
          value={override?.rate == null ? GENERAL_RATE : String(override.rate)}
        >
          <option value={GENERAL_RATE}>{t("Genel hız")}</option>
          {SPEECH_RATES.map((rate) => <option key={rate.label} value={rate.value}>{rate.label}</option>)}
        </SettingSelect>
        <PreviewButton
          active={speaking}
          disabled={!canStartVoicePreview(
            !controlsDisabled && voices.length > 0 && !voiceIsMissing,
            liveVoiceActive,
          )}
          onClick={() => onPreview(agent.id)}
        />
      </>}
    </div>
  );
}

export function SettingsVoiceAgentsSection({
  agents,
  loading,
  error,
  retry,
  voices,
  voicesReady,
  draft,
  controlsDisabled,
  liveVoiceActive,
  previewKey,
  onVoiceChange,
  onRateChange,
  onPreview,
}: {
  agents: Agent[];
  loading: boolean;
  error: string | null;
  retry: () => void;
  voices: ListedVoice[];
  voicesReady: boolean;
  draft: VoiceSettings;
  controlsDisabled: boolean;
  liveVoiceActive: boolean;
  previewKey: string | null;
  onVoiceChange: (agentId: string, voiceId: string) => void;
  onRateChange: (agentId: string, rate: string) => void;
  onPreview: (agentId: string) => void;
}) {
  return (
    <SettingsSection headingId="voice-agents-heading" title={t("Botlar")}>
      {loading && <p className="px-4 py-3 text-[12px] text-muted-foreground" role="status">{t("Botlar yükleniyor…")}</p>}
      {error && <div className="flex items-center justify-between gap-3 px-4 py-3">
        <p className="text-[12px] text-error" role="alert">{t("Botlar alınamadı.")}</p>
        <button className="text-[12px] font-medium text-foreground hover:text-primary" onClick={retry} type="button">{t("Yeniden dene")}</button>
      </div>}
      {!loading && !error && agents.map((agent) => (
        <AgentVoiceRow
          agent={agent}
          controlsDisabled={controlsDisabled}
          draft={draft}
          key={agent.id}
          liveVoiceActive={liveVoiceActive}
          onPreview={onPreview}
          onRateChange={onRateChange}
          onVoiceChange={onVoiceChange}
          speaking={previewKey === `agent:${agent.id}`}
          voices={voices}
        />
      ))}
      {voicesReady && voices.length === 0 && <p className="px-4 py-3 text-[12px] text-muted-foreground">{t("Bu bilgisayarda kullanılabilir ses yok.")}</p>}
    </SettingsSection>
  );
}
