import { useEffect, useState, type FormEvent } from "react";
import { LoaderCircle } from "@/components/icons";
import { Dialog, DialogContent, DialogDescription, DialogTitle } from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { CustomizeField as Field } from "@/components/app/customize/agent-dialog-ui";
import { errorMessage } from "@/components/app/customize/skill-dialog";
import { apiJson, type DashboardPlugin, type PluginConnection } from "@/lib/api";
import { t } from "@amadeus/chat-core/i18n";

const PRIMARY = "inline-flex h-8 min-w-[80px] items-center justify-center gap-1.5 rounded-lg bg-white px-4 text-[13px] font-semibold text-[color:var(--settings-background)] hover:bg-white/90 disabled:opacity-50";
const SECONDARY = "h-8 min-w-[80px] rounded-lg border border-[var(--customize-border)] px-4 text-[13px] hover:bg-[var(--surface)] disabled:opacity-50";

const SENTENCE_STDIO = t("Bu program bilgisayarında, senin kullanıcı yetkinle ve kafes olmadan çalışır: dosyalarına ve ağa erişebilir. Bir bota atayana kadar başlatılmaz.");
const sentenceHttp = (host: string) => t("Botun bu araca gönderdiği veriler ve girdiğin anahtar {host} adresine gider.", { host });
// Mediation is on only for some turns, so this is not a promise.
const SENTENCE_APPROVAL = t("Araç çağrılarının onayına düşmesi botun onay moduna ve aracılığın açık olmasına bağlıdır; her durumda garanti edilmez.");

export function PluginConnectionDialog({ plugin, connection, onOpenChange, onAdded, reapprove = false }: {
  plugin: DashboardPlugin;
  connection: PluginConnection | null;
  onOpenChange: (open: boolean) => void;
  onAdded: () => Promise<void>;
  // An update changed the definition: the same window, for the new one.
  reapprove?: boolean;
}) {
  const [values, setValues] = useState<Record<string, string>>({});
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  // The backend says an old secret may not follow this connection (older
  // backends do not say; those keep the earlier behaviour).
  const targetChanged = reapprove && connection?.keeps_secrets === false;

  useEffect(() => {
    // A secret field starts empty; a harmless constant starts as the package has it.
    setValues(Object.fromEntries((connection?.fields ?? []).map((field) => [field.name, field.secret ? "" : field.default ?? ""])));
    setBusy(false);
    setError(null);
  }, [connection]);

  async function add(event: FormEvent) {
    event.preventDefault();
    if (!connection) return;
    setBusy(true);
    setError(null);
    try {
      if (reapprove) {
        await apiJson("backend", "POST", `/plugins/${encodeURIComponent(plugin.id)}/connections/${encodeURIComponent(connection.server)}/reapprove`, { values });
      } else {
        await apiJson("backend", "POST", `/plugins/${encodeURIComponent(plugin.id)}/connections`, { server: connection.server, values });
      }
      await onAdded();
      onOpenChange(false);
    } catch (cause) {
      setError(errorMessage(cause));
    } finally {
      setBusy(false);
    }
  }

  return (
    <Dialog onOpenChange={(next) => { if (!busy) onOpenChange(next); }} open={connection !== null}>
      <DialogContent aria-label={reapprove ? t("Bağlantıyı yeniden onayla") : t("Bağlantıyı ekle")}className="flex max-h-[calc(100dvh-40px)] w-[min(640px,calc(100vw-32px))] max-w-none flex-col gap-0 overflow-hidden rounded-xl border border-[var(--customize-border)] bg-[var(--customize-panel)] p-0 text-foreground shadow-2xl ring-0 outline-none sm:max-w-none" data-plugin-connection-dialog="" showCloseButton={false}>
        <div className="shrink-0 px-6 pt-5 pb-2">
          <DialogTitle className="text-[16px] leading-5 font-semibold">{reapprove ? t("Bağlantıyı yeniden onayla") : t("Bağlantıyı ekle")}</DialogTitle>
          <DialogDescription className="mt-1 text-[13px] text-muted-foreground">
            {t("{pluginName} eklentisinin {server} sunucusu. {part}", { pluginName: plugin.name, server: connection?.server, part: reapprove
              ? t("Güncelleme tanımı değiştirdi; bağlantı eski tanımla durdurulmuş duruyor. Onay eski tanımı aşağıdakiyle değiştirir ve bağlantıyı açar. Onay bağlantıyı denemez ve hiçbir şey başlatmaz.")
              : t("Ekleme bağlantıyı denemez ve hiçbir şey başlatmaz.") })}
          </DialogDescription>
        </div>
        {connection && (
          <form className="flex min-h-0 flex-1 flex-col" onSubmit={add}>
            <div className="grid min-h-0 flex-1 gap-4 overflow-y-auto px-6 py-3">
              {connection.transport === "stdio" ? (
                <div>
                  <h3 className="mb-1 text-[13px] font-semibold text-foreground">{t("Çalışacak komut satırı")}</h3>
                  <pre aria-label={t("Komut satırı")} className="overflow-x-auto rounded-lg border border-[var(--customize-border)] bg-[var(--customize-input)] px-3 py-2 font-mono text-[13px] leading-5 whitespace-pre-wrap break-all text-foreground">{connection.command_line}</pre>
                </div>
              ) : (
                <div>
                  <h3 className="mb-1 text-[13px] font-semibold text-foreground">{t("Adres")}</h3>
                  <pre aria-label={t("Adres")} className="overflow-x-auto rounded-lg border border-[var(--customize-border)] bg-[var(--customize-input)] px-3 py-2 font-mono text-[13px] leading-5 whitespace-pre-wrap break-all text-foreground">{connection.url}</pre>
                  <p className="mt-2 text-[13px] text-muted-foreground">{t("Host:")}{" "}<strong className="rounded-sm bg-warning/15 px-1.5 py-0.5 font-mono text-[13px] text-warning" data-host="">{connection.host}</strong></p>
                </div>
              )}
              {connection.warnings.length > 0 && (
                <ul aria-label={t("Uyarılar")} className="grid gap-1 rounded-lg border border-warning/30 bg-warning/10 px-3 py-2 text-[13px] leading-4 text-warning">
                  {connection.warnings.map((warning) => <li key={warning}>{warning}</li>)}
                </ul>
              )}
              {targetChanged && (
                <p className="rounded-lg border border-warning/40 bg-warning/15 px-3 py-2 text-[13px] font-semibold text-warning" data-target-changed="">{t("Hedef değişti; anahtarları yeniden girmen gerekiyor.")}</p>
              )}
              {connection.fields.length > 0 && (
                <div className="grid gap-3">
                  <h3 className="text-[13px] font-semibold text-foreground">{t("İstenen değerler")}</h3>
                  {connection.fields.map((field) => (
                    <Field key={field.name} label={<span className="font-mono">{field.name}{field.secret ? <span className="ml-2 font-sans font-normal text-[var(--customize-hint)]">{t("gizli")}</span> : null}</span>}>
                      {(controlId) => <Input
                        autoComplete="new-password"
                        className="h-9 rounded-lg border-[var(--customize-border)] bg-[var(--customize-input)] px-3 font-mono text-[13px]"
                        id={controlId}
                        onChange={(event) => setValues((current) => ({ ...current, [field.name]: event.target.value }))}
                        placeholder={field.secret ? (reapprove && !targetChanged ? t("Boş bırakırsan aynı adlı eski değer korunur") : t("Boş bırakılabilir")) : ""}
                        type={field.secret ? "password" : "text"}
                        value={values[field.name] ?? ""}
                      />}
                    </Field>
                  ))}
                </div>
              )}
              <div className="grid gap-2 text-[13px] leading-4 text-muted-foreground">
                <p>{connection.transport === "stdio" ? SENTENCE_STDIO : sentenceHttp(connection.host ?? "")}</p>
                <p>{SENTENCE_APPROVAL}</p>
              </div>
              {error && <p className="text-[12px] text-warning" role="alert">{error}</p>}
            </div>
            <div className="flex shrink-0 justify-end gap-2 border-t border-[var(--customize-border)] px-6 py-4">
              <button className={SECONDARY} disabled={busy} onClick={() => onOpenChange(false)} type="button">{t("Vazgeç")}</button>
              <button className={PRIMARY} disabled={busy} type="submit">{busy && <LoaderCircle aria-hidden="true" className="size-3.5 animate-spin" />}{reapprove ? t("Onayla") : t("Ekle")}</button>
            </div>
          </form>
        )}
      </DialogContent>
    </Dialog>
  );
}
