import { useCallback, useEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { useStickToBottomContext } from "use-stick-to-bottom";
import { prefersReducedMotion } from "@/lib/general-preferences";
import { drawAllTurns } from "@/components/app/offscreen-turns";
import { activeRailIndex, railFitsPane, railScrollable, railTitle, railVisible, revealScrollTop } from "@/components/app/chat-message-rail";
import { t } from "@amadeus/chat-core/i18n";

export type ChatRailEntry = { id: string; text: string | null | undefined };

const ATTR = "data-rail-turn";
/** Positioned ancestor the rail is anchored to: the whole chat pane, not the (gutter-padded, overflow-clipped) conversation. */
export const RAIL_PANE_ATTR = "data-chat-pane";

type RailBox = { pane: HTMLElement; top: number; height: number; wide: boolean };

/** Thin quick-return rail on the left edge of the chat pane: one line per user message. Must render inside <Conversation>. */
export function ChatMessageRail({ entries }: { entries: readonly ChatRailEntry[] }) {
  const { scrollRef, stopScroll } = useStickToBottomContext() as Partial<ReturnType<typeof useStickToBottomContext>>;
  const [active, setActive] = useState(-1);
  const [scrollable, setScrollable] = useState(false);
  const [hover, setHover] = useState<{ index: number; top: number } | null>(null);
  const wrapRef = useRef<HTMLDivElement>(null);
  const idsKey = entries.map((entry) => entry.id).join("\n");

  const navRef = useRef<HTMLElement>(null);
  const [box, setBox] = useState<RailBox | null>(null);

  useEffect(() => {
    const root = scrollRef?.current;
    const pane = root?.closest<HTMLElement>(`[${RAIL_PANE_ATTR}]`);
    if (!root || !pane) { setBox(null); return; }
    const measure = () => {
      const paneRect = pane.getBoundingClientRect();
      const rootRect = root.getBoundingClientRect();
      const next = { pane, top: Math.round(rootRect.top - paneRect.top), height: Math.round(rootRect.height), wide: railFitsPane(pane.clientWidth) };
      setBox((prev) => prev && prev.pane === pane && prev.top === next.top && prev.height === next.height && prev.wide === next.wide ? prev : next);
    };
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(measure);
    observer.observe(pane);
    observer.observe(root);
    return () => observer.disconnect();
  }, [scrollRef]);

  const collectNodes = useCallback(() => {
    const nodes = new Map<string, HTMLElement>();
    scrollRef?.current?.querySelectorAll<HTMLElement>(`[${ATTR}]`).forEach((node) => {
      const id = node.getAttribute(ATTR);
      if (id !== null) nodes.set(id, node);
    });
    return nodes;
  }, [scrollRef]);

  useEffect(() => {
    const root = scrollRef?.current;
    if (!root || !railVisible(entries.length)) return;
    let frame = 0;
    const compute = () => {
      frame = 0;
      const rootTop = root.getBoundingClientRect().top;
      const nodes = collectNodes();
      const tops = entries.map((entry) => {
        const node = nodes.get(entry.id);
        return node ? node.getBoundingClientRect().top - rootTop : Number.POSITIVE_INFINITY;
      });
      setScrollable(railScrollable(root.scrollHeight, root.clientHeight));
      const atBottom = root.scrollHeight - root.scrollTop - root.clientHeight < 4;
      setActive(activeRailIndex(tops, root.clientHeight * 0.3, atBottom));
    };
    const schedule = () => { if (!frame) frame = requestAnimationFrame(compute); };
    compute();
    root.addEventListener("scroll", schedule, { passive: true });
    const observer = typeof ResizeObserver === "undefined" ? null : new ResizeObserver(schedule);
    observer?.observe(root);
    if (root.firstElementChild) observer?.observe(root.firstElementChild);
    return () => {
      cancelAnimationFrame(frame);
      root.removeEventListener("scroll", schedule);
      observer?.disconnect();
    };
    // entries are identified by idsKey; text changes do not move anything.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [idsKey, scrollRef, collectNodes]);

  useEffect(() => {
    const nav = navRef.current;
    const button = active >= 0 ? nav?.children[active] as HTMLElement | undefined : undefined;
    if (!nav || !button) return;
    const navBox = nav.getBoundingClientRect();
    const box = button.getBoundingClientRect();
    const next = revealScrollTop(nav.scrollTop, nav.clientHeight, box.top - navBox.top + nav.scrollTop, box.height);
    if (next !== nav.scrollTop) nav.scrollTop = next;
  }, [active]);

  useEffect(() => { if (!scrollable) setHover(null); }, [scrollable]);

  if (!railVisible(entries.length)) return null;

  const jump = (id: string) => {
    const root = scrollRef?.current;
    const node = collectNodes().get(id);
    if (!root || !node) return;
    stopScroll?.();
    if (node.parentElement) drawAllTurns(node.parentElement);
    // A skipped turn's box starts a little above its text (offscreen-turns.css).
    const bleed = Number.parseFloat(getComputedStyle(node).paddingTop) || 0;
    const top = root.scrollTop + node.getBoundingClientRect().top + bleed - root.getBoundingClientRect().top - 16;
    root.scrollTo({ top: Math.max(0, top), behavior: prefersReducedMotion() ? "auto" : "smooth" });
  };
  const show = (index: number, button: HTMLElement) => {
    const wrap = wrapRef.current;
    if (!wrap) return;
    const box = button.getBoundingClientRect();
    setHover({ index, top: box.top + box.height / 2 - wrap.getBoundingClientRect().top });
  };

  if (!box?.wide) return null;
  return createPortal(<div className="pointer-events-none absolute left-0 z-10 w-full" style={{ top: box.top, height: box.height }}>
  <div ref={wrapRef} data-chat-message-rail="" data-scrollable={scrollable ? "true" : "false"} aria-hidden={scrollable ? undefined : true}
    className={`pointer-events-none absolute left-5 top-1/2 flex max-h-[60%] -translate-y-1/2 flex-col transition-[opacity,visibility] duration-150 motion-reduce:transition-none ${scrollable ? "visible opacity-100" : "invisible opacity-0"}`}>
    <nav ref={navRef} aria-label={t("Mesajlar")} onMouseLeave={() => setHover(null)}
      className={`${scrollable ? "pointer-events-auto" : "pointer-events-none"} flex min-h-0 flex-col overflow-y-auto py-1 no-scrollbar`}>
      {entries.map((entry, index) => {
        const title = railTitle(entry.text);
        const current = index === active;
        return <button key={entry.id} type="button" aria-label={title} aria-current={current ? "true" : undefined}
          onClick={() => jump(entry.id)}
          onMouseEnter={(event) => show(index, event.currentTarget)}
          onFocus={(event) => show(index, event.currentTarget)}
          onBlur={() => setHover(null)}
          className="group flex h-3 w-5 shrink-0 items-center rounded-sm focus-visible:outline-none focus-visible:ring-1 focus-visible:ring-ring">
          <span aria-hidden="true"
            className={`h-[2px] rounded-full transition-[width,background-color] duration-150 motion-reduce:transition-none ${current
              ? "w-5 bg-foreground/80" : "w-3 bg-text-dim/60 group-hover:w-4 group-hover:bg-foreground/60 group-focus-visible:w-4"}`} />
        </button>;
      })}
    </nav>
    {hover && entries[hover.index] && <div role="tooltip" style={{ top: hover.top }}
      className="glass-surface pointer-events-none absolute left-full ml-2 max-w-[260px] -translate-y-1/2 truncate whitespace-nowrap rounded-md border border-panel-border bg-surface-raised px-2.5 py-1 text-[12px] text-foreground shadow-lg">
      {railTitle(entries[hover.index].text)}
    </div>}
  </div>
  </div>, box.pane);
}
