import { useRef, useState, type RefObject } from "react";
import { Link as LinkIcon } from "@/components/icons";
import { addProjectSourceUrl } from "@/lib/api";
import { ProjectDialogContent } from "@/components/app/chat-projects";
import { projectSourceError } from "@/components/app/project-source-errors";
import { Button } from "@/components/ui/button";
import { Dialog, DialogFooter } from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Spinner } from "@/components/ui/spinner";
import { t } from "@amadeus/chat-core/i18n";

export function normalizeUrl(address: string): string | null {
  const trimmed = address.trim();
  if (!trimmed) return null;
  // "host:port/path" is not a scheme; only "scheme://" counts, and the
  // non-hierarchical schemes people paste by mistake are refused outright.
  const hasScheme = /^[a-z][a-z\d+.-]*:\/\//iu.test(trimmed);
  if (!hasScheme && /^(mailto|javascript|data|file|tel|ftp|about|blob):/iu.test(trimmed)) return null;
  const url = hasScheme ? trimmed : `https://${trimmed}`;
  if (!/^https?:\/\//iu.test(url)) return null;
  try {
    const parsed = new URL(url);
    return parsed.hostname ? url : null;
  } catch {
    return null;
  }
}

function useLinkAddition(projectId: number, onAdded: () => Promise<void>, onClose: () => void) {
  const [address, setAddress] = useState("");
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const url = normalizeUrl(address);
  const add = async () => {
    if (!url || saving) return;
    setSaving(true);
    setError(null);
    try {
      await addProjectSourceUrl(projectId, { url });
      await onAdded();
      onClose();
    } catch (reason) {
      setError(projectSourceError(reason, t("Link eklenemedi.")));
    } finally {
      setSaving(false);
    }
  };
  return { address, setAddress, saving, error, url, add };
}

function LinkAddressField({ address, onChange, disabled, inputRef }: { address: string; onChange: (value: string) => void; disabled: boolean; inputRef: RefObject<HTMLInputElement | null> }) {
  return <>
    <label className="mb-2 block text-[12px] leading-5 text-foreground" htmlFor="project-source-url">{t("Adres")}</label>
    <div className="relative">
      <LinkIcon aria-hidden="true" className="pointer-events-none absolute top-1/2 left-3 -translate-y-1/2 text-text-dim" size={16} />
      <Input autoFocus className="h-9 rounded-lg border-[var(--customize-border)] bg-[var(--tone-131417)] pr-3 pl-8 text-[12px] focus-visible:border-[var(--ring)] focus-visible:ring-1 focus-visible:ring-[color:var(--ring)]/30" disabled={disabled} id="project-source-url" onChange={(event) => onChange(event.currentTarget.value)} placeholder="https://" ref={inputRef} type="text" value={address} />
    </div>
    <p className="mt-4 text-[12px] leading-[18px] text-muted-foreground">{t("Metin bir kez alınıp indekslenir. Sayfa değişirse kaynağın menüsünden Yenile ile güncellersin.")}</p>
    <p className="mt-1 text-[12px] leading-4 text-text-dim">{t("Giriş gerektiren sayfalar alınamaz.")}</p>
  </>;
}

export function ProjectSourceLinkDialog({ projectId, onAdded, onClose }: {
  projectId: number; onAdded: () => Promise<void>; onClose: () => void;
}) {
  const form = useLinkAddition(projectId, onAdded, onClose);
  const inputRef = useRef<HTMLInputElement>(null);
  const close = () => { if (!form.saving) onClose(); };
  return <Dialog onOpenChange={(open) => { if (!open) close(); }} open>
    <ProjectDialogContent className="w-[calc(100%-2rem)] max-w-[480px] sm:max-w-[480px]" description={t("Sayfanın okunabilir metni kaynak olarak eklenir.")} descriptionId="project-source-link-description" initialFocusRef={inputRef} onClose={close} title={t("Link ekle")}>
      <form className="px-6 pb-4" id="project-source-link-form" onSubmit={(event) => { event.preventDefault(); void form.add(); }}>
        <LinkAddressField address={form.address} disabled={form.saving} inputRef={inputRef} onChange={form.setAddress} />
        {form.error && <p className="mt-3 text-[12px] text-error" role="alert">{form.error}</p>}
      </form>
      <DialogFooter className="m-0 flex-row justify-end gap-2 border-t border-[var(--customize-border)] bg-transparent px-6 py-4">
        <Button className="h-8 rounded-lg border-[var(--customize-border)] px-4 text-[12px]" disabled={form.saving} onClick={close} type="button" variant="outline">{t("Vazgeç")}</Button>
        <Button className="h-8 rounded-lg px-5 text-[12px]" disabled={!form.url || form.saving} form="project-source-link-form" type="submit">{form.saving && <Spinner aria-label={t("Link ekleniyor")} className="size-3.5" />}{t("Ekle")}</Button>
      </DialogFooter>
    </ProjectDialogContent>
  </Dialog>;
}
