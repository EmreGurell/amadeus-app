import { useCallback, useEffect, useRef, useState, type AnchorHTMLAttributes, type MouseEvent } from "react";
import { openUrl } from "@tauri-apps/plugin-opener";
import { MessageResponse } from "@/components/ai-elements/message";
import { MemoryPillButton, relativeAge } from "@/components/app/customize/memory-dialog-ui";
import {
  createNote, deleteNote, forgetNoteDraft, isNoteConflict, keepNoteDraft, NOTE_LINK_PREFIX, noteErrorText, noteFolder, noteLinks, noteMarkdown, noteTitle, readNote, readNoteDraft, saveNote,
  type Note, type NoteChange, type NoteLinks,
} from "@/lib/notes";
import { t } from "@amadeus/chat-core/i18n";

// A link to another note is a button the page answers; a web address opens in the browser, never in the app's window.
function NoteAnchor({ href = "", children }: AnchorHTMLAttributes<HTMLAnchorElement>) {
  const className = "cursor-pointer text-left underline underline-offset-2 hover:opacity-80";
  if (href.startsWith(NOTE_LINK_PREFIX)) {
    let target = "";
    try { target = decodeURIComponent(href.slice(NOTE_LINK_PREFIX.length)); } catch { /* not a link of ours */ }
    return <button className={className} data-note-target={target} type="button">{children}</button>;
  }
  if (!/^(https?|mailto):/i.test(href)) return <span>{children}</span>;
  return <a className={className} href={href} onClick={(event) => {
    event.preventDefault();
    void openUrl(href).catch((error: unknown) => console.warn("Bağlantı açılamadı:", error));
  }}>{children}</a>;
}
const COMPONENTS = { a: NoteAnchor };

export interface NoteViewProps {
  path: string;
  onOpen: (path: string, approved?: boolean) => void;
  onDeleted: (change: NoteChange) => void;
  onChanged: () => void;
  onDirtyChange: (dirty: boolean) => void;
}

// One note, read or being written. Mounted anew for every path.
export function NoteView({ path, onOpen, onDeleted, onChanged, onDirtyChange }: NoteViewProps) {
  const [note, setNote] = useState<Note | null>(null);
  const [links, setLinks] = useState<NoteLinks | null>(null);
  const [draft, setDraft] = useState<string | null>(null);
  const [message, setMessage] = useState<string | null>(null);
  const [conflict, setConflict] = useState(false);
  const [busy, setBusy] = useState(false);
  const live = useRef(true);
  const first = useRef(true);
  const editing = useRef(false);
  editing.current = draft !== null;
  const dirty = draft !== null && draft !== note?.content;

  const reads = useRef(0);

  const load = useCallback(async () => {
    const read = ++reads.current;
    // An edit that began meanwhile keeps the text it was begun on; of two reads the later one counts.
    const current = () => live.current && !editing.current && read === reads.current;
    try {
      const next = await readNote(path);
      if (!current()) return;
      const kept = first.current ? readNoteDraft(path) : null;
      if (kept && kept.content !== next.content) {
        first.current = false;
        setNote({ ...next, digest: kept.digest });
        setDraft(kept.content);
        setMessage(t("Kaydedilmemiş yazdıkların geri getirildi."));
        return;
      }
      setNote((current) => current?.digest === next.digest ? current : next);
      if (next.content === "" && first.current) setDraft(""); // a new note is there to be written
      first.current = false;
      setMessage(null);
    } catch (error) {
      if (current()) { setNote(null); setMessage(noteErrorText(error, t("Not açılamadı."))); }
      return;
    }
    try {
      const next = await noteLinks(path);
      if (live.current && read === reads.current) setLinks(next);
    } catch { /* the note is readable without them */ }
  }, [path]);

  useEffect(() => {
    live.current = true;
    void load();
    // Obsidian, or a bot, may have written while the app was behind.
    const onFocus = () => { if (!editing.current) void load(); };
    window.addEventListener("focus", onFocus);
    return () => { live.current = false; window.removeEventListener("focus", onFocus); };
  }, [load]);
  useEffect(() => { onDirtyChange(dirty); }, [dirty, onDirtyChange]);
  useEffect(() => () => onDirtyChange(false), [onDirtyChange]);
  const base = note?.digest;
  useEffect(() => {
    if (!dirty || base === undefined) return;
    const timer = setTimeout(() => keepNoteDraft({ path, content: draft, digest: base }), 300);
    return () => clearTimeout(timer);
  }, [base, dirty, draft, path]);
  // Left with the person's consent; closing the app does not come by here.
  useEffect(() => () => forgetNoteDraft(path), [path]);

  const run = async (work: () => Promise<void>, fallback: string) => {
    if (busy) return;
    setBusy(true);
    setMessage(null);
    try { await work(); }
    catch (error) {
      if (!live.current) return;
      if (draft === null && isNoteConflict(error)) await load();
      setConflict(isNoteConflict(error) && draft !== null);
      setMessage(noteErrorText(error, fallback));
    } finally { if (live.current) setBusy(false); }
  };
  const stopEditing = () => { editing.current = false; setDraft(null); setConflict(false); forgetNoteDraft(path); };
  const giveUp = () => { setMessage(null); stopEditing(); void load(); };
  const save = () => run(async () => {
    if (!note || draft === null) return;
    const saved = dirty ? await saveNote(path, draft, note.digest) : null;
    if (!live.current) return;
    // Shown as it was saved; reading it again could show another writer's.
    if (saved) setNote({ ...note, content: draft, digest: saved.after ?? "", modified_at: saved.at });
    stopEditing();
    void noteLinks(path).then((next) => { if (live.current) setLinks(next); }).catch(() => {});
    onChanged();
  }, t("Not kaydedilemedi; yazdıkların duruyor."));
  // Both versions stay: what was typed becomes a note of its own.
  const saveBeside = () => run(async () => {
    if (draft === null) return;
    const now = new Date();
    const stamp = [now.getHours(), now.getMinutes(), now.getSeconds()].map((n) => String(n).padStart(2, "0")).join(".");
    const folder = noteFolder(path);
    const beside = t("{part}{noteTitle} (benim sürümüm {stamp}).md", { part: folder ? `${folder}/` : "", noteTitle: noteTitle(path), stamp });
    await createNote(beside, draft);
    onChanged();
    if (live.current) onOpen(beside, true);
  }, t("Ayrı not olarak kaydedilemedi; yazdıkların duruyor."));
  const remove = () => run(async () => { if (note) onDeleted(await deleteNote(path, note.digest)); }, t("Not silinemedi."));

  const onBodyClick = (event: MouseEvent) => {
    const target = (event.target as Element).closest<HTMLElement>("[data-note-target]")?.dataset.noteTarget;
    if (target === undefined) return;
    const found = links?.links.find((link) => link.target === target)?.path;
    if (found) onOpen(found);
    else setMessage(links ? t("\"{target}\" adında bir not yok.", { target }) : t("Bağlantılar yükleniyor; birazdan tekrar dene."));
  };

  return <section aria-label={noteTitle(path)} className="flex min-h-0 min-w-0 flex-1 flex-col">
    <header className="flex shrink-0 items-start justify-between gap-4 px-8 pt-3 pb-3">
      <div className="min-w-0">
        <h1 className="truncate text-[18px] leading-6 font-semibold text-foreground">{noteTitle(path)}</h1>
        <p className="mt-0.5 truncate text-[12px] leading-4 text-text-dim">{[noteFolder(path), note?.modified_at && relativeAge(note.modified_at)].filter(Boolean).join(" · ")}</p>
      </div>
      {note && <div className="flex shrink-0 gap-2">
        {draft === null ? <>
          <MemoryPillButton disabled={busy} onClick={() => void remove()}>{t("Sil")}</MemoryPillButton>
          <MemoryPillButton disabled={busy || !note.digest} onClick={() => { setMessage(null); setDraft(note.content); }} variant="primary">{t("Düzenle")}</MemoryPillButton>
        </> : <>
          <MemoryPillButton disabled={busy} onClick={giveUp}>{t("Vazgeç")}</MemoryPillButton>
          <MemoryPillButton disabled={busy || conflict} onClick={() => void save()} variant="primary">{t("Kaydet")}</MemoryPillButton>
        </>}
      </div>}
    </header>
    {message && <div className="mx-8 mb-3 flex shrink-0 flex-wrap items-center gap-3 text-[12px] leading-[18px] text-foreground" role="alert">
      <p>{message}</p>
      {!note && draft === null && <MemoryPillButton disabled={busy} onClick={() => { setMessage(null); void load(); }}>{t("Yeniden dene")}</MemoryPillButton>}
      {conflict && <MemoryPillButton disabled={busy} onClick={() => void saveBeside()}>{t("Ayrı not olarak kaydet")}</MemoryPillButton>}
    </div>}
    {draft !== null
      ? <textarea aria-label={t("Not metni")} autoFocus className="min-h-0 flex-1 resize-none bg-transparent px-8 pb-6 font-mono text-[13px] leading-[20px] text-foreground outline-none" disabled={busy}
        onChange={(event) => setDraft(event.currentTarget.value)}
        onKeyDown={(event) => { if (event.key === "s" && (event.metaKey || event.ctrlKey)) { event.preventDefault(); if (!conflict) void save(); } }}
        spellCheck={false} value={draft} />
      : <div className="min-h-0 flex-1 overflow-y-auto px-8 pb-10">
        {!note && !message && <p className="text-[12px] text-text-dim" role="status">{t("Yükleniyor…")}</p>}
        {note && <div className="max-w-[760px] text-[14px] leading-[22px] text-foreground" onClick={onBodyClick}>
          {noteMarkdown(note.content).trim() ? <MessageResponse components={COMPONENTS}>{noteMarkdown(note.content)}</MessageResponse>
            : <p className="text-[12px] text-text-dim">{t("Bu not boş.")}</p>}
        </div>}
        {note && links && links.backlinks.length > 0 && <div className="mt-8 max-w-[760px] border-t border-[var(--customize-border)] pt-4">
          <h2 className="text-[12px] font-semibold text-muted-foreground">{t("Bu nota bağlananlar")}</h2>
          <ul className="mt-2 flex flex-wrap gap-2">
            {links.backlinks.map((other) => <li key={other}><button className="rounded-lg border border-[var(--customize-border)] px-3 py-1 text-[12px] text-foreground hover:bg-[var(--settings-selected)]" onClick={() => onOpen(other)} title={other} type="button">{noteTitle(other)}</button></li>)}
          </ul>
        </div>}
      </div>}
  </section>;
}
