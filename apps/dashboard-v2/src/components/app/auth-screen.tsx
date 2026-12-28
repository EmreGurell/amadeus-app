import { useEffect, useId, useRef, useState, type FormEvent, type ReactNode } from "react";
import { Check, Circle, CircleAlert, Copy, Eye, EyeOff, LockKeyhole } from "@/components/icons";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover";
import { Spinner } from "@/components/ui/spinner";
import { APP_TITLEBAR_HEIGHT_PX } from "@/components/app/app-titlebar-layout";
import { authProviderClient, flowFailureCopy, useDeviceFlow, useSignInOptions, type AuthProvider, type ProviderSession } from "@/lib/auth-provider-client";
import authMark from "../../../src-tauri/icons/app-icon.svg";
import "./auth-screen.css";
import { t } from "@amadeus/chat-core/i18n";

const genericError = t("Kullanıcı adı ya da parola hatalı.");
const usernamePattern = /^[a-z0-9._-]{2,32}$/;
const providerNames = { google: "Google", github: "GitHub" };

export function AuthFrame({ children, mode = "login" }: { children: ReactNode; mode?: "login" | "setup" | "expired" | "connection" }) {
  return <div className="auth-root" data-auth-mode={mode}>
    <div data-tauri-drag-region className="auth-titlebar" style={{ height: APP_TITLEBAR_HEIGHT_PX }} />
    <main className="auth-panel">
      <section aria-label={t("Amadeus hesabı")} className="auth-stack">
        <img className="auth-mark" src={authMark} width={48} height={48} alt={t("Amadeus")} />
        {children}
      </section>
    </main>
  </div>;
}

function ProviderMark({ provider }: { provider: AuthProvider }) {
  return provider === "google" ? <svg aria-hidden="true" width="16" height="16" viewBox="0 0 24 24">
    <path fill="#4285F4" d="M21.6 12.2c0-.7-.1-1.4-.2-2H12V14h5.4a4.6 4.6 0 0 1-2 3v2.5h3.2c1.9-1.7 3-4.2 3-7.3Z" />
    <path fill="#34A853" d="M12 22c2.7 0 5-.9 6.6-2.5L15.4 17a6 6 0 0 1-8.9-3.1H3.2v2.6A10 10 0 0 0 12 22Z" />
    <path fill="#FBBC05" d="M6.5 13.9a6 6 0 0 1 0-3.8V7.5H3.2a10 10 0 0 0 0 9l3.3-2.6Z" />
    <path fill="#EA4335" d="M12 6c1.5 0 2.8.5 3.8 1.5l2.8-2.8A9.6 9.6 0 0 0 12 2a10 10 0 0 0-8.8 5.5l3.3 2.6A6 6 0 0 1 12 6Z" />
  </svg> : <svg aria-hidden="true" width="16" height="16" viewBox="0 0 24 24"><path fill="currentColor" d="M 12 .5 a 11.5 11.5 0 0 0 -3.6 22.4 c .6 .1 .8 -.3 .8 -.6 v -2.2 c -3.2 .7 -3.9 -1.4 -3.9 -1.4 -.5 -1.3 -1.3 -1.7 -1.3 -1.7 -1 -.7 .1 -.7 .1 -.7 1.2 .1 1.8 1.2 1.8 1.2 1 1.8 2.8 1.3 3.4 1 .1 -.8 .4 -1.3 .8 -1.6 -2.6 -.3 -5.3 -1.3 -5.3 -5.7 0 -1.3 .4 -2.3 1.2 -3.1 -.1 -.3 -.5 -1.5 .1 -3.1 0 0 1 -.3 3.2 1.2 a 11 11 0 0 1 5.8 0 c 2.2 -1.5 3.2 -1.2 3.2 -1.2 .6 1.6 .2 2.8 .1 3.1 .8 .8 1.2 1.8 1.2 3.1 0 4.4 -2.7 5.4 -5.3 5.7 .4 .4 .8 1.1 .8 2.2 v 3.3 c 0 .3 .2 .7 .8 .6 A 11.5 11.5 0 0 0 12 .5 Z" /></svg>;
}

type ProviderSessionHandler = (session: ProviderSession) => void;

// Sign-in panel shared by the auth screens and Settings > Hesap.
export function DeviceFlowPanel({ provider = "github", flow, onConfirmUsername, onCancel, onRetry }: {
  provider?: AuthProvider;
  flow: ReturnType<typeof useDeviceFlow>["state"];
  onConfirmUsername?: (username: string) => Promise<void>;
  onCancel: () => void;
  onRetry: () => void;
}) {
  const id = useId();
  const name = providerNames[provider];
  const [username, setUsername] = useState(flow.phase === "verified" ? flow.suggestedUsername : "");
  const [error, setError] = useState<string | null>(null);
  const [saving, setSaving] = useState(false);
  if (flow.phase === "starting" || flow.phase === "idle") {
    return <p role="status" className="auth-device-status"><Spinner aria-hidden="true" />{t("{name}'a bağlanılıyor…", { name })}</p>;
  }
  if (flow.phase === "failed") {
    return <><p role="alert">{flowFailureCopy(provider, flow.reason)}</p>
      <div className="auth-device-actions"><Button type="button" className="auth-submit" onClick={onRetry}>{t("Yeniden dene")}</Button>
        <Button type="button" variant="ghost" className="auth-link" onClick={onCancel}>{t("Kapat")}</Button></div></>;
  }
  if (flow.phase === "verified" && onConfirmUsername) {
    const value = username.trim().toLowerCase();
    const valid = usernamePattern.test(value) && /^[a-z0-9]/.test(value);
    return <form className="auth-device-form" noValidate onSubmit={(event) => {
      event.preventDefault();
      if (!valid || saving) return;
      setSaving(true); setError(null);
      onConfirmUsername(value).catch((reason: unknown) => {
        const status = typeof reason === "string" ? /\(HTTP (\d+)\)$/.exec(reason)?.[1] : null;
        setError(status === "400" ? t("Kullanıcı adı 2–32 karakter olmalı; küçük harf, rakam, . _ - kullanabilirsin.")
          : status === "409" ? t("Hesap zaten oluşturulmuş. Oturumu yeniden kontrol et.")
            : t("Hesap oluşturulamadı. Yeniden dene."));
      }).finally(() => setSaving(false));
    }}>
      <p className="auth-popover-title">{t("{name} hesabın doğrulandı", { name })}</p>
      <label className="auth-field" htmlFor={`${id}-username`}>{t("Kullanıcı adı")}
        <Input id={`${id}-username`} autoFocus autoCapitalize="none" spellCheck={false} value={username} disabled={saving}
          onChange={(event) => { setUsername(event.target.value); setError(null); }} />
      </label>
      <p className="auth-username-hint">{t("İstersen değiştir. Parolayı sonra Ayarlar > Genel bölümünden belirleyebilirsin.")}</p>
      {error && <p role="alert" className="auth-error"><CircleAlert size={14} aria-hidden="true" />{error}</p>}
      <Button type="submit" className="auth-submit" disabled={!valid || saving}>{saving && <Spinner aria-hidden="true" />}{t("Hesap oluştur")}</Button>
    </form>;
  }
  if (flow.phase === "browser") {
    return <>
      <p className="auth-popover-title">{t("Tarayıcıda devam et")}</p>
      <p>{t("Açılan sayfada Google hesabını seç. Bitince Amadeus'a dönebilirsin.")}</p>
      <p role="status" className="auth-device-status"><Spinner aria-hidden="true" />{t("Google bekleniyor…")}</p>
      <Button type="button" variant="ghost" className="auth-link" onClick={onCancel}>{t("Vazgeç")}</Button>
    </>;
  }
  if (flow.phase === "waiting") {
    return <>
      <p className="auth-popover-title">{t("GitHub'da bu kodu gir")}</p>
      <code className="auth-device-code" aria-label={t("Doğrulama kodu")}>{flow.flow.user_code}</code>
      <div className="auth-device-actions">
        <Button type="button" className="auth-submit" onClick={() => { void authProviderClient.openVerification(flow.flow.verification_uri).catch(() => {}); }}>{t("GitHub'ı aç")}</Button>
        <CopyButton text={flow.flow.user_code} label={t("Kodu kopyala")} />
      </div>
      <p role="status" className="auth-device-status"><Spinner aria-hidden="true" />{t("Onay bekleniyor…")}</p>
      <Button type="button" variant="ghost" className="auth-link" onClick={onCancel}>{t("Vazgeç")}</Button>
    </>;
  }
  return <p role="status" className="auth-device-status"><Spinner aria-hidden="true" />{t("Giriş tamamlanıyor…")}</p>;
}

// Google needs this Mac's desktop client (Keychain) and the backend's
// audience setting. On first run both can be set from here; later only from
// Settings, which needs a session.
function GoogleSetupNotice({ canImport, onReady, onClose }: { canImport: boolean; onReady: () => void; onClose: () => void }) {
  const [state, setState] = useState<"idle" | "busy" | "failed">("idle");
  return <>
    <p className="auth-popover-title">{t("Google girişi ayarlanmadı")}</p>
    {canImport ? <>
      <p>{t("Bu bilgisayardaki Google istemcisini (Gmail bağlantısının kullandığı) Amadeus girişi için de kullanabilirsin.")}</p>
      {state === "failed" && <p role="alert" className="auth-error">{t("Google istemcisi bulunamadı ya da kaydedilemedi.")}</p>}
      <div className="auth-device-actions">
        <Button type="button" className="auth-submit" disabled={state === "busy"} onClick={() => {
          setState("busy");
          authProviderClient.googleImport().then(onReady, () => setState("failed"));
        }}>{state === "busy" && <Spinner aria-hidden="true" />}{t("Bu bilgisayardaki istemciyi kullan")}</Button>
        <Button type="button" variant="ghost" className="auth-link" onClick={onClose}>{t("Kapat")}</Button>
      </div>
    </> : <><p>{t("Parolanla girdikten sonra Ayarlar > Genel bölümünden Google girişini ayarlayabilirsin.")}</p>
      <Button type="button" variant="ghost" className="auth-link" onClick={onClose}>{t("Kapat")}</Button></>}
  </>;
}

function ProviderButton({ provider, setup, expired, busy, onSession }: { provider: AuthProvider; setup: boolean; expired: boolean; busy: boolean; onSession: ProviderSessionHandler }) {
  const flow = useDeviceFlow(provider, setup ? "setup" : "login", (result) => {
    if (result.status === "signed_in") onSession({ user: result.user, expires_at: result.expires_at });
  });
  const [checking, setChecking] = useState(false);
  // Bumped on close and unmount: a status check or client import that
  // finishes afterwards must not start a sign-in nobody is waiting for.
  const attempt = useRef(0);
  useEffect(() => () => { attempt.current += 1; }, []);
  // null = configured; otherwise whether this screen may set Google up.
  const [notConfigured, setNotConfigured] = useState<{ canImport: boolean; attempt: number } | null>(null);
  const active = flow.state.phase !== "idle" && flow.state.phase !== "done";
  const begin = async () => {
    const mine = ++attempt.current;
    if (provider === "google") {
      setChecking(true);
      let status = { client: false, backend: false };
      try { status = await authProviderClient.googleStatus(); }
      catch { /* treated as not configured */ }
      if (mine !== attempt.current) return;
      setChecking(false);
      // Without a session this Mac's client can be adopted on first run, or
      // when the backend already trusts one (new Mac, cleared Keychain).
      if (!status.client || !status.backend) { setNotConfigured({ canImport: setup || status.backend, attempt: mine }); return; }
    }
    void flow.start();
  };
  return <Popover open={active || notConfigured !== null} onOpenChange={(next) => { if (!next) { attempt.current += 1; flow.cancel(); setNotConfigured(null); } }}>
    <PopoverTrigger asChild><Button type="button" className="auth-provider" disabled={busy || active || checking} onClick={() => { void begin(); }}>
      <ProviderMark provider={provider} />{expired ? t("{label} ile devam et", { label: providerNames[provider] }) : providerNames[provider]}
    </Button></PopoverTrigger>
    <PopoverContent className="auth-popover" aria-label={t("{value} girişi", { value: providerNames[provider] })} onInteractOutside={(event) => { event.preventDefault(); }}>
      {notConfigured && !active
        ? <GoogleSetupNotice canImport={notConfigured.canImport} onClose={() => { attempt.current += 1; setNotConfigured(null); }}
          onReady={() => { if (attempt.current !== notConfigured.attempt) return; setNotConfigured(null); void flow.start(); }} />
        : <DeviceFlowPanel key={flow.state.phase} provider={provider} flow={flow.state} onCancel={flow.cancel} onRetry={() => { void flow.start(); }}
          onConfirmUsername={setup ? flow.confirmUsername : undefined} />}
    </PopoverContent>
  </Popover>;
}

function Providers({ providers, setup, expired, busy, onSession }: { providers: AuthProvider[]; setup: boolean; expired: boolean; busy: boolean; onSession: ProviderSessionHandler }) {
  return <div className="auth-providers">
    <div className="auth-provider-row">
      {providers.map((provider) => <ProviderButton key={provider} provider={provider} setup={setup} expired={expired} busy={busy} onSession={onSession} />)}
    </div>
    <div className="auth-divider"><span>{t("veya")}</span></div>
  </div>;
}

function CopyButton({ text, label }: { text: string; label: string }) {
  const [status, setStatus] = useState<"idle" | "copied" | "failed">("idle");
  return <><Button type="button" variant="ghost" className="auth-link" onClick={() => {
    void navigator.clipboard?.writeText(text).then(() => setStatus("copied"), () => setStatus("failed"));
    if (!navigator.clipboard) setStatus("failed");
  }}><Copy size={14} aria-hidden="true" />{label}</Button>
    {status !== "idle" && <span role="status" className="auth-copy-status">{status === "copied" ? t("Kopyalandı") : t("Kopyalanamadı. Metni seçip kopyalayabilirsin.")}</span>}
  </>;
}

function PasswordRecovery({ username, busy, onCheck }: { username: string; busy: boolean; onCheck: () => void }) {
  const name = username.trim().toLowerCase();
  const command = `npm run auth:reset-password -- ${usernamePattern.test(name) ? name : t("<kullanıcı>")}`;
  return <Popover><PopoverTrigger asChild><Button type="button" variant="ghost" disabled={busy} className="auth-link auth-recovery">
    {t("Parolanı mı unuttun?")}
  </Button></PopoverTrigger><PopoverContent className="auth-popover" aria-label={t("Parolayı sıfırla")}>
    <p className="auth-popover-title">{t("Parolanı sunucuda sıfırla")}</p>
    <p>{t("Bu komutu sunucuda, apps/dashboard/backend klasöründe çalıştır. Gerekiyorsa <kullanıcı> yerine kullanıcı adını yaz.")}</p>
    <code className="auth-reset-command">{command}</code><CopyButton text={command} label={t("Komutu kopyala")} />
    <Button type="button" variant="ghost" className="auth-link" onClick={onCheck}>{t("Oturumu yeniden kontrol et")}</Button>
  </PopoverContent></Popover>;
}

export function AuthScreen({ setup, busy, message, onSubmit, onProviderSession = () => {}, onCheck, expiredUsername, linkedProviders = [], onSwitchAccount }: {
  setup: boolean; busy: boolean; message: string | null;
  onSubmit: (username: string, password: string) => Promise<void>;
  onProviderSession?: (session: ProviderSession) => void;
  onCheck: () => void;
  expiredUsername?: string;
  linkedProviders?: AuthProvider[];
  onSwitchAccount?: () => void;
}) {
  const id = useId();
  const expired = !setup && expiredUsername !== undefined;
  const [username, setUsername] = useState("");
  const [password, setPassword] = useState("");
  const [repeat, setRepeat] = useState("");
  const [showPassword, setShowPassword] = useState(false);
  const [showRepeat, setShowRepeat] = useState(false);
  const [validation, setValidation] = useState<string | null>(null);
  const submitting = useRef(false);
  const name = (expired ? expiredUsername : username).trim().toLowerCase();
  const longEnough = password.length >= 12;
  const matching = password.length > 0 && password === repeat;
  const valid = (setup ? usernamePattern.test(name) && longEnough && matching : !!name && !!password);
  // Login/setup failures are sanitized by AuthBoundary; other notices keep their copy.
  const credentialError = message === genericError;
  const error = validation ?? (credentialError ? genericError : null);
  const notice = credentialError ? null : message;
  const options = useSignInOptions(true);
  const providers = (["google", "github"] as const).filter((one) => options[one] && (!expired || linkedProviders.includes(one)));
  const submit = async (event: FormEvent) => {
    event.preventDefault();
    if (busy || submitting.current) return;
    if (!name) { setValidation(t("Kullanıcı adını yaz.")); return; }
    if (setup && !usernamePattern.test(name)) { setValidation(t("Kullanıcı adı 2–32 karakter olmalı; küçük harf, rakam, . _ - kullanabilirsin.")); return; }
    if (!password || (setup && !longEnough)) { setValidation(setup ? t("Parola en az 12 karakter olmalı.") : t("Parolanı yaz.")); return; }
    if (setup && !matching) { setValidation(t("Parolalar eşleşmiyor.")); return; }
    setValidation(null); submitting.current = true;
    try { await onSubmit(name, password); }
    finally { setPassword(""); setRepeat(""); setShowPassword(false); setShowRepeat(false); submitting.current = false; }
  };
  const passwordField = (repeated: boolean) => <label className="auth-field" htmlFor={`${id}-${repeated ? "repeat" : "password"}`}>
    {repeated ? t("Parola tekrar") : t("Parola")}
    <span className="auth-input-wrap"><Input id={`${id}-${repeated ? "repeat" : "password"}`} name={repeated ? "password-repeat" : "password"}
      type={(repeated ? showRepeat : showPassword) ? "text" : "password"} autoComplete={setup ? "new-password" : "current-password"}
      autoFocus={!repeated && expired} disabled={busy} value={repeated ? repeat : password} maxLength={256}
      placeholder={!setup && expired ? t("Parolanı yaz") : undefined} aria-invalid={!repeated && credentialError}
      aria-describedby={error ? `${id}-error` : notice ? `${id}-notice` : setup ? `${id}-rules` : undefined}
      onChange={(event) => { (repeated ? setRepeat : setPassword)(event.target.value); setValidation(null); }} />
      <Button type="button" variant="ghost" className="auth-eye" disabled={busy} aria-label={repeated ? (showRepeat ? t("Tekrar parolasını gizle") : t("Tekrar parolasını göster")) : showPassword ? t("Parolayı gizle") : t("Parolayı göster")}
        aria-pressed={repeated ? showRepeat : showPassword} onClick={() => { (repeated ? setShowRepeat : setShowPassword)((value) => !value); }}>
        {(repeated ? showRepeat : showPassword) ? <EyeOff size={16} /> : <Eye size={16} />}
      </Button>
    </span>
  </label>;
  return <AuthFrame mode={setup ? "setup" : expired ? "expired" : "login"}>
    <header className="auth-heading"><h1>{setup ? t("Amadeus'a hoş geldin") : expired ? t("Oturumun sona erdi") : t("Sunucuna giriş yap")}</h1>
      <p>{setup ? t("Bu sunucudaki ilk hesabı oluştur. Hesap yalnız bu sunucuda tutulur.") : expired ? t("Tekrar giriş yap; yazdığın taslak seni bekliyor.") : t("Bağlandığın sunucudaki Amadeus hesabını kullan.")}</p>
    </header>
    {providers.length > 0 && <Providers providers={providers} setup={setup} expired={expired} busy={busy} onSession={onProviderSession} />}
    <form className="auth-form" onSubmit={(event) => { void submit(event); }} noValidate aria-busy={busy}>
      <label htmlFor={`${id}-username`} className="auth-field">{t("Kullanıcı adı")}
        <span className="auth-input-wrap"><Input id={`${id}-username`} name="username" autoComplete="username" autoCapitalize="none" spellCheck={false}
          autoFocus={!expired} disabled={busy} readOnly={expired} value={expired ? expiredUsername : username}
          aria-describedby={setup ? `${id}-username-hint` : undefined}
          onChange={(event) => { setUsername(event.target.value); setValidation(null); }} />
          {expired && <LockKeyhole size={14} className="auth-lock" aria-label={t("Kullanıcı adı kilitli")} />}
        </span>
      </label>
      {setup && <p id={`${id}-username-hint`} className="auth-username-hint">{t("Küçük harf, rakam ve . _ - kullanabilirsin.")}</p>}
      {passwordField(false)}
      {setup && <>{passwordField(true)}<ul id={`${id}-rules`} className="auth-rules" aria-live="polite">
        {[[longEnough, t("En az 12 karakter")], [matching, t("Parolalar eşleşiyor")]].map(([met, label]) => <li key={String(label)} data-auth-rule data-met={String(met)}>
          {met ? <Check size={14} aria-hidden="true" /> : <Circle size={14} aria-hidden="true" />}<span className="sr-only">{met ? t("Sağlandı: ") : t("Bekliyor: ")}</span>{label}
        </li>)}
      </ul></>}
      {error && <p id={`${id}-error`} role="alert" className="auth-error"><CircleAlert size={14} aria-hidden="true" />{error}</p>}
      {notice && <p id={`${id}-notice`} role="status" className="auth-notice"><CircleAlert size={14} aria-hidden="true" />{notice}</p>}
      <Button type="submit" disabled={busy || !valid} className={`auth-submit ${expired && providers.length === 0 ? "auth-submit-white" : ""}`}>
        {busy && <Spinner aria-label={t("Giriş yapılıyor")} />}{busy ? t("Lütfen bekle…") : setup ? t("Hesap oluştur") : t("Giriş yap")}
      </Button>
    </form>
    {expired ? <Button type="button" variant="ghost" disabled={busy} className="auth-link auth-switch" onClick={onSwitchAccount}>{t("Başka hesapla giriş yap")}</Button>
      : !setup && <PasswordRecovery username={username} busy={busy} onCheck={onCheck} />}
    {notice && (setup || expired) && <Button type="button" variant="ghost" disabled={busy} className="auth-link auth-recheck" onClick={onCheck}>{t("Oturumu yeniden kontrol et")}</Button>}
  </AuthFrame>;
}

export function AuthConnectionScreen({ offline = false, onRetry }: { offline?: boolean; onRetry?: () => void }) {
  return <AuthFrame mode="connection">{offline ? <div className="auth-offline">
    <h1>{t("Amadeus'a bağlanılamadı")}</h1>
    <p role="alert">{t("Arka plan servisleri yanıt vermiyor. Biraz bekleyip yeniden dene; sorun sürerse uygulamayı yeniden başlat.")}</p>
    <Button type="button" className="auth-submit" onClick={onRetry}>{t("Yeniden dene")}</Button>
    <CopyButton label={t("Ayrıntıları kopyala")} text={t("Amadeus: arka plan servislerine bağlanılamadı. Hesap durumu doğrulanamadı.")} />
  </div> : <div className="auth-connecting"><p role="status"><Spinner aria-hidden="true" />{t("Amadeus başlatılıyor…")}</p><p>{t("Arka plan servisleri hazırlanıyor.")}</p></div>}</AuthFrame>;
}
