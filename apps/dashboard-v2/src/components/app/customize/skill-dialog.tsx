import { useEffect, useId, useRef, useState, type FormEvent } from "react";
import { LoaderCircle, Link2, Search, X } from "@/components/icons";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogTitle,
} from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Textarea } from "@/components/ui/textarea";
import { CustomizeField as Field } from "@/components/app/customize/agent-dialog-ui";
import { apiJson, ApiError, type DashboardSkill, type SkillConnection } from "@/lib/api";
import { t } from "@amadeus/chat-core/i18n";

type CreateMode = "manual" | "github" | "draft";

interface SkillForm {
  name: string;
  description: string;
  ref: string;
  tags: string;
  content: string;
}

interface GithubCandidate {
  type: "prompt" | "mcp";
  name: string;
  description: string;
  source_path: string;
  content: string | null;
  connection: SkillConnection | null;
  existing_skill_id: string | null;
}

interface GithubDetectResponse {
  ref: string;
  candidates: GithubCandidate[];
}

interface GithubDetection {
  candidates: GithubCandidate[];
  repoUrl: string;
  requestedRef: string;
  resolvedRef: string;
}

interface SkillDraft {
  name: string;
  description: string;
  content: string;
}

// Discovery (120 s) + AI (120 s) + transport margin. Other calls keep their default.
const GITHUB_DETECT_TIMEOUT_MS = 300_000;

const EMPTY_FORM: SkillForm = { name: "", description: "", ref: "", tags: "", content: "" };
function skillFormFrom(skill: DashboardSkill): SkillForm {
  return {
    name: skill.name,
    description: skill.description,
    ref: skill.ref ?? "",
    tags: skill.tags.join(", "),
    content: skill.content ?? "",
  };
}

function splitTags(tags: string): string[] {
  return tags.split(",").map((tag) => tag.trim()).filter(Boolean);
}

function normalizeGithubRepoUrl(value: string): string {
  const repoUrl = value.trim();
  if (/^[a-z][a-z\d+.-]*:\/\//i.test(repoUrl)) return repoUrl;
  const githubDomain = repoUrl.match(/^github\.com(?=\/|$)(.*)$/i);
  if (githubDomain) return `https://github.com${githubDomain[1]}`;

  const normalizedPath = repoUrl.replace(/\/+$/, "");
  const [hostOrOwner, repository, ...remaining] = normalizedPath.split("/");
  const looksLikeHost = hostOrOwner.includes(".") || hostOrOwner.includes(":") || hostOrOwner === "localhost";
  return repository && remaining.length === 0 && !looksLikeHost
    ? `https://github.com/${normalizedPath}`
    : repoUrl;
}

export function errorMessage(error: unknown): string {
  if (error instanceof ApiError) {
    try {
      const body = JSON.parse(error.body) as { message?: unknown };
      if (typeof body.message === "string") return body.message;
      if (Array.isArray(body.message)) return body.message.join(" · ");
    } catch (parseError) {
      if (error.body.trim()) return error.body;
      return String(parseError);
    }
  }
  return error instanceof Error ? error.message : t("Bilinmeyen hata");
}

function githubScanErrorMessage(error: unknown): string {
  const message = errorMessage(error);
  // HTTP errors already carry the backend's explanation (including AI/git
  // timeouts). Only translate transport failures from the native proxy.
  if (error instanceof ApiError && error.status !== 0) return message;
  const raw = error instanceof ApiError ? error.raw : message;
  if (/timeout|timed? out|zaman aşım/i.test(raw)) {
    return t("Tarama zaman aşımına uğradı. Lütfen tekrar dene.");
  }
  if (/ulaşılamadı|connection refused|failed to connect|connect error|dns error/i.test(raw)) {
    return t("Amadeus servisine ulaşılamadı. Uygulamayı kapatıp yeniden aç.");
  }
  return message;
}

function fieldClassName(): string {
  return "h-9 rounded-lg border-[var(--customize-border)] bg-[var(--customize-input)] px-3 text-[13px] text-foreground placeholder:text-[var(--customize-hint)] focus-visible:border-ring focus-visible:ring-0";
}

function ModeSelector({ mode, onChange, disabled }: {
  mode: CreateMode;
  onChange: (mode: CreateMode) => void;
  disabled: boolean;
}) {
  const groupLabelId = useId();
  const choices: { id: CreateMode; label: string }[] = [
    { id: "manual", label: t("Elle") },
    { id: "github", label: t("GitHub'dan") },
    { id: "draft", label: t("Metinden taslak") },
  ];
  return (
    <>
      <span className="sr-only" id={groupLabelId}>{t("Beceri oluşturma yöntemi")}</span>
      <div aria-labelledby={groupLabelId} className="flex w-fit rounded-lg border border-[var(--customize-divider)] bg-[var(--customize-input)] p-1" role="group">
      {choices.map((choice) => (
        <button
          aria-pressed={mode === choice.id}
          className={`h-[26px] rounded-sm px-3 text-[13px] transition-colors disabled:opacity-50 ${mode === choice.id ? "bg-[var(--customize-selected)] font-semibold text-foreground" : "font-medium text-muted-foreground hover:text-foreground"}`}
          disabled={disabled}
          key={choice.id}
          onClick={() => onChange(choice.id)}
          type="button"
        >
          {choice.label}
        </button>
      ))}
      </div>
    </>
  );
}

function SkillFormFields({ form, onChange, skill }: {
  form: SkillForm;
  onChange: (next: SkillForm) => void;
  skill?: DashboardSkill;
}) {
  const contentManagedByRepo = skill?.source === "github" && skill.content === null;
  return (
    <div className="grid gap-4">
      {skill?.source === "github" && <ReadOnlySource skill={skill} />}
      <Field label={t("Ad")}><Input autoFocus className={fieldClassName()} onChange={(event) => onChange({ ...form, name: event.target.value })} required value={form.name} /></Field>
      <Field label={t("Açıklama")}><Input className={fieldClassName()} onChange={(event) => onChange({ ...form, description: event.target.value })} required value={form.description} /></Field>
      {contentManagedByRepo
        ? <p className="rounded-lg border border-[var(--customize-border)] bg-[var(--customize-input)] px-3 py-2 text-[12px] leading-4 text-[var(--customize-hint)]">{t("Bu skill içeriğini repo'dan alır.")}</p>
        : <Field label={<span className="flex items-center gap-2"><span>{t("İçerik")}</span><span className="text-[12px] font-normal text-[var(--customize-hint)]">{t("Markdown · botun sistem talimatına eklenir")}</span></span>}>
          <Textarea
            className="min-h-[180px] resize-y rounded-lg border border-[var(--customize-border)] bg-[var(--customize-input)] px-3 py-2.5 font-mono text-[13px] leading-[19px] text-foreground placeholder:text-[var(--customize-hint)] focus-visible:border-ring focus-visible:ring-0"
            onChange={(event) => onChange({ ...form, content: event.target.value })}
            required
            value={form.content}
          />
        </Field>}
      <Field label={t("Etiketler")} mode="group">
        <TagEditor value={form.tags} onChange={(tags) => onChange({ ...form, tags })} />
      </Field>
      <Field label={t("Ref · isteğe bağlı")}><Input className={`${fieldClassName()} font-mono`} onChange={(event) => onChange({ ...form, ref: event.target.value })} placeholder="main" value={form.ref} /></Field>
    </div>
  );
}

function TagEditor({ value, onChange }: { value: string; onChange: (value: string) => void }) {
  const tags = splitTags(value);
  const [draft, setDraft] = useState("");
  const addTags = (raw: string) => {
    const additions = splitTags(raw);
    if (additions.length) onChange([...tags, ...additions].join(", "));
    setDraft("");
  };
  return <div className="flex min-h-9 flex-wrap items-center gap-1.5 rounded-lg border border-[var(--customize-border)] bg-[var(--customize-input)] px-2 py-1.5 focus-within:border-ring">
    {tags.map((tag, index) => <span className="inline-flex h-6 items-center gap-1.5 rounded-md bg-[var(--customize-selected)] px-2 text-[13px] text-foreground" key={`${tag}:${index}`}>
      {tag}<button aria-label={t("{tag} etiketini kaldır", { tag })} className="text-muted-foreground hover:text-foreground" onClick={() => onChange(tags.filter((_, itemIndex) => itemIndex !== index).join(", "))} type="button"><X aria-hidden="true" size={12} /></button>
    </span>)}
    <input aria-label={t("Etiket ekle")} className="min-w-24 flex-1 bg-transparent px-1 text-[13px] text-foreground outline-none placeholder:text-[var(--customize-hint)]" onBlur={() => { if (draft.trim()) addTags(draft); }} onChange={(event) => { const next = event.target.value; if (next.includes(",")) addTags(next); else setDraft(next); }} onKeyDown={(event) => { if (event.key === "Enter") { event.preventDefault(); addTags(draft); } }} placeholder={t("Etiket ekle…")} value={draft} />
  </div>;
}

function ReadOnlySource({ skill }: { skill: DashboardSkill }) {
  return (
    <div className="grid gap-2 rounded-lg border border-[var(--customize-border)] bg-[var(--customize-input)] p-3 sm:grid-cols-2">
      <div className="min-w-0"><div className="text-[12px] text-text-dim">{t("Kaynak")}</div><div className="truncate text-[12px] text-muted-foreground">{t("GitHub · {repourl}", { repourl: skill.repo_url })}</div></div>
      <div className="min-w-0"><div className="text-[12px] text-text-dim">{t("Dosya yolu")}</div><div className="truncate text-[12px] text-muted-foreground">{skill.source_path || t("Repo geneli")}</div></div>
    </div>
  );
}

function GithubFields({ busy, onBack, detection, selected, onToggle, importError }: {
  busy: boolean;
  onBack: () => void;
  detection: GithubDetection | null;
  selected: Set<number>;
  onToggle: (index: number) => void;
  importError: string | null;
}) {
  const groupLabelId = useId();
  if (!detection) return <p className="text-[12px] leading-4 text-[var(--customize-hint)]">{t("GitHub repo adresini girip tara. Beceri dosyaları repo içindeki SKILL.md dosyalarından bulunur.")}</p>;
  return <div className="flex min-h-0 flex-col gap-3">
    <p className="shrink-0 text-[13px] text-muted-foreground" id={groupLabelId}>{t("{candidatesLength} skill bulundu · ekleyeceğini seç", { candidatesLength: detection.candidates.length })}</p>
    <div aria-labelledby={groupLabelId} className="min-h-0 overflow-y-auto rounded-lg border border-[var(--customize-border)] px-4" role="group">
      {detection.candidates.map((candidate, index) => {
        const existing = candidate.existing_skill_id !== null;
        return <label className={`grid min-h-[60px] grid-cols-[16px_minmax(0,1fr)_minmax(120px,230px)] items-center gap-3 border-b border-[var(--customize-divider)] py-2.5 last:border-b-0 ${existing ? "cursor-not-allowed opacity-45" : "cursor-pointer"}`} key={`${candidate.source_path}:${index}`}>
          <input checked={selected.has(index)} className="size-4 accent-[var(--customize-accent)]" disabled={existing} onChange={() => onToggle(index)} type="checkbox" />
          <span className="min-w-0">
            <span className="block truncate text-[13px] font-medium text-foreground">{candidate.name}</span>
            <span className="block truncate text-[13px] text-muted-foreground">{candidate.description}{existing ? t(" · zaten ekli") : ""}</span>
          </span>
          <span className="truncate text-right font-mono text-[12px] text-[var(--customize-hint)]">{candidate.source_path || t("Repo geneli")}</span>
        </label>;
      })}
    </div>
    {importError && <p className="text-[12px] text-warning" role="alert">{importError}</p>}
    <button className="w-fit text-[12px] text-muted-foreground underline-offset-2 hover:text-foreground hover:underline disabled:cursor-not-allowed disabled:opacity-50" disabled={busy} onClick={onBack} type="button">{t("Repo adresine dön")}</button>
  </div>;
}

function DraftFields({ text, onChange }: { text: string; onChange: (value: string) => void }) {
  return (
    <Field label={t("Metin veya konuşma parçası")}>
      <Textarea
        autoFocus
        className="min-h-44 resize-y rounded-lg border border-[var(--customize-border)] bg-[var(--customize-input)] px-3 py-3 text-[13px] leading-5 text-foreground placeholder:text-[var(--customize-hint)] focus-visible:border-ring focus-visible:ring-0"
        onChange={(event) => onChange(event.target.value)}
        placeholder={t("Yapılacak işi, adımları ve dikkat edilmesi gerekenleri anlat…")}
        required
        value={text}
      />
    </Field>
  );
}

export function SkillDialog({ open, skill, initialDraft = "", onOpenChange, onSaved }: {
  open: boolean;
  skill?: DashboardSkill;
  // Opens on "Metinden taslak" with this text (a new skill only).
  initialDraft?: string;
  onOpenChange: (open: boolean) => void;
  onSaved: () => Promise<void>;
}) {
  const [mode, setMode] = useState<CreateMode>("manual");
  const [form, setForm] = useState<SkillForm>(EMPTY_FORM);
  const [repoUrl, setRepoUrl] = useState("");
  const [repoRef, setRepoRef] = useState("");
  const [draftText, setDraftText] = useState("");
  const [drafted, setDrafted] = useState(false);
  const [detection, setDetection] = useState<GithubDetection | null>(null);
  const [selected, setSelected] = useState<Set<number>>(new Set());
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const scanGeneration = useRef(0);

  useEffect(() => {
    if (!open) return;
    setBusy(false);
    setMode(!skill && initialDraft ? "draft" : "manual");
    setForm(skill ? skillFormFrom(skill) : EMPTY_FORM);
    setRepoUrl("");
    setRepoRef("");
    setDraftText(skill ? "" : initialDraft);
    setDrafted(false);
    setDetection(null);
    setSelected(new Set());
    setError(null);
    return () => { scanGeneration.current++; };
  }, [open, skill, initialDraft]);

  const close = (nextOpen: boolean) => { if (!busy) onOpenChange(nextOpen); };
  const changeMode = (nextMode: CreateMode) => { setMode(nextMode); setError(null); setDetection(null); };

  async function submitManual(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    setBusy(true);
    setError(null);
    const body = {
      name: form.name,
      description: form.description,
      type: "prompt" as const,
      tags: splitTags(form.tags),
      ...(skill?.source === "github" && skill.content === null ? {} : { content: form.content }),
      ...(skill ? { ref: form.ref.trim() } : (form.ref.trim() ? { ref: form.ref.trim() } : {})),
      ...(!skill ? { source: "authored" as const } : {}),
    };
    try {
      await apiJson<DashboardSkill>("backend", skill ? "PUT" : "POST", skill ? `/skills/${encodeURIComponent(skill.id)}` : "/skills", body);
      await onSaved();
      onOpenChange(false);
    } catch (cause) {
      setError(errorMessage(cause));
    } finally {
      setBusy(false);
    }
  }

  async function detectGithub() {
    const generation = ++scanGeneration.current;
    const detectedRepoUrl = normalizeGithubRepoUrl(repoUrl);
    const requestedRef = repoRef.trim();
    setRepoUrl(detectedRepoUrl);
    setBusy(true);
    setError(null);
    try {
      const result = await apiJson<GithubDetectResponse>("backend", "POST", "/skills/github/detect", {
        repo_url: detectedRepoUrl,
        ...(requestedRef ? { ref: requestedRef } : {}),
      }, GITHUB_DETECT_TIMEOUT_MS);
      if (generation !== scanGeneration.current) return;
      if (result.candidates.length === 0) throw new Error(t("Bu depoda içe aktarılabilir beceri bulunamadı."));
      setDetection({ candidates: result.candidates, repoUrl: detectedRepoUrl, requestedRef, resolvedRef: result.ref });
      setSelected(new Set(result.candidates.map((candidate, index) => candidate.existing_skill_id === null ? index : -1).filter((index) => index >= 0)));
    } catch (cause) {
      if (generation === scanGeneration.current) setError(githubScanErrorMessage(cause));
    } finally {
      if (generation === scanGeneration.current) setBusy(false);
    }
  }

  async function createDraft() {
    setBusy(true);
    setError(null);
    try {
      const draft = await apiJson<SkillDraft>("backend", "POST", "/skills/draft-from-text", { text: draftText });
      if (!draft.content) throw new Error(draft.description || t("Taslak oluşturulamadı."));
      setForm({ ...EMPTY_FORM, name: draft.name, description: draft.description, content: draft.content });
      setDrafted(true);
      setMode("manual");
    } catch (cause) {
      setError(errorMessage(cause));
    } finally {
      setBusy(false);
    }
  }

  async function importSelected() {
    const currentDetection = detection;
    if (!currentDetection) return;
    const indexes = [...selected];
    if (indexes.length === 0) return;
    setBusy(true);
    setError(null);
    const results = await Promise.all(indexes.map(async (index) => {
      const candidate = currentDetection.candidates[index];
      try {
        const savedSkill = await saveGithubCandidate(candidate, currentDetection.repoUrl, currentDetection.resolvedRef);
        return { index, name: candidate.name, ok: true as const, skill: savedSkill };
      } catch (cause) {
        return { index, name: candidate.name, ok: false as const, message: errorMessage(cause) };
      }
    }));
    const succeeded = results.filter((result) => result.ok);
    const failed = results.filter((result) => !result.ok);
    if (succeeded.length > 0) {
      setDetection((current) => current ? { ...current, candidates: current.candidates.map((candidate, index) => {
        const result = results.find((item) => item.index === index && item.ok);
        return result?.skill ? { ...candidate, existing_skill_id: result.skill.id } : candidate;
      }) } : null);
      setSelected((current) => new Set([...current].filter((index) => !succeeded.some((result) => result.index === index))));
      await onSaved();
    }
    if (failed.length > 0) setError(failed.map((result) => `${result.name}: ${result.message}`).join(" · "));
    else onOpenChange(false);
    setBusy(false);
  }

  const onCandidateToggle = (index: number) => setSelected((current) => {
    const next = new Set(current);
    if (next.has(index)) next.delete(index); else next.add(index);
    return next;
  });
  const changeRepoUrl = (value: string) => {
    setRepoUrl(value);
    if (detection && value !== detection.repoUrl) { setDetection(null); setSelected(new Set()); }
  };
  const changeRepoRef = (value: string) => {
    setRepoRef(value);
    if (detection && value.trim() !== detection.requestedRef) { setDetection(null); setSelected(new Set()); }
  };

  return (
    <>
      <style>{`body:has([data-customize-dialog]) [data-slot="dialog-overlay"]{background:var(--overlay-scrim)!important;backdrop-filter:none!important}`}</style>
      <Dialog onOpenChange={close} open={open}>
      <DialogContent aria-label={skill ? t("Beceriyi düzenle") : t("Yeni beceri")} className="flex h-[min(640px,calc(100dvh-40px))] max-h-[calc(100dvh-40px)] w-[min(640px,calc(100vw-32px))] max-w-none flex-col gap-0 overflow-hidden rounded-xl border border-[var(--customize-border)] bg-[var(--customize-panel)] p-0 text-foreground shadow-2xl ring-0 outline-none" data-customize-dialog="" showCloseButton={false}>
          <DialogTitle className="sr-only">{skill ? t("Beceriyi düzenle") : t("Yeni beceri")}</DialogTitle>
          <DialogDescription className="sr-only">{t("Beceri oluştur, içe aktar veya düzenle.")}</DialogDescription>
          <DialogHeading skill={skill} onClose={() => close(false)} />
          {!skill && <div className="shrink-0 px-6 pb-2"><ModeSelector disabled={busy} mode={mode} onChange={changeMode} /></div>}
          {mode === "manual" && <form className="flex min-h-0 flex-1 flex-col" onSubmit={submitManual}>
            <div className="min-h-0 flex-1 overflow-y-auto px-6 py-4">
              <div className="grid gap-4">
                {drafted && <p className="rounded-lg border border-warning/30 bg-warning/10 px-3 py-2 text-[12px] text-warning">{t("Metinden taslak hazırlandı. Kaydetmeden önce gözden geçirip düzenle.")}</p>}
                <SkillFormFields form={form} onChange={setForm} skill={skill} />
                {error && <FormError>{error}</FormError>}
              </div>
            </div>
            <DialogActions busy={busy} onCancel={() => close(false)} submitLabel={t("Kaydet")} />
          </form>}
          {!skill && mode === "github" && <GithubPanel busy={busy} detection={detection} error={error} onBack={() => { setDetection(null); setSelected(new Set()); setError(null); }} onCancel={() => close(false)} onDetect={detectGithub} onImport={importSelected} onRef={changeRepoRef} onRepoUrl={changeRepoUrl} onToggle={onCandidateToggle} refValue={repoRef} repoUrl={repoUrl} selected={selected} />}
          {!skill && mode === "draft" && <DraftPanel busy={busy} error={error} onCancel={() => close(false)} onChange={setDraftText} onCreate={createDraft} text={draftText} />}
        </DialogContent>
      </Dialog>
    </>
  );
}

function DialogHeading({ skill, onClose }: { skill?: DashboardSkill; onClose: () => void }) {
  return (
    <header className="flex shrink-0 items-start justify-between px-6 pt-5 pb-3">
      <div><h2 className="text-[16px] font-semibold leading-5 text-foreground">{skill ? t("{skillName} · Düzenle", { skillName: skill.name }) : t("Yeni beceri")}</h2><p className="mt-1 text-[13px] leading-4 text-muted-foreground">{t("Botlara verilecek bir talimat ve bilgi paketi.")}</p></div>
      <button aria-label={t("Dialog'u kapat")} className="flex size-7 items-center justify-center rounded-lg text-muted-foreground hover:bg-white/5 hover:text-foreground" onClick={onClose} type="button"><X aria-hidden="true" size={16} /></button>
    </header>
  );
}

function DialogActions({ busy, onCancel, submitLabel }: { busy: boolean; onCancel: () => void; submitLabel: string }) {
  return (
    <footer className="flex shrink-0 justify-end gap-2 border-t border-[var(--customize-divider)] px-6 py-4">
      <button className="h-8 min-w-20 rounded-lg border border-[var(--customize-border)] px-4 text-[13px] font-semibold text-foreground hover:bg-white/5 disabled:opacity-50" disabled={busy} onClick={onCancel} type="button">{t("Vazgeç")}</button>
      <button className="inline-flex h-8 min-w-20 items-center justify-center gap-1.5 rounded-lg bg-[var(--customize-primary)] px-4 text-[13px] font-semibold text-[var(--customize-primary-ink)] hover:opacity-90 disabled:opacity-50" disabled={busy} type="submit">{busy && <LoaderCircle aria-hidden="true" className="animate-spin" size={12} />}{submitLabel}</button>
    </footer>
  );
}

function GithubPanel({ busy, detection, error, onBack, onCancel, onDetect, onImport, onRef, onRepoUrl, onToggle, refValue, repoUrl, selected }: {
  busy: boolean;
  detection: GithubDetection | null;
  error: string | null;
  onBack: () => void;
  onCancel: () => void;
  onDetect: () => void;
  onImport: () => void;
  onRef: (value: string) => void;
  onRepoUrl: (value: string) => void;
  onToggle: (index: number) => void;
  refValue: string;
  repoUrl: string;
  selected: Set<number>;
}) {
  return <div className="flex min-h-0 flex-1 flex-col">
    <div className="grid shrink-0 grid-cols-[minmax(0,1fr)_80px_auto] items-end gap-2 px-6 pt-3">
      <Field label={t("Repo")}>{(controlId) => <div className="relative"><Link2 aria-hidden="true" className="absolute top-1/2 left-3 size-4 -translate-y-1/2 text-muted-foreground" /><Input id={controlId} autoFocus className={`${fieldClassName()} pl-9`} disabled={busy} onChange={(event) => onRepoUrl(event.target.value)} placeholder="https://github.com/owner/repo" required value={repoUrl} /></div>}</Field>
      <Field label={t("Ref")}><Input className={`${fieldClassName()} font-mono`} disabled={busy} onChange={(event) => onRef(event.target.value)} placeholder="main" value={refValue} /></Field>
      <button className="inline-flex h-9 items-center gap-1.5 rounded-lg border border-[var(--customize-border)] px-3 text-[13px] font-semibold text-foreground hover:bg-white/5 disabled:opacity-50" disabled={busy || !repoUrl.trim()} onClick={onDetect} type="button">{busy ? <LoaderCircle className="animate-spin" size={14} /> : <Search aria-hidden="true" size={14} />}{t("Tara")}</button>
    </div>
    <div className="min-h-0 flex-1 overflow-y-auto px-6 py-4">
      {busy && !detection && <p className="mb-3 text-[13px] leading-5 text-muted-foreground" role="status">{t("Taranıyor… Büyük repolar bir iki dakika sürebilir.")}</p>}
      <GithubFields busy={busy} detection={detection} importError={error} onBack={onBack} onToggle={onToggle} selected={selected} />
      {!detection && error && <FormError>{error}</FormError>}
    </div>
    <footer className="flex shrink-0 justify-end gap-2 border-t border-[var(--customize-divider)] px-6 py-4">
      <button className="h-8 min-w-20 rounded-lg border border-[var(--customize-border)] px-4 text-[13px] font-semibold text-foreground hover:bg-white/5 disabled:opacity-50" disabled={busy} onClick={onCancel} type="button">{t("Vazgeç")}</button>
      {detection
        ? <button className="inline-flex h-8 items-center justify-center gap-1.5 rounded-lg bg-[var(--customize-primary)] px-4 text-[13px] font-semibold text-[var(--customize-primary-ink)] disabled:opacity-50" disabled={busy || selected.size === 0} onClick={onImport} type="button">{busy && <LoaderCircle className="animate-spin" size={13} />}{t("{selectedSize} skill ekle", { selectedSize: selected.size })}</button>
        : null}
    </footer>
  </div>;
}

function DraftPanel({ busy, error, onCancel, onChange, onCreate, text }: { busy: boolean; error: string | null; onCancel: () => void; onChange: (value: string) => void; onCreate: () => void; text: string }) {
  return (
    <div className="flex min-h-0 flex-1 flex-col">
      <div className="min-h-0 flex-1 overflow-y-auto px-6 py-4">
        <div className="grid gap-4">
          <p className="text-[13px] leading-5 text-muted-foreground">{t("Metinden düzenlenebilir bir beceri taslağı hazırlanır. Taslak kaydedilmez; içeriği gözden geçirip sen kaydedersin.")}</p>
          <DraftFields onChange={onChange} text={text} />
          {error && <FormError>{error}</FormError>}
        </div>
      </div>
      <footer className="flex shrink-0 justify-end gap-2 border-t border-[var(--customize-divider)] px-6 py-4">
        <button className="h-8 min-w-20 rounded-lg border border-[var(--customize-border)] px-4 text-[13px] font-semibold text-foreground hover:bg-white/5" disabled={busy} onClick={onCancel} type="button">{t("Vazgeç")}</button>
        <button className="inline-flex h-8 items-center justify-center gap-1.5 rounded-lg bg-[var(--customize-primary)] px-4 text-[13px] font-semibold text-[var(--customize-primary-ink)] disabled:opacity-50" disabled={busy || !text.trim()} onClick={onCreate} type="button">{busy && <LoaderCircle className="animate-spin" size={13} />}{t("Taslak oluştur")}</button>
      </footer>
    </div>
  );
}

function FormError({ children }: { children: string }) {
  return <p className="text-[12px] leading-4 text-warning" role="alert">{children}</p>;
}

async function saveGithubCandidate(candidate: GithubCandidate, repoUrl: string, ref: string) {
  const isUpdate = candidate.existing_skill_id !== null;
  const body = {
    name: candidate.name,
    description: candidate.description,
    type: candidate.type,
    source: "github",
    repo_url: repoUrl,
    ref,
    source_path: candidate.source_path,
    ...(!isUpdate ? { tags: [] } : {}),
    ...(candidate.content !== null ? { content: candidate.content } : {}),
    ...(candidate.connection !== null ? { connection: candidate.connection } : {}),
  };
  const path = isUpdate ? `/skills/${encodeURIComponent(candidate.existing_skill_id!)}` : "/skills";
  const skill = await apiJson<DashboardSkill>("backend", isUpdate ? "PUT" : "POST", path, body);
  return skill;
}
