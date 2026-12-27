import { useSyncExternalStore } from "react";
import { Switch } from "@/components/ui/switch";
import { readAutoResumeEnabled, subscribeAutoResumeEnabled, writeAutoResumeEnabled } from "@/lib/usage-limit";
import { SettingsAccount } from "@/components/app/settings-account";
import { SettingsAppUpdate } from "@/components/app/settings-app-update";
import { SettingRow, SETTINGS_BUTTON, SettingSelect, SettingsPage, SettingsSection } from "@/components/app/settings-controls";
import { changeLanguage, language, LANGUAGES, type Language } from "@/lib/i18n";
import { openTour } from "@/lib/onboarding";
import { SettingsQuickChat } from "@/components/app/settings-quick-chat";
import { t } from "@amadeus/chat-core/i18n";

function BehaviourSettings() {
  const autoResume = useSyncExternalStore(subscribeAutoResumeEnabled, readAutoResumeEnabled, () => true);
  return <SettingsSection title={t("Davranış")}>
    <SettingsQuickChat />
    <SettingRow title={t("Limit yenilenince otomatik devam et")} description={t("Kullanım limiti dolan sohbet, limitin yenileneceği saat biliniyorsa o saatte bir kez kendiliğinden devam eder. Sohbetteki limit kartından da kapatılabilir.")}>
      <Switch aria-label={t("Limit yenilenince otomatik devam et")} checked={autoResume} onCheckedChange={writeAutoResumeEnabled} />
    </SettingRow>
  </SettingsSection>;
}

function LanguageSettings() {
  return <SettingsSection title={t("Dil ve tanıtım")}>
    <SettingRow title={t("Dil")} description={t("Değiştirince pencere yeniden yüklenir; süren sohbetler çalışmaya devam eder.")}>
      <SettingSelect className="w-[160px]" label={t("Dil")} onChange={(next) => changeLanguage(next as Language)} value={language()}>
        {LANGUAGES.map((one) => <option key={one.id} value={one.id}>{one.label}</option>)}
      </SettingSelect>
    </SettingRow>
    <SettingRow title={t("Tanıtım")} description={t("Botlar, notlar, otomasyonlar ve diğer özelliklerin kısa anlatımı.")}>
      <button className={SETTINGS_BUTTON} onClick={openTour} type="button">{t("Tanıtımı aç")}</button>
    </SettingRow>
  </SettingsSection>;
}

export function SettingsGeneral() {
  return (
    <SettingsPage title={t("Genel")}>
      <SettingsAccount />
      <LanguageSettings />
      <BehaviourSettings />
      <SettingsAppUpdate />
    </SettingsPage>
  );
}
