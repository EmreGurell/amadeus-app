import { useState } from "react";
import { openUrl } from "@tauri-apps/plugin-opener";
import { ArrowUpRight, Check, ChevronDown, Diff, GitBranch, GitCommitHorizontal, GitCompare,
  Laptop, Link, Plug, Plus, Zap } from "@/components/icons";
import { CommitDialog } from "@/components/app/commit-dialog";
import { AgentAvatar } from "@/components/app/agent-avatar";
import { agentFor } from "@/lib/brand-agent";
import { SubagentsView } from "@/components/app/subagents-view";
import { SubagentQueryNotice } from "@/components/app/subagent-query-notice";
import { boardSummary } from "@amadeus/chat-core/board-tasks";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuLabel, DropdownMenuTrigger } from "@/components/ui/dropdown-menu";
import type { ChatSubagentsResponse, SubagentQueryStatus } from "@/hooks/use-subagents";
import type { AgentSourcesState } from "@/hooks/use-agent-sources";
import { apiJson, type Agent, type Project, type ProjectGitStatus } from "@/lib/api";
import { t } from "@amadeus/chat-core/i18n";

interface GitStatusView {
  unavailable?: string | null;
  status: ProjectGitStatus | null;
  error: string | null;
  loading: boolean;
  refresh: (options?: { refreshRemote?: boolean }) => Promise<void>;
}

interface ChatRightPanelProps {
  workdir: string | null;
  project: Project | null;
  git: GitStatusView;
  agentId: string | null;
  agents: Agent[];
  subagents: ChatSubagentsResponse;
  subagentsStatus?: SubagentQueryStatus;
  showSubagents: boolean;
  sources: AgentSourcesState;
  onOpenCustomize: () => void;
  onExpandedChange: (expanded: boolean) => void;
  onSubagentsRefresh: () => void;
  subagentsOpenAgentId: string | null;
  onSubagentOpenHandled: () => void;
}

function SectionHeading({ title, action }: { title: string; action?: () => void }) {
  return <div className="mb-3 flex h-[17px] items-center justify-between">
    <h2 className="text-[12px] font-medium leading-4 text-muted-foreground">{title}</h2>
    {action && <button type="button" aria-label={t("{title} özelleştir", { title })} onClick={action}
      className="flex size-4 items-center justify-center text-muted-foreground hover:text-foreground">
      <Plus aria-hidden="true" size={14} strokeWidth={1.5} />
    </button>}
  </div>;
}

function ChangeFileList({ status }: { status: ProjectGitStatus }) {
  const fileStats = status.file_stats ?? [];
  const visible = fileStats.slice(0, 50);
  const remaining = Math.max(0, status.dirty_file_count - visible.length);
  return <div className="mt-1 space-y-1 pl-[27px] font-mono text-[11px] leading-4 text-muted-foreground">
    {visible.map((file) => <div key={`${file.status}:${file.path}`} className="flex min-w-0 items-center gap-1.5">
      <span className="w-3 shrink-0 text-foreground">{file.status}</span>
      <span className="min-w-0 flex-1 truncate" title={file.path}>{file.path}</span>
      <span className="shrink-0 text-added">+{file.insertions}</span>
      <span className="shrink-0 text-error">−{file.deletions}</span>
    </div>)}
    {visible.length === 0 && <div>{t("Dosya ayrıntısı alınamadı.")}</div>}
    {remaining > 0 && <div>{t("… ve {remaining} dosya daha", { remaining })}</div>}
    {(status.dirty_files_truncated || status.file_stats_truncated) && <div>{t("Dosya listesi uzun olduğu için kısaltıldı.")}</div>}
  </div>;
}

function ChangesRow({ status }: { status: ProjectGitStatus }) {
  const [expanded, setExpanded] = useState(false);
  return <div className="py-0.5">
    <button type="button" aria-expanded={expanded} disabled={!status.dirty}
      onClick={() => setExpanded((value) => !value)}
      className="flex h-7 w-full items-center gap-3 text-left text-[13px] disabled:cursor-default">
      <Diff aria-hidden="true" className="shrink-0 text-muted-foreground" size={15} strokeWidth={1.5} />
      <span className="min-w-0 flex-1 text-foreground">{t("Değişiklikler")}</span>
      {status.dirty ? <span className="flex shrink-0 items-center gap-3 font-medium tabular-nums text-[12px]">
        <span title={status.line_counts_truncated ? t("Bazı dosyalar sayılmadı") : undefined} className="flex items-center gap-3">
          <span className="text-added">+{status.insertions}</span><span className="text-error">−{status.deletions}</span>
        </span>
      </span> : <span className="text-[12px] text-muted-foreground">{t("Temiz")}</span>}
    </button>
    {expanded && status.dirty && <ChangeFileList status={status} />}
  </div>;
}

function checkoutErrorMessage(error: unknown): string {
  if (error instanceof Error && "body" in error && typeof error.body === "string") {
    try {
      const response = JSON.parse(error.body) as { error?: string };
      return response.error ?? t("Branch değiştirilemedi. Çalışma ağacı güncellenmiş olabilir.");
    } catch {
      return t("Branch değiştirilemedi. Çalışma ağacını kontrol et.");
    }
  }
  return error instanceof Error ? error.message : t("Branch değiştirilemedi");
}

function BranchMenu({ status, refresh, onCheckout }: {
  status: ProjectGitStatus;
  refresh: (options?: { refreshRemote?: boolean }) => Promise<void>;
  onCheckout: (branch: string) => void;
}) {
  const [menuOpen, setMenuOpen] = useState(false);
  const [remoteRefreshing, setRemoteRefreshing] = useState(false);
  const branches = status.branches ?? [];
  function handleMenuOpenChange(open: boolean) {
    setMenuOpen(open);
    if (!open) return;
    setRemoteRefreshing(true);
    void refresh({ refreshRemote: true }).finally(() => setRemoteRefreshing(false));
  }
  return <DropdownMenu open={menuOpen} onOpenChange={handleMenuOpenChange}>
    <DropdownMenuTrigger asChild>
      <button type="button" className="flex h-7 w-full items-center gap-3 text-left text-[13px] text-foreground">
        <GitBranch aria-hidden="true" className="shrink-0 text-muted-foreground" size={15} strokeWidth={1.5} />
        <span className="min-w-0 flex-1 truncate">{status.branch === "HEAD" ? "detached HEAD" : status.branch}</span>
        <ChevronDown aria-hidden="true" className="shrink-0 text-muted-foreground" size={14} strokeWidth={1.5} />
      </button>
    </DropdownMenuTrigger>
    <DropdownMenuContent align="end" className="w-64">
      {remoteRefreshing && <DropdownMenuLabel className="text-[11px] text-muted-foreground">{t("Güncelleniyor…")}</DropdownMenuLabel>}
      {!remoteRefreshing && status.remote_refresh_error && <DropdownMenuLabel title={status.remote_refresh_error}
        className="max-w-60 truncate text-[11px] text-warning/75">{status.remote_refresh_error}</DropdownMenuLabel>}
      {status.dirty && <DropdownMenuLabel className="whitespace-normal text-[12px] text-warning">{t("Önce değişiklikleri commit et")}</DropdownMenuLabel>}
      {branches.length === 0 && <DropdownMenuLabel className="text-[12px]">{t("Yerel branch yok.")}</DropdownMenuLabel>}
      {branches.map((branch) => <DropdownMenuItem key={branch} disabled={status.dirty || branch === status.branch}
        onSelect={() => onCheckout(branch)} className="text-[12px]">
        {branch === status.branch ? <Check size={13} strokeWidth={1.5} /> : <span className="w-[13px]" />}
        <span className="truncate">{branch}</span>
      </DropdownMenuItem>)}
      {status.branches_truncated && <DropdownMenuLabel className="text-[11px]">{t("İlk 200 branch gösteriliyor.")}</DropdownMenuLabel>}
    </DropdownMenuContent>
  </DropdownMenu>;
}

function BranchRow({ workdir, status, refresh }: {
  workdir: string; status: ProjectGitStatus; refresh: (options?: { refreshRemote?: boolean }) => Promise<void>;
}) {
  const [error, setError] = useState<string | null>(null);
  async function checkout(branch: string) {
    setError(null);
    try {
      await apiJson("gateway", "POST", "/v1/project-checkout", { repo_path: workdir, branch }, 65_000);
      await refresh();
    } catch (caught) {
      setError(checkoutErrorMessage(caught));
      await refresh();
    }
  }
  return <div>
    <BranchMenu status={status} refresh={refresh} onCheckout={(branch) => void checkout(branch)} />
    {error && <p role="alert" className="ml-[27px] mt-1 text-[12px] leading-4 text-warning">{error}</p>}
  </div>;
}

function compareUrl(project: Project | null, branch: string): string | null {
  if (!project?.github_url || !project.default_branch || !branch || branch === "HEAD") return null;
  try {
    const url = new URL(project.github_url);
    if (url.hostname !== "github.com") return null;
    const repoPath = url.pathname.replace(/\.git$/, "").replace(/\/$/, "");
    return `${url.origin}${repoPath}/compare/${encodeURIComponent(project.default_branch)}...${encodeURIComponent(branch)}`;
  } catch {
    return null;
  }
}

function EnvironmentRows({ workdir, project, git }: Pick<ChatRightPanelProps, "workdir" | "project" | "git">) {
  const [commitOpen, setCommitOpen] = useState(false);
  const status = git.status;
  if (!workdir) return <p className="text-[12px] text-muted-foreground">{t("Proje seçince git durumu burada görünür.")}</p>;
  if (git.unavailable && !status) return <p className="text-[12px] text-muted-foreground">{git.unavailable}</p>;
  if (git.error && !status) return <p role="alert" className="text-[12px] text-warning">{git.error}</p>;
  if (!status) return <p className="text-[12px] text-muted-foreground">{t("Git durumu yükleniyor…")}</p>;
  const url = compareUrl(project, status.branch);
  const detachedHead = status.branch === "HEAD";
  const unpublishedBranch = !status.dirty && !status.has_upstream && status.branch !== "HEAD";
  const canCommit = status.dirty || (!detachedHead && status.has_commits && (status.ahead_of_upstream > 0 || unpublishedBranch));
  return <>
    {git.error && <p role="alert" className="mb-1 text-[12px] text-warning">{git.error}</p>}
    <ChangesRow status={status} />
    <div className="flex h-7 items-center gap-3 text-[13px]">
      <Laptop aria-hidden="true" className="shrink-0 text-muted-foreground" size={15} strokeWidth={1.5} />
      <span className="min-w-0 truncate" title={workdir}>{workdir.split(/[/\\]/).filter(Boolean).at(-1) ?? workdir}</span>
    </div>
    <BranchRow workdir={workdir} status={status} refresh={git.refresh} />
    <button type="button" disabled={!canCommit} onClick={() => setCommitOpen(true)}
      className="flex h-7 w-full items-center gap-3 text-left text-[13px] text-foreground disabled:cursor-default disabled:text-muted-foreground">
      <GitCommitHorizontal aria-hidden="true" className="shrink-0 text-muted-foreground" size={15} strokeWidth={1.5} />
      <span>{detachedHead ? t("Commit") : t("Commit veya push")}</span>
    </button>
    {url && <button type="button" onClick={() => void openUrl(url).catch((error: unknown) => console.warn("Compare sayfası açılamadı:", error))}
      className="flex h-7 w-full items-center gap-3 text-left text-[13px] text-foreground">
      <GitCompare aria-hidden="true" className="shrink-0 text-muted-foreground" size={15} strokeWidth={1.5} />
      <span className="min-w-0 flex-1">{t("GitHub’da karşılaştır")}</span>
      <ArrowUpRight aria-hidden="true" className="shrink-0 text-muted-foreground" size={14} strokeWidth={1.5} />
    </button>}
    <CommitDialog open={commitOpen} workdir={workdir} status={status} onOpenChange={setCommitOpen} onSuccess={() => void git.refresh()} />
  </>;
}

function SourceRows({ state, onOpenCustomize }: { state: AgentSourcesState; onOpenCustomize: () => void }) {
  const sources = state.sources.slice(0, 5);
  return <>
    {state.kind === "loading" ? <p className="text-[12px] text-muted-foreground">{t("Yükleniyor…")}</p>
      : state.kind === "error" ? <p role="alert" className="text-[12px] text-muted-foreground">{t("Beceriler alınamadı.")}</p>
        : sources.length === 0 ? <p className="text-[12px] text-muted-foreground">{t("Bu bota beceri ya da bağlantı atanmamış.")}</p>
          : <div className="space-y-0.5">
            {sources.map((source) => {
              const Icon = source.type === "mcp" ? Plug : Zap;
              const connection = state.connectivity[source.id];
              return <div key={source.id} title={source.name} className="flex h-7 min-w-0 items-center gap-3 text-[13px]">
                <Icon aria-hidden="true" className="shrink-0 text-muted-foreground" size={15} strokeWidth={1.5} />
                <span className="min-w-0 flex-1 truncate">{source.name}</span>
                {source.type === "mcp" && source.connection && <span aria-label={connection === "loading" ? t("Bağlantı kontrol ediliyor") : connection ? t("Bağlı") : t("Bağlı değil")}
                  className={`mr-0.5 size-1.5 shrink-0 rounded-full ${connection === "loading" ? "animate-pulse bg-warning" : connection ? "bg-success" : "bg-error"}`} />}
              </div>;
            })}
          </div>}
    <button type="button" onClick={onOpenCustomize} className="mt-1 flex h-7 items-center gap-3 text-[13px] text-muted-foreground hover:text-foreground">
      <Link aria-hidden="true" className="shrink-0" size={15} strokeWidth={1.5} />
      <span>{t("Tümünü gör")}</span>
    </button>
  </>;
}

export function ChatRightPanel(props: ChatRightPanelProps) {
  const openSubagents = () => {
    props.onExpandedChange(true);
  };
  const closeSubagents = () => {
    props.onExpandedChange(false);
  };
  const workingCount = props.subagents.subagents.filter((subagent) => subagent.state === "working").length;
  const tasks = props.subagents.tasks ?? [];
  const approvalWaiting = props.subagents.subagents.some((subagent) => subagent.awaiting_approval);

  return <aside className="max-h-[calc(100dvh-88px)] w-full min-w-0 overflow-x-hidden overflow-y-auto rounded-2xl border border-white/10 bg-[var(--workspace-background)] p-4 shadow-[0_8px_30px_rgb(0_0_0/0.35)] text-foreground">
    {props.showSubagents
      ? <SubagentsView data={props.subagents} status={props.subagentsStatus} agents={props.agents} onClose={closeSubagents}
        onRefresh={props.onSubagentsRefresh} openAgentId={props.subagentsOpenAgentId}
        onOpenAgentHandled={props.onSubagentOpenHandled} />
      : <>
        <section>
          <SectionHeading title={t("Çalışma alanı")} />
          <EnvironmentRows workdir={props.workdir} project={props.project} git={props.git} />
        </section>
        {/* Nothing to say, no section: most chats have no subagent. */}
        {(props.subagents.subagents.length > 0 || tasks.length > 0 || props.subagentsStatus?.error) && <>
          <div aria-hidden="true" className="my-3.5 h-px bg-white/8" />
          <section>
            <SectionHeading title={t("Yardımcı botlar")} />
            <SubagentQueryNotice status={props.subagentsStatus} onRefresh={props.onSubagentsRefresh} />
            <button type="button" onClick={openSubagents} aria-label={t("Yardımcı botlar görünümünü aç")}
              className="flex h-8 w-full items-center text-left text-[13px] text-foreground hover:text-muted-foreground">
              <span className="flex shrink-0 items-center pl-0.5">
                {props.subagents.subagents.slice(0, 3).map((subagent, index) => {
                  const agent = agentFor(props.agents, subagent.agent_id);
                  return <span key={subagent.agent_id} className={`relative rounded-md ${index > 0 ? "ml-1" : ""}`}>
                    <AgentAvatar agent={agent} size={22} />
                  </span>;
                })}
              </span>
              <span className="ml-3 min-w-0 truncate text-[12px] text-muted-foreground">
                {workingCount > 0 ? t("{workingCount} çalışıyor", { workingCount }) : props.subagents.subagents.length > 0
                  ? t("{subagentsLength} yardımcı bot", { subagentsLength: props.subagents.subagents.length }) : tasks.length > 0 ? boardSummary(tasks) : props.subagentsStatus?.error
                    ? t("Yardımcı botları görüntüle") : t("Yardımcı bot yok")}
              </span>
              {approvalWaiting && <span aria-label={t("Onay bekliyor")} title={t("Onay bekliyor")}
                className="ml-auto mr-1 size-1.5 shrink-0 rounded-full bg-warning" />}
            </button>
            {tasks.length > 0 && props.subagents.subagents.length > 0 && <p data-board-summary=""
              className="truncate pl-0.5 text-[12px] text-muted-foreground">{boardSummary(tasks)}</p>}
          </section>
        </>}
        {props.agentId && <>
          <div aria-hidden="true" className="my-3.5 h-px bg-white/8" />
          <section>
            <SectionHeading title={t("Beceriler ve bağlantılar")} action={props.onOpenCustomize} />
            <SourceRows state={props.sources} onOpenCustomize={props.onOpenCustomize} />
          </section>
        </>}
      </>}
  </aside>;
}
