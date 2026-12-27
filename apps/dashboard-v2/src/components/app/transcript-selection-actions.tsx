import { useCallback, useEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";
import SelectionActions, { type SelectionAnchor } from "@/components/beautiful-ui/selection-actions";
import { isUsableSelection, selectionPrompt, type SelectionActionId } from "@/lib/selection-prompt";

// The Selection Actions bar over the chat transcript. A real selection inside a reply's text or a user message
// (elements marked `data-selection-actions`) offers it; code blocks, tool panels and terminals are not marked or are
// excluded below, as copying is enough there. The bar never touches the selection itself, so Cmd+C and the context
// menu work as before.

export const SELECTION_REGION = "data-selection-actions";
const EXCLUDED = "pre, [data-streamdown^='code-block'], [data-streamdown='mermaid'], [data-tool-step], [data-context-cards], button, input, textarea";
const ACTIONS = new Set<SelectionActionId>(["explain", "improve", "shorten", "tone", "grammar"]);
const KEYBOARD_SETTLE_MS = 120;

interface CapturedSelection {
  text: string;
  range: Range;
  region: HTMLElement;
}

function elementOf(node: Node): Element | null {
  return node instanceof Element ? node : node.parentElement;
}

export function readTranscriptSelection(scope: HTMLElement): CapturedSelection | null {
  const selection = document.getSelection();
  if (!selection || selection.isCollapsed || selection.rangeCount === 0) return null;
  const range = selection.getRangeAt(0);
  const region = elementOf(range.commonAncestorContainer)?.closest<HTMLElement>(`[${SELECTION_REGION}]`);
  if (!region || !scope.contains(region)) return null;
  if ([range.startContainer, range.endContainer].some((node) => elementOf(node)?.closest(EXCLUDED))) return null;
  const text = selection.toString();
  if (!isUsableSelection(text)) return null;
  return { text, range: range.cloneRange(), region };
}

function scrollParent(element: HTMLElement): HTMLElement | null {
  for (let node = element.parentElement; node; node = node.parentElement) {
    const { overflowY } = getComputedStyle(node);
    if (overflowY === "auto" || overflowY === "scroll") return node;
  }
  return null;
}

// Where the selection is now, or null when it has scrolled out of its transcript's view.
function anchorOf(captured: CapturedSelection): SelectionAnchor | null {
  const lines = [...captured.range.getClientRects()].filter((rect) => rect.width > 0 || rect.height > 0);
  const bounds = captured.range.getBoundingClientRect();
  const last = lines.at(-1) ?? bounds;
  const viewport = scrollParent(captured.region)?.getBoundingClientRect();
  if (viewport && (last.bottom < viewport.top || bounds.top > viewport.bottom)) return null;
  return { x: bounds.left + bounds.width / 2, top: bounds.top, bottom: last.bottom };
}

function isEditable(element: Element | null): boolean {
  return Boolean(element && (element instanceof HTMLInputElement || element instanceof HTMLTextAreaElement
    || (element instanceof HTMLElement && element.isContentEditable)));
}

export function TranscriptSelectionActions({ onSend }: {
  // Sends a message to the chat (its normal send path; while a turn runs, its queue rule).
  onSend: (text: string) => void;
}) {
  const markerRef = useRef<HTMLSpanElement>(null);
  const barRef = useRef<HTMLDivElement | null>(null);
  const capturedRef = useRef<CapturedSelection | null>(null);
  const draggingRef = useRef(false);
  const returnFocusRef = useRef<HTMLElement | null>(null);
  const settleTimer = useRef<number | undefined>(undefined);
  const frame = useRef<number | undefined>(undefined);
  const [open, setOpen] = useState(false);
  const [anchor, setAnchor] = useState<SelectionAnchor | null>(null);
  const [instant, setInstant] = useState(false);

  const close = useCallback(() => {
    capturedRef.current = null;
    setOpen(false);
    setAnchor(null);
  }, []);

  const evaluate = useCallback(() => {
    const scope = markerRef.current?.parentElement;
    if (!scope) return;
    const captured = readTranscriptSelection(scope);
    if (!captured) { close(); return; }
    capturedRef.current = captured;
    setInstant(false);
    setAnchor(anchorOf(captured));
    setOpen(true);
  }, [close]);

  useEffect(() => {
    const barHasFocus = () => Boolean(barRef.current?.contains(document.activeElement));
    const onPointerDown = (event: PointerEvent) => {
      if (barRef.current?.contains(event.target as Node)) return;
      if (event.button === 0) draggingRef.current = true;
    };
    const onPointerUp = (event: PointerEvent) => {
      if (barRef.current?.contains(event.target as Node)) return;
      if (!draggingRef.current) return;
      draggingRef.current = false;
      window.setTimeout(evaluate, 0);
    };
    const onSelectionChange = () => {
      // A drag shows the bar when it ends; typing in the bar's own field moves the selection into the field.
      if (draggingRef.current || barHasFocus()) return;
      window.clearTimeout(settleTimer.current);
      settleTimer.current = window.setTimeout(evaluate, KEYBOARD_SETTLE_MS);
    };
    const reposition = () => {
      if (!capturedRef.current) return;
      if (frame.current !== undefined) cancelAnimationFrame(frame.current);
      frame.current = requestAnimationFrame(() => {
        frame.current = undefined;
        const captured = capturedRef.current;
        if (!captured) return;
        setInstant(true);
        setAnchor(anchorOf(captured));
      });
    };
    const onKeyDown = (event: KeyboardEvent) => {
      if (!capturedRef.current || event.defaultPrevented) return;
      if (event.key === "Escape" && !barHasFocus()) { close(); return; }
      // Tab from the selection moves into the bar (the bar is drawn at the end of the page, far in the tab order).
      if (event.key === "Tab" && !event.shiftKey && !barHasFocus() && !isEditable(document.activeElement)) {
        const first = barRef.current?.querySelector<HTMLElement>("[data-selection-action]");
        if (!first) return;
        event.preventDefault();
        returnFocusRef.current = document.activeElement instanceof HTMLElement ? document.activeElement : null;
        first.focus();
      }
    };
    document.addEventListener("pointerdown", onPointerDown, true);
    document.addEventListener("pointerup", onPointerUp, true);
    document.addEventListener("selectionchange", onSelectionChange);
    document.addEventListener("keydown", onKeyDown);
    window.addEventListener("scroll", reposition, true);
    window.addEventListener("resize", reposition);
    return () => {
      document.removeEventListener("pointerdown", onPointerDown, true);
      document.removeEventListener("pointerup", onPointerUp, true);
      document.removeEventListener("selectionchange", onSelectionChange);
      document.removeEventListener("keydown", onKeyDown);
      window.removeEventListener("scroll", reposition, true);
      window.removeEventListener("resize", reposition);
      window.clearTimeout(settleTimer.current);
      if (frame.current !== undefined) cancelAnimationFrame(frame.current);
    };
  }, [close, evaluate]);

  const closeFromBar = () => {
    const returnTo = returnFocusRef.current;
    returnFocusRef.current = null;
    close();
    if (returnTo?.isConnected) returnTo.focus({ preventScroll: true });
  };

  const act = (id: string, instruction?: string) => {
    const captured = capturedRef.current;
    if (!captured) return;
    const prompt = id === "custom"
      ? instruction?.trim() ? selectionPrompt(null, captured.text, instruction) : null
      : ACTIONS.has(id as SelectionActionId) ? selectionPrompt(id as SelectionActionId, captured.text) : null;
    if (!prompt) return;
    onSend(prompt);
    returnFocusRef.current = null;
    close();
    document.getSelection()?.removeAllRanges();
  };

  return <>
    <span ref={markerRef} hidden data-selection-actions-host="" />
    {typeof document !== "undefined" && createPortal(
      <SelectionActions open={open && anchor !== null} anchor={anchor} instant={instant}
        onAction={act} onClose={closeFromBar} containerRef={barRef} />,
      document.body,
    )}
  </>;
}
