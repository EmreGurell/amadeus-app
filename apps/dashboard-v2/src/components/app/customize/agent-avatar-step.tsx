import { useRef, useState } from "react";
import { Pencil, Plus, Upload } from "@/components/icons";
import { AgentAvatar } from "@/components/app/agent-avatar";
import { useBotEnvironment } from "@/components/app/customize/bot-environment";
import { CharacterStudio } from "@/components/app/customize/character-studio";
import { LOCAL_ENV } from "@/lib/connection-client";
import type { Agent, AvatarLibraryEntry, StoredAvatar } from "@/lib/api";
import { parseCharacter } from "@/lib/bot-character";
import { CHARACTER_PRESETS } from "@/lib/bot-character-presets";
import { t } from "@amadeus/chat-core/i18n";

const MAX_AVATAR_BYTES = 5 * 1024 * 1024;
const BUTTON = "inline-flex h-8 items-center gap-1.5 rounded-lg border border-[var(--customize-border)] px-3.5 text-[13px] font-semibold text-foreground hover:bg-[var(--settings-selected)]";

/** The same character reads the same, whatever the order of its fields on disk. */
function fingerprint(definition: unknown): string {
  return JSON.stringify(parseCharacter(definition));
}

function readDataUrl(file: File): Promise<string> {
  return new Promise((resolve, reject) => {
    const reader = new FileReader();
    reader.onerror = () => reject(new Error(t("Görsel dosyası okunamadı")));
    reader.onload = () => {
      if (typeof reader.result !== "string") reject(new Error(t("Görsel verisi okunamadı")));
      else resolve(reader.result);
    };
    reader.readAsDataURL(file);
  });
}

function imageMime(file: File): string | null {
  if (["image/png", "image/jpeg", "image/webp"].includes(file.type)) return file.type;
  const extension = file.name.toLowerCase().split(".").pop();
  if (extension === "png") return "image/png";
  if (extension === "jpg" || extension === "jpeg") return "image/jpeg";
  if (extension === "webp") return "image/webp";
  return null;
}

function normalizeImageDataUrl(dataUrl: string, mime: string): string | null {
  const match = dataUrl.match(/^data:[^,]*;base64,([\s\S]+)$/);
  return match ? `data:${mime};base64,${match[1]}` : null;
}

function avatarAgent(id: string, name: string): Agent {
  return { id, name, brand: "", engine: null, disabled: false };
}

function LibraryAvatarCard({ entry, selected, onSelect }: { entry: AvatarLibraryEntry; selected: boolean; onSelect: () => void }) {
  return <button aria-pressed={selected} className={`flex h-[100px] w-[88px] flex-col items-center rounded-xl border bg-[var(--customize-input)] px-2 pt-[9px] transition-colors ${selected ? "border-[1.5px] border-[var(--customize-accent)] bg-[var(--settings-selected)]" : "border-[var(--customize-divider)] hover:bg-[var(--settings-selected)]"}`} onClick={onSelect} type="button">
    <AgentAvatar agent={avatarAgent(entry.id, entry.name)} avatarOverride={{ kind: "character", definition: entry.definition }} size={52} />
    <span className={`mt-1.5 max-w-full truncate text-[12px] ${selected ? "text-foreground" : "text-muted-foreground"}`}>{entry.name}</span>
  </button>;
}

export function AgentAvatarStep({ agentId, agentName, avatar, library, loading, error, storageAvailable, storageUnavailableMessage, onAvatarChange, onSaveToLibrary, onRemoveFromLibrary }: {
  agentId: string;
  agentName: string;
  avatar: StoredAvatar | null;
  library: AvatarLibraryEntry[];
  loading: boolean;
  error: string | null;
  storageAvailable: boolean;
  storageUnavailableMessage: string | null;
  onAvatarChange: (avatar: StoredAvatar | null) => void;
  onSaveToLibrary: (definition: unknown) => Promise<void>;
  onRemoveFromLibrary: (entry: AvatarLibraryEntry) => void;
}) {
  const remote = useBotEnvironment().env !== LOCAL_ENV;
  const fileInput = useRef<HTMLInputElement>(null);
  const [fileError, setFileError] = useState<string | null>(null);
  // What the bot looked like when the studio opened, for "Değişiklikleri geri al"; undefined while it is closed.
  const [before, setBefore] = useState<StoredAvatar | null | undefined>(undefined);
  const [saving, setSaving] = useState(false);
  const character = avatar?.kind === "character" ? parseCharacter(avatar.definition) : null;
  const print = character ? JSON.stringify(character) : null;
  const selectedEntry = print === null ? undefined : library.find((entry) => fingerprint(entry.definition) === print);

  function selectAvatar(next: StoredAvatar | null): void {
    setFileError(null);
    onAvatarChange(next);
  }

  function openStudio(start: unknown): void {
    setBefore(avatar);
    if (start) selectAvatar({ kind: "character", definition: start });
  }

  async function handleFile(file: File): Promise<void> {
    setFileError(null);
    if (file.size > MAX_AVATAR_BYTES) {
      setFileError(t("Avatar dosyası 5 MB sınırını aşıyor"));
      return;
    }
    try {
      if (file.name.toLowerCase().endsWith(".json")) {
        const definition = parseCharacter(JSON.parse(await file.text()) as unknown);
        if (!definition) throw new Error(t("Bu dosya bir karakter dosyası (.avatar.json) değil."));
        onAvatarChange({ kind: "character", definition });
        return;
      }
      const mime = imageMime(file);
      if (!mime) throw new Error(t("PNG, JPG, WebP veya .avatar.json dosyası seçin"));
      const dataUrl = normalizeImageDataUrl(await readDataUrl(file), mime);
      if (!dataUrl) throw new Error(t("Görsel verisi okunamadı"));
      onAvatarChange({ kind: "image", dataUrl });
    } catch (cause) {
      setFileError(cause instanceof SyntaxError ? t("Dosya okunamadı; geçerli bir .avatar.json değil.") : cause instanceof Error ? cause.message : t("Avatar dosyası okunamadı"));
    }
  }

  const problem = fileError ?? error;
  const problemLine = problem && <p className="mt-3 rounded-lg border border-warning/30 bg-warning/10 px-3 py-2 text-[12px] leading-4 text-warning" role="alert">{problem}</p>;

  if (before !== undefined && character) {
    return <fieldset className="m-0 min-w-0 border-0 p-0" disabled={!storageAvailable}>
      <CharacterStudio character={character} saving={saving}
        onCancel={() => { selectAvatar(before); setBefore(undefined); }}
        onChange={(next) => selectAvatar({ kind: "character", definition: next })}
        onDone={() => setBefore(undefined)}
        onSaveToLibrary={remote ? undefined : () => { setSaving(true); void onSaveToLibrary(character).finally(() => setSaving(false)); }} />
      {problemLine}
    </fieldset>;
  }

  return <div className="grid gap-5">
    {remote && <p className="rounded-lg border border-[var(--customize-divider)] px-3 py-2 text-[12px] leading-4 text-[var(--customize-hint)]" role="status">{t("Sunucudaki avatar burada gösterilmez. Yeni bir avatar seçersen sunucuya yüklenir.")}</p>}
    {storageUnavailableMessage && <p className="rounded-lg border border-[var(--customize-divider)] px-3 py-2 text-[12px] leading-4 text-[var(--customize-hint)]" role="status">{storageUnavailableMessage}</p>}
    <fieldset className="m-0 min-w-0 border-0 p-0" disabled={!storageAvailable}>
    <div className="grid items-start gap-6 sm:grid-cols-[240px_minmax(0,1fr)]">
      <section aria-label={t("Seçili avatar önizlemesi")} className="flex flex-col items-center rounded-xl border border-[var(--customize-border)] bg-[var(--customize-panel)] px-4 py-5">
        <AgentAvatar agent={avatarAgent(agentId || "new-agent", agentName || t("Yeni Bot"))} avatarOverride={avatar} size={160} />
        <h2 className="mt-4 max-w-full truncate text-[14px] font-semibold text-foreground">{character ? character.name || t("Adsız karakter") : avatar ? t("Özel görsel") : t("Avatar yok")}</h2>
        {character && <button className={`${BUTTON} mt-3`} onClick={() => openStudio(null)} type="button"><Pencil aria-hidden="true" className="size-3.5" />{t("Düzenle")}</button>}
      </section>

      <div className="min-w-0">
        <h2 className="text-[13px] font-medium text-foreground">{t("Karakterler")}</h2>
        <p className="mt-1 text-[13px] leading-4 text-muted-foreground">{t("Kaydettiğin ve botlarının kullandığı karakterler.")}</p>
        {loading && <p className="mt-4 text-[12px] text-[var(--customize-hint)]">{t("Karakterler yükleniyor…")}</p>}
        {!loading && library.length > 0 && <div className="mt-4 grid grid-cols-[repeat(auto-fill,88px)] gap-3">
          {library.map((entry) => <LibraryAvatarCard entry={entry} key={entry.id} onSelect={() => selectAvatar({ kind: "character", definition: entry.definition })} selected={selectedEntry === entry} />)}
        </div>}
        <div className="mt-5 flex flex-wrap items-center gap-2">
          <button className={BUTTON} onClick={() => openStudio(CHARACTER_PRESETS[0])} type="button"><Plus aria-hidden="true" className="size-3.5" />{t("Yeni karakter")}</button>
          <button className={BUTTON} onClick={() => fileInput.current?.click()} type="button"><Upload aria-hidden="true" className="size-3.5" />{t("Dosyadan yükle")}</button>
          <input accept=".json,.png,.jpg,.jpeg,.webp" className="sr-only" onChange={(event) => {
            const file = event.currentTarget.files?.[0];
            if (file) void handleFile(file);
            event.currentTarget.value = "";
          }} ref={fileInput} type="file" />
          {avatar && <button className="inline-flex h-8 items-center px-2 text-[13px] text-muted-foreground hover:text-foreground" onClick={() => selectAvatar(null)} type="button">{t("Avatarı kaldır")}</button>}
          {selectedEntry && !remote && <button className="inline-flex h-8 items-center px-2 text-[13px] text-muted-foreground hover:text-foreground" onClick={() => onRemoveFromLibrary(selectedEntry)} type="button">{t("Listeden sil")}</button>}
        </div>
        <p className="mt-2 text-[12px] leading-4 text-[var(--customize-hint)]">{t("PNG, JPG, WebP ya da .avatar.json · en fazla 5 MB")}</p>
        {problemLine}
      </div>
    </div>
    </fieldset>
  </div>;
}
