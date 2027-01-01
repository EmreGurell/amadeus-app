import { useState, type FormEvent } from "react";
import { X } from "@/components/icons";
import { BrowserLoginsSection } from "@/components/app/settings-browser-logins";
import { BrowserRulesSection } from "@/components/app/settings-browser-rules";
import { ComputerSection } from "@/components/app/settings-computer";
import { HooksSection } from "@/components/app/settings-hooks";
import { SETTINGS_BUTTON, SETTINGS_INPUT, SettingsCard, SettingsPage, SettingsFold, ThingsToKnow } from "@/components/app/settings-controls";
import { useSandboxSetting } from "@/hooks/use-sandbox-setting";
import type { SandboxChange, SandboxMode, SandboxNetwork, SandboxSetting } from "@/lib/sandbox-setting";
import { t } from "@amadeus/chat-core/i18n";

const CHOICES: { mode: SandboxMode; label: string; line: string }[] = [
  { mode: "off", label: t("Kapalı"), line: t("Komutlar kısıtsız çalışır.") },
  { mode: "auto", label: t("Açık"), line: t("Komutlar korunur; kafes kurulamazsa korumasız çalışır.") },
  { mode: "strict", label: t("Sıkı"), line: t("Komutlar korunur; kafes kurulamazsa komut hiç çalışmaz.") },
];

const TITLE = t("Güvenlik kafesi (deneme)");

const thingsToKnow = (sitesOnly: boolean) => [
  t("Deneme aşamasında: kazaları ve dikkatsiz komutları durdurur; kararlı bir saldırıyı henüz tam durdurmaz."),
  ...(sitesOnly ? [
    t("Site listesi yalnız botun çalıştırdığı komutlar içindir; botun tarayıcısı ve arama araçları listeye bakmaz."),
    t("Komutlar listedeki bir siteye veri gönderebilir. Yalnız güvendiğin siteleri ekle."),
  ] : [t("İnternet serbest: kafes ağ bağlantısını kısıtlamaz.")]),
  t("git init, go install gibi bazı komutlar kafeste çalışmaz; bunlar için sana sorulur."),
  t("Amadeus'un kendi klasöründe çalışan bot için tam koruma değildir."),
  t("Senin kendi API anahtarların (ör. OPENAI_API_KEY) komutlara geçer."),
];

const NETWORKS: { value: SandboxNetwork; label: string; line: string }[] = [
  { value: "open", label: t("Serbest"), line: t("Komutlar her siteye bağlanabilir.") },
  { value: "sites", label: t("Yalnız liste"), line: t("Komutlar yalnız aşağıdaki sitelere bağlanabilir.") },
];

function Choices<T extends string>({ label, name, options, chosen, disabled, onChoose }: {
  label: string;
  name: string;
  options: { value: T; label: string; line: string }[];
  chosen: T;
  disabled: (value: T) => boolean;
  onChoose: (value: T) => void;
}) {
  return (
    <div aria-label={label} className="flex shrink-0 rounded-lg border border-settings-frame bg-settings-background p-0.5" role="radiogroup">
      {options.map((one) => (
        <label className="relative flex h-[26px] cursor-pointer items-center rounded-md px-3 text-[13px] text-muted-foreground hover:text-foreground has-[:checked]:bg-settings-frame has-[:checked]:text-foreground has-[:disabled]:cursor-default has-[:disabled]:opacity-50 has-[:focus-visible]:ring-1 has-[:focus-visible]:ring-ring" key={one.value} title={one.line}>
          <input aria-label={one.label} checked={chosen === one.value} className="absolute inset-0 opacity-0" disabled={disabled(one.value)} name={name} onChange={() => onChoose(one.value)} type="radio" />
          {one.label}
        </label>
      ))}
    </div>
  );
}

function CommandInternet({ value, saving, change }: { value: SandboxSetting; saving: boolean; change: (next: SandboxChange) => Promise<boolean> }) {
  const [site, setSite] = useState("");
  const network = value.network ?? "open";
  const sites = value.sites ?? [];
  const add = async (event: FormEvent) => {
    event.preventDefault();
    if (site.trim() && await change({ site: site.trim(), allowed: true })) setSite("");
  };
  return (
    <SettingsCard className="mt-3">
      <div className="flex min-h-[56px] flex-wrap items-center justify-between gap-x-6 gap-y-2 px-4 py-3">
        <div className="min-w-0 flex-1 basis-[260px]">
          <h3 className="text-[14px] leading-5 text-foreground">{t("Komutların interneti")}</h3>
          <p className="mt-0.5 text-[13px] leading-[18px] text-muted-foreground" data-sandbox-network-line="">{NETWORKS.find((one) => one.value === network)?.line}{(value.mode === "off" || !value.available) && ` ${t("Bu seçim kafes açıkken geçerlidir.")}`}</p>
        </div>
        <Choices chosen={network} disabled={() => saving} label={t("Komutların interneti")} name="sandbox-network" onChoose={(next) => void change({ network: next })} options={NETWORKS} />
      </div>
      {network === "sites" && <div className="px-4 py-3">
        <h3 className="text-[14px] leading-5 text-foreground">{t("Senin eklediklerin")}</h3>
        <p className="mt-0.5 text-[13px] leading-[18px] text-muted-foreground">{t("Yazdığın site, alt adresleriyle birlikte komutlara açılır.")}</p>
        {sites.length > 0 && <ul className="mt-2.5 flex flex-wrap gap-2">
          {sites.map((one) => (
            <li className="flex h-7 max-w-full items-center gap-1 rounded-lg bg-settings-selected pr-1 pl-2.5" key={one}>
              <span className="min-w-0 truncate text-[13px] text-foreground" title={one}>{one}</span>
              <button aria-label={t("{one} sitesini listeden çıkar", { one })} className="flex size-5 shrink-0 items-center justify-center rounded-md text-muted-foreground hover:text-foreground disabled:opacity-50" disabled={saving}
                onClick={() => void change({ site: one, allowed: false })} type="button"><X aria-hidden="true" size={13} /></button>
            </li>
          ))}
        </ul>}
        <form className="mt-2.5 flex items-center gap-2" onSubmit={(event) => { void add(event); }}>
          <input aria-label={t("Eklenecek site")} autoCapitalize="off" autoCorrect="off" className={`${SETTINGS_INPUT} max-w-[300px]`}
            onChange={(event) => setSite(event.target.value)} placeholder="ornek.com" spellCheck={false} value={site} />
          <button className={SETTINGS_BUTTON} disabled={saving || !site.trim()} type="submit">{t("Ekle")}</button>
        </form>
        {(value.default_sites ?? []).length > 0 && <details className="mt-3 text-[13px] leading-[18px] text-muted-foreground">
          <summary className="cursor-pointer hover:text-foreground">{t("Hep açık olanlar: kod ve paket siteleri ({n})", { n: value.default_sites!.length })}</summary>
          <p className="mt-1.5 break-words">{value.default_sites!.join(", ")}</p>
        </details>}
      </div>}
    </SettingsCard>
  );
}

function statusLine(value: SandboxSetting): string {
  if (!value.available) {
    const reason = value.unavailable_reason ? `: ${value.unavailable_reason}` : "";
    return t("Bu bilgisayarda kullanılamıyor{reason}", { reason });
  }
  return value.mode === "off" ? t("Kapalı") : value.mode === "strict" ? t("Açık (sıkı)") : t("Açık");
}

// The sentence must not promise more than the gateway enforces: with
// -bash-sandbox-keychain=allow the keychain is readable.
function describe(keychainOpen = false): string {
  return t("Botun çalıştırdığı komutlar yalnız izin verdiğin klasörlere yazabilir; {part} Kafesin engellediği bir komut için sana sorulur.", { part: keychainOpen ? t("gizli dosyaları okuyamaz, ama anahtarlık bu kurulumda açık bırakılmış.") : t("gizli dosyaları ve anahtarlığı okuyamaz.") });
}

export function SandboxSection() {
  const { state, saving, saveError, change, reload } = useSandboxSetting();
  if (state.kind === "loading") return null;
  if (state.kind === "missing") {
    return <SettingsFold description={describe()} summary={t("Kullanılamıyor")} title={TITLE}><p className="text-[12px] text-muted-foreground">{t("Bu sürüm desteklemiyor.")}</p></SettingsFold>;
  }
  if (state.kind === "error") {
    return (
      <SettingsFold description={describe()} open summary={t("Okunamadı")} title={TITLE} warn>
        <p className="text-[12px] text-error-soft" role="alert">{t("Güvenlik kafesi ayarı alınamadı")}{" "}<button className="ml-2 underline" onClick={() => void reload()} type="button">{t("Tekrar dene")}</button></p>
      </SettingsFold>
    );
  }
  const value = state.value;
  return (
    <SettingsFold description={describe(value.keychain === "allow")} summary={value.available ? statusLine(value) : t("Kullanılamıyor")} title={TITLE} warn={!value.available}>
      {/* The chosen part already says it; the line is there for what it cannot say. */}
      <p className={value.available && !saving ? "sr-only" : `mb-2 text-[12px] leading-4 ${value.available ? "text-foreground" : "text-warning"}`} role="status">{saving ? t("Kaydediliyor…") : statusLine(value)}</p>
      <SettingsCard><div className="flex min-h-[56px] flex-wrap items-center justify-between gap-x-6 gap-y-2 px-4 py-3">
        <p className="min-w-0 flex-1 basis-[260px] text-[13px] leading-[18px] text-muted-foreground" data-sandbox-line="">{CHOICES.find(({ mode }) => mode === value.mode)?.line}</p>
        <Choices
          chosen={value.mode}
          disabled={(mode) => saving || (mode === "strict" && !value.available)}
          label={t("Güvenlik kafesi kipi")}
          name="sandbox-mode"
          onChoose={(mode) => void change({ mode })}
          options={CHOICES.map(({ mode, label, line }) => ({ value: mode, label, line }))}
        />
      </div></SettingsCard>
      {value.network && <CommandInternet change={change} saving={saving} value={value} />}
      {saveError && <p className="mt-2 text-[12px] leading-4 text-error-soft" role="alert">{saveError}</p>}
      <ThingsToKnow lines={thingsToKnow(value.network === "sites")} />
    </SettingsFold>
  );
}

export function SettingsSecurity() {
  return (
    <SettingsPage description={t("Botların bu bilgisayarda ve internette neler yapabileceğini buradan seç.")} title={t("Güvenlik")}>
      <SettingsCard className="mt-6">
        <SandboxSection />
        <BrowserRulesSection />
        <BrowserLoginsSection />
        <ComputerSection />
        <HooksSection />
      </SettingsCard>
    </SettingsPage>
  );
}
