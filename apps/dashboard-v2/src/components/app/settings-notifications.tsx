import { useEffect, useState } from "react";
import { PhoneNotificationsSection } from "@/components/app/settings-phone-notifications";
import { SettingRow, SettingsPage, SettingsSection } from "@/components/app/settings-controls";
import { Button } from "@/components/ui/button";
import { Switch } from "@/components/ui/switch";
import { useNotificationPreferences } from "@/hooks/use-notification-preferences";
import { updateNotificationPreferences, type NotificationPreferences } from "@/lib/notification-preferences";
import { notificationAccess, openNotificationSettings, type NotificationAccess } from "@/lib/desktop-bridge";
import { readFinishSoundEnabled, writeFinishSoundEnabled } from "@/lib/finish-chime";
import { isWindows } from "@/lib/platform";
import { t } from "@amadeus/chat-core/i18n";

const ROWS: { key: keyof NotificationPreferences; title: string; description: string }[] = [
  {
    key: "subagentApproval", title: t("Bot izin istediğinde"),
    description: t("Pencere önde değilken bir bot izin beklerse ya da soru sorarsa sistem bildirimi gösterir."),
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

// Windows has no number on an app's icon.
const shownRows = () => ROWS.filter((row) => !(isWindows() && row.key === "dockBadge"));

// Said only when the system does not show the app's notifications. Read again when the person comes back from its settings.
function SystemAccessRow() {
  const [access, setAccess] = useState<NotificationAccess | null>(null);
  const read = (ask = false) => { void notificationAccess(ask).then(setAccess, () => undefined); };
  useEffect(() => {
    const again = () => read();
    again();
    window.addEventListener("focus", again);
    return () => window.removeEventListener("focus", again);
  }, []);
  if (access === "denied") return <SettingRow title={t("Bu bilgisayar Amadeus'un bildirimlerini göstermiyor")}
    description={t("İşletim sisteminin bildirim ayarlarından Amadeus'a izin ver.")}>
    <Button onClick={() => { void openNotificationSettings().catch(() => console.warn("Bildirim ayarları açılamadı.")); }} size="sm" variant="outline">{t("Ayarları aç")}</Button>
  </SettingRow>;
  if (access === "unasked") return <SettingRow title={t("Bildirim izni verilmedi")}
    description={t("Bildirimler, işletim sisteminin sorusuna izin verince gelir.")}>
    <Button onClick={() => read(true)} size="sm" variant="outline">{t("İzin ver")}</Button>
  </SettingRow>;
  return null;
}

export function SettingsNotifications() {
  const preferences = useNotificationPreferences();
  const [saveFailed, setSaveFailed] = useState(false);
  const [finishSound, setFinishSound] = useState(readFinishSoundEnabled);
  return <SettingsPage title={t("Bildirimler")} description={t("Bildirimler işletim sisteminin kendi bildirim ayarlarına da tabidir.")}>
    {saveFailed && <p className="mt-3 text-[13px] leading-4 text-error" role="alert">{t("Değişiklik kaydedilemedi; uygulama kapanınca kaybolur.")}</p>}
    <SettingsSection title={t("Bu bilgisayarda")}>
      <SystemAccessRow />
      {shownRows().map((row) => <SettingRow description={row.description} key={row.key} title={row.title}>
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
