import { useId, useState, type FormEvent } from "react";
import { ConfirmDialog } from "@/components/app/confirm-dialog";
import { SettingRow, SettingSelect, SettingsPage, SettingsSection } from "@/components/app/settings-controls";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover";
import { Spinner } from "@/components/ui/spinner";
import {
  LOCAL_ENV, connectionClient, safeErrorMessage, serverActions, serverHost, useServerSignIn, useServers,
  type ConnectionTest, type ServerView,
} from "@/lib/connection-client";
import { t } from "@amadeus/chat-core/i18n";

// S3: chats pick their environment one by one (the chip above the composer).
// A server is added here, signed in to in the system browser, on the server's
// own page; Rust keeps the session in the Keychain.
function AddServerForm({ onAdded }: { onAdded: () => void }) {
  const id = useId();
  const [url, setUrl] = useState("");
  const [name, setName] = useState("");
  const signIn = useServerSignIn();
  const waiting = signIn.state.phase === "waiting";
  const submit = async (event: FormEvent) => {
    event.preventDefault();
    if (!url.trim() || !name.trim() || waiting) return;
    if (await signIn.add(url.trim(), name.trim())) onAdded();
  };
  if (waiting) {
    return <div className="auth-device-form">
      <p className="auth-popover-title">{t("Tarayıcıda giriş yap")}</p>
      <p role="status" className="auth-device-status"><Spinner aria-hidden="true" />{t("Açılan sayfada sunucu hesabınla giriş yap.")}</p>
      <Button type="button" variant="outline" className="auth-link" onClick={signIn.cancel}>{t("Vazgeç")}</Button>
    </div>;
  }
  return <form className="auth-device-form" onSubmit={(event) => { void submit(event); }}>
    <p className="auth-popover-title">{t("Sunucu ekle")}</p>
    <label className="auth-field" htmlFor={`${id}-url`}>{t("Sunucu adresi")}
      <Input id={`${id}-url`} autoFocus autoCapitalize="none" spellCheck={false} inputMode="url" placeholder="amadeus.example.com"
        value={url} onChange={(event) => { setUrl(event.target.value); if (signIn.state.phase === "failed") signIn.cancel(); }} /></label>
    <label className="auth-field" htmlFor={`${id}-name`}>{t("Ad")}
      <Input id={`${id}-name`} maxLength={40} placeholder={t("Atölye")} value={name} onChange={(event) => setName(event.target.value)} /></label>
    <p className="auth-username-hint">{t("Sohbetlerde sunucunun adresi değil bu ad görünür.")}</p>
    <p className="auth-username-hint">{t("Giriş sistem tarayıcısında, sunucunun kendi sayfasında yapılır.")}</p>
    {signIn.state.phase === "failed" && <p role="alert" className="auth-error">{signIn.state.message}</p>}
    <Button type="submit" className="auth-submit" disabled={!url.trim() || !name.trim()}>{t("Tarayıcıda giriş yap")}</Button>
  </form>;
}

// One line per part, so a failure says which one is wrong.
export function testSummary(result: ConnectionTest): string {
  if (!result.server) return t("Sunucuya ulaşılamadı ya da bu adres bir Amadeus sunucusu değil.");
  if (result.session === "none") return t("Sunucuya ulaşıldı, ama bu sunucuda oturum yok. Giriş yap.");
  if (result.session === "expired") return t("Sunucuya ulaşıldı, ama oturumun süresi dolmuş. Yeniden giriş yap.");
  if (result.session !== "valid") return t("Sunucuya ulaşıldı, ama oturum doğrulanamadı. Biraz sonra yeniden dene.");
  return result.gateway
    ? t("Sunucu, oturum ve sohbet servisi çalışıyor.")
    : t("Sunucu ve oturum çalışıyor, ama sohbet servisine ulaşılamıyor. Sunucudaki Amadeus servisini kontrol et.");
}

function ServerRow({ server, isDefault, onError }: { server: ServerView; isDefault: boolean; onError: (message: string | null) => void }) {
  const signIn = useServerSignIn();
  const [renaming, setRenaming] = useState(false);
  const [name, setName] = useState(server.name);
  const [busy, setBusy] = useState(false);
  const [testing, setTesting] = useState(false);
  const [result, setResult] = useState<ConnectionTest | null>(null);
  const [removing, setRemoving] = useState(false);
  const [removeError, setRemoveError] = useState<string | null>(null);
  const waiting = signIn.state.phase === "waiting";
  const run = async (action: () => Promise<unknown>, fallback: string) => {
    setBusy(true); onError(null);
    try { await action(); } catch (error) { onError(safeErrorMessage(error, fallback)); }
    setBusy(false);
  };
  const test = async () => {
    setTesting(true); onError(null); setResult(null);
    try { setResult(await connectionClient.test(server.id)); }
    catch (error) { onError(safeErrorMessage(error, t("Bağlantı denenemedi. Yeniden dene."))); }
    setTesting(false);
  };
  const rename = async (event: FormEvent) => {
    event.preventDefault();
    const trimmed = name.trim();
    if (!trimmed || trimmed === server.name) { setRenaming(false); return; }
    await run(async () => { await serverActions.rename(server.id, trimmed); setRenaming(false); }, t("Ad değiştirilemedi. Yeniden dene."));
  };
  const remove = async () => {
    setBusy(true); setRemoveError(null);
    try { await serverActions.remove(server.id); setRemoving(false); }
    catch (error) { setRemoveError(safeErrorMessage(error, t("Sunucu kaldırılamadı. Yeniden dene."))); }
    setBusy(false);
  };
  const status = server.signed_in ? t("Giriş yapıldı") : t("Giriş gerekli");
  return <div className="px-4 py-3" data-server={server.id}>
    <div className="flex items-center justify-between gap-6">
      <div className="min-w-0 flex-1">
        {renaming
          ? <form className="flex items-center gap-2" onSubmit={(event) => { void rename(event); }}>
            <Input aria-label={t("Sunucu adı")} autoFocus className="h-8 text-[13px]" maxLength={40} value={name} onChange={(event) => setName(event.target.value)}
              onKeyDown={(event) => { if (event.key === "Escape") { event.stopPropagation(); setRenaming(false); setName(server.name); } }} />
            <Button className="h-8 text-[13px]" disabled={busy || !name.trim()} type="submit" variant="settings">{t("Kaydet")}</Button>
          </form>
          : <div className="truncate text-[13px] leading-4 text-foreground">{server.name}{isDefault ? t(" · varsayılan") : ""}</div>}
        <p className="mt-0.5 text-[12px] leading-4 text-muted-foreground">{serverHost(server.url)} · {status}</p>
      </div>
      <div className="flex shrink-0 flex-wrap justify-end gap-2">
        {server.signed_in
          ? <>
            <Button variant="settings" className="text-[13px]" disabled={busy || testing} onClick={() => { void test(); }}>{testing ? t("Deneniyor…") : t("Test")}</Button>
            <Button variant="settings" className="text-[13px]" disabled={busy} onClick={() => { void run(() => serverActions.signOut(server.id), t("Çıkış yapılamadı. Yeniden dene.")); }}>{t("Çıkış yap")}</Button>
          </>
          : waiting
            ? <Button variant="settings" className="text-[13px]" onClick={signIn.cancel}>{t("Vazgeç")}</Button>
            : <Button variant="settings" className="text-[13px]" disabled={busy} onClick={() => { void signIn.signIn(server.id); }}>{t("Giriş yap")}</Button>}
        <Button variant="settings" className="text-[13px]" disabled={busy || renaming} onClick={() => { setName(server.name); setRenaming(true); }}>{t("Adı değiştir")}</Button>
        <Button variant="settings" className="text-[13px]" disabled={busy} onClick={() => { setRemoveError(null); setRemoving(true); }}>{t("Kaldır")}</Button>
      </div>
    </div>
    {waiting && <p role="status" className="mt-2 flex items-center gap-2 text-[13px] text-muted-foreground"><Spinner aria-hidden="true" />{t("Açılan sayfada sunucu hesabınla giriş yap.")}</p>}
    {signIn.state.phase === "failed" && <p role="alert" className="mt-2 text-[13px] text-destructive">{signIn.state.message}</p>}
    {result && <p role="status" className="mt-2 text-[13px] text-muted-foreground">{testSummary(result)}</p>}
    <ConfirmDialog busy={busy} confirmLabel={t("Kaldır")} error={removeError} open={removing} title={t("Sunucu kaldırılsın mı?")}
      description={t("{serverName} listeden çıkar ve bu bilgisayardaki oturumu kapanır. Sunucudaki hesap ve sohbetler silinmez; yeniden ekleyerek dönebilirsin.", { serverName: server.name })}
      onConfirm={() => { void remove(); }} onOpenChange={(open) => { if (!open) setRemoving(false); }} />
  </div>;
}

export function SettingsServers() {
  const { list, error: loadFailed, reload } = useServers();
  const [open, setOpen] = useState(false);
  const [error, setError] = useState<string | null>(null);
  if (!list) {
    return loadFailed
      ? <SettingsPage title={t("Sunucular")}><p role="alert" className="mt-6 mb-3 text-[13px] text-destructive">{t("Sunucu listesi okunamadı.")}</p>
        <Button variant="settings" className="text-[13px]" onClick={() => { void reload(); }}>{t("Yeniden dene")}</Button>
      </SettingsPage>
      : null;
  }
  const signedIn = list.servers.filter((item) => item.signed_in);
  const defaultEnv = list.default_env === LOCAL_ENV || signedIn.some((item) => item.id === list.default_env) ? list.default_env : LOCAL_ENV;
  const setDefault = async (id: string) => {
    setError(null);
    try { await serverActions.setDefault(id); }
    catch (failure) { setError(safeErrorMessage(failure, t("Varsayılan ortam değiştirilemedi. Yeniden dene."))); }
  };
  return <SettingsPage title={t("Sunucular")} description={t("Her sohbet bu bilgisayarda ya da eklediğin bir sunucuda çalışır; hangisi olacağını sohbet kutusunun üstündeki çipten seçersin.")}>
    <SettingsSection title={t("Ortamlar")} action={
      <Popover open={open} onOpenChange={setOpen}>
        <PopoverTrigger asChild><Button variant="settings" className="text-[13px]">{t("Sunucu ekle")}</Button></PopoverTrigger>
        <PopoverContent className="auth-popover" align="end" aria-label={t("Sunucu ekle")}><AddServerForm onAdded={() => setOpen(false)} /></PopoverContent>
      </Popover>}>
      <SettingRow title={t("Bu bilgisayar")} description={t("Terminal, gömülü tarayıcı, ayarlar, hesaplar ve bu bilgisayarın servisleri her zaman burada çalışır.")} />
      {list.servers.map((server) => <ServerRow key={server.id} server={server} isDefault={defaultEnv === server.id} onError={setError} />)}
    </SettingsSection>
    <SettingsSection title={t("Yeni sohbetler")}>
      <SettingRow title={t("Varsayılan ortam")} description={t("Yeni bir sohbet burada başlar. Yalnız giriş yapılmış sunucular seçilebilir.")}>
        <SettingSelect label={t("Yeni sohbetlerin varsayılan ortamı")} value={defaultEnv} onChange={(value) => { void setDefault(value); }}>
          <option value={LOCAL_ENV}>{t("Bu bilgisayar")}</option>
          {signedIn.map((item) => <option key={item.id} value={item.id}>{item.name}</option>)}
        </SettingSelect>
      </SettingRow>
    </SettingsSection>
    {error && <p role="alert" className="mt-3 text-[13px] text-destructive">{error}</p>}
  </SettingsPage>;
}
