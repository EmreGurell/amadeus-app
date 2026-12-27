import { FileText, Image as ImageIcon, LoaderCircle, X } from "@/components/icons";
import type { AttachmentMetadata, AttachmentStateItem } from "@/lib/attachment-state.mjs";
import { ChatFiles } from "@/components/app/file-views";
import { attachmentPreviewUrl } from "@/lib/attachment-api";
import { formatAttachmentSize } from "@/lib/attachment-state.mjs";
import { t } from "@amadeus/chat-core/i18n";

const KIND_LABEL: Record<AttachmentMetadata["kind"], string> = { image: t("Görsel"), pdf: "PDF", text: t("Metin"), audio: t("Ses kaydı"), video: "Video" };
function attachmentKindLabel(kind: AttachmentMetadata["kind"]): string {
  return KIND_LABEL[kind];
}

function attachmentLine(kind: AttachmentMetadata["kind"], size: number): string {
  return `${attachmentKindLabel(kind)} · ${formatAttachmentSize(size)}`;
}

export function ComposerAttachmentStrip({ items, onRemove }: {
  items: AttachmentStateItem[]; onRemove: (id: string) => void;
}) {
  if (items.length === 0) return null;
  return <div data-align="block-start" className="order-first w-full justify-start px-3 pt-3">
    <div className="flex max-w-full gap-2 overflow-x-auto pb-1">
      {items.map((item) => <ComposerAttachment key={item.id} item={item} onRemove={onRemove} />)}
    </div>
  </div>;
}

function ComposerAttachment({ item, onRemove }: { item: AttachmentStateItem; onRemove: (id: string) => void }) {
  const imageUrl = item.metadata?.kind === "image" ? attachmentPreviewUrl(item.metadata.id) : item.previewUrl ?? null;
  const isImage = item.kind === "image";
  const failed = item.status === "error";
  return <div className={`group/attachment relative flex h-14 shrink-0 items-center gap-2 rounded-lg border ${
    failed ? "border-error text-error" : "border-panel-border bg-surface-raised"} ${isImage ? "w-14 overflow-hidden" : "min-w-[172px] max-w-[224px] px-3"}`}>
    {isImage ? imageUrl ? <>
      <img src={imageUrl} alt={item.fileName} className="size-14 object-cover" />
      {(failed || item.status === "uploading") && <span className="absolute inset-x-0 bottom-0 truncate bg-black/65 px-0.5 py-0.5 text-center text-[11px] text-white">
        {failed ? t("Hata") : t("Yükleniyor…")}
      </span>}
    </>
      : <div title={item.status === "uploading" ? t("Yükleniyor…") : item.error ?? item.fileName}
        className="relative flex size-14 items-center justify-center">
        {item.status === "uploading" ? <LoaderCircle aria-label={t("Yükleniyor")} size={18} className="animate-spin" />
          : <ImageIcon aria-label={failed ? item.error : item.fileName} size={18} />}
        {(failed || item.status === "uploading") && <span className="absolute inset-x-0 bottom-0 truncate bg-black/65 px-0.5 py-0.5 text-center text-[11px] text-white">
          {failed ? t("Hata") : t("Yükleniyor…")}
        </span>}
      </div>
      : <div className="flex min-w-0 items-center gap-2">
        {item.status === "uploading" ? <LoaderCircle aria-hidden="true" size={16} className="shrink-0 animate-spin" />
          : <FileText aria-hidden="true" size={16} className="shrink-0" />}
        <div className="min-w-0">
          <p className="truncate text-[12px] leading-4 text-foreground">{item.fileName}</p>
          <p className={`truncate text-[11px] leading-4 ${failed ? "text-error" : "text-text-dim"}`}>
            {failed ? item.error : item.status === "uploading" ? t("Yükleniyor…")
              : item.metadata ? attachmentLine(item.metadata.kind, item.metadata.size) : ""}
          </p>
        </div>
      </div>}
    <button type="button" aria-label={t("{fileName} ekini kaldır", { fileName: item.fileName })} onClick={() => onRemove(item.id)}
      className="absolute -right-1.5 -top-1.5 z-10 flex size-5 items-center justify-center rounded-full border border-panel-border bg-background text-foreground">
      <X aria-hidden="true" size={12} />
    </button>
  </div>;
}

export function MessageAttachments({ attachments }: { attachments: AttachmentMetadata[] }) {
  return <div className="mb-1.5 max-w-full"><ChatFiles files={attachments} align="end" /></div>;
}

export function UnavailableAttachment({ item, gone }: { item: AttachmentMetadata; gone: boolean }) {
  return <div className="flex h-14 min-w-[184px] max-w-[240px] items-center gap-2 rounded-lg border border-panel-border bg-surface px-3">
    <ImageIcon aria-hidden="true" size={17} className="shrink-0 text-muted-foreground" />
    <span className="min-w-0"><span className="block truncate text-[12px] text-foreground">{item.name}</span>
      <span className="block text-[11px] text-text-dim">{gone ? t("Dosya artık yok") : t("Önizleme açılamadı")}</span></span>
  </div>;
}
