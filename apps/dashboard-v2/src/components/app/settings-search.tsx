import { LoaderCircle } from "@/components/icons";
import { SettingRow, SettingSelect, SettingsPage, SettingsSection } from "@/components/app/settings-controls";
import { CompactionModelRow } from "@/components/app/settings-compaction";
import { EMBEDDING_OFF, SUMMARY_AUTOMATIC, sourceModelKey, useSearchSettings } from "@/hooks/use-search-settings";
import { t } from "@amadeus/chat-core/i18n";

type SearchSettings = ReturnType<typeof useSearchSettings>;

function RowError({ error }: { error?: string | null }) {
  return error ? <p className="mt-2 text-[12px] leading-4 text-error" role="alert">{error}</p> : null;
}

function EmbeddingProgress({ settings }: { settings: SearchSettings }) {
  const progress = settings.embedding?.progress;
  if (settings.embedding?.effective.source !== "configured") return null;
  const failed = Boolean(settings.embedding.last_error);
  const label = failed ? t("Beklemede") : settings.processing ? t("Kaynaklar hazırlanıyor…") : t("Hazır");
  return <div className="mt-1.5 flex items-center gap-1.5 text-[12px] leading-4 text-muted-foreground" role="status">
    {settings.processing && !failed ? <LoaderCircle aria-hidden="true" className="size-3 shrink-0 animate-spin" /> : <span aria-hidden="true" className={`size-1.5 shrink-0 rounded-full ${failed ? "bg-text-dim" : "bg-success"}`} />}
    <span>{label}{progress && t(" · {indexed} / {total} parça hazır", { indexed: progress.indexed, total: progress.total })}</span>
  </div>;
}

function EmbeddingRow({ settings }: { settings: SearchSettings }) {
  const configured = settings.embedding?.configured;
  const missing = configured && !settings.embeddingModels?.some((model) => sourceModelKey(model) === sourceModelKey(configured));
  return <SettingRow stacked title={t("Anlama göre ara")} description={t("Aynı kelime geçmese de ilgili kaynağı bulur. Kapalıyken yalnız kelimeler aranır.")}>
    {settings.embeddingModels?.length === 0 ? <p className="text-[12px] leading-4 text-muted-foreground">
      {t("Bunun için bu bilgisayara küçük bir model kurulmalı. Ollama kuruluysa Terminal'e şunu yaz:")}{" "}<code>{t("ollama pull bge-m3")}</code>
      {configured && <button className="mt-2 block text-foreground disabled:opacity-50" disabled={settings.embeddingSaving} onClick={() => void settings.changeEmbedding(EMBEDDING_OFF)} type="button">{t("Kapat")}</button>}
    </p> : <SettingSelect className="w-full" label={t("Anlam araması modeli")} value={settings.embeddingValue}
      disabled={settings.embedding === null || settings.embeddingSaving} onChange={(value) => void settings.changeEmbedding(value)}>
      <option value={EMBEDDING_OFF}>{t("Kapalı")}</option>
      {missing && <option disabled value={sourceModelKey(configured)}>{t("{model} · Ollama", { model: configured.model })}</option>}
      {settings.embeddingModels?.map((model) => <option key={sourceModelKey(model)} value={sourceModelKey(model)}>{t("{model} · Ollama", { model: model.model })}</option>)}
    </SettingSelect>}
    <EmbeddingProgress settings={settings} />
    <RowError error={settings.embeddingError} />
    <RowError error={settings.embedding?.last_error} />
  </SettingRow>;
}

function SummaryRow({ settings }: { settings: SearchSettings }) {
  const configured = settings.summary?.configured;
  const missing = configured && !settings.summaryModels.some((model) => sourceModelKey(model) === sourceModelKey(configured));
  return <SettingRow stacked title={t("Özet modeli")} description={t("Kaynakları kısa özetlerle tanıtır. Otomatik seçim uygun bir sohbet modeli kullanır.")}>
    <SettingSelect className="w-full" label={t("Özet modeli")} value={settings.summaryValue} disabled={settings.summary === null || settings.summarySaving} onChange={(value) => void settings.changeSummary(value)}>
      <option value={SUMMARY_AUTOMATIC}>{t("Otomatik")}</option>
      {missing && <option disabled value={sourceModelKey(configured)}>{configured.model}</option>}
      {settings.summaryModels.map((model) => <option key={sourceModelKey(model)} value={sourceModelKey(model)}>{model.model} · {model.brand === "ollama" ? t("Ollama") : t("Claude")}</option>)}
    </SettingSelect>
    {settings.summaryValue === SUMMARY_AUTOMATIC && settings.summary && settings.summary.effective.source !== "unavailable" && <p className="mt-1.5 text-[12px] leading-4 text-muted-foreground">
      {t("Şu an: {part}", { part: settings.summary.effective.source === "none" ? t("yok (özetler beklemede)") : settings.summary.effective.model })}
    </p>}
    <RowError error={settings.summaryError} />
  </SettingRow>;
}

export function SettingsSearch() {
  const settings = useSearchSettings();
  return <SettingsPage title={t("Arama")} description={t("Kaynaklarda arama ve sohbet sıkıştırması için isteğe bağlı modeller. Hiçbiri bağlı değilse her şey yerleşik yöntemle ya da sohbetin kendi modeliyle çalışır.")}>
    <SettingsSection headingId="source-search-heading" title={t("Kaynak araması")}>
      <EmbeddingRow settings={settings} />
      <SummaryRow settings={settings} />
    </SettingsSection>
    <SettingsSection headingId="chat-compaction-heading" title={t("Sohbet")}>
      <CompactionModelRow />
    </SettingsSection>
  </SettingsPage>;
}
