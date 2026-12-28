import { useState } from "react";
import { PhoneNotificationsSection } from "@/components/app/settings-phone-notifications";
import { SettingRow, SettingsPage, SettingsSection } from "@/components/app/settings-controls";
import { Switch } from "@/components/ui/switch";
import { useNotificationPreferences } from "@/hooks/use-notification-preferences";
import { updateNotificationPreferences, type NotificationPreferences } from "@/lib/notification-preferences";
import { readFinishSoundEnabled, writeFinishSoundEnabled } from "@/lib/finish-chime";
import { t } from "@amadeus/chat-core/i18n";

const ROWS: { key: keyof NotificationPreferences; title: string; description: string }[] = [
  {
    key: "subagentApproval", title: t("Yardımcı bot izin istediğinde"),
    description: t("Pencere önde değilken yardımcı bir bot izin beklerse sistem bildirimi gösterir."),
  },
  {
    key: "agentNotice", title: t("Bot haber verdiğinde"),
    description: t("Pencere önde değilken bir bot haber verirse, dosya gönderirse ya da sayfa hazırlarsa sistem bildirimi gösterir."),
  },
  {
    key: "dockBadge", title: t("Simgede izin sayısı"),
    description: t("Bekleyen izin sayısını uygulama simgesinin üstünde gösterir."),
  },
];

export function SettingsNotifications() {
  const preferences = useNotificationPreferences();
  const [saveFailed, setSaveFailed] = useState(false);
  const [finishSound, setFinishSound] = useState(readFinishSoundEnabled);
  return <SettingsPage title={t("Bildirimler")} description={t("Bildirimler işletim sisteminin kendi bildirim ayarlarına da tabidir.")}>
    {saveFailed && <p className="mt-3 text-[13px] leading-4 text-error" role="alert">{t("Değişiklik kaydedilemedi; uygulama kapanınca kaybolur.")}</p>}
    <SettingsSection title={t("Bu bilgisayarda")}>
      {ROWS.map((row) => <SettingRow description={row.description} key={row.key} title={row.title}>
        <Switch aria-label={row.title} checked={preferences[row.key]}
          onCheckedChange={(checked) => { setSaveFailed(!updateNotificationPreferences({ [row.key]: checked })); }} />
      </SettingRow>)}
      <SettingRow description={t("Bir sohbet işini bitirdiğinde kısa bir ses çalar.")} title={t("Bildirim sesi")}>
        <Switch aria-label={t("Bildirim sesi")} checked={finishSound} onCheckedChange={(enabled) => { setFinishSound(enabled); writeFinishSoundEnabled(enabled); }} />
      </SettingRow>
    </SettingsSection>
    <PhoneNotificationsSection />
  </SettingsPage>;
}
