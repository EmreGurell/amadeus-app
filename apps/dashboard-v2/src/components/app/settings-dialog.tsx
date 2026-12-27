import { useEffect, type ComponentType } from "react";
import { Bell, Keyboard, Monitor, Palette, Search, ShieldCheck, SlidersHorizontal, X } from "@/components/icons";
import { Dialog, DialogClose, DialogContent, DialogDescription, DialogTitle } from "@/components/ui/dialog";
import {
  SettingsAccountsIcon, SettingsDevicesIcon, SettingsGeneralIcon, SettingsUsageIcon, SettingsVoiceIcon,
} from "@/components/app/icons";
import { SettingsAccounts } from "@/components/app/settings-accounts";
import { SettingsAdvanced } from "@/components/app/settings-advanced";
import { SettingsAppearance } from "@/components/app/settings-appearance";
import { SettingsServers } from "@/components/app/settings-servers";
import { SettingsDevices } from "@/components/app/settings-devices";
import { SettingsGeneral } from "@/components/app/settings-general";
import { SettingsUsage } from "@/components/app/settings-usage";
import { SettingsVoice } from "@/components/app/settings-voice";
import { SettingsNotifications } from "@/components/app/settings-notifications";
import { SettingsShortcuts } from "@/components/app/settings-shortcuts";
import { SettingsSearch } from "@/components/app/settings-search";
import { SettingsSecurity } from "@/components/app/settings-sandbox";
import { useVoiceDictationSupported } from "@/hooks/use-voice-dictation-support";
import { t } from "@amadeus/chat-core/i18n";

export type SettingsSection = "general" | "appearance" | "notifications" | "shortcuts" | "voice" | "accounts" | "usage" | "devices" | "servers" | "security" | "search" | "advanced";

const SECTION_GROUPS: { label: string; items: { id: SettingsSection; label: string; icon: ComponentType<{ className?: string; size?: number }> }[] }[] = [
  { label: t("Uygulama"), items: [
    { id: "general", label: t("Genel"), icon: SettingsGeneralIcon },
    { id: "appearance", label: t("Görünüm"), icon: Palette },
    { id: "notifications", label: t("Bildirimler"), icon: Bell },
    { id: "shortcuts", label: t("Kısayollar"), icon: Keyboard },
    { id: "voice", label: t("Ses"), icon: SettingsVoiceIcon },
  ] },
  { label: t("Bağlantılar"), items: [
    { id: "accounts", label: t("Sağlayıcılar"), icon: SettingsAccountsIcon },
    { id: "usage", label: t("Kullanım"), icon: SettingsUsageIcon },
    { id: "devices", label: t("Cihazlar"), icon: SettingsDevicesIcon },
    { id: "servers", label: t("Sunucular"), icon: Monitor },
  ] },
  { label: t("Botlar"), items: [
    { id: "security", label: t("Güvenlik"), icon: ShieldCheck },
    { id: "search", label: t("Arama"), icon: Search },
    { id: "advanced", label: t("Gelişmiş"), icon: SlidersHorizontal },
  ] },
];

interface SettingsDialogProps {
  open: boolean;
  section: SettingsSection;
  onOpenChange: (open: boolean) => void;
  onSectionChange: (section: SettingsSection) => void;
}

function SettingsNavigation({ onSectionChange, section, dictationSupported }: Pick<SettingsDialogProps, "onSectionChange" | "section"> & { dictationSupported: boolean | null }) {
  return (
    <aside className="flex w-[220px] shrink-0 flex-col overflow-y-auto border-r border-settings-row-divider bg-settings-strip px-3 py-4">
      <div className="px-2.5 text-[14px] font-semibold leading-6 text-foreground">{t("Ayarlar")}</div>
      <nav aria-label={t("Ayarlar")}>
        {SECTION_GROUPS.map((group) => <div className="mt-4" key={group.label}>
          <div aria-hidden="true" className="px-2.5 pb-1 text-[12px] leading-4 text-muted-foreground">{group.label}</div>
          {group.items.filter(({ id }) => id !== "voice" || dictationSupported === true).map(({ id, icon: Icon, label }) => (
            <button
              aria-current={section === id ? "page" : undefined}
              className="flex h-8 w-full items-center gap-2.5 rounded-lg px-2.5 text-left text-[14px] leading-5 text-muted-foreground outline-none hover:text-foreground focus-visible:ring-1 focus-visible:ring-ring data-[active=true]:bg-settings-frame data-[active=true]:text-foreground"
              data-active={section === id}
              key={id}
              onClick={() => onSectionChange(id)}
              type="button"
            >
              <Icon className="shrink-0" size={16} />
              <span>{label}</span>
            </button>
          ))}
        </div>)}
      </nav>
    </aside>
  );
}

export function SettingsDialog({ open, section, onOpenChange, onSectionChange }: SettingsDialogProps) {
  const dictationSupported = useVoiceDictationSupported();

  useEffect(() => {
    if (dictationSupported === false && section === "voice") onSectionChange("general");
  }, [dictationSupported, onSectionChange, section]);

  return (
    <>
      <style>{`body:has([data-settings-dialog]) [data-slot="dialog-overlay"]{background:var(--overlay-scrim)!important;backdrop-filter:none!important}`}</style>
      <Dialog onOpenChange={onOpenChange} open={open}>
        <DialogContent
          aria-label={t("Ayarlar")}
          data-settings-dialog=""
          className="flex h-[var(--settings-dialog-height)] w-[var(--settings-dialog-width)] max-w-none flex-col gap-0 overflow-hidden rounded-xl border border-settings-frame bg-settings-background p-0 text-foreground shadow-2xl ring-0 outline-none"
          showCloseButton={false}
          style={{
            display: "flex",
            gap: 0,
            maxWidth: "none",
            padding: 0,
          }}
        >
          <DialogTitle className="sr-only">{t("Ayarlar")}</DialogTitle>
          <DialogDescription className="sr-only">{t("Hesap ve uygulama ayarlarını yönet.")}</DialogDescription>
          <DialogClose asChild>
            <button aria-label={t("Ayarları kapat")} className="absolute top-3 right-3 z-10 flex size-8 items-center justify-center rounded-lg text-muted-foreground hover:bg-settings-frame hover:text-foreground" type="button">
              <X aria-hidden="true" size={16} />
            </button>
          </DialogClose>
          <div className="flex min-h-0 flex-1">
            <SettingsNavigation dictationSupported={dictationSupported} onSectionChange={onSectionChange} section={section} />
            <main key={section} aria-label={section === "accounts" ? t("Sağlayıcılar") : undefined} className="min-h-0 min-w-0 flex-1 overflow-auto">
              {section === "general" && <SettingsGeneral />}
              {section === "appearance" && <SettingsAppearance />}
              {open && section === "servers" && <SettingsServers />}
              {open && section === "advanced" && <SettingsAdvanced />}
              {section === "accounts" && <SettingsAccounts />}
              {section === "usage" && <SettingsUsage />}
              {open && section === "devices" && <SettingsDevices />}
              {section === "voice" && dictationSupported === true && <SettingsVoice />}
              {open && section === "notifications" && <SettingsNotifications />}
              {open && section === "security" && <SettingsSecurity />}
              {open && section === "shortcuts" && <SettingsShortcuts />}
              {open && section === "search" && <SettingsSearch />}
            </main>
          </div>
        </DialogContent>
      </Dialog>
    </>
  );
}
