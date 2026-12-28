import { useCallback, useEffect, useState, type FormEvent } from "react";
import { MemoryDialogFrame, memoryFieldClassName, MemoryPillButton, relativeAge } from "@/components/app/customize/memory-dialog-ui";
import { relaunchApp } from "@/components/app/storage-access-notice";
import { Input } from "@/components/ui/input";
import { pickFolder as pickFolderDefault } from "@/lib/folder-picker";
import {
  createNote, newNotePath, noteChanges, noteErrorText, noteTitle, notesLocation, saveNotesLocation, undoNoteChange,
  type NoteChange, type NoteLocation,
} from "@/lib/notes";
import { t } from "@amadeus/chat-core/i18n";

const ACTIONS: Record<NoteChange["action"], string> = { create: t("oluşturuldu"), append: t("eklendi"), replace: t("değiştirildi"), delete: t("silindi") };

export function NewNoteDialog({ folder, onClose, onCreated }: { folder: string; onClose: () => void; onCreated: (path: string) => void }) {
  const [name, setName] = useState("");
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const submit = async (event: FormEvent) => {
    event.preventDefault();
    if (busy) return;
    const path = newNotePath(folder, name);
    if (!path) { setError(t("Bu ad kullanılamaz. /, \\ ve : içermeyen bir ad yaz.")); return; }
    setBusy(true);
    setError(null);
    try { await createNote(path, ""); onCreated(path); }
    catch (reason) { setError(noteErrorText(reason, t("Not oluşturulamadı."))); setBusy(false); }
  };
  return <MemoryDialogFrame description={folder ? t("\"{folder}\" klasöründe", { folder }) : t("Not klasöründe")} footer={<><span /><div className="flex gap-2">
    <MemoryPillButton onClick={onClose}>{t("Vazgeç")}</MemoryPillButton>
    <MemoryPillButton disabled={busy || !name.trim()} form="new-note" type="submit" variant="primary">{t("Oluştur")}</MemoryPillButton>
  </div></>} onOpenChange={(open) => { if (!open) onClose(); }} open size="note" title={t("Yeni not")}>
    <form className="px-6 pb-5" id="new-note" onSubmit={(event) => void submit(event)}>
      <Input aria-label={t("Notun adı")} autoFocus className={memoryFieldClassName()} onChange={(event) => setName(event.currentTarget.value)} placeholder={t("Notun adı")} value={name} />
      {error && <p className="mt-2 text-[12px] text-error" role="alert">{error}</p>}
    </form>
  </MemoryDialogFrame>;
}

export function NoteChangesDialog({ onClose, onOpen, onUndone }: { onClose: () => void; onOpen: (path: string) => void; onUndone: () => void }) {
  const [changes, setChanges] = useState<NoteChange[] | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const load = useCallback(async () => {
    try { setChanges(await noteChanges()); }
    catch (reason) { setError(noteErrorText(reason, t("Değişiklikler alınamadı."))); }
  }, []);
  useEffect(() => { void load(); }, [load]);
  const undo = async (id: string) => {
    setBusy(true);
    setError(null);
    try { await undoNoteChange(id); onUndone(); }
    catch (reason) { setError(noteErrorText(reason, t("Geri alınamadı."))); }
    await load();
    setBusy(false);
  };
  return <MemoryDialogFrame description={t("Amadeus'ta yapılan son değişiklikler. Obsidian'da yaptıkların burada görünmez.")} footer={<><span /><MemoryPillButton onClick={onClose}>{t("Kapat")}</MemoryPillButton></>}
    onOpenChange={(open) => { if (!open) onClose(); }} open size="sync" title={t("Değişiklikler")}>
    <div className="min-h-0 flex-1 overflow-y-auto px-6 pb-4">
      {error && <p className="py-2 text-[12px] text-error" role="alert">{error}</p>}
      {!changes && !error && <p className="py-4 text-[12px] text-text-dim" role="status">{t("Yükleniyor…")}</p>}
      {changes?.length === 0 && <p className="py-4 text-[12px] text-text-dim">{t("Henüz değişiklik yok.")}</p>}
      <ul>
        {changes?.map((change) => <li className="flex items-center gap-3 border-b border-[var(--settings-row-divider)] py-2.5" key={change.id}>
          <div className="min-w-0 flex-1">
            <button className="block max-w-full truncate text-left text-[13px] text-foreground hover:underline" onClick={() => onOpen(change.path)} title={change.path} type="button">{noteTitle(change.path)}</button>
            <p className="text-[12px] leading-[15px] text-text-dim">{[ACTIONS[change.action] ?? change.action, change.by, relativeAge(change.at)].join(" · ")}</p>
          </div>
          {change.undone ? <span className="text-[12px] text-text-dim">{t("geri alındı")}</span>
            : <MemoryPillButton aria-label={t("{noteTitle}: geri al", { noteTitle: noteTitle(change.path) })} disabled={busy} onClick={() => void undo(change.id)}>{t("Geri al")}</MemoryPillButton>}
        </li>)}
      </ul>
    </div>
  </MemoryDialogFrame>;
}

export function NotesLocationDialog({ onClose, pickFolder = pickFolderDefault, relaunch = relaunchApp }: {
  onClose: () => void; pickFolder?: (defaultPath?: string) => Promise<string | null>; relaunch?: () => Promise<void>;
}) {
  const [location, setLocation] = useState<NoteLocation | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  useEffect(() => {
    let live = true;
    notesLocation().then((next) => { if (live) setLocation(next); })
      .catch((reason: unknown) => { if (live) setError(noteErrorText(reason, t("Klasör bilgisi alınamadı."))); });
    return () => { live = false; };
  }, []);
  const run = async (work: () => Promise<void>, fallback: string) => {
    setBusy(true);
    setError(null);
    try { await work(); } catch (reason) { setError(noteErrorText(reason, fallback)); }
    setBusy(false);
  };
  const choose = () => run(async () => {
    const folder = await pickFolder(location?.folder);
    if (folder) setLocation(await saveNotesLocation(folder));
  }, t("Klasör seçilemedi."));
  const card = "rounded-lg border border-[var(--customize-border)] p-4";
  return <MemoryDialogFrame description={t("Notlarını hem sen hem botların buradan okur.")} footer={<><span /><MemoryPillButton onClick={onClose}>{t("Kapat")}</MemoryPillButton></>}
    onOpenChange={(open) => { if (!open) onClose(); }} open size="note" title={t("Notlar nerede")}>
    <div className="flex flex-col gap-3 px-6 pb-5">
      <div className={card}>
        <div className="flex items-center justify-between gap-3">
          <p className="text-[13px] font-semibold text-foreground">{t("Bu bilgisayar")}</p>
          <span className="text-[12px] text-success">{t("Seçili")}</span>
        </div>
        <p className="mt-1 text-[12px] leading-[17px] text-muted-foreground">{t("Notlar bu bilgisayardaki bir klasörde durur. Aynı klasörü Obsidian'da da açabilirsin.")}</p>
        {location && <p className="mt-2 text-[12px] break-all text-foreground">{location.folder}</p>}
        {location && !location.found && <p className="mt-1 text-[12px] text-error">{t("Bu klasör bulunamadı.")}</p>}
        {location?.next && <p className="mt-2 text-[12px] leading-[17px] break-all text-foreground">{t("Yeniden başlatınca kullanılacak: {next}", { next: location.next })}</p>}
        <div className="mt-3 flex gap-2">
          <MemoryPillButton disabled={busy || !location} onClick={() => void choose()}>{t("Başka klasör seç")}</MemoryPillButton>
          {location?.next && <MemoryPillButton disabled={busy} onClick={() => void run(relaunch, t("Yeniden başlatılamadı. Uygulamayı kapatıp aç."))} variant="primary">{t("Yeniden başlat")}</MemoryPillButton>}
        </div>
        <p className="mt-2 text-[12px] leading-4 text-text-dim">{t("Klasör değiştirmek notları taşımaz. Yeniden başlatınca çalışan işler durur.")}</p>
      </div>
      <div className={`${card} opacity-60`}>
        <p className="text-[13px] font-semibold text-foreground">{t("Kendi sunucum")}</p>
        <p className="mt-1 text-[12px] leading-[17px] text-muted-foreground">{t("Bilgisayar kapalıyken de telefondan ulaşmak için. Henüz hazır değil; eşitleme özelliğiyle gelecek.")}</p>
      </div>
      {error && <p className="text-[12px] text-error" role="alert">{error}</p>}
    </div>
  </MemoryDialogFrame>;
}
