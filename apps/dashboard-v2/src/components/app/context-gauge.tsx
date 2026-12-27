import { useId, useRef, useState } from "react";
import { ChevronRight } from "@/components/icons";
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover";
import { Spinner } from "@/components/ui/spinner";
import {
  contextBar, contextPanelRows, contextUsageOf, formatContextTokens,
  type ContextLevel, type ContextPanelRow, type ContextReport, type ContextTone,
} from "@/lib/context-usage";
import { t } from "@amadeus/chat-core/i18n";

const TONE: Record<ContextLevel, string> = { ok: "text-muted-foreground", warn: "text-warning", high: "text-error" };
// Theme tokens only: one accent (tint) for what the conversation itself holds, the reserve in warning,
// everything else as steps of the foreground. The steps are at least 12 points apart (and the bar puts a hairline
// between segments), so neighbours stay apart without a categorical palette.
const SEGMENT: Record<ContextTone, string> = {
  system: "bg-foreground/90", tools: "bg-foreground/75", mcp: "bg-foreground/60", agents: "bg-foreground/45",
  memory: "bg-foreground/[0.32]", skills: "bg-foreground/20", messages: "bg-tint", cached: "bg-foreground/60",
  input: "bg-tint", output: "bg-foreground/90", buffer: "bg-warning/60", free: "bg-foreground/[0.08]", other: "bg-foreground/[0.32]",
};
const RADIUS = 5.5;
const CIRCUMFERENCE = 2 * Math.PI * RADIUS;

export interface ContextCompactControl {
  // Why the button is disabled right now; null when it can be pressed.
  disabledReason: string | null;
  onCompact: () => void;
  // Where focus goes once the panel closes after a compaction: the trigger is replaced by the "compacting" status.
  returnFocus?: () => void;
}

// The composer's context indicator: a small ring and the percentage of the model's context the chat's newest
// report says is in use. It opens a panel with where that context went (when the gateway sent a breakdown) and
// the compact button. Renders nothing when the gateway did not report both numbers (see contextUsageOf); while
// the provider compacts, it says so instead.
export function ComposerContextIndicator({ report, compacting = false, compact }: {
  report: ContextReport | undefined;
  compacting?: boolean;
  compact?: ContextCompactControl;
}) {
  const [open, setOpen] = useState(false);
  const compactPressed = useRef(false);
  const usage = contextUsageOf(report);
  if (compacting) return <span role="status" data-context-compacting=""
    className="flex h-8 shrink-0 items-center gap-1.5 px-1.5 text-[12px] text-muted-foreground">
    <Spinner aria-hidden="true" role={undefined} aria-label={undefined} className="size-3.5" />{t("Sıkıştırılıyor…")}
  </span>;
  if (!usage) return null;
  const counts = `${formatContextTokens(usage.tokens)} / ${formatContextTokens(usage.window)} token`;
  const label = usage.level === "ok" ? t("Bağlam %{percent} dolu", { percent: usage.percent }) : t("Bağlam doluyor · %{percent}", { percent: usage.percent });
  return <Popover open={open} onOpenChange={setOpen}>
    <PopoverTrigger asChild>
      <button type="button" data-context-indicator="" aria-label={`${label} · ${counts}`} title={`${label} · ${counts}`}
        data-context-level={usage.level}
        className={`flex h-8 shrink-0 items-center gap-1.5 rounded-md px-1.5 text-[12px] tabular-nums outline-none hover:bg-surface focus-visible:ring-2 focus-visible:ring-ring ${TONE[usage.level]}`}>
        <svg aria-hidden="true" viewBox="0 0 14 14" className="size-3.5 -rotate-90">
          <circle cx="7" cy="7" r={RADIUS} fill="none" stroke="currentColor" strokeOpacity={0.25} strokeWidth={2} />
          <circle cx="7" cy="7" r={RADIUS} fill="none" stroke="currentColor" strokeWidth={2} strokeLinecap="round"
            strokeDasharray={`${(usage.percent / 100) * CIRCUMFERENCE} ${CIRCUMFERENCE}`} />
        </svg>
        {t("%{percent}", { percent: usage.percent })}
      </button>
    </PopoverTrigger>
    <PopoverContent align="end" aria-label={t("Bağlam")} data-context-panel=""
      onCloseAutoFocus={(event) => {
        if (!compactPressed.current) return;
        compactPressed.current = false;
        if (!compact?.returnFocus) return;
        event.preventDefault();
        compact.returnFocus();
      }}
      className="w-[min(340px,calc(100vw-2rem))] space-y-3 text-[12px]">
      <p className="font-medium text-foreground tabular-nums">{t("Bağlam %{percent} · {counts}", { percent: usage.percent, counts })}</p>
      <ContextBreakdownView report={report!} percent={usage.percent} tokens={usage.tokens} window={usage.window} />
      {compact && <CompactFooter compact={compact} onDone={() => { compactPressed.current = true; setOpen(false); }} />}
    </PopoverContent>
  </Popover>;
}

function ContextBreakdownView({ report, percent, tokens, window }: { report: ContextReport; percent: number; tokens: number; window: number }) {
  const breakdown = report.contextBreakdown;
  const rows = breakdown ? contextPanelRows(breakdown) : [];
  if (!breakdown || rows.length === 0) return <p className="text-muted-foreground">{t("Ayrıntı bir sonraki turdan sonra görünür")}</p>;
  // The rows keep the numbers as reported; only the bar is drawn to the real total (see contextBar).
  const bar = contextBar(rows, tokens, window);
  return <>
    <div>
      <div role="meter" aria-label={t("Bağlam dağılımı")} aria-valuemin={0} aria-valuemax={100} aria-valuenow={percent}
        className="flex h-2 w-full gap-px overflow-hidden rounded-sm bg-foreground/[0.08]">
        {bar.segments.map((segment) => <span key={segment.id} data-context-segment={segment.id}
          className={`h-full shrink-0 ${SEGMENT[segment.tone]}`} style={{ width: `${segment.percent}%` }} />)}
      </div>
      {bar.estimated && <p data-context-estimate="" className="mt-1 text-[12px] text-muted-foreground tabular-nums">
        {t("Dağılım tahminidir; gerçek toplam {contextTokens} token", { contextTokens: formatContextTokens(tokens) })}</p>}
    </div>
    <ul className="space-y-0.5">{rows.map((row) => <ContextRow key={row.id} row={row} />)}</ul>
    {breakdown.autocompactThreshold !== undefined && <p className="text-muted-foreground tabular-nums">
      {t("Otomatik sıkıştırma {autocompactThreshold} token'da başlar", { autocompactThreshold: formatContextTokens(breakdown.autocompactThreshold) })}</p>}
  </>;
}

function ContextRow({ row }: { row: ContextPanelRow }) {
  const line = <>
    <span aria-hidden="true" className={`size-2 shrink-0 rounded-[2px] ${SEGMENT[row.tone]}`} />
    <span className="min-w-0 flex-1 truncate text-left">{row.label}</span>
    <span className="shrink-0 tabular-nums text-muted-foreground">{formatContextTokens(row.tokens)}</span>
  </>;
  const rowClass = "flex w-full min-w-0 items-center gap-2 py-0.5";
  const deferred = row.deferred ? { "data-deferred": "", title: t("Gerektiğinde yüklenir; toplama dahil değil") } : {};
  if (row.children.length === 0) return <li data-context-row={row.id} {...deferred}
    className={`${rowClass} pl-5 ${row.deferred ? "opacity-50" : ""}`}>{line}</li>;
  return <li data-context-row={row.id} {...deferred} className={row.deferred ? "opacity-50" : undefined}>
    <Collapsible>
      <CollapsibleTrigger className={`group ${rowClass} rounded-sm outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring`}>
        <ChevronRight aria-hidden="true" className="size-3 shrink-0 text-muted-foreground transition-transform group-data-[state=open]:rotate-90" />
        {line}
      </CollapsibleTrigger>
      <CollapsibleContent>
        <ul className="pl-9">{row.children.map((child, index) => <li key={`${child.label}:${index}`}
          className="flex min-w-0 items-center gap-2 py-0.5 text-muted-foreground">
          <span className="min-w-0 flex-1 truncate">{child.label}</span>
          <span className="shrink-0 tabular-nums">{formatContextTokens(child.tokens)}</span>
        </li>)}</ul>
      </CollapsibleContent>
    </Collapsible>
  </li>;
}

function CompactFooter({ compact, onDone }: { compact: ContextCompactControl; onDone: () => void }) {
  const reasonId = useId();
  const disabled = compact.disabledReason !== null;
  return <div className="flex items-center justify-between gap-3 border-t border-panel-border pt-3">
    <p id={reasonId} className="min-w-0 text-muted-foreground">{compact.disabledReason ?? t("Geçmiş özetlenir, bağlam boşalır")}</p>
    <button type="button" data-context-compact="" disabled={disabled} aria-describedby={reasonId}
      onClick={() => { compact.onCompact(); onDone(); }}
      className="h-7 shrink-0 rounded-md border border-panel-border px-3 text-foreground outline-none hover:bg-surface focus-visible:ring-2 focus-visible:ring-ring disabled:opacity-40 disabled:hover:bg-transparent">
      {t("Sıkıştır")}
    </button>
  </div>;
}
