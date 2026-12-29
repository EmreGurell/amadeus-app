import { SETTINGS_BUTTON, SettingsSection } from "@/components/app/settings-controls";
import { useCliUpdates } from "@/hooks/use-cli-updates";
import { cliToolLabels, type CliToolStatus } from "@/lib/cli-updates";
import { t } from "@amadeus/chat-core/i18n";

const UNKNOWN_VERSION = t("bilinmiyor");

function statusView(tool: CliToolStatus): { text: string; color: string } {
  const latest = tool.latest_version ?? "";
  switch (tool.state) {
    case "up_to_date": return { text: t("Güncel"), color: "text-success" };
    case "waiting": return { text: t("{latest} bekleniyor (yayımlandıktan 24 saat sonra kurulur)", { latest }), color: "text-warning" };
    case "busy": return { text: tool.managed ? t("{latest} hazır, süren iş bitince kurulacak", { latest }) : t("Süren iş var; bitince yeniden dene"), color: "text-warning" };
    case "unmanaged": return { text: tool.can_install ? t("Kendiliğinden güncellenmez") : t("Bu kurulum Amadeus tarafından güncellenmiyor"), color: "text-muted-foreground" };
    case "error": return { text: tool.reason ? t("Güncellenemedi: {reason}", { reason: tool.reason }) : t("Güncellenemedi"), color: "text-error-soft" };
    default: return { text: t("Henüz denetlenmedi"), color: "text-muted-foreground" };
  }
}

function ToolRow({ tool, busy, installing, onInstall }: { tool: CliToolStatus; busy: boolean; installing: boolean; onInstall: () => void }) {
  const status = statusView(tool);
  return (
    <div className="flex min-h-[52px] items-center justify-between gap-4 px-4 py-2" data-cli-tool={tool.tool}>
      <div className="min-w-0 shrink-0">
        <div className="text-[13px] leading-[18px] text-foreground">{cliToolLabels[tool.tool] ?? tool.tool}</div>
        <div className="text-[12px] leading-4 text-muted-foreground">{t("Sürüm {installedversion}", { installedversion: tool.installed_version || UNKNOWN_VERSION })}</div>
      </div>
      <div className="flex min-w-0 items-center gap-3">
        <p className={`min-w-0 text-right text-[12px] leading-4 ${status.color}`} data-cli-status={tool.state}>{status.text}</p>
        {tool.can_install && <button className={`${SETTINGS_BUTTON} shrink-0`} disabled={busy} onClick={onInstall} type="button">{installing ? t("Güncelleniyor…") : t("Güncelle")}</button>}
      </div>
    </div>
  );
}

export function CliUpdatesView({ updates }: { updates: ReturnType<typeof useCliUpdates> }) {
  const { state, checking, installing, checkError, check, install, reload } = updates;
  if (state.kind === "loading" || state.kind === "missing") return null;
  if (state.kind === "error") {
    return <p className="text-[13px] text-error-soft" role="alert">{t("Claude ve Codex sürümleri alınamadı")}{" "}<button className="ml-2 underline" onClick={() => void reload()} type="button">{t("Tekrar dene")}</button></p>;
  }
  if (!state.value.enabled) return <p className="text-[13px] text-muted-foreground">{t("Otomatik güncelleme kapalı.")}</p>;
  return <>
    <div className="divide-y divide-settings-row-divider rounded-xl border border-settings-row-divider bg-settings-strip">
      {state.value.tools.map((tool) => <ToolRow key={tool.tool} tool={tool} busy={checking} installing={installing === tool.tool} onInstall={() => void install(tool.tool)} />)}
    </div>
    <div className="mt-3 flex items-center gap-3">
      <button className={SETTINGS_BUTTON} disabled={checking} onClick={() => void check()} type="button">
        {checking && !installing ? t("Denetleniyor…") : t("Şimdi denetle")}
      </button>
      {checkError && <p className="text-[12px] text-error-soft" role="alert">{checkError}</p>}
    </div>
  </>;
}

export function CliUpdatesSection() {
  const updates = useCliUpdates();
  if (updates.state.kind === "loading" || updates.state.kind === "missing") return null;
  return (
    <SettingsSection bare description={t("Claude ve Codex programları kendiliğinden güncellenir; yeni modeller bununla gelir.")} title={t("Claude ve Codex sürümleri")}>
      <CliUpdatesView updates={updates} />
    </SettingsSection>
  );
}
