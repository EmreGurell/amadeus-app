"use client";

import { Liveline, type LivelinePoint, type LivelineSeries } from "liveline";
import {
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type KeyboardEvent,
  type PointerEvent,
  type ReactNode,
  type RefObject,
} from "react";
import { locale, t } from "@amadeus/chat-core/i18n";

/* ─────────────────────────────────────────────────────────
 * INSIGHT CARDS
 * Embedded mini-visualizations in an "Insights N ‹ ›"
 * carousel. Autoplay yields as soon as a person uses it.
 *
 * Amadeus: every page, sentence and number comes from the
 * host; the cards draw what they are given. Colors are CSS
 * colors (theme variables), resolved for the canvas and
 * re-resolved when the theme changes; with reduced motion
 * the chart is a still SVG instead of the animated canvas.
 * ───────────────────────────────────────────────────────── */

const EASE = "cubic-bezier(0.16, 1, 0.3, 1)";
/* The chart spans this many seconds; the points are evenly spaced across it (the host resamples). The library draws
 * a live window whose right edge is "now" plus a small tail (1.5% without its value badge, which the cards never
 * draw) and skips a point left of the window, so the points end at "now" and start just inside the left edge: a
 * point past it would be dropped and the line would start late. */
const CHART_SPAN = 60;
const CHART_TAIL = CHART_SPAN * 0.015;
/* room for the moment between building the points and the chart's first frame */
const CHART_LEAD = 0.6;
const CHART_DATA_SPAN = CHART_SPAN - CHART_TAIL - CHART_LEAD;

/* anchor the snapshot to *call* time (inside each card's memo) — the chart's right edge is "now" */
function makePoints(values: number[]): LivelinePoint[] {
  const end = Date.now() / 1000;
  const gap = values.length > 1 ? CHART_DATA_SPAN / (values.length - 1) : CHART_DATA_SPAN;
  return values.map((value, index) => ({
    time: end - (values.length - 1 - index) * gap,
    value,
  }));
}

/* The chart's own time labels read the points' (made-up) seconds: map them back onto the host's times, so the axis
 * reads the real clock between the first and the last value. */
function chartTimeFormatter(points: LivelinePoint[], times: number[], formatTime: (time: number) => string) {
  return (seconds: number) => {
    const first = points[0]?.time;
    const last = points.at(-1)?.time;
    const from = times[0];
    const to = times.at(-1);
    if (first === undefined || last === undefined || from === undefined || to === undefined) return "";
    const progress = last > first ? (seconds - first) / (last - first) : 1;
    return formatTime(from + progress * (to - from));
  };
}

/* Where value `index` of `count` sits across the stage, in percent (the cursor over the canvas line). */
function cursorLeft(index: number, count: number): number {
  const along = count > 1 ? (index / (count - 1)) * CHART_DATA_SPAN : CHART_DATA_SPAN;
  return ((CHART_LEAD + along) / CHART_SPAN) * 100;
}

/* The library keeps the data it had when it was first paused, so new data (another metric, another account) needs a
 * new chart; the key names that data. */
function chartKey(parts: { id: string; values: number[] }[]): string {
  return parts.map((part) => `${part.id}:${part.values.join(",")}`).join("|");
}

/* ── theme: canvas colors, dark/light, reduced motion ─────────────────────── */

const FALLBACK_COLOR = "rgb(128, 128, 128)";

/* a CSS color (a theme variable, oklch, color-mix…) as rgb, which the chart library parses; null when the browser
 * cannot say */
function resolveColor(color: string, host: Element): string | null {
  const probe = document.createElement("span");
  probe.style.color = color;
  host.appendChild(probe);
  const computed = getComputedStyle(probe).color;
  probe.remove();
  if (/^rgba?\(/u.test(computed)) return computed;
  if (!computed || computed.startsWith("var(")) return null;
  try {
    /* oklch / color-mix: a 1px canvas turns it into rgb */
    const canvas = document.createElement("canvas");
    canvas.width = 1;
    canvas.height = 1;
    const context = canvas.getContext("2d", { willReadFrequently: true });
    if (!context) return null;
    context.fillStyle = computed;
    context.fillRect(0, 0, 1, 1);
    const [r, g, b] = context.getImageData(0, 0, 1, 1).data;
    return `rgb(${r}, ${g}, ${b})`;
  } catch {
    return null;
  }
}

function luminance(rgb: string): number {
  const [r = 128, g = 128, b = 128] = (rgb.match(/[\d.]+/gu) ?? []).map(Number);
  return (0.2126 * r + 0.7152 * g + 0.0722 * b) / 255;
}

const THEME_ATTRIBUTES = ["class", "style", "data-theme-preset", "data-accent", "data-bui-theme", "data-reduced-motion"];

function reducedMotionNow(): boolean {
  return document.documentElement.dataset.reducedMotion === "true"
    || (typeof window.matchMedia === "function" && window.matchMedia("(prefers-reduced-motion: reduce)").matches);
}

/* Follows the app theme (preset, accent, Beautiful UI look) and the reduced-motion setting (the app's "Hareket
 * azalt" or the system's): the canvas gets concrete colors and the light/dark mode of the ink it sits on. */
function useChartTheme(hostRef: RefObject<HTMLElement | null>, colors: string[]) {
  const key = colors.join("\n");
  const [theme, setTheme] = useState<{ colors: string[]; dark: boolean; reduced: boolean }>(() => ({
    colors: colors.map(() => FALLBACK_COLOR), dark: true, reduced: false,
  }));

  useLayoutEffect(() => {
    const update = () => {
      const host = hostRef.current;
      if (!host) return;
      const ink = resolveColor("var(--ink)", host);
      setTheme({
        colors: key.split("\n").map((color) => resolveColor(color, host) ?? FALLBACK_COLOR),
        /* light ink means a dark surface; every app preset is dark, so that is also the guess when unknown */
        dark: ink === null || luminance(ink) > 0.5,
        reduced: reducedMotionNow(),
      });
    };
    update();
    const observer = new MutationObserver(update);
    observer.observe(document.documentElement, { attributes: true, attributeFilter: THEME_ATTRIBUTES });
    const media = typeof window.matchMedia === "function" ? window.matchMedia("(prefers-reduced-motion: reduce)") : null;
    media?.addEventListener?.("change", update);
    return () => {
      observer.disconnect();
      media?.removeEventListener?.("change", update);
    };
  }, [hostRef, key]);

  return theme;
}

/* ── shared chart pieces ──────────────────────────────────────────────────── */

/* inline entity mention: a colored dot and the name */
export function Entity({ name, color }: { name: string; color: string }) {
  return (
    <span className="inline-flex items-center gap-1 align-baseline font-medium text-ink">
      <span className="inline-block size-2.5 rounded-full" style={{ background: color }} />
      {name}
    </span>
  );
}

export function Mono({ children, tone = "muted" }: { children: ReactNode; tone?: "red" | "green" | "muted" }) {
  return (
    <code className={`font-mono text-[12px] ${tone === "red" ? "text-red" : tone === "green" ? "text-green" : "text-ink-3"}`}>
      {children}
    </code>
  );
}

function chartIndexFromPointer(event: PointerEvent<HTMLDivElement>, pointCount: number) {
  const rect = event.currentTarget.getBoundingClientRect();
  const progress = Math.max(0, Math.min(1, (event.clientX - rect.left) / rect.width));
  return Math.round(progress * (pointCount - 1));
}

function ChartTooltip({ title, rows }: { title?: string; rows: { label: string; value: string; color: string }[] }) {
  return (
    <div className="insight-chart-tooltip">
      {title && <span className="insight-chart-tooltip-item text-ink-3">{title}</span>}
      {rows.map((row) => (
        <span key={row.label} className="insight-chart-tooltip-item">
          <span className="insight-chart-tooltip-dot" style={{ background: row.color }} />
          {row.value}
        </span>
      ))}
    </div>
  );
}

/* reading the chart: drag or hover with the pointer, or ←/→ (Home/End) once the chart has focus */
function useScrub(pointCount: number) {
  const [index, setIndex] = useState<number | null>(null);
  const clear = () => setIndex(null);
  const pointer = {
    onPointerDown: (event: PointerEvent<HTMLDivElement>) => setIndex(chartIndexFromPointer(event, pointCount)),
    onPointerMove: (event: PointerEvent<HTMLDivElement>) => setIndex(chartIndexFromPointer(event, pointCount)),
    onPointerLeave: clear,
    onPointerCancel: clear,
    onPointerUp: clear,
  };
  const onKeyDown = (event: KeyboardEvent<HTMLDivElement>) => {
    if (pointCount === 0) return;
    const last = pointCount - 1;
    let next: number | null = null;
    if (event.key === "ArrowRight") next = Math.min(last, (index ?? -1) + 1);
    else if (event.key === "ArrowLeft") next = Math.max(0, (index ?? last + 1) - 1);
    else if (event.key === "Home") next = 0;
    else if (event.key === "End") next = last;
    else if (event.key === "Escape") { clear(); return; }
    if (next === null) return;
    event.preventDefault();
    setIndex(next);
  };
  return { index: index !== null && index < pointCount ? index : null, pointer, keyboard: { onKeyDown, onBlur: clear } };
}

/* the still chart drawn under reduced motion: the same lines, without the canvas animation */
function StillChart({ series, padding, height }: {
  series: { id: string; values: number[]; color: string }[];
  padding: { top: number; bottom: number };
  height: number;
}) {
  const all = series.flatMap((entry) => entry.values);
  const min = Math.min(0, ...all);
  const max = Math.max(min + 1e-9, ...all);
  const top = (padding.top / height) * 100;
  const bottom = 100 - (padding.bottom / height) * 100;
  return (
    <svg aria-hidden="true" className="absolute inset-0 size-full" viewBox="0 0 100 100" preserveAspectRatio="none" data-insight-still-chart="">
      {series.map((entry) => (
        <polyline
          key={entry.id}
          fill="none"
          stroke={entry.color}
          strokeWidth="2.25"
          strokeLinejoin="round"
          vectorEffect="non-scaling-stroke"
          points={entry.values.map((value, index) => {
            const x = cursorLeft(index, entry.values.length);
            const y = bottom - ((value - min) / (max - min)) * (bottom - top);
            return `${x},${y}`;
          }).join(" ")}
        />
      ))}
    </svg>
  );
}

/* ── 1 — comparison: series, legend + big values + line chart ─────────────── */

export type CompareSeries = {
  id: string;
  name: string;
  /** evenly spaced values; every series has as many as `times` */
  values: number[];
  /** the big number under the name */
  total: string;
  /** a short note under it (a share, "(kısmi)") */
  sub?: ReactNode;
  /** a CSS color (theme variable) */
  color: string;
};

export function CompareCard({ series, times, caption, control, formatValue, formatTime, chartLabel }: {
  series: CompareSeries[];
  /** epoch ms of each value */
  times: number[];
  /** left of the chart's strip */
  caption: ReactNode;
  /** right of the chart's strip (a selector) */
  control?: ReactNode;
  formatValue: (value: number) => string;
  formatTime: (time: number) => string;
  /** the chart's accessible name */
  chartLabel: string;
}) {
  const hostRef = useRef<HTMLDivElement>(null);
  const theme = useChartTheme(hostRef, series.map((s) => s.color));
  const pointCount = times.length;
  const scrub = useScrub(pointCount);
  const dataKey = chartKey(series);
  /* rebuilt only for new data: the chart keeps its first points, and the time labels must read the same ones */
  // eslint-disable-next-line react-hooks/exhaustive-deps
  const points = useMemo(() => series.map((s) => makePoints(s.values)), [dataKey]);

  const chartSeries: LivelineSeries[] = useMemo(
    () =>
      series.map((s, i) => ({
        id: s.id,
        label: "",
        data: points[i]!,
        value: points[i]!.at(-1)?.value ?? 0,
        color: theme.colors[i] ?? FALLBACK_COLOR,
      })),
    [series, points, theme.colors],
  );
  const hoverIndex = scrub.index;
  const stageRef = useRef<HTMLDivElement>(null);
  const toggleNames = series.map((s) => s.name).join("\n");

  /* The chart draws a show / hide button per line (two lines or more) with only its color dot, since the names are
   * the legend above; give each the line's name. */
  useEffect(() => {
    const names = toggleNames.split("\n");
    stageRef.current?.querySelectorAll<HTMLButtonElement>("button").forEach((button, index) => {
      const name = names[index];
      if (!name) return;
      button.setAttribute("aria-label", t("{name} çizgisini göster / gizle", { name }));
      button.title = name;
    });
  }, [dataKey, toggleNames]);

  return (
    <div ref={hostRef} className="min-h-[278px] rounded-card bg-surface p-3 shadow-hairline" data-insight-card="compare">
      <div className="flex items-center gap-4">
        {series.map((s) => (
          <div key={s.id} className="min-w-0 flex-1">
            <span className="flex min-w-0 items-center gap-1.5 text-[12px] text-ink-2">
              <span className="size-2 shrink-0 rounded-full" style={{ background: s.color }} />
              <span className="truncate">{s.name}</span>
            </span>
            <span className="block text-[17px] font-semibold tracking-[-0.01em] text-ink tabular-nums">
              {s.total}
            </span>
            {s.sub != null && <Mono>{s.sub}</Mono>}
          </div>
        ))}
      </div>
      <div className="mt-2 overflow-hidden rounded-control bg-inset shadow-hairline">
        <div className="flex items-center justify-between gap-2 border-b border-line px-2.5 py-1.5">
          <span className="min-w-0 truncate text-[12px] text-ink-3 tabular-nums">
            {caption}
          </span>
          {control}
        </div>
        <div
          ref={stageRef}
          className="insight-chart-stage relative h-[166px] outline-none focus-visible:ring-1 focus-visible:ring-accent"
          tabIndex={0}
          role="img"
          aria-label={chartLabel}
          {...scrub.pointer}
          {...scrub.keyboard}
        >
          {theme.reduced ? (
            <StillChart
              series={series.map((s) => ({ id: s.id, values: s.values, color: s.color }))}
              padding={{ top: 40, bottom: 22 }}
              height={166}
            />
          ) : (
            <Liveline
              key={dataKey}
              data={[]}
              value={0}
              series={chartSeries}
              badge={false}
              formatTime={chartTimeFormatter(points[0] ?? [], times, formatTime)}
              theme={theme.dark ? "dark" : "light"}
              grid={false}
              pulse={false}
              window={CHART_SPAN}
              paused
              scrub={false}
              cursor="default"
              lineWidth={2.25}
              padding={{ top: 40, right: 0, bottom: 22, left: 0 }}
              formatValue={formatValue}
            />
          )}
          {hoverIndex !== null && <>
            <span className="insight-chart-cursor" style={{ left: `${cursorLeft(hoverIndex, pointCount)}%` }} />
            <span className="insight-chart-tooltip-anchor" style={{ left: `${Math.min(Math.max(cursorLeft(hoverIndex, pointCount), 28), 72)}%` }} role="status">
              <ChartTooltip
                title={formatTime(times[hoverIndex]!)}
                rows={series.map((s) => ({ label: s.id, value: formatValue(s.values[hoverIndex] ?? 0), color: s.color }))}
              />
            </span>
          </>}
        </div>
      </div>
    </div>
  );
}

/* ── 2 — trend: one metric at a time (toggle) + big value ─────────────────── */

export type TrendMetric = {
  key: string;
  label: string;
  /** evenly spaced values, as many as `times` */
  values: number[];
  format: (value: number) => string;
  /** the strip's resting text (e.g. the busiest hour) */
  caption: string;
  /** the big number under the chart */
  total: string;
  sub?: ReactNode;
  note?: string;
};

export function TrendCard({ title, badge, metrics, times, formatTime, color, chartLabel }: {
  title: string;
  badge?: string;
  metrics: TrendMetric[];
  times: number[];
  formatTime: (time: number) => string;
  /** a CSS color (theme variable) */
  color: string;
  chartLabel: string;
}) {
  const hostRef = useRef<HTMLDivElement>(null);
  const theme = useChartTheme(hostRef, [color]);
  const [metricKey, setMetricKey] = useState(metrics[0]?.key);
  const metric = metrics.find((entry) => entry.key === metricKey) ?? metrics[0]!;
  const scrub = useScrub(times.length);
  const dataKey = chartKey([{ id: metric.key, values: metric.values }]);
  /* rebuilt only for new data, like the comparison's points */
  // eslint-disable-next-line react-hooks/exhaustive-deps
  const data = useMemo(() => makePoints(metric.values), [dataKey]);
  const value = data.at(-1)?.value ?? 0;
  const hoverIndex = scrub.index;

  return (
    <div ref={hostRef} className="min-h-[278px] rounded-card bg-surface p-3 shadow-hairline" data-insight-card="trend">
      <div className="flex items-center justify-between">
        <span className="flex items-center gap-1.5 text-[12px] font-medium text-ink">
          <svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke={color} strokeWidth="2.5" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true"><path d="M3 17l6-6 4 4 8-8" /></svg>
          {title}
        </span>
        {badge && (
          <span className="rounded-full bg-field px-2 py-0.5 text-[12px] font-medium text-ink-2">
            {badge}
          </span>
        )}
      </div>
      <div className="mt-2 overflow-hidden rounded-control bg-inset shadow-hairline">
        <div className="flex items-center justify-between border-b border-line px-2.5 py-1.5">
          <span className="text-[12px] text-ink-3 tabular-nums">
            {hoverIndex !== null
              ? `${formatTime(times[hoverIndex]!)} · ${metric.format(metric.values[hoverIndex] ?? 0)}`
              : metric.caption}
          </span>
          {metrics.length > 1 && (
            <span className="flex rounded-full bg-field p-0.5">
              {metrics.map((item) => (
                <button
                  key={item.key}
                  type="button"
                  aria-pressed={metric.key === item.key}
                  onClick={() => setMetricKey(item.key)}
                  className={`rounded-full px-2 py-0.5 text-[12px] font-medium transition-[background-color,color,box-shadow,transform] duration-150 active:scale-[0.96] ${
                    metric.key === item.key ? "bg-surface text-ink shadow-btn" : "text-ink-3 hover:text-ink-2"
                  }`}
                >
                  {item.label}
                </button>
              ))}
            </span>
          )}
        </div>
        <div
          className="insight-chart-stage relative h-[166px] outline-none focus-visible:ring-1 focus-visible:ring-accent"
          tabIndex={0}
          role="img"
          aria-label={`${chartLabel} · ${metric.label}`}
          {...scrub.pointer}
          {...scrub.keyboard}
        >
          {theme.reduced ? (
            <StillChart series={[{ id: metric.key, values: metric.values, color }]} padding={{ top: 34, bottom: 22 }} height={166} />
          ) : (
            <Liveline
              key={dataKey}
              data={data}
              value={value}
              badge={false}
              formatTime={chartTimeFormatter(data, times, formatTime)}
              theme={theme.dark ? "dark" : "light"}
              color={theme.colors[0] ?? FALLBACK_COLOR}
              grid
              scrub={false}
              fill={false}
              pulse={false}
              momentum={false}
              paused
              window={CHART_SPAN}
              lineWidth={2.25}
              cursor="crosshair"
              padding={{ top: 34, right: 0, bottom: 22, left: 0 }}
              formatValue={metric.format}
            />
          )}
          {hoverIndex !== null && <>
            <span className="insight-chart-cursor" style={{ left: `${cursorLeft(hoverIndex, times.length)}%` }} />
            <span className="insight-chart-tooltip-anchor" style={{ left: `${Math.min(Math.max(cursorLeft(hoverIndex, times.length), 28), 72)}%` }} role="status">
              <ChartTooltip title={formatTime(times[hoverIndex]!)} rows={[{ label: metric.label, value: metric.format(metric.values[hoverIndex] ?? 0), color }]} />
            </span>
          </>}
        </div>
      </div>
      <div className="mt-1.5 flex items-baseline gap-2">
        <span className="text-[17px] font-semibold tracking-[-0.01em] text-ink tabular-nums">
          {metric.total}
        </span>
        {metric.sub != null && <Mono>{metric.sub}</Mono>}
        {metric.note && <span className="text-[12px] text-ink-3">{metric.note}</span>}
      </div>
    </div>
  );
}

/* ── 3 — allocation: hero number + segmented bar + legend ─────────────────── */

export type AllocationSegment = {
  id: string;
  label: string;
  pct: number;
  amount: string;
  /** a CSS color (theme variable) */
  color: string;
  /** drawn before the title while the segment is selected (an app logo); a colored initial without it */
  leading?: ReactNode;
  /** the detail box under the legend while the segment is selected */
  detail?: ReactNode;
};

const formatShare = (pct: number) => t("%{percent}", { percent: pct.toLocaleString(locale(), { maximumFractionDigits: 1 }) });

export function AllocationCard({ segments, title, groupLabel }: {
  segments: AllocationSegment[];
  /** the heading; receives the selected segment */
  title: (segment: AllocationSegment) => ReactNode;
  /** the segmented bar's accessible name */
  groupLabel: string;
}) {
  const [selected, setSelected] = useState(segments[0]?.id);
  const active = segments.find((segment) => segment.id === selected) ?? segments[0]!;

  return (
    <div className="min-h-[278px] rounded-card bg-surface p-3 shadow-hairline" data-insight-card="allocation">
      <span className="flex items-center gap-1.5 text-[12px] font-medium text-ink">
        {active.leading ?? (
          <span className="flex size-3.5 items-center justify-center rounded-full text-[11px] font-bold text-white" style={{ background: active.color }}>
            {active.label.trim().slice(0, 1).toLocaleUpperCase(locale())}
          </span>
        )}
        {title(active)}
      </span>
      <span className="mt-1 block text-[20px] font-semibold tracking-[-0.01em] text-ink tabular-nums">
        {active.amount}
      </span>
      <div
        className="mt-3 flex h-9 gap-0.5 overflow-hidden rounded-full bg-field p-0.5"
        role="group"
        aria-label={groupLabel}
      >
        {segments.map((s) => (
          <button
            key={s.id}
            type="button"
            aria-pressed={active.id === s.id}
            aria-label={`${s.label}: ${formatShare(s.pct)}`}
            onClick={() => setSelected(s.id)}
            className="relative h-full min-w-1.5 overflow-hidden rounded-full transition-[opacity,transform,box-shadow] duration-300 active:scale-[0.98]"
            style={{
              width: `${s.pct}%`,
              background: s.color,
              opacity: active.id === s.id ? 1 : 0.58,
              boxShadow: active.id === s.id ? "inset 0 0 0 1px rgba(255,255,255,0.22)" : undefined,
              transitionTimingFunction: EASE,
            }}
          >
            <span
              className="absolute inset-y-1 left-1 rounded-full bg-white/20 transition-[width,opacity] duration-500"
              style={{
                width: active.id === s.id ? "calc(100% - 8px)" : "0%",
                opacity: active.id === s.id ? 1 : 0,
                transitionTimingFunction: EASE,
              }}
            />
          </button>
        ))}
      </div>
      <div className="mt-2 flex flex-wrap items-center gap-1.5">
        {segments.map((s) => (
          <button
            key={s.id}
            type="button"
            aria-pressed={active.id === s.id}
            onClick={() => setSelected(s.id)}
            className={`flex items-center gap-1 rounded-full px-1.5 py-0.5 text-[12px] transition-[background-color,color,transform] duration-150 active:scale-[0.96] ${
              active.id === s.id ? "bg-field text-ink" : "text-ink-2 hover:bg-hover hover:text-ink"
            }`}
          >
            <span className="size-1.5 rounded-full" style={{ background: s.color }} />
            {s.label} <span className="tabular-nums">{formatShare(s.pct)}</span>
          </button>
        ))}
      </div>
      {active.detail != null && (
        <div className="mt-3 min-h-16 rounded-control bg-inset px-2.5 py-2 shadow-hairline">
          <span className="block text-[12px] font-medium text-ink">{active.label}</span>
          <span className="mt-1 block text-[12px] leading-relaxed text-ink-3">{active.detail}</span>
        </div>
      )}
    </div>
  );
}

/* ── carousel ─────────────────────────────────────────────────────────────── */

/* one insight page in the carousel */
export type InsightPage = {
  key: string;
  /** the sentence above the card */
  prose: ReactNode;
  /** the card */
  content: ReactNode;
};

export type InsightCardsLabels = {
  /** carousel heading shown before the page count */
  title: string;
  previous: string;
  next: string;
};

const DEFAULT_INSIGHT_LABELS: InsightCardsLabels = {
  title: t("İçgörüler"),
  previous: t("Önceki içgörü"),
  next: t("Sonraki içgörü"),
};

export default function InsightCards({
  pages,
  labels,
  className,
}: {
  pages: InsightPage[];
  labels?: Partial<InsightCardsLabels>;
  className?: string;
}) {
  const l = { ...DEFAULT_INSIGHT_LABELS, ...labels };
  const [pageKey, setPageKey] = useState(pages[0]?.key);
  const index = Math.max(0, pages.findIndex((page) => page.key === pageKey));

  /* a page that went away (its data did) gives way to the first one */
  useEffect(() => {
    if (pages.length > 0 && !pages.some((page) => page.key === pageKey)) setPageKey(pages[0]!.key);
  }, [pageKey, pages]);

  if (pages.length === 0) return null;

  const move = (direction: -1 | 1) => {
    setPageKey(pages[(index + direction + pages.length) % pages.length]!.key);
  };

  const { prose, content } = pages[index]!;

  return (
    <div className={`w-full${className ? ` ${className}` : ""}`} data-insight-cards="">
      {/* pager header */}
      <div className="flex items-center justify-between">
        <span className="flex items-baseline gap-1.5">
          <span className="text-[13px] font-semibold text-ink">{l.title}</span>
          <span className="text-[13px] text-ink-3 tabular-nums">{pages.length > 1 ? `${index + 1}/${pages.length}` : pages.length}</span>
        </span>
        {pages.length > 1 && (
          <span className="flex items-center gap-0.5">
            {(["M15 18l-6-6 6-6", "M9 6l6 6-6 6"] as const).map((d, i) => (
              <button
                key={i}
                type="button"
                aria-label={i === 0 ? l.previous : l.next}
                onClick={() => move(i === 0 ? -1 : 1)}
                className="flex size-6 items-center justify-center rounded-sm text-ink-3
                  transition-[background-color,color,transform] duration-100 hover:bg-hover
                  hover:text-ink active:scale-[0.96]"
              >
                <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                  <path d={d} />
                </svg>
              </button>
            ))}
          </span>
        )}
      </div>

      {/* page content */}
      <div
        key={pages[index]!.key}
        className="transition-[opacity,filter] duration-250"
        style={{ opacity: 1, filter: "blur(0)" }}
        data-insight-page={pages[index]!.key}
      >
        <p className="mt-1.5 text-[13px] leading-relaxed text-ink-2">{prose}</p>
        <div className="mt-2">
          {content}
        </div>
      </div>
    </div>
  );
}
