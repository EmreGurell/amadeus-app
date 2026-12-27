"use client";

import { useState, type ReactNode } from "react";
import { AnswerField } from "./answer-field";
import { Button, type ButtonVariant } from "./button";
import { t as tr } from "@amadeus/chat-core/i18n";

/* ─────────────────────────────────────────────────────────
 * RECOMMENDATION CARD
 * The card holds its shape. Pressing "Alternatives" opens a
 * new drawer listing the other options; picking one promotes
 * it to the recommendation. The primary action confirms.
 *
 * Amadeus: options come from props; the primary action calls
 * `onAccept`; the confidence meter is drawn only when an option
 * carries a signal; the drawer can also take free text and close
 * without answering. See README.md for every deviation.
 * ───────────────────────────────────────────────────────── */

export type RecommendationOption = {
  key: string;
  body: ReactNode;
  short: string;
  /** Confidence 0-3; the meter is drawn only when it is given. */
  signal?: number;
  tone?: string;
  /** Footer text beside the meter ("Önerilen"). */
  label?: string;
  /** The primary action's text for this option (default: labels.accept). */
  cta?: string;
  ctaVariant?: ButtonVariant;
};

/** What the primary action accepted: an option, or the drawer's free text. */
export type RecommendationChoice = { key: string } | { custom: string };

export type RecommendationLabels = {
  alternatives: string;
  otherOptions: string;
  accept: string;
  sending: string;
  customPlaceholder: string;
  customAria: string;
  customSend: string;
  dismiss: string;
};

const DEFAULT_LABELS: RecommendationLabels = {
  alternatives: tr("Alternatifler"),
  otherOptions: tr("Diğer seçenekler"),
  accept: tr("Kabul et"),
  sending: tr("Gönderiliyor…"),
  customPlaceholder: tr("Diğer…"),
  customAria: tr("Kendi cevabın"),
  customSend: tr("Gönder"),
  dismiss: tr("Yanıtlamadan kapat"),
};

function Meter({ signal, tone }: { signal: number; tone: string }) {
  return (
    <span aria-hidden className="flex items-end gap-0.5">
      {[0, 1, 2].map((bar) => (
        <span
          key={bar}
          className="w-1 rounded-full transition-colors duration-300"
          style={{ height: 10, background: bar < signal ? tone : "var(--line-strong)" }}
        />
      ))}
    </span>
  );
}

const CUSTOM = -1;

export default function RecommendationCard({
  title,
  header,
  options,
  labels,
  onAccept,
  onDismiss,
  allowCustom = false,
  customMaxLength,
  busy = false,
  error,
  className,
}: {
  /** The question the recommendation answers. */
  title: ReactNode;
  /** A short chip above the title. */
  header?: string;
  options: RecommendationOption[];
  labels?: Partial<RecommendationLabels>;
  onAccept?: (choice: RecommendationChoice) => void;
  /** Close without answering, from the drawer. */
  onDismiss?: () => void;
  /** A free-text row in the drawer. */
  allowCustom?: boolean;
  customMaxLength?: number;
  /** An accept or close is on its way: every control waits. */
  busy?: boolean;
  error?: string | null;
  className?: string;
}) {
  const t = { ...DEFAULT_LABELS, ...labels };
  const [selected, setSelected] = useState(0);
  const [open, setOpen] = useState(false);
  const [custom, setCustom] = useState("");

  const customActive = selected === CUSTOM;
  const active = customActive ? undefined : options[selected];
  const others = options.map((o, i) => ({ o, i })).filter(({ i }) => i !== selected);
  const canAccept = !busy && (customActive ? Boolean(custom.trim()) : Boolean(active));

  const accept = () => {
    if (!canAccept) return;
    onAccept?.(customActive ? { custom: custom.trim() } : { key: active!.key });
  };

  return (
    <div
      className={`w-full overflow-hidden rounded-card bg-surface shadow-card ${className ?? "max-w-95"}`}
      onKeyDown={(event) => {
        if (event.key === "Escape" && open) {
          event.preventDefault();
          setOpen(false);
        }
      }}
    >
      <div className="primitive-card-pad">
        {header && (
          <span className="mb-1.5 inline-flex h-5 max-w-full items-center truncate rounded-chip bg-field px-1.5 text-[12px] font-medium text-ink-3 shadow-hairline">
            {header}
          </span>
        )}
        <span className="block text-[14px] font-medium text-ink wrap-anywhere">
          {title}
        </span>
        <div
          key={customActive ? "custom" : active?.key}
          data-recommendation-body=""
          aria-live="polite"
          className="mt-1.5 min-h-12 text-[13px] leading-relaxed text-ink-2 wrap-anywhere"
          style={{ animation: "fade-in 180ms ease-out both" }}
        >
          {customActive ? <span className="font-medium text-ink">{custom.trim() || t.customPlaceholder}</span> : active?.body}
        </div>
        {error && <p role="alert" className="mt-2 text-[12px] leading-4 text-red">{error}</p>}
      </div>

      {/* alternatives drawer — a distinctly new section of the card */}
      <div
        className="grid transition-[grid-template-rows,opacity] duration-300"
        style={{
          gridTemplateRows: open ? "1fr" : "0fr",
          opacity: open ? 1 : 0,
          transitionTimingFunction: "cubic-bezier(0.16, 1, 0.3, 1)",
        }}
        inert={!open}
      >
        <div className="overflow-hidden">
          <div className="border-t border-line bg-surface px-2 py-2" data-recommendation-drawer="">
            {others.length > 0 && (
              <p className="px-1.5 pb-1 text-[12px] font-medium text-ink-3">
                {t.otherOptions}
              </p>
            )}
            {others.map(({ o, i }) => (
              <button
                key={o.key}
                type="button"
                disabled={busy}
                onClick={() => setSelected(i)}
                className="flex w-full items-center gap-2.5 rounded-control px-1.5 py-1.5
                  text-left transition-colors duration-100 hover:bg-hover"
              >
                {o.signal !== undefined && <Meter signal={o.signal} tone={o.tone ?? "var(--ink-3)"} />}
                <span className="min-w-0 flex-1 truncate text-[13px] text-ink" title={o.short}>{o.short}</span>
                {o.label && <span className="shrink-0 text-[12px] text-ink-3">{o.label}</span>}
              </button>
            ))}
            {allowCustom && (
              <label className="flex w-full items-center gap-2.5 rounded-control px-1.5 py-1.5 transition-colors duration-100 hover:bg-hover">
                <AnswerField
                  value={custom}
                  disabled={busy}
                  maxLength={customMaxLength}
                  onChange={(event) => {
                    setCustom(event.target.value);
                    setSelected(event.target.value.trim() ? CUSTOM : (current) => current === CUSTOM ? 0 : current);
                  }}
                  onFocus={() => { if (custom.trim()) setSelected(CUSTOM); }}
                  onSubmit={accept}
                  placeholder={t.customPlaceholder}
                  aria-label={t.customAria}
                  className="min-w-0 flex-1 bg-transparent text-[13px] text-ink outline-none placeholder:text-ink-3"
                />
              </label>
            )}
            {onDismiss && (
              <button
                type="button"
                disabled={busy}
                onClick={onDismiss}
                className="flex w-full items-center rounded-control px-1.5 py-1.5 text-left text-[13px] text-ink-3 transition-colors duration-100 hover:bg-hover hover:text-ink"
              >
                {t.dismiss}
              </button>
            )}
          </div>
        </div>
      </div>

      <div className="primitive-card-footer flex items-center justify-between gap-3 bg-surface">
        <span className="flex min-w-0 items-center gap-2">
          {active?.signal !== undefined && <Meter signal={active.signal} tone={active.tone ?? "var(--ink-3)"} />}
          {active?.label && <span className="truncate text-[13px] font-medium text-ink-2">{active.label}</span>}
        </span>

        <span className="-mr-0.5 flex shrink-0 items-center gap-2">
          <Button
            variant="secondary"
            size="sm"
            aria-expanded={open}
            disabled={busy}
            onClick={() => setOpen((current) => !current)}
            className="px-2.5 text-[13px]"
          >
            {t.alternatives}
          </Button>
          <Button
            variant={active?.ctaVariant ?? "accent"}
            size="sm"
            disabled={!canAccept}
            onClick={accept}
            className="text-[13px]"
          >
            {busy ? t.sending : customActive ? t.customSend : active?.cta ?? t.accept}
          </Button>
        </span>
      </div>
    </div>
  );
}
