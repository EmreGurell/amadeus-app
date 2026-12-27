export const OPEN_WORK_TITLE_MAX = 160;

const OPEN_WORK_STATUSES = new Set(['pending', 'running', 'paused']);

export interface OpenWorkItem {
  id: string;
  title: string;
}

export interface OpenWorkSnapshot {
  items: OpenWorkItem[];
  previously_reported: string[];
  next_keys: string[];
}

export function isOpenWorkStatus(status: string): boolean {
  return OPEN_WORK_STATUSES.has(status);
}

export function openWorkTitle(prompt: string): string {
  const line = prompt.split('\n')[0]?.trim() ?? '';
  if (!line) return 'açık görev';
  return line.length > OPEN_WORK_TITLE_MAX
    ? line.slice(0, OPEN_WORK_TITLE_MAX)
    : line;
}

// Completed work is absent from `items`. Still-open ids stay in
// previously_reported so the next briefing re-ranks them without copying
// each one into a new Amadeus task.
export function presentOpenWork(
  previousKeys: readonly string[],
  items: readonly OpenWorkItem[],
): OpenWorkSnapshot {
  const previous = new Set(previousKeys);
  const nextKeys = items.map((item) => item.id);
  return {
    items: items.map((item) => ({ id: item.id, title: item.title })),
    previously_reported: nextKeys.filter((id) => previous.has(id)),
    next_keys: nextKeys,
  };
}
