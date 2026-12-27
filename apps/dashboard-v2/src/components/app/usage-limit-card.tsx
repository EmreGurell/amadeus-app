import { useState } from "react";
import { ArrowRightLeft, Clock, Play, RotateCcw, Shuffle } from "@/components/icons";
import { Button } from "@/components/ui/button";
import { Switch } from "@/components/ui/switch";
import { SidebarChatBrand } from "@/components/app/sidebar-chat-brand";
import { formatUsageReset, usageLimitTitle } from "@/lib/usage-limit";
import { locale, t } from "@amadeus/chat-core/i18n";

export interface UsageLimitAutoResume {
  /** The card's own intent is on. */
  enabled: boolean;
  onToggle: (enabled: boolean) => void;
  /** Shown but not switchable now (a change on its way, the server out of reach). */
  disabled?: boolean;
}

/** A server's approval-free chat: whether its gateway may resume it with nobody there (VPS-2a). */
export interface UsageLimitUnattended {
  granted: boolean;
  onToggle: (granted: boolean) => void;
  disabled?: boolean;
}

/** Moving the chat, with its history, to another account of the brand (H8.5b). Offered by the dock only when it can run. */
export interface UsageLimitAccountMove {
  /** The accounts it may move to, by display label (never an id). */
  options: { id: string; label: string }[];
  busy: boolean;
  /** Plain Turkish reason the last move failed. */
  error?: string | null;
  onChoose: (accountId: string) => void;
}

export const ACCOUNT_MOVE_NOTE = t("Sohbet geçmişiyle birlikte seçtiğin hesaba geçer.");

// Sits directly above the composer (same width) when the last turn failed on a provider usage limit. Neutral
// surface colours only. Offers actions that exist: retry / continue now, open the model picker, and the card's own
// auto-resume switch (only when the reset time is one it can trust).
export function UsageLimitCard({ brand, account, kindLabel, resetsAt, resetEstimated = false, hasFallback, onRetry,
  retryLabel = t("Yeniden dene"), onResumeNow, onChangeModel, accountMove, auto, unattended, note, warning, now = new Date() }: {
  brand?: string;
  /** The account's display label ("Claude hesabı 2"); never its raw id. */
  account?: string;
  /** Plain-language kind of limit ("5 saatlik oturum limiti", "haftalık limit", "kota"). */
  kindLabel?: string;
  resetsAt?: Date;
  /** The reset time is Amadeus's own estimate, not the provider's. */
  resetEstimated?: boolean;
  /** Another account this chat could use exists (true) / none (false); unknown when undefined. */
  hasFallback?: boolean;
  onRetry?: () => void;
  retryLabel?: string;
  /** A woken-late intent asks before it sends ("Limit sıfırlandı. Şimdi devam et?"). */
  onResumeNow?: () => void;
  onChangeModel?: () => void;
  accountMove?: UsageLimitAccountMove;
  auto?: UsageLimitAutoResume;
  unattended?: UsageLimitUnattended;
  /** Auto-resume state line ("15:00'de otomatik devam edecek", "iptal edildi", "gönderilemedi: ..."). */
  note?: string | null;
  /** Said once, plainly, when the resumed turn would run tools without asking. */
  warning?: string | null;
  now?: Date;
}) {
  const meta = [kindLabel ? kindLabel[0]!.toLocaleUpperCase(locale()) + kindLabel.slice(1) : null,
    account ? t("Hesap: {account}", { account }) : null].filter(Boolean).join(" · ");
  const [menuOpen, setMenuOpen] = useState(false);
  const moveOptions = accountMove && accountMove.options.length > 0 ? accountMove.options : null;
  const fallback = moveOptions ? ACCOUNT_MOVE_NOTE : hasFallback === true ? t("Bu sohbet bu hesaba bağlı; başka uygun hesap var.")
    : hasFallback === false ? t("Bütün uygun hesaplar limitte.") : null;
  return <section role="status" aria-live="polite" data-usage-limit={brand ?? "unknown"}
    className="mb-2 w-full min-w-0 rounded-xl border border-border bg-surface-raised p-3 text-[13px]">
    <div className="flex min-w-0 items-start gap-3">
      {brand ? <SidebarChatBrand brand={brand} size={32} />
        : <span className="flex size-8 shrink-0 items-center justify-center rounded-full border border-border bg-surface text-muted-foreground">
          <Clock aria-hidden="true" size={15} />
        </span>}
      <div className="min-w-0 flex-1 space-y-0.5">
        <p className="font-medium text-foreground">{usageLimitTitle(brand)}</p>
        {meta && <p data-usage-limit-meta="" className="text-[12px] text-muted-foreground">{meta}</p>}
        <p className="text-[12px] text-muted-foreground">
          {resetsAt
            ? <>{resetEstimated ? t("Tahmini yenilenme") : t("Yenilenme")}: <time dateTime={resetsAt.toISOString()}>{formatUsageReset(resetsAt, now)}</time></>
            : t("Yenilenme zamanı bilinmiyor")}
        </p>
        {fallback && <p data-usage-limit-fallback="" className="text-[12px] text-muted-foreground">{fallback}</p>}
        {note && <p data-auto-resume-note="" className="text-[12px] text-text-dim">{note}</p>}
        {warning && <p data-auto-resume-mode="" className="text-[12px] text-muted-foreground">{warning}</p>}
        {unattended && <label className="flex cursor-pointer items-center gap-2 pt-1 text-[12px] text-muted-foreground">
          <Switch aria-label={t("Kimse yokken devam etmesine izin ver")} checked={unattended.granted}
            disabled={unattended.disabled} onCheckedChange={unattended.onToggle} />
          <span>{t("Kimse yokken devam etmesine izin ver")}</span>
        </label>}
      </div>
      {auto && <label className="flex shrink-0 cursor-pointer items-center gap-2 text-[12px] text-muted-foreground">
        <span className="hidden sm:inline">{t("Limit yenilenince otomatik devam et")}</span>
        <Switch aria-label={t("Limit yenilenince otomatik devam et")} checked={auto.enabled} disabled={auto.disabled}
          onCheckedChange={auto.onToggle} />
      </label>}
    </div>
    {(onRetry || onChangeModel || onResumeNow || moveOptions) && <div className="mt-2.5 flex flex-wrap items-center gap-2 pl-11">
      {onResumeNow && <Button type="button" size="sm" variant="secondary" onClick={onResumeNow}
        className="motion-reduce:transition-none"><Play aria-hidden="true" size={13} />{t("Şimdi devam et")}</Button>}
      {onRetry && !onResumeNow && <Button type="button" size="sm" variant="secondary" onClick={onRetry}
        className="motion-reduce:transition-none"><RotateCcw aria-hidden="true" size={13} />{retryLabel}</Button>}
      {moveOptions && accountMove && (moveOptions.length === 1
        ? <Button type="button" size="sm" variant="secondary" disabled={accountMove.busy} data-account-move=""
          onClick={() => accountMove.onChoose(moveOptions[0]!.id)} className="motion-reduce:transition-none">
          <ArrowRightLeft aria-hidden="true" size={13} />{accountMove.busy ? t("Hesap değiştiriliyor…") : t("{label} ile devam et", { label: moveOptions[0]!.label })}
        </Button>
        : <div className="relative">
          <Button type="button" size="sm" variant="secondary" disabled={accountMove.busy} data-account-move=""
            aria-haspopup="menu" aria-expanded={menuOpen} onClick={() => setMenuOpen((open) => !open)}
            className="motion-reduce:transition-none">
            <ArrowRightLeft aria-hidden="true" size={13} />{accountMove.busy ? t("Hesap değiştiriliyor…") : t("Başka hesapla devam et")}
          </Button>
          {menuOpen && !accountMove.busy && <div role="menu" data-account-move-menu=""
            className="absolute bottom-full left-0 z-10 mb-1 min-w-44 rounded-lg border border-border bg-surface-raised p-1 shadow-md">
            {moveOptions.map((option) => <button key={option.id} type="button" role="menuitem"
              onClick={() => { setMenuOpen(false); accountMove.onChoose(option.id); }}
              className="block w-full rounded-sm px-2.5 py-1.5 text-left text-[13px] text-foreground hover:bg-surface">
              {option.label}
            </button>)}
          </div>}
        </div>)}
      {onChangeModel && <Button type="button" size="sm" variant="ghost" onClick={onChangeModel}
        className="motion-reduce:transition-none"><Shuffle aria-hidden="true" size={13} />{t("Modeli değiştir")}</Button>}
    </div>}
    {accountMove?.error && <p role="alert" data-account-move-error="" className="mt-2 pl-11 text-[12px] text-destructive">{accountMove.error}</p>}
  </section>;
}
