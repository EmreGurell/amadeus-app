import { useEffect, useState } from "react";
import { Check, Copy, ListChecks } from "@/components/icons";
import { SMALL_BUTTON } from "@/components/app/user-file-line";
import type { TranscriptItem } from "@/lib/transcript";
import { findingsOf, type Finding, type FindingSeverity } from "@amadeus/chat-core/findings";
import { t } from "@amadeus/chat-core/i18n";

const SEVERITY: Record<FindingSeverity, { label: string; className: string }> = {
  high: { label: t("Yüksek"), className: "text-error" },
  medium: { label: t("Orta"), className: "text-warning" },
  low: { label: t("Düşük"), className: "text-text-dim" },
};

const place = (finding: Finding) => finding.file && `${finding.file}${finding.line ? `:${finding.line}` : ""}`;

export function findingsText(findings: Finding[]): string {
  return findings.map((finding, index) => [`${index + 1}. [${SEVERITY[finding.severity].label}] ${finding.title}`,
    place(finding), finding.detail].filter(Boolean).join("\n   ")).join("\n");
}

// What a review found (H8.6, ReportFindings), under the answer and indented like a notice (user-notice-line.tsx). The
// numbers are the model's order: "2'yi düzelt" names one.
export function FindingsList({ item }: { item: TranscriptItem }) {
  const findings = findingsOf(item);
  const [copied, setCopied] = useState<"done" | "failed" | null>(null);
  useEffect(() => {
    if (!copied) return;
    const timer = window.setTimeout(() => setCopied(null), 2_000);
    return () => window.clearTimeout(timer);
  }, [copied]);
  if (findings.length === 0) return null;
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(findingsText(findings));
      setCopied("done");
    } catch {
      setCopied("failed");
    }
  };
  return <section data-findings="" aria-label={t("Bulgular")} className="ml-9 min-w-0 rounded-xl border border-white/10 bg-[var(--workspace-background)] text-[12px] leading-5">
    <div className="flex items-center gap-2 border-b border-panel-border px-3 py-1.5">
      <ListChecks aria-hidden="true" size={14} strokeWidth={1.75} className="shrink-0 text-text-dim" />
      <h3 className="min-w-0 flex-1 font-medium text-foreground">{t("{findingsLength} bulgu", { findingsLength: findings.length })}</h3>
      <button type="button" onClick={() => { void copy(); }} className={`flex items-center gap-1 ${SMALL_BUTTON}`}>
        {copied === "done" ? <Check aria-hidden="true" size={11} /> : <Copy aria-hidden="true" size={11} />}
        <span role="status">{copied === "done" ? t("Kopyalandı") : copied === "failed" ? t("Kopyalanamadı") : t("Kopyala")}</span>
      </button>
    </div>
    <ol className="divide-y divide-panel-border">
      {findings.map((finding, index) => <li key={index} className="flex min-w-0 gap-2.5 px-3 py-2">
        <span className="w-5 shrink-0 text-right text-text-dim tabular-nums">{index + 1}.</span>
        <div className="min-w-0 flex-1">
          <p className="wrap-anywhere text-foreground">
            <span className={`mr-1.5 text-[12px] font-medium ${SEVERITY[finding.severity].className}`}>{SEVERITY[finding.severity].label}</span>
            {finding.title}
          </p>
          {finding.detail && <p className="wrap-anywhere text-muted-foreground">{finding.detail}</p>}
          {finding.file && <p className="wrap-anywhere font-mono text-[12px] text-text-dim">{place(finding)}</p>}
        </div>
      </li>)}
    </ol>
  </section>;
}
