import { useEffect, useRef, useState } from "react";
import { Check, ChevronDown, X } from "@/components/icons";
import { MessageResponse } from "@/components/ai-elements/message";
import { Button } from "@/components/ui/button";
import { ButtonGroup } from "@/components/ui/button-group";
import {
  DropdownMenu, DropdownMenuContent, DropdownMenuRadioGroup, DropdownMenuRadioItem, DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import { Textarea } from "@/components/ui/textarea";
import { useChatPlanModeScope, closeActivePlanMode } from "@/hooks/use-chat-plan-mode";
import {
  PLAN_CONTINUE_MODES, answerPlanApproval, rememberPlanOutcome, settledPlanOutcome,
  type PlanAnswer, type PlanApproval, type PlanContinueMode, type PlanOutcome,
} from "@/lib/plan-approval";
import { useAttachmentEnv } from "@/lib/attachment-env";
import type { ApprovalDecision } from "@/lib/transcript";
import { t } from "@amadeus/chat-core/i18n";

type Outcome = PlanOutcome;

function outcomeOf(decision: ApprovalDecision | undefined): Outcome | null {
  if (!decision) return null;
  if (decision === "deny") return "rejected";
  if (decision === "canceled") return "gone";
  return "approved";
}

const OUTCOME_TEXT: Record<Outcome, string> = {
  approved: t("Onaylandı"), rejected: t("Reddedildi"), gone: t("Plan artık beklemiyor"),
};

// The plan Claude proposed, waiting for a yes or no. `decision` comes from the stream once the gateway
// records the answer; `sent` bridges the gap until then.
export function PlanApprovalCard({ approval, decision, mode: decidedMode }: {
  approval: PlanApproval; decision?: ApprovalDecision; mode?: string;
}) {
  const env = useAttachmentEnv();
  const scope = useChatPlanModeScope();
  const [mode, setMode] = useState<PlanContinueMode>("default");
  const [rejecting, setRejecting] = useState(false);
  const [note, setNote] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [sent, setSent] = useState<Outcome | null>(() => settledPlanOutcome(approval.approvalId));
  const inFlight = useRef(false);
  const outcome = outcomeOf(decision) ?? sent;
  const hasPlan = approval.plan !== null;
  const modeLabel = PLAN_CONTINUE_MODES.find((option) => option.id === mode)!.label;
  // An approval that carries a continue mode ends Plan mode. Only a live answer counts: a decided plan
  // loaded with the chat must not switch Plan off again.
  const openedPending = useRef(!decision);
  useEffect(() => {
    if (openedPending.current && decision && decision !== "deny" && decidedMode) closeActivePlanMode(scope);
  }, [decision, decidedMode, scope]);

  const answer = async (body: PlanAnswer) => {
    if (inFlight.current) return;
    inFlight.current = true;
    // The answer may land after the reader moved to another chat; Plan mode closes in the chat it was given in.
    setBusy(true); setError(null);
    try {
      const result = await answerPlanApproval(approval.approvalId, body, env);
      const next: Outcome = result === "gone" ? "gone" : body.decision === "deny" ? "rejected" : "approved";
      rememberPlanOutcome(approval.approvalId, next);
      setSent(next);
      if (result === "sent" && body.decision === "once") closeActivePlanMode(scope);
    } catch (failure) {
      setError(failure instanceof Error && failure.message ? failure.message : t("Karar gönderilemedi. Yeniden dene."));
    }
    inFlight.current = false;
    setBusy(false);
  };

  return <section data-plan-approval-card aria-label={t("Plan onayı")}
    className="w-full min-w-0 rounded-lg border border-panel-border bg-surface-raised">
    <div className="flex items-center px-4 pt-3 text-[12px] font-medium text-text-dim">
      <span>{t("Plan")}</span>
      {outcome && <span className="ml-auto flex items-center gap-1" role="status">
        {outcome === "approved" ? <Check aria-hidden="true" size={13} className="text-success" />
          : outcome === "rejected" ? <X aria-hidden="true" size={13} className="text-error" /> : null}
        {OUTCOME_TEXT[outcome]}
      </span>}
    </div>
    <div className="max-h-[420px] overflow-y-auto px-4 py-2 text-[13px] leading-6 text-foreground">
      {hasPlan ? <MessageResponse>{approval.plan!}</MessageResponse>
        : <p className="text-text-dim">{t("Plan metni alınamadı")}</p>}
    </div>
    {!outcome && <div className="space-y-2 px-4 pb-3">
      {!hasPlan && <p className="text-[12px] leading-4 text-text-dim">{t("Plan görünmeden onaylanamaz. Reddedip modelden planı yeniden sunmasını isteyebilirsin.")}</p>}
      {rejecting && <Textarea aria-label={t("Ret notu")} autoFocus className="min-h-0 text-[12px]" disabled={busy} maxLength={2000}
        onChange={(event) => setNote(event.target.value)} placeholder={t("Neyi değiştirsin? (isteğe bağlı)")} rows={2} value={note} />}
      {error && <p className="text-[12px] leading-4 text-error" role="alert">{error}</p>}
      <div className="flex flex-wrap items-center gap-2">
        {rejecting ? <>
          <Button className="text-[13px]" disabled={busy} onClick={() => { void answer({ decision: "deny", message: note }); }} type="button">{t("Reddet")}</Button>
          <Button className="text-[13px]" disabled={busy} onClick={() => { setRejecting(false); setNote(""); setError(null); }} type="button" variant="ghost">{t("Vazgeç")}</Button>
        </> : <>
          <ButtonGroup>
            <Button className="text-[13px]" disabled={busy || !hasPlan} onClick={() => { void answer({ decision: "once", mode }); }} type="button">{t("Onayla")}</Button>
            <DropdownMenu>
              <DropdownMenuTrigger asChild>
                <Button aria-label={t("Onaydan sonra nasıl devam etsin")} className="px-1.5" disabled={busy || !hasPlan} type="button"><ChevronDown aria-hidden="true" size={14} /></Button>
              </DropdownMenuTrigger>
              <DropdownMenuContent align="start">
                <DropdownMenuRadioGroup onValueChange={(value) => setMode(value as PlanContinueMode)} value={mode}>
                  {PLAN_CONTINUE_MODES.map((option) => <DropdownMenuRadioItem key={option.id} value={option.id}>{option.label}</DropdownMenuRadioItem>)}
                </DropdownMenuRadioGroup>
              </DropdownMenuContent>
            </DropdownMenu>
          </ButtonGroup>
          <Button className="text-[13px]" disabled={busy} onClick={() => setRejecting(true)} type="button" variant="outline">{t("Reddet")}</Button>
          {hasPlan && <span className="text-[12px] text-text-dim">{t("Onaydan sonra: {modeLabel}", { modeLabel })}</span>}
        </>}
      </div>
    </div>}
  </section>;
}
