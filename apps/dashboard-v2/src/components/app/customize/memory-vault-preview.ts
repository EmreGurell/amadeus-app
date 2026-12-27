import { createElement as h, type ReactNode } from "react";
import type { PendingMemoryProposal } from "../../../hooks/use-memory-status";
import { t } from "@amadeus/chat-core/i18n";

function previewBody(proposal: PendingMemoryProposal): ReactNode {
  if (proposal.kind === "vault_task_complete" && proposal.task) return h("div", { className: "grid content-start gap-1 p-4 font-mono text-[12px] leading-5" },
    h("div", { className: "rounded bg-error/10 px-2 py-1 text-error" }, h("span", { className: "mr-2" }, "-"), proposal.task.original_line),
    h("div", { className: "rounded bg-added/10 px-2 py-1 text-added" }, h("span", { className: "mr-2" }, "+"), proposal.task.completed_line));
  return h("pre", { className: "h-full overflow-auto whitespace-pre-wrap break-words p-4 font-mono text-[12px] leading-[19px] text-foreground" }, proposal.proposed_content);
}

export function MemoryProposalPreview({ proposal, loadError = false }: { proposal: PendingMemoryProposal | null; loadError?: boolean }) {
  if (!proposal) return h("div", { className: `flex min-h-0 flex-1 items-center justify-center rounded-lg border border-[var(--customize-border)] bg-[var(--customize-input)] text-[12px] ${loadError ? "text-error" : "text-muted-foreground"}` }, loadError ? t("Öneriler alınamadı.") : t("Bekleyen öneri yok."));
  const title = proposal.kind === "vault_write" ? t("Yeni not") : proposal.kind === "vault_task_complete" ? t("Görev satırı") : t("Öneri");
  return h("section", { className: "flex min-h-0 flex-1 flex-col overflow-hidden rounded-lg border border-[var(--customize-border)] bg-[var(--customize-input)]" },
    h("div", { className: "shrink-0 border-b border-[var(--customize-divider)] px-3 py-2.5" },
      h("p", { className: "text-[12px] font-semibold text-muted-foreground" }, title),
      h("p", { className: "mt-1 truncate font-mono text-[11px] text-foreground", title: proposal.target_path }, proposal.target_path ?? t("Hedef yol belirtilmemiş"))),
    h("div", { className: "min-h-0 flex-1 overflow-auto" }, previewBody(proposal)));
}
