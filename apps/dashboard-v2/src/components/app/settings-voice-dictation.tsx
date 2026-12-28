import { invoke } from "@tauri-apps/api/core";
import { listen, type UnlistenFn } from "@tauri-apps/api/event";
import { useCallback, useEffect, useRef, useState } from "react";
import { SettingRow, SettingSelect, SETTINGS_BUTTON, SettingsSection } from "@/components/app/settings-controls";
import { useConfirm } from "@/components/app/confirm-dialog";
import { locale, t } from "@amadeus/chat-core/i18n";

type VoiceEngine = "apple" | "whisper";
type ModelStatus =
  | { status: "missing" }
  | { status: "verifying" }
  | { status: "downloading"; downloaded: number; total: number }
  | { status: "ready"; path: string; managed: boolean; dictation_active: boolean }
  | { status: "tool_missing" }
  | { status: "unavailable" };

interface DownloadEvent {
  status?: string;
  downloaded?: number;
  total?: number;
  error?: string;
}

const BYTE_UNIT = 1_000_000;
const GIGABYTE = 1_000_000_000;

function formatMegabytes(value: number): string {
  return new Intl.NumberFormat(locale(), { maximumFractionDigits: 0 }).format(value / BYTE_UNIT);
}

function formatGigabytes(value: number): string {
  return new Intl.NumberFormat(locale(), { maximumFractionDigits: 1 }).format(value / GIGABYTE);
}

export function SettingsVoiceDictation() {
  const [engine, setEngine] = useState<VoiceEngine | null>(null);
  const [model, setModel] = useState<ModelStatus | null>(null);
  const [error, setError] = useState<string | null>(null);
  const confirm = useConfirm();
  const modelStatusRequest = useRef(0);

  const refreshModel = useCallback(async () => {
    const requestId = ++modelStatusRequest.current;
    try {
      const nextModel = await invoke<ModelStatus>("whisper_model_status");
      if (requestId === modelStatusRequest.current) setModel(nextModel);
    } catch (statusError) {
      if (requestId === modelStatusRequest.current) {
        setModel({ status: "unavailable" });
        setError(String(statusError));
      }
    }
  }, []);

  useEffect(() => {
    let mounted = true;
    let unlisten: UnlistenFn | undefined;
    let unlistenSession: UnlistenFn | undefined;
    let unlistenVerification: UnlistenFn | undefined;
    void listen<DownloadEvent>("whisper-download", (event) => {
      if (!mounted) return;
      const payload = event.payload;
      if (payload.status === "downloading") {
        setModel({
          status: "downloading",
          downloaded: payload.downloaded ?? 0,
          total: payload.total ?? 1_624_555_275,
        });
        setError(null);
      } else if (payload.status === "error") {
        setError(payload.error ?? t("Whisper modeli indirilemedi."));
        void refreshModel();
      } else {
        void refreshModel();
      }
    }).then((removeListener) => {
      unlisten = removeListener;
      if (!mounted) removeListener();
    }).catch((listenError: unknown) => {
      if (mounted) setError(String(listenError));
    });
    void listen("whisper-session", () => {
      if (mounted) void refreshModel();
    }).then((removeListener) => {
      unlistenSession = removeListener;
      if (!mounted) removeListener();
      else void refreshModel();
    }).catch((listenError: unknown) => {
      if (mounted) setError(String(listenError));
    });
    void listen("whisper-verification", () => {
      if (mounted) void refreshModel();
    }).then((removeListener) => {
      unlistenVerification = removeListener;
      if (!mounted) removeListener();
      else void refreshModel();
    }).catch((listenError: unknown) => {
      if (mounted) setError(String(listenError));
    });
    void invoke<VoiceEngine>("voice_engine_get")
      .then((value) => { if (mounted) setEngine(value); })
      .catch((engineError: unknown) => {
        if (mounted) {
          setEngine("apple");
          setError(String(engineError));
        }
      });
    void refreshModel();
    return () => {
      mounted = false;
      unlisten?.();
      unlistenSession?.();
      unlistenVerification?.();
    };
  }, [refreshModel]);

  const changeEngine = async (nextEngine: VoiceEngine) => {
    setError(null);
    try {
      await invoke("voice_engine_set", { engine: nextEngine });
      setEngine(nextEngine);
    } catch (engineError) {
      setError(String(engineError));
    }
  };

  const downloadModel = async () => {
    setError(null);
    try {
      await invoke("whisper_model_download");
      await refreshModel();
    } catch (downloadError) {
      setError(String(downloadError));
    }
  };

  const cancelDownload = async () => {
    setError(null);
    try {
      await invoke("whisper_model_cancel");
      await refreshModel();
    } catch (cancelError) {
      setError(String(cancelError));
    }
  };

  const deleteModel = async () => {
    const accepted = await confirm({
      title: t("Dikte modeli silinsin mi?"),
      description: t("Whisper modeli (yaklaşık 1,6 GB) bu bilgisayardan silinir. Dikte, yeniden indirene kadar Apple motoruna düşer."),
      confirmLabel: t("Sil"),
      destructive: true,
    });
    if (!accepted) return;
    setError(null);
    try {
      await invoke("whisper_model_delete");
      await refreshModel();
    } catch (deleteError) {
      setError(String(deleteError));
    }
  };

  const downloading = model?.status === "downloading";
  const verifying = model?.status === "verifying";
  const dictationActive = model?.status === "ready" && model.dictation_active;
  const progress = downloading && model.total > 0
    ? Math.min(100, (model.downloaded / model.total) * 100)
    : 0;

  return (
    <SettingsSection headingId="voice-dictation-heading" title={t("Konuşarak yazma")}>
        <SettingRow title={t("Yazıya çeviren")} description={t("Söylediklerini metne kim çevirsin?")}>
          <SettingSelect
            label={t("Dikte motoru")}
            disabled={engine === null || model?.status === "unavailable"}
            onChange={(value) => void changeEngine(value as VoiceEngine)}
            value={engine ?? "apple"}
          >
            <option value="apple">{t("Apple · hazır")}</option>
            <option value="whisper">{t("Whisper")}</option>
          </SettingSelect>
        </SettingRow>

        <SettingRow title={t("Whisper modeli")} description={t("Türkçe-İngilizce karışık konuşmada daha doğru. Bu bilgisayarda çalışır, 1,6 GB.")}>
          <div className="flex w-[220px] shrink-0 items-center justify-end">
            {downloading && model && <div className="flex w-full items-center gap-3">
              <div className="min-w-0 flex-1">
                <div aria-live="polite" className="mb-1 text-right text-[12px] tabular-nums text-muted-foreground" role="status">
                  {t("{downloaded} MB / {total} GB", { downloaded: formatMegabytes(model.downloaded), total: formatGigabytes(model.total) })}
                </div>
                <div
                  aria-label={t("Whisper modeli indirme ilerlemesi")}
                  aria-valuemax={100}
                  aria-valuemin={0}
                  aria-valuenow={Math.round(progress)}
                  className="h-[3px] overflow-hidden rounded-full bg-settings-frame"
                  role="progressbar"
                >
                  <div className="h-full bg-primary transition-[width] duration-200" style={{ width: `${progress}%` }} />
                </div>
              </div>
              <button className="shrink-0 px-1 text-[12px] font-medium text-foreground hover:text-primary" onClick={() => void cancelDownload()} type="button">
                {t("Vazgeç")}
              </button>
            </div>}
            {verifying && <div className="flex w-full items-center justify-end gap-2">
              <span aria-live="polite" className="min-w-0 flex-1 text-right text-[12px] text-muted-foreground" role="status">
                {t("Model doğrulanıyor…")}
              </span>
              <button
                className={SETTINGS_BUTTON}
                disabled
                type="button"
              >{t("İndir")}</button>
              <button
                className={SETTINGS_BUTTON}
                disabled
                type="button"
              >{t("Sil")}</button>
            </div>}
            {model?.status === "ready" && model.managed && <button
              className={SETTINGS_BUTTON}
              disabled={dictationActive || verifying}
              onClick={() => void deleteModel()}
              type="button"
            >{t("Sil")}</button>}
            {model?.status === "ready" && !model.managed && <span className="text-right text-[12px] leading-4 text-muted-foreground">{t("İndirildi")}</span>}
            {model?.status === "missing" && <button
              className={SETTINGS_BUTTON}
              disabled={verifying}
              onClick={() => void downloadModel()}
              type="button"
            >{t("İndir")}</button>}
            {model?.status === "tool_missing" && <button
              className={SETTINGS_BUTTON}
              disabled
              type="button"
            >{t("İndir")}</button>}
            {model === null && <span className="text-[12px] text-muted-foreground">{t("Durum okunuyor…")}</span>}
            {model?.status === "unavailable" && <span className="text-right text-[12px] leading-4 text-muted-foreground">{t("Bu cihazda yok")}</span>}
          </div>
        </SettingRow>

        {model?.status === "missing" && <p className="px-4 py-3 text-[12px] text-muted-foreground">
          {t("Whisper inene kadar konuşman Apple ile yazıya çevrilir.")}
        </p>}
        {verifying && <p className="px-4 py-3 text-[12px] text-muted-foreground">
          {t("Model denetlenirken konuşman Apple ile yazıya çevrilir.")}
        </p>}
        {model?.status === "tool_missing" && <p className="px-4 py-3 text-[12px] text-muted-foreground">
          {t("Uygulamanın bu sürümü Whisper içermiyor. Konuşman Apple ile yazıya çevrilir.")}
        </p>}
        {model?.status === "ready" && !model.managed && <p className="px-4 py-3 text-[12px] text-muted-foreground">
          {t("Bu bilgisayardaki Whisper kurulumu kullanılıyor.")}
        </p>}
        {dictationActive && model?.status === "ready" && model.managed && <p className="px-4 py-3 text-[12px] text-muted-foreground">
          {t("Dikte sürerken model silinemez.")}
        </p>}
        {error && <p className="px-4 py-3 text-[12px] text-error" role="alert">{error}</p>}
    </SettingsSection>
  );
}
