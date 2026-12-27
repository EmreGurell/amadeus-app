import { useEffect, useRef, useState, type FormEvent } from "react";
import { LoaderCircle } from "@/components/icons";
import { Dialog, DialogContent, DialogDescription, DialogTitle } from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { CustomizeField as Field } from "@/components/app/customize/agent-dialog-ui";
import { errorMessage } from "@/components/app/customize/skill-dialog";
import { t } from "@amadeus/chat-core/i18n";

export const LIST_ADDED_NOTE = t("Listeyi sen ekledin; içindekileri Amadeus incelemedi.");

const PRIMARY = "inline-flex h-8 min-w-[80px] items-center justify-center gap-1.5 rounded-lg bg-white px-4 text-[13px] font-semibold text-[color:var(--settings-background)] hover:bg-white/90 disabled:opacity-50";
const SECONDARY = "h-8 min-w-[80px] rounded-lg border border-[var(--customize-border)] px-4 text-[13px] hover:bg-[var(--surface)] disabled:opacity-50";

// Adding a list fetches its address once; it installs nothing and trusts nothing.
export function PluginListAddDialog({ open, onOpenChange, onAdd }: {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  onAdd: (source: string) => Promise<void>;
}) {
  const [source, setSource] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const generation = useRef(0);

  useEffect(() => {
    if (!open) return;
    setSource("");
    setBusy(false);
    setError(null);
    return () => { generation.current++; };
  }, [open]);

  async function submit(event: FormEvent) {
    event.preventDefault();
    const current = ++generation.current;
    setBusy(true);
    setError(null);
    try {
      await onAdd(source.trim());
      if (current === generation.current) onOpenChange(false);
    } catch (cause) {
      if (current === generation.current) setError(errorMessage(cause));
    } finally {
      if (current === generation.current) setBusy(false);
    }
  }

  return (
    <Dialog onOpenChange={(next) => { if (!busy) onOpenChange(next); }} open={open}>
      <DialogContent aria-label={t("Liste ekle")} className="flex w-[min(520px,calc(100vw-32px))] max-w-none flex-col gap-0 overflow-hidden rounded-xl border border-[var(--customize-border)] bg-[var(--customize-panel)] p-0 text-foreground shadow-2xl ring-0 outline-none sm:max-w-none" data-list-dialog="" showCloseButton={false}>
        <div className="shrink-0 px-6 pt-5 pb-2">
          <DialogTitle className="text-[16px] leading-5 font-semibold">{t("Liste ekle")}</DialogTitle>
          <DialogDescription className="mt-1 text-[13px] text-muted-foreground">
            {t("Eklenti listesi (.claude-plugin/marketplace.json) olan bir git adresi. Eklemek hiçbir şey kurmaz. {LISTADDEDNOTE}", { LISTADDEDNOTE: LIST_ADDED_NOTE })}
          </DialogDescription>
        </div>
        <form onSubmit={submit}>
          <div className="px-6 py-3">
            <Field label={t("Liste adresi")}>
              <Input autoFocus className="h-9 rounded-lg border-[var(--customize-border)] bg-[var(--customize-input)] px-3 font-mono text-[13px]" onChange={(event) => setSource(event.target.value)} placeholder={t("https://github.com/owner/repo#dal:alt/klasör")} required value={source} />
            </Field>
            {error && <p className="mt-3 text-[12px] text-warning" role="alert">{error}</p>}
          </div>
          <div className="flex justify-end gap-2 border-t border-[var(--customize-border)] px-6 py-4">
            <button className={SECONDARY} disabled={busy} onClick={() => onOpenChange(false)} type="button">{t("Vazgeç")}</button>
            <button className={PRIMARY} disabled={busy || !source.trim()} type="submit">
              {busy && <LoaderCircle aria-hidden="true" className="size-3.5 animate-spin" />}{t("Ekle")}
            </button>
          </div>
        </form>
      </DialogContent>
    </Dialog>
  );
}
