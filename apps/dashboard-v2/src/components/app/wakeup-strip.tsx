import { AlarmClock, Bot, X } from "@/components/icons";
import type { ChatWakeupControls } from "@/hooks/use-chat-wakeup";
import { wakeupReasonLine, wakeupWhenText } from "@/lib/chat-wakeup";
import { t } from "@amadeus/chat-core/i18n";

// The chat's pending wakeup (H7.2e): a thin strip above the composer, with the other strips of the composer dock (queue,
// goal). The reason is the model's own text: plain text on one line, never markup or a link.
export function WakeupStrip({ wakeup: controls }: { wakeup: ChatWakeupControls }) {
  const { wakeup, visible, busy, error, subagent, workflow } = controls;
  if (!(visible && wakeup) && !subagent && !workflow && !error) return null;
  return <div role="status" data-wakeup-strip=""
    className="mb-2 flex min-w-0 flex-col gap-1 rounded-[3px] border border-panel-border bg-surface-raised px-2 py-1 text-[12px]">
    {visible && wakeup && <div className="flex min-w-0 items-center gap-2">
      <AlarmClock aria-hidden="true" size={13} className="shrink-0 text-muted-foreground" />
      <span className="min-w-0 flex-1 truncate text-foreground">
        {t("Uyandırma kuruldu: ")}{wakeupWhenText(wakeup.wakeAt)}{" · "}<span data-wakeup-reason="">{wakeupReasonLine(wakeup.reason)}</span>
      </span>
      <button type="button" aria-label={t("Uyandırmayı iptal et")} disabled={busy} onClick={() => { void controls.cancel(); }}
        className={CANCEL_CLASS}><X aria-hidden="true" size={12} />{t("İptal")}</button>
    </div>}
    {subagent && <div data-subagent-wake="" className="flex min-w-0 items-center gap-2">
      <Bot aria-hidden="true" size={13} className="shrink-0 text-muted-foreground" />
      <span className="min-w-0 flex-1 truncate text-foreground">{t("Yardımcı bot sonucu bekleniyor: sohbet boşalınca devam edecek")}</span>
      <button type="button" aria-label={t("Yardımcı bot sonucu uyandırmasını iptal et")} disabled={busy} onClick={() => { void controls.cancelSubagent(); }}
        className={CANCEL_CLASS}><X aria-hidden="true" size={12} />{t("İptal")}</button>
    </div>}
    {workflow && <div data-background-workflow="" className="flex min-w-0 items-center gap-2">
      <Bot aria-hidden="true" size={13} className="shrink-0 text-muted-foreground" />
      <span className="min-w-0 flex-1 truncate text-foreground">{t("Arka planda sürüyor: ")}{wakeupReasonLine(workflow.title)}</span>
      <button type="button" aria-label={t("Arka plandaki iş akışını durdur")} disabled={busy} onClick={() => { void controls.stopWorkflow(); }}
        className={CANCEL_CLASS}><X aria-hidden="true" size={12} />{t("Durdur")}</button>
    </div>}
    {error && <span data-wakeup-error="" className="min-w-0 truncate text-error">{error}</span>}
  </div>;
}

const CANCEL_CLASS = "inline-flex h-6 shrink-0 items-center gap-1 rounded-[3px] px-1.5 text-[12px] text-muted-foreground transition-colors hover:bg-muted hover:text-foreground focus-visible:outline-none focus-visible:ring-1 focus-visible:ring-ring disabled:pointer-events-none disabled:opacity-50";
