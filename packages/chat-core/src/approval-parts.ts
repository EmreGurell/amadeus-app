import type { TranscriptItem } from "./transcript.ts";
import { t } from "./i18n.ts";

// The parts of a Bash chain's approval card (K2). The gateway sends them on the approval_request of a chain with more
// than one signature; a single command, every other tool and an older gateway have none, and their card is unchanged.

export type ApprovalPartStatus = "allowed" | "needs_approval" | "once_only";
// command and reason are the gateway's own text; a card draws approvalPartRows, never these directly.
export interface ApprovalPart { command: string; status: ApprovalPartStatus; reason?: string }

// One line of the card: every text is safe to draw as it is (visibleText).
export interface ApprovalPartRow { command: string; status: ApprovalPartStatus; label: string; reason: string | null }

const isRecord = (value: unknown): value is Record<string, unknown> =>
  typeof value === "object" && value !== null && !Array.isArray(value);
const nonEmpty = (value: unknown): value is string => typeof value === "string" && value.trim() !== "";

// A part without a readable command or status is left out. A status this client does not know waits for approval: the
// card must not say a command is permitted, or can be permitted for good, when the gateway did not.
export function parseApprovalParts(raw: unknown): ApprovalPart[] | undefined {
  if (!Array.isArray(raw)) return undefined;
  const parts = raw.flatMap((entry): ApprovalPart[] => {
    if (!isRecord(entry) || !nonEmpty(entry.command) || !nonEmpty(entry.status)) return [];
    return [{
      command: entry.command,
      status: entry.status === "allowed" || entry.status === "once_only" ? entry.status : "needs_approval",
      ...(nonEmpty(entry.reason) ? { reason: entry.reason.trim() } : {}),
    }];
  });
  return parts.length > 0 ? parts : undefined;
}

/** The K2 fields of an approval item, from the event; none at all when the request has no readable parts. */
export function approvalPartFields(event: { parts?: unknown; always_unavailable_reason?: unknown }):
  Pick<TranscriptItem, "parts" | "alwaysUnavailableReason"> {
  const parts = parseApprovalParts(event.parts);
  if (!parts) return {};
  return { parts, ...(nonEmpty(event.always_unavailable_reason) ? { alwaysUnavailableReason: event.always_unavailable_reason.trim() } : {}) };
}

// Code points that draw nothing, look like a plain space or reorder the text around them: controls, bidi marks, zero
// width characters, unusual spaces, fillers, variation selectors, tags and lone surrogates. Listed as ranges because
// not every JavaScript engine the clients run on is known to support \p{...}.
const HIDDEN_RANGES: readonly (readonly [number, number])[] = [
  [0x00, 0x1f], [0x7f, 0xa0], [0xad, 0xad], [0x34f, 0x34f], [0x61c, 0x61c], [0x115f, 0x1160], [0x1680, 0x1680],
  [0x17b4, 0x17b5], [0x180b, 0x180f], [0x2000, 0x200f], [0x2028, 0x202f], [0x205f, 0x206f], [0x2800, 0x2800],
  [0x3000, 0x3000], [0x3164, 0x3164], [0xd800, 0xdfff], [0xfe00, 0xfe0f], [0xfeff, 0xfeff], [0xffa0, 0xffa0],
  [0xfff9, 0xfffb], [0x1bca0, 0x1bca3], [0x1d173, 0x1d17a], [0xe0000, 0xe0fff],
];

/** Text of a command as one line that hides nothing: a line break is "↵", a hidden character its code, "⟨U+202E⟩". */
export function visibleText(text: string): string {
  let output = "";
  for (const character of text.replace(/\r\n|\n|\r/g, " ↵ ").replace(/\t/g, " ")) {
    const code = character.codePointAt(0)!;
    output += HIDDEN_RANGES.some(([from, to]) => code >= from && code <= to)
      ? `⟨U+${code.toString(16).toUpperCase().padStart(4, "0")}⟩` : character;
  }
  return output;
}

const LABELS: Record<ApprovalPartStatus, string> = {
  allowed: t("İzinli"), needs_approval: t("Onay bekliyor"), once_only: t("Yalnız bu sefer"),
};

/** The lines of the card's part list; empty when the request has no parts. */
export function approvalPartRows(item: Pick<TranscriptItem, "parts">): ApprovalPartRow[] {
  return (item.parts ?? []).map(({ command, status, reason }) => ({
    command: visibleText(command), status, label: LABELS[status], reason: reason ? visibleText(reason) : null,
  }));
}

// The sentence the gateway adds to a chain's summary for clients that do not read parts (approval.PartsLine).
function partsSentence(parts: ApprovalPart[], alwaysUnavailableReason: string | undefined): string {
  const words = { allowed: t("izinli"), needs_approval: t("onay gerekiyor"), once_only: t("yalnız bu sefer") };
  return [
    ...parts.map(({ command, status, reason }) => `${command}: ${words[status]}${reason && status !== "allowed" ? ` (${reason})` : ""}`),
    ...(alwaysUnavailableReason ? [t("Her zaman sunulmuyor: {alwaysUnavailableReason}", { alwaysUnavailableReason })] : []),
  ].join(" · ");
}

/** The summary without the sentence the part list already says. It is cut only when it is exactly that sentence: if a
 *  part was left out, a status is unknown or the gateway words it differently, the whole summary stays. */
export function approvalSummaryWithoutParts(item: Pick<TranscriptItem, "summary" | "parts" | "alwaysUnavailableReason">): string | undefined {
  if (!item.summary || !item.parts) return item.summary;
  const sentence = ` — ${partsSentence(item.parts, item.alwaysUnavailableReason)}`;
  return item.summary.endsWith(sentence) ? item.summary.slice(0, -sentence.length) : item.summary;
}
