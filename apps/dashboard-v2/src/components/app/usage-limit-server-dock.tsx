import { useEffect, useRef, useState } from "react";
import { UsageLimitCard } from "@/components/app/usage-limit-card";
import { useAccountLabels } from "@/hooks/use-account-labels";
import { apiJson } from "@/lib/api";
import { cardLimitInfo, formatClock, formatCountdown, isTrustedRetrySource, limitKindLabel,
  type ActiveUsageLimit } from "@/lib/usage-limit";
import { createServerResumePoller, limitTurnIdOf, listServerResumes, serverResumeCardModel, serverResumeRefusalText,
  updateServerResume, type ServerResume, type ServerResumeAnswer, type ServerResumePoller,
  type ServerResumeView } from "@/lib/chat-resume-server";
import type { ResumeKind } from "@/lib/usage-limit-resume";
import type { AttachmentMetadata } from "@/lib/attachment-state.mjs";
import { t } from "@amadeus/chat-core/i18n";

interface DockUser { text?: string; attachments?: AttachmentMetadata[]; input?: unknown }

interface ListedTurn { turn_id?: string; awaiting_approval?: { count?: number } }

/** How many times a fired resume's turn is asked to be recovered while its card is still up. */
const RECOVERY_TRIES = 3;
const RECOVERY_RETRY_MS = 3_000;

// The limit card of a chat on a server whose gateway owns automatic resume (VPS-2a). Everything it shows comes from
// the gateway's intent (GET /v1/chat/resumes), matched by the limit's turn id; its switches change that intent (PUT).
// It never makes an intent of the app's own and never sends anything by itself: the gateway sends the continue
// message, even with the app closed, and its turn comes into the transcript through recovery (onFired).
export function UsageLimitServerDock({ target, limit, brand, live, observedAt, canSend, onResume, onChangeModel,
  onFired }: {
  /** The server the chat lives on. */
  target: string;
  limit: ActiveUsageLimit<DockUser & { id: string; kind: string }>;
  brand?: string;
  live: boolean;
  observedAt: Date;
  canSend: boolean;
  onResume: (kind: ResumeKind, manual: true) => void;
  onChangeModel?: () => void;
  /** The gateway sent the resume: bring its turn into the transcript. */
  onFired: (turnId: string) => Promise<void> | void;
}) {
  const limitTurnId = limitTurnIdOf(limit);
  const [view, setView] = useState<ServerResumeView>({ loaded: false, resume: null, unreachable: false, busy: false,
    awaitingApproval: false });
  const [now, setNow] = useState(() => new Date());
  const pollerRef = useRef<ServerResumePoller | null>(null);

  useEffect(() => {
    const poller = createServerResumePoller({ limitTurnId, live, list: () => listServerResumes(target), onChange: setView });
    pollerRef.current = poller;
    poller.start();
    const onFocus = () => poller.focus();
    window.addEventListener("focus", onFocus);
    return () => { window.removeEventListener("focus", onFocus); poller.stop(); pollerRef.current = null; };
  }, [target, limitTurnId, live]);

  const resume = view.resume;
  // Countdown while armed.
  useEffect(() => {
    if (resume?.status !== "armed") return;
    const left = resume.fireAt - Date.now();
    const id = window.setInterval(() => setNow(new Date()), left < 120_000 ? 1000 : 15_000);
    return () => window.clearInterval(id);
  }, [resume?.status, resume?.fireAt]);

  // Fired: recover its turn (a few tries while the card is up), and ask whether it waits on an approval.
  const firedTurnId = resume?.status === "fired" ? resume.firedTurnId : undefined;
  useEffect(() => {
    if (!firedTurnId) return;
    let active = true;
    let tries = 0;
    let timer: number | undefined;
    const recover = async () => {
      tries += 1;
      try { await onFired(firedTurnId); } catch (error) { console.warn("Sunucunun devam turu alınamadı:", error); }
      if (active && tries < RECOVERY_TRIES) timer = window.setTimeout(() => { void recover(); }, RECOVERY_RETRY_MS);
    };
    void recover();
    void apiJson<ListedTurn[]>("gateway", "GET", "/v1/chat/turns", undefined, undefined, undefined, target).then((turns) => {
      const listed = (turns ?? []).find((turn) => turn.turn_id === firedTurnId);
      if (active) pollerRef.current?.setAwaitingApproval((listed?.awaiting_approval?.count ?? 0) > 0);
    }).catch(() => { /* Optional detail on the card. */ });
    return () => { active = false; if (timer !== undefined) window.clearTimeout(timer); };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [firedTurnId, target]);

  const answer = (result: ServerResumeAnswer) => {
    const poller = pollerRef.current;
    if (!poller) return;
    if (result.ok) { poller.setBusy(false); poller.apply(result.resume); return; }
    // Someone changed it since it was read: show it as it is now, without an error.
    if (result.code === "revision_mismatch") {
      poller.setBusy(false);
      if (result.resume) poller.apply(result.resume); else poller.refresh();
      return;
    }
    poller.setBusy(false, serverResumeRefusalText(result.code));
    if (result.resume) poller.apply(result.resume); else poller.refresh();
  };
  const change = (current: ServerResume, body: { enabled: boolean; unattended?: boolean }) => {
    pollerRef.current?.setBusy(true);
    void updateServerResume(target, current.limitTurnId, { ...body, revision: current.revision }).then(answer);
  };

  const base = cardLimitInfo(limit.item, { brand, live, observedAt });
  const serverReset = resume && Number.isFinite(resume.retryAt) ? new Date(resume.retryAt) : undefined;
  const resetsAt = serverReset ?? base?.resetsAt;
  const trusted = serverReset !== undefined || (!!base?.resetsAt && isTrustedRetrySource(base.source));
  const [accountLabel] = useAccountLabels(resume?.account ?? base?.account);
  const model = serverResumeCardModel(view, now.getTime(), { clock: formatClock, countdown: formatCountdown },
    { followUp: limit.followUp });
  const kind: ResumeKind = limit.partial ? "continue" : "resend";
  const retryPossible = canSend && (kind === "continue" || Boolean(limit.user?.text?.trim()));
  return <UsageLimitCard brand={resume?.brand ?? base?.brand ?? brand} account={accountLabel}
    kindLabel={base ? limitKindLabel(base) : undefined} resetsAt={resetsAt} resetEstimated={!!resetsAt && !trusted}
    hasFallback={base?.hasFallback} now={now}
    onRetry={retryPossible ? () => onResume(kind, true) : undefined}
    retryLabel={kind === "continue" ? t("Devam et") : t("Yeniden dene")}
    onResumeNow={model.resumeNow && retryPossible ? () => onResume(kind, true) : undefined}
    onChangeModel={onChangeModel}
    auto={model.auto && resume ? { enabled: model.auto.enabled, disabled: model.auto.disabled,
      onToggle: (on) => change(resume, { enabled: on }) } : undefined}
    unattended={model.permission && resume ? { granted: model.permission.granted, disabled: model.permission.disabled,
      onToggle: (granted) => change(resume, { enabled: true, unattended: granted }) } : undefined}
    note={model.note} warning={model.warning} />;
}
