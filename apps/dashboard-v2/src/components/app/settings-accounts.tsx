import { useState, type Dispatch, type FormEvent, type ReactNode, type SetStateAction } from "react";
import { openUrl as openExternalUrl } from "@tauri-apps/plugin-opener";
import { Check, Copy, ExternalLink, LoaderCircle, Plus, Trash2 } from "@/components/icons";
import {
  DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuSeparator, DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import {
  AntigravityLogoIcon, ClaudeLogoIcon, CodexBrandLogoIcon, CursorLogoIcon,
  GitHubCopilotLogoIcon, GrokLogoIcon, MoreDotsIcon, OllamaLogoIcon, OpenRouterLogoIcon,
} from "@/components/app/icons";
import { SETTINGS_BUTTON, SettingsCard, SettingsPage, SettingsSection } from "@/components/app/settings-controls";
import { useConfirm } from "@/components/app/confirm-dialog";
import { ApiAccounts } from "@/components/app/settings-api-accounts";
import { CliUpdatesSection } from "@/components/app/settings-cli-updates";
import { EnvironmentSelect, environmentUsable } from "@/components/app/environment-select";
import { accountErrorMessage, modelIsAdded, runningLoginEnv, useAccounts, type ApiAccountInput, type LoginState, type LoadState } from "@/hooks/use-accounts";
import type { AccountStatus, Provider } from "@/lib/api";
import { LOCAL_ENV, useServers } from "@/lib/connection-client";
import { usesCommandKey } from "@/lib/platform";
import { locale, t, tKey, tServer } from "@amadeus/chat-core/i18n";

function accountStatus(account: AccountStatus): { label: string; dot: string; text: string } {
  if (!account.active) return { label: t("pasif"), dot: "bg-text-dim", text: "text-muted-foreground" };
  if (account.in_cooldown) {
    const minutes = account.cooldown_until
      ? Math.max(0, Math.ceil((new Date(account.cooldown_until).getTime() - Date.now()) / 60_000))
      : null;
    const label = minutes === null ? t("Limitte") : minutes === 0 ? t("az sonra serbest kalır") : t("{minutes} dk sonra serbest kalır", { minutes });
    return { label, dot: "bg-warning", text: "text-warning" };
  }
  return { label: t("aktif"), dot: "bg-success", text: "text-success" };
}

function providerStatus(accounts: AccountStatus[]): { label: string; color: string } | null {
  if (accounts.some((account) => account.in_cooldown)) return { label: t("Limitte"), color: "text-warning" };
  if (accounts.length > 0 && accounts.every((account) => account.active)) {
    return { label: t("Kullanılıyor"), color: "text-success" };
  }
  return null;
}

// The catalog's sign-in hints (login_hint), so the English app shows them translated.
export const LOGIN_HINTS = [
  tKey("Gerçek bir Claude girişi başlatılacak - terminale dokunmadan."),
  tKey("Gerçek bir Codex girişi başlatılacak - terminale dokunmadan."),
  tKey("Bu bilgisayardaki Antigravity girişi kullanılır; giriş yoksa tarayıcıda Google girişi açılır."),
];

export function ProviderLogo({ provider, size = 24 }: { provider: Provider; size?: number }) {
  if (provider.logo_id === "claude") return <ClaudeLogoIcon className="shrink-0" size={size} />;
  if (provider.logo_id === "openai") return <CodexBrandLogoIcon className="shrink-0" size={size} />;
  if (provider.logo_id === "ollama") return <OllamaLogoIcon className="shrink-0" size={size} />;
  if (provider.logo_id === "githubcopilot") return <GitHubCopilotLogoIcon className="shrink-0 text-foreground" size={size} />;
  if (provider.logo_id === "cursor") return <CursorLogoIcon className="shrink-0 text-foreground" size={size} />;
  if (provider.logo_id === "openrouter") return <OpenRouterLogoIcon className="shrink-0" size={size} style={{ color: "var(--brand-openrouter)" }} />;
  if (provider.logo_id === "sparkles") return <GrokLogoIcon className="shrink-0 text-foreground" size={size} />;
  if (provider.logo_id === "rocket") return <AntigravityLogoIcon className="shrink-0" size={size} />;
  // No mark of its own in the app: its initial, drawn so it keeps its proportions at every size.
  return (
    <svg aria-hidden="true" className="shrink-0 text-muted-foreground" height={size} viewBox="0 0 24 24" width={size}>
      <circle className="fill-surface" cx="12" cy="12" r="12" />
      <text dominantBaseline="central" fill="currentColor" fontSize="13" fontWeight="600" textAnchor="middle" x="12" y="12">
        {provider.label.trim().slice(0, 1).toLocaleUpperCase(locale())}
      </text>
    </svg>
  );
}

function AccountRow({ account, label = account.id, error, onDelete }: {
  account: AccountStatus;
  label?: string;
  error?: string;
  onDelete: () => void;
}) {
  const status = accountStatus(account);
  return (
    <div className="border-b border-settings-row-divider last:border-b-0">
      <div className="flex min-h-11 flex-wrap items-center justify-between gap-x-3 gap-y-1 py-2">
        <div className="flex min-w-0 flex-1 items-center gap-2.5">
          <span aria-hidden="true" className={`size-1.5 shrink-0 rounded-full ${status.dot}`} />
          <span className="min-w-0 break-all text-[12px] text-foreground">{label}</span>
        </div>
        <div className="flex shrink-0 items-center gap-3">
          <span className={`text-[12px] ${status.text}`}>{status.label}</span>
          <button aria-label={t("{accountId} hesabını sil", { accountId: account.id })} className="flex size-6 items-center justify-center rounded-sm text-muted-foreground hover:bg-surface hover:text-foreground" onClick={onDelete} type="button">
            <Trash2 aria-hidden="true" size={13} />
          </button>
        </div>
      </div>
      {error && <p className="pb-2 pl-4 text-[12px] text-error-soft" role="alert">{error}</p>}
    </div>
  );
}

function AccountMenu({ provider, count, canManage, busy, onLogin, onClear }: {
  provider: Provider;
  count: number;
  canManage: boolean;
  busy: boolean;
  onLogin: () => void;
  onClear: () => void;
}) {
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <button aria-label={t("{providerLabel} seçenekleri", { providerLabel: provider.label })} className="flex size-7 shrink-0 items-center justify-center rounded-sm text-muted-foreground hover:bg-settings-selected hover:text-foreground" type="button">
          <MoreDotsIcon size={16} />
        </button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="w-48 border border-settings-frame bg-surface-raised text-[12px]" side="bottom">
        {provider.kind === "cloud_cli" && <DropdownMenuItem disabled={busy} onSelect={onLogin}>{t("Yeniden giriş yap")}</DropdownMenuItem>}
        {provider.kind === "cloud_cli" && <DropdownMenuSeparator className="bg-settings-frame" />}
        <DropdownMenuItem disabled={!canManage || count === 0} onSelect={onClear} variant="destructive">
          {t("Tüm hesapları kaldır")}
        </DropdownMenuItem>
      </DropdownMenuContent>
    </DropdownMenu>
  );
}

// The code the CLI waits for. The browser can also finish the login by itself, so this is only for a page that shows one.
function LoginCodeForm({ onSend }: { onSend: (code: string) => Promise<void> }) {
  const [code, setCode] = useState("");
  const [sending, setSending] = useState(false);
  const [error, setError] = useState<string | null>(null);
  async function submit(event: FormEvent) {
    event.preventDefault();
    const value = code.trim();
    if (!value || sending) return;
    setSending(true);
    setError(null);
    try {
      await onSend(value);
      setCode("");
    } catch (cause) {
      setError(accountErrorMessage(cause));
    } finally {
      setSending(false);
    }
  }
  return <form className="mt-3 grid gap-1.5" onSubmit={(event) => void submit(event)}>
    <label className="text-[12px] text-muted-foreground" htmlFor="login-code">{t("Giriş kodu")}</label>
    <p className="text-[12px] text-muted-foreground">{t("Giriş sayfası bir kod gösteriyorsa kodu kopyalayıp buraya yapıştır. Kod göstermiyorsa bir şey yapma, giriş tarayıcıda kendiliğinden biter.")}</p>
    <div className="flex items-center gap-2">
      <input autoComplete="off" className="h-8 min-w-0 flex-1 rounded-md border border-surface bg-transparent px-2 font-mono text-[12px] text-foreground" disabled={sending} id="login-code" onChange={(event) => setCode(event.target.value)} spellCheck={false} type="password" value={code} />
      <button className={SETTINGS_BUTTON} disabled={!code.trim() || sending} type="submit">{sending && <LoaderCircle aria-hidden="true" className="animate-spin" size={11} />}{t("Gönder")}</button>
    </div>
    {error && <p className="text-[12px] text-error-soft" role="alert">{error}</p>}
  </form>;
}

function LoginPanel({ provider, login, copied, hint, remote, onInstall, onCopy, onOpenUrl, onCancel, onSendCode, onRetryFinalize, onDismiss }: {
  provider: Provider;
  login: LoginState;
  copied: boolean;
  hint?: string;
  // The login runs on a server, so a command to install the program is for that server.
  remote: boolean;
  onSendCode: (sessionId: string, code: string) => Promise<void>;
  onInstall: () => void;
  onCopy: (code: string) => void;
  onOpenUrl: (url: string) => void;
  onCancel: (sessionId: string) => void;
  onRetryFinalize: () => void;
  onDismiss: () => void;
}) {
  if (login.kind === "idle" || login.brand !== provider.id) return null;
  // While the program is missing or being installed the text about the login would only be in the way.
  const installing = login.kind === "running" && login.installing;
  if (login.kind === "error" && login.installCommand) hint = undefined;
  return (
    <div className="mr-4 ml-[52px] border-t border-settings-row-divider py-3">
      {hint && !installing && <p className="mb-2 text-[12px] text-muted-foreground">{hint}</p>}
      {login.kind === "starting" && <p className="flex items-center gap-2 text-[12px] text-muted-foreground"><LoaderCircle className="animate-spin" size={13} />{t("Giriş başlatılıyor…")}</p>}
      {login.kind === "finalizing" && <p className="flex items-center gap-2 text-[12px] text-muted-foreground"><LoaderCircle className="animate-spin" size={13} />{t("Hesap kaydediliyor…")}</p>}
      {login.kind === "finalize-failed" && <div className="flex flex-wrap items-center gap-2 text-[12px] text-error-soft" role="alert">
        <span>{t("Hesap kaydedilemedi: {error}", { error: login.error })}</span>
        <button className="underline underline-offset-2 hover:text-error-soft-hover" onClick={onRetryFinalize} type="button">{t("Tekrar dene")}</button>
        <button className="underline underline-offset-2 hover:text-foreground" onClick={onDismiss} type="button">{t("Kapat")}</button>
      </div>}
      {login.kind === "cancelling" && <p className="text-[12px] text-muted-foreground">{t("Giriş iptal ediliyor…")}</p>}
      {login.kind === "running" && <><div className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex min-w-0 flex-1 flex-wrap items-center gap-3">
          {installing ? <span className="flex items-center gap-2 text-[12px] text-muted-foreground" role="status"><LoaderCircle className="animate-spin" size={13} />{t("{provider} kuruluyor, birkaç dakika sürebilir. Bitince giriş kendiliğinden başlar.", { provider: provider.label })}</span>
            : login.authUrl ? <button className={SETTINGS_BUTTON} onClick={() => onOpenUrl(login.authUrl!)} type="button">{t("Tarayıcıda aç")}<ExternalLink size={11} /></button> : <span className="text-[12px] text-muted-foreground">{t("URL bekleniyor…")}</span>}
          {login.userCode && <button aria-label={t("Giriş kodunu kopyala")} className="group flex items-center gap-2 rounded-md border border-surface px-2.5 py-1.5 text-left" onClick={() => onCopy(login.userCode!)} type="button">
            <span className="text-[12px] text-muted-foreground">{t("KOD")}</span><span className="font-mono text-lg font-semibold tracking-[0.12em] text-foreground">{login.userCode}</span><Copy aria-hidden="true" className="text-muted-foreground group-hover:text-foreground" size={12} />
            {copied && <span className="sr-only">{t("Kopyalandı")}</span>}
          </button>}
        </div>
        <button className="text-[12px] text-muted-foreground hover:text-foreground" onClick={() => onCancel(login.sessionId)} type="button">{t("İptal")}</button>
      </div>
      {login.needsCode && !installing && <LoginCodeForm key={login.sessionId} onSend={(code) => onSendCode(login.sessionId, code)} />}</>}
      {login.kind === "done" && <LoginResult color="text-success" onDismiss={onDismiss}>{t("Giriş başarılı, hesap eklendi.")}</LoginResult>}
      {login.kind === "cancelled" && <LoginResult color="text-muted-foreground" onDismiss={onDismiss}>{t("İptal edildi.")}</LoginResult>}
      {login.kind === "error" && login.installCommand && <div className="flex flex-col gap-2 text-[12px]" role="alert">
        <p className="text-foreground">{login.outdated
          ? remote ? t("Sunucudaki {provider} çok eski. Güncelleyince giriş kendiliğinden başlar.", { provider: provider.label })
            : t("Bu bilgisayardaki {provider} çok eski. Güncelleyince giriş kendiliğinden başlar.", { provider: provider.label })
          : t("Önce {provider} programının kurulması gerekiyor. Kurunca giriş kendiliğinden başlar.", { provider: provider.label })}</p>
        {/* The first time the message only says that it is missing; after an installation it says what went wrong. */}
        {login.failedInstall && <p className="text-error-soft">{t("Kurulamadı: {message}", { message: login.message })}</p>}
        <div className="flex items-center gap-3">
          <button className={SETTINGS_BUTTON} onClick={onInstall} type="button">{login.failedInstall ? t("Tekrar dene") : login.outdated ? t("Güncelle") : t("Kur")}</button>
          <button className="text-muted-foreground hover:text-foreground" onClick={onDismiss} type="button">{t("Şimdi değil")}</button>
        </div>
        <details className="text-muted-foreground">
          <summary className="w-fit cursor-pointer hover:text-foreground">{t("Kendim kurmak istiyorum")}</summary>
          <p className="mt-2">{remote ? t("Bu komutu sunucuda çalıştır, sonra yeniden giriş yap. Düğme de aynı komutu çalıştırır.")
            : t("Bu komutu {terminal} çalıştır, sonra yeniden giriş yap. Düğme de aynı komutu çalıştırır.", { terminal: usesCommandKey() ? t("Terminal'de") : t("PowerShell'de") })}</p>
          <div className="mt-2 flex min-w-0 items-center gap-2 rounded-md border border-surface px-2.5 py-1.5">
            <code className="min-w-0 flex-1 select-text overflow-x-auto whitespace-nowrap font-mono text-[12px] text-foreground">{login.installCommand}</code>
            <button className="flex shrink-0 items-center gap-1 text-muted-foreground hover:text-foreground" onClick={() => onCopy(login.installCommand!)} type="button">{copied ? <Check aria-hidden="true" size={12} /> : <Copy aria-hidden="true" size={12} />}{copied ? t("Kopyalandı") : t("Kopyala")}</button>
          </div>
        </details>
      </div>}
      {login.kind === "error" && !login.installCommand && <LoginResult color="text-error-soft" onDismiss={onDismiss}>{t("Hata: {message}", { message: login.message })}</LoginResult>}
    </div>
  );
}

function LoginResult({ color, children, onDismiss }: { color: string; children: ReactNode; onDismiss: () => void }) {
  return <p className={`flex flex-wrap items-center gap-2 text-[12px] ${color}`} role="status">{children}<button className="underline underline-offset-2" onClick={onDismiss} type="button">{t("Tamam")}</button></p>;
}

function OllamaPicker({ models, accounts, pendingModels, busy, onRefresh, onAdd }: {
  models: LoadState<string[]>;
  accounts: AccountStatus[];
  pendingModels: Set<string>;
  busy: boolean;
  onRefresh: () => void;
  onAdd: (model: string) => void;
}) {
  return (
    <div className="border-t border-settings-row-divider py-3">
      <div className="mb-2 flex items-center justify-between">
        <span className={`text-[12px] font-medium ${models.kind === "error" ? "text-muted-foreground" : "text-muted-foreground"}`}>{t("+ Model ekle")}</span>
        {models.kind === "error" && <button className="text-[12px] text-muted-foreground hover:text-foreground" onClick={onRefresh} type="button">{t("Yenile")}</button>}
      </div>
      {models.kind === "loading" && <p className="text-[12px] text-muted-foreground">{t("Modeller yükleniyor…")}</p>}
      {models.kind === "error" && <p className="text-[12px] text-muted-foreground" role="status">{t("Ollama çalışmıyor")}</p>}
      {models.kind === "ready" && models.value.length === 0 && <p className="text-[12px] text-muted-foreground">{t("Yüklü model yok.")}</p>}
      {models.kind === "ready" && models.value.length > 0 && <div className="flex flex-wrap gap-2">
        {models.value.map((model) => {
          const added = modelIsAdded(model, accounts);
          const pending = pendingModels.has(model);
          return <button aria-busy={pending} aria-pressed={added} className="inline-flex h-8 items-center gap-1.5 rounded-md border border-surface px-2 text-[12px] text-muted-foreground hover:bg-settings-selected hover:text-foreground disabled:cursor-default disabled:opacity-60" disabled={added || pending || busy} key={model} onClick={() => onAdd(model)} type="button">
            {added && <Check aria-hidden="true" size={11} />}{model}
          </button>;
        })}
      </div>}
    </div>
  );
}

function ExpandedDetails({ provider, accounts, models, pendingModels, busy, loginBlocked, errors, remote, onAddModel, onAddAccount, onRemove, onRefreshModels }: {
  provider: Provider;
  remote: boolean;
  accounts: AccountStatus[];
  models: LoadState<string[]>;
  pendingModels: Set<string>;
  busy: boolean;
  loginBlocked: boolean;
  errors: Record<string, string>;
  onAddModel: (model: string) => void;
  onAddAccount: () => void;
  onRemove: (id: string) => void;
  onRefreshModels: () => void;
}) {
  return (
    <div className="mr-4 ml-[52px] border-t border-settings-row-divider">
      {accounts.length === 0 && provider.kind === "cloud_cli" && <p className="py-2 text-[12px] text-muted-foreground">{t("Henüz hesap yok")}</p>}
      {accounts.map((account) => <AccountRow
        account={account}
        error={errors[account.id]}
        label={provider.single_login ? remote ? t("Sunucudaki {provider} girişi", { provider: provider.label }) : t("Bu bilgisayardaki {provider} girişi", { provider: provider.label }) : undefined}
        key={account.id}
        onDelete={() => onRemove(account.id)}
      />)}
      {provider.kind === "cloud_cli" ? !(provider.single_login && accounts.length > 0) && <button className="my-2 inline-flex h-8 items-center gap-1.5 rounded-md text-[12px] font-medium text-foreground hover:underline disabled:opacity-40" disabled={busy || loginBlocked} onClick={onAddAccount} type="button"><Plus size={13} />{t("Hesap ekle")}</button> : remote ? null : <OllamaPicker accounts={accounts} busy={busy} models={models} onAdd={onAddModel} onRefresh={onRefreshModels} pendingModels={pendingModels} />}
    </div>
  );
}

interface ProviderCardProps {
  provider: Provider;
  accounts: AccountStatus[];
  models: LoadState<string[]>;
  login: LoginState;
  accountsReady: boolean;
  expanded: boolean;
  busy: boolean;
  errors: Record<string, string>;
  copied: boolean;
  pendingModels: Set<string>;
  // A server's page: Ollama's installed models are this computer's, so they are not offered.
  remote: boolean;
  env: string;
  onSendCode: (sessionId: string, code: string) => Promise<void>;
  onPrimary: () => void;
  onLogin: () => void;
  onCancelLogin: (sessionId: string) => void;
  onRetryFinalize: () => void;
  onDismissLogin: () => void;
  onInstall: () => void;
  onCopy: (code: string) => void;
  onOpenUrl: (url: string) => void;
  onAddModel: (model: string) => void;
  onAddAccount: () => void;
  onRemove: (id: string) => void;
  onClear: () => void;
  onRefreshModels: () => void;
  onCreateApiAccount: (input: ApiAccountInput) => Promise<void>;
  onUpdateApiAccount: (input: ApiAccountInput) => Promise<void>;
}

function ProviderRowHeader({ provider, count, status, subtitle, accountsReady, busy, onPrimary, onLogin, onClear }: {
  provider: Provider;
  count: number;
  status: { label: string; color: string } | null;
  subtitle: string;
  accountsReady: boolean;
  busy: boolean;
  onPrimary: () => void;
  onLogin: () => void;
  onClear: () => void;
}) {
  return (
    <div className="flex min-h-[60px] items-center gap-3 px-4 py-2">
      <ProviderLogo provider={provider} />
      <div className="min-w-0 flex-1">
        <div className="truncate text-[14px] leading-5 text-foreground">{provider.label}</div>
        <div className="truncate text-[12px] leading-4 text-muted-foreground">{subtitle}</div>
      </div>
      {status && <span className={`shrink-0 text-[12px] font-medium ${status.color}`}>{status.label}</span>}
      <button className={SETTINGS_BUTTON} disabled={!accountsReady || (provider.kind === "cloud_cli" && busy)} onClick={onPrimary} type="button">
        {count > 0 ? t("Yönet") : t("Bağlan")}
      </button>
      <AccountMenu busy={busy} canManage={accountsReady} count={count} onClear={onClear} onLogin={onLogin} provider={provider} />
    </div>
  );
}

function ProviderCard(props: ProviderCardProps) {
  const { provider, accounts, models } = props;
  const status = providerStatus(accounts);
  const subtitle = provider.kind === "local"
    ? props.remote ? t("Model havuzu · {accountsLength} model", { accountsLength: accounts.length })
      : models.kind === "error" ? t("Ollama çalışmıyor") : t("Yerel model havuzu · {accountsLength} model", { accountsLength: accounts.length })
    : accounts.length === 0 ? t("Bağlı değil") : t("{accountsLength} hesap bağlı", { accountsLength: accounts.length });
  return (
    <section>
      <ProviderRowHeader accountsReady={props.accountsReady} busy={props.busy || props.login.kind === "finalize-failed"} count={accounts.length} onClear={props.onClear} onLogin={props.onLogin} onPrimary={props.onPrimary} provider={provider} status={status} subtitle={subtitle} />
      {props.errors[provider.id] && <p className="ml-[52px] pb-2 text-[12px] text-error-soft" role="alert">{props.errors[provider.id]}</p>}
      {props.expanded && (provider.kind === "api"
        ? <ApiAccounts accounts={accounts} env={props.env} errors={props.errors} onCreate={props.onCreateApiAccount} onRemove={props.onRemove} onUpdate={props.onUpdateApiAccount} provider={provider} />
        : <ExpandedDetails {...props} loginBlocked={props.login.kind === "finalize-failed"} />)}
      <LoginPanel copied={props.copied} hint={provider.login_hint && !(props.remote && provider.single_login) ? tServer(provider.login_hint) : undefined} login={props.login} onInstall={props.onInstall} onCancel={props.onCancelLogin} onSendCode={props.onSendCode} remote={props.remote} onCopy={props.onCopy} onDismiss={props.onDismissLogin} onOpenUrl={props.onOpenUrl} onRetryFinalize={props.onRetryFinalize} provider={provider} />
    </section>
  );
}

interface AccountViewState {
  expanded: string | null;
  errors: Record<string, string>;
  copied: boolean;
  pendingModels: Set<string>;
}

type AccountViewSetter = Dispatch<SetStateAction<AccountViewState>>;
type AccountsHookState = ReturnType<typeof useAccounts>;

interface AccountViewActions {
  startLogin: (brand: string, install?: boolean) => Promise<void>;
  addModel: (model: string) => Promise<void>;
  requestRemove: (id: string) => Promise<void>;
  requestRemoveAll: (brand: string) => Promise<void>;
  copyCode: (code: string) => Promise<void>;
  openUrl: (url: string) => Promise<void>;
}

function updateViewError(setView: AccountViewSetter, key: string, error?: unknown) {
  setView((current) => {
    const errors = { ...current.errors };
    if (error === undefined) delete errors[key];
    else errors[key] = accountErrorMessage(error);
    return { ...current, errors };
  });
}

async function runAccountAction(setView: AccountViewSetter, key: string, action: () => Promise<void>) {
  updateViewError(setView, key);
  try {
    await action();
  } catch (error) {
    updateViewError(setView, key, error);
  }
}

function useLoginActions(state: AccountsHookState, setView: AccountViewSetter) {
  async function startLogin(brand: string, install = false) {
    setView((current) => ({ ...current, expanded: brand }));
    await runAccountAction(setView, brand, () => state.startLogin(brand, install));
  }

  async function copyCode(code: string) {
    await runAccountAction(setView, "login", async () => {
      await navigator.clipboard.writeText(code);
      setView((current) => ({ ...current, copied: true }));
      window.setTimeout(() => setView((current) => ({ ...current, copied: false })), 1_500);
    });
  }

  async function openUrl(url: string) {
    await runAccountAction(setView, "login", () => openExternalUrl(url));
  }

  return { startLogin, copyCode, openUrl };
}

function useMutationActions(state: AccountsHookState, setView: AccountViewSetter) {
  const confirm = useConfirm();
  const addModel = async (model: string) => {
    setView((current) => ({ ...current, pendingModels: new Set(current.pendingModels).add(model) }));
    try {
      await runAccountAction(setView, "ollama", () => state.addOllamaModel(model));
    } finally {
      setView((current) => {
        const pendingModels = new Set(current.pendingModels);
        pendingModels.delete(model);
        return { ...current, pendingModels };
      });
    }
  };
  const remove = async (id: string) => {
    await runAccountAction(setView, id, () => state.removeAccount(id));
  };
  const removeAll = async (brand: string) => {
    await runAccountAction(setView, brand, () => state.removeBrandAccounts(brand));
  };
  const requestRemove = async (id: string) => {
    updateViewError(setView, id);
    const accepted = await confirm({
      title: t("Hesabı sil"),
      description: t("“{id}” hesabı silinsin mi? Bu işlem geri alınamaz.", { id }),
      confirmLabel: t("Sil"),
    });
    if (accepted) await remove(id);
  };
  const requestRemoveAll = async (brand: string) => {
    const accepted = await confirm({
      title: t("Hesapları kaldır"),
      description: t("Tüm hesaplar kaldırılsın mı?"),
      confirmLabel: t("Kaldır"),
    });
    if (accepted) await removeAll(brand);
  };
  return { addModel, requestRemove, requestRemoveAll };
}

function useAccountActions(state: AccountsHookState, setView: AccountViewSetter): AccountViewActions {
  return { ...useLoginActions(state, setView), ...useMutationActions(state, setView) };
}

function ProviderCards({ state, view, setView, actions, env }: {
  env: string;
  state: AccountsHookState;
  view: AccountViewState;
  setView: AccountViewSetter;
  actions: AccountViewActions;
}) {
  if (state.providers.kind !== "ready") return null;
  const remote = env !== LOCAL_ENV;
  const providers = state.providers.value.filter((provider) => provider.kind !== "coming_soon");
  const accountRows = state.accounts.kind === "ready" ? state.accounts.value : [];
  const busy = state.loginElsewhere || ["starting", "running", "cancelling", "finalizing"].includes(state.login.kind);
  // The ones in use first. A provider the backend lists as coming_soon is not shown until it works.
  const connected = providers.filter((provider) => accountRows.some((account) => account.brand === provider.id));
  const others = providers.filter((provider) => !connected.includes(provider));
  const card = (provider: Provider) => <ProviderCard key={provider.id}
    accounts={accountRows.filter((account) => account.brand === provider.id)}
    accountsReady={state.accounts.kind === "ready"}
    busy={busy}
    copied={view.copied}
    pendingModels={view.pendingModels}
    errors={view.errors}
    expanded={view.expanded === provider.id}
    login={state.login}
    models={state.ollamaModels}
    remote={remote}
    env={env}
    onSendCode={state.sendLoginCode}
    onAddAccount={() => void actions.startLogin(provider.id)}
    onAddModel={(model) => void actions.addModel(model)}
    onCancelLogin={(sessionId) => void state.cancelLogin(provider.id, sessionId)}
    onRetryFinalize={() => void state.retryFinalize()}
    onClear={() => void actions.requestRemoveAll(provider.id)}
    onCopy={(code) => void actions.copyCode(code)}
    onDismissLogin={state.dismissLogin}
    onLogin={() => void actions.startLogin(provider.id)}
    onInstall={() => void actions.startLogin(provider.id, true)}
    onOpenUrl={(url) => void actions.openUrl(url)}
    onPrimary={() => activateProvider(provider, accountRows, view.expanded, setView, actions.startLogin)}
    onRefreshModels={() => void state.refreshOllamaModels()}
    onRemove={(id) => void actions.requestRemove(id)}
    onCreateApiAccount={(input) => state.createApiAccount(provider.id, input)}
    onUpdateApiAccount={(input) => state.updateApiAccount(provider.id, input)}
    provider={provider}
  />;
  return <>
    {connected.length > 0 && <SettingsSection bare title={t("Bağlı")}><SettingsCard>{connected.map(card)}</SettingsCard></SettingsSection>}
    {others.length > 0 && <SettingsSection bare title={connected.length > 0 ? t("Eklenebilir") : t("Sağlayıcı ekle")}><SettingsCard>{others.map(card)}</SettingsCard></SettingsSection>}
  </>;
}

function activateProvider(provider: Provider, accounts: AccountStatus[], expanded: string | null, setView: AccountViewSetter, startLogin: AccountViewActions["startLogin"]) {
  const connected = accounts.some((account) => account.brand === provider.id);
  if (connected || provider.kind !== "cloud_cli") {
    setView((current) => ({ ...current, expanded: expanded === provider.id ? null : provider.id }));
  } else {
    void startLogin(provider.id);
  }
}

function AccountsList({ state, view, setView, actions, env }: {
  env: string;
  state: AccountsHookState;
  view: AccountViewState;
  setView: AccountViewSetter;
  actions: AccountViewActions;
}) {
  const settled = state.providers.kind === "ready" && state.accounts.kind === "ready";
  return (
    <>
      {!settled && <SettingsCard>
        {state.providers.kind === "loading" && <p className="px-4 py-3 text-[12px] text-muted-foreground">{t("Sağlayıcı listesi yükleniyor…")}</p>}
        {state.providers.kind === "error" && <p className="px-4 py-3 text-[12px] text-error-soft" role="alert">{t("Sağlayıcı kataloğu alınamadı")}{" "}<button className="ml-2 underline" onClick={() => void state.refreshProviders()} type="button">{t("Tekrar dene")}</button></p>}
        {state.accounts.kind === "error" && <p className="px-4 py-3 text-[12px] text-error-soft" role="alert">{t("Hesaplar alınamadı")}{" "}<button className="ml-2 underline" onClick={() => void state.refreshAccounts()} type="button">{t("Tekrar dene")}</button></p>}
        {state.accounts.kind === "loading" && <p className="px-4 py-3 text-[12px] text-muted-foreground">{t("Hesaplar yükleniyor…")}</p>}
      </SettingsCard>}
      {state.loginElsewhere && <p className="mb-2 text-[12px] text-muted-foreground" role="status">{t("Başka bir ortamda giriş sürüyor. O bitince burada giriş başlatabilirsin.")}</p>}
      <ProviderCards actions={actions} env={env} setView={setView} state={state} view={view} />
      {view.errors.login && <p className="mt-2 text-[12px] text-error-soft" role="alert">{view.errors.login}</p>}
    </>
  );
}

function ScopedAccounts({ env }: { env: string }) {
  const state = useAccounts(env);
  const [view, setView] = useState<AccountViewState>({ expanded: null, errors: {}, copied: false, pendingModels: new Set() });
  const actions = useAccountActions(state, setView);
  return <>
    <AccountsList actions={actions} env={env} setView={setView} state={state} view={view} />
    {/* Updates of the programs are about this computer only. */}
    {env === LOCAL_ENV && <CliUpdatesSection />}
  </>;
}

export function SettingsAccounts() {
  const { list } = useServers();
  // A login that is still going on keeps its environment: the page opens there.
  const [env, setEnv] = useState(() => runningLoginEnv() ?? LOCAL_ENV);
  return <SettingsPage title={t("Sağlayıcılar")} description={t("Botlarının hangi yapay zekâ servisleriyle çalışacağını seç; her birine hesabını ya da anahtarını bağla.")}>
    <div className="mb-3 flex justify-end"><EnvironmentSelect env={env} label={t("Hesap ortamı")} onChange={setEnv} /></div>
    {/* A new page per environment: nothing of the other one (lists, forms, late answers) carries over. */}
    {environmentUsable(list, env)
      ? <ScopedAccounts env={env} key={env} />
      : <p className="px-1 py-3 text-[13px] text-muted-foreground" role="alert">{t("Bu sunucu kayıtlı değil ya da girişi kapalı. Başka bir ortam seç ya da Sunucular sayfasından giriş yap.")}</p>}
  </SettingsPage>;
}
