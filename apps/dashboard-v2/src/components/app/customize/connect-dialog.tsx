import { useEffect, useId, useState, type FormEvent } from "react";
import { openUrl } from "@tauri-apps/plugin-opener";
import { Eye, EyeOff, LoaderCircle } from "@/components/icons";
import { AssignToBot, type Assigned } from "@/components/app/customize/assign-to-bot";
import { BrandLogo, LogoTile } from "@/components/app/customize/mcp-icon";
import { errorMessage } from "@/components/app/customize/skill-dialog";
import { Dialog, DialogContent, DialogDescription, DialogTitle } from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import type { AdminAgent } from "@/hooks/use-agents-admin";
import { apiJson, type DashboardSkill } from "@/lib/api";
import { catalogConnection, type CatalogConnection } from "@/lib/connection-catalog";
import { assignSkillsToAgent } from "@/lib/plugin-install-request";
import { t } from "@amadeus/chat-core/i18n";

const PRIMARY = "inline-flex h-8 min-w-20 items-center justify-center gap-1.5 rounded-lg bg-[var(--customize-primary)] px-4 text-[13px] font-semibold text-[var(--customize-primary-ink)] disabled:opacity-50";
const SECONDARY = "h-8 min-w-20 rounded-lg border border-[var(--customize-border)] px-4 text-[13px] font-semibold text-foreground hover:bg-white/5 disabled:opacity-50";

// The gateway hands an address-based connection to a Codex bot only through its own approval path, which "ask" mode does not
// use (internal/skills/codexprofile.go): the bot would have it on paper and never see its tools.
const codexCannotUse = (saved: DashboardSkill) => (agent: AdminAgent) =>
  agent.brand === "codex" && saved.connection?.transport === "http" && (agent.approval_mode ?? "ask") === "ask"
    ? t("{agent} Codex ile çalışıyor ve izin ayarı “Her seferinde sor”. Böyleyken bu bağlantıyı kullanamaz; ayarı değiştir ya da başka bir bot seç.", { agent: agent.name }) : null;

/** Connecting one of the known services: at most one key to paste, then the bot that may use it. */
export function ConnectDialog({ item, onClose, onSaved }: { item: CatalogConnection | null; onClose: () => void; onSaved: () => void }) {
  const [value, setValue] = useState("");
  const [visible, setVisible] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [saved, setSaved] = useState<DashboardSkill | null>(null);
  const [assigned, setAssigned] = useState<Assigned | null>(null);
  const keyId = useId();
  useEffect(() => { setValue(""); setVisible(false); setError(null); setSaved(null); setAssigned(null); }, [item]);
  if (!item) return null;
  const { key } = item;
  const needsKey = Boolean(key && !key.optional);

  async function connect(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (!item) return;
    setBusy(true);
    setError(null);
    try {
      const connection = catalogConnection(item, value);
      const check = await apiJson<{ connected: boolean }>("gateway", "POST", "/v1/skills/test-connection", { connection });
      if (!check.connected) {
        setError(connection.transport === "stdio" ? t("Bu bağlantı için bilgisayarında Node.js kurulu olmalı.") : t("{name} yanıt vermedi. İnternetini kontrol edip yeniden dene.", { name: item.name }));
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

  return <Dialog onOpenChange={(open) => { if (!open && !busy) onClose(); }} open>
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
          {!assigned ? t("{name} eklendi. Bir bota vermedikçe kullanılmaz.", { name: item.name })
            : assigned.failed.length === 0 ? t("{name} artık {agent} adlı botta.", { name: item.name, agent: assigned.agent })
              : t("{name} eklendi ama {agent} adlı bota verilemedi. Botun ayarlarından elle ekleyebilirsin.", { name: item.name, agent: assigned.agent })}
        </p>
        {!assigned && <AssignToBot add={(agentId) => assignSkillsToAgent(agentId, [saved])} onAssigned={setAssigned} warn={codexCannotUse(saved)} />}
        <div className="mt-6 flex justify-end"><button className={SECONDARY} onClick={onClose} type="button">{t("Kapat")}</button></div>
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
          <p className="mt-2 text-[12px] leading-[17px] text-[var(--customize-hint)]">{key.hint} {t("Anahtar yalnız senin okuyabildiğin bir dosyada saklanır; yanlışsa bunu bot ilk kullandığında görürsün.")}</p>
        </div> : <p className="mt-5 text-[13px] leading-5 text-muted-foreground">{item.note ?? t("Hesap ya da anahtar gerekmiyor.")}</p>}
        {error && <p className="mt-3 text-[13px] leading-[18px] text-warning" role="alert">{error}</p>}
        <div className="mt-6 flex justify-end gap-2">
          <button className={SECONDARY} disabled={busy} onClick={onClose} type="button">{t("Vazgeç")}</button>
          <button className={PRIMARY} disabled={busy || (needsKey && !value.trim())} type="submit">{busy && <LoaderCircle aria-hidden="true" className="size-3.5 animate-spin" />}{t("Bağla")}</button>
        </div>
      </form>}
    </DialogContent>
  </Dialog>;
}
