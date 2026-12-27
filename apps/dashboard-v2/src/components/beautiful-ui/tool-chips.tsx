"use client";

import { useEffect, useRef, useState, type ReactNode } from "react";
import { createPortal } from "react-dom";
import { t } from "@amadeus/chat-core/i18n";

/* ─────────────────────────────────────────────────────────
 * TOOL CHIPS
 * An agent run as compact rows: tool calls with inline
 * chips, then file-diff chips summarizing the edits.
 * Hover a row to reveal its chevron; every row expands
 * to show what the tool actually did.
 *
 * Amadeus: rows come from props with stable ids and a status;
 * the chrome (header, rows, chips, preview) carries the `.bui`
 * scope itself, while a row's `detail` (app panels) is drawn
 * outside it, so app components keep the app's --surface and
 * --accent. See README.md for every deviation.
 * ───────────────────────────────────────────────────────── */

const Icons: Record<ToolStepIcon, ReactNode> = {
  think: <path d="M12 2l2.4 7.2L22 12l-7.6 2.8L12 22l-2.4-7.2L2 12l7.6-2.8z" />,
  write: <g fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round"><path d="M17 3a2.8 2.8 0 1 1 4 4L7.5 20.5 2 22l1.5-5.5z" /></g>,
  run: <g fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round"><path d="M4 17l6-5-6-5M12 19h8" /></g>,
  read: <g fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round"><path d="M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8z" /><path d="M14 2v6h6" /></g>,
  search: <g fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round"><circle cx="11" cy="11" r="7" /><path d="M21 21l-4.3-4.3" /></g>,
  web: <g fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round"><circle cx="12" cy="12" r="9" /><path d="M3 12h18M12 3a14 14 0 0 1 0 18M12 3a14 14 0 0 0 0 18" /></g>,
  plug: <g fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round"><path d="M9 2v6M15 2v6M6 8h12v4a6 6 0 0 1-12 0zM12 18v4" /></g>,
  tool: <g fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round"><path d="M14.7 6.3a4 4 0 0 0-5.4 5.4L3 18l3 3 6.3-6.3a4 4 0 0 0 5.4-5.4l-2.6 2.6-2.4-.6-.6-2.4z" /></g>,
};

export type ToolStepIcon = "think" | "write" | "run" | "read" | "search" | "web" | "plug" | "tool";

export type ToolStepStatus = "running" | "done" | "error" | "stopped" | "denied";

export type ToolDetailLine = { text: string; tone?: "add" };

export type ToolStep = {
  /** Stable identity (the call id): keys the row and its open state. */
  id: string;
  icon: ToolStepIcon;
  label: string;
  /** Inline chip: the command's purpose, a file name, a query. No chip when absent. */
  chip?: string;
  /** Full text for the chip's tooltip (e.g. the whole path behind a shortened one). */
  chipTitle?: string;
  mono?: boolean;
  status?: ToolStepStatus;
  /** Replaces the status word ("çıkış kodu 2"); an empty string hides it. */
  statusText?: string;
  /** Why a call was denied or failed, after the status word. */
  reason?: string;
  /** Extra trailing content inside the row (change counts, a result summary). */
  meta?: ReactNode;
  /** Pulses the icon: the call (or thought) currently in progress. */
  pulse?: boolean;
  /** Open unless the reader chose otherwise (running, failed, streaming thought). */
  open?: boolean;
  /** Controls beside the row, outside its button (e.g. copy output). */
  actions?: ReactNode;
  /** Expanded content drawn by the app, outside the `.bui` scope. */
  detail?: ReactNode;
  /** Upstream-style expanded lines, drawn inside the scope. */
  detailLines?: ToolDetailLine[];
  detailMono?: boolean;
};

/** `file` is the shown name; `id` (the full path) keys the chip and its `diffLines` when names can repeat. */
export type ToolDiff = { id?: string; file: string; add: number; del: number; title?: string };

const diffKey = (diff: ToolDiff) => diff.id ?? diff.file;

export type ToolDiffLine = { text: string; tone: "add" | "del" | "ctx" };

export type ToolChipsLabels = {
  running: string;
  error: string;
  stopped: string;
  denied: string;
  /** "+N" overflow chip and its accessible name. */
  more: (hidden: number) => string;
  moreAria: (hidden: number) => string;
  showDiff: (file: string) => string;
  noPreview: string;
};

const DEFAULT_LABELS: ToolChipsLabels = {
  running: t("Çalışıyor"),
  error: t("Hata"),
  stopped: t("Durduruldu"),
  denied: t("Reddedildi"),
  more: (hidden) => `+${hidden}`,
  moreAria: (hidden) => t("{hidden} dosya daha göster", { hidden }),
  showDiff: (file) => t("{file} değişikliğini göster", { file }),
  noPreview: t("Önizleme yok"),
};

const EASE = "cubic-bezier(0.23, 1, 0.32, 1)";

/* Amadeus: a transcript holds thousands of these rows at rest, and each transformed, positioned or filled-forward
 * element is a layer WebKit walks on every compositing update of the page. So the chevron points right by its path
 * (upstream: the down chevron rotated back), an entrance fills backwards only, and icons stack in a grid cell. */
const CHEVRON = "M9 6l6 6-6 6";

/* Keeps a collapsing body mounted through its close transition and starts an opening one from 0fr. Something open
 * at mount is drawn open at once, so a reloaded chat does not play every transition. */
function usePresence(open: boolean, ms = 300): { mounted: boolean; shown: boolean } {
  const [mounted, setMounted] = useState(open);
  const [shown, setShown] = useState(open);
  useEffect(() => {
    if (open) {
      setMounted(true);
      if (typeof requestAnimationFrame !== "function") { setShown(true); return; }
      let second = 0;
      const first = requestAnimationFrame(() => { second = requestAnimationFrame(() => setShown(true)); });
      return () => { cancelAnimationFrame(first); cancelAnimationFrame(second); };
    }
    setShown(false);
    const timer = setTimeout(() => setMounted(false), ms);
    return () => clearTimeout(timer);
  }, [open, ms]);
  return { mounted: open || mounted, shown: open && shown };
}

/** Folding body shared with Task Rows: stays mounted through the close, opens from 0fr. */
export function Collapse({ open, children }: { open: boolean; children: ReactNode }) {
  const { mounted, shown } = usePresence(open);
  if (!mounted) return null;
  return (
    <div
      className="grid transition-[grid-template-rows,opacity] duration-300"
      style={{ gridTemplateRows: shown ? "1fr" : "0fr", opacity: shown ? 1 : 0, transitionTimingFunction: EASE }}
    >
      <div className="min-h-0 overflow-hidden">{children}</div>
    </div>
  );
}

function StepRow({ row, open, enter, onToggle, copy }: {
  row: ToolStep; open: boolean; enter: boolean; onToggle: () => void; copy: ToolChipsLabels;
}) {
  const failed = row.status === "error" || row.status === "denied";
  const statusWord = row.statusText ?? (row.status === "running" ? copy.running
    : row.status === "error" ? copy.error : row.status === "stopped" ? copy.stopped
      : row.status === "denied" ? copy.denied : "");
  const expandable = row.detail !== undefined || (row.detailLines?.length ?? 0) > 0;
  const RowTag = expandable ? "button" : "div";
  return (
    <div data-tool-step={row.id} data-status={row.status ?? "done"}
      style={enter ? { animation: `fade-up 300ms ${EASE} backwards` } : undefined}>
      {/* the row's controls (`actions`) are app content, so only the button's wrapper carries the scope */}
      <div className="group/tool-row flex min-w-0 items-center gap-1">
        <div className="bui flex min-w-0 flex-1">
        {/* a row with nothing to open is drawn as plain content: not focusable, no button role, no chevron */}
        <RowTag
          {...(expandable ? { type: "button" as const, "aria-expanded": open, onClick: onToggle } : {})}
          className="group/row -mx-[3px] flex h-7 w-[calc(100%+6px)] min-w-0 flex-1 items-center gap-2 rounded-control px-[3px] text-left transition-colors duration-100 hover:bg-hover-2"
        >
          <span className={`grid size-4 shrink-0 place-items-center ${failed ? "text-red" : "text-ink-3"}`}>
            <svg
              aria-hidden width="13" height="13" viewBox="0 0 24 24" fill={row.icon === "think" ? "currentColor" : "none"} stroke="currentColor"
              className={`col-start-1 row-start-1 transition-opacity duration-100 ${expandable ? "group-hover/row:opacity-0" : ""} ${open ? "opacity-0" : ""} ${row.pulse ? "motion-safe:animate-pulse" : ""}`}
            >
              {Icons[row.icon] ?? Icons.tool}
            </svg>
            {expandable && (
              <svg
                aria-hidden width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.2" strokeLinecap="round" strokeLinejoin="round"
                className={`col-start-1 row-start-1 transition-[opacity,transform] duration-150 group-hover/row:opacity-100 group-focus-visible/row:opacity-100 ${open ? "opacity-100" : "opacity-0"}`}
                style={open ? { transform: "rotate(90deg)" } : undefined}
              >
                <path d={CHEVRON} />
              </svg>
            )}
          </span>
          <span className={`shrink-0 text-[13px] font-medium ${failed ? "text-red" : "text-ink"}`}>{row.label}</span>
          {/* the chip is as wide as its text (shrinking to an ellipsis when the row is full) and see-through,
              set off by its hairline only; the spacer after it keeps the status at the row's end */}
          {row.chip && (
            <span
              data-step-chip=""
              title={row.chipTitle ?? row.chip}
              className={`inline-flex h-5.5 w-fit min-w-0 max-w-full ${expandable ? "cursor-pointer" : ""} items-center truncate rounded-chip bg-transparent px-1.5
                text-[12px] text-ink-2 shadow-hairline transition-colors duration-100 hover:bg-hover-2
                ${row.mono ? "font-mono" : ""}`}
            >
              <span className="min-w-0 truncate">{row.chip}</span>
            </span>
          )}
          <span aria-hidden className="flex-1" />
          {row.meta}
          {(statusWord || row.reason) && (
            <span data-step-status="" className={`max-w-[45%] shrink-0 truncate text-[12px] ${failed ? "text-red" : "text-ink-3"}`}
              title={row.reason}>
              {statusWord}{statusWord && row.reason ? " · " : ""}{row.reason}
            </span>
          )}
        </RowTag>
        </div>
        {row.actions}
      </div>

      {/* expanded detail */}
      {expandable && (
        <Collapse open={open}>
          <div className="relative mt-0.5 mb-1 ml-2 py-0.5 pl-3.5">
            <span aria-hidden className="bui pointer-events-none absolute inset-y-0 left-0 border-l border-line" />
            {row.detailLines && row.detailLines.length > 0 ? (
              <div className="bui flex flex-col gap-0.5">
                {row.detailLines.map((line, index) => (
                  <span
                    key={index}
                    className={`truncate text-[12px] leading-[1.6] ${row.detailMono ? "font-mono" : ""} ${line.tone === "add" ? "text-green" : "text-ink-2"}`}
                  >
                    {line.text}
                  </span>
                ))}
              </div>
            ) : row.detail}
          </div>
        </Collapse>
      )}
    </div>
  );
}

/** The file-diff chips under a run: hover or focus a chip for its diff, "+N" shows the rest. */
export function ToolDiffChips({ diffs, diffLines = {}, maxVisible = 3, labels, className }: {
  diffs: ToolDiff[];
  /** Preview lines per chip, keyed like the chips (`id`, else `file`). */
  diffLines?: Record<string, ToolDiffLine[]>;
  maxVisible?: number;
  labels?: Partial<ToolChipsLabels>;
  className?: string;
}) {
  const copy = { ...DEFAULT_LABELS, ...labels };
  const [expanded, setExpanded] = useState(false);
  /* Rendered in a body portal so animated/translated reply wrappers cannot
   * redefine the fixed-position coordinate system. */
  const [preview, setPreview] = useState<{
    /** The previewed chip's key (`id`, else `file`). */
    file: string;
    x: number;
    top?: number;
    bottom?: number;
  } | null>(null);
  const openPreview = (file: string) => (event: React.SyntheticEvent) => {
    const rect = (event.currentTarget as Element).closest("[data-diffchip]")!.getBoundingClientRect();
    const previewHeight = 38 + Math.max(1, diffLines[file]?.length ?? 0) * 19;
    const fitsBelow = rect.bottom + 6 + previewHeight <= window.innerHeight - 12;
    setPreview({
      file,
      x: Math.max(12, Math.min(rect.left, window.innerWidth - 300)),
      ...(fitsBelow
        ? { top: rect.bottom + 6 }
        : { bottom: window.innerHeight - rect.top + 6 }),
    });
  };
  const closePreview = (file: string) => () =>
    setPreview((current) => (current?.file === file ? null : current));
  if (diffs.length === 0) return null;
  const visible = expanded ? diffs : diffs.slice(0, maxVisible);
  const hidden = diffs.length - visible.length;
  const previewDiff = preview ? diffs.find((diff) => diffKey(diff) === preview.file) : undefined;
  const previewLines = preview ? diffLines[preview.file] ?? [] : [];

  return (
    <div data-tool-diffs="" className={`bui flex max-w-full flex-wrap gap-1.5 border-t border-line pt-2.5${className ? ` ${className}` : ""}`}>
      {visible.map((d, i) => (
        <span
          key={diffKey(d)}
          data-diffchip
          className="max-w-full"
          onMouseEnter={openPreview(diffKey(d))}
          onMouseLeave={closePreview(diffKey(d))}
        >
          <button
            type="button"
            aria-expanded={preview?.file === diffKey(d)}
            aria-label={copy.showDiff(d.title ?? d.file)}
            title={d.title}
            onFocus={openPreview(diffKey(d))}
            onBlur={closePreview(diffKey(d))}
            onKeyDown={(event) => { if (event.key === "Escape") setPreview(null); }}
            className="inline-flex h-7 max-w-full items-center gap-2 rounded-chip
              bg-surface px-2 font-mono text-[12px] text-ink shadow-btn
              transition-colors duration-100 hover:bg-hover"
            style={{ animation: `pop-in 250ms ${EASE} ${Math.min(i, 5) * 80}ms backwards` }}
          >
            <span className="min-w-0 truncate">{d.file}</span>
            <span className="shrink-0 text-green tabular-nums">+{d.add}</span>
            {d.del > 0 && <span className="shrink-0 text-red tabular-nums">−{d.del}</span>}
          </button>
        </span>
      ))}
      {hidden > 0 && (
        <button
          type="button"
          aria-label={copy.moreAria(hidden)}
          onClick={() => setExpanded(true)}
          className="inline-flex h-7 items-center rounded-chip px-1.5 font-mono text-[12px] text-ink-3
            underline decoration-transparent underline-offset-2 transition-colors duration-100
            hover:text-ink-2 hover:decoration-current"
          style={{ animation: `fade-in 300ms ease-out ${visible.length * 80}ms backwards` }}
        >
          {copy.more(hidden)}
        </button>
      )}
      {preview && previewDiff && typeof document !== "undefined" && createPortal(
        <div
          data-tool-diff-preview=""
          className="bui fixed z-50 w-72 overflow-hidden rounded-lg bg-surface shadow-overlay"
          style={{
            left: preview.x,
            top: preview.top,
            bottom: preview.bottom,
            animation: `pop-in 160ms ${EASE} both`,
            transformOrigin: preview.top === undefined ? "bottom left" : "top left",
          }}
        >
          <div className="flex items-center justify-between gap-2 border-b border-line px-2.5 py-1.5 font-mono text-[12px]">
            <span className="min-w-0 truncate text-ink-2">{previewDiff.title ?? previewDiff.file}</span>
            <span className="shrink-0 tabular-nums">
              <span className="text-green">+{previewDiff.add}</span>
              {previewDiff.del > 0 && <span className="text-red"> −{previewDiff.del}</span>}
            </span>
          </div>
          <div className="py-1 font-mono text-[12px] leading-[1.8]">
            {previewLines.length === 0 && <div className="px-2.5 text-ink-3">{copy.noPreview}</div>}
            {previewLines.map((line, index) => (
              <div
                key={index}
                className={`flex gap-2 px-2.5 whitespace-pre ${
                  line.tone === "add"
                    ? "bg-green-tint text-green"
                    : line.tone === "del"
                      ? "bg-red-tint text-red"
                      : "text-ink-2"
                }`}
              >
                <span className="w-3 shrink-0 select-none">{line.tone === "add" ? "+" : line.tone === "del" ? "−" : " "}</span>
                <span className="min-w-0 truncate">{line.text}</span>
              </div>
            ))}
          </div>
        </div>,
        document.body,
      )}
    </div>
  );
}

export default function ToolChips({
  steps,
  header,
  headerTone,
  bodyId,
  open: openProp,
  defaultOpen = true,
  onOpenChange,
  diffs = [],
  diffLines,
  after,
  labels,
  className,
  onToggleRow,
}: {
  /** Accepted for gallery/registry parity; ToolChips has no visual variants. */
  variant?: string;
  steps: ToolStep[];
  /** The collapsible run summary. Without it the rows stand alone, always shown. */
  header?: ReactNode;
  headerTone?: "error";
  /** Id for the rows' container, named by the header's aria-controls. */
  bodyId?: string;
  open?: boolean;
  defaultOpen?: boolean;
  onOpenChange?: (open: boolean) => void;
  diffs?: ToolDiff[];
  diffLines?: Record<string, ToolDiffLine[]>;
  /** Drawn after the rows inside the run (e.g. a live activity mark). */
  after?: ReactNode;
  labels?: Partial<ToolChipsLabels>;
  className?: string;
  onToggleRow?: (id: string, open: boolean) => void;
}) {
  const copy = { ...DEFAULT_LABELS, ...labels };
  const [ownOpen, setOwnOpen] = useState(defaultOpen);
  const open = header === undefined ? true : openProp ?? ownOpen;
  /* The reader's own row choices; a row they never touched follows its `open`. */
  const [rowChoice, setRowChoice] = useState<Record<string, boolean>>({});
  /* Rows present at mount (a reloaded chat) appear at once; only rows that arrive later play the entrance. */
  const initialIds = useRef<Set<string> | null>(null);
  if (initialIds.current === null) initialIds.current = new Set(steps.map((row) => row.id));

  const toggleRow = (row: ToolStep) => {
    const next = !(rowChoice[row.id] ?? row.open ?? false);
    setRowChoice((current) => ({ ...current, [row.id]: next }));
    onToggleRow?.(row.id, next);
  };

  const rows = (
    <div className={`flex flex-col gap-1${header === undefined ? "" : " mt-1.5"}`}>
      {steps.map((row) => (
        <StepRow key={row.id} row={row} copy={copy}
          open={rowChoice[row.id] ?? row.open ?? false}
          enter={!initialIds.current!.has(row.id)}
          onToggle={() => toggleRow(row)} />
      ))}
    </div>
  );

  return (
    <div className={`w-full min-w-0${className ? ` ${className}` : ""}`}>
      {/* collapsed run header */}
      {header !== undefined && (
        <div className="bui">
          <button
            type="button"
            aria-expanded={open}
            aria-controls={bodyId}
            onClick={() => {
              const next = !open;
              if (openProp === undefined) setOwnOpen(next);
              onOpenChange?.(next);
            }}
            className={`-mx-1.5 flex w-fit max-w-full items-center gap-1.5 rounded-control px-1.5 py-1 text-[13px] transition-colors duration-100 hover:bg-hover-2 ${headerTone === "error" ? "text-red" : "text-ink-2"}`}
          >
            <svg aria-hidden width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.2" strokeLinecap="round" strokeLinejoin="round" className="shrink-0 transition-transform duration-200" style={open ? { transform: "rotate(90deg)" } : undefined}>
              <path d={CHEVRON} />
            </svg>
            <span className="min-w-0 truncate tabular-nums">{header}</span>
          </button>
        </div>
      )}

      {/* tool call rows */}
      {header === undefined ? (
        <div id={bodyId}>
          {rows}
          {after}
          {diffs.length > 0 && <ToolDiffChips className="mt-2.5" diffs={diffs} diffLines={diffLines} labels={labels} />}
        </div>
      ) : (
        <Collapse open={open}>
          {/* -mx-1 + px-1.5 keeps content at the same x while giving the
              row hover pills room inside this overflow-hidden clip box */}
          <div id={bodyId} className="-mx-1 px-1.5 pb-1">
            {rows}
            {after}
            {diffs.length > 0 && <ToolDiffChips className="mt-2.5" diffs={diffs} diffLines={diffLines} labels={labels} />}
          </div>
        </Collapse>
      )}
    </div>
  );
}
