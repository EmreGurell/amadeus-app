import type { TranscriptItem } from "./transcript.ts";
import { t } from "./i18n.ts";

export interface IndexedItem {
  item: TranscriptItem;
  index: number;
}

export type ToolSegment =
  | { kind: "single"; entry: IndexedItem }
  | { kind: "group"; entries: IndexedItem[] };

export const MIN_TOOL_GROUP_SIZE = 2;
const SUMMARY_NAME_LIMIT = 3;

// Consecutive groupable tool calls collapse into one segment. Anything else
// (text, approvals, thinking, tools with their own panel) ends the run, so an
// approval card is never hidden inside a collapsed group.
export function segmentToolRuns(
  entries: IndexedItem[],
  groupable: (item: TranscriptItem) => boolean,
): ToolSegment[] {
  const segments: ToolSegment[] = [];
  let run: IndexedItem[] = [];
  const flush = () => {
    if (run.length >= MIN_TOOL_GROUP_SIZE) segments.push({ kind: "group", entries: run });
    else for (const entry of run) segments.push({ kind: "single", entry });
    run = [];
  };
  for (const entry of entries) {
    if (groupable(entry.item)) {
      run.push(entry);
      continue;
    }
    flush();
    segments.push({ kind: "single", entry });
  }
  flush();
  return segments;
}

export interface ToolGroupStats {
  total: number;
  done: number;
  error: number;
  running: number;
  stopped: number;
}

export function toolGroupStats(items: TranscriptItem[], active: boolean): ToolGroupStats {
  const stats: ToolGroupStats = { total: items.length, done: 0, error: 0, running: 0, stopped: 0 };
  for (const item of items) {
    if (!item.completed) {
      if (active) stats.running += 1;
      else stats.stopped += 1;
    } else if (item.isError) stats.error += 1;
    else stats.done += 1;
  }
  return stats;
}

// `noun` names what the group holds: "komut" when every call is a command, "araç" otherwise.
export function toolGroupLabel(stats: ToolGroupStats, noun = t("araç")): string {
  if (stats.error > 0) {
    const base = t("{total} {noun} · {error} hata", { total: stats.total, noun, error: stats.error });
    return stats.running > 0 ? t("{base} · {running} çalışıyor", { base, running: stats.running }) : base;
  }
  if (stats.running > 0) return t("{done} {noun} tamamlandı · {running} çalışıyor", { done: stats.done, noun, running: stats.running });
  if (stats.stopped > 0) return t("{total} {noun} · {stopped} durduruldu", { total: stats.total, noun, stopped: stats.stopped });
  return t("{total} {noun} tamamlandı", { total: stats.total, noun });
}

// "Grep × 4 · Glob · Read × 2", first-seen order, capped with an ellipsis.
export function toolGroupSummary(names: string[]): string {
  const counts = new Map<string, number>();
  for (const name of names) counts.set(name, (counts.get(name) ?? 0) + 1);
  const parts = [...counts].map(([name, count]) => (count > 1 ? `${name} × ${count}` : name));
  if (parts.length <= SUMMARY_NAME_LIMIT) return parts.join(" · ");
  return `${parts.slice(0, SUMMARY_NAME_LIMIT).join(" · ")} …`;
}
