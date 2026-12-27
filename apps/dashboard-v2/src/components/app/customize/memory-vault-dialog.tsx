import { useEffect, useState, type ReactNode } from "react";
import { CircleCheck, FileText, FolderClosed, LoaderCircle } from "@/components/icons";
import { MemoryDialogFrame, MemoryPillButton, memoryErrorMessage, relativeAge } from "@/components/app/customize/memory-dialog-ui";
import { decideMemoryProposal } from "@/components/app/customize/memory-vault-actions";
import { MemoryProposalPreview } from "@/components/app/customize/memory-vault-preview";
import { apiJson } from "@/lib/api";
import type { PendingMemoryProposal } from "@/hooks/use-memory-status";
import { t } from "@amadeus/chat-core/i18n";

function proposalLabel(kind: string): string {
  if (kind === "vault_write") return t("Not yaz");
  if (kind === "vault_task_complete") return t("Görevi tamamla");
  return t("Bellek önerisi");
}

function proposalIcon(kind: string): ReactNode {
  return kind === "vault_task_complete"
    ? <CircleCheck aria-hidden="true" size={16} strokeWidth={1.7} />
    : <FileText aria-hidden="true" size={16} strokeWidth={1.7} />;
}

function ProposalList({ proposals, selectedId, busy, loadError, onSelect }: {
  proposals: PendingMemoryProposal[];
  selectedId: string | null;
  busy: boolean;
  loadError: boolean;
  onSelect: (id: string) => void;
}) {
  return <aside className="flex min-h-0 flex-col rounded-lg border border-[var(--customize-border)] bg-[var(--customize-input)] p-2.5">
    <h3 className="shrink-0 px-1 pb-2 text-[13px] font-semibold text-foreground">{t("Bekleyen öneriler")}{" "}<span className="ml-1 font-normal text-muted-foreground">{loadError ? "—" : proposals.length}</span></h3>
    <div className="min-h-0 flex-1 space-y-1 overflow-y-auto">
      {loadError ? <p className="px-2 py-3 text-[12px] text-error">{t("Öneriler alınamadı.")}</p> : proposals.length === 0 ? <p className="px-2 py-3 text-[12px] text-muted-foreground">{t("Bekleyen öneri yok.")}</p> : proposals.map((proposal) => <button
        aria-pressed={selectedId === proposal.id}
        className={`w-full rounded-md px-2.5 py-2 text-left transition-colors disabled:opacity-50 ${selectedId === proposal.id ? "bg-white/[0.06]" : "hover:bg-white/[0.04]"}`}
        disabled={busy}
        key={proposal.id}
        onClick={() => onSelect(proposal.id)}
        type="button"
      >
        <span className="flex items-center gap-2 text-[13px] font-medium text-foreground">{proposalIcon(proposal.kind)}{proposalLabel(proposal.kind)}</span>
        {proposal.target_path && <span className="mt-1 block truncate pl-6 font-mono text-[12px] text-muted-foreground" title={proposal.target_path}>{proposal.target_path}</span>}
        <span className="mt-0.5 block pl-6 text-[12px] text-text-dim">{relativeAge(proposal.created_at)}</span>
      </button>)}
    </div>
  </aside>;
}

export function MemoryVaultDialog({ open, onOpenChange, onRefresh, clonePath, configured, proposals, proposalError = false }: {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  onRefresh: () => Promise<unknown>;
  clonePath: string;
  configured: boolean;
  proposals: PendingMemoryProposal[];
  proposalError?: boolean;
}) {
  const [selectedId, setSelectedId] = useState<string | null>(null);
  const [removedIds, setRemovedIds] = useState<string[]>([]);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const visibleProposals = proposals.filter((proposal) => !removedIds.includes(proposal.id));
  const selected = visibleProposals.find((proposal) => proposal.id === selectedId) ?? visibleProposals[0] ?? null;

  useEffect(() => {
    if (!open) return;
    setRemovedIds([]); setError(null); setSelectedId(proposals[0]?.id ?? null);
  }, [open]);

  function select(id: string) { setSelectedId(id); setError(null); }

  async function decide(approve: boolean) {
    if (!selected || busy) return;
    const currentIndex = visibleProposals.findIndex((proposal) => proposal.id === selected.id);
    const next = visibleProposals[currentIndex + 1] ?? visibleProposals[currentIndex - 1] ?? null;
    setBusy(true); setError(null);
    try {
      await decideMemoryProposal(selected.id, approve, (path, body) => apiJson("gateway", "POST", path, body));
      setRemovedIds((ids) => [...ids, selected.id]); setSelectedId(next?.id ?? null);
      await onRefresh();
    } catch (cause) { setError(memoryErrorMessage(cause)); }
    finally { setBusy(false); }
  }

  return <MemoryDialogFrame description={t("Botlar notlarına doğrudan yazmaz; her yazma önce burada onayına düşer.")} footer={<>
    <p className="min-w-0 text-[12px] leading-4 text-[var(--customize-hint)]">{t("Onaylanınca notlarına yazılır ve GitHub'a gönderilir.")}</p>
    <div className="flex items-center gap-2"><span aria-live="polite" className="mr-1 max-w-[280px] truncate text-[12px] text-error" role={error ? "alert" : undefined}>{error}</span><MemoryPillButton disabled={busy || !selected} onClick={() => void decide(false)}> {busy && <LoaderCircle aria-hidden="true" className="animate-spin" size={13} />}{t("Reddet")}</MemoryPillButton><MemoryPillButton disabled={busy || !selected} onClick={() => void decide(true)} variant="primary">{busy ? <LoaderCircle aria-hidden="true" className="animate-spin" size={13} /> : <CircleCheck aria-hidden="true" size={14} />}{t("Onayla")}</MemoryPillButton></div>
  </>} onOpenChange={(next) => { if (!busy) onOpenChange(next); }} open={open} size="vault" title={t("Obsidian Vault")}>
    <div className="shrink-0 px-6 pb-3"><div className="grid grid-cols-[20px_90px_minmax(0,1fr)_100px] items-center gap-3 rounded-lg border border-[var(--customize-border)] bg-[var(--customize-input)] px-3 py-2.5">
      <FolderClosed aria-hidden="true" className="text-muted-foreground" size={16} /><span className="text-[12px] text-muted-foreground">{t("Yerel kopya")}</span><span className="truncate font-mono text-[12px] text-foreground" title={clonePath}>{clonePath}</span><span className={`text-right text-[12px] font-medium ${configured ? "text-success" : "text-muted-foreground"}`}><span className={`mr-1 inline-block size-1.5 rounded-full align-middle ${configured ? "bg-success" : "bg-muted-foreground"}`} />{configured ? t("Bağlı") : t("Bağlı değil")}</span>
    </div></div>
    <div className="grid min-h-0 flex-1 grid-cols-[320px_minmax(0,1fr)] gap-3 px-6 pb-4">
      <ProposalList busy={busy} loadError={proposalError} onSelect={select} proposals={visibleProposals} selectedId={selected?.id ?? null} />
      <MemoryProposalPreview loadError={proposalError} proposal={selected} />
    </div>
  </MemoryDialogFrame>;
}
