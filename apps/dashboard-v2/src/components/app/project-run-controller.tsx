import { useRef, useState, type ReactNode } from "react";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { projectRunKey, validRunCommand, type ProjectRunRequest, type ProjectRunState, type RunnableProject } from "@/lib/project-run";
import { t } from "@amadeus/chat-core/i18n";

export function useProjectRunController({ onRevealTerminal }: { onRevealTerminal: () => void }): {
  requestRun: (project: RunnableProject, target?: string) => void;
  requestConfigure: (project: RunnableProject, target?: string) => void;
  projectRunRequest: ProjectRunRequest | undefined;
  onProjectRunStateChange: (state: ProjectRunState) => void;
  dialog: ReactNode;
} {
  const nextId = useRef(0);
  const [projectRunRequest, setRequest] = useState<ProjectRunRequest>();
  const [pending, setPending] = useState<RunnableProject | null>(null);
  const [command, setCommand] = useState("");
  const [error, setError] = useState<string | null>(null);
  const reveal = useRef(onRevealTerminal);
  reveal.current = onRevealTerminal;

  function launch(project: RunnableProject, value: string) {
    if (!project.repo) return;
    setRequest({ id: ++nextId.current, projectKey: projectRunKey(project.repo.id),
      cwd: project.repo.repo_path, command: value, title: project.name });
    reveal.current();
  }
  function requestRun(project: RunnableProject, target = "local") {
    setError(null);
    if (target !== "local") { setError(t("Uzak projeler bu bilgisayarda çalıştırılamaz.")); return; }
    if (!project.repo?.repo_path) { setError(t("Çalıştırmak için projeye yerel bir repository bağla.")); return; }
    let saved: string | null = null;
    try { saved = localStorage.getItem(projectRunKey(project.repo.id)); } catch { /* Ask for a command when storage is unavailable. */ }
    if (saved && validRunCommand(saved)) { launch(project, saved); return; }
    setCommand("");
    setPending(project);
  }
  function requestConfigure(project: RunnableProject, target = "local") {
    setError(null);
    if (target !== "local") { setError(t("Uzak projeler bu bilgisayarda çalıştırılamaz.")); return; }
    if (!project.repo?.repo_path) { setError(t("Çalıştırmak için projeye yerel bir repository bağla.")); return; }
    let saved = "";
    try { saved = localStorage.getItem(projectRunKey(project.repo.id)) ?? ""; } catch { /* Allow editing without a stored value. */ }
    setCommand(validRunCommand(saved) ? saved : "");
    setPending(project);
  }
  function submit() {
    if (!pending?.repo || !validRunCommand(command)) { setError(t("Tek satırlık bir çalıştırma komutu gir.")); return; }
    const value = command.trim();
    try { localStorage.setItem(projectRunKey(pending.repo.id), value); }
    catch { setError(t("Çalıştırma komutu kaydedilemedi.")); return; }
    launch(pending, value);
    setPending(null);
    setCommand("");
  }
  return {
    requestRun, requestConfigure, projectRunRequest,
    onProjectRunStateChange(state) { if (state.status === "error") setError(state.error ?? t("Proje başlatılamadı.")); },
    dialog: <>
      <Dialog open={pending !== null} onOpenChange={(open) => { if (!open) { setPending(null); setCommand(""); setError(null); } }}>
        <DialogContent className="sm:max-w-md">
          <DialogHeader><DialogTitle>{t("Projeyi çalıştır")}</DialogTitle><DialogDescription>{t("Uygulamanı başlatan komutu bir kez belirle. Komut bu bilgisayarda, projenin klasöründe çalışır.")}</DialogDescription></DialogHeader>
          <form onSubmit={(event) => { event.preventDefault(); submit(); }} className="space-y-4">
            <label className="flex flex-col gap-2 text-sm">{t("Çalıştırma komutu")}<Input autoFocus value={command} onChange={(event) => setCommand(event.target.value)} placeholder="npm run dev" maxLength={8000} autoComplete="off" spellCheck={false} /></label>
            {error && <p role="alert" className="text-sm text-error">{error}</p>}
            <DialogFooter><Button type="button" variant="outline" onClick={() => { setPending(null); setCommand(""); setError(null); }}>{t("Vazgeç")}</Button><Button type="submit" disabled={!validRunCommand(command)}>{t("Kaydet ve çalıştır")}</Button></DialogFooter>
          </form>
        </DialogContent>
      </Dialog>
      <Dialog open={pending === null && error !== null} onOpenChange={(open) => { if (!open) setError(null); }}>
        <DialogContent className="sm:max-w-md"><DialogHeader><DialogTitle>{t("Proje çalıştırılamadı")}</DialogTitle><DialogDescription>{error}</DialogDescription></DialogHeader><DialogFooter><Button onClick={() => setError(null)}>{t("Tamam")}</Button></DialogFooter></DialogContent>
      </Dialog>
    </>,
  };
}
