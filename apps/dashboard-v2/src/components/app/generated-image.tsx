import {
  Component,
  lazy,
  Suspense,
  useEffect,
  useState,
  type ErrorInfo,
  type MouseEvent,
  type ReactNode,
} from "react";
import { Download } from "@/components/icons";
import { AttachmentPreviewDialog } from "@/components/app/attachment-preview";
import { UnavailableAttachment } from "@/components/app/attachment-views";
import { checkAttachment, attachmentPreviewUrl } from "@/lib/attachment-api";
import { useAttachmentEnv } from "@/lib/attachment-env";
import type { ImageAttachmentMetadata, TranscriptItem } from "@/lib/transcript";
import { prefersReducedMotion, watchReducedMotion } from "@/lib/general-preferences";
import { t, tServer } from "@amadeus/chat-core/i18n";

const ImageGeneration = lazy(() => import("img-fx").then((module) => ({ default: module.ImageGeneration })));
const IMAGE_CARD_SIZE = 280;
const GENERATION_FAILED_MESSAGE = t("Görsel oluşturulamadı.");

function useReducedMotion(): boolean {
  const [reducedMotion, setReducedMotion] = useState(prefersReducedMotion);
  useEffect(() => {
    return watchReducedMotion(setReducedMotion);
  }, []);
  return reducedMotion;
}

function effectPalette(): { cardBg: string; colors: string[] } | undefined {
  if (typeof document === "undefined") return undefined;
  const root = window.getComputedStyle(document.documentElement);
  const body = window.getComputedStyle(document.body);
  const token = (name: string, fallback: string) => root.getPropertyValue(name).trim() || fallback;
  const surface = token("--surface", body.backgroundColor || body.color);
  const raised = token("--surface-raised", surface);
  const border = token("--panel-border", raised);
  const muted = token("--muted-foreground", body.color || surface);
  const dim = token("--text-dim", muted);
  return { cardBg: surface, colors: [muted, border, dim, raised, surface, raised, muted] };
}

function StaticLoadingVisual() {
  return <div aria-hidden="true" data-testid="generated-image-static-loading-visual"
    className="size-full rounded-lg bg-surface"
    style={{ width: IMAGE_CARD_SIZE, height: IMAGE_CARD_SIZE }} />;
}

interface ImageGenerationErrorBoundaryProps {
  children: ReactNode;
}

interface ImageGenerationErrorBoundaryState {
  failed: boolean;
}

class ImageGenerationErrorBoundary extends Component<
  ImageGenerationErrorBoundaryProps,
  ImageGenerationErrorBoundaryState
> {
  state: ImageGenerationErrorBoundaryState = { failed: false };

  static getDerivedStateFromError(): ImageGenerationErrorBoundaryState {
    return { failed: true };
  }

  componentDidCatch(error: Error, info: ErrorInfo) {
    console.error("[GeneratedImage] Image effect failed:", error, info.componentStack);
  }

  render() {
    return this.state.failed ? <StaticLoadingVisual /> : this.props.children;
  }
}

function LoadingCard({ reducedMotion }: { reducedMotion: boolean }) {
  const palette = effectPalette();
  return <div role="status" aria-label={t("Görsel oluşturuluyor")}>
    <div className="relative overflow-hidden rounded-lg bg-surface"
      style={{ width: IMAGE_CARD_SIZE, height: IMAGE_CARD_SIZE }}>
      {reducedMotion ? (
        <StaticLoadingVisual />
      ) : (
        <ImageGenerationErrorBoundary>
          <Suspense fallback={<StaticLoadingVisual />}>
            <ImageGeneration
              preset="pixels-mechanic"
              theme="dark"
              borderRadius={10}
              cardBg={palette?.cardBg}
              colors={palette?.colors}
            >
              <StaticLoadingVisual />
            </ImageGeneration>
          </Suspense>
        </ImageGenerationErrorBoundary>
      )}
    </div>
    <p className="mt-2 text-[12px] text-text-dim">{t("Görsel oluşturuluyor…")}</p>
  </div>;
}

function imageType(mime: string): string {
  const subtype = mime.split("/")[1]?.split("+")[0]?.trim();
  return subtype ? subtype.toUpperCase() : t("GÖRSEL");
}

function imageDetails(width: number | undefined, height: number | undefined, mime: string): string | null {
  if (!width || !height) return null;
  return `${width}×${height} · ${imageType(mime)}`;
}

function GeneratedImageReady({ item }: { item: ImageAttachmentMetadata }) {
  const env = useAttachmentEnv();
  const source = attachmentPreviewUrl(item.id, env);
  const [previewOpen, setPreviewOpen] = useState(false);
  const [gone, setGone] = useState(false);
  const [unavailable, setUnavailable] = useState(false);
  const [downloadError, setDownloadError] = useState(false);
  const [naturalSize, setNaturalSize] = useState<{ width: number; height: number } | null>(null);
  const [loaded, setLoaded] = useState(false);

  const checkMissing = async () => {
    try {
      const result = await checkAttachment(item.id, env);
      setGone(result.status === 404);
      setUnavailable(result.status !== 404);
    } catch {
      setUnavailable(true);
    }
  };

  const download = async (event: MouseEvent<HTMLButtonElement>) => {
    event.preventDefault();
    event.stopPropagation();
    setDownloadError(false);
    if (!source) {
      setUnavailable(true);
      return;
    }

    let objectUrl: string | undefined;
    try {
      const response = await fetch(source);
      if (response.status === 404) {
        setGone(true);
        return;
      }
      if (!response.ok) {
        setDownloadError(true);
        return;
      }
      objectUrl = URL.createObjectURL(await response.blob());
      const anchor = document.createElement("a");
      anchor.href = objectUrl;
      anchor.download = item.name;
      anchor.hidden = true;
      document.body.appendChild(anchor);
      anchor.click();
      anchor.remove();
    } catch {
      setDownloadError(true);
    } finally {
      if (objectUrl) URL.revokeObjectURL(objectUrl);
    }
  };

  if (gone || unavailable || !source) return <UnavailableAttachment item={item} gone={gone} />;
  const width = naturalSize?.width ?? item.width;
  const height = naturalSize?.height ?? item.height;
  const details = imageDetails(width, height, item.mime);

  // In its own shape, at most 400 px high; a square until its size is known.
  const box = width && height ? { aspectRatio: `${width} / ${height}`, width: Math.min(width, 400 * width / height) }
    : { width: IMAGE_CARD_SIZE, height: IMAGE_CARD_SIZE };

  return <div className="w-fit max-w-full">
    <div className={`relative max-w-full overflow-hidden rounded-xl ${loaded ? "" : "bg-white/5"}`} style={box}>
      <button type="button" aria-label={t("{itemName} görselini büyüt", { itemName: item.name })}
        onClick={() => setPreviewOpen(true)} className="block size-full cursor-zoom-in">
        <img src={source} alt={item.name}
          onLoad={(event) => {
            const image = event.currentTarget;
            if (image.naturalWidth > 0 && image.naturalHeight > 0) {
              setNaturalSize({ width: image.naturalWidth, height: image.naturalHeight });
            }
            setLoaded(true);
          }}
          onError={() => { void checkMissing(); }}
          className={`size-full object-cover transition-opacity duration-200 ${loaded ? "opacity-100" : "opacity-0"}`} />
      </button>
      <button type="button" aria-label={t("Görseli indir")} title={t("Görseli indir")} onClick={(event) => { void download(event); }}
        className="absolute right-2 top-2 flex size-8 items-center justify-center rounded-full bg-black/60 text-white hover:bg-black/80">
        <Download aria-hidden="true" size={16} />
      </button>
    </div>
    {details && <p className="mt-2 text-[12px] text-text-dim">{details}</p>}
    {downloadError && <p role="status" className="mt-1 text-[11px] text-error">{t("Görsel indirilemedi.")}</p>}
    {previewOpen && <AttachmentPreviewDialog item={item} onClose={() => setPreviewOpen(false)} />}
  </div>;
}

export function GeneratedImage({ item }: { item: TranscriptItem }) {
  const reducedMotion = useReducedMotion();
  const attachment = item.attachments?.find((candidate) => candidate.kind === "image");

  if (item.isError || (item.completed && !attachment)) {
    return <p role="alert" className="text-[13px] text-error">{tServer(item.text?.trim() ?? "") || GENERATION_FAILED_MESSAGE}</p>;
  }
  if (!item.completed) return <LoadingCard reducedMotion={reducedMotion} />;
  if (attachment) return <GeneratedImageReady item={attachment} />;
  return <p role="alert" className="text-[13px] text-error">{GENERATION_FAILED_MESSAGE}</p>;
}
