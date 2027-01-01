import { useId, useState, type FormEvent, type ReactNode } from "react";
import { LoaderCircle, Plus, Trash2 } from "@/components/icons";
import { SETTINGS_BUTTON, SETTINGS_INPUT as CONTROL } from "@/components/app/settings-controls";
import { useAgentModelCatalog } from "@/components/app/customize/use-agent-model-catalog";
import { ModelNameInput } from "@/components/app/model-name-input";
import { accountErrorMessage, nextAccountId, type ApiAccountInput } from "@/hooks/use-accounts";
import { NATIVE_CHAT_LIMITS, NATIVE_ONLY_USES } from "@/lib/provider-brands";
import type { AccountStatus, Provider } from "@/lib/api";
import { t } from "@amadeus/chat-core/i18n";

function Field({ label, hint, children }: { label: string; hint?: string; children: (id: string) => ReactNode }) {
  const id = useId();
  return <div className="grid gap-1">
    <label className="text-[12px] font-medium text-muted-foreground" htmlFor={id}>{label}</label>
    {children(id)}
    {hint && <p className="text-[12px] text-muted-foreground">{hint}</p>}
  </div>;
}

// The provider's own default address is not stored, so an account follows it.
function storedBaseUrl(provider: Provider, typed: string): string {
  const url = typed.trim();
  return url === provider.base_url ? "" : url;
}

// The same address in any of the forms the gateway takes: it decides, this only asks for the key in time.
function addressOf(provider: Provider, url: string | null | undefined): string {
  return (url ?? "").trim().replace(/\/+$/, "").replace(/\/chat\/completions$/, "").replace(/\/+$/, "") || provider.base_url || "";
}

function ApiAccountForm({ provider, account, accounts, env, onSave, onClose }: {
  provider: Provider;
  env: string;
  // Absent while adding.
  account?: AccountStatus;
  accounts: AccountStatus[];
  onSave: (input: ApiAccountInput) => Promise<void>;
  onClose: () => void;
}) {
  const [id, setId] = useState(() => account?.id ?? nextAccountId(provider.id, accounts));
  const [baseUrl, setBaseUrl] = useState(account?.base_url || provider.base_url || "");
  const [apiKey, setApiKey] = useState("");
  const [model, setModel] = useState(account?.model ?? "");
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);
  // The list is the account's own, so there is one only once it is saved.
  const catalog = useAgentModelCatalog(Boolean(account), provider.id, account?.id ?? "", account?.active ?? false, true, env);
  const hasKey = account?.auth === "api-key" && Boolean(account.secret_ref);
  const needsUrl = !provider.base_url && !baseUrl.trim();
  // A stored key belongs to the address it was typed for.
  const keyMoves = hasKey && addressOf(provider, baseUrl) !== addressOf(provider, account?.base_url);
  const needsKey = (keyMoves || (Boolean(provider.key_required) && !hasKey)) && !apiKey.trim();

  async function submit(event: FormEvent) {
    event.preventDefault();
    if (saving) return;
    setSaving(true);
    setError(null);
    try {
      await onSave({
        id: id.trim(), base_url: storedBaseUrl(provider, baseUrl), model: model.trim(),
        ...(apiKey.trim() ? { api_key: apiKey.trim() } : {}),
      });
      onClose();
    } catch (cause) {
      setError(accountErrorMessage(cause));
      setSaving(false);
    }
  }

  return <form aria-label={account ? t("{accountId} hesabını düzenle", { accountId: account.id }) : t("{providerLabel} hesabı ekle", { providerLabel: provider.label })} className="grid gap-3 py-3" onSubmit={(event) => void submit(event)}>
    {!account && <Field label={t("Hesap adı")}>{(fieldId) =>
      <input autoComplete="off" className={CONTROL} disabled={saving} id={fieldId} onChange={(event) => setId(event.target.value)} value={id} />}</Field>}
    <Field hint={provider.base_url ? undefined : t("Örnek: http://127.0.0.1:11434/v1")} label={provider.base_url ? t("Taban URL") : t("Taban URL (zorunlu)")}>{(fieldId) =>
      <input autoComplete="off" className={CONTROL} disabled={saving} id={fieldId} inputMode="url" onChange={(event) => setBaseUrl(event.target.value)} placeholder={provider.base_url ?? "https://sunucu/v1"} required={!provider.base_url} spellCheck={false} value={baseUrl} />}</Field>
    <Field hint={keyMoves ? t("Taban URL değişti: anahtarı yeniden yaz.") : hasKey ? t("Anahtar kayıtlı. Taban URL değişirse yeniden yazılmalı.") : undefined} label={provider.key_required || keyMoves ? t("API anahtarı") : t("API anahtarı (isteğe bağlı)")}>{(fieldId) =>
      <input autoComplete="new-password" className={CONTROL} disabled={saving} id={fieldId} onChange={(event) => setApiKey(event.target.value)} placeholder={hasKey && !keyMoves ? t("Kayıtlı · değiştirmek için yenisini yaz") : ""} required={keyMoves} spellCheck={false} type="password" value={apiKey} />}</Field>
    <Field hint={account ? undefined : t("Model listesi hesap kaydedildikten sonra gelir; adı elle de yazabilirsin.")} label={t("Varsayılan model (isteğe bağlı)")}>{(fieldId) =>
      <ModelNameInput className={CONTROL} error={catalog.error} id={fieldId} label={t("Varsayılan model")} models={catalog.models} onChange={setModel} onRetry={catalog.retry} placeholder={t("Model adı")} state={catalog.state} value={model} />}</Field>
    {error && <p className="text-[12px] text-error-soft" role="alert">{error}</p>}
    <div className="flex items-center gap-2">
      <button className={SETTINGS_BUTTON} disabled={saving || !id.trim() || needsUrl || needsKey} type="submit">
        {saving && <LoaderCircle aria-hidden="true" className="animate-spin" size={11} />}{t("Kaydet")}
      </button>
      <button className="h-8 px-2 text-[12px] text-muted-foreground hover:text-foreground" disabled={saving} onClick={onClose} type="button">{t("Vazgeç")}</button>
    </div>
  </form>;
}

function accountSummary(provider: Provider, account: AccountStatus): string {
  const key = account.auth === "api-key" && account.secret_ref ? t("Anahtar kayıtlı") : t("Anahtarsız");
  return [account.base_url || provider.base_url, key, account.model].filter(Boolean).join(" · ");
}

// The accounts of a provider without a CLI: an address and, where it asks for one, an API key.
export function ApiAccounts({ provider, accounts, env = "local", errors, onCreate, onUpdate, onRemove }: {
  provider: Provider;
  // The environment these accounts belong to; their model lists are asked there.
  env?: string;
  accounts: AccountStatus[];
  errors: Record<string, string>;
  onCreate: (input: ApiAccountInput) => Promise<void>;
  onUpdate: (input: ApiAccountInput) => Promise<void>;
  onRemove: (id: string) => void;
}) {
  const [form, setForm] = useState<{ accountId: string | null } | null>(accounts.length === 0 ? { accountId: null } : null);
  const close = () => setForm(null);
  return <div className="mr-4 ml-[52px] border-t border-settings-row-divider">
    <p className="pt-2 text-[12px] text-muted-foreground">{t("Bu hesapla çalışan botlar {NATIVEONLYUSES} kullanılır. {NATIVECHATLIMITS}", { NATIVEONLYUSES: NATIVE_ONLY_USES, NATIVECHATLIMITS: NATIVE_CHAT_LIMITS })}</p>
    {accounts.map((account) => <div className="border-b border-settings-row-divider last:border-b-0" key={account.id}>
      <div className="flex min-h-11 flex-wrap items-center justify-between gap-x-3 gap-y-1 py-2">
        <div className="flex min-w-0 flex-1 items-center gap-2.5">
          <span aria-hidden="true" className={`size-1.5 shrink-0 rounded-full ${account.active ? "bg-success" : "bg-text-dim"}`} />
          <div className="min-w-0">
            <div className="break-all text-[12px] text-foreground">{account.id}</div>
            <div className="break-all text-[12px] text-muted-foreground">{accountSummary(provider, account)}</div>
          </div>
        </div>
        <div className="flex shrink-0 items-center gap-3">
          <span className={`text-[12px] ${account.active ? "text-success" : "text-muted-foreground"}`}>{account.active ? t("aktif") : t("pasif")}</span>
          <button aria-label={t("{accountId} hesabını düzenle", { accountId: account.id })} className="text-[12px] text-muted-foreground hover:text-foreground" onClick={() => setForm({ accountId: account.id })} type="button">{t("Düzenle")}</button>
          <button aria-label={t("{accountId} hesabını sil", { accountId: account.id })} className="flex size-6 items-center justify-center rounded-sm text-muted-foreground hover:bg-surface hover:text-foreground" onClick={() => onRemove(account.id)} type="button"><Trash2 aria-hidden="true" size={13} /></button>
        </div>
      </div>
      {errors[account.id] && <p className="pb-2 pl-4 text-[12px] text-error-soft" role="alert">{errors[account.id]}</p>}
      {form?.accountId === account.id && <ApiAccountForm account={account} accounts={accounts} env={env} onClose={close} onSave={onUpdate} provider={provider} />}
    </div>)}
    {form && form.accountId === null ? <ApiAccountForm accounts={accounts} env={env} onClose={close} onSave={onCreate} provider={provider} />
      : <button className="my-2 inline-flex h-8 items-center gap-1.5 rounded-md text-[12px] font-medium text-foreground hover:underline" onClick={() => setForm({ accountId: null })} type="button"><Plus size={13} />{t("Hesap ekle")}</button>}
  </div>;
}
