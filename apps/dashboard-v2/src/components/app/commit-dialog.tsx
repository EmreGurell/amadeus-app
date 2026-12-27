import { useEffect, useRef, useState } from "react";
import { ApiError, apiJson, type ProjectCommitResult, type ProjectGitStatus } from "@/lib/api";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Textarea } from "@/components/ui/textarea";
import { t } from "@amadeus/chat-core/i18n";

interface CommitDialogProps {
  open: boolean;
  workdir: string;
  status: ProjectGitStatus;
  onOpenChange: (open: boolean) => void;
  onSuccess: () => void;
}

function responseError(error: unknown): { message: string; committed: boolean } {
  if (error instanceof ApiError) {
    try {
      const body = JSON.parse(error.body) as { error?: string; committed?: boolean };
      return { message: body.error ?? error.body, committed: body.committed === true };
    } catch {
      return { message: error.body, committed: false };
    }
  }
  return { message: error instanceof Error ? error.message : t("Git işlemi başarısız oldu"), committed: false };
}

function CommitFiles({ status }: { status: ProjectGitStatus }) {
  const files = (status.file_stats ?? []).slice(0, 50);
  const remaining = Math.max(0, status.dirty_file_count - files.length);
  return <div className="max-h-52 min-h-0 overflow-y-auto rounded-md border border-panel-border bg-background/40 p-2">
    <div className="space-y-1">
      {files.map((file) => <div key={`${file.status}:${file.path}`} className="flex min-w-0 items-center gap-2 font-mono text-[12px] text-muted-foreground">
        <span className="w-4 shrink-0 text-foreground">{file.status}</span>
        <span className="min-w-0 flex-1 truncate" title={file.path}>{file.path}</span>
        <span className="shrink-0 text-added">+{file.insertions}</span>
        <span className="shrink-0 text-error">−{file.deletions}</span>
      </div>)}
      {files.length === 0 && <div className="text-[12px] text-muted-foreground">{t("Dosya ayrıntısı alınamadı.")}</div>}
      {remaining > 0 && <div className="text-[12px] text-muted-foreground">{t("… ve {remaining} dosya daha", { remaining })}</div>}
      {(status.dirty_files_truncated || status.file_stats_truncated) && <div className="text-[12px] text-muted-foreground">{t("Dosya listesi uzun olduğu için kısaltıldı.")}</div>}
    </div>
  </div>;
}

function CommitActions({
  dirty, pushOnly, allowPush, busy, message, onCommit, onPush,
}: {
  dirty: boolean; pushOnly: boolean; allowPush: boolean; busy: boolean; message: string;
  onCommit: () => void; onPush: () => void;
}) {
  if (!dirty) {
    return pushOnly && allowPush
      ? <Button disabled={busy} onClick={onPush} type="button">{busy ? t("Push ediliyor…") : t("Push")}</Button>
      : <Button disabled type="button">{t("Commit")}</Button>;
  }
  return <>
    <Button disabled={busy || !message.trim()} onClick={onCommit} type="button" variant={allowPush ? "outline" : "default"}>{busy ? t("İşleniyor…") : t("Commit")}</Button>
    {allowPush && <Button disabled={busy || !message.trim()} onClick={onPush} type="button">{t("Commit ve push")}</Button>}
  </>;
}

export function CommitDialog({ open, workdir, status, onOpenChange, onSuccess }: CommitDialogProps) {
  const [message, setMessage] = useState("");
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const detachedHead = status.branch === "HEAD";
  const unpublishedBranch = !status.has_upstream && status.branch !== "HEAD";
  const pushOnly = !detachedHead && !status.dirty && (status.ahead_of_upstream > 0 || unpublishedBranch);
  const wasOpen = useRef(false);

  useEffect(() => {
    if (open && !wasOpen.current) {
      setMessage("");
      setError(null);
    }
    wasOpen.current = open;
  }, [open]);

  async function submit(push: boolean) {
    setBusy(true);
    setError(null);
    try {
      await apiJson<ProjectCommitResult>("gateway", "POST", "/v1/project-commit", {
        repo_path: workdir,
        message: pushOnly ? "" : message,
        push,
      }, 65_000);
      onOpenChange(false);
      onSuccess();
    } catch (caught) {
      const result = responseError(caught);
      onSuccess();
      setError(result.committed ? t("Commit edildi, push başarısız: {message}", { message: result.message }) : result.message);
    } finally {
      setBusy(false);
    }
  }

  return <Dialog onOpenChange={onOpenChange} open={open}>
    <DialogContent className="max-w-lg gap-4 rounded-xl border border-settings-frame bg-settings-background p-5 text-foreground shadow-2xl">
      <DialogHeader className="gap-1">
        <DialogTitle className="text-[14px] font-medium">
          {pushOnly ? t("Push") : detachedHead ? t("Commit") : t("Commit veya push")}
        </DialogTitle>
        <DialogDescription className="text-xs">
          {pushOnly
            ? unpublishedBranch ? t("Bu branch henüz push edilmedi.") : t("Bekleyen commitleri origin'e gönder.")
            : detachedHead ? t("Commit edebilirsin; push için bir dala geç.") : t("Çalışma ağacındaki değişiklikleri gönder.")}
        </DialogDescription>
      </DialogHeader>
      {pushOnly && status.has_upstream && <div className="rounded-md border border-panel-border bg-settings-strip px-3 py-2 text-[12px] text-muted-foreground">
        {t("{aheadofupstream} commit push edilmeyi bekliyor", { aheadofupstream: status.ahead_of_upstream })}
      </div>}
      {!pushOnly && status.dirty && <>
        <CommitFiles status={status} />
        <Textarea value={message} onChange={(event) => setMessage(event.target.value)}
          placeholder={t("Commit mesajı")} rows={3} className="min-h-20 resize-y bg-settings-strip text-[13px]" />
      </>}
      {!pushOnly && !detachedHead && !status.has_upstream && <p className="text-[12px] text-muted-foreground">{t("Upstream yok, origin'e yeni branch olarak push edilecek.")}</p>}
      {error && <p role="alert" className="max-h-24 overflow-y-auto whitespace-pre-wrap break-words text-[12px] text-error">{error}</p>}
      <div className="flex justify-end gap-2">
        <Button disabled={busy} onClick={() => onOpenChange(false)} type="button" variant="ghost">{t("İptal")}</Button>
        <CommitActions dirty={status.dirty} pushOnly={pushOnly} allowPush={!detachedHead} busy={busy} message={message}
          onCommit={() => void submit(false)} onPush={() => void submit(true)} />
      </div>
    </DialogContent>
  </Dialog>;
}
