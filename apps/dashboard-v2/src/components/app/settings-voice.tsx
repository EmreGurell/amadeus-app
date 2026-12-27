import { useMemo } from "react";
import { SettingsPage } from "@/components/app/settings-controls";
import { SettingsVoiceAgentsSection, SettingsVoiceGeneralSection } from "@/components/app/settings-voice-sections";
import { SettingsVoiceDictation } from "@/components/app/settings-voice-dictation";
import { useGatewayAgents } from "@/hooks/use-gateway-agents";
import { useVoicePreview } from "@/hooks/use-voice-preview";
import { useVoiceSettings } from "@/hooks/use-voice-settings";
import { canStartVoicePreview } from "@/lib/voice-settings.mjs";
import { t } from "@amadeus/chat-core/i18n";

export function SettingsVoice() {
  const settings = useVoiceSettings();
  const speech = useVoicePreview(settings.draft, settings.setMessage);
  const gatewayAgents = useGatewayAgents();
  const activeAgents = useMemo(
    () => gatewayAgents.agents.filter((agent) => !agent.disabled),
    [gatewayAgents.agents],
  );
  const canPreview = settings.settingsReady && settings.voicesReady
    && settings.languages.length > 0 && !settings.loadError;
  const voicePreviewAvailable = canStartVoicePreview(canPreview, speech.liveVoiceActive);

  return (
    <SettingsPage title={t("Ses")} description={t("Genel ses, dil ve hız. Bir bot bunu devralır ya da kendine ayırır. Dinle, kaydetmeden çalar.")}>
      {settings.loadError && <p className="mt-3 text-[12px] text-error" role="alert">{settings.loadError}</p>}

      <SettingsVoiceGeneralSection
        canPreview={voicePreviewAvailable}
        changed={settings.changed}
        controlsDisabled={settings.controlsDisabled}
        draft={settings.draft}
        languages={settings.languages}
        message={settings.message}
        onLanguageChange={settings.changeGeneralLanguage}
        onPreview={() => void speech.previewVoice("general", null)}
        onRateChange={settings.changeGeneralRate}
        onSave={() => void settings.save()}
        onVoiceChange={settings.changeGeneralVoice}
        previewing={speech.preview?.key === "general"}
        saving={settings.saving}
        voices={settings.voices}
        voicesReady={settings.voicesReady}
        voiceChoices={settings.voiceChoices}
      />

      <SettingsVoiceDictation />

      <SettingsVoiceAgentsSection
        agents={activeAgents}
        controlsDisabled={settings.controlsDisabled}
        draft={settings.draft}
        error={gatewayAgents.error}
        liveVoiceActive={speech.liveVoiceActive}
        loading={gatewayAgents.loading}
        onPreview={(agentId) => void speech.previewVoice(`agent:${agentId}`, agentId)}
        onRateChange={(agentId, rate) => settings.changeAgentRate(agentId, rate === "__general_rate__" ? null : Number(rate))}
        onVoiceChange={settings.changeAgentVoice}
        previewKey={speech.preview?.key ?? null}
        retry={gatewayAgents.retry}
        voices={settings.voices}
        voicesReady={settings.voicesReady}
      />
    </SettingsPage>
  );
}
