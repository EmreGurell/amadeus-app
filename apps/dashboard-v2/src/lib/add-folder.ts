import { useMemo, useSyncExternalStore } from "react";
import { invoke } from "@tauri-apps/api/core";
import { apiJson, type Project } from "@/lib/api";
import { pickFolder } from "@/lib/folder-picker";
import { folderName, isWindowsPath, isWorkableFolder, sameFolder } from "@/lib/project-path";
import { t } from "@amadeus/chat-core/i18n";

export const FOLDERS_CHANGED_EVENT = "amadeus:folders-changed";
const FOLDER_NAME_MAX_LENGTH = 80;

// Folders added in this window that the lists read earlier do not have yet.
let added: readonly Project[] = [];
const listeners = new Set<() => void>();
const subscribe = (listener: () => void) => { listeners.add(listener); return () => { listeners.delete(listener); }; };
const snapshot = () => added;

// The given list with the folders added since it was read, so that a folder can be used the moment it is added.
export function useFolders(projects: Project[]): Project[] {
  const extra = useSyncExternalStore(subscribe, snapshot, snapshot);
  return useMemo(() => {
    const missing = extra.filter((folder) => !projects.some((project) => project.id === folder.id));
    return missing.length ? [...projects, ...missing] : projects;
  }, [extra, projects]);
}

export function addedFolderIds(): number[] {
  return added.map((folder) => folder.id);
}

// For the folders added before a read of the backend's list began, that list is the truth: one removed since must not
// come back from here.
export function forgetAddedFolders(ids: Iterable<number>): void {
  const gone = new Set(ids);
  if (!added.some((folder) => gone.has(folder.id))) return;
  added = added.filter((folder) => !gone.has(folder.id));
  listeners.forEach((listener) => listener());
}

export function unworkableFolderText(homeDir: string): string {
  return isWindowsPath(homeDir)
    ? t("Bu klasörde çalışılamaz. Başka bir klasör seç; sürücünün tamamı, kullanıcı klasörünün kendisi, gizli klasörler, sistem klasörleri ve ağ paylaşımları olmaz.")
    : t("Bu klasörde çalışılamaz. Ev klasörünün içinden bir klasör seç; ev klasörünün kendisi, gizli klasörler ve sistem klasörleri olmaz.");
}

// Asks for a folder of this computer and registers it, unless it is registered already. Null: the person chose none.
// Throws an Error whose message can be shown.
export async function addFolderFromComputer(projects: readonly Project[]): Promise<Project | null> {
  let homeDir: string;
  let folder: string | null;
  try {
    homeDir = await invoke<string>("desktop_home_dir");
    folder = await pickFolder(homeDir || undefined);
  } catch { throw new Error(t("Klasör seçilemedi.")); }
  if (folder === null) return null;
  const picked = folder;
  if (!isWorkableFolder(picked, homeDir)) throw new Error(unworkableFolderText(homeDir));
  const known = [...projects, ...added].find((project) => sameFolder(project.repo_path, picked, homeDir));
  if (known) return known;
  const name = Array.from(folderName(picked)).slice(0, FOLDER_NAME_MAX_LENGTH).join("");
  let project: Project;
  try { project = await apiJson<Project>("backend", "POST", "/projects", { name, repo_path: picked, vault_note: name }); }
  catch { throw new Error(t("Klasör eklenemedi.")); }
  added = [...added, project];
  listeners.forEach((listener) => listener());
  window.dispatchEvent(new Event(FOLDERS_CHANGED_EVENT));
  return project;
}
