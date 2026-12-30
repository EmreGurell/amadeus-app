import { ProjectPhoto, ProjectPhotoPicker } from "@/components/app/project-photo";
import { ProjectRecipeExport, ProjectRecipeImport } from "@/components/app/project-recipe";
import { readProjectPhoto, writeProjectPhoto } from "@/lib/project-photo";
import "./project-visuals.scss";
import { useCallback, useEffect, useRef, useState, type ComponentType, type CSSProperties, type ReactNode, type RefObject } from "react";
import { cn } from "cn";
import {
  BookOpen, Briefcase, ChartColumn, Code, FlaskConical, Folder, Globe, Heart, Info, MoreHorizontal, Pen, Star, X,
} from "@/components/icons";
import { ApiError, CHAT_PROJECT_COLORS, CHAT_PROJECT_ICONS, apiJson, apiStream, createChatProject, deleteChatProject,
  getChatProject, listChatProjectSessions, listChatProjects, updateChatProject,
  type ChatProject, type ChatProjectColor, type ChatProjectIcon, type Project,
  type Agent, type ChatProjectSession } from "@/lib/api";
import { AddFolderIcon } from "@/components/app/icons";
import { subscribeToChangeStream } from "@/components/app/change-stream";
import { ConfirmDialog } from "@/components/app/confirm-dialog";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/ui/dropdown-menu";
import { Input } from "@/components/ui/input";
import { Spinner } from "@/components/ui/spinner";
import { Textarea } from "@/components/ui/textarea";
import { pickFolder } from "@/lib/folder-picker";
import { folderName, isWindowsPath, isWorkableFolder, sameFolder } from "@/lib/project-path";
import { ChatListRow, ChatListRowsProvider } from "@/components/app/chat-list-row";
import { ProjectSourcesPanel, useProjectSources } from "@/components/app/project-sources";
import { t } from "@amadeus/chat-core/i18n";

const PROJECT_NAME_MAX_LENGTH = 80;
const PROJECT_INSTRUCTIONS_MAX_LENGTH = 8_000;

function limitProjectText(value: string, maxLength: number): string {
  return Array.from(value).slice(0, maxLength).join("");
}

const PROJECT_COLOR_HEX: Record<ChatProjectColor, string> = {
  gray: "#969CA3", red: "#FF5C69", orange: "#F09450", yellow: "#D6B64F",
  green: "#65AE82", blue: "#6C9BE8", purple: "#A889E8", pink: "#DA82B4",
};

type ProjectIconComponent = ComponentType<{ className?: string; size?: number; style?: CSSProperties; "aria-hidden"?: boolean }>;

const PROJECT_ICON_COMPONENTS: Record<ChatProjectIcon, ProjectIconComponent> = {
  folder: Folder,
  code: Code,
  pen: Pen,
  book: BookOpen,
  chart: ChartColumn,
  star: Star,
  heart: Heart,
  globe: Globe,
  flask: FlaskConical,
  briefcase: Briefcase,
};

const PROJECT_ICON_LABELS: Record<ChatProjectIcon, string> = {
  folder: t("Klasör"), code: t("Kod"), pen: t("Yazı"), book: t("Kitap"), chart: t("Grafik"),
  star: t("Yıldız"), heart: t("Kalp"), globe: t("Dünya"), flask: t("Deney"), briefcase: t("İş"),
};

export function ChatProjectMark({ color, icon, size = 18 }: { color: ChatProjectColor; icon: ChatProjectIcon; size?: number }) {
  const Icon = PROJECT_ICON_COMPONENTS[icon];
  return <Icon aria-hidden={true} className="shrink-0" size={size} style={{ color: PROJECT_COLOR_HEX[color] }} />;
}

export function ChatProjectSessionLink({ project, onOpen, style }: {
  project: ChatProject;
  onOpen: () => void;
  style?: CSSProperties;
}) {
  return <button aria-label={t("{projectName} projesine git", { projectName: project.name })}
    className="absolute top-1/2 flex -translate-y-1/2 items-center gap-1.5 rounded-sm px-2 py-1 text-[12px] text-muted-foreground hover:bg-surface hover:text-foreground"
    onClick={onOpen} style={style} type="button">
    <ProjectPhoto projectId={project.id} size={16} fallback={<ChatProjectMark color={project.color} icon={project.icon} size={14} />} />
    <span className="max-w-[180px] truncate">{project.name}</span>
  </button>;
}

export function useChatProjects(): {
  chatProjects: ChatProject[];
  reloadChatProjects: () => Promise<void>;
  removeMissingChatProject: (projectId: number) => void;
} {
  const [chatProjects, setChatProjects] = useState<ChatProject[]>([]);
  const requestSequence = useRef(0);
  const reloadChatProjects = useCallback(async () => {
    const sequence = ++requestSequence.current;
    try {
      const projects = await listChatProjects();
      if (sequence === requestSequence.current) setChatProjects(projects);
    } catch {
      if (sequence === requestSequence.current) console.warn("Proje listesi yenilenemedi.");
    }
  }, []);
  const removeMissingChatProject = useCallback((projectId: number) => {
    setChatProjects((projects) => projects.filter((project) => project.id !== projectId));
    void reloadChatProjects();
  }, [reloadChatProjects]);

  useEffect(() => {
    void reloadChatProjects();
    return subscribeToChangeStream(apiStream, {
      collections: ["chat_projects"],
      onRefresh: () => { void reloadChatProjects(); },
      onChange: (_event, refresh) => refresh(),
    });
  }, [reloadChatProjects]);

  return { chatProjects, reloadChatProjects, removeMissingChatProject };
}

function IconColorPicker({ color, icon, onColorChange, onIconChange }: {
  color: ChatProjectColor;
  icon: ChatProjectIcon;
  onColorChange: (color: ChatProjectColor) => void;
  onIconChange: (icon: ChatProjectIcon) => void;
}) {
  const [open, setOpen] = useState(false);
  return (
    <div className="relative shrink-0">
      <button aria-expanded={open} aria-label={t("Proje simgesini ve rengini seç")} className="flex size-9 items-center justify-center rounded-md border border-[var(--customize-border)] bg-transparent hover:bg-[var(--surface)]" onClick={() => setOpen((value) => !value)} type="button">
        <ChatProjectMark color={color} icon={icon} size={18} />
      </button>
      {open && <div aria-label={t("Proje simgesi ve rengi")} className="absolute top-11 left-0 z-20 w-[248px] rounded-lg border border-[var(--customize-border)] bg-[var(--customize-panel)] p-3 shadow-[shadow:var(--shadow-popover-sm)]">
        <div aria-label={t("Proje rengi")} className="flex items-center justify-between gap-1" role="group">
          {CHAT_PROJECT_COLORS.map((option) => <button aria-label={t("{option} rengi", { option })} aria-pressed={color === option} className="flex size-6 items-center justify-center rounded-full" key={option} onClick={() => onColorChange(option)} type="button">
            <span className={`size-4 rounded-full ${color === option ? "ring-2 ring-foreground ring-offset-2 ring-offset-[color:var(--customize-panel)]" : ""}`} style={{ backgroundColor: PROJECT_COLOR_HEX[option] }} />
          </button>)}
        </div>
        <div aria-label={t("Proje simgesi")} className="mt-3 grid grid-cols-5 gap-1" role="group">
          {CHAT_PROJECT_ICONS.map((option) => {
            const Icon = PROJECT_ICON_COMPONENTS[option];
            return <button aria-label={t("{value} simgesi", { value: PROJECT_ICON_LABELS[option] })} aria-pressed={icon === option} className="flex size-9 items-center justify-center rounded-md text-muted-foreground hover:bg-[var(--tone-292a2e)] hover:text-foreground aria-pressed:bg-[var(--tone-292a2e)] aria-pressed:text-foreground" key={option} onClick={() => onIconChange(option)} type="button">
              <Icon aria-hidden={true} size={17} />
            </button>;
          })}
        </div>
      </div>}
    </div>
  );
}

export function ProjectDialogContent({ children, title, onClose, descriptionId, description, className, initialFocusRef }: {
  children: ReactNode;
  title: string;
  onClose: () => void;
  descriptionId: string;
  description?: string;
  className?: string;
  initialFocusRef?: RefObject<HTMLElement | null>;
}) {
  return (
    <DialogContent aria-describedby={descriptionId} className={cn("max-w-[440px] gap-0 rounded-xl border border-[var(--customize-border)] bg-[var(--customize-panel)] p-0 text-foreground shadow-[shadow:var(--shadow-dialog-lg)] sm:max-w-[440px]", className)} onOpenAutoFocus={initialFocusRef ? (event) => { event.preventDefault(); initialFocusRef.current?.focus(); } : undefined} overlayClassName="bg-[var(--tone-050506)]/[0.62]" showCloseButton={false}>
      <DialogHeader className={cn("relative shrink-0 gap-0 px-5 pt-5 pb-4", description && "px-6 pb-6")}>
        <DialogTitle className="text-[16px] leading-5 font-semibold">{title}</DialogTitle>
        {description && <DialogDescription className="mt-1 text-[12px] leading-[17px] text-muted-foreground" id={descriptionId}>{description}</DialogDescription>}
        <button aria-label={t("Kapat")} className="absolute top-4 right-4 flex size-7 items-center justify-center rounded-sm text-text-dim hover:bg-white/5 hover:text-foreground" onClick={onClose} type="button"><X aria-hidden="true" size={17} strokeWidth={1.6} /></button>
      </DialogHeader>
      {children}
    </DialogContent>
  );
}

function useChatProjectCreate(open: boolean, onOpenChange: (open: boolean) => void, onCreated: (project: ChatProject) => void) {
  const [name, setName] = useState("");
  const [icon, setIcon] = useState<ChatProjectIcon>("folder");
  const [color, setColor] = useState<ChatProjectColor>("blue");
  const [error, setError] = useState<string | null>(null);
  const [saving, setSaving] = useState(false);

  useEffect(() => {
    if (!open) { setName(""); setIcon("folder"); setColor("blue"); setError(null); }
  }, [open]);

  const createProject = async () => {
    const trimmedName = name.trim();
    if (!trimmedName || saving) return;
    setSaving(true);
    setError(null);
    try {
      const project = await createChatProject({ name: trimmedName, icon, color });
      onCreated(project);
      onOpenChange(false);
    } catch {
      setError(t("Proje oluşturulamadı."));
    } finally {
      setSaving(false);
    }
  };
  return { name, setName, icon, setIcon, color, setColor, error, saving, createProject };
}

function ProjectCreateForm({ name, setName, icon, setIcon, color, setColor, error, saving, createProject, onCancel }: {
  name: string;
  setName: (name: string) => void;
  icon: ChatProjectIcon;
  setIcon: (icon: ChatProjectIcon) => void;
  color: ChatProjectColor;
  setColor: (color: ChatProjectColor) => void;
  error: string | null;
  saving: boolean;
  createProject: () => void;
  onCancel: () => void;
}) {
  return (
    <form className="px-5" onSubmit={(event) => { event.preventDefault(); createProject(); }}>
      <div className="flex items-center gap-2">
        <IconColorPicker color={color} icon={icon} onColorChange={setColor} onIconChange={setIcon} />
        <Input aria-label={t("Proje adı")} autoFocus className="h-9 border-[var(--customize-border)] bg-transparent text-[13px] placeholder:text-text-dim" onChange={(event) => setName(limitProjectText(event.target.value, PROJECT_NAME_MAX_LENGTH))} placeholder={t("Proje adı")} value={name} />
      </div>
      <div className="mt-4 flex items-start gap-2.5 rounded-md bg-[var(--tone-222327)] px-3 py-3 text-[12px] leading-[17px] text-muted-foreground" id="project-create-description">
        <Info aria-hidden="true" className="mt-0.5 shrink-0 text-text-dim" size={15} />
        <DialogDescription className="text-[12px] leading-[17px]">{t("Projeler sohbetleri ve talimatları tek yerde tutar.")}</DialogDescription>
      </div>
      {error && <p className="mt-3 text-[12px] text-error" role="alert">{error}</p>}
      <DialogFooter className="mt-4 -mx-5 flex-row gap-2 border-t border-[var(--customize-border)] bg-transparent px-5 py-4">
        <Button className="h-8 rounded-lg border-[var(--customize-border)] px-4 text-[12px]" disabled={saving} onClick={onCancel} type="button" variant="outline">{t("Vazgeç")}</Button>
        <Button className="h-8 rounded-lg px-4 text-[12px]" disabled={!name.trim() || saving} type="submit">
          {saving && <Spinner className="size-3.5" />}
          {t("Proje oluştur")}
        </Button>
      </DialogFooter>
    </form>
  );
}

export function CreateChatProjectDialog({ open, onOpenChange, onCreated }: {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  onCreated: (project: ChatProject) => void;
}) {
  const form = useChatProjectCreate(open, onOpenChange, onCreated);
  return <Dialog onOpenChange={onOpenChange} open={open}>
    <ProjectDialogContent descriptionId="project-create-description" onClose={() => onOpenChange(false)} title={t("Proje oluştur")}>
      <ProjectCreateForm {...form} onCancel={() => onOpenChange(false)} />
    </ProjectDialogContent>
  </Dialog>;
}

function unworkableFolderText(homeDir: string): string {
  return isWindowsPath(homeDir)
    ? t("Bu klasörde çalışılamaz. Başka bir klasör seç; sürücünün tamamı, kullanıcı klasörünün kendisi, gizli klasörler, sistem klasörleri ve ağ paylaşımları olmaz.")
    : t("Bu klasörde çalışılamaz. Ev klasörünün içinden bir klasör seç; ev klasörünün kendisi, gizli klasörler ve sistem klasörleri olmaz.");
}

function useChatProjectSettings(project: ChatProject | null, open: boolean, onOpenChange: (open: boolean) => void,
  onSaved: (project: ChatProject) => void, repositories: Project[], chatProjects: ChatProject[], homeDir: string) {
  const [name, setName] = useState("");
  const [icon, setIcon] = useState<ChatProjectIcon>("folder");
  const [color, setColor] = useState<ChatProjectColor>("blue");
  const [instructions, setInstructions] = useState("");
  const [photo, setPhoto] = useState<string | null>(null);
  const [repoId, setRepoId] = useState<number | null>(null);
  // A folder picked from the computer that isn't registered yet: registered on save, so cancelling leaves nothing behind.
  const [newFolder, setNewFolder] = useState<string | null>(null);
  // Registered here but not yet in the caller's list: a retry after a failed save uses it again.
  const [addedRepo, setAddedRepo] = useState<Project | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [saving, setSaving] = useState(false);
  const knownRepos = addedRepo && !repositories.some((repo) => repo.id === addedRepo.id) ? [...repositories, addedRepo] : repositories;

  useEffect(() => {
    if (!open || !project) return;
    setNewFolder(null);
    setName(project.name); setIcon(project.icon); setColor(project.color); setRepoId(project.repo?.id ?? null);
    setInstructions(project.instructions); setPhoto(readProjectPhoto(project.id)); setError(null);
  }, [open, project?.id]);

  const chooseFolder = async () => {
    let folder: string | null;
    try { folder = await pickFolder(homeDir || undefined); }
    catch { setError(t("Klasör seçilemedi.")); return; }
    if (folder === null) return;
    if (!isWorkableFolder(folder, homeDir)) { setError(unworkableFolderText(homeDir)); return; }
    const picked = folder;
    // The linked folders too: the list of registered ones may not have arrived yet.
    const linked = [project, ...chatProjects].flatMap((item) => item?.repo ? [item.repo] : []);
    const registered = [...knownRepos, ...linked].filter((repo) => sameFolder(repo.repo_path, picked, homeDir));
    const free = registered.find((repo) => !chatProjects.some((other) => other.id !== project?.id && other.repo?.id === repo.id));
    if (registered.length > 0 && !free) { setError(t("Bu klasör başka bir projeye bağlı.")); return; }
    setError(null);
    setRepoId(free?.id ?? null);
    setNewFolder(free ? null : picked);
  };

  const unlinkFolder = () => { setRepoId(null); setNewFolder(null); setError(null); };

  const saveProject = async () => {
    if (!project || !name.trim() || saving) return;
    setSaving(true);
    setError(null);
    let linkedId = repoId;
    if (newFolder !== null) {
      try {
        const label = limitProjectText(folderName(newFolder), PROJECT_NAME_MAX_LENGTH);
        const repo = await apiJson<Project>("backend", "POST", "/projects", { name: label, repo_path: newFolder, vault_note: label });
        linkedId = repo.id;
        setAddedRepo(repo); setRepoId(repo.id); setNewFolder(null);
      } catch {
        setError(t("Klasör eklenemedi.")); setSaving(false);
        return;
      }
    }
    try {
      const updated = await updateChatProject(project.id, {
        name: name.trim(), icon, color, instructions, repo_id: linkedId,
      });
      try { writeProjectPhoto(project.id, photo); }
      catch { onSaved(updated); setError(t("Ayarlar kaydedildi; fotoğraf bu bilgisayara kaydedilemedi.")); return; }
      onSaved(updated);
      onOpenChange(false);
    } catch (reason) {
      setError(reason instanceof ApiError && reason.status === 409
        ? t("Bu klasör başka bir projeye bağlı veya kullanılamıyor.")
        : t("Proje ayarları kaydedilemedi."));
    } finally {
      setSaving(false);
    }
  };
  return { name, setName, icon, setIcon, color, setColor, photo, setPhoto, instructions, setInstructions, repoId, setRepoId,
    newFolder, knownRepos, chooseFolder, unlinkFolder, error, saving, saveProject };
}

function ProjectSettingsForm({ project, knownRepos, chatProjects, homeDir, newFolder, chooseFolder, unlinkFolder, name, setName, icon, setIcon, color, setColor,
  photo, setPhoto, instructions, setInstructions, repoId, setRepoId, error, saving, saveProject, onCancel }: {
  project: ChatProject;
  knownRepos: Project[];
  chatProjects: ChatProject[];
  homeDir: string;
  newFolder: string | null;
  chooseFolder: () => Promise<void>;
  unlinkFolder: () => void;
  name: string;
  setName: (name: string) => void;
  icon: ChatProjectIcon;
  setIcon: (icon: ChatProjectIcon) => void;
  color: ChatProjectColor;
  setColor: (color: ChatProjectColor) => void;
  photo: string | null;
  setPhoto: (photo: string | null) => void;
  instructions: string;
  setInstructions: (instructions: string) => void;
  repoId: number | null;
  setRepoId: (repoId: number | null) => void;
  error: string | null;
  saving: boolean;
  saveProject: () => void;
  onCancel: () => void;
}) {
  const [photoBusy, setPhotoBusy] = useState(false);
  const linkedRepo = project.repo?.id === repoId ? project.repo : knownRepos.find((repo) => repo.id === repoId);
  const linkedPath = newFolder ?? linkedRepo?.repo_path ?? "";
  return (
    <form className="px-5" onSubmit={(event) => { event.preventDefault(); if (!photoBusy) saveProject(); }}>
      <div className="flex items-center gap-2">
        <IconColorPicker color={color} icon={icon} onColorChange={setColor} onIconChange={setIcon} />
        <Input aria-label={t("Proje adı")} autoFocus className="h-9 border-[var(--customize-border)] bg-transparent text-[13px]" onChange={(event) => setName(limitProjectText(event.target.value, PROJECT_NAME_MAX_LENGTH))} value={name} />
      </div>
      <ProjectPhotoPicker value={photo} onChange={setPhoto} onBusyChange={setPhotoBusy} disabled={saving} />
      <div className="mt-5 flex flex-col gap-2">
        <label className="text-[12px] font-medium text-foreground" htmlFor="project-repo">{t("Klasör")}</label>
        {repoId !== null || newFolder !== null ? <div className="flex min-h-9 items-center gap-3 rounded-md border border-[var(--customize-border)] px-3 py-1.5">
          <span className="min-w-0 flex-1">
            <span className="block truncate text-[13px] text-foreground">{newFolder !== null ? folderName(newFolder) : linkedRepo?.name ?? t("Klasör")}</span>
            {linkedPath && <span className="block truncate font-mono text-[11px] text-muted-foreground" title={linkedPath}>{formatRepoPath(linkedPath, homeDir)}</span>}
          </span>
          <button className="shrink-0 text-[12px] text-muted-foreground hover:text-foreground" disabled={saving} onClick={() => void chooseFolder()} type="button">{t("Değiştir")}</button>
          <button className="shrink-0 text-[12px] text-muted-foreground hover:text-foreground" disabled={saving} onClick={unlinkFolder} type="button">{t("Bağlantıyı kaldır")}</button>
        </div> : <>
          <Button className="h-9 justify-start gap-2 rounded-md border-[var(--customize-border)] px-3 text-[13px] font-normal" disabled={saving}
            id="project-repo" onClick={() => void chooseFolder()} type="button" variant="outline"><AddFolderIcon size={16} />{t("Bilgisayardan klasör seç")}</Button>
          {knownRepos.length > 0 && <select aria-label={t("Klasör")} className="h-9 rounded-md border border-[var(--customize-border)] bg-transparent px-3 text-[13px] text-foreground"
            disabled={saving} onChange={(event) => setRepoId(event.target.value ? Number(event.target.value) : null)} value="">
            <option className="bg-[var(--customize-panel)]" value="">{t("Ya da eklenmiş bir klasör seç")}</option>
            {knownRepos.map((repo) => {
              const assignedElsewhere = chatProjects.some((candidate) => candidate.id !== project.id && candidate.repo?.id === repo.id);
              return <option className="bg-[var(--customize-panel)]" disabled={assignedElsewhere} key={repo.id} value={repo.id}>
                {repo.name}{assignedElsewhere ? t(" · başka projeye bağlı") : ""}
              </option>;
            })}
          </select>}
        </>}
      </div>
      <div className="mt-5 flex flex-col gap-2">
        <label className="text-[12px] font-medium text-foreground" htmlFor="project-instructions">{t("Talimatlar")}</label>
        <Textarea aria-describedby="project-settings-description" id="project-instructions" onChange={(event) => setInstructions(limitProjectText(event.target.value, PROJECT_INSTRUCTIONS_MAX_LENGTH))} rows={6} value={instructions} />
        <DialogDescription className="text-[12px] leading-[17px]" id="project-settings-description">{t("Bu projedeki sohbetlerde Amadeus bu talimatlara uyar.")}</DialogDescription>
      </div>
      {error && <p className="mt-3 text-[12px] text-error" role="alert">{error}</p>}
      <DialogFooter className="mt-5 -mx-5 flex-row gap-2 border-t border-[var(--customize-border)] bg-transparent px-5 py-4">
        <Button className="h-8 rounded-lg border-[var(--customize-border)] px-4 text-[12px]" disabled={saving} onClick={onCancel} type="button" variant="outline">{t("Vazgeç")}</Button>
        <Button className="h-8 rounded-lg px-4 text-[12px]" disabled={!name.trim() || saving || photoBusy} type="submit">
          {saving && <Spinner className="size-3.5" />}
          {t("Kaydet")}
        </Button>
      </DialogFooter>
    </form>
  );
}

export function ChatProjectSettingsDialog({ project, open, onOpenChange, onSaved, repositories = [], chatProjects = [], homeDir = "" }: {
  project: ChatProject | null;
  open: boolean;
  onOpenChange: (open: boolean) => void;
  onSaved: (project: ChatProject) => void;
  repositories?: Project[];
  chatProjects?: ChatProject[];
  homeDir?: string;
}) {
  const form = useChatProjectSettings(project, open, onOpenChange, onSaved, repositories, chatProjects, homeDir);
  return <Dialog onOpenChange={onOpenChange} open={open}>
    <ProjectDialogContent descriptionId="project-settings-description" onClose={() => onOpenChange(false)} title={t("Proje ayarları")}>
      {project && <ProjectSettingsForm {...form} chatProjects={chatProjects} homeDir={homeDir} onCancel={() => onOpenChange(false)} project={project} />}
    </ProjectDialogContent>
  </Dialog>;
}

export const PROJECT_PAGE_CHAT_LIMIT = 6;

function ProjectSessionList({ sessions, onOpenSession, onShowAll, streamingSessionIds }: {
  sessions: ChatProjectSession[];
  onOpenSession: (sessionId: number) => void;
  onShowAll?: () => void;
  streamingSessionIds?: ReadonlySet<number>;
}) {
  if (sessions.length === 0) return <p className="mt-6 text-[13px] leading-5 text-text-dim">{t("Bu projede henüz sohbet yok.")}</p>;
  const shown = onShowAll ? sessions.slice(0, PROJECT_PAGE_CHAT_LIMIT) : sessions;
  const now = new Date();
  return <div className="mt-4">
    <ul className="flex flex-col gap-1">
      {shown.map((session) => <li key={session.id}>
        <ChatListRow now={now} onOpen={onOpenSession} preview={session.last_message_preview} session={session}
          streaming={streamingSessionIds?.has(session.id)} />
      </li>)}
    </ul>
    {onShowAll && sessions.length > shown.length && <button className="mt-2 rounded-lg px-3 py-2 text-[13px] text-muted-foreground hover:text-foreground focus-visible:outline-none focus-visible:ring-1 focus-visible:ring-ring"
      onClick={onShowAll} type="button">{t("Tümünü göster ({sessionsLength})", { sessionsLength: sessions.length })}</button>}
  </div>;
}

function useChatProject(projectId: number, onProjectMissing: (projectId: number) => void) {
  const [project, setProject] = useState<ChatProject | null>(null);
  const [loading, setLoading] = useState(true);
  const [notFound, setNotFound] = useState(false);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    let active = true;
    let initialLoad = true;
    let refreshSequence = 0;
    setLoading(true); setNotFound(false); setError(null); setProject(null);
    const refreshProject = () => {
      const sequence = ++refreshSequence;
      if (initialLoad) setLoading(true);
      setError(null);
      void getChatProject(projectId).then((row) => {
        if (!active || sequence !== refreshSequence) return;
        setProject(row);
        setNotFound(false);
      }).catch((reason: unknown) => {
        if (!active || sequence !== refreshSequence) return;
        if (reason instanceof ApiError && reason.status === 404) {
          setProject(null); setNotFound(true); onProjectMissing(projectId);
        } else setError(t("Proje yüklenemedi."));
      }).finally(() => {
        if (!active || sequence !== refreshSequence) return;
        if (initialLoad) setLoading(false);
        initialLoad = false;
      });
    };
    refreshProject();
    const unsubscribe = subscribeToChangeStream(apiStream, {
      collections: ["chat_projects"],
      onRefresh: refreshProject,
      onChange: (_event, refresh) => refresh(),
    });
    return () => { active = false; unsubscribe(); };
  }, [projectId, onProjectMissing]);

  return { project, setProject, loading, notFound, error };
}

function useChatProjectSessions(projectId: number, enabled: boolean, onProjectMissing: (projectId: number) => void) {
  const [sessions, setSessions] = useState<ChatProjectSession[]>([]);
  const [loading, setLoading] = useState(false);
  const [notFound, setNotFound] = useState(false);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    if (!enabled) return;
    let active = true;
    let initialLoad = true;
    let refreshSequence = 0;
    setLoading(true); setSessions([]); setNotFound(false); setError(null);
    const refreshSessions = () => {
      const sequence = ++refreshSequence;
      if (initialLoad) setLoading(true);
      setError(null);
      void listChatProjectSessions(projectId).then((rows) => {
        if (!active || sequence !== refreshSequence) return;
        setSessions(rows);
      }).catch((reason: unknown) => {
        if (!active || sequence !== refreshSequence) return;
        if (reason instanceof ApiError && reason.status === 404) { setNotFound(true); onProjectMissing(projectId); }
        else setError(t("Proje sohbetleri yüklenemedi."));
      }).finally(() => {
        if (!active || sequence !== refreshSequence) return;
        if (initialLoad) setLoading(false);
        initialLoad = false;
      });
    };
    refreshSessions();
    const unsubscribe = subscribeToChangeStream(apiStream, {
      collections: ["chat_sessions"],
      onRefresh: refreshSessions,
      onChange: (_event, refresh) => refresh(),
    });
    return () => { active = false; unsubscribe(); };
  }, [projectId, enabled, onProjectMissing]);

  return { sessions, loading, notFound, error };
}

function useChatProjectDeletion(project: ChatProject | null, onProjectDeleted: () => void) {
  const [open, setOpen] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const requestDelete = () => { setError(null); setOpen(true); };
  const deleteProject = async () => {
    if (!project || busy) return;
    setBusy(true); setError(null);
    try { await deleteChatProject(project.id); try { writeProjectPhoto(project.id, null); } catch { /* The project is already deleted. */ } setOpen(false); onProjectDeleted(); }
    catch { setError(t("Proje silinemedi.")); }
    finally { setBusy(false); }
  };
  return { open, setOpen, busy, error, requestDelete, deleteProject };
}

function ProjectPageHeader({ project, onSettings, onDelete }: { project: ChatProject; onSettings: () => void; onDelete: () => void }) {
  const [recipeOpen, setRecipeOpen] = useState(false);
  return <div className="flex items-start justify-between gap-5">
    <div className="flex min-w-0 items-center gap-3">
      <button aria-label={t("Proje fotoğrafını değiştir")} onClick={onSettings} type="button" className="shrink-0 rounded-lg focus-visible:outline-none focus-visible:ring-1 focus-visible:ring-ring"><ProjectPhoto projectId={project.id} size={36} fallback={<ChatProjectMark color={project.color} icon={project.icon} size={28} />} /></button>
      <h1 className="truncate text-[26px] leading-8 font-semibold tracking-[-0.03em]">{project.name}</h1>
    </div>
    <DropdownMenu>
      <DropdownMenuTrigger asChild><Button aria-label={t("Proje menüsü")} className="-mr-2 text-muted-foreground" size="icon-sm" variant="ghost"><MoreHorizontal aria-hidden="true" size={19} /></Button></DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="w-44">
        <DropdownMenuItem onSelect={onSettings}>{t("Proje ayarları")}</DropdownMenuItem>
        {project.repo && <DropdownMenuItem onSelect={() => setRecipeOpen(true)}>{t("Tarifi dışa aktar")}</DropdownMenuItem>}
        <DropdownMenuItem onSelect={onDelete} variant="destructive">{t("Projeyi sil")}</DropdownMenuItem>
      </DropdownMenuContent>
    </DropdownMenu>
    {project.repo && <ProjectRecipeExport repoId={project.repo.id} open={recipeOpen} onOpenChange={setRecipeOpen} />}
  </div>;
}

export function formatRepoPath(repoPath: string, homeDir: string): string {
  const normalizedPath = repoPath.replaceAll("\\", "/").replace(/\/$/, "");
  const normalizedHome = homeDir.replaceAll("\\", "/").replace(/\/$/, "");
  if (!normalizedHome || (normalizedPath !== normalizedHome && !normalizedPath.startsWith(`${normalizedHome}/`))) return repoPath;
  return normalizedPath === normalizedHome ? "~" : `~/${normalizedPath.slice(normalizedHome.length + 1)}`;
}

function ProjectSessionsContent({ loading, error, sessions, onOpenSession, onShowAll, streamingSessionIds }: {
  loading: boolean; error: string | null; sessions: ChatProjectSession[];
  onOpenSession: (sessionId: number) => void; onShowAll?: () => void; streamingSessionIds?: ReadonlySet<number>;
}) {
  if (loading) return <p className="mt-6 text-[13px] text-text-dim" role="status">{t("Sohbetler yükleniyor…")}</p>;
  if (error) return <p className="mt-6 text-[13px] text-error" role="alert">{error}</p>;
  return <ProjectSessionList onOpenSession={onOpenSession} onShowAll={onShowAll} sessions={sessions} streamingSessionIds={streamingSessionIds} />;
}

function ProjectDialogs({ project, settingsOpen, deleteState, repositories, chatProjects, homeDir, onSettingsOpenChange, onProjectSaved }: {
  project: ChatProject; settingsOpen: boolean; deleteState: ReturnType<typeof useChatProjectDeletion>;
  repositories: Project[]; chatProjects: ChatProject[]; homeDir: string;
  onSettingsOpenChange: (open: boolean) => void; onProjectSaved: (project: ChatProject) => void;
}) {
  return <>
    <ChatProjectSettingsDialog chatProjects={chatProjects} homeDir={homeDir} onOpenChange={onSettingsOpenChange} onSaved={onProjectSaved}
      open={settingsOpen} project={project} repositories={repositories} />
    <ConfirmDialog busy={deleteState.busy} description={<>{t("\"{projectName}\" silinecek. Sohbetler silinmez; projeden çıkarılır. Bu işlem geri alınamaz.", { projectName: project.name })}</>} error={deleteState.error}
      onConfirm={() => void deleteState.deleteProject()} onOpenChange={deleteState.setOpen} open={deleteState.open} title={t("Projeyi sil")} />
  </>;
}

function ProjectLoadingMessage({ children, error = false }: { children: string; error?: boolean }) {
  return <main className="min-h-0 flex-1 overflow-y-auto"><p className={`mx-auto mt-16 max-w-[640px] px-6 text-[13px] ${error ? "text-error" : "text-text-dim"}`} role={error ? "alert" : "status"}>{children}</p></main>;
}

export function ChatProjectPage({ projectId, onProjectMissing, onProjectChanged, onProjectDeleted, onOpenSession,
  onShowAllSessions, agents, streamingSessionIds, repositories = [], chatProjects = [], homeDir = "", openSourceId = null,
  onOpenSourceHandled, children }: {
  onShowAllSessions?: () => void; agents?: readonly Agent[]; streamingSessionIds?: ReadonlySet<number>;
  projectId: number; onProjectMissing: (projectId: number) => void; onProjectChanged: () => void; onProjectDeleted: () => void;
  onOpenSession: (sessionId: number) => void;
  repositories?: Project[];
  chatProjects?: ChatProject[];
  homeDir?: string;
  // A source to show (a context chunk's chip in a chat): the sources tab opens with its preview.
  openSourceId?: number | null;
  onOpenSourceHandled?: () => void;
  children?: ReactNode | ((project: ChatProject) => ReactNode);
}) {
  const page = useChatProject(projectId, onProjectMissing);
  const sessions = useChatProjectSessions(projectId, page.project !== null, onProjectMissing);
  const sources = useProjectSources(projectId, onProjectMissing, page.project !== null);
  const [settingsOpen, setSettingsOpen] = useState(false);
  const deleteState = useChatProjectDeletion(page.project, onProjectDeleted);
  const [tabState, setTabState] = useState<{ projectId: number; tab: "sessions" | "sources" }>({ projectId, tab: "sessions" });
  const activeTab = tabState.projectId === projectId ? tabState.tab : "sessions";
  const selectTab = (tab: "sessions" | "sources") => setTabState({ projectId, tab });
  useEffect(() => {
    if (openSourceId != null) setTabState({ projectId, tab: "sources" });
  }, [openSourceId, projectId]);

  if (page.loading) return <ProjectLoadingMessage>{t("Proje yükleniyor…")}</ProjectLoadingMessage>;
  if (page.notFound || sessions.notFound || sources.notFound) return <ProjectLoadingMessage>{t("Bu proje bulunamadı.")}</ProjectLoadingMessage>;
  if (!page.project) return <ProjectLoadingMessage error>{page.error ?? t("Proje yüklenemedi.")}</ProjectLoadingMessage>;

  const content = typeof children === "function" ? children(page.project) : children;
  return <main className="min-h-0 flex-1 overflow-y-auto">
    <div className="mx-auto w-full max-w-[1120px] px-6 pt-10 pb-12">
      <ProjectPageHeader onDelete={deleteState.requestDelete} onSettings={() => setSettingsOpen(true)} project={page.project} />
      {page.project.repo && <div className="mt-1.5 flex items-center gap-3 text-[12px] leading-4 text-text-dim">
        <span className="min-w-0 truncate">{formatRepoPath(page.project.repo.repo_path, homeDir ?? "")}</span>
        {page.project.repo.github_url && <a className="shrink-0 text-muted-foreground underline-offset-2 hover:text-foreground hover:underline"
          href={page.project.repo.github_url} rel="noreferrer" target="_blank">{t("GitHub")}</a>}
      </div>}
      {content && <div className="mt-7">{content}</div>}
      <div aria-label={t("Proje bölümleri")} className={`${content ? "mt-8" : "mt-11"} flex gap-2 border-b border-[var(--tone-292b30)] pb-2`} role="tablist">
        <button aria-controls="project-sessions-panel" aria-selected={activeTab === "sessions"} className={`rounded-md px-3 py-1.5 text-[13px] leading-5 ${activeTab === "sessions" ? "bg-surface text-foreground" : "text-text-dim hover:text-foreground"}`} id="project-sessions-tab" onClick={() => selectTab("sessions")} role="tab" type="button">{t("Sohbetler")}</button>
        <button aria-controls="project-sources-panel" aria-selected={activeTab === "sources"} className={`rounded-md px-3 py-1.5 text-[13px] leading-5 ${activeTab === "sources" ? "bg-surface text-foreground" : "text-text-dim hover:text-foreground"}`} id="project-sources-tab" onClick={() => selectTab("sources")} role="tab" type="button">{t("Kaynaklar")}</button>
      </div>
      <div aria-labelledby="project-sessions-tab" hidden={activeTab !== "sessions"} id="project-sessions-panel" role="tabpanel" tabIndex={0}>
        <ChatListRowsProvider agents={agents}>
          <ProjectSessionsContent error={sessions.error} loading={sessions.loading} onOpenSession={onOpenSession} onShowAll={onShowAllSessions}
            sessions={sessions.sessions} streamingSessionIds={streamingSessionIds} />
        </ChatListRowsProvider>
      </div>
      <ProjectSourcesPanel active={activeTab === "sources"} id="project-sources-panel" projectId={projectId} state={sources}
        requestedSourceId={openSourceId} onRequestHandled={onOpenSourceHandled} />
    </div>
    <ProjectDialogs chatProjects={chatProjects ?? []} homeDir={homeDir ?? ""} deleteState={deleteState} onProjectSaved={(updated) => { page.setProject(updated); onProjectChanged(); }}
      onSettingsOpenChange={setSettingsOpen} project={page.project} repositories={repositories ?? []} settingsOpen={settingsOpen} />
  </main>;
}

export function AddRepoPage({ onCancel, onCreated, homeDir = "" }: {
  onCancel: () => void; onCreated: (project: ChatProject) => void; homeDir?: string;
}) {
  const [name, setName] = useState("");
  const [repoPath, setRepoPath] = useState("");
  const [createdRepo, setCreatedRepo] = useState<Project | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [saving, setSaving] = useState(false);
  const validRepoPath = repoPath !== "" && isWorkableFolder(repoPath, homeDir);

  const chooseFolder = async () => {
    try {
      const selectedPath = await pickFolder(homeDir || undefined);
      if (selectedPath === null) return;
      setRepoPath(selectedPath);
      setName(limitProjectText(folderName(selectedPath), PROJECT_NAME_MAX_LENGTH));
      setError(null);
    } catch {
      setError(t("Klasör seçilemedi."));
    }
  };

  const addRepo = async () => {
    const trimmedName = name.trim();
    const trimmedPath = repoPath.trim();
    if (saving || (!createdRepo && (!trimmedName || !validRepoPath))) return;
    let repoWasCreated = createdRepo !== null;
    setSaving(true);
    setError(null);
    try {
      const repo = createdRepo ?? await apiJson<Project>("backend", "POST", "/projects", {
          name: trimmedName, repo_path: trimmedPath, vault_note: trimmedName,
        });
      repoWasCreated = true;
      setCreatedRepo(repo);
      const project = await createChatProject({ name: repo.name, icon: "folder", color: "gray", repo_id: repo.id });
      onCreated(project);
    } catch (reason) {
      setError(reason instanceof ApiError && reason.status === 409
        ? t("Bu klasör başka bir projeye bağlı.")
        : repoWasCreated ? t("Klasör eklendi, proje oluşturulamadı. Tekrar deneyebilirsin.") : t("Klasör eklenemedi."));
    } finally {
      setSaving(false);
    }
  };

  const locked = createdRepo !== null || saving;
  return <main className="min-h-0 flex-1 overflow-y-auto">
    <div className="mx-auto w-full max-w-[560px] px-6 pt-10 pb-12">
      <h1 className="text-[22px] leading-7 font-semibold tracking-[-0.02em]">{t("Klasör ekle")}</h1>
      <p className="mt-1.5 text-[13px] leading-5 text-muted-foreground">{t("Bilgisayarındaki bir kod ya da belge klasörünü seç. Ona bağlı bir proje açılır; o projedeki sohbetlerde botlar bu klasörde çalışır.")}</p>
      <form className="mt-6 flex flex-col gap-4" onSubmit={(event) => { event.preventDefault(); void addRepo(); }}>
        <button aria-label={repoPath ? t("Klasörü değiştir") : t("Klasör seç")} className="flex w-full items-center gap-3 rounded-xl border border-[var(--customize-border)] bg-[var(--customize-input)] px-4 py-3.5 text-left outline-none hover:bg-[var(--customize-hover)] focus-visible:ring-2 focus-visible:ring-ring/50 disabled:pointer-events-none disabled:opacity-60"
          disabled={locked} onClick={() => void chooseFolder()} type="button">
          <span className="flex size-9 shrink-0 items-center justify-center rounded-lg border border-[var(--customize-border)] text-muted-foreground"><AddFolderIcon size={18} /></span>
          <span className="min-w-0 flex-1">
            <span className="block truncate text-[13px] font-medium text-foreground">{repoPath ? folderName(repoPath) : t("Klasör seç")}</span>
            {repoPath ? <span className="block truncate font-mono text-[12px] text-muted-foreground" title={repoPath}>{formatRepoPath(repoPath, homeDir)}</span>
              : <span className="block text-[12px] text-muted-foreground">{isWindowsPath(homeDir) ? t("Bilgisayarındaki bir klasör") : t("Ev klasörünün içinden bir klasör")}</span>}
          </span>
          {repoPath && <span className="shrink-0 text-[12px] text-muted-foreground">{t("Değiştir")}</span>}
        </button>
        {repoPath && !validRepoPath && <p className="text-[12px] text-error" role="alert">
          {unworkableFolderText(homeDir)}
        </p>}
        {repoPath && <label className="flex flex-col gap-2 text-[12px] font-medium text-foreground" htmlFor="new-repo-name">
          {t("Projenin adı")}
          <Input className="h-9 border-[var(--customize-border)] bg-transparent text-[13px]" disabled={locked}
            id="new-repo-name" onChange={(event) => setName(limitProjectText(event.target.value, PROJECT_NAME_MAX_LENGTH))} value={name} />
        </label>}
        {error && <p className="text-[12px] text-error" role="alert">{error}</p>}
        <div className="flex gap-2">
          <Button className="h-8 rounded-lg px-4 text-[12px]" disabled={saving || (!createdRepo && (!name.trim() || !validRepoPath))} type="submit">
            {saving && <Spinner className="size-3.5" />}
            {createdRepo ? t("Proje oluştur") : t("Klasörü ekle")}
          </Button>
          <Button className="h-8 rounded-lg border-[var(--customize-border)] px-4 text-[12px]" disabled={saving} onClick={onCancel} type="button" variant="outline">{t("Vazgeç")}</Button>
        </div>
      </form>
      <ProjectRecipeImport repoPath={repoPath} validRepoPath={validRepoPath} onCreated={onCreated} />
    </div>
  </main>;
}
