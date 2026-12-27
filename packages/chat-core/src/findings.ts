import { oneLine } from "./plain-text.ts";
import type { TranscriptItem } from "./transcript.ts";

// ReportFindings (H8.6): what a review found, as a list. Nothing but the call itself carries it, so it is read from the
// tool item's input, live and saved alike. Its words are the model's: plain text on one line each.

export type FindingSeverity = "high" | "medium" | "low";
export interface Finding { severity: FindingSeverity; title: string; detail: string; file: string; line?: number }

const MAX_FINDINGS = 20;

function record(value: unknown): Record<string, unknown> | null {
  return typeof value === "object" && value !== null && !Array.isArray(value) ? value as Record<string, unknown> : null;
}

/** The findings of a finished ReportFindings call; empty for any other item, a refused call or another shape. */
export function findingsOf(item: TranscriptItem): Finding[] {
  if (item.kind !== "tool" || !item.completed || item.isError
    || (item.tool ?? "").split("__").at(-1)?.toLowerCase() !== "reportfindings") return [];
  const list = record(item.input)?.findings;
  if (!Array.isArray(list)) return [];
  return list.slice(0, MAX_FINDINGS).flatMap((entry) => {
    const it = record(entry);
    const title = oneLine(it?.title, 160);
    if (!it || !title) return [];
    const line = typeof it.line === "number" && Number.isInteger(it.line) && it.line > 0 ? it.line : undefined;
    return [{ severity: it.severity === "high" || it.severity === "low" ? it.severity : "medium", title,
      detail: oneLine(it.detail, 600), file: oneLine(it.file, 300), ...(line ? { line } : {}) }];
  });
}
