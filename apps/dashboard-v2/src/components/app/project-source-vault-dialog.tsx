import { useEffect, useRef, useState } from "react";
import { Check, FileText, FolderLock, Search } from "@/components/icons";
import { ApiError, addProjectSourceVault, browseVault, type ProjectSource, type VaultEntry } from "@/lib/api";
import { ProjectDialogContent } from "@/components/app/chat-projects";
import { projectSourceError } from "@/components/app/project-source-errors";
import { Button } from "@/components/ui/button";
import { Dialog, DialogFooter } from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Spinner } from "@/components/ui/spinner";
import { t } from "@amadeus/chat-core/i18n";

const VAULT_SEARCH_DEBOUNCE_MS = 250;
type VaultAddError = { path: string; message: string };

function useVaultEntries(path: string, query: string) {
  const [entries, setEntries] = useState<VaultEntry[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [attempt, setAttempt] = useState(0);
  useEffect(() => {
    let active = true;
    setEntries([]);
    setLoading(true);
    setError(null);
    void browseVault(path, query).then((result) => {
      if (active) setEntries(result);
    }).catch((reason: unknown) => {
      if (!active) return;
      const unavailable = !(reason instanceof ApiError) || [0, 502, 503].includes(reason.status);
      setError(unavailable ? t("Not klasörüne ulaşılamıyor") : projectSourceError(reason, t("Notlar yüklenemedi.")));
    }).finally(() => {
      if (active) setLoading(false);
    });
    return () => { active = false; };
  }, [attempt, path, query]);
  return { entries, loading, error, retry: () => setAttempt((value) => value + 1) };
}

function useVaultNavigation() {
  const [path, setPath] = useState("");
  const [query, setQuery] = useState("");
  const [search, setSearch] = useState("");
  useEffect(() => {
    const timer = setTimeout(() => setSearch(query.trim()), VAULT_SEARCH_DEBOUNCE_MS);
    return () => clearTimeout(timer);
  }, [query]);
  const navigate = (nextPath: string) => {
    setPath(nextPath);
    setQuery("");
    setSearch("");
  };
  return { path, query, setQuery, search, navigate, debouncing: query.trim() !== search };
}

function useVaultSelection(sources: ProjectSource[]) {
  const [selected, setSelected] = useState<string[]>([]);
  const [added, setAdded] = useState<string[]>([]);
  const addedPaths = new Set([...added, ...sources.flatMap((source) => source.kind === "vault" && source.vault_ref != null ? [source.vault_ref] : [])]);
  const toggle = (path: string) => setSelected((paths) => paths.includes(path) ? paths.filter((value) => value !== path) : [...paths, path]);
  const markAdded = (path: string) => {
    setAdded((paths) => [...paths, path]);
    setSelected((paths) => paths.filter((value) => value !== path));
  };
  return { selected: selected.filter((path) => !addedPaths.has(path)), addedPaths, toggle, markAdded };
}

function useVaultAddition(projectId: number, selection: ReturnType<typeof useVaultSelection>, onAdded: () => Promise<void>, onClose: () => void) {
  const [saving, setSaving] = useState(false);
  const [errors, setErrors] = useState<VaultAddError[]>([]);
  const add = async () => {
    if (saving || selection.selected.length === 0) return;
    setSaving(true);
    setErrors([]);
    const failures: VaultAddError[] = [];
    let succeeded = false;
    try {
      for (const path of selection.selected) {
        try {
          await addProjectSourceVault(projectId, { ref: path });
          selection.markAdded(path);
          succeeded = true;
        } catch (reason) {
          failures.push({ path, message: projectSourceError(reason, t("Not eklenemedi.")) });
          setErrors([...failures]);
        }
      }
      if (succeeded) await onAdded();
      if (failures.length === 0) onClose();
    } finally {
      setSaving(false);
    }
  };
  return { saving, errors, add };
}

function VaultBreadcrumbs({ path, navigate, disabled }: { path: string; navigate: (path: string) => void; disabled: boolean }) {
  const parts = path.split("/").filter(Boolean);
  const crumbs = [{ name: t("Notlar"), path: "" }, ...parts.map((name, index) => ({ name, path: parts.slice(0, index + 1).join("/") }))];
  return <nav aria-label={t("Klasör yolu")} className="mt-2 shrink-0 overflow-x-auto text-[12px] leading-4 text-text-dim">
    <ol className="flex items-center gap-1.5 whitespace-nowrap">
      {crumbs.map((crumb, index) => <li className="flex items-center gap-1.5" key={crumb.path}>
        {index > 0 && <span aria-hidden="true">/</span>}
        <button aria-current={crumb.path === path ? "page" : undefined} aria-label={crumb.path ? t("{path} klasörüne git", { path: crumb.path }) : t("En üst klasöre git")} className="rounded-sm hover:text-foreground focus-visible:outline focus-visible:outline-ring disabled:opacity-50" disabled={disabled} onClick={() => navigate(crumb.path)} type="button">{crumb.name}</button>
      </li>)}
    </ol>
  </nav>;
}

function VaultEntryCheckbox({ entry, checked, disabled, onToggle }: { entry: VaultEntry; checked: boolean; disabled: boolean; onToggle: () => void }) {
  return <span className="relative mt-0.5 size-4 shrink-0">
    <input aria-label={t("{path} seç", { path: entry.path })} checked={checked} className="peer size-4 appearance-none rounded-[4px] border border-[var(--tone-3c3f46)] checked:border-[var(--customize-accent)] checked:bg-[var(--customize-accent)] focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-ring disabled:opacity-50" disabled={disabled} onChange={onToggle} type="checkbox" />
    <Check aria-hidden="true" className="pointer-events-none absolute inset-0 hidden size-4 p-0.5 text-[color:var(--tone-131417)] peer-checked:block peer-disabled:opacity-50" strokeWidth={3} />
  </span>;
}

function VaultEntryRow({ entry, selected, added, searching, saving, onToggle, navigate }: {
  entry: VaultEntry; selected: boolean; added: boolean; searching: boolean; saving: boolean;
  onToggle: () => void; navigate: (path: string) => void;
}) {
  const Icon = entry.type === "folder" ? FolderLock : FileText;
  const subtitle = added ? t("Ekli") : entry.type === "folder" ? t("Klasör · {part} not", { part: entry.notes_capped ? "1000+" : entry.notes ?? 0 }) : t("Not");
  return <li className="flex min-h-[52px] items-center gap-3 border-b border-[var(--tone-25262a)] py-2.5">
    <VaultEntryCheckbox checked={added || selected} disabled={added || saving} entry={entry} onToggle={onToggle} />
    <Icon aria-hidden="true" className="shrink-0 text-text-dim" size={16} strokeWidth={1.7} />
    <div className="min-w-0 flex-1">
      {entry.type === "folder" ? <button aria-label={t("{path} klasörünü aç", { path: entry.path })} className="block max-w-full truncate rounded-sm text-left text-[13px] leading-[17px] text-foreground hover:underline focus-visible:outline focus-visible:outline-ring disabled:opacity-50" disabled={saving} onClick={() => navigate(entry.path)} type="button">{entry.name}</button>
        : <p className="truncate text-[13px] leading-[17px] text-foreground">{entry.name}</p>}
      <p className="mt-0.5 text-[12px] leading-[15px] text-text-dim">{subtitle}</p>
      {searching && <p className="mt-0.5 truncate text-[11px] leading-[14px] text-text-dim" title={entry.path}>{entry.path}</p>}
    </div>
  </li>;
}

function VaultEntriesList({ browser, navigation, selection, saving }: {
  browser: ReturnType<typeof useVaultEntries>; navigation: ReturnType<typeof useVaultNavigation>;
  selection: ReturnType<typeof useVaultSelection>; saving: boolean;
}) {
  if (browser.loading || navigation.debouncing) return <p className="flex items-center gap-2 py-5 text-[12px] text-text-dim" role="status"><Spinner aria-hidden="true" className="size-3.5" />{t("Notlar yükleniyor…")}</p>;
  if (browser.error) return <div className="py-5">
    <p className="text-[12px] text-error" role="alert">{browser.error}</p>
    <Button className="mt-3 h-8 rounded-full text-[12px]" disabled={saving} onClick={browser.retry} type="button" variant="outline">{t("Tekrar dene")}</Button>
  </div>;
  if (browser.entries.length === 0) return <p className="py-5 text-[12px] text-text-dim">{navigation.search ? t("Aramayla eşleşen not ya da klasör yok") : t("Bu klasörde not yok")}</p>;
  return <ul aria-label={t("Not klasörü")}>
    {browser.entries.map((entry) => <VaultEntryRow added={selection.addedPaths.has(entry.path)} entry={entry} key={entry.path} navigate={navigation.navigate} onToggle={() => selection.toggle(entry.path)} saving={saving} searching={Boolean(navigation.search)} selected={selection.selected.includes(entry.path)} />)}
  </ul>;
}

export function ProjectSourceVaultDialog({ projectId, sources, onAdded, onClose }: {
  projectId: number; sources: ProjectSource[]; onAdded: () => Promise<void>; onClose: () => void;
}) {
  const navigation = useVaultNavigation();
  const inputRef = useRef<HTMLInputElement>(null);
  const browser = useVaultEntries(navigation.path, navigation.search);
  const selection = useVaultSelection(sources);
  const addition = useVaultAddition(projectId, selection, onAdded, onClose);
  const close = () => { if (!addition.saving) onClose(); };
  return <Dialog onOpenChange={(open) => { if (!open) close(); }} open>
    <ProjectDialogContent className="flex max-h-[calc(100dvh-2rem)] w-[calc(100%-2rem)] max-w-[520px] flex-col sm:max-w-[520px]" description={t("Seçtiklerin kopyalanmaz. Bot Obsidian'daki güncel halini okur.")} descriptionId="project-source-vault-description" initialFocusRef={inputRef} onClose={close} title={t("Not")}>
      <div className="flex h-[390px] min-h-0 flex-col px-6 pb-6">
        <div className="relative shrink-0">
          <Search aria-hidden="true" className="pointer-events-none absolute top-1/2 left-3 -translate-y-1/2 text-text-dim" size={16} />
          <Input aria-label={t("Not ya da klasör ara")} autoFocus className="h-9 rounded-lg border-[var(--customize-border)] bg-[var(--tone-131417)] pr-3 pl-8 text-[12px]" disabled={addition.saving} onChange={(event) => navigation.setQuery(event.currentTarget.value)} placeholder={t("Not ya da klasör ara")} ref={inputRef} value={navigation.query} />
        </div>
        <VaultBreadcrumbs disabled={addition.saving} navigate={navigation.navigate} path={navigation.path} />
        <div className="mt-2 min-h-0 flex-1 overflow-auto"><VaultEntriesList browser={browser} navigation={navigation} saving={addition.saving} selection={selection} /></div>
        {addition.errors.length > 0 && <ul className="mt-3 max-h-[96px] shrink-0 overflow-auto text-[12px] leading-[18px] text-error" role="alert">{addition.errors.map((error) => <li className="break-words" key={error.path}>{error.path}: {error.message}</li>)}</ul>}
      </div>
      <DialogFooter className="m-0 shrink-0 flex-row justify-end gap-2 border-t border-[var(--customize-border)] bg-transparent px-6 py-4">
        <Button className="h-8 rounded-lg border-[var(--customize-border)] px-4 text-[12px]" disabled={addition.saving} onClick={close} type="button" variant="outline">{t("Vazgeç")}</Button>
        <Button className="h-8 rounded-lg px-5 text-[12px]" disabled={addition.saving || selection.selected.length === 0} onClick={() => void addition.add()} type="button">{addition.saving && <Spinner aria-label={t("Notlar ekleniyor")} className="size-3.5" />}{t("Ekle ({selectedLength})", { selectedLength: selection.selected.length })}</Button>
      </DialogFooter>
    </ProjectDialogContent>
  </Dialog>;
}
