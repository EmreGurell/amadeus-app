import { SETTINGS_BUTTON, SettingsCard, SettingsFold, ThingsToKnow } from "@/components/app/settings-controls";
import { useHooksList } from "@/hooks/use-hooks-list";
import type { HooksList, ListedHook } from "@/lib/hooks-list";
import { t } from "@amadeus/chat-core/i18n";

const TITLE = t("Otomatik komutlar");

const EVENT_LABELS: Record<ListedHook["event"], string> = {
  PreToolUse: t("Araçtan önce"),
  PostToolUse: t("Araçtan sonra"),
  Stop: t("Tur sonunda"),
};

const THINGS_TO_KNOW = [
  t("Bu komutlar senin yetkinle, onay kartı olmadan çalışır."),
  t("Komutun çağırdığı betik proje içindeyse bot o betiği değiştirebilir."),
  t("Bir projeyle gelen (depodaki) komutlar çalışmaz; yalnız bu dosyadakiler çalışır."),
  t("Bozulan komut çağrıyı engellemez (\"bozulursa engeller\" yazanlar dışında); sohbette uyarı görürsün."),
  t("Tur sonu komutu, botun yazdığı kodu (ör. testleri) onay kartı olmadan çalıştırabilir; devam en çok 3 kez istenir."),
];

const DESCRIPTION = t("Bot bir aracı çağırmadan önce ya da çağırdıktan sonra çalışan kendi komutların. Önce çalışan komut çağrıyı engelleyebilir; sonra çalışan komut bota ek bilgi verebilir.");

function HookRow({ hook }: { hook: ListedHook }) {
  // A turn's end matches no tool: no matcher to show.
  const facts = [EVENT_LABELS[hook.event], ...(hook.event === "Stop" ? [] : [hook.matcher]), t("{n} sn", { n: hook.timeout_seconds })];
  if (hook.on_failure === "block") facts.push(t("bozulursa engeller"));
  return (
    <li className="px-4 py-3">
      <span className="block break-words text-[13px] font-semibold leading-4 text-foreground">{hook.name}</span>
      <span className="block break-words text-[12px] leading-4 text-muted-foreground">{facts.join(" · ")}</span>
      <code className="mt-1 block truncate font-mono text-[12px] leading-4 text-muted-foreground" title={hook.command}>{hook.command}</code>
    </li>
  );
}

function ListBody({ value }: { value: HooksList }) {
  return (
    <>
      {value.error && <p className="text-[12px] leading-4 text-error-soft" role="alert">{t("Komut dosyası okunamadı: {error}", { error: value.error })}</p>}
      {value.error && <p className="mt-1 select-text break-all font-mono text-[12px] leading-4 text-muted-foreground">{value.path}</p>}
      {value.hooks.length > 0 && (
        <SettingsCard><ul aria-label={t("Komut listesi")} className="divide-y divide-settings-row-divider">
          {value.hooks.map((hook, index) => <HookRow hook={hook} key={index} />)}
        </ul></SettingsCard>
      )}
      {value.invalid.length > 0 && (
        <div className="mt-2 text-[12px] leading-4 text-warning">
          <p>{t("Yüklenmeyen {invalidLength} giriş", { invalidLength: value.invalid.length })}</p>
          <ul className="list-disc space-y-1 break-words pl-5">
            {value.invalid.map((why, index) => <li key={index}>{why}</li>)}
          </ul>
        </div>
      )}
      {value.unsupported.length > 0 && <p className="mt-2 text-[12px] leading-4 text-muted-foreground">{t("Henüz desteklenmeyen olaylar: {unsupported}", { unsupported: value.unsupported.join(", ") })}</p>}
    </>
  );
}

export function HooksSection() {
  const { state, reload } = useHooksList();
  if (state.kind === "loading" || state.kind === "missing") return null;
  if (state.kind === "error") {
    return (
      <SettingsFold description={DESCRIPTION} open summary={t("Okunamadı")} title={TITLE} warn>
        <p className="text-[12px] text-error-soft" role="alert">{t("Komut listesi alınamadı")}{" "}<button className="ml-2 underline" onClick={() => void reload()} type="button">{t("Tekrar dene")}</button></p>
      </SettingsFold>
    );
  }
  const { value } = state;
  const none = !value.error && value.hooks.length === 0 && value.invalid.length === 0 && value.unsupported.length === 0;
  const broken = Boolean(value.error) || value.invalid.length > 0;
  const summary = value.error ? t("Okunamadı") : value.invalid.length > 0 ? t("Yüklenmeyen {invalidLength} giriş", { invalidLength: value.invalid.length })
    : value.hooks.length > 0 ? t("{n} komut", { n: value.hooks.length }) : t("Yok");
  return (
    <SettingsFold description={DESCRIPTION} open={Boolean(value.error)} summary={summary} title={TITLE} warn={broken}>
      {none ? <>
        <p className="text-[13px] leading-[18px] text-muted-foreground">{t("Eklemek için bottan bir taslak iste ve bu dosyaya kendin kaydet; bot bu dosyaya yazamaz.")}</p>
        <p className="mt-1 select-text break-all font-mono text-[12px] leading-4 text-muted-foreground">{value.path}</p>
      </> : <ListBody value={value} />}
      <button className={`${SETTINGS_BUTTON} mt-3`} onClick={() => void reload()} type="button">{t("Yenile")}</button>
      <ThingsToKnow lines={THINGS_TO_KNOW} />
    </SettingsFold>
  );
}
