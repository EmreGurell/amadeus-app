import { useCallback, useEffect, useRef, useState } from "react";
import { FileText, Folder, FolderCog, History, NotebookText, Plus, Search } from "@/components/icons";
import { EMPTY_PRIMARY, EmptyState } from "@/components/app/empty-state";
import { MemoryPillButton } from "@/components/app/customize/memory-dialog-ui";
import { NoteView } from "@/components/app/notes/note-view";
import { NewNoteDialog, NoteChangesDialog, NotesLocationDialog } from "@/components/app/notes/notes-dialogs";
import { Input } from "@/components/ui/input";
import { ApiError, browseVault, type VaultEntry } from "@/lib/api";
import { noteErrorText, noteFolder, noteTitle, readNoteDraft, searchNotes, undoNoteChange, type NoteChange, type NoteHit } from "@/lib/notes";
import { t } from "@amadeus/chat-core/i18n";

export type NotesRoute = { page: "notes"; path?: string };

const SEARCH_DEBOUNCE_MS = 250;

interface NotesPageProps {
  route: NotesRoute;
  // approved: what was typed is saved, the question about losing it is not asked.
  onNavigate: (route: NotesRoute, approved?: boolean) => unknown;
  onDirtyChange: (dirty: boolean) => void;
}

function useNoteList(folder: string, search: string, version: number) {
  const [entries, setEntries] = useState<VaultEntry[] | null>(null);
  const [hits, setHits] = useState<NoteHit[] | null>(null);
  const [error, setError] = useState<string | null>(null);
  useEffect(() => { setEntries(null); }, [folder]);
  useEffect(() => { setHits(null); }, [search]);
  useEffect(() => {
    let live = true;
    const done = () => { if (live) setError(null); };
    const failed = (reason: unknown) => {
      if (live) setError(reason instanceof ApiError && reason.status === 503 ? t("Not klasörü bulunamadı.") : noteErrorText(reason, t("Notlar alınamadı.")));
    };
    if (search) void searchNotes(search).then((next) => { if (live) setHits(next); done(); }).catch(failed);
    else void browseVault(folder).then((next) => { if (live) setEntries(next); done(); }).catch(failed);
    return () => { live = false; };
  }, [folder, search, version]);
  return { entries, hits, error };
}

export function NotesPage({ route, onNavigate, onDirtyChange }: NotesPageProps) {
  const [folder, setFolder] = useState(() => route.path ? noteFolder(route.path) : "");
  const [typed, setTyped] = useState("");
  const [search, setSearch] = useState("");
  const [version, setVersion] = useState(0);
  const [dialog, setDialog] = useState<"new" | "changes" | "location" | null>(null);
  const [deleted, setDeleted] = useState<NoteChange | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const [viewVersion, setViewVersion] = useState(0);
  const { entries, hits, error } = useNoteList(folder, search, version);
  const dirty = useRef(false);
  const dirtyChanged = useCallback((value: boolean) => { dirty.current = value; onDirtyChange(value); }, [onDirtyChange]);
  const refresh = useCallback(() => setVersion((value) => value + 1), []);
  useEffect(() => {
    const timer = setTimeout(() => setSearch(typed.trim()), SEARCH_DEBOUNCE_MS);
    return () => clearTimeout(timer);
  }, [typed]);
  useEffect(() => {
    window.addEventListener("focus", refresh);
    return () => window.removeEventListener("focus", refresh);
  }, [refresh]);

  const open = useCallback((path: string, approved?: boolean) => {
    setNotice(null);
    setDeleted(null);
    void onNavigate({ page: "notes", path }, approved);
  }, [onNavigate]);
  const onDeleted = (change: NoteChange) => {
    void onNavigate({ page: "notes" }, true);
    setDeleted(change);
    refresh();
  };
  const undoDelete = async () => {
    if (!deleted) return;
    try { await undoNoteChange(deleted.id); refresh(); open(deleted.path); }
    catch (reason) { setNotice(noteErrorText(reason, t("Geri alınamadı."))); }
  };

  const unsaved = route.path ? null : readNoteDraft();
  const crumbs = [{ name: t("Notlar"), path: "" }, ...folder.split("/").filter(Boolean).map((name, index, parts) => ({ name, path: parts.slice(0, index + 1).join("/") }))];
  const row = "flex w-full items-center gap-2 rounded-md px-2 py-1.5 text-left text-[13px] leading-[18px] text-foreground hover:bg-[var(--settings-selected)] data-[active=true]:bg-[var(--settings-selected)]";
  const tool = "flex size-8 items-center justify-center rounded-lg text-muted-foreground hover:bg-white/5 hover:text-foreground";
  // Beside an open side panel the page can be too narrow for two columns: the list then goes on top.
  return <main className="@container flex min-h-0 flex-1"><div className="flex min-h-0 min-w-0 flex-1 @max-[600px]:flex-col">
    <aside aria-label={t("Not listesi")} className="flex w-[280px] shrink-0 flex-col border-r border-[var(--customize-border)] px-3 pt-2 pb-3 @max-[600px]:max-h-[40%] @max-[600px]:w-full @max-[600px]:border-r-0 @max-[600px]:border-b">
      <div className="flex shrink-0 items-center gap-1">
        <div className="relative min-w-0 flex-1">
          <Search aria-hidden="true" className="pointer-events-none absolute top-1/2 left-3 size-3.5 -translate-y-1/2 text-text-dim" />
          <Input aria-label={t("Notlarda ara")} autoComplete="off" className="h-8 rounded-lg border-[var(--customize-divider)] bg-[var(--customize-input)] pr-3 pl-8 text-[12px] focus-visible:ring-0" onChange={(event) => setTyped(event.currentTarget.value)} placeholder={t("Notlarda ara")} value={typed} />
        </div>
        <button aria-label={t("Yeni not")} className={tool} onClick={() => setDialog("new")} title={t("Yeni not")} type="button"><Plus aria-hidden="true" size={16} /></button>
        <button aria-label={t("Değişiklikler")} className={tool} onClick={() => setDialog("changes")} title={t("Değişiklikler")} type="button"><History aria-hidden="true" size={15} /></button>
        <button aria-label={t("Notlar nerede")} className={tool} onClick={() => setDialog("location")} title={t("Notlar nerede")} type="button"><FolderCog aria-hidden="true" size={15} /></button>
      </div>
      {!search && <nav aria-label={t("Klasör yolu")} className="mt-2 shrink-0 px-2 text-[12px] leading-4 text-text-dim">
        <ol className="flex flex-wrap items-center gap-x-1.5">{crumbs.map((crumb, index) => <li className="flex min-w-0 items-center gap-1.5" key={crumb.path}>
          {index > 0 && <span aria-hidden="true">/</span>}
          <button aria-current={crumb.path === folder ? "page" : undefined} className="truncate hover:text-foreground" onClick={() => setFolder(crumb.path)} type="button">{crumb.name}</button>
        </li>)}</ol>
      </nav>}
      <div className="mt-2 min-h-0 flex-1 overflow-y-auto">
        {error && <div className="px-2 py-2 text-[12px] text-error" role="alert"><p>{error}</p><MemoryPillButton className="mt-2 text-foreground" onClick={refresh}>{t("Tekrar dene")}</MemoryPillButton></div>}
        {!error && (search ? !hits : !entries) && <p className="px-2 py-2 text-[12px] text-text-dim" role="status">{t("Yükleniyor…")}</p>}
        {search ? hits && <ul aria-label={t("Arama sonuçları")}>
          {hits.length === 0 && <li className="px-2 py-2 text-[12px] text-text-dim">{t("Sonuç yok")}</li>}
          {hits.map((hit) => <li key={hit.path}><button className={`${row} flex-col items-start gap-0.5`} data-active={hit.path === route.path} onClick={() => open(hit.path)} title={hit.path} type="button">
            <span className="w-full truncate">{noteTitle(hit.path)}</span>
            <span className="line-clamp-2 w-full text-[12px] leading-[15px] text-text-dim">{hit.snippet}</span>
          </button></li>)}
        </ul> : entries && <ul aria-label={t("Notlar")}>
          {entries.length === 0 && <li className="px-2 py-2 text-[12px] text-text-dim">{t("Bu klasörde not yok")}</li>}
          {entries.map((entry) => <li key={entry.path}><button className={row} data-active={entry.path === route.path} onClick={() => entry.type === "folder" ? setFolder(entry.path) : open(entry.path)} title={entry.name} type="button">
            {entry.type === "folder" ? <Folder aria-hidden="true" className="shrink-0 text-text-dim" size={14} /> : <FileText aria-hidden="true" className="shrink-0 text-text-dim" size={14} />}
            <span className="min-w-0 flex-1 truncate">{entry.type === "folder" ? entry.name : noteTitle(entry.path)}</span>
            {entry.type === "folder" && <span className="text-[12px] text-text-dim">{entry.notes_capped ? "1000+" : entry.notes ?? 0}</span>}
          </button></li>)}
        </ul>}
      </div>
    </aside>
    {route.path
      ? <NoteView key={`${viewVersion}:${route.path}`} onChanged={refresh} onDeleted={onDeleted} onDirtyChange={dirtyChanged} onOpen={open} path={route.path} />
      : <section className="flex min-w-0 flex-1 flex-col items-center justify-center gap-3 overflow-y-auto px-8 py-6 text-center text-[13px] text-text-dim">
        {deleted ? <><p>{t("\"{noteTitle}\" silindi.", { noteTitle: noteTitle(deleted.path) })}</p><MemoryPillButton className="text-foreground" onClick={() => void undoDelete()}>{t("Geri al")}</MemoryPillButton></>
          : <div className="w-full max-w-[520px]"><EmptyState icon={NotebookText} title={t("Notların")} action={<button className={EMPTY_PRIMARY} onClick={() => setDialog("new")} type="button">{t("Yeni not")}</button>}>
            {t("Notların bu bilgisayarda düz dosya olarak durur. Botlara sohbette “bunu notlarıma ekle” ya da “notlarımda ara” diyebilirsin; değiştirdikleri her şeyi buradan geri alabilirsin.")}
          </EmptyState></div>}
        {unsaved && <><p>{t("\"{noteTitle}\" notunda kaydedilmemiş yazın var.", { noteTitle: noteTitle(unsaved.path) })}</p><MemoryPillButton className="text-foreground" onClick={() => open(unsaved.path)}>{t("Aç")}</MemoryPillButton></>}
        {notice && <p className="text-error" role="alert">{notice}</p>}
      </section>}
    {dialog === "new" && <NewNoteDialog folder={search ? "" : folder} onClose={() => setDialog(null)} onCreated={(path) => { setDialog(null); refresh(); open(path); }} />}
    {dialog === "changes" && <NoteChangesDialog onClose={() => setDialog(null)} onOpen={(path) => { setDialog(null); open(path); }}
      onUndone={() => { refresh(); if (!dirty.current) setViewVersion((value) => value + 1); }} />}
    {dialog === "location" && <NotesLocationDialog onClose={() => setDialog(null)} />}
  </div></main>;
}
