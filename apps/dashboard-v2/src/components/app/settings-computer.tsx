import { useState } from "react";
import { X } from "@/components/icons";
import { BotAccess, botsText, saveEach, useBotChoices } from "@/components/app/settings-bot-access";
import { SETTINGS_BUTTON, SettingSelect, SettingsCard, SettingsFold, ThingsToKnow } from "@/components/app/settings-controls";
import { useComputerRules } from "@/hooks/use-computer-rules";
import { saveComputerRule, type ComputerLevel } from "@/lib/computer-rules";
import { t } from "@amadeus/chat-core/i18n";

const TITLE = t("Bilgisayar kullanımı");
const LEVELS: Record<ComputerLevel, string> = { view: t("Yalnız bakabilir"), control: t("Kullanabilir"), blocked: t("Yasak") };
const THINGS_TO_KNOW = [
  t("Ekranın tamamını hiç görmezler; fareni ve öndeki pencereni almazlar."),
  t("Kullanabildiği uygulamada da gönderme, silme gibi adımları ayrıca sorar."),
  t("Tarayıcılar, Terminal, Sistem Ayarları, parola programları, WhatsApp ve Amadeus her zaman kapalıdır."),
  t("Seçili bir bot, başka bir botun yardımcısı olarak da uygulama kullanabilir; uygulama için sana yine sorar."),
];

export function ComputerSection() {
  const { state, apps, saving, saveError, change, reload } = useComputerRules();
  const bots = useBotChoices(state.kind === "ready" ? state.rules.agents : []);
  const [picked, setPicked] = useState("");
  const [level, setLevel] = useState<ComputerLevel>("view");
  if (state.kind === "loading" || state.kind === "missing") return null;
  if (state.kind === "error") {
    return <SettingsFold open summary={t("Okunamadı")} title={TITLE} warn>
      <p className="mt-1 text-[12px] text-error-soft" role="alert">{state.text} <button className="ml-2 underline" onClick={() => void reload()} type="button">{t("Tekrar dene")}</button></p>
    </SettingsFold>;
  }
  const { rules } = state;
  const left = apps.filter((app) => !rules.apps.some((rule) => rule.bundle === app.bundle));
  const choice = left.some((app) => app.bundle === picked) ? picked : "";
  const add = async () => { if (choice && await change(() => saveComputerRule({ app: choice, level }))) setPicked(""); };
  const allowed = (id: string) => rules.agents.includes(id);
  const clear = async () => {
    const ids = bots.map((bot) => bot.id).filter(allowed);
    if (!await change(() => saveEach(ids, (agent) => saveComputerRule({ agent, allowed: false })))) void reload();
  };
  const levels = Object.entries(LEVELS).map(([value, name]) => <option key={value} value={value}>{name}</option>);
  return (
    <SettingsFold description={t("Botların bu bilgisayardaki uygulama pencerelerine bakması ve onları kullanması.")} summary={rules.problem ? t("Şu an çalışmıyor") : rules.agents.length === 0 ? t("Kapalı") : [botsText(bots, allowed), rules.apps.length > 0 && t("{n} uygulama", { n: rules.apps.length })].filter(Boolean).join(" · ")} title={TITLE} warn={Boolean(rules.problem)}>
      {rules.problem && <p className="mb-2 text-[13px] leading-[18px] text-error-soft" role="alert">{t("Şu an çalışmaz: {problem}", { problem: rules.problem })}</p>}
      <SettingsCard>
        {/* No "select all": this reaches the person's own apps, so it is given bot by bot. */}
        <BotAccess allowed={allowed} bots={bots} note={t("Yeni seçilen bot bu yeteneği bir sonraki mesajında kazanır.")} onChange={(agent, on) => void change(() => saveComputerRule({ agent, allowed: on }))} onNone={() => void clear()} saving={saving} />
        <div className="px-4 py-3">
          <h3 className="text-[14px] leading-5 text-foreground">{t("Uygulamalar")}</h3>
          <p className="mt-0.5 text-[13px] leading-[18px] text-muted-foreground">{t("Listede olmayan bir uygulama için bot sohbette sana sorar.")}</p>
          {rules.apps.length > 0 && <ul className="mt-2">
            {rules.apps.map((app) => (
              <li className="flex min-h-10 items-center gap-2" key={app.bundle}>
                <span className="min-w-0 flex-1 truncate text-[13px] text-foreground" title={app.bundle}>{app.name}</span>
                <SettingSelect className="w-[150px]" disabled={saving} label={t("{appName} izni", { appName: app.name })} onChange={(next) => void change(() => saveComputerRule({ app: app.bundle, level: next as ComputerLevel }))} value={app.level}>{levels}</SettingSelect>
                <button aria-label={t("{appName} kuralını kaldır", { appName: app.name })} className="flex size-8 shrink-0 items-center justify-center rounded-lg text-muted-foreground hover:bg-settings-selected hover:text-foreground disabled:opacity-50" disabled={saving}
                  onClick={() => void change(() => saveComputerRule({ app: app.bundle, level: "ask" }))} type="button"><X aria-hidden="true" size={14} /></button>
              </li>
            ))}
          </ul>}
          <div className="mt-2.5 flex flex-wrap items-center gap-2">
            <SettingSelect disabled={saving} label={t("Uygulama")} onChange={setPicked} value={choice}>
              <option value="">{t("Uygulama seç…")}</option>
              {left.map((app) => <option key={app.bundle} value={app.bundle}>{app.name}</option>)}
            </SettingSelect>
            <SettingSelect className="w-[150px]" disabled={saving} label={t("İzin")} onChange={(next) => setLevel(next as ComputerLevel)} value={level}>{levels}</SettingSelect>
            <button className={SETTINGS_BUTTON} disabled={saving || !choice} onClick={() => void add()} type="button">{t("Ekle")}</button>
          </div>
        </div>
      </SettingsCard>
      {saveError && <p className="mt-2 text-[12px] leading-4 text-error-soft" role="alert">{saveError}</p>}
      <ThingsToKnow lines={THINGS_TO_KNOW} />
    </SettingsFold>
  );
}
