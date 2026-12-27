"use client";

import { useEffect, useState, type ReactNode } from "react";
import { locale, t } from "@amadeus/chat-core/i18n";

/* ─────────────────────────────────────────────────────────
 * CONTEXT CARDS
 * Retrieved chunks enter once, then remain available.
 *
 * Amadeus: the chunks are the ones a turn's knowledge tools
 * returned; the count is theirs and a source chip is a button
 * only when there is somewhere to open it.
 * ───────────────────────────────────────────────────────── */

export type ContextChunk = {
  /** stable key */
  id: string;
  title: string;
  /** length of the whole chunk in characters */
  chars: number;
  /** the chunk text as shown (already cut by the host) */
  body: string;
  /** the chip label */
  source: string;
  /** the type badge in the chip (PDF, MD, URL…) */
  badge?: string;
  /** drawn in the badge instead of the letters when the type is unknown (a 9px icon) */
  icon?: ReactNode;
  /** badge color class */
  tone: string;
  /** opens the source; without it the chip is not a button */
  onOpen?: () => void;
};

export type ContextCardsLabels = {
  header: string;
  /** the character count on a card */
  chars: (count: number) => string;
  /** accessible name of an openable chip */
  open: (source: string, title: string) => string;
};

const DEFAULT_LABELS: ContextCardsLabels = {
  header: t("Kullanılan parçalar"),
  chars: (count) => t("{count} karakter", { count: count.toLocaleString(locale()) }),
  open: (source, title) => t("{title} · {source} aç", { title, source }),
};

const chipClass = `inline-flex h-6 max-w-full items-center gap-1.5 rounded-full bg-inset px-2
  text-[12px] font-medium text-ink-2 shadow-btn
  transition-[opacity,transform,background-color] duration-300 hover:bg-hover`;

export default function ContextCards({
  chunks,
  labels,
  className,
}: {
  chunks: ContextChunk[];
  labels?: Partial<ContextCardsLabels>;
  className?: string;
}) {
  const [chipsShown, setChipsShown] = useState(false);
  const copy = { ...DEFAULT_LABELS, ...labels };

  useEffect(() => {
    const chips = setTimeout(() => setChipsShown(true), 700);
    return () => clearTimeout(chips);
  }, []);

  if (chunks.length === 0) return null;

  return (
    <div className={`flex w-full flex-col gap-2${className ? ` ${className}` : ""}`} data-context-cards="">
      <div
        className="flex items-center gap-2 px-0.5"
        style={{ animation: "fade-in 400ms ease-out both" }}
      >
        <span className="text-[13px] font-semibold text-ink">{copy.header}</span>
        <span className="inline-flex h-5 items-center rounded-md bg-inset px-1.5 text-[12px] font-medium text-ink-2 shadow-hairline tabular-nums">
          {chunks.length}
        </span>
      </div>

      {chunks.map((chunk, i) => {
        const chipStyle = {
          opacity: chipsShown ? 1 : 0,
          transform: chipsShown ? "scale(1)" : "scale(0.95)",
          transitionTimingFunction: "cubic-bezier(0.23, 1, 0.32, 1)",
          transitionDelay: `${Math.min(i, 6) * 80}ms`,
        };
        const chipContent = <>
          <span data-context-badge="" className={`flex size-3.5 shrink-0 items-center justify-center rounded-[4px] ${chunk.tone} text-[7px] font-bold text-white`}>
            {chunk.icon ?? chunk.badge}
          </span>
          <span className="min-w-0 truncate">{chunk.source}</span>
        </>;
        return (
          <div
            key={chunk.id}
            data-context-card=""
            className="overflow-hidden rounded-card bg-surface shadow-card"
            style={{
              animation: `fade-up 400ms cubic-bezier(0.23,1,0.32,1) ${Math.min(i, 6) * 100}ms both`,
            }}
          >
            <div className="primitive-card-bar flex items-center gap-2.5 border-b border-line">
              <span className="flex min-w-0 items-center gap-1.5 text-[13px] font-medium text-ink">
                <svg width="11" height="11" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.5" strokeLinecap="round" aria-hidden="true" className="shrink-0"><path d="M4 6h16M4 12h16M4 18h10" /></svg>
                <span className="truncate" title={chunk.title}>{chunk.title}</span>
              </span>
              <span className="ml-auto shrink-0 text-[12px] text-ink-3 tabular-nums">{copy.chars(chunk.chars)}</span>
            </div>
            <p className="whitespace-pre-wrap wrap-anywhere px-3 pt-2 pb-1 text-[13px] leading-relaxed text-ink-2">
              {chunk.body}
            </p>
            <div className="px-3 pb-3">
              {chunk.onOpen ? (
                <button
                  type="button"
                  data-context-source=""
                  aria-label={copy.open(chunk.source, chunk.title)}
                  title={copy.open(chunk.source, chunk.title)}
                  onClick={chunk.onOpen}
                  className={`${chipClass} focus-visible:outline-none focus-visible:ring-1 focus-visible:ring-accent`}
                  style={chipStyle}
                >
                  {chipContent}
                  <svg width="9" height="9" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.5" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true" className="shrink-0"><path d="M7 17L17 7M7 7h10v10" /></svg>
                </button>
              ) : (
                <span data-context-source="" className={chipClass} style={chipStyle} title={chunk.source}>
                  {chipContent}
                </span>
              )}
            </div>
          </div>
        );
      })}
    </div>
  );
}
