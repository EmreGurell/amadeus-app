import { BrowserLoginsSection } from "@/components/app/settings-browser-logins";
import { BrowserRulesSection } from "@/components/app/settings-browser-rules";
import { ComputerSection } from "@/components/app/settings-computer";
import { HooksSection } from "@/components/app/settings-hooks";
import { SettingsCard, SettingsPage, SettingsFold, ThingsToKnow } from "@/components/app/settings-controls";
import { useSandboxSetting } from "@/hooks/use-sandbox-setting";
import type { SandboxMode, SandboxSetting } from "@/lib/sandbox-setting";
import { t } from "@amadeus/chat-core/i18n";

const CHOICES: { mode: SandboxMode; label: string; line: string }[] = [
  { mode: "off", label: t("Kapalı"), line: t("Komutlar kısıtsız çalışır.") },
  { mode: "auto", label: t("Açık"), line: t("Komutlar korunur; kafes kurulamazsa korumasız çalışır.") },
  { mode: "strict", label: t("Sıkı"), line: t("Komutlar korunur; kafes kurulamazsa komut hiç çalışmaz.") },
];

const TITLE = t("Güvenlik kafesi (deneme)");

const THINGS_TO_KNOW = [
  t("Deneme aşamasında: kazaları ve dikkatsiz komutları durdurur; kararlı bir saldırıyı henüz tam durdurmaz."),
  t("İnternet serbest: kafes ağ bağlantısını kısıtlamaz."),
  t("git init, go install gibi bazı komutlar kafeste çalışmaz; bunlar için sana sorulur."),
  t("Amadeus'un kendi klasöründe çalışan bot için tam koruma değildir."),
  t("Senin kendi API anahtarların (ör. OPENAI_API_KEY) komutlara geçer."),
];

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
  const { state, saving, saveError, choose, reload } = useSandboxSetting();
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
        <div aria-label={t("Güvenlik kafesi kipi")} className="flex shrink-0 rounded-lg border border-settings-frame bg-settings-background p-0.5" role="radiogroup">
          {CHOICES.map(({ mode, label, line }) => (
            <label className="relative flex h-[26px] cursor-pointer items-center rounded-md px-3 text-[13px] text-muted-foreground hover:text-foreground has-[:checked]:bg-settings-frame has-[:checked]:text-foreground has-[:disabled]:cursor-default has-[:disabled]:opacity-50 has-[:focus-visible]:ring-1 has-[:focus-visible]:ring-ring" key={mode} title={line}>
              <input
                aria-label={label}
                checked={value.mode === mode}
                className="absolute inset-0 opacity-0"
                disabled={saving || (mode === "strict" && !value.available)}
                name="sandbox-mode"
                onChange={() => void choose(mode)}
                type="radio"
              />
              {label}
            </label>
          ))}
        </div>
      </div></SettingsCard>
      {saveError && <p className="mt-2 text-[12px] leading-4 text-error-soft" role="alert">{saveError}</p>}
      <ThingsToKnow lines={THINGS_TO_KNOW} />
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
