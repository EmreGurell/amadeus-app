import { useEffect, useState } from "react";
import { AppWindow } from "@/components/icons";
import { Dialog, DialogContent, DialogTitle } from "@/components/ui/dialog";
import { SMALL_BUTTON } from "@/components/app/user-file-line";
import { DeliverySource, filesOf, noticeTime } from "@/components/app/user-notice-line";
import { ARTIFACT_SANDBOX, artifactDocument } from "@/lib/artifact-frame";
import { downloadAttachment, readAttachment } from "@/lib/attachment-api";
import { useAttachmentEnv } from "@/lib/attachment-env";
import { formatAttachmentSize, type AttachmentMetadata } from "@/lib/attachment-state.mjs";
import type { TranscriptItem } from "@/lib/transcript";
import { safeFileName } from "@amadeus/chat-core/file-safety";
import { fileNameLine, oneLine } from "@amadeus/chat-core/plain-text";
import { t } from "@amadeus/chat-core/i18n";

// The gateway stores none larger (ArtifactMaxBytes); checked again on what was read.
const PAGE_MAX_BYTES = 2 * 1024 * 1024;
const GONE = t("Sayfa artık yok");

// The newest version of every artifact in the chat.
export function newestArtifacts(items: TranscriptItem[]): Map<string, number> {
  const newest = new Map<string, number>();
  for (const { kind, artifactId, version } of items) {
    if (kind === "user_artifact" && artifactId && version) newest.set(artifactId, Math.max(version, newest.get(artifactId) ?? 0));
  }
  return newest;
}

// A page the model shows the person (H7.3d, Artifact), indented like a notice (user-notice-line.tsx). Its title is the
// model's: plain text on one line, without invisible characters. `newest` is the last version the chat holds of it; an
// older one stays in its place and opens itself.
export function UserArtifactLine({ item, newest }: { item: TranscriptItem; newest?: number }) {
  const time = noticeTime(item.at);
  const title = oneLine(item.title) || t("Sayfa");
  const page = filesOf(item)[0];
  const version = typeof item.version === "number" ? item.version : undefined;
  const old = version !== undefined && newest !== undefined && version < newest;
  const [open, setOpen] = useState(false);
  const [gone, setGone] = useState(false);
  const { busy, note, download } = useDownload(page, () => setGone(true));
  const ready = page && !gone;
  const named = t("{title} sayfasını", { title });
  const ofVersion = version ? t(", sürüm {version}", { version }) : "";
  const details = [...(version ? [t("sürüm {version}", { version })] : []), ...(old ? [t("eski sürüm")] : []),
    ...(page && Number.isFinite(page.size) ? [formatAttachmentSize(page.size)] : [])].join(" · ");

  return <div data-user-artifact="" className="ml-9 flex min-w-0 max-w-[460px] items-center gap-2.5 rounded-xl border border-white/10 bg-[var(--workspace-background)] px-3 py-2.5 text-[12px] leading-5 text-muted-foreground">
    <AppWindow aria-hidden="true" size={17} strokeWidth={1.75} className={`shrink-0 ${old || !ready ? "text-text-dim" : "text-muted-foreground"}`} />
    <div className="min-w-0 flex-1">
      <p data-user-artifact-title="" title={title} className={`truncate leading-4 ${old || !ready ? "text-text-dim" : "text-foreground"}`}>{title}</p>
      <p className="truncate text-[12px] leading-4 text-text-dim"><DeliverySource item={item} />{ready ? details : gone ? GONE : t("Açılacak sayfa yok")}</p>
      {ready && <DownloadNote note={note} />}
    </div>
    {time && <time dateTime={item.at} title={time.full} className="shrink-0 text-[12px] text-text-dim tabular-nums">{time.clock}</time>}
    {ready && <>
      <button type="button" aria-label={t("{named} göster{ofVersion}", { named, ofVersion })} onClick={() => setOpen(true)} className={SMALL_BUTTON}>{t("Göster")}</button>
      <button type="button" disabled={busy} aria-label={t("{named} indir{ofVersion}", { named, ofVersion })} onClick={() => { void download(); }} className={SMALL_BUTTON}>{t("İndir")}</button>
    </>}
    {page && open && <ArtifactPanel page={page} title={title} version={version} gone={gone} onGone={() => setGone(true)} onClose={() => setOpen(false)} />}
  </div>;
}

interface Note { text: string; failed: boolean }

function DownloadNote({ note }: { note: Note | null }) {
  // Wraps: the end of a saved name holds its number and type.
  return note && <p role="status" className={`wrap-anywhere text-[12px] leading-4 ${note.failed ? "text-error" : "text-text-dim"}`}>{note.text}</p>;
}

// chat-core names the page's file after its title (artifactPage).
function useDownload(page: AttachmentMetadata | undefined, onGone: () => void) {
  const env = useAttachmentEnv();
  const [busy, setBusy] = useState(false);
  const [note, setNote] = useState<Note | null>(null);
  const download = async () => {
    if (!page || busy) return;
    setBusy(true);
    setNote(null);
    try {
      const { status, saved } = await downloadAttachment(page.id, safeFileName(page.name), env);
      if (status === 404) onGone();
      else if (status !== 200) setNote({ text: t("Sayfa indirilemedi"), failed: true });
      else setNote({ text: saved ? t("İndirildi: {fileNameLine}", { fileNameLine: fileNameLine(saved) }) : t("İndirilenler klasörüne kaydedildi"), failed: false });
    } catch (error) {
      console.warn("Sayfa indirilemedi:", error);
      setNote({ text: t("Sayfa indirilemedi"), failed: true });
    } finally {
      setBusy(false);
    }
  };
  return { busy, note, download };
}

// One version of the page. It is read when the panel opens and drawn only in the frame artifact-frame.ts describes; the
// panel takes no message from that frame.
function ArtifactPanel({ page, title, version, gone, onGone, onClose }: {
  page: AttachmentMetadata; title: string; version?: number; gone: boolean; onGone: () => void; onClose: () => void;
}) {
  const env = useAttachmentEnv();
  const [content, setContent] = useState<{ document?: string; failure?: string }>({});
  const { busy, note, download } = useDownload(page, onGone);
  useEffect(() => {
    let closed = false;
    const read = async () => {
      const { status, bytes } = await readAttachment(page.id, env);
      if (closed) return;
      if (status === 404) onGone();
      else if (!bytes) setContent({ failure: t("Sayfa açılamadı") });
      else if (bytes.byteLength > PAGE_MAX_BYTES) setContent({ failure: t("Sayfa gösterilemeyecek kadar büyük") });
      else setContent({ document: artifactDocument(new TextDecoder().decode(bytes)) });
    };
    setContent({});
    read().catch((error: unknown) => {
      console.warn("Sayfa açılamadı:", error);
      if (!closed) setContent({ failure: t("Sayfa açılamadı") });
    });
    return () => { closed = true; };
    // onGone only sets the row's state; a new function is no reason to read the page again.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [page.id, env]);

  return <Dialog open onOpenChange={(open) => { if (!open) onClose(); }}>
    <DialogContent aria-describedby={undefined} showCloseButton={false} overlayClassName="bg-black/65"
      className="flex h-[calc(100vh-64px)] max-w-[calc(100vw-64px)] flex-col gap-0 overflow-hidden rounded-xl border border-panel-border bg-surface-raised p-0 sm:max-w-[min(1200px,calc(100vw-64px))]">
      <div className="flex shrink-0 items-center gap-2.5 border-b border-panel-border px-4 py-2.5">
        <div className="min-w-0 flex-1">
          <DialogTitle title={title} className="truncate text-[13px] leading-5 text-foreground">{title}</DialogTitle>
          {!gone && <DownloadNote note={note} />}
        </div>
        {version && <span className="shrink-0 text-[12px] text-text-dim">{t("sürüm {version}", { version })}</span>}
        {!gone && <button type="button" disabled={busy} onClick={() => { void download(); }} className={SMALL_BUTTON}>{t("İndir")}</button>}
        <button type="button" onClick={onClose} className={SMALL_BUTTON}>{t("Kapat")}</button>
      </div>
      {!gone && content.document !== undefined
        // srcDoc stays last: the frame has its limits before it has a document.
        ? <iframe title={title} sandbox={ARTIFACT_SANDBOX} allow="" referrerPolicy="no-referrer" className="min-h-0 w-full flex-1 border-0" srcDoc={content.document} />
        : <p role="status" className="m-auto px-4 text-[12px] text-text-dim">{gone ? GONE : content.failure ?? t("Sayfa yükleniyor…")}</p>}
    </DialogContent>
  </Dialog>;
}
