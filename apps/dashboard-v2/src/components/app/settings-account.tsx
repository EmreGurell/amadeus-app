import { useCallback, useEffect, useId, useState, type FormEvent } from "react";
import { useDesktopAuth } from "@/components/app/auth-boundary";
import { DeviceFlowPanel } from "@/components/app/auth-screen";
import { SettingRow, SettingsSection } from "@/components/app/settings-controls";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover";
import { authProviderClient, useDeviceFlow, useSignInOptions, type AccountView, type AuthProvider } from "@/lib/auth-provider-client";
import { t } from "@amadeus/chat-core/i18n";

function httpStatus(error: unknown): string | null {
  return typeof error === "string" ? /\(HTTP (\d+)\)$/.exec(error)?.[1] ?? null : null;
}

const providerTitles: Record<AuthProvider, string> = { github: "GitHub", google: "Google" };

function ProviderLink({ provider, account, onChange }: { provider: AuthProvider; account: AccountView; onChange: (account: AccountView) => void }) {
  const name = providerTitles[provider];
  // Never show the provider handle: it can be a real name on a screen recording.
  const linked = account.providers.some((item) => item.provider === provider);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [googleReady, setGoogleReady] = useState<boolean | null>(provider === "google" ? null : true);
  const flow = useDeviceFlow(provider, "link", (result) => {
    if (result.status === "linked") void authProviderClient.account().then(onChange, () => {});
  });
  useEffect(() => {
    if (provider !== "google") return;
    let live = true;
    authProviderClient.googleStatus().then((status) => { if (live) setGoogleReady(status.client && status.backend); }, () => { if (live) setGoogleReady(false); });
    return () => { live = false; };
  }, [provider]);
  const open = flow.state.phase !== "idle" && flow.state.phase !== "done";
  const unlink = async () => {
    setBusy(true); setError(null);
    try { onChange(await authProviderClient.unlink(provider)); }
    catch (reason) {
      setError(httpStatus(reason) === "409" ? t("Önce bir parola belirle; yoksa hesaba giriş yolu kalmaz.") : t("Bağlantı kaldırılamadı. Yeniden dene."));
    } finally { setBusy(false); }
  };
  const configure = async () => {
    setBusy(true); setError(null);
    try { await authProviderClient.googleImport(); setGoogleReady(true); }
    catch (reason) {
      setError(httpStatus(reason) === "409" ? t("Sunucuda farklı bir Google istemcisi ayarlı; bu bilgisayarın istemcisi onunla aynı olmalı.") : t("Bu bilgisayarda Google istemcisi bulunamadı ya da kaydedilemedi."));
    }
    finally { setBusy(false); }
  };
  if (googleReady === null) return null;
  // Missing local setup is fixable whether or not the account is linked.
  if (!googleReady) {
    return <SettingRow title={t("{name} ile giriş", { name })} description={error ?? (linked
      ? t("Hesabın Google'a bağlı ama bu bilgisayarda Google girişi ayarlı değil. Bu bilgisayardaki Google istemcisini kullanabilirsin.")
      : t("Google girişi ayarlanmadı. Bu bilgisayardaki Google istemcisini (Gmail bağlantısının kullandığı) kullanabilirsin."))}>
      <div className="flex gap-2">
        <Button variant="settings" className="text-[13px]" disabled={busy} onClick={() => { void configure(); }}>{t("Google girişini ayarla")}</Button>
        {linked && <Button variant="settings" className="text-[13px]" disabled={busy} onClick={() => { void unlink(); }}>{t("Bağlantıyı kaldır")}</Button>}
      </div>
    </SettingRow>;
  }
  return <SettingRow title={t("{name} ile giriş", { name })}
    description={error ?? (linked ? t("Bağlı. Giriş ekranında {name} ile devam edebilirsin.", { name }) : t("{name} hesabını bağlarsan parolasız giriş yapabilirsin.", { name }))}>
    {linked
      ? <Button variant="settings" className="text-[13px]" disabled={busy} onClick={() => { void unlink(); }}>{t("Bağlantıyı kaldır")}</Button>
      : <Popover open={open} onOpenChange={(next) => { if (!next) flow.cancel(); }}>
        <PopoverTrigger asChild><Button variant="settings" className="text-[13px]" disabled={open} onClick={() => { setError(null); void flow.start(); }}>{t("{name}'ı bağla", { name })}</Button></PopoverTrigger>
        <PopoverContent className="auth-popover" aria-label={t("{name} bağlantısı", { name })} onInteractOutside={(event) => { event.preventDefault(); }}>
          <DeviceFlowPanel key={flow.state.phase} provider={provider} flow={flow.state} onCancel={flow.cancel} onRetry={() => { void flow.start(); }} />
        </PopoverContent>
      </Popover>}
  </SettingRow>;
}

function PasswordForm({ account, onDone }: { account: AccountView; onDone: () => void }) {
  const id = useId();
  const [current, setCurrent] = useState("");
  const [password, setPassword] = useState("");
  const [repeat, setRepeat] = useState("");
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const valid = password.length >= 12 && password === repeat && (!account.has_password || current.length > 0);
  const submit = async (event: FormEvent) => {
    event.preventDefault();
    if (!valid || busy) return;
    setBusy(true); setError(null);
    try { await authProviderClient.setPassword(password, account.has_password ? current : null); onDone(); }
    catch (reason) { setError(httpStatus(reason) === "401" ? t("Mevcut parola hatalı.") : t("Parola kaydedilemedi. Yeniden dene.")); }
    finally { setBusy(false); setPassword(""); setRepeat(""); setCurrent(""); }
  };
  return <form className="auth-device-form" noValidate onSubmit={(event) => { void submit(event); }}>
    {account.has_password && <label className="auth-field" htmlFor={`${id}-current`}>{t("Mevcut parola")}
      <Input id={`${id}-current`} type="password" autoComplete="current-password" value={current} disabled={busy} onChange={(event) => setCurrent(event.target.value)} /></label>}
    <label className="auth-field" htmlFor={`${id}-new`}>{t("Yeni parola")}
      <Input id={`${id}-new`} type="password" autoComplete="new-password" maxLength={256} value={password} disabled={busy} onChange={(event) => setPassword(event.target.value)} /></label>
    <label className="auth-field" htmlFor={`${id}-repeat`}>{t("Parola tekrar")}
      <Input id={`${id}-repeat`} type="password" autoComplete="new-password" maxLength={256} value={repeat} disabled={busy} onChange={(event) => setRepeat(event.target.value)} /></label>
    <p className="auth-username-hint">{t("En az 12 karakter; iki alan aynı olmalı.")}</p>
    {error && <p role="alert" className="auth-error">{error}</p>}
    <Button type="submit" className="auth-submit" disabled={!valid || busy}>{t("Kaydet")}</Button>
  </form>;
}

function RenameForm({ current, onDone }: { current: string; onDone: (account: AccountView) => void }) {
  const id = useId();
  const [value, setValue] = useState(current);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const name = value.trim().toLowerCase();
  const valid = /^[a-z0-9][a-z0-9._-]{1,31}$/.test(name) && name !== current;
  const submit = async (event: FormEvent) => {
    event.preventDefault();
    if (!valid || busy) return;
    setBusy(true); setError(null);
    try { onDone(await authProviderClient.rename(name)); }
    catch (reason) {
      setError(httpStatus(reason) === "409" ? t("Bu kullanıcı adı kullanılıyor.") : httpStatus(reason) === "400"
        ? t("Kullanıcı adı 2–32 karakter olmalı; küçük harf, rakam, . _ - kullanabilirsin.") : t("Kullanıcı adı kaydedilemedi. Yeniden dene."));
    } finally { setBusy(false); }
  };
  return <form className="auth-device-form" noValidate onSubmit={(event) => { void submit(event); }}>
    <label className="auth-field" htmlFor={`${id}-username`}>{t("Kullanıcı adı")}
      <Input id={`${id}-username`} autoFocus autoCapitalize="none" spellCheck={false} value={value} disabled={busy} onChange={(event) => { setValue(event.target.value); setError(null); }} /></label>
    <p className="auth-username-hint">{t("Küçük harf, rakam ve . _ - kullanabilirsin.")}</p>
    {error && <p role="alert" className="auth-error">{error}</p>}
    <Button type="submit" className="auth-submit" disabled={!valid || busy}>{t("Kaydet")}</Button>
  </form>;
}

export function SettingsAccount() {
  const auth = useDesktopAuth();
  const [account, setAccount] = useState<AccountView | null>(null);
  const [passwordOpen, setPasswordOpen] = useState(false);
  const [renameOpen, setRenameOpen] = useState(false);
  const userId = auth?.user?.id;
  const setLinkedProviders = auth?.setLinkedProviders;
  const update = useCallback((value: AccountView | null) => {
    const valid = value && Array.isArray(value.providers) ? value : null;
    setAccount(valid);
    if (valid) setLinkedProviders?.(valid.providers.map((item) => item.provider));
  }, [setLinkedProviders]);
  const load = useCallback(() => {
    authProviderClient.account().then(update, () => setAccount(null));
  }, [update]);
  // On this computer nobody signs in, so there is no account to look after.
  const remote = auth?.local === false;
  const options = useSignInOptions(remote);
  useEffect(() => { if (userId && remote) load(); }, [userId, remote, load]);
  const offered = (provider: AuthProvider) => options[provider] || account?.providers.some((item) => item.provider === provider);
  if (!auth?.user) return null;
  return <SettingsSection headingId="account-heading" title={auth.local ? t("Adın") : t("Hesap")}>
    {auth.local
      ? <SettingRow title={auth.user.name} description={t("Hesap açman ya da giriş yapman gerekmez. Sohbetlerin, botların ve notların bu bilgisayarda tutulur.")}>
        <Popover open={renameOpen} onOpenChange={setRenameOpen}>
          <PopoverTrigger asChild><Button variant="settings" className="text-[13px]">{t("Adı değiştir")}</Button></PopoverTrigger>
          <PopoverContent className="auth-popover" aria-label={t("Kullanıcı adı")}>
            <RenameForm current={auth.user.name} onDone={(next) => { setRenameOpen(false); auth.setUsername(next.username); }} />
          </PopoverContent>
        </Popover>
      </SettingRow>
      : <SettingRow title={auth.user.name} description={t("Bağlandığın sunucudaki hesabın.")}>
        <Button variant="settings" className="text-[13px]" disabled={auth.busy} onClick={() => { void auth.logout(); }}>{t("Çıkış yap")}</Button>
      </SettingRow>}
    {remote && account && <>
      {offered("google") && <ProviderLink provider="google" account={account} onChange={update} />}
      {offered("github") && <ProviderLink provider="github" account={account} onChange={update} />}
      <SettingRow title={t("Parola")} description={account.has_password ? t("Parolan hesabının kurtarma yolu.") : t("Bu hesabın parolası yok. Bir parola belirlersen bağlı hesaplar olmadan da girebilirsin.")}>
        <Popover open={passwordOpen} onOpenChange={setPasswordOpen}>
          <PopoverTrigger asChild><Button variant="settings" className="text-[13px]">{account.has_password ? t("Parolayı değiştir") : t("Parola belirle")}</Button></PopoverTrigger>
          <PopoverContent className="auth-popover" aria-label={t("Parola")}>
            <PasswordForm account={account} onDone={() => { setPasswordOpen(false); load(); }} />
          </PopoverContent>
        </Popover>
      </SettingRow>
    </>}
  </SettingsSection>;
}
