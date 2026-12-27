"use client";

import { useEffect, useId, useRef, useState, type MouseEvent, type ReactNode } from "react";
import { t } from "@amadeus/chat-core/i18n";

/* ─────────────────────────────────────────────────────────
 * STREAMING TEXT
 * Words resolve out of blur, inline citations appear in
 * context, then actions and follow-up prompts become usable.
 *
 * Amadeus: the body is the host's own content (the app passes
 * its Markdown renderer, which draws the word reveal and the
 * caret); this component draws the answer's frame around it:
 * the action icons, the source stack and list, the follow-ups.
 * ───────────────────────────────────────────────────────── */

/* one cited source rendered as an inline chip and in the sources list */
export type StreamingSource = {
  /** the page title, or the address when there is none */
  name: string;
  /** the host, shown in the chip and the list and used for the monogram */
  domain: string;
  href: string;
};

/* a source has no image: its avatar is a monogram of the host's first letter, colored by the host, so no favicon
 * service is ever asked */
function sourceInitial(domain: string): string {
  const host = domain.replace(/^www\./i, "");
  return (host.match(/[\p{L}\p{N}]/u)?.[0] ?? "?").toUpperCase();
}

function sourceHue(domain: string): number {
  let hash = 0;
  for (const char of domain.toLowerCase()) hash = (hash * 31 + char.codePointAt(0)!) >>> 0;
  return hash % 360;
}

export function SourceAvatar({ source, className }: { source: StreamingSource; className: string }) {
  return (
    <span
      aria-hidden="true"
      data-source-avatar=""
      className={`source-avatar inline-flex shrink-0 items-center justify-center font-sans font-semibold
        leading-none text-white ${className}`}
      style={{ background: `oklch(0.56 0.11 ${sourceHue(source.domain)})` }}
    >
      {sourceInitial(source.domain)}
    </span>
  );
}

/* the inline citation chip; `animate` plays the pop-in (a chip that arrives while the answer streams) */
export function SourceChip({ source, onOpen, animate = false }: {
  source?: StreamingSource;
  onOpen?: (source: StreamingSource, anchor?: Element) => void;
  animate?: boolean;
}) {
  if (!source) return null;
  return (
    <a
      href={source.href}
      target="_blank"
      rel="noreferrer"
      title={source.name === source.href ? source.href : `${source.name} · ${source.href}`}
      data-source-chip=""
      onClick={onOpen ? (event: MouseEvent<HTMLAnchorElement>) => { event.preventDefault(); onOpen(source, event.currentTarget); } : undefined}
      className="bui ml-0 mr-1 inline-flex h-4.5 translate-y-[-1px] items-center gap-1 rounded-sm
        bg-inset pr-[3px] pl-[3px] align-middle font-mono text-[12px] text-ink-2 no-underline shadow-hairline
        transition-colors duration-150 hover:bg-hover hover:text-ink"
      style={animate ? { animation: "pop-in 250ms cubic-bezier(0.23,1,0.32,1) both" } : undefined}
    >
      <SourceAvatar source={source} className="size-3 rounded-[3px] text-[7.5px]" />
      <span>{source.domain}</span>
    </a>
  );
}

export type StreamingActionIcon = "copy" | "retry";

export type StreamingAction = {
  key: string;
  icon: StreamingActionIcon;
  label: string;
  onClick: () => void | Promise<void>;
  /** shown in place of the label for a moment after a successful click (the copy confirmation) */
  doneLabel?: string;
};

const ACTION_ICONS: Record<StreamingActionIcon | "done", ReactNode> = {
  copy: <g><rect x="9" y="9" width="12" height="12" rx="2.5" /><path d="M5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1" /></g>,
  retry: <path d="M21 12a9 9 0 1 1-2.64-6.36M21 3v6h-6" />,
  done: <path d="M20 6 9 17l-5-5" />,
};

const DONE_MS = 1500;

function ActionButton({ action }: { action: StreamingAction }) {
  const [done, setDone] = useState(false);
  const timer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  useEffect(() => () => clearTimeout(timer.current), []);
  const label = done && action.doneLabel ? action.doneLabel : action.label;
  return (
    <button
      type="button"
      aria-label={label}
      title={label}
      data-streaming-action={action.key}
      onClick={() => {
        void Promise.resolve()
          .then(action.onClick)
          .then(() => {
            if (!action.doneLabel) return;
            setDone(true);
            clearTimeout(timer.current);
            timer.current = setTimeout(() => setDone(false), DONE_MS);
          })
          .catch(() => undefined);
      }}
      className="flex size-6 items-center justify-center rounded-sm text-ink-3
        transition-colors duration-100 hover:bg-hover-2 hover:text-ink-2"
    >
      <svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
        {done && action.doneLabel ? ACTION_ICONS.done : ACTION_ICONS[action.icon]}
      </svg>
    </button>
  );
}

/* a second fold beside the sources: the context the answer used (the app's Context Cards) */
export type StreamingContext = {
  /** the toggle's text, e.g. "3 parça kullanıldı" */
  label: string;
  /** the folded content; mounted on first open, so its entrance plays when the reader opens it */
  children: ReactNode;
};

export type StreamingLabels = {
  /** label on the collapsed sources toggle; receives the count */
  sources: (count: number) => string;
  /** heading above the follow-up prompts */
  followUps: string;
};

const DEFAULT_LABELS: StreamingLabels = {
  sources: (count) => t("{count} kaynak", { count }),
  followUps: t("Takip soruları"),
};

/* the avatar stack shows this many sources; the list holds them all */
const STACK_MAX = 4;

export default function StreamingText({
  children,
  ready = true,
  actions = [],
  meta,
  sources = [],
  onOpenSource,
  followUps = [],
  onFollowUp,
  context,
  labels,
  className,
}: {
  /** the answer body (the app's Markdown), drawn as is */
  children?: ReactNode;
  /** the answer is complete: actions, meta and follow-ups show (upstream `done`) */
  ready?: boolean;
  /** icon actions on the row under the answer, shown once ready */
  actions?: StreamingAction[];
  /** trailing text on the action row (the turn summary), shown once ready */
  meta?: ReactNode;
  /** cited sources shown in the avatar stack and the expanded list */
  sources?: StreamingSource[];
  /** opens a source (the list rows); without it they are plain links */
  onOpenSource?: (source: StreamingSource, anchor?: Element) => void;
  /** follow-up prompt suggestions shown once ready; nothing is drawn without them or without `onFollowUp` */
  followUps?: string[];
  /** fired when a follow-up prompt is chosen */
  onFollowUp?: (text: string, index: number) => void;
  /** the context the answer used, folded beside the sources; shown while the answer streams, like the sources */
  context?: StreamingContext;
  /** prominent copy strings */
  labels?: Partial<StreamingLabels>;
  className?: string;
}) {
  const l = { ...DEFAULT_LABELS, ...labels };
  const [sourcesOpen, setSourcesOpen] = useState(false);
  const [contextOpen, setContextOpen] = useState(false);
  const [contextMounted, setContextMounted] = useState(false);
  const listId = useId();
  const contextId = useId();
  // The footer fades in only when the answer finishes while it is on screen; a reloaded answer draws it at once.
  const streamedHere = useRef(!ready);
  if (!ready) streamedHere.current = true;
  const reveal = ready && streamedHere.current ? { animation: "fade-in 400ms ease-out both" } : undefined;
  const showActions = ready && (actions.length > 0 || meta != null);
  const showFollowUps = ready && followUps.length > 0 && Boolean(onFollowUp);
  const hasSources = sources.length > 0;
  const hasContext = Boolean(context);

  return (
    <div className={className ? `w-full ${className}` : "w-full"} data-streaming-text="">
      {children}

      {(showActions || hasSources || hasContext) && (
        <div className="bui mt-2 flex min-h-7 flex-wrap items-center gap-0.5" data-streaming-actions="">
          {ready && actions.length > 0 && (
            <span className="flex items-center gap-0.5" style={reveal}>
              {actions.map((action) => <ActionButton key={action.key} action={action} />)}
            </span>
          )}
          {hasSources && (
            <button
              type="button"
              aria-expanded={sourcesOpen}
              aria-controls={listId}
              onClick={() => setSourcesOpen((current) => !current)}
              className="ml-1.5 flex items-center gap-1.5 rounded-sm px-1 py-0.5 text-left transition-colors duration-150 hover:bg-hover"
            >
              <span className="flex -space-x-1">
                {sources.slice(0, STACK_MAX).map((source) => (
                  <SourceAvatar
                    key={source.href}
                    source={source}
                    className="size-3.5 rounded-full text-[11px] shadow-[0_0_0_1.5px_var(--canvas)]"
                  />
                ))}
              </span>
              <span className="text-[12px] text-ink-2">{l.sources(sources.length)}</span>
            </button>
          )}
          {context && (
            <button
              type="button"
              aria-expanded={contextOpen}
              aria-controls={contextId}
              data-streaming-context-toggle=""
              onClick={() => { setContextMounted(true); setContextOpen((current) => !current); }}
              className="ml-1.5 flex items-center gap-1.5 rounded-sm px-1 py-0.5 text-left transition-colors duration-150 hover:bg-hover"
            >
              <svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="var(--ink-3)" strokeWidth="2.2" strokeLinecap="round" aria-hidden="true"><path d="M4 6h16M4 12h16M4 18h10" /></svg>
              <span className="text-[12px] text-ink-2">{context.label}</span>
            </button>
          )}
          {ready && meta != null && (
            <span className="ml-auto pl-2 text-[12px] text-ink-3" style={reveal}>{meta}</span>
          )}
        </div>
      )}

      {hasSources && (
        <div
          className="bui grid transition-[grid-template-rows,opacity] duration-300"
          style={{
            gridTemplateRows: sourcesOpen ? "1fr" : "0fr",
            opacity: sourcesOpen ? 1 : 0,
            transitionTimingFunction: "cubic-bezier(0.23, 1, 0.32, 1)",
          }}
        >
          <div className="overflow-hidden" id={listId} inert={!sourcesOpen}>
            <div className="mt-1.5 flex flex-col rounded-lg bg-inset p-1 shadow-hairline">
              {sources.map((source) => (
                <a
                  key={source.href}
                  href={source.href}
                  target="_blank"
                  rel="noreferrer"
                  title={source.href}
                  onClick={onOpenSource ? (event) => { event.preventDefault(); onOpenSource(source, event.currentTarget); } : undefined}
                  className="flex min-w-0 items-center gap-2 rounded-sm px-1.5 py-1 text-[12px] text-ink-2 transition-colors duration-150 hover:bg-hover hover:text-ink"
                >
                  <SourceAvatar source={source} className="size-4 rounded-[4px] text-[11px]" />
                  <span className="min-w-0 truncate"><span className="animated-underline">{source.name}</span></span>
                  <span className="ml-auto shrink-0 pl-2 font-mono text-[12px] text-ink-3">{source.domain}</span>
                </a>
              ))}
            </div>
          </div>
        </div>
      )}

      {context && (
        <div
          className="bui grid transition-[grid-template-rows,opacity] duration-300"
          style={{
            gridTemplateRows: contextOpen ? "1fr" : "0fr",
            opacity: contextOpen ? 1 : 0,
            transitionTimingFunction: "cubic-bezier(0.23, 1, 0.32, 1)",
          }}
        >
          <div className="overflow-hidden" id={contextId} inert={!contextOpen} data-streaming-context="">
            {contextMounted && <div className="mt-1 p-0.5">{context.children}</div>}
          </div>
        </div>
      )}

      {/* follow-ups */}
      {showFollowUps && (
        <div className="bui mt-2.5" style={reveal} data-streaming-follow-ups="">
          <p className="text-[12px] font-medium text-ink-2">{l.followUps}</p>
          <div className="mt-0.5 flex flex-col">
            {followUps.map((text, i) => (
              <button
                type="button"
                key={text}
                onClick={() => onFollowUp?.(text, i)}
                className="-mx-1.5 flex items-center gap-2 rounded-sm border-b border-line
                  px-1.5 py-1.5 text-left text-[13px] text-ink transition-colors
                  duration-100 hover:bg-hover-2"
                style={streamedHere.current
                  ? { animation: `fade-up 350ms cubic-bezier(0.23,1,0.32,1) ${i * 90}ms both` }
                  : undefined}
              >
                <svg width="11" height="11" viewBox="0 0 24 24" fill="none" stroke="var(--ink-3)" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" className="shrink-0" aria-hidden="true">
                  <path d="M9 10l-5 5 5 5" />
                  <path d="M20 4v7a4 4 0 0 1-4 4H4" />
                </svg>
                {text}
              </button>
            ))}
          </div>
        </div>
      )}
    </div>
  );
}
