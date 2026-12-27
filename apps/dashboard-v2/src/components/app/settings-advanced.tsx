import { useSyncExternalStore } from "react";
import { Switch } from "@/components/ui/switch";
import {
  JOURNAL_READ_FLAG,
  JOURNAL_SHADOW_READ_FLAG,
  journalReadEnabled,
  journalShadowReadEnabled,
  readJournalStats,
  resetJournalStats,
  subscribeJournalFlags,
  subscribeJournalStats,
  writeJournalFlag,
  type JournalStats,
} from "@/lib/chat-journal-read";
import { SettingRow, SETTINGS_BUTTON, SettingsPage, SettingsSection } from "@/components/app/settings-controls";
import { DiagnosticsSettings } from "@/components/app/settings-diagnostics";
import { t } from "@amadeus/chat-core/i18n";

const sumCounts = (counts: Record<string, number>) => Object.values(counts).reduce((total, count) => total + count, 0);

// Sayısı büyükten küçüğe, eşitse ada göre; yalnız sıfırdan büyükler.
const sortedCounts = (counts: Record<string, number>) =>
  Object.entries(counts).filter(([, count]) => count > 0).sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0]));

function JournalStatsRow({ stats }: { stats: JournalStats }) {
  const fromJournal = stats.read.journal ?? 0;
  const fellBack = sumCounts(stats.read) - fromJournal;
  const reasons = sortedCounts(stats.read).filter(([name]) => name !== "journal");
  const hasRead = sumCounts(stats.read) > 0;
  const hasShadow = sumCounts(stats.shadow) > 0;
  if (!hasRead && !hasShadow) return null;
  return (
    <div className="flex min-h-[56px] items-center justify-between gap-6 px-4 py-3">
      <div className="min-w-0 text-[13px] leading-[18px] text-muted-foreground" role="status">
        {hasRead && <div className="text-foreground">{t("Defterden çizilen: {fromJournal} · Kayıtlıya dönen: {fellBack}", { fromJournal, fellBack })}</div>}
        {reasons.length > 0 && <div>{t("Dönüş nedenleri: {reasons}", { reasons: reasons.map(([name, count]) => `${name} ${count}`).join(", ") })}</div>}
        {hasShadow && <div>{t("Karşılaştırma: eşit {equal}, fark {different}", { equal: stats.shadow.equal ?? 0, different: stats.shadow.different ?? 0 })}</div>}
      </div>
      <button className={SETTINGS_BUTTON} onClick={resetJournalStats} type="button">{t("Sıfırla")}</button>
    </div>
  );
}

function JournalSettings() {
  const readOn = useSyncExternalStore(subscribeJournalFlags, journalReadEnabled, () => false);
  const shadowOn = useSyncExternalStore(subscribeJournalFlags, journalShadowReadEnabled, () => false);
  const stats = useSyncExternalStore(subscribeJournalStats, readJournalStats, readJournalStats);
  return (
    <SettingsSection headingId="journal-heading" title={t("Deneysel")} description={t("İstediğin an kapatabilirsin; kapalıyken sohbetler her zaman kayıtlı geçmişle açılır.")}>
      <SettingRow title={t("Sohbetleri yeni kayıttan aç")} description={t("Geçmişi yeni kayıt biçiminden okur. Yeni kayıt eksik ya da farklıysa eskisi gösterilir. Bundan sonra açtığın sohbetlerde geçerlidir.")}>
        <Switch aria-label={t("Sohbetleri yeni kayıttan aç")} checked={readOn} onCheckedChange={(enabled) => writeJournalFlag(JOURNAL_READ_FLAG, enabled)} />
      </SettingRow>
      <SettingRow title={t("Yeni kaydı eskisiyle karşılaştır")} description={t("Ekranda bir şey değişmez; sonuç aşağıdaki sayaca yazılır.")}>
        <Switch aria-label={t("Yeni kaydı eskisiyle karşılaştır")} checked={shadowOn} onCheckedChange={(enabled) => writeJournalFlag(JOURNAL_SHADOW_READ_FLAG, enabled)} />
      </SettingRow>
      <JournalStatsRow stats={stats} />
    </SettingsSection>
  );
}

export function SettingsAdvanced() {
  return <SettingsPage title={t("Gelişmiş")}>
    <DiagnosticsSettings />
    <JournalSettings />
  </SettingsPage>;
}
