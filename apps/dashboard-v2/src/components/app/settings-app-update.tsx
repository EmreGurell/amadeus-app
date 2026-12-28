import { SETTINGS_BUTTON, SettingRow, SettingSelect, SettingsSection } from "@/components/app/settings-controls";
import { useAppUpdate } from "@/hooks/use-app-update";
import { checkAppUpdate, installAppUpdate, setAppUpdateChannel, type AppUpdatePhase, type ReleaseChannel } from "@/lib/app-updates";
import { t } from "@amadeus/chat-core/i18n";

const updateOf = (phase: AppUpdatePhase) => "update" in phase ? phase.update : undefined;

/** What there is to say about the version, in a sentence. */
export function appUpdateText(phase: AppUpdatePhase): string {
  switch (phase.kind) {
    case "checking": return t("Kontrol ediliyor…");
    case "current": return t("Güncel.");
    case "available": return t("{version} hazır. Kurunca uygulama yeniden açılır, süren işler durur.", { version: phase.update.version });
    case "installing": return phase.percent === null ? t("{version} indiriliyor…", { version: phase.update.version })
      : phase.percent < 100 ? t("{version} indiriliyor: %{percent}", { version: phase.update.version, percent: phase.percent })
        : t("Kuruluyor; uygulama birazdan yeniden açılacak.");
    case "failed": return phase.message;
    default: return t("Yeni sürüm, uygulama açılırken kendiliğinden kurulur. Uygulama açıkken çıkarsa burada ve sol altta görünür.");
  }
}

export function AppUpdateButton({ phase }: { phase: AppUpdatePhase }) {
  const busy = phase.kind === "checking" || phase.kind === "installing";
  const update = updateOf(phase);
  return <button className={SETTINGS_BUTTON} disabled={busy} onClick={() => void (update ? installAppUpdate() : checkAppUpdate())} type="button">
    {phase.kind === "installing" ? t("Kuruluyor…") : update ? t("Kur ve yeniden aç") : t("Kontrol et")}
  </button>;
}

export function SettingsAppUpdate() {
  const { status, phase } = useAppUpdate();
  if (!status) return null;
  const update = updateOf(phase);
  return <SettingsSection title={t("Sürüm ve güncellemeler")}>
    <SettingRow title={t("Amadeus {version}", { version: status.version })}
      description={<span className={phase.kind === "failed" ? "text-error-soft" : ""} role="status">
        {status.supported ? appUpdateText(phase) : t("Bu kopya kaynak kodundan derlendi, kendini güncellemez.")}
      </span>}>
      {status.supported && <AppUpdateButton phase={phase} />}
    </SettingRow>
    {update?.notes && <div className="px-4 py-3">
      <h3 className="text-[13px] font-medium leading-[18px] text-foreground">{t("{version} ile gelenler", { version: update.version })}</h3>
      <p className="mt-1 max-h-48 overflow-y-auto text-[13px] leading-[18px] whitespace-pre-wrap text-muted-foreground">{update.notes}</p>
    </div>}
    <SettingRow title={t("Güncelleme kanalı")} description={status.channel === "beta"
      ? t("Yenilikler önce buraya gelir, hata çıkabilir. Kararlıya dönersen, kararlı sürüm seninkini geçene kadar bu sürümde kalırsın.")
      : t("Denenmiş sürümler gelir. Yenilikleri erken görmek istersen Beta'yı seç.")}>
      <SettingSelect className="w-[160px]" disabled={!status.supported || phase.kind === "installing"} label={t("Güncelleme kanalı")}
        onChange={(channel) => void setAppUpdateChannel(channel as ReleaseChannel)} value={status.channel}>
        <option value="stable">{t("Kararlı")}</option>
        <option value="beta">{t("Beta")}</option>
      </SettingSelect>
    </SettingRow>
  </SettingsSection>;
}
