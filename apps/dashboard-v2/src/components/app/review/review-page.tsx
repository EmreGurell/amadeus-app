import { useCallback, useEffect, useRef, useState } from "react";
import { useServers, LOCAL_ENV } from "@/lib/connection-client";
import { apiJson, ApiError } from "@/lib/api";
import { bodylessTargetTail, targetTail } from "@/lib/session-ref";
import { useConfirm } from "@/components/app/confirm-dialog";
import { EmptyState } from "@/components/app/empty-state";
import { ListChecks } from "@/components/icons";
import { UnifiedDiffView } from "@/components/app/code-view";
import { t, tServer } from "@amadeus/chat-core/i18n";

export interface ReviewRoute { page: "review"; env?: string; taskId?: number }
interface Task {
  id: number; prompt: string; status: string; output: string | null; error_message: string | null;
  updated_at: string; verification_profile: string | null; verification_worktree_cleaned_at: string | null;
  verification_worktree_cleanup_error: string | null; worktree_path: string | null; start_commit_sha: string | null;
  branch_name: string | null; project_id: number | null;
  // Set by the backend: the rule treats this result as "nothing to report" (an agent rule's [SILENT]).
  silent_result?: boolean;
}
interface Diff { files: { path: string; status: string }[]; files_truncated: boolean; diff: string; diff_truncated: boolean }
interface PushResult { pr_url: string; pr_number: number }
const pending = (task: Task) => task.status === "paused" && task.error_message === "verification_pending: Sonuç bağımsız inceleme bekliyor";
function errorText(error: unknown): string {
  if (error instanceof ApiError && (error.status === 401 || error.status === 403)) return t("Yetki hatası ({status}). Bu ortamda inceleme yetkisi olan bir hesapla giriş yap.", { status: error.status });
  if (error instanceof ApiError && error.status === 409) return t("Görev değişti veya zaten incelendi. Güncel durum yeniden yükleniyor.");
  return tServer(error instanceof Error ? error.message : String(error));
}
const TASK_STATUS: Record<string, string> = {
  pending: t("Sırada"), running: t("Çalışıyor"), paused: t("Duraklatıldı"), pending_result: t("Sonuç bekleniyor"), done: t("Bitti"), error: t("Hata"),
};

const BUTTON = "inline-flex h-8 shrink-0 items-center justify-center rounded-lg border border-[var(--customize-border)] px-3 text-[13px] font-medium text-foreground hover:bg-[var(--settings-selected)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring disabled:opacity-40";
const PRIMARY = "inline-flex h-8 shrink-0 items-center justify-center rounded-lg bg-primary px-4 text-[13px] font-semibold text-primary-foreground hover:opacity-90 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring disabled:opacity-40";
const SELECT = "h-8 rounded-lg border border-[var(--customize-border)] bg-[var(--customize-input)] px-2.5 text-[13px] text-foreground";
const LABEL = "text-[13px] font-medium text-foreground";

export function ReviewPage({ route, onNavigate }: { route: ReviewRoute; onNavigate: (route: ReviewRoute) => unknown }) {
  const { list } = useServers();
  const [showAll, setShowAll] = useState(false);
  const env = route.env ?? LOCAL_ENV;
  const available = env === LOCAL_ENV || Boolean(list?.servers.some((server) => server.id === env && server.signed_in));
  const servers = list?.servers.filter((server) => server.signed_in || server.id === env) ?? [];
  return <main className="min-h-0 flex-1 overflow-y-auto">
    <div className="mx-auto w-full max-w-[1040px] px-10 pt-6 pb-10">
      <div className="flex items-start justify-between gap-6">
        <div className="min-w-0">
          <h1 className="text-[20px] font-semibold leading-7 text-foreground">{t("Görev inceleme")}</h1>
          <p className="mt-0.5 text-[13px] leading-5 text-muted-foreground">{t("Botların bitirdiği ama senin onayını bekleyen işler. Sonuca bakar, kabul eder ya da reddedersin.")}</p>
        </div>
        {/* With this computer alone there is nothing to choose. */}
        {(env !== LOCAL_ENV || servers.length > 0) && <label className="flex shrink-0 items-center gap-2 text-[13px] text-muted-foreground">{t("Ortam")}{" "}<select aria-label={t("İnceleme ortamı")} value={env} onChange={(event) => onNavigate({ page: "review", env: event.target.value })} className={SELECT}>
          <option value={LOCAL_ENV}>{t("Bu bilgisayar")}</option>
          {servers.map((server) => <option key={server.id} value={server.id}>{server.name}{server.signed_in ? "" : t(" (giriş gerekli)")}</option>)}
          {env !== LOCAL_ENV && !list?.servers.some((server) => server.id === env) && <option value={env}>{t("Sunucu (kullanılamıyor)")}</option>}
        </select></label>}
      </div>
      {available ? <ScopedReview key={`${env}:${route.taskId ?? "list"}`} env={env} taskId={route.taskId} onNavigate={onNavigate} showAll={showAll} setShowAll={setShowAll} />
        : <p className="mt-6 text-[13px] text-foreground" role="alert">{t("Seçilen sunucuda giriş gerekli veya sunucu kullanılamıyor. Ortamı değiştir ya da giriş yap.")}</p>}
    </div>
  </main>;
}
function ScopedReview({ env, taskId, onNavigate, showAll, setShowAll }: { env: string; taskId?: number; onNavigate: (route: ReviewRoute) => unknown; showAll: boolean; setShowAll: (value: boolean) => void }) {
  const [tasks, setTasks] = useState<Task[]>([]); const [task, setTask] = useState<Task | null>(null); const taskVersion = useRef<string | null>(null);
  const [diff, setDiff] = useState<Diff | null>(null); const [evidence, setEvidence] = useState("");
  const [error, setError] = useState<string | null>(null); const [notice, setNotice] = useState<string | null>(null);
  const [busy, setBusy] = useState(false); const [writeBlocked, setWriteBlocked] = useState(false); const lock = useRef(false); const alive = useRef(true); const sequence = useRef(0);
  const confirm = useConfirm();
  const refresh = useCallback(async () => {
    const seq = ++sequence.current;
    const [rows, detail] = await Promise.all([apiJson<Task[]>("backend", "GET", "/tasks", ...bodylessTargetTail(env)), taskId === undefined ? Promise.resolve(null) : apiJson<Task>("backend", "GET", `/tasks/${taskId}`, ...bodylessTargetTail(env))]);
    if (alive.current && seq === sequence.current) {
      if (taskVersion.current !== null && taskVersion.current !== detail?.updated_at) { setDiff(null); setEvidence(""); }
      taskVersion.current = detail?.updated_at ?? null; setTasks(rows); setTask(detail);
    }
  }, [env, taskId]);
  useEffect(() => { alive.current = true; void refresh().catch((e: unknown) => { if (alive.current) setError(errorText(e)); }); return () => { alive.current = false; sequence.current++; }; }, [refresh]);
  async function action(kind: "review" | "worktree-cleanup" | "push", accepted?: boolean) {
    if (!task || lock.current || writeBlocked || (kind === "review" && (!pending(task) || !evidence.trim()))) return;
    lock.current = true; setBusy(true); setError(null); setNotice(null);
    try {
      if (kind === "push") {
        const ok = await confirm({ title: t("GitHub'a gönder"), description: t("Dal uzak depoya gönderilecek ve bir PR açılacak. Devam edilsin mi?"), confirmLabel: t("GitHub'a gönder ve PR aç") });
        if (!ok || !alive.current) return;
      }
      const path = `/tasks/${task.id}/${kind}`;
      const result = kind === "review" ? await apiJson<Task>("backend", "POST", path, { accepted, evidence: evidence.trim(), expected_updated_at: task.updated_at }, ...targetTail(env))
        : await apiJson<Task | PushResult>("backend", "POST", path, ...bodylessTargetTail(env));
      if (!alive.current) return;
      if (kind === "push") { const pr = result as PushResult; setNotice(`PR #${pr.pr_number}: ${pr.pr_url}`); }
      else { setEvidence(""); setNotice(kind === "review" ? t("İnceleme kaydedildi.") : t("Temizlik isteği tamamlandı.")); }
    } catch (e) { if (alive.current) { setError(errorText(e)); if (e instanceof ApiError && (e.status === 401 || e.status === 403)) setWriteBlocked(true); } }
    finally {
      try { await refresh(); } catch (e) { if (alive.current) { setWriteBlocked(true); setError(t("Güncel durum alınamadı: {errorText}. Yenile düğmesine bas.", { errorText: errorText(e) })); } }
      if (alive.current) { setBusy(false); lock.current = false; }
    }
  }
  async function loadDiff() {
    if (!task || lock.current) return;
    lock.current = true; setBusy(true); setError(null);
    const version = task.updated_at; const requestSequence = sequence.current;
    try { const value = await apiJson<Diff>("backend", "GET", `/tasks/${task.id}/diff`, ...bodylessTargetTail(env)); if (alive.current && taskVersion.current === version && sequence.current === requestSequence) setDiff(value); }
    catch (e) { if (alive.current) setError(errorText(e)); }
    finally { if (alive.current) { setBusy(false); lock.current = false; } }
  }
  const shown = showAll ? tasks : tasks.filter(pending);
  const reload = () => { setError(null); void refresh().then(() => setWriteBlocked(false)).catch((e: unknown) => setError(errorText(e))); };
  const status = (row: Task) => pending(row) ? t("İnceleme bekliyor") : TASK_STATUS[row.status] ?? row.status;
  return <div className="mt-6 grid gap-8 md:grid-cols-[minmax(200px,280px)_minmax(0,1fr)]">
    <section aria-label={t("İnceleme kuyruğu")}>
      <div className="mb-2 flex items-center gap-2">
        <select aria-label={t("Görev filtresi")} value={showAll ? "all" : "pending"} onChange={(event) => setShowAll(event.target.value === "all")} className={`${SELECT} min-w-0 flex-1`}><option value="pending">{t("İnceleme bekleyenler")}</option><option value="all">{t("Tüm görevler")}</option></select>
        <button className={BUTTON} disabled={busy} onClick={reload} type="button">{t("Yenile")}</button>
      </div>
      {shown.length === 0 && <p className="py-3 text-[13px] text-text-dim">{showAll ? t("Görev yok.") : t("Bekleyen görev yok.")}</p>}
      <div className="grid gap-0.5">
        {shown.map((row) => <button key={row.id} aria-current={row.id === taskId ? "true" : undefined} className="block w-full rounded-lg px-3 py-2 text-left hover:bg-[var(--settings-selected)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring aria-[current=true]:bg-[var(--settings-selected)]" onClick={() => onNavigate({ page: "review", env, taskId: row.id })} type="button">
          <span className="line-clamp-2 text-[13px] leading-[18px] text-foreground">#{row.id} · {row.prompt}</span>
          <span className="mt-0.5 block text-[12px] leading-4 text-muted-foreground">{status(row)}</span>
        </button>)}
      </div>
    </section>
    <section className="min-w-0 space-y-5 text-[13px] leading-5">
      {error && <p role="alert" className="text-error">{error}</p>}{notice && <p role="status" className="text-foreground">{notice}</p>}
      {task && <>
        <div>
          <h2 className="text-[16px] font-semibold leading-6 text-foreground">{t("Görev #{taskId}", { taskId: task.id })}</h2>
          <p className="mt-1 text-text-dim">{t("Durum: {part} · Denetim: {verificationprofile}", { part: pending(task) ? t("Bağımsız inceleme bekliyor") : TASK_STATUS[task.status] ?? task.status, verificationprofile: task.verification_profile || t("Belirtilmemiş") })}</p>
          <p className="mt-3 whitespace-pre-wrap text-[14px] leading-[21px] text-foreground">{task.prompt}</p>
        </div>
        {task.error_message && !pending(task) && <p className="whitespace-pre-wrap text-warning">{t("Hata / inceleme: {errormessage}", { errormessage: task.error_message })}</p>}
        {task.silent_result && <p role="status" className="text-muted-foreground">{t("Sonuç yok: koşu bildirilecek yeni bir şey bulmadı. Kabul edersen sohbete bir şey yazılmaz.")}</p>}
        {task.output && <div><h3 className={LABEL}>{t("Sonuç")}</h3><pre className="mt-1.5 max-h-96 overflow-auto rounded-xl border border-[var(--customize-divider)] bg-[var(--customize-input)] p-3 font-mono text-[12px] leading-[18px] whitespace-pre-wrap text-foreground">{task.output}</pre></div>}
        {task.worktree_path && task.start_commit_sha && !task.verification_worktree_cleaned_at && <div>
          <button className={BUTTON} disabled={busy} onClick={() => void loadDiff()} type="button">{t("Değişiklikleri göster")}</button>
          {diff && <div className="mt-3 space-y-2"><ul className="font-mono text-[12px] text-muted-foreground">{diff.files.map((file) => <li key={file.path}>{file.status} {file.path}</li>)}</ul>{diff.files_truncated && <p>{t("Dosya listesi kısaltıldı.")}</p>}{diff.diff ? <UnifiedDiffView text={diff.diff} /> : <p>{t("Gösterilecek metin değişikliği yok.")}</p>}{diff.diff_truncated && <p>{t("Değişiklikler uzun olduğu için kısaltıldı.")}</p>}</div>}
        </div>}
        {pending(task) && <div className="rounded-xl border border-[var(--customize-border)] p-4">
          <label className="block"><span className={LABEL}>{t("Neye baktın?")}</span><textarea aria-describedby="review-evidence-hint" value={evidence} onChange={(e) => setEvidence(e.target.value)} className="mt-1.5 block min-h-20 w-full rounded-lg border border-[var(--customize-border)] bg-[var(--customize-input)] px-3 py-2 text-[13px] leading-5 text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring" /></label>
          <p className="mt-1.5 text-[12px] leading-4 text-muted-foreground" id="review-evidence-hint">{t("Kararınla birlikte saklanır. Kabul edince görev bitmiş sayılır ve sonuç gideceği yere yazılır.")}</p>
          <div className="mt-3 flex gap-2"><button className={PRIMARY} disabled={busy || writeBlocked || !evidence.trim()} onClick={() => void action("review", true)} type="button">{t("Kabul et")}</button><button className={BUTTON} disabled={busy || writeBlocked || !evidence.trim()} onClick={() => void action("review", false)} type="button">{t("Reddet")}</button></div>
        </div>}
        {task.verification_profile && task.worktree_path && ["done", "error"].includes(task.status) && !task.verification_worktree_cleaned_at && <div className="flex flex-wrap items-center gap-3"><p className="text-muted-foreground">{t("Geçici klasörün temizliği: {verificationworktreecleanuperror}", { verificationworktreecleanuperror: task.verification_worktree_cleanup_error || t("Bekliyor") })}</p><button className={BUTTON} disabled={busy || writeBlocked} onClick={() => void action("worktree-cleanup")} type="button">{t("Temizliği yeniden dene")}</button></div>}
        {task.status === "done" && task.worktree_path && task.branch_name && task.project_id && !task.verification_worktree_cleaned_at && <button className={BUTTON} disabled={busy || writeBlocked} onClick={() => void action("push")} type="button">{t("GitHub'a gönder ve PR aç")}</button>}
      </>}
      {!task && taskId === undefined && <EmptyState icon={ListChecks} title={shown.length === 0 ? t("Şu an bakman gereken bir iş yok") : t("Bir görev seç")}>
        {shown.length === 0 ? t("Bir otomasyon ya da bot, sonucunu senin onayına bırakırsa burada belirir.") : t("Soldan bir görev seçince sonucu ve değiştirdiği dosyalar burada görünür.")}
      </EmptyState>}
    </section>
  </div>;
}
