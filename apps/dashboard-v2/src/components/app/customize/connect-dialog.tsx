import { useEffect, useId, useState, type FormEvent } from "react";
import { openUrl } from "@tauri-apps/plugin-opener";
import { Eye, EyeOff, LoaderCircle } from "@/components/icons";
import { AssignToBot, type Assigned } from "@/components/app/customize/assign-to-bot";
import { BrandLogo, LogoTile } from "@/components/app/customize/mcp-icon";
import { errorMessage } from "@/components/app/customize/skill-dialog";
import { Dialog, DialogContent, DialogDescription, DialogTitle } from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { useConnectionSignIn } from "@/hooks/use-connection-sign-in";
import { apiJson, type DashboardSkill } from "@/lib/api";
import { catalogConnection, type CatalogConnection } from "@/lib/connection-catalog";
import { assignSkillsToAgent, giveToBotlessChats } from "@/lib/plugin-install-request";
import { t } from "@amadeus/chat-core/i18n";

const PRIMARY = "inline-flex h-8 min-w-20 items-center justify-center gap-1.5 rounded-lg bg-[var(--customize-primary)] px-4 text-[13px] font-semibold text-[var(--customize-primary-ink)] disabled:opacity-50";
const SECONDARY = "h-8 min-w-20 rounded-lg border border-[var(--customize-border)] px-4 text-[13px] font-semibold text-foreground hover:bg-white/5 disabled:opacity-50";

const START_TIMEOUT_MS = 100_000;
const NODE_URL = "https://nodejs.org/en/download";

/** Connecting one of the known services: a sign-in in the browser or at most one key to paste, then
 *  the bot that may use it. `again`: the saved connection whose sign-in has ended. */
export function ConnectDialog({ item, again, onClose, onSaved }: { item: CatalogConnection | null; again?: DashboardSkill; onClose: () => void; onSaved: () => void }) {
  const [value, setValue] = useState("");
  const [visible, setVisible] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [saved, setSaved] = useState<DashboardSkill | null>(null);
  const [assigned, setAssigned] = useState<Assigned | null>(null);
  const [withKey, setWithKey] = useState(false);
  const [needsNode, setNeedsNode] = useState(false);
  const browserSignIn = useConnectionSignIn();
  const { waiting, saving, cancel } = browserSignIn;
  const keyId = useId();
  useEffect(() => { cancel(); setWithKey(false); setNeedsNode(false); setBusy(false); setValue(""); setVisible(false); setError(null); setSaved(null); setAssigned(null); }, [item, cancel]);
  if (!item) return null;
  const { key } = item;
  const needsKey = Boolean(key && !key.optional);
  const browser = Boolean(item.signIn) && !withKey;
  const program = catalogConnection(item, "x").transport === "stdio";
  const close = () => { cancel(); onClose(); };

  async function signIn() {
    if (!item) return;
    const skill = await browserSignIn.start(item.connection.url!, again ? { skill_id: again.id } : { name: item.name, description: item.about }, item.name);
    if (!skill) return;
    onSaved();
    setSaved(skill);
  }

  async function connect(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (!item) return;
    setBusy(true);
    setError(null);
    setNeedsNode(false);
    try {
      const connection = catalogConnection(item, value);
      // A program is really started, and the first time downloaded.
      const check = connection.transport === "stdio"
        ? await apiJson<{ connected: boolean; reason?: string }>("gateway", "POST", "/v1/skills/test-connection", { connection, start: true }, START_TIMEOUT_MS)
        : await apiJson<{ connected: boolean; reason?: string }>("gateway", "POST", "/v1/skills/test-connection", { connection });
      if (!check.connected) {
        const noNode = connection.transport === "stdio" && (!check.reason || check.reason === "missing");
        setNeedsNode(noNode);
        setError(check.reason === "denied" ? (value.trim() ? t("{name} anahtarı kabul etmedi. Doğru kopyaladığını ve süresinin dolmadığını kontrol et.", { name: item.name }) : t("{name} anahtar ya da giriş istiyor.", { name: item.name }))
          : noNode ? t("Bu bağlantı için bilgisayarında Node.js kurulu olmalı. Kurduktan sonra yeniden Bağla'ya bas.")
            : connection.transport === "stdio" ? t("{name} başlatılamadı. İnternetini kontrol edip yeniden dene; sürerse Node.js'i güncelle.", { name: item.name }) : t("{name} yanıt vermedi. İnternetini kontrol edip yeniden dene.", { name: item.name }));
        return;
      }
      setSaved(await apiJson<DashboardSkill>("backend", "POST", "/skills", { name: item.name, description: item.about, type: "mcp", tags: [], connection, source: "authored" }));
      setValue("");
      onSaved();
    } catch (cause) {
      setError(errorMessage(cause));
    } finally {
      setBusy(false);
    }
  }

  return <Dialog onOpenChange={(open) => { if (!open && !saving && !busy) close(); }} open>
    <DialogContent className="w-[min(500px,calc(100vw-32px))] max-w-none gap-0 sm:max-w-none rounded-xl border border-[var(--customize-border)] bg-[var(--customize-panel)] p-6 text-foreground shadow-2xl ring-0 outline-none" data-connect-dialog="" data-customize-dialog="" showCloseButton={false}>
      <div className="flex items-center gap-3">
        <LogoTile><BrandLogo brand={item.brand} size={22} /></LogoTile>
        <div className="min-w-0">
          <DialogTitle className="text-[16px] font-semibold leading-5">{item.name}</DialogTitle>
          <DialogDescription className="mt-0.5 text-[13px] leading-[18px] text-muted-foreground">{item.about}</DialogDescription>
        </div>
      </div>
      {saved ? <>
        <p className="mt-5 text-[13px] leading-5" role="status">
          {again ? t("{name} yeniden bağlandı.", { name: item.name }) : !assigned ? t("{name} eklendi. Kimin kullanacağını seçmedikçe kullanılmaz.", { name: item.name })
            : assigned.botless ? (assigned.failed.length === 0 ? t("{name} artık botsuz sohbetlerde.", { name: item.name }) : t("{name} eklendi ama botsuz sohbetlere verilemedi. Bağlantının ayarlarından açabilirsin.", { name: item.name }))
            : assigned.failed.length === 0 ? t("{name} artık {agent} adlı botta.", { name: item.name, agent: assigned.agent })
              : t("{name} eklendi ama {agent} adlı bota verilemedi. Botun ayarlarından elle ekleyebilirsin.", { name: item.name, agent: assigned.agent })}
        </p>
        {!again && !assigned && <AssignToBot add={(agentId) => assignSkillsToAgent(agentId, [saved])} addBotless={() => giveToBotlessChats(saved)} onAssigned={setAssigned} />}
        <div className="mt-6 flex justify-end"><button className={SECONDARY} onClick={onClose} type="button">{t("Kapat")}</button></div>
      </> : browser ? <>
        <p className="mt-5 text-[13px] leading-5 text-muted-foreground" role="status">{waiting ? t("Tarayıcıda açılan sayfada girişi tamamla, sonra buraya dön.")
          : t("{name} tarayıcında açılır. Hesabınla giriş yapıp izin verirsin; anahtar kopyalaman gerekmez.", { name: item.name })}</p>
        {browserSignIn.error && <p className="mt-3 text-[13px] leading-[18px] text-warning" role="alert">{browserSignIn.error}</p>}
        <div className="mt-6 flex items-center justify-end gap-2">
          {key && !again && !waiting && <button className="mr-auto text-[13px] font-medium text-muted-foreground underline underline-offset-2 hover:text-foreground" onClick={() => setWithKey(true)} type="button">{t("Anahtarla bağla")}</button>}
          <button className={SECONDARY} disabled={saving} onClick={close} type="button">{t("Vazgeç")}</button>
          <button className={PRIMARY} disabled={waiting} onClick={() => void signIn()} type="button">{waiting && <LoaderCircle aria-hidden="true" className="size-3.5 animate-spin" />}{waiting ? t("Bekleniyor…") : t("Tarayıcıda giriş yap")}</button>
        </div>
      </> : <form onSubmit={connect}>
        {key ? <div className="mt-5">
          <div className="flex items-center justify-between gap-3">
            <label className="text-[13px] font-medium text-[var(--customize-label)]" htmlFor={keyId}>{key.optional ? t("Erişim anahtarı · isteğe bağlı") : t("Erişim anahtarı")}</label>
            <button className="text-[13px] font-medium text-foreground underline underline-offset-2 hover:no-underline" onClick={() => { void openUrl(key.url).catch(() => setError(t("Tarayıcı açılamadı. Tekrar deneyebilirsin."))); }} type="button">{t("Anahtarı al")}</button>
          </div>
          <div className="relative mt-2">
            <Input autoComplete="new-password" autoFocus className="h-9 rounded-lg border-[var(--customize-border)] bg-[var(--customize-input)] pr-10 pl-3 font-mono text-[13px] focus-visible:border-ring focus-visible:ring-0" id={keyId} onChange={(event) => setValue(event.target.value)} type={visible ? "text" : "password"} value={value} />
            <button aria-label={visible ? t("Anahtarı gizle") : t("Anahtarı göster")} className="absolute top-1/2 right-2 flex size-6 -translate-y-1/2 items-center justify-center rounded-sm text-muted-foreground hover:text-foreground" onClick={() => setVisible((now) => !now)} type="button">{visible ? <EyeOff size={15} /> : <Eye size={15} />}</button>
          </div>
          <p className="mt-2 text-[12px] leading-[17px] text-[var(--customize-hint)]">{key.hint} {key.env ? t("Anahtar yalnız senin okuyabildiğin bir dosyada saklanır; yanlışsa bunu bot ilk kullandığında görürsün.") : t("Anahtar yalnız senin okuyabildiğin bir dosyada saklanır.")}</p>
        </div> : <p className="mt-5 text-[13px] leading-5 text-muted-foreground">{item.note ?? t("Hesap ya da anahtar gerekmiyor.")}</p>}
        {error && <p className="mt-3 text-[13px] leading-[18px] text-warning" role="alert">{error}</p>}
        {needsNode && <button className="mt-1 text-[13px] font-medium text-foreground underline underline-offset-2 hover:no-underline" onClick={() => { void openUrl(NODE_URL).catch(() => setError(t("Tarayıcı açılamadı. Tekrar deneyebilirsin."))); }} type="button">{t("Node.js'i indir")}</button>}
        {busy && program && <p className="mt-3 text-[12px] leading-[17px] text-[var(--customize-hint)]" role="status">{t("Deneniyor; ilk seferde indirildiği için bir dakikayı bulabilir.")}</p>}
        <div className="mt-6 flex justify-end gap-2">
          <button className={SECONDARY} disabled={busy} onClick={onClose} type="button">{t("Vazgeç")}</button>
          <button className={PRIMARY} disabled={busy || (needsKey && !value.trim())} type="submit">{busy && <LoaderCircle aria-hidden="true" className="size-3.5 animate-spin" />}{t("Bağla")}</button>
        </div>
      </form>}
    </DialogContent>
  </Dialog>;
}
