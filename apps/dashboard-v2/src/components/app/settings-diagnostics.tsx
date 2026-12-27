import { useState } from "react";
import { SettingRow, SETTINGS_BUTTON, SettingsSection } from "@/components/app/settings-controls";
import { invoke } from "@tauri-apps/api/core";
import { t, tServer } from "@amadeus/chat-core/i18n";

type State = { kind: "idle" } | { kind: "busy" } | { kind: "done"; name: string } | { kind: "error"; message: string };

// The diagnostics file (H9.4): made on this Mac, saved to Downloads, sent nowhere.
export function DiagnosticsSettings() {
  const [state, setState] = useState<State>({ kind: "idle" });
  const create = async () => {
    setState({ kind: "busy" });
    try {
      setState({ kind: "done", name: await invoke<string>("diagnostics_export") });
    } catch (error) {
      setState({ kind: "error", message: typeof error === "string" ? tServer(error) : t("Tanı paketi oluşturulamadı") });
    }
  };
  return (
    <SettingsSection headingId="diagnostics-heading" title={t("Sorun giderme")}>
      <SettingRow title={t("Tanı paketi")} description={<>
        {t("Sürümleri, servislerin durumunu ve hata türlerini tek metin dosyasında toplar. Sohbet, bellek, hesap ve anahtar içermez; hiçbir yere gönderilmez.")}
        {state.kind === "done" && <span className="mt-1 block text-success" role="status">{t("İndirilenler klasörüne kaydedildi: {stateName}", { stateName: state.name })}</span>}
        {state.kind === "error" && <span className="mt-1 block text-error" role="alert">{state.message}</span>}
      </>}>
        <button className={SETTINGS_BUTTON} disabled={state.kind === "busy"} onClick={() => { void create(); }} type="button">
          {state.kind === "busy" ? t("Hazırlanıyor…") : t("Oluştur")}
        </button>
      </SettingRow>
    </SettingsSection>
  );
}
