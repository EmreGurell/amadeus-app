import { useState, type FormEvent } from "react";
import { X } from "@/components/icons";
import { BotAccess, botsText, saveEach, useBotChoices } from "@/components/app/settings-bot-access";
import { SETTINGS_BUTTON, SETTINGS_INPUT, SettingsCard, SettingsFold, ThingsToKnow } from "@/components/app/settings-controls";
import { useBrowserRules } from "@/hooks/use-browser-rules";
import { saveBrowserRule } from "@/lib/browser-rules";
import { t } from "@amadeus/chat-core/i18n";

const TITLE = t("Botun tarayıcısı");
const THINGS_TO_KNOW = [
  t("Yasak, botların tarayıcısında ve sayfa okuma aracında geçerlidir."),
  t("Arama sonuçlarındaki özetler ve botun çalıştırdığı komutlar yasağın dışındadır."),
];

export function BrowserRulesSection() {
  const { state, saving, saveError, change, reload } = useBrowserRules();
  const bots = useBotChoices();
  const [site, setSite] = useState("");
  if (state.kind === "loading" || state.kind === "missing") return null;
  if (state.kind === "error") {
    return <SettingsFold open summary={t("Okunamadı")} title={TITLE} warn>
      <p className="mt-1 text-[12px] text-error-soft" role="alert">{state.text} <button className="ml-2 underline" onClick={() => void reload()} type="button">{t("Tekrar dene")}</button></p>
    </SettingsFold>;
  }
  const { blocked, offAgents } = state.rules;
  const allowed = (id: string) => !offAgents.includes(id);
  const setAll = async (on: boolean) => {
    const ids = bots.map((bot) => bot.id).filter((id) => allowed(id) !== on);
    // Some may have been saved before one failed.
    if (!await change(() => saveEach(ids, (agent) => saveBrowserRule({ agent, allowed: on })))) void reload();
  };
  const add = async (event: FormEvent) => {
    event.preventDefault();
    if (site.trim() && await change(() => saveBrowserRule({ site: site.trim(), blocked: true }))) setSite("");
  };
  return (
    <SettingsFold description={t("Botların internette gezdiği ayrı tarayıcı.")} summary={[botsText(bots, allowed), blocked.length > 0 && t("{n} yasak site", { n: blocked.length })].filter(Boolean).join(" · ")} title={TITLE}>
      <SettingsCard>
        <BotAccess allowed={allowed} bots={bots} onAll={() => void setAll(true)} onChange={(agent, on) => void change(() => saveBrowserRule({ agent, allowed: on }))} onNone={() => void setAll(false)} saving={saving} />
        <div className="px-4 py-3">
          <h3 className="text-[14px] leading-5 text-foreground">{t("Yasak siteler")}</h3>
          <p className="mt-0.5 text-[13px] leading-[18px] text-muted-foreground">{t("Yazdığın site, alt adresleriyle birlikte bütün botlara kapanır.")}</p>
          {blocked.length > 0 && <ul className="mt-2.5 flex flex-wrap gap-2">
            {blocked.map((one) => (
              <li className="flex h-7 max-w-full items-center gap-1 rounded-lg bg-settings-selected pr-1 pl-2.5" key={one}>
                <span className="min-w-0 truncate text-[13px] text-foreground" title={one}>{one}</span>
                <button aria-label={t("{one} yasağını kaldır", { one })} className="flex size-5 shrink-0 items-center justify-center rounded-md text-muted-foreground hover:text-foreground disabled:opacity-50" disabled={saving}
                  onClick={() => void change(() => saveBrowserRule({ site: one, blocked: false }))} type="button"><X aria-hidden="true" size={13} /></button>
              </li>
            ))}
          </ul>}
          <form className="mt-2.5 flex items-center gap-2" onSubmit={(event) => { void add(event); }}>
            <input aria-label={t("Yasaklanacak site")} autoCapitalize="off" autoCorrect="off" className={`${SETTINGS_INPUT} max-w-[300px]`}
              onChange={(event) => setSite(event.target.value)} placeholder="ornek.com" spellCheck={false} value={site} />
            <button className={SETTINGS_BUTTON} disabled={saving || !site.trim()} type="submit">{t("Yasakla")}</button>
          </form>
        </div>
      </SettingsCard>
      {saveError && <p className="mt-2 text-[12px] leading-4 text-error-soft" role="alert">{saveError}</p>}
      <ThingsToKnow lines={THINGS_TO_KNOW} />
    </SettingsFold>
  );
}
