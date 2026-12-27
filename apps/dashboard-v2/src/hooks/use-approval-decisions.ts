import { useCallback, useRef, useState } from "react";
import { ApiError, apiJson } from "@/lib/api";
import type { ApprovalChoice, ApprovalDecision } from "@/lib/transcript";
import { t } from "@amadeus/chat-core/i18n";

function errorMessage(error: unknown): string {
  return error instanceof Error && error.message ? error.message : t("İstek başarısız oldu");
}

// Answers gateway approvals (POST /v1/harness/approvals/{id}) and tracks which
// are in flight, which failed and which were already decided. Shared by the
// sub-agent detail view and the main chat, so one answer reads the same in both.
export function useApprovalDecisions(onSettled: () => void) {
  const inFlight = useRef(new Set<string>());
  const [pending, setPending] = useState<string[]>([]);
  const [errors, setErrors] = useState<Record<string, string>>({});
  const [decisions, setDecisions] = useState<Record<string, ApprovalDecision>>({});

  const decide = useCallback(async (approvalId: string, decision: ApprovalChoice) => {
    if (!approvalId || inFlight.current.has(approvalId)) return;
    inFlight.current.add(approvalId);
    setPending((current) => current.includes(approvalId) ? current : [...current, approvalId]);
    setErrors((current) => {
      const next = { ...current };
      delete next[approvalId];
      return next;
    });
    try {
      await apiJson<void>("gateway", "POST", `/v1/harness/approvals/${encodeURIComponent(approvalId)}`, { decision });
      setDecisions((current) => ({ ...current, [approvalId]: decision }));
      onSettled();
    } catch (error) {
      if (error instanceof ApiError && error.status === 404) {
        // Already answered elsewhere, or the waiting call went away.
        setDecisions((current) => ({ ...current, [approvalId]: "canceled" }));
        onSettled();
      } else {
        setErrors((current) => ({ ...current, [approvalId]: errorMessage(error) }));
      }
    } finally {
      inFlight.current.delete(approvalId);
      setPending((current) => current.filter((id) => id !== approvalId));
    }
  }, [onSettled]);

  return { pending, errors, decisions, decide };
}
