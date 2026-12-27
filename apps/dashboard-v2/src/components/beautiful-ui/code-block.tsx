"use client";

import { useCallback, useEffect, useRef, useState, type ReactNode } from "react";
import { t as tr } from "@amadeus/chat-core/i18n";

/* ─────────────────────────────────────────────────────────
 * CODE BLOCK
 * A light editor panel with two versions (switch in the card):
 *   · Code — a line-numbered listing
 *   · Diff — a unified diff: old/new gutters, a green/red accent
 *     bar and row tint, plus word-level add/del highlights.
 * Both share syntax coloring, insets, and wrapping behavior.
 * ───────────────────────────────────────────────────────── */

/* A single run of code within a diff row; `change` tints it as an add/del. */
export type CodePiece = { text: string; change?: "add" | "del" };
/* One row of a unified diff: old/new line numbers, its kind, and its pieces. */
export type DiffRow = {
  old: number | null;
  cur: number | null;
  /* "meta": a hunk header or a notice ("… 12 satır daha"): dim, unnumbered, not counted. */
  type: "ctx" | "add" | "del" | "meta";
  pieces: CodePiece[];
};
/* Draws one run of code; `line` is the row index in the listing. */
export type CodeHighlighter = (text: string, line: number) => ReactNode;
/* Prominent copy strings on the code block. */
export type CodeBlockLabels = { copy: string; copied: string };

// Back-compat internal aliases for the local component signatures.
type Piece = CodePiece;

const HATCH = "repeating-linear-gradient(45deg, var(--red) 0, var(--red) 1.5px, transparent 1.5px, transparent 3px)";

/* light syntax coloring — keywords/imports/conditionals, functions, strings & numbers */
const KEYWORDS = new Set(["import", "from", "export", "default", "async", "function", "const", "let", "var", "await", "return", "if", "else", "for", "while", "new", "throw", "try", "catch", "null", "true", "false", "undefined"]);
const TOKEN = /("(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|`[^`]*`|\b\d+(?:\.\d+)?\b|\b(?:import|from|export|default|async|function|const|let|var|await|return|if|else|for|while|new|throw|try|catch|null|true|false|undefined)\b|[A-Za-z_$][\w$]*(?=\s*\())/g;

function highlight(text: string): ReactNode[] {
  const nodes: ReactNode[] = [];
  let last = 0;
  let k = 0;
  for (const m of text.matchAll(TOKEN)) {
    const idx = m.index ?? 0;
    const t = m[0];
    if (idx > last) nodes.push(<span key={k++}>{text.slice(last, idx)}</span>);
    let color: string;
    let weight: number | undefined;
    if (/^["'`]/.test(t) || /^\d/.test(t)) color = "var(--orange)"; // string / number
    else if (KEYWORDS.has(t)) color = "var(--accent-ink)"; // keyword / import / conditional
    else { color = "var(--ink)"; weight = 500; } // function call
    nodes.push(<span key={k++} style={{ color, fontWeight: weight }}>{t}</span>);
    last = idx + t.length;
  }
  if (last < text.length) nodes.push(<span key={k++}>{text.slice(last)}</span>);
  return nodes;
}

function Pieces({ pieces, line, paint }: { pieces: Piece[]; line: number; paint: CodeHighlighter }) {
  return (
    <>
      {pieces.map((p, i) => {
        if (p.change) {
          const add = p.change === "add";
          return (
            <span
              key={i}
              className="rounded-[3px]"
              style={{
                background: `color-mix(in srgb, var(--${add ? "added" : "red"}) 18%, transparent)`,
                padding: "0 2px",
                margin: "0 -1px",
                boxDecorationBreak: "clone",
                WebkitBoxDecorationBreak: "clone",
              }}
            >
              {paint(p.text, line)}
            </span>
          );
        }
        return <span key={i}>{paint(p.text, line)}</span>;
      })}
    </>
  );
}

function FileIcon() {
  return (
    <svg aria-hidden width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" className="shrink-0 text-ink-3">
      <path d="M17.25 6.75 22.5 12l-5.25 5.25m-10.5 0L1.5 12l5.25-5.25m7.5-3-4.5 16.5" />
    </svg>
  );
}

const DEFAULT_LABELS: CodeBlockLabels = { copy: tr("Kopyala"), copied: tr("Kopyalandı") };
const plain: CodeHighlighter = (text) => text;
/* Gutter wide enough for the largest line number (20px upstream, which fits two digits). */
const gutterWidth = (largest: number) => Math.max(20, String(largest).length * 7 + 6);

export type CodeBlockProps = {
  /** Which view to render — "Code" (line-numbered listing) or "Diff". */
  variant?: string;
  /** The lines shown in the Code view. */
  lines?: string[];
  /** Raw text placed on the clipboard by Copy. Defaults to `lines` joined (Code) or the diff rows (Diff). */
  code?: string;
  /** The unified-diff rows shown in the Diff view. */
  diff?: DiffRow[];
  /** Filename shown in the header. */
  filename?: string;
  /** Language shown after the filename, dimmed. */
  language?: string;
  /** Draws a run of code. Defaults to the built-in light coloring; `false` draws plain text. */
  highlight?: CodeHighlighter | false;
  /** Line numbers in the Code view (default on). */
  lineNumbers?: boolean;
  /** Dim unnumbered rows after the listing (truncation notices). */
  notices?: string[];
  /** The Diff view's +/− counter; defaults to the add/del rows shown (a truncated diff passes the full counts). */
  stats?: { add: number; del: number };
  /** Card classes; replaces the upstream `max-w-105`. */
  className?: string;
  /** Extra classes on the body, e.g. a max height with scrolling. */
  bodyClassName?: string;
  /** Prominent copy strings. */
  labels?: Partial<CodeBlockLabels>;
  /** Called with the copied text after a successful copy. */
  onCopy?: (text: string) => void;
};

function CopyButton({ raw, filename, labels, onCopy }: {
  raw: string; filename: string; labels: CodeBlockLabels; onCopy?: (text: string) => void;
}) {
  const [copied, setCopied] = useState(false);
  const timer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  useEffect(() => () => clearTimeout(timer.current), []);
  const copy = useCallback(() => {
    if (!navigator.clipboard?.writeText) return;
    navigator.clipboard.writeText(raw).then(() => {
      setCopied(true);
      onCopy?.(raw);
      clearTimeout(timer.current);
      timer.current = setTimeout(() => setCopied(false), 1500);
    }).catch((error: unknown) => console.warn(`${filename} kopyalanamadı:`, error));
  }, [raw, filename, onCopy]);
  return (
    <button
      type="button"
      aria-label={`${filename} · ${labels.copy}`}
      onClick={copy}
      className={`-mr-1 flex h-6 shrink-0 items-center gap-1 rounded-sm px-1.5 text-[12px]
        font-medium transition-colors duration-100 hover:bg-hover
        ${copied ? "text-green" : "text-ink-3 hover:text-ink"}`}
    >
      {copied ? (
        <svg aria-hidden width="11" height="11" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="3" strokeLinecap="round" strokeLinejoin="round"><path d="M20 6L9 17l-5-5" /></svg>
      ) : (
        <svg aria-hidden width="11" height="11" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round"><rect x="9" y="9" width="12" height="12" rx="2.5" /><path d="M5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1" /></svg>
      )}
      <span aria-live="polite">{copied ? labels.copied : labels.copy}</span>
    </button>
  );
}

const diffMarker = (type: DiffRow["type"]) => type === "add" ? "+" : type === "del" ? "-" : type === "ctx" ? " " : "";

export default function CodeBlock({
  variant = "Code",
  lines = [],
  code,
  diff = [],
  filename = "",
  language,
  highlight: paintProp,
  lineNumbers = true,
  notices = [],
  stats,
  className,
  bodyClassName,
  labels,
  onCopy,
}: CodeBlockProps) {
  const isDiff = variant === "Diff";
  const text = { ...DEFAULT_LABELS, ...labels };
  const paint: CodeHighlighter = paintProp === false ? plain : paintProp ?? highlight;
  const raw = code ?? (isDiff
    ? diff.map((r) => `${diffMarker(r.type)}${r.pieces.map((p) => p.text).join("")}`).join("\n")
    : lines.join("\n"));

  const added = stats?.add ?? diff.filter((r) => r.type === "add").length;
  const removed = stats?.del ?? diff.filter((r) => r.type === "del").length;
  const largest = isDiff ? Math.max(0, ...diff.map((r) => Math.max(r.old ?? 0, r.cur ?? 0))) : lines.length;
  const gutter = lineNumbers ? gutterWidth(largest) : 0;
  const columns = { gridTemplateColumns: `${gutter}px minmax(0,1fr)` };

  return (
    <div className={`w-full overflow-hidden rounded-card bg-surface shadow-card ${className ?? "max-w-105"}`}>
      {/* header — file · (diff stat | copy) */}
      <div className="flex h-11 items-center gap-2 border-b border-line px-4 text-[13px]">
        <span className="inline-flex min-w-0 items-center gap-[7px]">
          <FileIcon />
          <span className="truncate font-mono leading-none text-ink">{filename}</span>
          {language && <span className="shrink-0 font-mono leading-none text-ink-3">{language}</span>}
        </span>

        {isDiff && (
          <span className="ml-auto inline-flex items-center gap-2 font-mono text-[12px] leading-none tabular-nums">
            <span className="text-added">+{added}</span>
            <span className="text-red">-{removed}</span>
          </span>
        )}
        <span className={isDiff ? "inline-flex" : "ml-auto inline-flex"}>
          <CopyButton raw={raw} filename={filename} labels={text} onCopy={onCopy} />
        </span>
      </div>

      {/* body — equal 12px inset on top / left / right; lines wrap */}
      <div className={`py-3 font-mono text-[13px] leading-[1.65] text-ink-2${bodyClassName ? ` ${bodyClassName}` : ""}`}>
        {isDiff ? (
          <div className="relative">
            <span className="pointer-events-none absolute inset-y-0 w-px bg-line" style={{ left: gutter }} />
            {diff.map((r, i) => {
              const add = r.type === "add";
              const del = r.type === "del";
              const meta = r.type === "meta";
              // one gutter column: removals keep the old number, additions/context show the new one; without
              // numbers (an excerpt) the gutter carries the +/− sign
              const num = del ? r.old : r.cur;
              const hasNumber = typeof num === "number";
              return (
                <div
                  key={i}
                  data-diff-row={r.type}
                  className={`relative grid items-start
                    ${add ? "bg-added/15" : del ? "bg-red-tint" : ""}`}
                  style={columns}
                >
                  {(add || del) && (
                    <span className="absolute inset-y-0 left-0 w-[3px]" style={{ background: add ? "var(--added)" : HATCH }} />
                  )}
                  <span aria-hidden={!hasNumber || undefined} className={`select-none text-center text-[12px] ${add ? "text-added" : del ? "text-red" : "text-ink-3"}`}>
                    {hasNumber ? num : add ? "+" : del ? "−" : ""}
                  </span>
                  <code className={`pr-3 pl-1 break-words whitespace-pre-wrap${meta ? " text-ink-3" : ""}`}>
                    {meta ? r.pieces.map((p) => p.text).join("") : <Pieces pieces={r.pieces} line={i} paint={paint} />}
                  </code>
                </div>
              );
            })}
            {notices.map((notice, i) => (
              <div key={`notice-${i}`} data-diff-row="meta" className="grid items-start" style={columns}>
                <span />
                <span className="pr-3 pl-1 text-ink-3">{notice}</span>
              </div>
            ))}
          </div>
        ) : (
          <div className="relative">
            {lineNumbers && <span className="pointer-events-none absolute inset-y-0 w-px bg-line" style={{ left: gutter }} />}
            {lines.map((line, i) => (
              <div key={i} className="grid items-start" style={columns}>
                <span className="select-none text-center text-[12px] text-ink-3">{lineNumbers ? i + 1 : ""}</span>
                <code className="pr-3 pl-1 break-words whitespace-pre-wrap">{paint(line, i)}</code>
              </div>
            ))}
            {notices.map((notice, i) => (
              <div key={`notice-${i}`} className="grid items-start" style={columns}>
                <span />
                <span className="pr-3 pl-1 text-ink-3">{notice}</span>
              </div>
            ))}
          </div>
        )}
      </div>
    </div>
  );
}
