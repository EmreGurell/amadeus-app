import { SettingRow, SettingSelect, SETTINGS_INPUT } from "@/components/app/settings-controls";
import { COMPACTION_MAIN, useCompactionModel } from "@/hooks/use-compaction-model";
import { sourceModelKey } from "@/hooks/use-search-settings";
import { formatContextTokens } from "@/lib/context-usage";
import { t } from "@amadeus/chat-core/i18n";

// Which model writes a native chat's compaction summary (H3.2a). Nothing chosen: the chat's own model, as before.
export function CompactionModelRow() {
  const settings = useCompactionModel();
  const { state, choices } = settings;
  const configured = state?.configured ?? null;
  const missing = configured && !settings.selected;
  const leaves = configured ? (settings.selected?.leaves_machine ?? state?.leaves_machine) : false;
  const modelWindow = state?.window_source === "model" ? state.context_window : undefined;
  return <SettingRow stacked title={t("Sıkıştırma modeli")}
    description={t("Bağlam dolduğunda konuşmanın özetini bu model yazar; olmazsa ana model yazar. Claude ve Codex sohbetlerinde geçerli değildir: onlar özeti kendileri yazar.")}>
    <SettingSelect className="w-full" label={t("Sıkıştırma modeli")} value={settings.value}
      disabled={state === null || !state.available || settings.saving} onChange={(value) => void settings.change(value)}>
      <option value={COMPACTION_MAIN}>{t("Ana modeli kullan")}</option>
      {missing && <option disabled value={sourceModelKey(configured)}>{configured.model} · {configured.account_id}</option>}
      {choices.map((choice) => <option key={sourceModelKey(choice)} value={sourceModelKey(choice)}>
        {choice.model} · {choice.account_id}{choice.leaves_machine ? t(" · bulut") : ""}
      </option>)}
    </SettingSelect>
    {configured && <label className="mt-2 block text-[12px] leading-4 text-muted-foreground">
      {t("Bağlam penceresi (token)")}
      <input aria-label={t("Sıkıştırma modelinin bağlam penceresi")} className={`${SETTINGS_INPUT} mt-1`} disabled={settings.saving} inputMode="numeric"
        onBlur={() => void settings.saveWindow()} onChange={(event) => settings.setWindowText(event.target.value)}
        onKeyDown={(event) => { if (event.key === "Enter") void settings.saveWindow(); }}
        placeholder={modelWindow ? t("Model bilgisi: {contextTokens}", { contextTokens: formatContextTokens(modelWindow) }) : t("ör. 32768")} spellCheck={false} value={settings.windowText} />
    </label>}
    {configured && state?.window_source !== "model" && <p className="mt-1.5 text-[12px] leading-4 text-muted-foreground">
      {t("Pencere bilinmiyorsa girilmesi gerekir; girilmezse ana model kullanılır.")}
    </p>}
    {leaves && <p data-compaction-cloud="" className="mt-1.5 text-[12px] leading-4 text-muted-foreground">
      {t("Bu hesap bulutta: özet için konuşmanın tamamı (sistem talimatı ve bellek dahil) bu sağlayıcıya gider.")}
    </p>}
    {state?.status === "ready" && <p className="mt-1.5 text-[12px] leading-4 text-muted-foreground">{t("Hazır")}</p>}
    {state?.problem && <p className="mt-1.5 text-[12px] leading-4 text-error">{state.problem}</p>}
    {state && !state.available && <p className="mt-1.5 text-[12px] leading-4 text-muted-foreground">{t("Bu ayar bu sürümde saklanamıyor.")}</p>}
    {settings.error && <p className="mt-2 text-[12px] leading-4 text-error" role="alert">{settings.error}</p>}
  </SettingRow>;
}
