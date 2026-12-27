import {
  cardLimitInfo, formatClock, formatCountdown, formatUsageReset, isTrustedRetrySource, limitKindLabel,
  serverResumeCardModel, type ActiveUsageLimit,
} from '@amadeus/chat-core';
import { brandTitle } from '../application/chat-target.ts';
import type { ServerResumeCardState } from '../application/server-resume-card.ts';

// What the phone's limit card shows (VPS-3). The information is the desktop card's (usage-limit-card.tsx): the
// provider, the kind of limit, the account, when it resets and how that is known, whether another account exists.
// On a server that owns automatic resume the state line and the switch come from chat-core's card model (the same
// table the desktop draws); the phone differs in two places only: the unattended permission is never offered here
// (the desktop gives it), and a sent turn the gateway no longer lists is said to come in through the desktop app.

export const UNATTENDED_FROM_DESKTOP = 'Bu sohbet onaysız modda; kimse yokken devam izni masaüstü uygulamasından verilir.';
export const GONE_NOTE = 'Sunucu devam ettirdi; yanıt masaüstü uygulaması açılınca geçmişe düşer';
export const MANUAL_NOTE = 'Elle devam etmek yeni bir mesajdır; sunucudaki otomatik devam iptal olur.';

const SOURCE_TEXT: Readonly<Record<string, string>> = {
  provider: 'sağlayıcı bildirdi',
  usage_window: 'kullanım penceresinden',
  retry_after: 'sağlayıcının bekleme süresi',
  estimate: 'Amadeus tahmini',
};

export interface UsageLimitCardView {
  title: string;
  /** "5 saatlik oturum limiti · Hesap: claude-2" */
  meta: string | null;
  /** "Yenilenme: 2 saat sonra · 14:05 (sağlayıcı bildirdi)" */
  reset: string;
  fallback: string | null;
  note: string | null;
  warning: string | null;
  auto?: { enabled: boolean; disabled: boolean };
  retry?: { label: string; kind: 'continue' | 'resend' };
  manualNote: string | null;
}

export function usageLimitCardView(input: {
  limit: ActiveUsageLimit;
  brand?: string;
  live: boolean;
  observedAt: Date;
  now: number;
  /** The server owns automatic resume (its meta says chat.resume). */
  owns: boolean;
  server?: ServerResumeCardState;
  canSend: boolean;
}): UsageLimitCardView {
  const { limit, now } = input;
  const base = cardLimitInfo(limit.item, { brand: input.brand, live: input.live, observedAt: input.observedAt });
  const resume = input.owns ? input.server?.view.resume ?? null : null;
  const serverReset = resume && Number.isFinite(resume.retryAt) ? new Date(resume.retryAt) : undefined;
  const resetsAt = serverReset ?? base?.resetsAt;
  const source = serverReset ? resume!.retrySource : base?.source;
  const trusted = serverReset !== undefined || (!!base?.resetsAt && isTrustedRetrySource(base.source));
  const brand = resume?.brand ?? base?.brand ?? input.brand;
  const account = resume?.account ?? base?.account;
  const kind = base ? limitKindLabel(base) : undefined;
  const meta = [kind ? kind[0]!.toLocaleUpperCase('tr-TR') + kind.slice(1) : null, account ? `Hesap: ${account}` : null]
    .filter(Boolean).join(' · ') || null;
  const sourceText = source && Object.hasOwn(SOURCE_TEXT, source) ? ` (${SOURCE_TEXT[source]})` : '';
  const reset = resetsAt
    ? `${trusted ? 'Yenilenme' : 'Tahmini yenilenme'}: ${formatUsageReset(resetsAt, new Date(now))}${sourceText}`
    : 'Yenilenme zamanı bilinmiyor';
  const fallback = base?.hasFallback === true ? 'Bu sohbet bu hesaba bağlı; başka uygun hesap var.'
    : base?.hasFallback === false ? 'Bütün uygun hesaplar limitte.' : null;
  const retryKind = limit.partial ? 'continue' : 'resend';
  const retryPossible = input.canSend && (retryKind === 'continue' || Boolean(limit.user?.text?.trim()));
  const retryLabel = retryKind === 'continue' ? 'Devam et' : 'Yeniden dene';
  const card: UsageLimitCardView = {
    title: brand ? `${brandTitle(brand)} kullanım limiti doldu` : 'Kullanım limiti doldu',
    meta, reset, fallback, note: null, warning: null, manualNote: null,
    ...(retryPossible ? { retry: { label: retryLabel, kind: retryKind } } : {}),
  };
  // A server without the capability: information and a manual retry, nothing scheduled on the phone.
  if (!input.owns || !input.server) return card;
  const model = serverResumeCardModel(input.server.view, now, { clock: formatClock, countdown: formatCountdown },
    { followUp: limit.followUp });
  let note = model.note;
  if (resume?.status === 'fired' && input.server.recovery === 'gone') note = GONE_NOTE;
  return {
    ...card,
    note,
    // The unattended permission is the owner's (the gateway refuses it from a device): never a switch here.
    warning: model.permission || model.warning ? UNATTENDED_FROM_DESKTOP : null,
    ...(model.auto ? { auto: model.auto } : {}),
    ...(retryPossible && model.resumeNow ? { retry: { label: 'Şimdi devam et', kind: retryKind } } : {}),
    manualNote: retryPossible ? MANUAL_NOTE : null,
  };
}
