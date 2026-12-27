import { useEffect, useRef, useState } from "react";
import { UsageLimitCard } from "@/components/app/usage-limit-card";
import { useAccountLabels } from "@/hooks/use-account-labels";
import type { ChatAccountMove } from "@/hooks/use-chat-account-move";
import { UNLABELED_ACCOUNT, accountMoveErrorMessage } from "@/lib/chat-account-move";
import { useResumeIntents } from "@/hooks/use-usage-limit-resume";
import { cardLimitInfo, formatClock, formatCountdown, isTrustedRetrySource, limitKindLabel, readAutoResumeEnabled,
  type ActiveUsageLimit, type UsageLimitInfo } from "@/lib/usage-limit";
import { MIN_LEAD_MS, cancelResume, isOpen, resumeRefusal, scheduleResume, type ResumeIntent, type ResumeKind } from "@/lib/usage-limit-resume";
import type { AccountsUsage, ProviderUsageAccount } from "@/lib/provider-usage";
import type { AttachmentMetadata } from "@/lib/attachment-state.mjs";
import { t } from "@amadeus/chat-core/i18n";

interface DockUser { text?: string; attachments?: AttachmentMetadata[] }

export const FULL_AUTO_WARNING = t("Bu sohbet onaysız modda; devam eden tur araçları sormadan çalıştırır");

// One probe of the usage service per limit card and app run (the gateway limits refreshes too).
const probed = new Map<string, Promise<{ resetsAt: Date; window: string } | null>>();

/** The measurement is from after the limit error: its own time when it has one (quota_updated_at), else the
 *  response must say it is not the stale cache. Neither: not trusted. */
function measuredAfter(account: ProviderUsageAccount, errorAt: Date): boolean {
  if (account.stale === true) return false;
  const measured = account.quota_updated_at ? Date.parse(account.quota_updated_at) : NaN;
  if (account.quota_updated_at != null) return Number.isFinite(measured) && measured >= errorAt.getTime();
  return account.stale === false;
}

/** The full usage window of the limited account, from GET /v1/accounts/usage?refresh=true. Used as a reset time
 *  (usage_window) only when all of these hold: the window is full (≥ 100 %), it resets beyond the "too close"
 *  threshold, the data was measured after the limit error (errorAt), it is the error's window kind when that is
 *  known (else the account's full window that resets last), and it is the error's account when it names one. */
export function fullWindowReset(usage: AccountsUsage, info: Pick<UsageLimitInfo, "account" | "brand" | "limitWindow">,
  now: Date, errorAt: Date): { resetsAt: Date; window: string } | null {
  const accounts = info.account ? usage.accounts.filter((account) => account.id === info.account)
    : usage.accounts.filter((account) => account.brand === info.brand);
  // Without the account, a brand with several accounts cannot tell whose window is full.
  if (accounts.length !== 1) return null;
  const account = accounts[0]!;
  if (info.brand && account.brand !== info.brand) return null;
  if (!measuredAfter(account, errorAt)) return null;
  const windows = (account.windows ?? []).filter((window) => {
    const at = window.resets_at ? Date.parse(window.resets_at) : NaN;
    if (!Number.isFinite(at) || at - now.getTime() < MIN_LEAD_MS) return false;
    if ((window.percent_used ?? 0) < 100) return false;
    return !info.limitWindow || window.kind === info.limitWindow;
  });
  if (windows.length === 0) return null;
  // The limit lifts when the last full window resets.
  const last = windows.reduce((a, b) => (Date.parse(a.resets_at!) >= Date.parse(b.resets_at!) ? a : b));
  return { resetsAt: new Date(last.resets_at!), window: last.kind };
}

function intentNote(intent: ResumeIntent, now: Date): string | null {
  switch (intent.status) {
    case "scheduled": {
      const left = intent.fireAt - now.getTime();
      return t("{clock}'de otomatik devam edecek{part}", { clock: formatClock(new Date(intent.fireAt)), part: left > 0 ? t(" · {countdown} kaldı", { countdown: formatCountdown(left) }) : "" });
    }
    case "due": return t("Otomatik devam bekleniyor");
    case "fired": return t("Otomatik devam gönderildi");
    case "cancelled": return t("Otomatik devam iptal edildi");
    case "failed": return t("Otomatik devam gönderilemedi: {reason}", { reason: intent.reason ?? t("bilinmeyen neden") });
    case "stale": return t("Limit sıfırlandı. Şimdi devam et?");
  }
}

// The limit card's brain: reads the limit, keeps the card's resume intent (lib/usage-limit-resume) and shows its
// state. It never sends on its own; the chat screen sends due intents (it owns the checks and the send path).
export function UsageLimitDock({ chatKey, limit, brand, live, observedAt, fullAuto = false, canSend, onResume,
  onChangeModel, probeUsage, autoStart = true, accountMove }: {
  /** The chat's resume key; null for a chat that is not saved yet (no automatic resume then). */
  chatKey: string | null;
  limit: ActiveUsageLimit<DockUser & { id: string; kind: string }>;
  brand?: string;
  /** The limit error arrived live in this app run (not read from saved history). */
  live: boolean;
  /** When the error was seen; wall-clock reset times ("resets 1am") are resolved against this. */
  observedAt: Date;
  /** The chat runs in the approval-free mode. */
  fullAuto?: boolean;
  canSend: boolean;
  /** Retry / continue now, by hand. */
  onResume: (kind: ResumeKind, manual: true) => void;
  onChangeModel?: () => void;
  /** Reads the usage service; absent for chats on another server. */
  probeUsage?: () => Promise<AccountsUsage>;
  /** Moves the chat to another account with its history (H8.5b); absent when the chat cannot (remote, not Claude, not saved). */
  accountMove?: ChatAccountMove;
  /** False: the card never starts an intent by itself (its limit was a server's to resume, VPS-2a). */
  autoStart?: boolean;
}) {
  const intents = useResumeIntents();
  const intent = chatKey ? intents.find((entry) => entry.chatKey === chatKey && entry.limitId === limit.id) : undefined;
  const [now, setNow] = useState(() => new Date());
  const base = cardLimitInfo(limit.item, { brand, live, observedAt });
  const [probe, setProbe] = useState<{ resetsAt: Date; window: string } | null>(null);
  const trustedBase = !!base?.resetsAt && isTrustedRetrySource(base.source);
  const info: UsageLimitInfo | null = base && !trustedBase && probe
    ? { ...base, resetsAt: probe.resetsAt, source: "usage_window", limitWindow: base.limitWindow ?? probe.window } : base;
  const resetsAt = info?.resetsAt;
  // The account by its display label only; an id the account list does not hold is not shown (brand only).
  const [accountLabel] = useAccountLabels(info?.account);
  const trusted = !!resetsAt && isTrustedRetrySource(info?.source);
  const kind: ResumeKind = limit.partial ? "continue" : "resend";
  const hasMessage = Boolean(limit.user?.text?.trim());
  const canAuto = chatKey !== null && trusted && (kind === "continue" || hasMessage);

  // Saat bilinmiyorsa (ya da tahminse) kullanım servisini bir kez yokla: dolu pencerenin resets_at'i kesin saattir.
  useEffect(() => {
    if (trustedBase || !base || !probeUsage) return;
    let active = true;
    let pending = probed.get(limit.id);
    if (!pending) {
      pending = probeUsage().then((usage) => fullWindowReset(usage, base, new Date(), observedAt)).catch(() => null);
      probed.set(limit.id, pending);
    }
    void pending.then((found) => { if (active && found) setProbe(found); });
    return () => { active = false; };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [limit.id, trustedBase]);

  // The card's own intent: the general preference only decides whether it starts on. A card for a turn that was
  // itself an automatic resume starts off, and a limit read from history never starts one by itself.
  useEffect(() => {
    if (!autoStart || !chatKey || intent || !canAuto || !live || limit.followUp || !readAutoResumeEnabled() || !resetsAt) return;
    scheduleResume({ chatKey, limitId: limit.id, resetsAt: resetsAt.getTime(), source: info!.source!, kind,
      ...(info?.account ? { account: info.account } : {}), ...(info?.brand ? { brand: info.brand } : {}) });
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [chatKey, limit.id, canAuto, live, Boolean(intent), resetsAt?.getTime(), autoStart]);

  // Countdown tick while scheduled.
  useEffect(() => {
    if (intent?.status !== "scheduled") return;
    const left = intent.fireAt - Date.now();
    const id = window.setInterval(() => setNow(new Date()), left < 120_000 ? 1000 : 15_000);
    return () => window.clearInterval(id);
  }, [intent?.status, intent?.fireAt]);

  const refusal = resetsAt ? resumeRefusal(resetsAt.getTime(), now.getTime()) : null;
  const cancelThisIntent = () => {
    if (!chatKey) return;
    cancelResume(chatKey, limit.id, Date.now(), resetsAt && info?.source ? { resetsAt: resetsAt.getTime(), source: info.source, kind,
      ...(info.account ? { account: info.account } : {}), ...(info.brand ? { brand: info.brand } : {}) } : undefined);
  };
  const toggle = (on: boolean) => {
    if (!chatKey) return;
    if (!on) {
      cancelThisIntent();
      return;
    }
    if (!resetsAt || !info?.source) return;
    scheduleResume({ chatKey, limitId: limit.id, resetsAt: resetsAt.getTime(), source: info.source, kind,
      ...(info.account ? { account: info.account } : {}), ...(info.brand ? { brand: info.brand } : {}) });
  };

  let note: string | null = null;
  if (intent && (intent.status !== "cancelled" || canAuto)) note = intentNote(intent, now);
  else if (!chatKey) note = t("Sohbet kaydedilmeden otomatik devam kurulamaz");
  else if (!resetsAt) note = t("Sıfırlanma saati bilinmiyor, elle yeniden dene");
  else if (!trusted) note = t("Sıfırlanma saati tahmini; otomatik devam yalnız kesin saatte çalışır, elle yeniden dene");
  else if (kind === "resend" && !hasMessage) note = t("Gönderilemeyen mesaj yazı alanında duruyor; otomatik devam kapalı");
  else if (refusal) note = refusal;
  else if (limit.followUp) note = t("Otomatik devam yine limite takıldı; bu kartta otomatik devam kapalı geldi");
  if (canAuto && kind === "continue" && intent && isOpen(intent)) {
    note = t("{note} · Yarım tur, aynı mesaj yeniden gönderilmeden kısa bir devam mesajıyla sürdürülecek", { note });
  }

  const switchShown = canAuto && intent?.status !== "fired" && (!refusal || (intent !== undefined && isOpen(intent)));
  const stale = intent?.status === "stale";
  const retryPossible = canSend && (kind === "continue" || hasMessage);

  // Moving the chat to another account (H8.5b): offered when another account is known to be usable and the chat
  // could be sent again right after. The targets are asked once when the card shows.
  const moveOffered = Boolean(accountMove) && info?.hasFallback !== false && retryPossible;
  const [moveTargets, setMoveTargets] = useState<string[]>([]);
  const [moving, setMoving] = useState(false);
  const [moveError, setMoveError] = useState<string | null>(null);
  const movingRef = useRef(false);
  const mounted = useRef(true);
  useEffect(() => { mounted.current = true; return () => { mounted.current = false; }; }, []);
  // The latest one: the move changes the chat's row, and a callback from before it would send with the old state.
  const onResumeRef = useRef(onResume);
  onResumeRef.current = onResume;
  useEffect(() => {
    if (!moveOffered || !accountMove) { setMoveTargets([]); return; }
    let active = true;
    accountMove.loadTargets().then((ids) => { if (active) setMoveTargets(ids); }, () => { if (active) setMoveTargets([]); });
    return () => { active = false; };
  }, [moveOffered, accountMove, limit.id]);
  const targetLabels = useAccountLabels(...moveTargets);
  const chooseAccount = async (accountId: string) => {
    if (!accountMove || movingRef.current) return;
    movingRef.current = true;
    setMoving(true);
    setMoveError(null);
    // Off before the first wait: an automatic resume that came due during the move would send the message twice.
    const autoWasOn = intent !== undefined && isOpen(intent);
    cancelThisIntent();
    try {
      await accountMove.move(accountId);
    } catch (error) {
      // The chat stays on its account and the card as it was.
      movingRef.current = false;
      if (autoWasOn) toggle(true);
      if (mounted.current) { setMoving(false); setMoveError(accountMoveErrorMessage(error)); }
      return;
    }
    movingRef.current = false;
    // The person went to another chat meanwhile: the move stands, but nothing is sent from here.
    if (!mounted.current) return;
    setMoving(false);
    onResumeRef.current(kind, true);
  };
  const accountMoveView = moveOffered && moveTargets.length > 0 ? {
    options: moveTargets.map((id, index) => ({ id, label: targetLabels[index] ?? UNLABELED_ACCOUNT })),
    busy: moving, error: moveError, onChoose: (id: string) => { void chooseAccount(id); },
  } : moveError ? { options: [], busy: false, error: moveError, onChoose: () => undefined } : undefined;
  return <UsageLimitCard brand={info?.brand ?? brand} account={accountLabel} kindLabel={info ? limitKindLabel(info) : undefined}
    resetsAt={resetsAt} resetEstimated={!!resetsAt && !trusted} hasFallback={info?.hasFallback} now={now}
    onRetry={retryPossible ? () => onResume(kind, true) : undefined}
    retryLabel={kind === "continue" ? t("Devam et") : t("Yeniden dene")}
    onResumeNow={stale && retryPossible ? () => onResume(kind, true) : undefined}
    onChangeModel={onChangeModel}
    accountMove={accountMoveView}
    auto={switchShown ? { enabled: intent !== undefined && isOpen(intent), onToggle: toggle } : undefined}
    note={note}
    warning={fullAuto && (switchShown || stale) ? FULL_AUTO_WARNING : null} />;
}
