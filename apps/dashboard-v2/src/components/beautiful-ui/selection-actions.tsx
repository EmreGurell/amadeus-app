"use client";

import {
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
  type KeyboardEvent,
  type ReactNode,
  type RefObject,
} from "react";
import {
  ArrowUp,
  ChevronRight,
  MessageCircleQuestionMark,
  Scissors,
  Smile,
  Sparkles,
  SpellCheck,
} from "@/components/icons";
import { Button } from "./button";
import { t } from "@amadeus/chat-core/i18n";

/* ─────────────────────────────────────────────────────────
 * SELECTION ACTIONS
 * A contextual AI bar attached beneath selected text.
 * The global theme owns its surface; this component only
 * composes existing surface, ink, accent, radius and motion
 * tokens.
 *
 * Amadeus: the host owns the real selection and places the
 * bar (viewport coordinates); an action is handed back to it
 * at once. Upstream's scripted passage and its thinking →
 * streaming → Keep / Discard result are gone.
 * ───────────────────────────────────────────────────────── */

/* A single action offered in the bar. */
export type SelectionAction = {
  id: string;
  label: string;
  icon: ReactNode;
};

/* The action set: `primary` are always visible; `more` reveal on expand. */
export type SelectionActionSet = {
  primary: SelectionAction[];
  more: SelectionAction[];
};

/* Prominent copy strings. */
export type SelectionActionsLabels = {
  toolbar: string;
  placeholder: string;
  send: string;
  more: string;
  fewer: string;
};

/* Where the selection is, in viewport pixels: its horizontal center, the top of its first line and the bottom of
 * its last line. */
export type SelectionAnchor = {
  x: number;
  top: number;
  bottom: number;
};

const DEFAULT_LABELS: SelectionActionsLabels = {
  toolbar: t("Seçim eylemleri"),
  placeholder: t("Ne yapılsın?"),
  send: t("Talimatı gönder"),
  more: t("Daha fazla eylem"),
  fewer: t("Daha az eylem"),
};

const iconProps = {
  size: 14,
  strokeWidth: 1.8,
  "aria-hidden": true,
} as const;

const icons = {
  explain: <MessageCircleQuestionMark {...iconProps} />,
  improve: <Sparkles {...iconProps} />,
  shorten: <Scissors {...iconProps} />,
  tone: <Smile {...iconProps} />,
  grammar: <SpellCheck {...iconProps} />,
  send: <ArrowUp size={16} strokeWidth={2.4} aria-hidden="true" />,
  chevron: <ChevronRight {...iconProps} />,
};

export const DEFAULT_SELECTION_ACTIONS: SelectionActionSet = {
  primary: [
    { id: "explain", label: t("Açıkla"), icon: icons.explain },
    { id: "improve", label: t("İyileştir"), icon: icons.improve },
  ],
  more: [
    { id: "shorten", label: t("Kısalt"), icon: icons.shorten },
    { id: "tone", label: t("Ton"), icon: icons.tone },
    { id: "grammar", label: t("Dil bilgisi"), icon: icons.grammar },
  ],
};

/* bar height + the gap to the selection; below this much room under the selection the bar goes above it */
const BAR_SPACE = 44;
const EDGE = 8;

export type SelectionActionsProps = {
  /** the bar is shown */
  open: boolean;
  /** where the selection is (viewport) */
  anchor: SelectionAnchor | null;
  /** move without the glide (following a scroll) */
  instant?: boolean;
  /** the actions offered in the bar */
  actions?: SelectionActionSet;
  /** prominent copy strings */
  labels?: Partial<SelectionActionsLabels>;
  /** a preset action (its id), or the typed instruction (`id` "custom") */
  onAction: (id: string, instruction?: string) => void;
  /** Esc in the bar */
  onClose: () => void;
  /** the bar's outer element, so the host can tell focus or a press inside it */
  containerRef?: RefObject<HTMLDivElement | null>;
};

function focusables(root: HTMLElement | null): HTMLElement[] {
  if (!root) return [];
  return [...root.querySelectorAll<HTMLElement>("button, input")].filter((element) =>
    !element.closest("[inert]") && !(element as HTMLButtonElement).disabled);
}

export default function SelectionActions({
  open,
  anchor,
  instant = false,
  actions = DEFAULT_SELECTION_ACTIONS,
  labels,
  onAction,
  onClose,
  containerRef,
}: SelectionActionsProps) {
  const copy = { ...DEFAULT_LABELS, ...labels };
  const [prompt, setPrompt] = useState("");
  const [typingWidth, setTypingWidth] = useState<number | null>(null);
  const [expanded, setExpanded] = useState(false);
  const [position, setPosition] = useState<{ x: number; y: number } | null>(null);

  const localRef = useRef<HTMLDivElement>(null);
  const outerRef = containerRef ?? localRef;
  const barRef = useRef<HTMLDivElement>(null);

  /* a closed bar forgets its typed instruction and expansion */
  useEffect(() => {
    if (open) return;
    setPrompt("");
    setTypingWidth(null);
    setExpanded(false);
    setPosition(null);
  }, [open]);

  /* Attach beneath the final selected line, centered on the whole selection; keep the bar inside the window
   * (above the selection when there is no room under it). */
  useLayoutEffect(() => {
    if (!open || !anchor) return;
    const width = barRef.current?.getBoundingClientRect().width ?? 0;
    const half = width / 2;
    const x = Math.round(Math.min(Math.max(anchor.x, half + EDGE), window.innerWidth - half - EDGE));
    const below = anchor.bottom + EDGE;
    const y = Math.round(below + BAR_SPACE > window.innerHeight ? anchor.top - BAR_SPACE : below);
    setPosition((current) => current && current.x === x && current.y === y ? current : { x, y });
  }, [anchor, open, expanded, typingWidth]);

  const run = (id: string, instruction?: string) => {
    setExpanded(false);
    onAction(id, instruction);
  };

  const visible = open && position !== null;
  const hasPrompt = prompt.trim().length > 0;

  /* arrows move between the bar's controls (a toolbar); Esc closes it */
  const onKeyDown = (event: KeyboardEvent<HTMLDivElement>) => {
    if (event.key === "Escape") {
      event.preventDefault();
      event.stopPropagation();
      onClose();
      return;
    }
    if (event.key !== "ArrowLeft" && event.key !== "ArrowRight") return;
    const target = event.target as HTMLElement;
    if (target instanceof HTMLInputElement && target.value) return;
    const items = focusables(barRef.current);
    const index = items.indexOf(target);
    if (index < 0) return;
    event.preventDefault();
    items[(index + (event.key === "ArrowRight" ? 1 : -1) + items.length) % items.length]?.focus();
  };

  return (
    <div
      ref={outerRef}
      className="bui fixed top-0 left-0 z-50"
      data-selection-actions-bar=""
      hidden={!open}
      style={{
        transform: `translate3d(${position?.x ?? 0}px, ${position?.y ?? 0}px, 0) translateX(-50%)`,
        transition: instant
          ? "opacity 180ms ease-out"
          : "transform 320ms cubic-bezier(0.77,0,0.175,1), opacity 180ms ease-out",
        opacity: visible ? 1 : 0,
        pointerEvents: visible ? "auto" : "none",
        willChange: "transform",
      }}
      /* a press on the bar must not take the selection away (the instruction field takes focus normally) */
      onMouseDown={(event) => { if (!(event.target instanceof HTMLInputElement)) event.preventDefault(); }}
      onKeyDown={onKeyDown}
    >
      {/* A 36px pill wraps 28px controls at a 4px inset. The controls
          resolve to a 14px radius, preserving the concentric curve. */}
      <div
        ref={barRef}
        role="toolbar"
        aria-label={copy.toolbar}
        className="flex h-9 w-fit max-w-[calc(100vw-48px)] items-center justify-center gap-0.5 overflow-hidden rounded-full bg-surface p-1 font-sans font-normal text-ink shadow-overlay"
        style={{
          width: hasPrompt && typingWidth ? typingWidth : undefined,
          ...(visible
            ? {
                animation:
                  "pop-in 220ms cubic-bezier(0.23,1,0.32,1) both",
              }
            : {}),
        }}
      >
        <div
          className="flex w-fit shrink-0 items-center justify-center gap-0.5"
          style={{
            width: hasPrompt && typingWidth ? typingWidth - 8 : undefined,
          }}
        >
          <div
            className="flex min-w-0 items-center overflow-hidden transition-[max-width,opacity,transform] duration-400"
            inert={expanded}
            style={{
              maxWidth: expanded
                ? 0
                : hasPrompt && typingWidth
                  ? typingWidth - 40
                  : 145,
              opacity: expanded ? 0 : 1,
              transform: expanded ? "translateX(-8px)" : "translateX(0)",
              transitionTimingFunction: "cubic-bezier(0.23,1,0.32,1)",
            }}
          >
            <form
              className="flex h-7 shrink-0 items-center transition-[width] duration-400"
              style={{
                width:
                  hasPrompt && typingWidth ? typingWidth - 40 : 145,
                transitionTimingFunction: "cubic-bezier(0.23,1,0.32,1)",
              }}
              onSubmit={(event) => {
                event.preventDefault();
                if (hasPrompt) run("custom", prompt.trim());
              }}
            >
              <input
                value={prompt}
                onChange={(event) => {
                  const next = event.target.value;
                  if (!prompt.trim() && next.trim()) {
                    setTypingWidth(
                      Math.ceil(
                        barRef.current?.getBoundingClientRect().width ??
                          0,
                      ),
                    );
                  } else if (!next.trim()) {
                    setTypingWidth(null);
                  }
                  setPrompt(next);
                }}
                aria-label={copy.placeholder}
                placeholder={copy.placeholder}
                className="h-7 w-full bg-transparent pr-2.5 pl-3 text-[13px] text-ink placeholder:text-ink-3"
              />
            </form>
          </div>

          <div
            className="flex min-w-0 items-center gap-0.5 overflow-hidden transition-[max-width,opacity,transform] duration-400"
            inert={hasPrompt}
            style={{
              maxWidth: hasPrompt ? 0 : expanded ? 462 : 224,
              opacity: hasPrompt ? 0 : 1,
              transform: hasPrompt ? "translateX(-8px)" : "translateX(0)",
              transitionTimingFunction: "cubic-bezier(0.23,1,0.32,1)",
            }}
          >
            {!expanded && (
              <span className="mx-1 h-4 w-px shrink-0 bg-line-strong" />
            )}
            {actions.primary.map((item) => (
              <Button
                key={item.id}
                type="button"
                variant="quiet"
                size="xs"
                className="shrink-0"
                data-selection-action={item.id}
                onClick={() => run(item.id)}
              >
                {item.icon}
                {item.label}
              </Button>
            ))}

            <div
              className="flex min-w-0 items-center gap-0.5 overflow-hidden transition-[max-width,opacity,margin] duration-400"
              inert={!expanded}
              style={{
                maxWidth: expanded ? 262 : 0,
                opacity: expanded ? 1 : 0,
                marginLeft: expanded ? 2 : 0,
                transitionTimingFunction: "cubic-bezier(0.23,1,0.32,1)",
              }}
            >
            {actions.more.map((item) => (
              <Button
                key={item.id}
                type="button"
                variant="quiet"
                size="xs"
                className="shrink-0"
                data-selection-action={item.id}
                onClick={() => run(item.id)}
              >
                {item.icon}
                {item.label}
              </Button>
            ))}
            </div>

            <span className="mx-0.5 h-4 w-px shrink-0 bg-line" />
            <button
              type="button"
              aria-label={expanded ? copy.fewer : copy.more}
              aria-expanded={expanded}
              onClick={() => setExpanded((value) => !value)}
              className="flex size-7 shrink-0 items-center justify-center rounded-full text-ink transition-[background-color,transform] duration-200 hover:bg-hover active:scale-[0.96]"
            >
              <span
                className="flex transition-transform duration-400"
                style={{
                  transform: expanded ? "rotate(180deg)" : "rotate(0deg)",
                  transitionTimingFunction: "cubic-bezier(0.23,1,0.32,1)",
                }}
              >
                {icons.chevron}
              </span>
            </button>
          </div>

          <div
            className="flex min-w-0 items-center overflow-hidden transition-[max-width,opacity,transform] duration-400"
            inert={!hasPrompt}
            style={{
              maxWidth: hasPrompt ? 30 : 0,
              opacity: hasPrompt ? 1 : 0,
              transform: hasPrompt ? "scale(1)" : "scale(0.88)",
              transitionTimingFunction: "cubic-bezier(0.23,1,0.32,1)",
            }}
          >
            <button
              type="button"
              aria-label={copy.send}
              onClick={() => { if (hasPrompt) run("custom", prompt.trim()); }}
              className="flex size-7 shrink-0 items-center justify-center rounded-full bg-ink text-surface transition-[opacity,transform] duration-200 active:scale-[0.94]"
            >
              {icons.send}
            </button>
          </div>
        </div>
      </div>
    </div>
  );
}
