import { t } from "@amadeus/chat-core/i18n";
import type { TranscriptItem } from "@/lib/transcript";

export type TurnWorkingLabel = string;

// Items that say nothing about what the model is doing right now: notices and markers between its outputs.
// (A message the person added mid-turn is not one: the model reads it next, so the turn is thinking.)
const NEUTRAL_KINDS = new Set<TranscriptItem["kind"]>(["fast_warning", "compact"]);

// The last item of a compacting turn that says the compaction no longer runs: it was stopped, failed, waits for
// an account, or its compact divider has come (the turn may still be open until its done). Only an item added
// after the compaction began counts: a compaction asked after a stopped or failed turn starts with that turn's
// stopped or error last.
const COMPACTION_OVER_KINDS = new Set<TranscriptItem["kind"]>(["stopped", "error", "waiting_account", "compact"]);

/**
 * The label of the working indicator under a running turn, or null when the turn shows none: it is not the
 * running (latest) turn, it has ended (done, stopped, or its last item is an error), it waits for the person
 * (an approval, question or plan card not yet answered: the card is the waiting sign) or for an account (the
 * waiting_account line says so), or its reply text is streaming (the last content is text: the reply's caret is the
 * sign; if the turn goes on to think or run a tool, it comes back, its timer still counting from the turn's start).
 * While the context is being compacted the label says so, before the done check:
 * a compaction asked in a finished chat adds no user message, so the latest turn still holds its earlier done.
 * `compactStartIds` are the ids the transcript had when the compaction began; without them every item counts.
 */
export function turnWorkingLabel({ items, running, compacting = false, compactStartIds }: {
  items: TranscriptItem[]; running: boolean; compacting?: boolean; compactStartIds?: ReadonlySet<string>;
}): TurnWorkingLabel | null {
  if (!running) return null;
  if (compacting) {
    const last = items.filter((item) => item.kind !== "fast_warning" && !compactStartIds?.has(item.id)).at(-1);
    return last && COMPACTION_OVER_KINDS.has(last.kind) ? null : t("Sıkıştırıyor");
  }
  if (items.some((item) => item.kind === "done" || item.kind === "stopped")) return null;
  const content = items.filter((item) => !NEUTRAL_KINDS.has(item.kind));
  const last = content.at(-1);
  if (last?.kind === "error") return null;
  if (items.some((item) => item.kind === "approval" && !item.decision)) return null;
  if (last?.kind === "waiting_account") return null;
  if (!last || last.kind === "thinking") return t("Düşünüyor");
  if (last.kind === "text") return null;
  // The calls at the end of the turn run side by side; while any of them has no result, a tool is working.
  for (let index = content.length - 1; index >= 0 && content[index]!.kind === "tool"; index -= 1) {
    if (!content[index]!.completed) return t("Çalışıyor");
  }
  return t("Düşünüyor");
}
