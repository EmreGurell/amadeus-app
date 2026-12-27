import { useCallback, useEffect, useRef, useState, type ChangeEvent, type DragEvent } from "react";
import { openUrl } from "@tauri-apps/plugin-opener";
import { Brain, Eye, FileText, Link as LinkIcon, MoreHorizontal, Plus, RefreshCw, Trash2, Upload, X } from "@/components/icons";
import { ApiError, addProjectSourceFile, addProjectSourceText, apiStream, deleteProjectSource, getProjectSource, listProjectSources,
  refreshProjectSource, type ProjectSource, type ProjectSourceDetail, type ProjectSourceKind } from "@/lib/api";
import { formatRelativeAutomationTime } from "@/components/app/automations/automation-format";
import { subscribeToChangeStream } from "@/components/app/change-stream";
import { ProjectDialogContent } from "@/components/app/chat-projects";
import { ConfirmDialog } from "@/components/app/confirm-dialog";
import { projectSourceError } from "@/components/app/project-source-errors";
import { ProjectSourceLinkDialog } from "@/components/app/project-source-link-dialog";
import { ProjectSourceVaultDialog } from "@/components/app/project-source-vault-dialog";
import { Button } from "@/components/ui/button";
import { Dialog, DialogFooter } from "@/components/ui/dialog";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/ui/dropdown-menu";
import { Input } from "@/components/ui/input";
import { Spinner } from "@/components/ui/spinner";
import { Textarea } from "@/components/ui/textarea";
import { locale, t } from "@amadeus/chat-core/i18n";

const MAX_FILE_BYTES = 10 * 1024 * 1024;
const MAX_TEXT_BYTES = 200 * 1024;
const PREVIEW_MAX_CHARS = 20_000;
const ACCEPTED_FILE_EXTENSIONS = [
  ".pdf", ".md", ".markdown", ".txt", ".csv", ".json", ".yaml", ".yml", ".toml", ".xml", ".html",
  ".css", ".sql", ".sh", ".ts", ".tsx", ".js", ".jsx", ".go", ".py", ".rs", ".java", ".kt", ".swift", ".dart",
].join(",");

export interface ProjectSourcesState {
  sources: ProjectSource[];
  loading: boolean;
  notFound: boolean;
  error: string | null;
  // The first list request of this project finished (with rows or an error).
  loaded: boolean;
  refresh: () => Promise<void>;
}

export function useProjectSources(
  projectId: number,
  onProjectMissing: (projectId: number) => void,
  enabled = true,
): ProjectSourcesState {
  const [sources, setSources] = useState<ProjectSource[]>([]);
  const [loading, setLoading] = useState(false);
  const [notFound, setNotFound] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [loaded, setLoaded] = useState(false);
  const requestSequence = useRef(0);
  const refreshRequest = useRef<() => Promise<void>>(async () => undefined);
  const refresh = useCallback(() => refreshRequest.current(), []);

  useEffect(() => {
    if (!enabled) {
      requestSequence.current += 1;
      refreshRequest.current = async () => undefined;
      setSources([]);
      setLoading(false);
      setNotFound(false);
      setError(null);
      setLoaded(false);
      return;
    }

    let active = true;
    let initialLoad = true;
    setSources([]);
    setLoading(true);
    setNotFound(false);
    setError(null);
    setLoaded(false);

    const refreshSources = async () => {
      const sequence = ++requestSequence.current;
      if (initialLoad) setLoading(true);
      setError(null);
      try {
        const rows = await listProjectSources(projectId);
        if (!active || sequence !== requestSequence.current) return;
        setSources(rows);
        setNotFound(false);
      } catch (reason) {
        if (!active || sequence !== requestSequence.current) return;
        if (reason instanceof ApiError && reason.status === 404) {
          setNotFound(true);
          onProjectMissing(projectId);
        } else setError(t("Proje kaynakları yüklenemedi."));
      } finally {
        if (!active || sequence !== requestSequence.current) return;
        if (initialLoad) { setLoading(false); setLoaded(true); }
        initialLoad = false;
      }
    };

    refreshRequest.current = refreshSources;
    void refreshSources();
    const unsubscribe = subscribeToChangeStream(apiStream, {
      collections: ["project_sources"],
      onRefresh: () => { void refreshSources(); },
      onChange: (_event, scheduleRefresh) => scheduleRefresh(),
    });
    return () => {
      active = false;
      requestSequence.current += 1;
      if (refreshRequest.current === refreshSources) refreshRequest.current = async () => undefined;
      unsubscribe();
    };
  }, [enabled, onProjectMissing, projectId]);

  return { sources, loading, notFound, error, loaded, refresh };
}

function formatBytes(bytes: number): string {
  const size = Math.max(0, bytes);
  if (size < 1024) return `${Math.round(size)} B`;
  const unitSize = size < 1024 * 1024 ? 1024 : 1024 * 1024;
  const unit = size < 1024 * 1024 ? "KB" : "MB";
  const value = new Intl.NumberFormat(locale(), { maximumFractionDigits: 1 }).format(size / unitSize);
  return `${value} ${unit}`;
}

function sourceKindLabel(kind: ProjectSourceKind): string {
  if (kind === "file") return t("Dosya");
  if (kind === "text") return t("Metin");
  if (kind === "url") return "Link";
  return t("Notlar");
}

function sourceIcon(kind: ProjectSourceKind) {
  if (kind === "vault") return Brain;
  if (kind === "url") return LinkIcon;
  return FileText;
}

function readFileAsBase64(file: File): Promise<string> {
  return new Promise((resolve, reject) => {
    const reader = new FileReader();
    reader.onerror = () => reject(new Error(t("Dosya okunamadı.")));
    reader.onload = () => {
      if (typeof reader.result !== "string") {
        reject(new Error(t("Dosya okunamadı.")));
        return;
      }
      const separator = reader.result.indexOf(",");
      if (separator < 0) {
        reject(new Error(t("Dosya okunamadı.")));
        return;
      }
      resolve(reader.result.slice(separator + 1));
    };
    reader.readAsDataURL(file);
  });
}

function fileUploadError(fileName: string, reason: unknown): string {
  if (reason instanceof ApiError && reason.status === 413) return t("\"{fileName}\" 10 MB sınırını aşıyor.", { fileName });
  if (reason instanceof ApiError && reason.status === 409) return t("Bir projede en çok 200 kaynak olabilir.");
  return t("\"{fileName}\" yüklenemedi.", { fileName });
}

function useProjectSourceUpload(projectId: number, refresh: () => Promise<void>) {
  const active = useRef(false);
  const [uploading, setUploading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const upload = async (files: File[]) => {
    if (files.length === 0 || active.current) return;
    active.current = true;
    setError(null);
    setUploading(true);
    let shouldRefresh = false;
    try {
      for (const file of files) {
        if (file.size > MAX_FILE_BYTES) { setError(t("\"{fileName}\" 10 MB sınırını aşıyor.", { fileName: file.name })); continue; }
        try {
          const content_base64 = await readFileAsBase64(file);
          await addProjectSourceFile(projectId, { name: file.name, content_base64 });
          shouldRefresh = true;
        } catch (reason) {
          setError(reason instanceof Error && !(reason instanceof ApiError) ? t("\"{fileName}\" yüklenemedi.", { fileName: file.name }) : fileUploadError(file.name, reason));
        }
      }
      if (shouldRefresh) await refresh();
    } finally {
      active.current = false;
      setUploading(false);
    }
  };
  return { uploading, error, setError, upload };
}

function ProjectSourcesToolbar({ busy, onChooseFile, onAddText, onAddLink, onAddVault }: {
  busy: boolean; onChooseFile: () => void; onAddText: () => void; onAddLink: () => void; onAddVault: () => void;
}) {
  return <div className="flex items-center justify-between gap-4">
    <p className="text-[13px] leading-[18px] text-text-dim">{t("Bot bu projede çalışırken gerektiğinde bu kaynaklarda arar.")}</p>
    <DropdownMenu>
      <DropdownMenuTrigger asChild><Button aria-label={t("Kaynak ekle")} className="h-8 rounded-lg border-[var(--customize-border)] px-4 text-[13px]" disabled={busy} variant="outline">
        {busy ? <><Spinner className="size-3.5" />{t("Yükleniyor…")}</> : <><Plus aria-hidden="true" size={14} />{t("Ekle")}</>}
      </Button></DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="w-[300px] border border-[var(--customize-border)] bg-[var(--tone-202123)] p-1.5 shadow-[shadow:var(--shadow-popover-sm)]">
        <DropdownMenuItem className="items-start gap-3 rounded-md px-2.5 py-2.5 text-[13px] leading-[17px]" onSelect={onChooseFile}>
          <Upload aria-hidden="true" className="mt-0.5 text-text-dim" size={16} />
          <span className="flex min-w-0 flex-col"><span>{t("Dosya yükle")}</span><span className="whitespace-normal text-[12px] leading-4 text-text-dim">{t("PDF, md, txt, kod, CSV, JSON · 10 MB'a kadar")}</span></span>
        </DropdownMenuItem>
        <DropdownMenuItem className="items-start gap-3 rounded-md px-2.5 py-2.5 text-[13px] leading-[17px]" onSelect={onAddText}>
          <FileText aria-hidden="true" className="mt-0.5 text-text-dim" size={16} />
          <span className="flex min-w-0 flex-col"><span>{t("Metin yapıştır")}</span><span className="whitespace-normal text-[12px] leading-4 text-text-dim">{t("Not ya da kısa belge")}</span></span>
        </DropdownMenuItem>
        <DropdownMenuItem className="items-start gap-3 rounded-md px-2.5 py-2.5 text-[13px] leading-[17px]" onSelect={onAddLink}>
          <LinkIcon aria-hidden="true" className="mt-0.5 text-text-dim" size={16} />
          <span className="flex min-w-0 flex-col"><span>{t("Link ekle")}</span><span className="whitespace-normal text-[12px] leading-4 text-text-dim">{t("Sayfa metni alınır ve indekslenir")}</span></span>
        </DropdownMenuItem>
        <DropdownMenuItem className="items-start gap-3 rounded-md px-2.5 py-2.5 text-[13px] leading-[17px]" onSelect={onAddVault}>
          <Brain aria-hidden="true" className="mt-0.5 text-text-dim" size={16} />
          <span className="flex min-w-0 flex-col"><span>{t("Not klasöründen")}</span><span className="whitespace-normal text-[12px] leading-4 text-text-dim">{t("Obsidian'dan, kopyalanmaz, canlı okunur")}</span></span>
        </DropdownMenuItem>
      </DropdownMenuContent>
    </DropdownMenu>
  </div>;
}

function ProjectSourcesEmptyState({ dragging, onChooseFile }: { dragging: boolean; onChooseFile: () => void }) {
  return <button aria-label={t("Dosya seçmek için tıkla veya dosyaları sürükle")} className={`mt-6 flex min-h-[250px] w-full flex-col items-center justify-center gap-3 rounded-xl border bg-transparent px-6 text-center transition-colors ${dragging ? "border-[var(--tone-6c9be8)] bg-[var(--tone-6c9be8)]/[0.04]" : "border-[var(--tone-292b30)] hover:border-[var(--tone-3c3f46)]"}`} onClick={onChooseFile} type="button">
    <Upload aria-hidden="true" className="text-text-dim" size={25} strokeWidth={1.6} />
    <span className="text-[14px] font-medium text-foreground">{t("Bu projede kaynak yok")}</span>
    <span className="max-w-[390px] text-[13px] leading-[18px] text-text-dim">{t("Dosya, metin, link ya da not ekle. Botlar bu projede çalışırken bunlarda arar. Dosyaları buraya da sürükleyebilirsin.")}</span>
  </button>;
}

function ProjectSourcesList({ sources, onPreview, onRemove, refreshing, onRefresh }: {
  sources: ProjectSource[]; onPreview: (source: ProjectSource) => void; onRemove: (source: ProjectSource) => void;
  refreshing: Set<number>; onRefresh: (source: ProjectSource) => void;
}) {
  const totalBytes = sources.reduce((total, source) => total + (source.kind === "vault" ? 0 : source.size_bytes), 0);
  return <>
    <p className="mt-4 text-[12px] leading-4 text-text-dim">{t("{sourcesLength} kaynak · {bytes}", { sourcesLength: sources.length, bytes: formatBytes(totalBytes) })}</p>
    <div className="mt-2 divide-y divide-[color:var(--tone-25262a)]">
      {sources.map((source) => <SourceRow key={source.id} onPreview={onPreview} onRefresh={onRefresh} onRemove={onRemove} refreshing={refreshing.has(source.id)} source={source} />)}
    </div>
  </>;
}

function ProjectSourceTextDialog({ projectId, onClose, onAdded }: {
  projectId: number; onClose: () => void; onAdded: () => Promise<void>;
}) {
  const [title, setTitle] = useState("");
  const [text, setText] = useState("");
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const bytes = new TextEncoder().encode(text).byteLength;
  const kilobytes = new Intl.NumberFormat(locale(), { maximumFractionDigits: 1 }).format(bytes / 1024);
  const add = async () => {
    const trimmedTitle = title.trim();
    if (!trimmedTitle || bytes > MAX_TEXT_BYTES || saving) return;
    setSaving(true);
    setError(null);
    try {
      await addProjectSourceText(projectId, { title: trimmedTitle, text });
      await onAdded();
      onClose();
    } catch {
      setError(t("Metin eklenemedi."));
    } finally {
      setSaving(false);
    }
  };
  return <Dialog onOpenChange={(open) => { if (!open && !saving) onClose(); }} open>
    <ProjectDialogContent descriptionId="project-source-text-description" onClose={() => { if (!saving) onClose(); }} title={t("Metin yapıştır")}>
      <form className="px-5 pb-0" id="project-source-text-form" onSubmit={(event) => { event.preventDefault(); void add(); }}>
        <p className="sr-only" id="project-source-text-description">{t("Not ya da kısa belge. Bu projede botlar metinde arar.")}</p>
        <p className="-mt-2 mb-5 text-[13px] leading-[17px] text-muted-foreground">{t("Not ya da kısa belge. Bu projede botlar bunda arar.")}</p>
        <label className="mb-2 block text-[13px] text-foreground" htmlFor="project-source-title">{t("Başlık")}</label>
        <Input autoFocus className="h-9 rounded-lg border-[var(--customize-border)] bg-[var(--tone-131417)] px-3 text-[13px]" id="project-source-title" maxLength={100} onChange={(event) => setTitle(event.currentTarget.value)} value={title} />
        <label className="mt-4 mb-2 block text-[13px] text-foreground" htmlFor="project-source-text">{t("Metin")}</label>
        <Textarea className="min-h-[168px] resize-y rounded-lg border-[var(--customize-border)] bg-[var(--tone-131417)] px-3 py-2.5 text-[13px] leading-[18px]" id="project-source-text" onChange={(event) => setText(event.currentTarget.value)} placeholder={t("Metni buraya yapıştır")} value={text} />
        {error && <p className="mt-3 text-[13px] text-error" role="alert">{error}</p>}
      </form>
      <DialogFooter className="mt-4 flex-row items-center justify-between gap-2 border-t border-[var(--customize-border)] bg-transparent px-5 py-4">
        <span className={`mr-auto text-[12px] tabular-nums ${bytes > MAX_TEXT_BYTES ? "text-error" : "text-text-dim"}`}>{t("{kilobytes} / 200 KB", { kilobytes })}</span>
        <Button className="h-8 rounded-lg border-[var(--customize-border)] px-4 text-[13px]" disabled={saving} onClick={onClose} type="button" variant="outline">{t("Vazgeç")}</Button>
        <Button className="h-8 rounded-lg px-4 text-[13px]" disabled={!title.trim() || bytes > MAX_TEXT_BYTES || saving} form="project-source-text-form" type="submit">
          {saving && <Spinner className="size-3.5" />}{t("Ekle")}
        </Button>
      </DialogFooter>
    </ProjectDialogContent>
  </Dialog>;
}

function ProjectSourceDeleteDialog({ projectId, source, onClose, onRemoved }: {
  projectId: number; source: ProjectSource | null; onClose: () => void; onRemoved: () => Promise<void>;
}) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const remove = async () => {
    if (!source || busy) return;
    setBusy(true);
    setError(null);
    try {
      await deleteProjectSource(projectId, source.id);
      await onRemoved();
      onClose();
    } catch {
      setError(t("Kaynak kaldırılamadı."));
    } finally {
      setBusy(false);
    }
  };
  return <ConfirmDialog busy={busy} confirmLabel={t("Kaldır")} description={<>{t("\"{sourceTitle}\" kaldırılacak. Botlar artık bu kaynakta arama yapamaz. Bu işlem geri alınamaz.", { sourceTitle: source?.title ?? "" })}</>}
    error={error} onConfirm={() => void remove()} onOpenChange={(open) => { if (!open && !busy) onClose(); }} open={source !== null} title={t("Kaynağı kaldır")} />;
}

function sourceMetadata(source: ProjectSource): string {
  if (source.kind === "vault") {
    const parts = [t("Notlar"), source.ref_kind === "folder" ? t("klasör") : t("not")];
    if (source.ref_kind === "folder" && source.ref_count != null) parts.push(t("{refcount} not", { refcount: source.ref_count }));
    return [...parts, t("canlı okunur")].join(" · ");
  }
  if (source.kind === "url") {
    let host = source.url ?? "—";
    try {
      if (source.url) host = new URL(source.url).host;
    } catch {
      host = source.url ?? "—";
    }
    return t("Link · {host} · {updatedat} alındı", { host, updatedat: formatRelativeAutomationTime(source.updated_at) });
  }
  return `${sourceKindLabel(source.kind)} · ${formatBytes(source.size_bytes)} · ${formatRelativeAutomationTime(source.created_at)}`;
}

function SourceRow({ source, onPreview, onRemove, refreshing, onRefresh }: {
  source: ProjectSource; onPreview: (source: ProjectSource) => void; onRemove: (source: ProjectSource) => void;
  refreshing: boolean; onRefresh: (source: ProjectSource) => void;
}) {
  const Icon = sourceIcon(source.kind);
  return <div aria-busy={refreshing} className="flex min-h-[60px] items-center gap-3 border-b border-[var(--tone-25262a)] py-3">
    <Icon aria-hidden="true" className="shrink-0 text-text-dim" size={16} strokeWidth={1.7} />
    <div className="min-w-0 flex-1">
      <p className="truncate text-[13px] leading-[17px] text-foreground">{source.title}</p>
      <p className="mt-1 truncate text-[12px] leading-4 text-text-dim">
        {sourceMetadata(source)}
      </p>
      {source.kind === "vault" && source.vault_ref && source.vault_ref !== source.title && <p className="mt-1 truncate text-[12px] leading-4 text-text-dim" title={source.vault_ref}>{source.vault_ref}</p>}
    </div>
    <div className="flex shrink-0 items-center gap-2">
      {source.status === "error" && <span className="max-w-[180px] truncate text-[13px] text-error" role="alert">{source.error ?? t("Kaynak okunamadı.")}</span>}
      {refreshing && <Spinner aria-label={t("{sourceTitle} yenileniyor", { sourceTitle: source.title })} className="size-3.5 text-text-dim" />}
      <SourceMenu onPreview={onPreview} onRefresh={onRefresh} onRemove={onRemove} refreshing={refreshing} source={source} />
    </div>
  </div>;
}

function SourceMenu({ source, onPreview, onRemove, refreshing, onRefresh }: {
  source: ProjectSource; onPreview: (source: ProjectSource) => void; onRemove: (source: ProjectSource) => void;
  refreshing: boolean; onRefresh: (source: ProjectSource) => void;
}) {
  return <DropdownMenu>
    <DropdownMenuTrigger asChild>
      <Button aria-label={t("{sourceTitle} kaynak menüsü", { sourceTitle: source.title })} className="text-text-dim" disabled={refreshing} size="icon-sm" variant="ghost">
        <MoreHorizontal aria-hidden="true" size={17} />
      </Button>
    </DropdownMenuTrigger>
    <DropdownMenuContent align="end" className="w-40 border border-[var(--customize-border)] bg-[var(--tone-202123)]">
      {source.kind !== "vault" && <DropdownMenuItem aria-label={t("{sourceTitle} önizle", { sourceTitle: source.title })} disabled={refreshing} onSelect={() => onPreview(source)}>
        <Eye aria-hidden="true" size={15} />{" "}{t("Önizle")}
      </DropdownMenuItem>}
      {source.kind === "url" && <DropdownMenuItem aria-label={t("{sourceTitle} yenile", { sourceTitle: source.title })} disabled={refreshing} onSelect={() => onRefresh(source)}>
        <RefreshCw aria-hidden="true" size={15} />{" "}{t("Yenile")}
      </DropdownMenuItem>}
      <DropdownMenuItem aria-label={t("{sourceTitle} kaldır", { sourceTitle: source.title })} disabled={refreshing} onSelect={() => onRemove(source)} variant="destructive">
        <Trash2 aria-hidden="true" size={15} />{" "}{t("Kaldır")}
      </DropdownMenuItem>
    </DropdownMenuContent>
  </DropdownMenu>;
}

function ProjectSourcePreview({ projectId, source, onClose }: {
  projectId: number;
  source: ProjectSource | null;
  onClose: () => void;
}) {
  const [detail, setDetail] = useState<ProjectSourceDetail | null>(null);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    if (!source) return;
    let active = true;
    setDetail(null);
    setError(null);
    setLoading(true);
    void getProjectSource(projectId, source.id).then((row) => {
      if (active) setDetail(row);
    }).catch(() => {
      if (active) setError(t("Kaynak önizlemesi yüklenemedi."));
    }).finally(() => {
      if (active) setLoading(false);
    });
    return () => { active = false; };
  }, [projectId, source]);

  const content = detail?.content ?? "";
  const previewText = content.slice(0, PREVIEW_MAX_CHARS);
  return <Dialog onOpenChange={(open) => { if (!open) onClose(); }} open={source !== null}>
    {source && <ProjectDialogContent descriptionId="project-source-preview-description" onClose={onClose} title={source.title}>
      <div className="px-5 pb-5">
        <p className="sr-only" id="project-source-preview-description">{t("Kaynak türü, boyutu ve içeriği.")}</p>
        {source.kind === "url" && source.url && <a className="mb-3 block font-mono text-[12px] break-all text-text-dim hover:text-foreground hover:underline" href={source.url} onClick={(event) => {
          event.preventDefault();
          void openUrl(source.url!).catch(() => setError(t("Adres açılamadı.")));
        }}>{source.url}</a>}
        <p className="text-[13px] text-text-dim">{sourceKindLabel(source.kind)} · {formatBytes(source.size_bytes)}</p>
        {loading && <p className="mt-5 flex items-center gap-2 text-[13px] text-text-dim" role="status"><Spinner className="size-3.5" />{" "}{t("Kaynak yükleniyor…")}</p>}
        {error && <p className="mt-5 text-[13px] text-error" role="alert">{error}</p>}
        {!loading && detail?.status === "error" && <p className="mt-5 text-[13px] text-error" role="alert">{detail.error ?? source.error ?? t("Kaynak okunamadı.")}</p>}
        {!loading && !error && detail?.status !== "error" && detail?.summary && <p className="mt-4 whitespace-pre-wrap text-[13px] leading-5 text-muted-foreground">{detail.summary}</p>}
        {!loading && !error && detail?.status !== "error" && <>
          <pre className="mt-4 max-h-[320px] overflow-auto rounded-md border border-[var(--customize-border)] bg-[var(--tone-131417)] p-3 font-mono text-[12px] leading-[17px] whitespace-pre-wrap break-words text-foreground">{previewText}</pre>
          {content.length > PREVIEW_MAX_CHARS && <p className="mt-2 text-[12px] text-text-dim">{t("Metnin ilk 20 000 karakteri gösteriliyor")}</p>}
        </>}
      </div>
    </ProjectDialogContent>}
  </Dialog>;
}

function useProjectSourceRefresh(projectId: number) {
  const inFlight = useRef(new Set<number>());
  const [refreshing, setRefreshing] = useState(new Set<number>());
  const [error, setError] = useState<string | null>(null);
  const refresh = async (source: ProjectSource) => {
    if (inFlight.current.has(source.id)) return;
    inFlight.current.add(source.id);
    setRefreshing(new Set(inFlight.current));
    setError(null);
    try {
      await refreshProjectSource(projectId, source.id);
    } catch (reason) {
      setError(t("\"{title}\" yenilenemedi: {reason}", { title: source.title, reason: projectSourceError(reason, t("Kaynak yenilenemedi.")) }));
    } finally {
      inFlight.current.delete(source.id);
      setRefreshing(new Set(inFlight.current));
    }
  };
  return { refreshing, error, setError, refresh };
}

function useSourceDropTarget(upload: (files: File[]) => Promise<void>) {
  const [dragging, setDragging] = useState(false);
  const handlers = {
    onDragEnter: (event: DragEvent<HTMLElement>) => { event.preventDefault(); setDragging(true); },
    onDragOver: (event: DragEvent<HTMLElement>) => event.preventDefault(),
    onDragLeave: (event: DragEvent<HTMLElement>) => {
      if (!event.currentTarget.contains(event.relatedTarget as Node | null)) setDragging(false);
    },
    onDrop: (event: DragEvent<HTMLElement>) => {
      event.preventDefault();
      setDragging(false);
      void upload(Array.from(event.dataTransfer.files));
    },
  };
  return { dragging, handlers };
}

function ProjectSourcesErrors({ upload, renewal }: {
  upload: ReturnType<typeof useProjectSourceUpload>; renewal: ReturnType<typeof useProjectSourceRefresh>;
}) {
  return <>
    {upload.error && <div className="mt-3 flex items-start justify-between gap-3 rounded-md border border-error/30 bg-error/5 px-3 py-2" role="alert">
      <p className="text-[13px] leading-4 text-error">{upload.error}</p>
      <button aria-label={t("Hata bildirimini kapat")} className="shrink-0 text-error/80 hover:text-error" onClick={() => upload.setError(null)} type="button"><X aria-hidden="true" size={14} /></button>
    </div>}
    {renewal.error && <div className="mt-3 flex items-start justify-between gap-3 rounded-md border border-error/30 bg-error/5 px-3 py-2" role="alert">
      <p className="text-[13px] leading-4 text-error">{renewal.error}</p>
      <button aria-label={t("Yenileme hatasını kapat")} className="shrink-0 text-error/80 hover:text-error" onClick={() => renewal.setError(null)} type="button"><X aria-hidden="true" size={14} /></button>
    </div>}
  </>;
}

export function ProjectSourcesPanel({ active, id, projectId, state, requestedSourceId = null, onRequestHandled }: {
  active: boolean;
  id: string;
  projectId: number;
  state: ProjectSourcesState;
  // A source to open (a context chunk's chip in a chat): its preview opens once the list has it. A vault source has
  // no preview, and a source no longer in the list opens nothing; the list itself is shown either way.
  requestedSourceId?: number | null;
  onRequestHandled?: () => void;
}) {
  const inputRef = useRef<HTMLInputElement>(null);
  const upload = useProjectSourceUpload(projectId, state.refresh);
  const renewal = useProjectSourceRefresh(projectId);
  const { dragging, handlers } = useSourceDropTarget(upload.upload);
  const [textOpen, setTextOpen] = useState(false);
  const [linkOpen, setLinkOpen] = useState(false);
  const [vaultOpen, setVaultOpen] = useState(false);
  const [previewSource, setPreviewSource] = useState<ProjectSource | null>(null);
  const [removeSource, setRemoveSource] = useState<ProjectSource | null>(null);

  useEffect(() => {
    if (requestedSourceId == null || !state.loaded) return;
    const source = state.sources.find((entry) => entry.id === requestedSourceId);
    if (source && source.kind !== "vault") setPreviewSource(source);
    onRequestHandled?.();
  }, [onRequestHandled, requestedSourceId, state.loaded, state.sources]);

  const handleFileChange = (event: ChangeEvent<HTMLInputElement>) => {
    const files = Array.from(event.currentTarget.files ?? []);
    event.currentTarget.value = "";
    void upload.upload(files);
  };

  return <section aria-labelledby="project-sources-tab" aria-label={t("Proje kaynakları")} className={`mt-6 ${dragging ? "rounded-lg border border-[var(--tone-6c9be8)]/70 bg-[var(--tone-6c9be8)]/[0.035] p-2" : ""}`} hidden={!active} id={id} role="tabpanel" tabIndex={0} {...handlers}>
    <input accept={ACCEPTED_FILE_EXTENSIONS} aria-label={t("Kaynak dosyası seç")} className="sr-only" multiple onChange={handleFileChange} ref={inputRef} type="file" />
    <ProjectSourcesToolbar busy={upload.uploading} onAddLink={() => setLinkOpen(true)} onAddText={() => setTextOpen(true)} onAddVault={() => setVaultOpen(true)} onChooseFile={() => inputRef.current?.click()} />
    <ProjectSourcesErrors renewal={renewal} upload={upload} />

    {state.loading && state.sources.length === 0 && <p className="mt-5 flex items-center gap-2 text-[13px] text-text-dim" role="status"><Spinner className="size-3.5" />{" "}{t("Kaynaklar yükleniyor…")}</p>}
    {state.error && <p className="mt-5 text-[13px] text-error" role="alert">{state.error}</p>}
    {!state.loading && !state.error && state.sources.length === 0 && <ProjectSourcesEmptyState dragging={dragging} onChooseFile={() => inputRef.current?.click()} />}
    {!state.loading && !state.error && state.sources.length > 0 && <ProjectSourcesList onPreview={setPreviewSource} onRefresh={(source) => void renewal.refresh(source)} onRemove={setRemoveSource} refreshing={renewal.refreshing} sources={state.sources} />}

    <ProjectSourcePreview onClose={() => setPreviewSource(null)} projectId={projectId} source={previewSource} />
    {textOpen && <ProjectSourceTextDialog onAdded={state.refresh} onClose={() => setTextOpen(false)} projectId={projectId} />}
    {linkOpen && <ProjectSourceLinkDialog onAdded={state.refresh} onClose={() => setLinkOpen(false)} projectId={projectId} />}
    {vaultOpen && <ProjectSourceVaultDialog onAdded={state.refresh} onClose={() => setVaultOpen(false)} projectId={projectId} sources={state.sources} />}
    {removeSource && <ProjectSourceDeleteDialog onClose={() => setRemoveSource(null)} onRemoved={state.refresh} projectId={projectId} source={removeSource} />}
  </section>;
}
