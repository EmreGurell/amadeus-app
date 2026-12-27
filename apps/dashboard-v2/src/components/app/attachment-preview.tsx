import { X } from "@/components/icons";
import { Dialog, DialogClose, DialogContent, DialogTitle } from "@/components/ui/dialog";
import { attachmentPreviewUrl } from "@/lib/attachment-api";
import { useAttachmentEnv } from "@/lib/attachment-env";
import type { AttachmentMetadata } from "@/lib/attachment-state.mjs";
import { t } from "@amadeus/chat-core/i18n";

/** One picture, large, over the whole window. */
export function AttachmentPreviewDialog({ item, onClose }: {
  item: AttachmentMetadata; onClose: () => void;
}) {
  const env = useAttachmentEnv();
  return <Dialog onOpenChange={(open) => { if (!open) onClose(); }} open>
    <DialogContent aria-describedby={undefined} className="z-[100] block w-auto max-w-none rounded-lg bg-transparent p-0 ring-0 sm:max-w-none"
      overlayClassName="z-[100] bg-black/80" showCloseButton={false}>
      <DialogTitle className="sr-only">{t("{itemName} görsel önizlemesi", { itemName: item.name })}</DialogTitle>
      <DialogClose aria-label={t("Önizlemeyi kapat")}
        className="absolute -right-3 -top-3 z-10 flex size-8 items-center justify-center rounded-full border border-white/20 bg-background text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring">
        <X aria-hidden="true" size={17} />
      </DialogClose>
      <img src={attachmentPreviewUrl(item.id, env) ?? ""} alt={item.name}
        className="max-h-[calc(100vh-64px)] max-w-[calc(100vw-64px)] rounded-lg object-contain" />
    </DialogContent>
  </Dialog>;
}
