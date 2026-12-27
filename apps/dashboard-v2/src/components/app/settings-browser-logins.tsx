import { useState } from "react";
import { BotAccess, useBotChoices } from "@/components/app/settings-bot-access";
import { Switch } from "@/components/ui/switch";
import { SettingsFold, SettingsCard, ThingsToKnow } from "@/components/app/settings-controls";
import { useBrowserLogins } from "@/hooks/use-browser-logins";
import { forgetBrowserLogin, saveBrowserLogin, type BrowserLogin } from "@/lib/browser-logins";
import type { Agent } from "@/lib/api";
import { agentFor } from "@/lib/brand-agent";
import { locale, t } from "@amadeus/chat-core/i18n";

const TITLE = t("Kayıtlı site girişleri");

const THINGS_TO_KNOW = [
  t("Girişler bu bilgisayarda şifreli durur; parolan saklanmaz. Bot girişin içeriğini görmez, yalnız siteyi girişli açar."),
  t("Göndermek, silmek, satın almak ve ne yaptığı belli olmayan düğmeler için her zaman sorulur; \"Girerken sor\" kapalıyken de."),
  t("Girişli bir sayfada okuduklarını bot, gezdiği başka bir sitenin adresine yazarak dışarı taşıyabilir. Önemli hesapları yalnız güvendiğin bota aç."),
  t("Unutmak girişi buradan siler; sitenin kendisindeki oturumu kapatmaz."),
  t("Bazı siteler girişi saklanamayan bir yerde tutar ya da süresi dolunca kapatır; o zaman yeniden girmen gerekir."),
];

function day(value: string): string {
  const date = new Date(value);
  return Number.isNaN(date.getTime()) ? "" : date.toLocaleDateString(locale(), { day: "numeric", month: "long", year: "numeric" });
}

const DESCRIPTION = t("Botun tarayıcısında \"Girişimi hatırla\" dediğin siteler. Yalnız seçtiğin botlar kullanır.");

function LoginRow({ login, bots, saving, change }: { login: BrowserLogin; bots: Agent[]; saving: boolean; change: ReturnType<typeof useBrowserLogins>["change"] }) {
  // One the list does not know (a deleted bot) can still be taken away.
  const all = [...bots, ...login.agents.filter((id) => !bots.some((bot) => bot.id === id)).map((id) => agentFor<Agent>([], id))];
  const facts = [day(login.savedAt) && t("Kaydedildi: {day}", { day: day(login.savedAt) }), login.usedAt && day(login.usedAt) && t("Son kullanım: {day}", { day: day(login.usedAt) })].filter(Boolean);
  return (
    <li>
      <div className="flex items-center gap-4 px-4 pt-3">
        <span className="min-w-0 flex-1">
          <span className="block break-words text-[13px] font-medium leading-4 text-foreground">{login.site}</span>
          <span className="block text-[12px] leading-4 text-muted-foreground">{facts.join(" · ")}</span>
        </span>
        <label className="flex shrink-0 items-center gap-2 text-[12px] text-muted-foreground">{t("Girerken sor")}
          <Switch aria-label={t("{site}: girerken sor", { site: login.site })} checked={login.ask} disabled={saving} onCheckedChange={(ask) => void change(() => saveBrowserLogin(login.site, { ask }))} />
        </label>
        <button aria-label={t("{site} girişini unut", { site: login.site })} className="shrink-0 text-[13px] text-error-soft hover:underline disabled:opacity-50" disabled={saving}
          onClick={() => void change(() => forgetBrowserLogin(login.site))} type="button">{t("Unut")}</button>
      </div>
      <BotAccess allowed={(id) => login.agents.includes(id)} bots={all} onChange={(agent, allowed) => void change(() => saveBrowserLogin(login.site, { agent, allowed }))} saving={saving} />
    </li>
  );
}

function ForgetAll({ saving, onForget }: { saving: boolean; onForget: () => void }) {
  const [sure, setSure] = useState(false);
  if (!sure) return <button className="mt-2 text-[12px] text-error-soft underline disabled:opacity-50" disabled={saving} onClick={() => setSure(true)} type="button">{t("Hepsini unut")}</button>;
  return (
    <p className="mt-2 flex items-center gap-3 text-[12px] text-foreground">{t("Bütün kayıtlı girişler silinsin mi?")}
      <button className="text-error-soft underline disabled:opacity-50" disabled={saving} onClick={() => { setSure(false); onForget(); }} type="button">{t("Evet, sil")}</button>
      <button className="underline" onClick={() => setSure(false)} type="button">{t("Vazgeç")}</button>
    </p>
  );
}

export function BrowserLoginsSection() {
  const { state, saving, saveError, change, reload } = useBrowserLogins();
  const bots = useBotChoices();
  if (state.kind === "loading" || state.kind === "missing") return null;
  // Logins are only ever added from the bot's browser, so an empty list has nothing to offer here.
  if (state.kind === "ready" && state.logins.length === 0 && !saveError) return null;
  const forgetAll = <ForgetAll saving={saving} onForget={() => void change(() => forgetBrowserLogin(null))} />;
  return (
    <SettingsFold description={DESCRIPTION} open={state.kind === "error"} summary={state.kind === "error" ? t("Okunamadı") : t("{n} site", { n: state.logins.length })} title={TITLE} warn={state.kind === "error"}>
      {state.kind === "error" ? <>
        <p className="text-[12px] text-error-soft" role="alert">{state.text} <button className="ml-2 underline" onClick={() => void reload()} type="button">{t("Tekrar dene")}</button></p>
        {forgetAll}
      </> : <>
        <SettingsCard><ul className="divide-y divide-settings-row-divider">
          {state.logins.map((login) => <LoginRow bots={bots} change={change} key={login.site} login={login} saving={saving} />)}
        </ul></SettingsCard>
        {forgetAll}
      </>}
      {saveError && <p className="mt-2 text-[12px] leading-4 text-error-soft" role="alert">{saveError}</p>}
      <ThingsToKnow lines={THINGS_TO_KNOW} />
    </SettingsFold>
  );
}
