"use client";

import { useRef, useState, type ReactNode } from "react";
import { Collapse } from "./tool-chips";
import { t } from "@amadeus/chat-core/i18n";

/* ─────────────────────────────────────────────────────────
 * TASK ROWS (List)
 *
 * A quiet card of task rows: a status badge (spinner ring with
 * the step, green check, red cross), the task, trailing meta and
 * a status pill; a row expands to its detail steps.
 *
 * Amadeus: rows come from props with stable ids and a real status
 * (pending, running, done, failed, stopped). Only the List variant
 * is kept. The chrome (card surface, row hover, badge, label, pill)
 * carries the `.bui` scope itself, while a row's `leading` (an
 * avatar), `action` and `detail` are app content drawn outside it.
 * See README.md for every deviation.
 * ───────────────────────────────────────────────────────── */

const EASE = "cubic-bezier(0.23,1,0.32,1)";

function SpinnerRing({ active, children }: { active?: boolean; children?: ReactNode }) {
  const size = 24, stroke = 2;
  const r = (size - stroke) / 2;
  const c = 2 * Math.PI * r;
  return (
    <span className="relative inline-flex shrink-0 items-center justify-center" style={{ width: size, height: size }}>
      <svg
        aria-hidden width={size} height={size} className="absolute inset-0"
        data-task-spinner={active ? "" : undefined}
        // 1.1s a turn, sixty turns to an iteration (see app-spin in index.css)
        style={active ? { animation: "app-spin 66s linear infinite" } : undefined}
      >
        <circle cx={size / 2} cy={size / 2} r={r} fill="none" stroke="var(--line)" strokeWidth={stroke} />
        {active && (
          <circle
            cx={size / 2} cy={size / 2} r={r} fill="none"
            stroke="var(--ink-3)" strokeWidth={stroke} strokeLinecap="round"
            strokeDasharray={`${c * 0.28} ${c * 0.72}`}
          />
        )}
      </svg>
      <span aria-hidden className="relative text-[12px] font-semibold tabular-nums text-ink">{children}</span>
    </span>
  );
}

function Badge({ tone, pop, children }: { tone: "red" | "green" | "neutral"; pop: boolean; children: ReactNode }) {
  return (
    <span
      aria-hidden
      className={`flex size-5.5 shrink-0 items-center justify-center rounded-full
        ${tone === "red" ? "bg-red text-white" : tone === "green" ? "bg-green text-primary-foreground" : "bg-hover-2 text-ink-3"}`}
      style={pop ? { animation: `pop-in 300ms ${EASE} both` } : undefined}
    >
      {children}
    </span>
  );
}

const XIcon = (
  <svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="3.5" strokeLinecap="round"><path d="M18 6L6 18M6 6l12 12" /></svg>
);
const CheckIcon = (
  <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="3.5" strokeLinecap="round" strokeLinejoin="round"><path d="M20 6L9 17l-5-5" /></svg>
);
const StopIcon = (
  <svg width="8" height="8" viewBox="0 0 8 8"><rect width="8" height="8" rx="1.5" fill="currentColor" /></svg>
);

/* One detail line shown when a task row is expanded. */
export type TaskDetail = { label: string; meta?: string };

export type TaskRowStatus = "pending" | "running" | "done" | "failed" | "stopped";

export type TaskPillTone = "green" | "red" | "orange" | "neutral";

export type TaskRow = {
  /** Stable identity: keys the row, its open state and its entrance. */
  id: string;
  label: string;
  /** Tooltip for a truncated label (the full text). */
  title?: string;
  status: TaskRowStatus;
  /** Shown inside the ring while pending or running (a todo's number). */
  step?: number | string;
  /** A running ring that holds still (e.g. a todo left in progress by an earlier turn). */
  still?: boolean;
  /** App content after the badge (an avatar), drawn outside the scope. */
  leading?: ReactNode;
  /** Trailing text before the pill: a duration, a count. */
  meta?: ReactNode;
  /** Replaces the status pill's word; null hides the pill. */
  pill?: string | null;
  pillTone?: TaskPillTone;
  /** Upstream-style detail lines, drawn inside the scope. */
  details?: TaskDetail[];
  /** Expanded content drawn by the app, outside the scope. */
  detail?: ReactNode;
  /** Open unless the reader chose otherwise. */
  open?: boolean;
  /** A control beside the row, outside its button (e.g. stop). */
  action?: ReactNode;
  /** The row opens something else instead of expanding. */
  onClick?: () => void;
};

export type TaskRowsLabels = {
  pending: string;
  running: string;
  done: string;
  failed: string;
  stopped: string;
};

const DEFAULT_LABELS: TaskRowsLabels = {
  pending: t("Bekliyor"),
  running: t("Sürüyor"),
  done: t("Tamamlandı"),
  failed: t("Başarısız"),
  stopped: t("Durduruldu"),
};

const PILL_TONES: Record<TaskPillTone, string> = {
  green: "bg-green-tint text-green",
  red: "bg-red-tint text-red",
  orange: "bg-orange-tint text-orange",
  neutral: "bg-hover-2 text-ink-2",
};

const DEFAULT_PILL: Record<TaskRowStatus, TaskPillTone | null> = {
  pending: null, running: null, done: "green", failed: "red", stopped: "neutral",
};

const Chevron = ({ open, side }: { open: boolean; side?: boolean }) => (
  <span aria-hidden="true" className="-ml-2 flex size-7 shrink-0 items-center justify-center rounded-full text-ink-3">
    <svg
      width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.2" strokeLinecap="round" strokeLinejoin="round"
      className="transition-transform duration-300"
      style={{ transform: side ? "rotate(-90deg)" : open ? "rotate(180deg)" : "rotate(0)" }}
    >
      <path d="M6 9l6 6 6-6" />
    </svg>
  </span>
);

function TaskRowItem({ row, last, open, enter, changed, onToggle, copy }: {
  row: TaskRow; last: boolean; open: boolean; enter: boolean; changed: boolean;
  onToggle: () => void; copy: TaskRowsLabels;
}) {
  const expandable = !row.onClick && (row.detail !== undefined || (row.details?.length ?? 0) > 0);
  const interactive = expandable || Boolean(row.onClick);
  const RowTag = interactive ? "button" : "div";
  const word = copy[row.status];
  const tone = row.pillTone ?? DEFAULT_PILL[row.status];
  const pillText = row.pill === null ? null : row.pill ?? (tone ? word : null);
  const pop = changed;

  const badge = row.status === "done" ? <Badge tone="green" pop={pop}>{CheckIcon}</Badge>
    : row.status === "failed" ? <Badge tone="red" pop={pop}>{XIcon}</Badge>
      : row.status === "stopped" ? <Badge tone="neutral" pop={pop}>{StopIcon}</Badge>
        : <SpinnerRing active={row.status === "running" && !row.still}>{row.step}</SpinnerRing>;

  return (
    <div
      data-task-row={row.id}
      data-status={row.status}
      className="group/task-row relative self-stretch"
      style={enter ? { animation: `fade-up 450ms ${EASE} both` } : undefined}
    >
      {/* the row's surface: hover tint and the hairline between rows */}
      <span aria-hidden className={`bui pointer-events-none absolute inset-0 transition-colors duration-300 group-hover/task-row:bg-inset ${last ? "" : "border-b border-line"}`} />
      <div className="relative flex min-w-0 items-center">
        {/* a row that neither opens nor navigates is drawn as plain content: not focusable, no button role */}
        <RowTag
          {...(interactive ? {
            type: "button" as const,
            "aria-expanded": expandable ? open : undefined,
            onClick: row.onClick ?? onToggle,
          } : {})}
          title={row.title}
          className="flex h-11 min-w-0 flex-1 items-center gap-2.5 px-2.5 text-left focus-visible:outline-none focus-visible:ring-1 focus-visible:ring-inset focus-visible:ring-ring"
        >
          <span className="bui flex size-6 shrink-0 items-center justify-center">{badge}</span>
          {row.leading}
          <span className="bui flex min-w-0 flex-1 items-center gap-2.5">
            <span className="min-w-0 flex-1 truncate text-[13px] font-medium text-ink">
              {row.label}
            </span>
            {row.meta !== undefined && row.meta !== null && row.meta !== "" && (
              <span data-task-meta="" className="shrink-0 text-[13px] text-ink-2 tabular-nums">{row.meta}</span>
            )}
            {pillText ? (
              <span
                data-task-pill=""
                className={`inline-flex h-5.5 shrink-0 items-center rounded-full px-2 text-[12px] font-medium ${PILL_TONES[tone ?? "neutral"]}`}
                style={pop ? { animation: "fade-in 200ms ease-out both" } : undefined}
              >
                {pillText}
              </span>
            ) : <span className="sr-only">{word}</span>}
            {(expandable || row.onClick) && <Chevron open={open} side={Boolean(row.onClick)} />}
          </span>
        </RowTag>
        {row.action && <div className="relative flex shrink-0 items-center pr-2">{row.action}</div>}
      </div>

      {/* dropdown detail — same expandable grammar as Chain of Thought */}
      {expandable && (
        <Collapse open={open}>
          <div className="relative mb-2.5 grid grid-cols-[24px_1fr] gap-2.5 px-2.5">
            <span aria-hidden className="bui mx-auto h-full w-px bg-line" />
            {row.details && row.details.length > 0 ? (
              <div className="bui flex flex-col gap-1.5">
                {row.details.map((d, j) => (
                  <div
                    key={`${j}-${d.label}`}
                    className="flex items-center justify-between gap-3"
                    style={open ? { animation: `fade-up 300ms ${EASE} ${120 + j * 100}ms both` } : undefined}
                  >
                    <span className="min-w-0 text-[12px] text-ink-2">{d.label}</span>
                    {d.meta && <span className="shrink-0 font-mono text-[12px] text-ink-3 tabular-nums">{d.meta}</span>}
                  </div>
                ))}
              </div>
            ) : <div className="min-w-0">{row.detail}</div>}
          </div>
        </Collapse>
      )}
    </div>
  );
}

export default function TaskRows({
  rows,
  header,
  headerMeta,
  defaultOpen = true,
  labels,
  className,
  onToggleRow,
  "aria-label": ariaLabel,
}: {
  rows: TaskRow[];
  /** A folding title strip above the rows ("Görevler · 2/5"). */
  header?: ReactNode;
  /** Trailing text in the header (a status word). */
  headerMeta?: ReactNode;
  defaultOpen?: boolean;
  labels?: Partial<TaskRowsLabels>;
  className?: string;
  onToggleRow?: (id: string, open: boolean) => void;
  "aria-label"?: string;
}) {
  const copy = { ...DEFAULT_LABELS, ...labels };
  const [listOpen, setListOpen] = useState(defaultOpen);
  /* The reader's own row choices; a row they never touched follows its `open`. */
  const [rowChoice, setRowChoice] = useState<Record<string, boolean>>({});
  /* Rows present at mount appear at once; only rows that arrive later play the entrance, and a badge pops only
   * when its status changes after mount. */
  const initial = useRef<Map<string, TaskRowStatus> | null>(null);
  if (initial.current === null) initial.current = new Map(rows.map((row) => [row.id, row.status]));
  const showRows = header === undefined || listOpen;

  const list = rows.map((row, i) => {
    const open = rowChoice[row.id] ?? row.open ?? false;
    const seen = initial.current!.get(row.id);
    return (
      <TaskRowItem
        key={row.id} row={row} copy={copy} last={i === rows.length - 1} open={open}
        enter={seen === undefined} changed={seen !== row.status}
        onToggle={() => {
          setRowChoice((current) => ({ ...current, [row.id]: !open }));
          onToggleRow?.(row.id, !open);
        }}
      />
    );
  });

  return (
    <div
      data-task-rows=""
      role={ariaLabel ? "group" : undefined}
      aria-label={ariaLabel}
      className={`relative flex w-full min-w-0 flex-col self-start overflow-hidden rounded-card${className ? ` ${className}` : ""}`}
    >
      {/* the card surface */}
      <span aria-hidden className="bui pointer-events-none absolute inset-0 rounded-card bg-surface shadow-card" />
      {header !== undefined && (
        <div className="bui relative">
          <button
            type="button"
            aria-expanded={listOpen}
            onClick={() => setListOpen((current) => !current)}
            className={`flex h-10 w-full items-center gap-2 px-3 text-left text-[13px] transition-colors duration-100 hover:bg-inset ${showRows && rows.length > 0 ? "border-b border-line" : ""}`}
          >
            <span className="min-w-0 flex-1 truncate font-medium text-ink tabular-nums">{header}</span>
            {headerMeta && <span className="shrink-0 text-[12px] text-ink-3">{headerMeta}</span>}
            <svg aria-hidden width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.2" strokeLinecap="round" strokeLinejoin="round"
              className="shrink-0 text-ink-3 transition-transform duration-300" style={{ transform: listOpen ? "rotate(180deg)" : "rotate(0)" }}>
              <path d="M6 9l6 6 6-6" />
            </svg>
          </button>
        </div>
      )}
      {header === undefined ? list : (
        <Collapse open={listOpen}><div className="flex flex-col">{list}</div></Collapse>
      )}
    </div>
  );
}
