export interface ContentSnapshot {
  itemCount: number;
  lastItemId: string | null;
  lastTextLength: number;
}

// True when the transcript gained an item, or the last item (same id) grew while streaming.
// A shrinking text length on a new last item must not hide the item-count increase.
export function hasNewContent(previous: ContentSnapshot, next: ContentSnapshot): boolean {
  if (next.itemCount > previous.itemCount) return true;
  return next.lastItemId !== null
    && next.lastItemId === previous.lastItemId
    && next.lastTextLength > previous.lastTextLength;
}
