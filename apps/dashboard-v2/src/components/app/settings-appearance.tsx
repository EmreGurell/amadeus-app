import { useState } from "react";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";
import {
  MAX_FONT_FAMILY_LENGTH,
  readGeneralDisplayPreferences,
  writeGeneralDisplayPreferences,
  type AccentPalette,
  type ComponentLook,
  type GeneralDisplayPreferences,
  type ThemePreset,
} from "@/lib/general-preferences";
import { ChatBackgroundSettings } from "@/components/app/settings-chat-background";
import { SettingRow, SettingSegments, SETTINGS_INPUT, SettingsPage, SettingsSection } from "@/components/app/settings-controls";
import { t } from "@amadeus/chat-core/i18n";

const THEME_OPTIONS: { value: ThemePreset; label: string }[] = [
  { value: "ventura", label: t("Ventura") },
  { value: "classic", label: t("Klasik") },
];

const ACCENT_OPTIONS: { value: AccentPalette; label: string; swatch: string }[] = [
  { value: "red", label: t("Kırmızı"), swatch: "#e5484d" },
  { value: "indigo", label: t("Çivit"), swatch: "oklch(0.673 0.182 276.935)" },
  { value: "teal", label: t("Turkuaz"), swatch: "oklch(0.765 0.177 163)" },
  { value: "rose", label: t("Gül"), swatch: "oklch(0.718 0.202 350)" },
  { value: "amber", label: t("Kehribar"), swatch: "oklch(0.828 0.189 84)" },
];

const COMPONENT_LOOK_OPTIONS: { value: ComponentLook; label: string }[] = [
  { value: "amadeus", label: t("Amadeus") },
  { value: "original", label: t("Özgün") },
];

export function SettingsAppearance() {
  const [preferences, setPreferences] = useState(readGeneralDisplayPreferences);
  const update = (patch: Partial<GeneralDisplayPreferences>) => {
    const next = { ...preferences, ...patch };
    setPreferences(next);
    writeGeneralDisplayPreferences(next);
  };
  return <SettingsPage title={t("Görünüm")}>
    <SettingsSection title={t("Tema")}>
      <SettingRow title={t("Tema")} description={t("Ventura daha koyu ve saydam cam kullanır; Klasik önceki görünümdür.")}>
        <SettingSegments label={t("Tema")} onChange={(theme) => update({ theme })} options={THEME_OPTIONS} value={preferences.theme} />
      </SettingRow>
      <SettingRow title={t("Vurgu rengi")} description={t("Metin seçimi, grafikler ve küçük işaretler bu rengi kullanır.")}>
        <div aria-label={t("Vurgu rengi")} className="flex shrink-0 items-center gap-2" role="radiogroup">
          {ACCENT_OPTIONS.map((option) => (
            <button aria-checked={preferences.accent === option.value} aria-label={option.label} key={option.value} onClick={() => update({ accent: option.value })}
              role="radio" title={option.label} type="button"
              className="size-5 rounded-full ring-offset-2 ring-offset-settings-strip outline-none focus-visible:ring-2 focus-visible:ring-ring aria-checked:ring-2 aria-checked:ring-foreground/70"
              style={{ background: option.swatch }} />
          ))}
        </div>
      </SettingRow>
      <SettingRow title={t("Bileşen görünümü")} description={t("Yükleniyor göstergesi gibi parçalar Amadeus temasına uyar ya da Beautiful UI'ın kendi renklerini kullanır.")}>
        <SettingSegments label={t("Bileşen görünümü")} onChange={(componentLook) => update({ componentLook })} options={COMPONENT_LOOK_OPTIONS} value={preferences.componentLook} />
      </SettingRow>
    </SettingsSection>
    <SettingsSection title={t("Yazı ve hareket")}>
      <SettingRow title={<label htmlFor="chat-font-family">{t("Sohbet yazı tipi")}</label>} description={t("Sohbet ve terminal için eş aralıklı bir yazı tipi.")}>
        <Input id="chat-font-family" aria-label={t("Sohbet yazı tipi")} maxLength={MAX_FONT_FAMILY_LENGTH}
          onChange={(event) => update({ fontFamily: event.currentTarget.value })} placeholder={t("ör. JetBrains Mono")} value={preferences.fontFamily}
          className={`${SETTINGS_INPUT} w-[220px]`} />
      </SettingRow>
      <SettingRow title={t("Hareket azalt")} description={t("Kayan yanıtlar ve arayüzdeki animasyonları azaltır.")}>
        <Switch aria-label={t("Hareket azalt")} checked={preferences.reduceMotion} onCheckedChange={(reduceMotion) => update({ reduceMotion })} />
      </SettingRow>
    </SettingsSection>
    <ChatBackgroundSettings />
  </SettingsPage>;
}
