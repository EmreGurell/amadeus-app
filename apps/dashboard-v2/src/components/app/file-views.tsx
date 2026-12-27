import "./file-views.css";
import { useEffect, useRef, useState, type CSSProperties, type ReactNode, type RefObject } from "react";
import { Download, FileX, Pause, Play } from "@/components/icons";
import { AttachmentPreviewDialog } from "@/components/app/attachment-preview";
import { attachmentPreviewUrl, checkAttachment, downloadAttachment, openAttachment, readAttachment } from "@/lib/attachment-api";
import { useAttachmentEnv } from "@/lib/attachment-env";
import { formatAttachmentSize, type AttachmentMetadata } from "@/lib/attachment-state.mjs";
import { isDirectlyOpenable, isPreviewableImage, safeFileName } from "@amadeus/chat-core/file-safety";
import { fileNameLine } from "@amadeus/chat-core/plain-text";
import { t } from "@amadeus/chat-core/i18n";

// A chat's files as what they are: a picture is the picture, a sound a player, a video a video, and anything else a
// card to open. The person's own and the model's are drawn alike.

const KIND_LABEL: Record<string, string> = { image: t("Görsel"), pdf: "PDF", audio: t("Ses kaydı"), video: "Video" };

export function fileDetails(file: AttachmentMetadata): string {
  return [KIND_LABEL[file.kind] ?? t("Metin"), ...(Number.isFinite(file.size) ? [formatAttachmentSize(file.size)] : [])].join(" · ");
}

type Note = { text: string; failed: boolean };
interface FileActions {
  // The name the file is opened and saved under, and the same cut to one line.
  fullName: string; name: string;
  busy: boolean; gone: boolean; note: Note | null;
  setGone: () => void; fail: (text: string) => void;
  open: () => void; download: () => void;
}

function useFileActions(file: AttachmentMetadata): FileActions {
  const env = useAttachmentEnv();
  const [busy, setBusy] = useState(false);
  const [gone, setGone] = useState(false);
  const [note, setNote] = useState<Note | null>(null);
  const fullName = safeFileName(file.name);

  const run = async (action: () => Promise<{ status: number; done?: string }>, failure: string) => {
    if (busy) return;
    setBusy(true);
    setNote(null);
    try {
      const { status, done } = await action();
      if (status === 404) setGone(true);
      else if (status !== 200) setNote({ text: failure, failed: true });
      else if (done) setNote({ text: done, failed: false });
    } catch (error) {
      console.warn(`${failure}:`, error);
      setNote({ text: failure, failed: true });
    } finally {
      setBusy(false);
    }
  };
  return {
    fullName, name: fileNameLine(fullName), busy, gone, note,
    setGone: () => setGone(true), fail: (text) => setNote({ text, failed: true }),
    open: () => { void run(async () => ({ status: (await openAttachment(file.id, fullName, env)).status }), t("Dosya açılamadı")); },
    download: () => {
      void run(async () => {
        const { status, saved } = await downloadAttachment(file.id, fullName, env);
        return { status, done: saved ? t("İndirildi: {fileNameLine}", { fileNameLine: fileNameLine(saved) }) : t("İndirilenler klasörüne kaydedildi") };
      }, t("Dosya indirilemedi"));
    },
  };
}

// `height`: the most a picture may take; its own size is the other limit.
export function ChatFile({ file, height }: { file: AttachmentMetadata; height: number }) {
  const actions = useFileActions(file);
  // A picture or a sound that could not be shown is a card like any other file.
  const [plain, setPlain] = useState(false);
  if (!plain && !actions.gone) {
    if (file.kind === "image" && isPreviewableImage(file.name, file.mime) && attachmentPreviewUrl(file.id)) {
      return <Photo file={file} actions={actions} height={height} onFailed={() => setPlain(true)} />;
    }
    if (file.kind === "audio") return <AudioFile file={file} actions={actions} onFailed={() => setPlain(true)} />;
    if (file.kind === "video") return <VideoFile file={file} actions={actions} onFailed={() => setPlain(true)} />;
  }
  return <FileCard file={file} actions={actions} />;
}

// Pictures next to each other share rows; everything else has a row of its own.
export function ChatFiles({ files, align = "start" }: { files: AttachmentMetadata[]; align?: "start" | "end" }) {
  const groups: AttachmentMetadata[][] = [];
  for (const file of files) {
    const last = groups.at(-1);
    if (last && file.kind === "image" && last[0]!.kind === "image") last.push(file);
    else groups.push([file]);
  }
  return <div className={`flex w-full min-w-0 flex-col gap-2 ${align === "end" ? "items-end" : "items-start"}`}>
    {groups.map((group) => <div key={group[0]!.id} className={`flex max-w-full min-w-0 flex-wrap gap-2 ${align === "end" ? "justify-end" : ""}`}>
      {group.map((file) => <ChatFile key={file.id} file={file} height={group.length > 1 ? 176 : align === "end" ? 240 : 400} />)}
    </div>)}
  </div>;
}

function FileNote({ note }: { note: Note | null }) {
  // Wraps: the end of a saved name holds its number and type.
  return note && <p role="status" className={`wrap-anywhere text-[12px] leading-4 ${note.failed ? "text-error" : "text-muted-foreground"}`}>{note.text}</p>;
}

const FRAME = "rounded-xl border border-white/10 bg-[var(--workspace-background)]";
const ROUND_BUTTON = "flex shrink-0 items-center justify-center rounded-full focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring disabled:cursor-default disabled:opacity-40";

function DownloadButton({ actions, over = false }: { actions: FileActions; over?: boolean }) {
  return <button type="button" disabled={actions.busy} aria-label={t("{actionsName} dosyasını indir", { actionsName: actions.name })} title={t("İndir")} onClick={actions.download}
    className={`${ROUND_BUTTON} size-8 ${over ? "absolute top-2 right-2 bg-black/60 text-white opacity-0 transition-opacity hover:bg-black/80 focus-visible:opacity-100 group-hover/file:opacity-100"
      : "text-muted-foreground hover:bg-white/10 hover:text-foreground"}`}>
    <Download aria-hidden="true" size={16} />
  </button>;
}

const SHEETS = new Set(["csv", "tsv"]);
const PROSE = new Set(["txt", "md", "markdown", "log"]);

function TypeTile({ file, gone }: { file: AttachmentMetadata; gone: boolean }) {
  const extension = /\.([a-z0-9]{1,5})$/i.exec(safeFileName(file.name))?.[1]?.toLowerCase() ?? "";
  const tone = file.kind === "pdf" ? "bg-[#e5484d] text-white"
    : SHEETS.has(extension) ? "bg-[#2f9e6b] text-white"
      : file.kind === "text" && extension && !PROSE.has(extension) ? "bg-[#3b72d9] text-white" : "bg-white/12 text-foreground";
  return <span aria-hidden="true" className={`flex h-11 w-9 shrink-0 items-center justify-center rounded-md ${gone ? "bg-white/6 text-text-dim" : tone}`}>
    {gone ? <FileX size={18} /> : <span className="text-[11px] leading-none font-bold tracking-tight">{(file.kind === "pdf" ? "pdf" : extension || t("dosya")).toUpperCase()}</span>}
  </span>;
}

function FileCard({ file, actions }: { file: AttachmentMetadata; actions: FileActions }) {
  const { gone, name, fullName, busy } = actions;
  const openable = !gone && isDirectlyOpenable(file.name, file.mime);
  const body = <>
    <TypeTile file={file} gone={gone} />
    <span className="block min-w-0 flex-1">
      <span data-user-file-name="" title={fullName} className={`block truncate text-[13px] leading-5 ${gone ? "text-muted-foreground" : "font-medium text-foreground"}`}>{name}</span>
      <span className="block truncate text-[12px] leading-4 text-muted-foreground">{gone ? t("Dosya artık yok") : fileDetails(file)}</span>
    </span>
  </>;
  return <div data-user-file-row="" className={`${FRAME} w-[340px] max-w-full min-w-0 ${openable ? "hover:border-white/25" : ""}`}>
    <div className="flex min-w-0 items-center gap-1 pr-2">
      {openable ? <button type="button" disabled={busy} aria-label={t("{name} dosyasını aç", { name })} title={t("Aç")} onClick={actions.open}
        className="flex min-w-0 flex-1 items-center gap-3 rounded-xl p-2.5 text-left focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring">{body}</button>
        : <div className="flex min-w-0 flex-1 items-center gap-3 p-2.5">{body}</div>}
      {!gone && <DownloadButton actions={actions} />}
    </div>
    {!gone && (!openable || actions.note) && <div className="px-3 pb-2.5">
      {!openable && <p className="text-[12px] leading-4 text-muted-foreground">{t("Güvenlik için doğrudan açılmaz")}</p>}
      <FileNote note={actions.note} />
    </div>}
  </div>;
}

interface MediaProps { file: AttachmentMetadata; actions: FileActions; onFailed: () => void }

// A picture's size once it was seen: drawn again (a chat reopened, a turn scrolled back), it takes its place at once.
const seenSizes = new Map<string, { width: number; height: number }>();

function Photo({ file, actions, height, onFailed }: MediaProps & { height: number }) {
  const env = useAttachmentEnv();
  const [large, setLarge] = useState(false);
  const [size, setSize] = useState(seenSizes.get(file.id));
  const onError = async () => {
    try {
      if ((await checkAttachment(file.id, env)).status === 404) actions.setGone();
    } catch (error) {
      console.warn("Ek önizleme durumu alınamadı:", error);
    }
    onFailed();
  };
  // Never larger than it is; pictures in a group share one height.
  const box: CSSProperties = size ? { aspectRatio: `${size.width} / ${size.height}`,
    width: Math.min(size.width, height * size.width / size.height) } : { width: height > 176 ? 280 : 176, height: 176 };
  return <div data-user-file-row="" className="group/file flex max-w-full min-w-0 flex-col gap-1">
    <div className={`relative max-w-full overflow-hidden rounded-xl ${size ? "" : "bg-white/5"}`} style={box}>
      <button type="button" aria-label={t("{actionsName} görselini büyüt", { actionsName: actions.name })} title={actions.fullName} onClick={() => setLarge(true)}
        className="block size-full cursor-zoom-in rounded-xl focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-inset">
        <img src={attachmentPreviewUrl(file.id, env) ?? ""} alt={actions.name} decoding="async" onError={() => { void onError(); }}
          onLoad={({ currentTarget: { naturalWidth: width, naturalHeight: height } }) => {
            if (!width || !height) return;
            seenSizes.set(file.id, { width, height });
            setSize({ width, height });
          }} className="size-full object-cover" />
      </button>
      <DownloadButton actions={actions} over />
    </div>
    <FileNote note={actions.note} />
    {large && <AttachmentPreviewDialog item={{ ...file, name: actions.fullName }} onClose={() => setLarge(false)} />}
  </div>;
}

// Read files that scrolled out of view, oldest first. A long chat keeps only the last few in memory; one that was
// played keeps its place, so it is never let go.
const KEPT_OUT_OF_VIEW = 4;
const outOfView = new Set<() => void>();

// The file as an address a player can seek in. It is read when it comes into view, or at the latest when it is played:
// the app's own attachment address has no byte ranges, which WebKit's players ask for.
function useMediaSource({ file, actions, onFailed }: MediaProps, place: RefObject<HTMLElement | null>) {
  const env = useAttachmentEnv();
  const [wanted, setWanted] = useState(false);
  const [source, setSource] = useState<string | null>(null);
  const report = useRef({ actions, onFailed });
  report.current = { actions, onFailed };
  useEffect(() => {
    const element = place.current;
    if (!element || typeof IntersectionObserver === "undefined") return;
    const release = () => {
      outOfView.delete(release);
      if (!element.querySelector<HTMLMediaElement>("audio, video")?.currentTime) setWanted(false);
    };
    const observer = new IntersectionObserver((entries) => {
      outOfView.delete(release);
      if (entries.at(-1)?.isIntersecting) { setWanted(true); return; }
      outOfView.add(release);
      if (outOfView.size > KEPT_OUT_OF_VIEW) outOfView.values().next().value?.();
    }, { rootMargin: "200px" });
    observer.observe(element);
    return () => { observer.disconnect(); outOfView.delete(release); };
  }, [place]);
  useEffect(() => {
    if (!wanted) return;
    const request = new AbortController();
    let url: string | undefined;
    void readAttachment(file.id, env, request.signal).then(({ status, bytes }) => {
      if (request.signal.aborted) return;
      if (status === 404) report.current.actions.setGone();
      else if (!bytes) report.current.onFailed();
      else setSource(url = URL.createObjectURL(new Blob([bytes as BlobPart], { type: file.mime })));
    }).catch((error: unknown) => {
      if (request.signal.aborted) return;
      console.warn("Medya okunamadı:", error);
      report.current.onFailed();
    });
    return () => { request.abort(); setSource(null); if (url) URL.revokeObjectURL(url); };
  }, [wanted, file.id, file.mime, env]);
  return { source, wanted, want: () => setWanted(true) };
}

// One sound at a time in the whole app.
let playing: HTMLMediaElement | null = null;
function onlyThis(element: HTMLMediaElement) {
  if (playing !== element) playing?.pause();
  playing = element;
}

export function clockText(seconds: number): string {
  if (!Number.isFinite(seconds) || seconds < 0) return "–:––";
  const whole = Math.floor(seconds);
  const [hours, minutes, rest] = [Math.floor(whole / 3600), Math.floor(whole / 60) % 60, String(whole % 60).padStart(2, "0")];
  return hours ? `${hours}:${String(minutes).padStart(2, "0")}:${rest}` : `${minutes}:${rest}`;
}

function AudioFile(props: MediaProps) {
  const { actions, onFailed } = props;
  const place = useRef<HTMLDivElement>(null);
  const audio = useRef<HTMLAudioElement>(null);
  const { source, wanted, want } = useMediaSource(props, place);
  const [on, setOn] = useState(false);
  const [at, setAt] = useState(0);
  const [length, setLength] = useState(Number.NaN);
  // Pressed before the file was there: it starts by itself.
  const startWhenReady = useRef(false);
  const start = () => { void audio.current?.play().catch((error: unknown) => console.warn("Ses başlatılamadı:", error)); };
  const toggle = () => {
    if (!source) { startWhenReady.current = true; want(); }
    else if (on) audio.current?.pause();
    else start();
  };
  const known = Number.isFinite(length) && length > 0;
  return <div ref={place} data-user-file-row="" className={`${FRAME} w-[340px] max-w-full min-w-0 p-2.5`}>
    <div className="flex min-w-0 items-center gap-3">
      <button type="button" aria-label={on ? t("{name} sesini duraklat", { name: actions.name }) : t("{name} sesini çal", { name: actions.name })} title={on ? t("Duraklat") : t("Çal")} onClick={toggle}
        className={`${ROUND_BUTTON} size-10 bg-foreground text-composer-ink hover:opacity-90 ${wanted && !source ? "animate-pulse" : ""}`}>
        {on ? <Pause aria-hidden="true" size={20} /> : <Play aria-hidden="true" size={18} />}
      </button>
      <div className="min-w-0 flex-1">
        <p data-user-file-name="" title={actions.fullName} className="truncate text-[13px] leading-5 font-medium text-foreground">{actions.name}</p>
        <div className="flex items-center gap-2 text-[12px] leading-4 text-muted-foreground tabular-nums">
          <span>{clockText(at)}</span>
          <input type="range" min={0} max={known ? length : 1} step="any" value={known ? Math.min(at, length) : 0} disabled={!known}
            aria-label={t("{actionsName} konumu", { actionsName: actions.name })} aria-valuetext={clockText(at)}
            onChange={(event) => { const next = Number(event.target.value); if (audio.current) audio.current.currentTime = next; setAt(next); }}
            className="audio-seek min-w-0 flex-1" style={{ "--played": `${known ? Math.min(100, at / length * 100) : 0}%` } as CSSProperties} />
          <span>{clockText(length)}</span>
        </div>
      </div>
      <DownloadButton actions={actions} />
    </div>
    <FileNote note={actions.note} />
    {source && <audio ref={audio} src={source} preload="metadata" onLoadedMetadata={(event) => {
      setLength(event.currentTarget.duration);
      if (startWhenReady.current) { startWhenReady.current = false; start(); }
    }} onDurationChange={(event) => setLength(event.currentTarget.duration)} onTimeUpdate={(event) => setAt(event.currentTarget.currentTime)}
      onPlay={(event) => { onlyThis(event.currentTarget); setOn(true); }} onPause={() => setOn(false)}
      onEnded={(event) => { event.currentTarget.currentTime = 0; setAt(0); }}
      onError={() => { actions.fail(t("Bu ses burada çalınamıyor")); onFailed(); }} />}
  </div>;
}

function VideoFile(props: MediaProps) {
  const { actions, onFailed } = props;
  const place = useRef<HTMLDivElement>(null);
  const { source, want } = useMediaSource(props, place);
  // The size it was drawn at: let go out of view, it leaves the page as long as it was.
  const [drawn, setDrawn] = useState<CSSProperties>();
  let content: ReactNode;
  if (source) {
    content = <video src={source} controls playsInline preload="metadata" aria-label={actions.name} onPlay={(event) => onlyThis(event.currentTarget)}
      onLoadedMetadata={({ currentTarget: { offsetWidth: width, offsetHeight: height } }) => { if (width && height) setDrawn({ width, height }); }}
      onError={() => { actions.fail(t("Bu video burada oynatılamıyor")); onFailed(); }} className="block max-h-[400px] max-w-full rounded-xl bg-black" />;
  } else {
    content = <button type="button" aria-label={t("{actionsName} videosunu yükle", { actionsName: actions.name })} onClick={want} style={drawn}
      className="flex h-[225px] w-[400px] max-w-full items-center justify-center rounded-xl bg-black text-white/70"><Play aria-hidden="true" size={32} /></button>;
  }
  return <div ref={place} data-user-file-row="" title={actions.fullName} className="group/file flex max-w-full min-w-0 flex-col gap-1">
    <div className="relative w-fit max-w-full">{content}<DownloadButton actions={actions} over /></div>
    <FileNote note={actions.note} />
  </div>;
}
