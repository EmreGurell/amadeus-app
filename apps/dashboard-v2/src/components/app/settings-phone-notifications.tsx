import { Fragment, useId, useRef, useState, type ReactNode } from "react";
import { SETTINGS_BUTTON as BUTTON, SETTINGS_INPUT as CONTROL, SettingsSection } from "@/components/app/settings-controls";
import { ConfirmDialog } from "@/components/app/confirm-dialog";
import { EnvironmentSelect, environmentUsable } from "@/components/app/environment-select";
import { LOCAL_ENV, useServers } from "@/lib/connection-client";
import { usePushChannel, type Note } from "@/hooks/use-push-channel";
import type { ApnsStatus, TelegramStatus } from "@/lib/phone-notifications";
import { t } from "@amadeus/chat-core/i18n";

// A .p8 key is about 250 bytes; anything much bigger is not one.
const KEY_FILE_MAX_BYTES = 8 * 1024;

function Field({ label, hint, children }: { label: string; hint?: string; children: (id: string) => ReactNode }) {
  const id = useId();
  return <div className="grid gap-1">
    <label className="text-[12px] font-medium text-muted-foreground" htmlFor={id}>{label}</label>
    {children(id)}
    {hint && <p className="text-[12px] text-muted-foreground">{hint}</p>}
  </div>;
}

function Steps({ steps }: { steps: string[] }) {
  return <details className="mt-3 text-[12px] leading-4 text-muted-foreground">
    <summary className="cursor-pointer text-foreground">{t("Nasıl kurulur?")}</summary>
    <ol className="mt-1 list-decimal space-y-1 pl-5">{steps.map((step) => <li key={step}>{step}</li>)}</ol>
  </details>;
}

function NoteLine({ note }: { note: Note }) {
  if (!note) return null;
  return <p className={`text-[12px] ${note.tone === "ok" ? "text-success" : "text-error-soft"}`} role={note.tone === "ok" ? "status" : "alert"}>{note.text}</p>;
}

function StatusLine({ text, tone }: { text: string; tone: "ok" | "warn" | "dim" }) {
  const color = tone === "ok" ? "text-success" : tone === "warn" ? "text-warning" : "text-muted-foreground";
  return <p className={`text-[12px] leading-4 ${color}`} role="status">{text}</p>;
}

function Actions({ busy, canSave, canRemove, canTest, onTest, onRemove, note, saveLabel }: {
  busy: string | null; canSave: boolean; canRemove: boolean; canTest: boolean; onTest: () => void; onRemove: () => void; note: Note; saveLabel: string;
}) {
  return <div className="mt-1 flex flex-wrap items-center gap-2">
    <button className={BUTTON} disabled={busy !== null || !canSave} type="submit">{busy === "save" ? t("Kaydediliyor…") : saveLabel}</button>
    <button className={BUTTON} disabled={busy !== null || !canTest} onClick={onTest} type="button">{busy === "test" ? t("Gönderiliyor…") : t("Deneme bildirimi gönder")}</button>
    <button className={BUTTON} disabled={busy !== null || !canRemove} onClick={onRemove} type="button">{t("Kaldır")}</button>
    <NoteLine note={note} />
  </div>;
}

/** One row until it is opened: a form nobody fills in should not take up the page. `status` null: no form to open. */
function Card({ label, status, configured = false, busy = false, children }: {
  label: string; status: ReactNode; configured?: boolean; busy?: boolean; children: ReactNode;
}) {
  const [open, setOpen] = useState(false);
  const bodyId = useId();
  return <section aria-label={label} className="px-4 py-3" data-phone-card={label}>
    <div className="flex min-h-8 items-center justify-between gap-6">
      <div className="min-w-0">
        <h3 className="text-[14px] leading-5 text-foreground">{label}</h3>
        {status}
      </div>
      {status !== null && <button aria-controls={bodyId} aria-expanded={open} aria-label={`${label}: ${open ? t("kapat") : configured ? t("ayarla") : t("kur")}`} className={BUTTON} disabled={busy} onClick={() => setOpen(!open)} type="button">
        {open ? t("Kapat") : configured ? t("Ayarla") : t("Kur")}
      </button>}
    </div>
    {status === null ? children : open && <div className="mt-2" id={bodyId}>{children}</div>}
  </section>;
}

function Unsupported() {
  return <p className="text-[12px] text-muted-foreground">{t("Bu sunucu sürümü desteklemiyor.")}</p>;
}

function Unavailable({ message, onRetry }: { message: string; onRetry: () => void }) {
  // An alert: this card is the only place that says why the section shows no status.
  return <p className="text-[12px] text-error-soft" role="alert">{message} <button className="ml-2 underline" onClick={onRetry} type="button">{t("Tekrar dene")}</button></p>;
}

function RemoveConfirm({ open, onOpenChange, title, busy, onConfirm }: { open: boolean; onOpenChange: (open: boolean) => void; title: string; busy: boolean; onConfirm: () => void }) {
  return <ConfirmDialog busy={busy} confirmLabel={t("Kaldır")} description={t("Kayıtlı bilgiler silinir; bu yoldan bildirim gitmez. İstersen sonra yeniden girersin.")} destructive
    onConfirm={onConfirm} onOpenChange={onOpenChange} open={open} title={title} />;
}

export function TelegramCard({ env }: { env?: string }) {
  const { state, busy, note, save, test, remove, reload } = usePushChannel<TelegramStatus>("telegram", env);
  const [token, setToken] = useState("");
  const [chat, setChat] = useState("");
  const [confirming, setConfirming] = useState(false);
  if (state.kind === "loading") return null;
  const plain = (body: ReactNode) => <Card label={t("Telegram")} status={null}>{body}</Card>;
  if (state.kind === "missing") return plain(<Unsupported />);
  if (state.kind === "error") return plain(<Unavailable message={state.message} onRetry={() => void reload()} />);
  const status = state.value;
  const statusLine = !status.configured ? <StatusLine text={t("Kurulu değil")} tone="dim" />
    : status.broken ? <StatusLine text={t("Sorun var: {reason}", { reason: status.reason })} tone="warn" />
      : <StatusLine text={t("Kurulu")} tone="ok" />;
  const submit = async (event: React.FormEvent) => {
    event.preventDefault();
    if (await save({ bot_token: token.trim(), chat_id: chat.trim() })) { setToken(""); setChat(""); }
  };
  return <Card busy={busy !== null} configured={status.configured} label={t("Telegram")} status={statusLine}>
    <form className="grid gap-2" onSubmit={(event) => void submit(event)}>
      <Field label={t("Bot anahtarı")}>{(id) =>
        <input autoComplete="new-password" className={CONTROL} disabled={busy !== null} id={id} onChange={(event) => setToken(event.target.value)}
          placeholder={status.configured ? t("Kayıtlı · değiştirmek için yenisini yaz") : ""} spellCheck={false} type="password" value={token} />}</Field>
      <Field label={t("Sohbet numarası")}>{(id) =>
        <input autoComplete="off" className={CONTROL} disabled={busy !== null} id={id} inputMode="numeric" onChange={(event) => setChat(event.target.value)} spellCheck={false} value={chat} />}</Field>
      <Actions busy={busy} canRemove={status.configured} canSave={token.trim() !== "" && chat.trim() !== ""} canTest={status.configured} note={note}
        onRemove={() => setConfirming(true)} onTest={() => void test()} saveLabel={t("Kaydet")} />
    </form>
    <Steps steps={[
      t("Telegram'da @BotFather'a yaz, /newbot de ve botuna bir ad ver. Sana uzun bir anahtar verir."),
      t("Kendi botuna bir kez \"merhaba\" yaz. Bot sana ilk mesajı atamaz."),
      t("Telegram'da @userinfobot'a yaz; sana bir numara (Id) verir."),
      t("Anahtarı ve numarayı buraya gir, Kaydet'e bas, sonra \"Deneme bildirimi gönder\"i dene."),
    ]} />
    <RemoveConfirm busy={busy === "remove"} onConfirm={() => void remove().then(() => setConfirming(false))} onOpenChange={setConfirming} open={confirming} title={t("Telegram bildirimi kaldırılsın mı?")} />
  </Card>;
}

export function ApnsCard({ env }: { env?: string }) {
  const { state, busy, note, save, test, remove, reload } = usePushChannel<ApnsStatus>("apns", env);
  const [keyText, setKeyText] = useState("");
  const [fileName, setFileName] = useState("");
  const [fileError, setFileError] = useState<string | null>(null);
  const [keyId, setKeyId] = useState("");
  const [teamId, setTeamId] = useState("");
  const [confirming, setConfirming] = useState(false);
  const fileInput = useRef<HTMLInputElement>(null);
  const fileId = useId();
  if (state.kind === "loading") return null;
  const plain = (body: ReactNode) => <Card label={t("Apple (iPhone uygulaması)")} status={null}>{body}</Card>;
  if (state.kind === "missing") return plain(<Unsupported />);
  if (state.kind === "error") return plain(<Unavailable message={state.message} onRetry={() => void reload()} />);
  const status = state.value;
  const fromServer = status.source === "env";
  const locked = busy !== null || fromServer;
  const statusLine = !status.configured ? <StatusLine text={t("Kurulu değil")} tone="dim" />
    : status.broken ? <StatusLine text={t("Sorun var: {reason}", { reason: status.reason })} tone="warn" />
      : <StatusLine text={t("Kurulu")} tone="ok" />;

  const pick = async (file: File | undefined) => {
    setFileError(null);
    if (!file) return;
    if (file.size > KEY_FILE_MAX_BYTES) {
      setKeyText(""); setFileName(""); setFileError(t("Bu dosya bir anahtar dosyasına benzemiyor."));
      return;
    }
    try {
      // The text stays in memory only; the screen shows the file name, never the content.
      setKeyText(await file.text());
      setFileName(file.name);
    } catch {
      setKeyText(""); setFileName(""); setFileError(t("Dosya okunamadı."));
    }
  };
  const submit = async (event: React.FormEvent) => {
    event.preventDefault();
    if (await save({ key_p8: keyText, key_id: keyId.trim(), team_id: teamId.trim() })) {
      setKeyText(""); setFileName(""); setKeyId(""); setTeamId("");
      if (fileInput.current) fileInput.current.value = "";
    }
  };
  return <Card busy={busy !== null} configured={status.configured} label={t("Apple (iPhone uygulaması)")} status={statusLine}>
    <p className="text-[12px] leading-4 text-muted-foreground" data-apns-devices="">{t("Kayıtlı telefon: {devices}", { devices: status.devices })}</p>
    {fromServer && <p className="mt-1 text-[12px] leading-4 text-muted-foreground">{t("Sunucu ayarından kurulmuş. Buradan değiştirilemez.")}</p>}
    <form className="mt-2 grid gap-2" onSubmit={(event) => void submit(event)}>
      <div className="grid gap-1">
        <label className="text-[12px] font-medium text-muted-foreground" htmlFor={fileId}>{t("Anahtar dosyası (.p8)")}</label>
        <div className="flex items-center gap-2">
          <input accept=".p8" className="sr-only" disabled={locked} id={fileId} onChange={(event) => void pick(event.target.files?.[0])} ref={fileInput} type="file" />
          <button className={BUTTON} disabled={locked} onClick={() => fileInput.current?.click()} type="button">{t(".p8 dosyası seç")}</button>
          <span className="min-w-0 truncate text-[12px] text-muted-foreground" data-apns-file="">{fileName || t("Dosya seçilmedi")}</span>
        </div>
        {fileError && <p className="text-[12px] text-error-soft" role="alert">{fileError}</p>}
      </div>
      <Field label={t("Anahtar kimliği (Key ID)")}>{(id) =>
        <input autoComplete="off" className={CONTROL} disabled={locked} id={id} maxLength={10} onChange={(event) => setKeyId(event.target.value)} spellCheck={false} value={keyId} />}</Field>
      <Field label={t("Ekip kimliği (Team ID)")}>{(id) =>
        <input autoComplete="off" className={CONTROL} disabled={locked} id={id} maxLength={10} onChange={(event) => setTeamId(event.target.value)} spellCheck={false} value={teamId} />}</Field>
      <Actions busy={busy} canRemove={status.configured && !fromServer} canSave={!fromServer && keyText !== "" && keyId.trim() !== "" && teamId.trim() !== ""} canTest={status.configured} note={note}
        onRemove={() => setConfirming(true)} onTest={() => void test()} saveLabel={t("Kaydet")} />
    </form>
    <Steps steps={[
      t("developer.apple.com'da giriş yap, Certificates, Identifiers & Profiles bölümünde Keys'i aç ve yeni bir anahtar oluştur; \"Apple Push Notifications service (APNs)\"i işaretle."),
      t(".p8 dosyasını indir (yalnız bir kez indirilir) ve sakla. Anahtarın sayfasında yazan Key ID'yi not al."),
      t("Ekip kimliği (Team ID), developer.apple.com'da Membership sayfasında ve sağ üst köşede yazar."),
      t("Burada .p8 dosyasını seç, iki kimliği yaz, Kaydet'e bas."),
      t("iPhone'daki Amadeus uygulamasını aç ve bildirim iznini ver. Telefon kaydolunca \"Kayıtlı telefon\" sayısı artar; sonra \"Deneme bildirimi gönder\"i dene."),
    ]} />
    <RemoveConfirm busy={busy === "remove"} onConfirm={() => void remove().then(() => setConfirming(false))} onOpenChange={setConfirming} open={confirming} title={t("Apple bildirimi kaldırılsın mı?")} />
  </Card>;
}

export function PhoneNotificationsSection() {
  const { list } = useServers();
  const [env, setEnv] = useState(LOCAL_ENV);
  return <SettingsSection headingId="phone-notifications-heading" title={t("Telefon bildirimleri")}
    description={t("Bir onay beklerken, bir iş sana haber verdiğinde ve zamanlanmış işin sonucu geldiğinde telefonuna bildirim gider. Bildirimde yalnız sabit bir cümle yazar; işin içeriği telefona gitmez.")}>
    {(env !== LOCAL_ENV || list?.servers.some((server) => server.signed_in)) && <div className="flex justify-end px-4 py-3"><EnvironmentSelect env={env} label={t("Bildirim ortamı")} onChange={setEnv} /></div>}
    {/* New cards per environment: nothing typed for one is sent to the other. */}
    {environmentUsable(list, env) ? <Fragment key={env}><TelegramCard env={env} /><ApnsCard env={env} /></Fragment>
      : <p className="px-4 py-3 text-[13px] text-muted-foreground" role="alert">{t("Bu sunucu kayıtlı değil ya da girişi kapalı. Başka bir ortam seç ya da Sunucular sayfasından giriş yap.")}</p>}
  </SettingsSection>;
}
