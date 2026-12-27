"use client";

import { useEffect, useState } from "react";
import { t as tr } from "@amadeus/chat-core/i18n";

/* ─────────────────────────────────────────────────────────
 * LOADING STATE — pixel-grid loader for long-running work
 *
 * Variants:
 *   Drive  — square cells, chevron wavefront driving right;
 *            the 650ms cycle is shorter than the sweep, so
 *            two fronts are always in flight
 *   Dots   — same wavefront, circular cells
 *   Orbit  — a comet lapping the grid perimeter
 *
 * Paired with a shimmering label and a live elapsed timer
 * in mono tabular figures. Reduced motion freezes the grid
 * to its dim state and stills the label (beautiful-ui.css);
 * the timer still ticks.
 * ───────────────────────────────────────────────────────── */

const chevron = Array.from({ length: 9 }, (_, i) => {
  const r = Math.floor(i / 3), c = i % 3;
  return (c + Math.abs(r - 1)) * 90;
});

const ORBIT_ORDER = [0, 1, 2, 5, 8, 7, 6, 3];
const orbit = Array.from({ length: 9 }, (_, i) => {
  const k = ORBIT_ORDER.indexOf(i);
  return k === -1 ? null : k * 110;
});

const PATTERNS: Record<string, { delays: (number | null)[]; dur: number; round: boolean }> = {
  Drive: { delays: chevron, dur: 650, round: false },
  Dots: { delays: chevron, dur: 650, round: true },
  Orbit: { delays: orbit, dur: 950, round: false },
};

/* The pixel-on keyframes hold this many rounds (`dur` is one round's length). */
const ROUNDS = 10;

function LoaderGrid({
  delays,
  dur,
  round,
}: {
  delays: (number | null)[];
  dur: number;
  round: boolean;
}) {
  return (
    <span aria-hidden className="grid shrink-0 grid-cols-[repeat(3,4px)] gap-[1.5px]">
      {delays.map((delay, index) => (
        <span
          key={index}
          className={`bui-loader-cell size-[4px] bg-ink ${round ? "rounded-full" : "rounded-[1px]"}`}
          style={{
            opacity: delay === null ? 0.07 : 0.15,
            animation: delay === null ? "none" : `pixel-on ${dur * ROUNDS}ms ease-in-out ${delay}ms infinite`,
          }}
        />
      ))}
    </span>
  );
}

/** Elapsed time as the app writes durations: whole seconds, then minutes with seconds, then hours with minutes. */
export function formatLoadingElapsed(ms: number): string {
  const seconds = Math.max(0, Math.floor(ms / 1000));
  if (seconds < 60) return tr("{seconds} sn", { seconds });
  if (seconds < 3600) return tr("{minutes} dk {seconds} sn", { minutes: Math.floor(seconds / 60), seconds: seconds % 60 });
  const minutes = Math.floor((seconds % 3600) / 60);
  return minutes ? tr("{hours} sa {minutes} dk", { hours: Math.floor(seconds / 3600), minutes }) : tr("{hours} sa", { hours: Math.floor(seconds / 3600) });
}

/** Seconds since `startedAt` (epoch ms), or since mount without it. A fresh mount with the same start keeps counting
 *  from it. The 250ms tick only re-renders when the shown second changes. */
function useElapsed(startedAt?: number) {
  const [mountedAt] = useState(Date.now);
  const origin = startedAt ?? mountedAt;
  const [seconds, setSeconds] = useState(() => Math.floor((Date.now() - origin) / 1000));
  useEffect(() => {
    const read = () => setSeconds(Math.floor((Date.now() - origin) / 1000));
    read();
    const t = setInterval(read, 250);
    return () => clearInterval(t);
  }, [origin]);
  return formatLoadingElapsed(seconds * 1000);
}

export default function LoadingState({
  label = tr("Düşünüyor"),
  variant = "Dots",
  startedAt,
}: {
  label?: string;
  /** Drive, Dots or Orbit */
  variant?: string;
  /** when the awaited work began (epoch ms); without it the timer counts from mount */
  startedAt?: number;
}) {
  const elapsed = useElapsed(startedAt);
  const { delays, dur, round } = PATTERNS[variant] ?? PATTERNS.Dots;

  return (
    // The label names the status; the ticking time stays out of the live region so it is not read out every second.
    <div role="status" aria-label={label} className="flex w-fit items-center gap-2.5">
      <LoaderGrid delays={delays} dur={dur} round={round} />
      <span className="bui-loader-label text-[13px] font-medium">
        {label}
        {/* the highlight's copy of the text is generated content, so the label is in the page once */}
        <span className="bui-loader-shine" data-text={label} />
      </span>
      <span aria-hidden="true" className="font-mono text-[12px] text-ink-3 tabular-nums">{elapsed}</span>
    </div>
  );
}
