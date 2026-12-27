import { useEffect, useRef, useState, useSyncExternalStore, type ReactNode } from "react";
import { ImagePlus, X } from "@/components/icons";
import { prepareProjectPhoto, readProjectPhoto, subscribeProjectPhotos } from "@/lib/project-photo";
import { t } from "@amadeus/chat-core/i18n";

export function ProjectPhoto({ projectId, size = 20, fallback, className = "rounded-sm" }: { projectId: number; size?: number; fallback: ReactNode; className?: string }) {
  const photo = useSyncExternalStore(subscribeProjectPhotos, () => readProjectPhoto(projectId), () => null);
  const [failed, setFailed] = useState<string | null>(null);
  return photo && photo !== failed ? <img alt="" aria-hidden="true" src={photo} draggable={false}
    onError={() => setFailed(photo)} width={size} height={size} className={`shrink-0 object-cover ${className}`}
    style={{ width: size, height: size }} /> : <>{fallback}</>;
}

export function ProjectPhotoPicker({ value, onChange, disabled = false, onBusyChange }: {
  value: string | null; onChange: (photo: string | null) => void; disabled?: boolean; onBusyChange?: (busy: boolean) => void;
}) {
  const input = useRef<HTMLInputElement>(null);
  const revision = useRef(0);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  useEffect(() => () => { revision.current += 1; }, []);
  return <div className="mt-5 flex flex-col gap-2">
    <span className="text-[12px] font-medium">{t("Proje fotoğrafı")}</span>
    <div className="flex items-center gap-3">
      {value ? <img alt={t("Seçilen proje fotoğrafı")} src={value} className="size-12 rounded-lg object-cover" />
        : <span className="flex size-12 items-center justify-center rounded-lg border border-dashed border-border text-muted-foreground"><ImagePlus size={20} /></span>}
      <button className="rounded-md border border-border px-3 py-2 text-[12px] hover:bg-surface disabled:opacity-50"
        type="button" disabled={disabled || busy} onClick={() => input.current?.click()}>{busy ? t("Hazırlanıyor…") : value ? t("Fotoğrafı değiştir") : t("Fotoğraf veya logo seç")}</button>
      {value && <button aria-label={t("Proje fotoğrafını kaldır")} type="button" disabled={disabled || busy}
        onClick={() => { revision.current += 1; onChange(null); setError(null); }} className="rounded-sm p-1 text-muted-foreground hover:text-foreground"><X size={15} /></button>}
    </div>
    <input ref={input} type="file" className="hidden" aria-label={t("Proje fotoğrafı dosyası")} accept="image/png,image/jpeg,image/webp" disabled={disabled || busy}
      onChange={(event) => {
        const file = event.currentTarget.files?.[0]; event.currentTarget.value = ""; if (!file) return;
        const current = ++revision.current; setBusy(true); onBusyChange?.(true); setError(null);
        void prepareProjectPhoto(file).then((photo) => { if (current === revision.current) onChange(photo); })
          .catch((reason: unknown) => { if (current === revision.current) setError(reason instanceof Error ? reason.message : t("Fotoğraf hazırlanamadı.")); })
          .finally(() => { if (current === revision.current) { setBusy(false); onBusyChange?.(false); } });
      }} />
    <p className="text-[12px] text-muted-foreground">{t("Bu bilgisayarda saklanır. PNG, JPG veya WebP · en fazla 5 MB.")}</p>
    {error && <p role="alert" className="text-[12px] text-error">{error}</p>}
  </div>;
}
