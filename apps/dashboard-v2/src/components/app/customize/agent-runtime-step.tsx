import { Check } from "@/components/icons";
import { useBotEnvironment } from "@/components/app/customize/bot-environment";
import { LOCAL_ENV } from "@/lib/connection-client";
import type { AccountStatus, ModelCatalogEntry, Provider } from "@/lib/api";
import { AgentAdvancedStep } from "@/components/app/customize/agent-advanced-step";
import { AgentField, AgentMore, AgentNotice, agentControlClassName } from "@/components/app/customize/agent-dialog-ui";
import { splitLatestModels } from "@/lib/latest-models";
import { ModelNameInput } from "@/components/app/model-name-input";
import { agentAccount } from "@/components/app/customize/agent-dialog-helpers";
import { isNativeOnlyBrand, NATIVE_CHAT_LIMITS, NATIVE_ONLY_USES } from "@/lib/provider-brands";
import type { AgentForm } from "@/components/app/customize/agent-dialog-types";
import { t } from "@amadeus/chat-core/i18n";

const AGENT_BRANDS = ["claude", "codex", "antigravity", "ollama"];
const CLOUD_BRANDS = new Set(["claude", "codex", "antigravity"]);

interface AgentRuntimeStepProps {
  form: AgentForm;
  providers: Provider[];
  accounts: AccountStatus[];
  models: ModelCatalogEntry[];
  catalogState: "idle" | "loading" | "ready" | "error";
  catalogError: string | null;
  providersReady: boolean;
  onChange: (form: AgentForm) => void;
  onRetryCatalog: () => void;
  onRetryProviders: () => void;
}

function changeBrand(form: AgentForm, brand: string, providers: Provider[], onChange: (form: AgentForm) => void): void {
  if (form.brand === brand) return;
  // Native is the only engine of a provider without a CLI. Leaving one gives the choice back: kept, it would be refused
  // on the CLI login of the next brand.
  const engine = isNativeOnlyBrand(brand, providers) ? "native" : isNativeOnlyBrand(form.brand, providers) ? "" : form.engine;
  onChange({ ...form, brand, accountId: "", model: "", engine });
}

function brandCardMeta(provider: Provider, accountCount: number): string {
  if (provider.kind === "local") return t("Yerel · {accountCount} model", { accountCount });
  return t("{accountCount} hesap", { accountCount });
}

function AgentBrandField({ form, providers, accounts, providersReady, onChange, onRetryProviders }: Pick<AgentRuntimeStepProps, "form" | "providers" | "accounts" | "providersReady" | "onChange" | "onRetryProviders">) {
  // An API provider is offered once it has an account to run on.
  const brands = providers.filter((provider) => provider.kind === "api"
    ? form.brand === provider.id || accounts.some((account) => account.brand === provider.id && account.active)
    : AGENT_BRANDS.includes(provider.id) && (provider.kind === "cloud_cli" || provider.kind === "local"));
  const currentBrandMissing = Boolean(form.brand && !brands.some((provider) => provider.id === form.brand));
  return <>
    <AgentField label={t("Sağlayıcı")} mode="group">
      <div className="grid gap-2 sm:grid-cols-3">
        {brands.map((provider) => {
          const accountCount = accounts.filter((account) => account.brand === provider.id && account.active).length;
          return <button aria-pressed={form.brand === provider.id} className={`min-h-16 rounded-xl border px-3 py-2.5 text-left transition-colors ${form.brand === provider.id ? "border-[1.5px] border-[var(--customize-accent)] bg-[var(--customize-panel)]" : "border-[var(--customize-border)] bg-[var(--customize-input)] hover:bg-white/[0.03]"}`} key={provider.id} onClick={() => changeBrand(form, provider.id, providers, onChange)} type="button">
            <span className="flex items-center justify-between gap-2 text-[13px] font-semibold text-foreground">{provider.label}{form.brand === provider.id && <Check aria-hidden="true" className="size-4 text-[var(--customize-accent)]" />}</span>
            <span className="mt-1 block text-[12px] text-muted-foreground">{brandCardMeta(provider, accountCount)}</span>
          </button>;
        })}
        {currentBrandMissing && <button aria-pressed="true" className="min-h-16 rounded-xl border border-[1.5px] border-[var(--customize-accent)] bg-[var(--customize-panel)] px-3 py-2.5 text-left" disabled type="button"><span className="flex items-center justify-between text-[13px] font-semibold text-foreground">{form.brand}<Check aria-hidden="true" className="size-4 text-[var(--customize-accent)]" /></span><span className="mt-1 block text-[12px] text-muted-foreground">{t("listede yok · kayıtlı değer")}</span></button>}
      </div>
    </AgentField>
    {!providersReady && <AgentNotice>{t("Sağlayıcılar yükleniyor…")}</AgentNotice>}
    {providersReady && brands.length === 0 && <AgentNotice warning>{t("Kullanılabilir Claude, Codex ya da Ollama hesabı yok.")}{" "}<button className="underline" onClick={onRetryProviders} type="button">{t("Tekrar dene")}</button></AgentNotice>}
  </>;
}

function AgentAccountField({ form, accounts, onChange }: Pick<AgentRuntimeStepProps, "form" | "accounts" | "onChange">) {
  const active = accounts.filter((account) => account.brand === form.brand && account.active);
  const selected = accounts.find((account) => account.id === form.accountId && account.brand === form.brand);
  return <AgentField label={t("Hesap")}>
    <select className={agentControlClassName()} onChange={(event) => onChange({ ...form, accountId: event.target.value, model: "" })} value={form.accountId}>
      <option value="">{t("Otomatik · uygun hesap")}</option>
      {active.map((account) => <option key={account.id} value={account.id}>
        {account.id}{account.model ? ` · ${account.model}` : ""}{account.in_cooldown ? t(" · Limitte") : ""}
      </option>)}
      {selected && !selected.active && <option disabled value={selected.id}>{t("{selectedId} · pasif hesap", { selectedId: selected.id })}</option>}
      {form.accountId && !selected && <option disabled value={form.accountId}>{t("{accountId} · hesap bulunamadı", { accountId: form.accountId })}</option>}
    </select>
  </AgentField>;
}

function AgentModelField({ form, providers, models, accounts, catalogState, catalogError, onChange, onRetryCatalog }: Pick<AgentRuntimeStepProps, "form" | "providers" | "models" | "accounts" | "catalogState" | "catalogError" | "onChange" | "onRetryCatalog">) {
  if (isNativeOnlyBrand(form.brand, providers)) {
    const fallback = agentAccount(form, accounts)?.model;
    return <AgentField label={t("Model")}>{(controlId: string) => <ModelNameInput className={`w-full border ${agentControlClassName()}`} error={catalogError} id={controlId} label={t("Model")} models={models}
      onChange={(model) => onChange({ ...form, model })} onRetry={onRetryCatalog} placeholder={fallback ? t("Hesabın varsayılanı · {fallback}", { fallback }) : t("Model seç ya da yaz")} state={catalogState} value={form.model} />}</AgentField>;
  }
  const account = accounts.find((item) => item.id === form.accountId && item.brand === form.brand);
  if (form.brand === "ollama") return <AgentField label={t("Model")} mode="group"><ReadOnlyValue value={account?.model ?? t("Hesap otomatik seçiliyor")} /></AgentField>;
  if (!CLOUD_BRANDS.has(form.brand)) return null;
  const options = models.filter((model) => model.id !== "default");
  const missing = Boolean(form.model && !options.some((model) => model.id === form.model));
  const { latest, rest } = splitLatestModels(options);
  const modelOption = (model: ModelCatalogEntry) => <option key={model.id} value={model.id}>{model.label}</option>;
  return <AgentField label={t("Model")}>
    <select className={agentControlClassName()} onChange={(event) => onChange({ ...form, model: event.target.value })} value={form.model}>
      <option value="">{t("Hesabın varsayılan modeli")}</option>
      {missing && <option disabled value={form.model}>{t("{model} · listede yok (kayıtlı değer)", { model: form.model })}</option>}
      {latest.length > 0 && rest.length > 0 ? <>
        <optgroup label={t("En güncel")}>{latest.map(modelOption)}</optgroup>
        <optgroup label={t("Diğer modeller")}>{rest.map(modelOption)}</optgroup>
      </> : options.map(modelOption)}
    </select>
  </AgentField>;
}

function ModelCatalogStatus({ form, catalogState, catalogError, models, onRetryCatalog }: Pick<AgentRuntimeStepProps, "form" | "catalogState" | "catalogError" | "models" | "onRetryCatalog">) {
  if (!CLOUD_BRANDS.has(form.brand)) return null;
  if (catalogState === "idle") return <AgentNotice warning>{t("Modelleri görmek için bu sağlayıcıdan etkin bir hesap seç ya da ekle.")}</AgentNotice>;
  if (catalogState === "loading") return <AgentNotice>{t("Modeller yükleniyor…")}</AgentNotice>;
  if (catalogState === "error") return <AgentNotice warning>{catalogError ?? t("Modeller alınamadı.")} <button className="underline" onClick={onRetryCatalog} type="button">{t("Tekrar dene")}</button></AgentNotice>;
  return models.filter((model) => model.id !== "default").length === 0
    ? <AgentNotice>{t("Bu hesap için seçilebilecek model gelmedi.")}</AgentNotice> : null;
}

function AgentEngineField({ form, providers, onChange }: Pick<AgentRuntimeStepProps, "form" | "providers" | "onChange">) {
  const nativeOnly = isNativeOnlyBrand(form.brand, providers);
  const options = [{ id: "", label: t("Otomatik") }, { id: "cli", label: t("Kendi programı") }, { id: "native", label: t("Amadeus") }, { id: "bridge", label: t("Köprü") }];
  return <AgentField label={t("Motor")} mode="group">
    <div className="flex w-fit rounded-lg border border-[var(--customize-divider)] bg-[var(--customize-input)] p-1">
      {options.map((option) => <button aria-pressed={form.engine === option.id} disabled={nativeOnly && (option.id === "cli" || option.id === "bridge")} className={`h-[28px] min-w-[76px] rounded-sm px-3 text-[13px] disabled:cursor-default disabled:opacity-40 ${form.engine === option.id ? "bg-[var(--customize-selected)] font-semibold text-foreground" : "font-medium text-muted-foreground hover:text-foreground"}`} key={option.id || "auto"} onClick={() => onChange({ ...form, engine: option.id })} type="button">{option.label}</button>)}
    </div>
    <span className="mt-1 text-[12px] font-normal text-[var(--customize-hint)]">{nativeOnly
      ? t("Bu sağlayıcının kendi programı yok; bot Amadeus motoruyla {NATIVEONLYUSES} çalışır. {NATIVECHATLIMITS}", { NATIVEONLYUSES: NATIVE_ONLY_USES, NATIVECHATLIMITS: NATIVE_CHAT_LIMITS })
      : t("Otomatik çoğu bot için doğrudur. Kendi programı: Claude Code ya da Codex ile çalışır. Amadeus: uygulamanın kendi motoruyla çalışır.")}</span>
    {nativeOnly && (form.engine === "cli" || form.engine === "bridge") && <AgentNotice warning>{t("Kayıtlı motor bu sağlayıcıda çalışmaz; Amadeus'u seç.")}</AgentNotice>}
  </AgentField>;
}

function ReadOnlyValue({ value }: { value: string }) {
  return <div className="flex h-9 items-center rounded-lg border border-[var(--customize-border)] bg-[var(--customize-input)] px-3 text-[13px] text-muted-foreground">{value}</div>;
}

export function AgentRuntimeStep(props: AgentRuntimeStepProps) {
  const { form, providers, accounts, models, catalogState, catalogError, onChange, onRetryCatalog, onRetryProviders } = props;
  const nativeOnly = isNativeOnlyBrand(form.brand, providers);
  const { env } = useBotEnvironment();
  return <div className="grid gap-5">
    <AgentBrandField accounts={accounts} form={form} onChange={onChange} onRetryProviders={onRetryProviders} providers={providers} providersReady={props.providersReady} />
    <div className="grid gap-4 sm:grid-cols-2">
      <AgentAccountField accounts={accounts} form={form} onChange={onChange} />
      <AgentModelField accounts={accounts} catalogError={catalogError} catalogState={catalogState} form={form} models={models} onChange={onChange} onRetryCatalog={onRetryCatalog} providers={providers} />
    </div>
    <ModelCatalogStatus catalogError={catalogError} catalogState={catalogState} form={form} models={models} onRetryCatalog={onRetryCatalog} />
    {form.brand === "ollama" && <AgentNotice>{t("Ollama modeli hesap kaydından gelir; ayrı bot model adı gönderilmez.")}</AgentNotice>}
    <AgentMore changed={form.engine !== (nativeOnly ? "native" : "") || form.allowLocalFallback || Boolean(form.timeoutSeconds || form.maxTurns)}
      open={nativeOnly && (form.engine === "cli" || form.engine === "bridge")} title={t("Motor, yedek ve sınırlar")}>
      <AgentEngineField form={form} onChange={onChange} providers={providers} />
      <div className="flex items-center justify-between gap-4">
        <div><p className="text-[13px] font-medium text-foreground">{t("Yerel yedek")}</p><p className="mt-1 text-[13px] text-muted-foreground">{env === LOCAL_ENV ? t("Hesapların limiti dolunca bu bilgisayardaki Ollama ile devam et.") : t("Hesapların limiti dolunca sunucudaki Ollama ile devam et.")}</p></div>
        <button aria-checked={form.allowLocalFallback} aria-label={t("Yerel yedek")} className={`relative h-5 w-9 shrink-0 rounded-full transition-colors ${form.allowLocalFallback ? "bg-[var(--customize-accent)]" : "bg-[var(--customize-selected)]"}`} onClick={() => onChange({ ...form, allowLocalFallback: !form.allowLocalFallback })} role="switch" type="button"><span className={`absolute top-0.5 size-4 rounded-full bg-[var(--customize-primary-ink)] transition-transform ${form.allowLocalFallback ? "left-[18px]" : "left-0.5"}`} /></button>
      </div>
      <AgentAdvancedStep form={form} onChange={onChange} />
    </AgentMore>
  </div>;
}
