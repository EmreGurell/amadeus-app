import { useEffect, useRef, useState } from "react";
import { apiJson, type ApprovalMode, type ChatSession, type PermissionPreset } from "@/lib/api";
import { writeLiveChatPreset } from "@/lib/permission-preset";
import { bodylessTargetTail, targetOfSessionId } from "@/lib/session-ref";
import { t } from "@amadeus/chat-core/i18n";

const SAVE_ERROR = t("Onay modu kaydedilemedi; yeniden seç.");
const LIVE_APPLY_ERROR = t("Onay modu uygulanamadı; çalışan iş ve konuşmaya çağrılan yardımcı botlar eski modda sürebilir.");

type LiveTask = (gatewaySessionId: string, env: string | undefined) => Promise<void>;

// The chat's approval mode: shown, saved with the chat (backend) and applied live to the chat's gateway session
// (POST /v1/chat/permission-preset; an older gateway's /v1/chat/approval-mode, permission-preset.ts). The live
// queue also carries the plan preset and the preset reads of useChatPermissionPreset, so they keep the same order.
export function useChatApprovalMode(scope: string, sessionId: number | null, defaultMode: ApprovalMode,
  onSessionsChanged: () => void, gatewaySessionId: string | null = null, cliSessionId: string | null = null,
  // Whether the chat has plan mode now: the plan preset is never written where it has not (a waiting one is dropped).
  planAllowed = true) {
  const [selection, setSelection] = useState<{ scope: string; mode: ApprovalMode } | null>(null);
  const [failure, setFailure] = useState<{ scope: string; message: string } | null>(null);
  const writes = useRef(Promise.resolve());
  const revision = useRef(0);
  const liveWrites = useRef(Promise.resolve());
  const confirmed = useRef(new Map<string, ApprovalMode>());
  // Choices made before the gateway named this chat's session (a turn's first event carries it) wait here, in order;
  // otherwise the gateway's record - which room sub-agents inherit from - would keep the turn's starting mode.
  const pendingLive = useRef<{ scope: string; preset: PermissionPreset; version: number }[]>([]);
  const mode = selection?.scope === scope ? selection.mode : defaultMode;
  // The gateway that runs this chat is the one of the server it lives on.
  const env = sessionId === null ? undefined : targetOfSessionId(sessionId);
  const hasGatewayIdentity = Boolean(gatewaySessionId || cliSessionId);
  // Runs a task with the chat's gateway session id, after every earlier live write. A saved provider id is
  // resolved first; a chat the gateway knows by neither id has nothing to run against.
  const runLive = (task: LiveTask, onError: (error: unknown) => void) => {
    const known = gatewaySessionId;
    const alias = cliSessionId;
    const taskEnv = env;
    liveWrites.current = liveWrites.current.then(async () => {
      try {
        const session = known ? { session_id: known }
          : await apiJson<{ session_id: string }>("gateway", "GET",
            `/v1/chat/approval-mode?cli_session_id=${encodeURIComponent(alias!)}`, ...bodylessTargetTail(taskEnv));
        if (session.session_id) await task(session.session_id, taskEnv);
      } catch (error) {
        onError(error);
      }
    });
  };
  const applyLive = (next: PermissionPreset, version: number) => {
    if (!hasGatewayIdentity) {
      pendingLive.current = [...pendingLive.current.filter((pending) => pending.scope === scope), { scope, preset: next, version }];
      return;
    }
    runLive((id, taskEnv) => writeLiveChatPreset(id, next, taskEnv), (error) => {
      console.warn("Canlı onay modu uygulanamadı:", error);
      if (version !== revision.current) return;
      setFailure((current) => current?.scope === scope && current.message === SAVE_ERROR
        ? current : { scope, message: LIVE_APPLY_ERROR });
    });
  };
  useEffect(() => {
    const pending = pendingLive.current;
    if (pending.length === 0 || !hasGatewayIdentity) return;
    pendingLive.current = [];
    for (const write of pending) {
      if (write.scope === scope && (write.preset !== "plan" || planAllowed)) applyLive(write.preset, write.version);
    }
    // applyLive is recreated every render; only the session ids matter here.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [scope, gatewaySessionId, cliSessionId]);
  const change = (next: ApprovalMode) => {
    const previous = confirmed.current.get(scope) ?? defaultMode;
    setSelection({ scope, mode: next });
    setFailure(null);
    const version = ++revision.current;
    if (sessionId === null) return;
    applyLive(next, version);
    writes.current = writes.current.then(async () => {
      try {
        await apiJson<ChatSession>("backend", "PATCH", `/chat/sessions/${sessionId}`, { approval_mode: next });
        confirmed.current.set(scope, next);
        onSessionsChanged();
      } catch (error) {
        console.warn("Onay modu kaydedilemedi:", error);
        if (version !== revision.current) return;
        const rollback = confirmed.current.get(scope) ?? previous;
        setSelection({ scope, mode: rollback });
        setFailure({ scope, message: SAVE_ERROR });
        applyLive(rollback, version);
      }
    });
  };
  // The gateway's own answer (H5.1f): shown as the chat's mode, with nothing written back.
  const adopt = (next: ApprovalMode) => {
    confirmed.current.set(scope, next);
    setSelection({ scope, mode: next });
  };
  // The plan preset (H5.1f) is the gateway's only: nothing is saved with the chat. It waits like a mode does
  // until the gateway names the session. A failure is not shown: the turn still asks for plan mode itself.
  const applyPlan = () => {
    if (sessionId === null || !planAllowed) return;
    if (!hasGatewayIdentity) {
      pendingLive.current = [...pendingLive.current.filter((pending) => pending.scope === scope),
        { scope, preset: "plan", version: revision.current }];
      return;
    }
    runLive((id, taskEnv) => writeLiveChatPreset(id, "plan", taskEnv),
      (error) => console.warn("Plan modu gateway'e uygulanamadı:", error));
  };
  // Runs a read after the live writes already queued, so it sees them; it gets the ids the gateway knows the chat by
  // (a read takes the provider id as it is). false when there is no gateway session yet.
  const enqueueLive = (task: (ids: { sessionId: string | null; cliSessionId: string | null }, env: string | undefined) => Promise<void>,
    onError: (error: unknown) => void): boolean => {
    if (sessionId === null || !hasGatewayIdentity) return false;
    const ids = { sessionId: gatewaySessionId, cliSessionId };
    const taskEnv = env;
    liveWrites.current = liveWrites.current.then(() => task(ids, taskEnv)).catch(onError);
    return true;
  };
  return { mode, change, adopt, applyPlan, enqueueLive, error: failure?.scope === scope ? failure.message : null };
}
