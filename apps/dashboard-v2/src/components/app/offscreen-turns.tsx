// Lets WebKit leave the turns that are off screen unstyled and unpainted (`content-visibility: auto`), so a long
// chat costs about as much as the part being looked at. The rows stay in the DOM: selection, copy and find work.
//
// A turn is drawn in full first and its real height is measured before it may be skipped. A guessed height would
// open the chat at the wrong place and move the text while scrolling up.
//
// To switch all of it off, remove <OffscreenTurns /> from chat-messages.tsx.
import { useEffect, useLayoutEffect, useRef } from "react";
import "@/components/app/offscreen-turns.css";

/** The newest turns are always drawn: the running one, and what a first scroll up reaches. */
export const KEEP_DRAWN_TURNS = 4;
/** Time for late content (thumbnails, highlighting) to take its size before a turn is measured. */
export const SETTLE_MS = 600;
const JUMP_MS = 1500;

const TURN = ":scope > [data-chat-turn]";
const SKIP = "data-chat-turn-skip";
const DRAW_ALL = "data-chat-draw-all";
const jumps = new WeakMap<HTMLElement, number>();

/** Draws every turn for a moment, so a jump is aimed with real positions even if a skipped turn has changed. */
export function drawAllTurns(content: HTMLElement): void {
  window.clearTimeout(jumps.get(content));
  content.setAttribute(DRAW_ALL, "");
  jumps.set(content, window.setTimeout(() => content.removeAttribute(DRAW_ALL), JUMP_MS));
}

function skipMeasuredTurns(content: HTMLElement): void {
  const turns = [...content.querySelectorAll<HTMLElement>(TURN)].slice(0, -KEEP_DRAWN_TURNS)
    .filter((turn) => !turn.hasAttribute(SKIP));
  // Every height is read before the first write, so the page is laid out once.
  const heights = turns.map((turn) => turn.getBoundingClientRect().height);
  turns.forEach((turn, index) => {
    // A transcript that is not laid out (a hidden pane) has no height to remember.
    if (!heights[index]) return;
    turn.style.setProperty("--chat-turn-height", `${heights[index]}px`);
    turn.setAttribute(SKIP, "");
  });
}

/** Must be a direct child of the element that holds the turns (`[data-chat-turn]`). */
export function OffscreenTurns({ turnCount }: { turnCount: number }) {
  const marker = useRef<HTMLSpanElement>(null);
  const timer = useRef<number | undefined>(undefined);

  useLayoutEffect(() => {
    const content = marker.current?.parentElement;
    if (!content) return;
    for (const turn of [...content.querySelectorAll<HTMLElement>(TURN)].slice(-KEEP_DRAWN_TURNS)) turn.removeAttribute(SKIP);
    // Keyed on the number of turns, not their text: a streaming answer must not keep postponing this.
    timer.current = window.setTimeout(() => skipMeasuredTurns(content), SETTLE_MS);
    return () => window.clearTimeout(timer.current);
  }, [turnCount]);

  // Another column width means other heights: draw everything again, and measure once the width rests.
  useEffect(() => {
    const content = marker.current?.parentElement;
    if (!content || typeof ResizeObserver === "undefined") return;
    let width: number | undefined;
    const observer = new ResizeObserver(([entry]) => {
      const next = entry!.contentRect.width;
      const changed = width !== undefined && next !== width;
      width = next;
      if (!changed) return;
      for (const turn of content.querySelectorAll<HTMLElement>(TURN)) turn.removeAttribute(SKIP);
      window.clearTimeout(timer.current);
      timer.current = window.setTimeout(() => skipMeasuredTurns(content), SETTLE_MS);
    });
    observer.observe(content);
    return () => observer.disconnect();
  }, []);

  return <span ref={marker} hidden />;
}
