import { t } from "@amadeus/chat-core/i18n";
export const RAIL_TITLE_MAX = 60;
export const RAIL_MIN_MESSAGES = 2;

/** One-line title for a user message: whitespace collapsed, cut at `max` characters with an ellipsis. */
export function railTitle(text: string | null | undefined, max = RAIL_TITLE_MAX): string {
  const flat = (text ?? "").replace(/\s+/g, " ").trim();
  if (flat === "") return t("Ek mesajı");
  const chars = Array.from(flat);
  return chars.length <= max ? flat : `${chars.slice(0, max).join("").trimEnd()}…`;
}

/**
 * Narrowest chat pane (px) that still leaves the rail (20px inset + 20px wide) clear of the centred
 * 1000px column and its 16px padding: (1056 - 1000) / 2 + 16 = 44 >= 40.
 */
export const RAIL_MIN_PANE_WIDTH = 1056;

export function railFitsPane(paneWidth: number): boolean {
  return Number.isFinite(paneWidth) && paneWidth >= RAIL_MIN_PANE_WIDTH;
}

export function railVisible(count: number): boolean {
  return count >= RAIL_MIN_MESSAGES;
}

/** The rail only helps when the chat content overflows its scroll container (small tolerance for rounding). */
export function railScrollable(scrollHeight: number, clientHeight: number): boolean {
  return Number.isFinite(scrollHeight) && Number.isFinite(clientHeight) && clientHeight > 0 && scrollHeight - clientHeight > 1;
}

/**
 * Index of the message currently being read. `tops` are element tops relative to the scroll
 * viewport's top edge; the active one is the last whose top passed `offset`. At the very bottom
 * the last message is active so short trailing answers still highlight the final line.
 */
export function activeRailIndex(tops: readonly number[], offset: number, atBottom = false): number {
  if (!tops.some(Number.isFinite)) return -1;
  if (atBottom) return tops.length - 1;
  let active = 0;
  for (let index = 0; index < tops.length; index += 1) {
    if (tops[index] <= offset) active = index;
    else break;
  }
  return active;
}

/**
 * New scrollTop for a scroll container so an item (top/height measured in content coordinates,
 * i.e. relative to the container's scrollable content start) is fully visible. Returns the current
 * scrollTop when the item is already visible.
 */
export function revealScrollTop(scrollTop: number, viewHeight: number, itemTop: number, itemHeight: number): number {
  if (itemTop < scrollTop) return Math.max(0, itemTop);
  if (itemTop + itemHeight > scrollTop + viewHeight) return Math.max(0, itemTop + itemHeight - viewHeight);
  return scrollTop;
}
