import { useEffect, useRef } from "react";
import type { ApprovalMode, PermissionPreset } from "@/lib/api";
import { useChatApprovalMode } from "@/hooks/use-chat-approval-mode";
import { markPlanAwaitingGateway, planModeVersion, readPlanMode, takePlanAwaitingGateway, useChatPlanMode,
  writePlanMode } from "@/hooks/use-chat-plan-mode";
import { readChatPermissionPreset } from "@/lib/permission-preset";

interface Options {
  // draft:<id> or session:<id>, as the chat screen keys the chat.
  scope: string;
  sessionId: number | null;
  // What the chat shows with no choice made and no answer from the gateway (defaultChatApprovalMode).
  defaultMode: ApprovalMode;
  onSessionsChanged: () => void;
  gatewaySessionId?: string | null;
  cliSessionId?: string | null;
  // Whether this chat has plan mode at all (chatPlanAvailable): Codex and an unbranded native chat do not.
  planAvailable: boolean;
  // The chat's turn is running; when it ends the gateway is asked again.
  turnActive?: boolean;
}

// The chat's permission preset (H5.1f): one choice of Plan or an approval mode. Plan does not change the mode under
// it, so leaving plan mode (by choice, or by the plan's approval) brings that mode back.
// - The mode is saved with the chat (backend) and written live, as before (useChatApprovalMode).
// - Plan is the gateway's: it is written to it (POST permission-preset) and never to the chat's record. A draft keeps
//   it locally until its first turn made it a chat. The local plan store (use-chat-plan-mode.ts) is the draft's
//   choice and an offline copy; what the gateway says (its answer when a chat opens and when a turn ends, and the
//   turn's plan_mode event, use-chat-session.ts) overwrites it.
// - A gateway from before H5.1f has neither endpoint: reads give no answer and writes fall back (permission-preset.ts);
//   plan mode is then the local state and the turn's flag, as it was. Nothing of that is shown as an error.
export function useChatPermissionPreset({ scope, sessionId, defaultMode, onSessionsChanged, gatewaySessionId = null,
  cliSessionId = null, planAvailable, turnActive = false }: Options) {
  const approval = useChatApprovalMode(scope, sessionId, defaultMode, onSessionsChanged, gatewaySessionId, cliSessionId,
    planAvailable);
  const plan = useChatPlanMode(scope);
  const planOn = planAvailable && plan.on;
  const preset: PermissionPreset = planOn ? "plan" : approval.mode;
  const approvalRef = useRef(approval);
  approvalRef.current = approval;
  const scopeRef = useRef(scope);
  scopeRef.current = scope;
  // Every choice the person makes; a gateway answer asked before the latest choice is dropped.
  const choices = useRef(0);
  const hasGatewayIdentity = sessionId !== null && Boolean(gatewaySessionId || cliSessionId);

  const change = (next: PermissionPreset) => {
    choices.current += 1;
    if (next === "plan") {
      if (!planAvailable) return;
      writePlanMode(scope, true);
      if (sessionId === null) { markPlanAwaitingGateway(scope, true); return; }
      approval.applyPlan();
      return;
    }
    markPlanAwaitingGateway(scope, false);
    writePlanMode(scope, false);
    approval.change(next);
  };

  // A draft's Plan reaches the gateway once the chat it became has a gateway session (before the read below), and
  // only if that chat has plan mode: otherwise the waiting Plan is dropped, not left hidden in the local state.
  useEffect(() => {
    if (!hasGatewayIdentity || !takePlanAwaitingGateway(scope)) return;
    if (!planAvailable) { writePlanMode(scope, false); return; }
    if (readPlanMode(scope)) approvalRef.current.applyPlan();
  }, [scope, hasGatewayIdentity, planAvailable]);

  // The gateway's preset, when the chat (or its gateway identity) changes and when a turn ends.
  const lastRead = useRef<{ key: string; active: boolean } | null>(null);
  useEffect(() => {
    const key = `${scope}|${sessionId}|${gatewaySessionId ?? ""}|${cliSessionId ?? ""}`;
    const previous = lastRead.current;
    lastRead.current = { key, active: turnActive };
    if (previous?.key === key && !(previous.active && !turnActive)) return;
    const forScope = scope;
    const asked = choices.current;
    approvalRef.current.enqueueLive(async (ids, env) => {
      // The answer is dropped if, while it was out, the chat's plan state was written by anything else: the turn's
      // plan_mode event, the plan's approval, a choice (choices also counts the ones made before the read left; they
      // are queued behind it), or a carried draft choice. Taken when the read leaves: an earlier read's own answer,
      // written before this one starts, does not count against it.
      const seen = planModeVersion(forScope);
      const answer = await readChatPermissionPreset(ids, env);
      if (!answer || scopeRef.current !== forScope || choices.current !== asked || planModeVersion(forScope) !== seen) return;
      writePlanMode(forScope, answer.planMode);
      const mode = answer.planMode ? answer.approvalMode : answer.preset === "" ? null : answer.approvalMode;
      if (mode) approvalRef.current.adopt(mode);
    }, (error) => console.warn("İzin hazır ayarı okunamadı:", error));
  }, [scope, sessionId, gatewaySessionId, cliSessionId, turnActive]);

  return { preset, mode: approval.mode, plan: planOn, change, error: approval.error };
}
