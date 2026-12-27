import { Bell } from "@/components/icons";
import type { TranscriptTurn } from "@/components/app/message-parts";
import type { AttachmentMetadata } from "@/lib/attachment-state.mjs";
import type { TranscriptItem } from "@/lib/transcript";
import { oneLine } from "@amadeus/chat-core/plain-text";
import { findingsOf } from "@amadeus/chat-core/findings";
import { automationSourceLine } from "@amadeus/chat-core/transcript";
import { locale } from "@amadeus/chat-core/i18n";

// What a turn addressed to the person, its notices (H7.3a, NotifyUser), files (H7.3c, SendFileToUser) and pages (H7.3d,
// Artifact), apart from the rest of it: the rest goes to AssistantTurn, these are drawn under it in the order they were
// sent. A turn without one is returned as it is. A notice without a text, a delivery without a file, or a page with
// neither a title nor its file has nothing to draw. A review's findings (H8.6, ReportFindings) go with them; a call that
// is running or was refused stays an ordinary tool row.
export function splitUserNotices(turn: TranscriptTurn): { turn: TranscriptTurn; notices: TranscriptItem[] } {
  const rest = turn.items.filter((item) => item.kind !== "user_notice" && item.kind !== "user_file" && item.kind !== "user_artifact"
    && findingsOf(item).length === 0);
  return rest.length === turn.items.length ? { turn, notices: [] }
    : { turn: { ...turn, items: rest }, notices: turn.items.filter((item) => item.kind === "user_notice" ? textOf(item.text)
      : item.kind === "user_file" ? filesOf(item).length > 0
        : item.kind === "user_artifact" ? filesOf(item).length > 0 || textOf(item.title) : findingsOf(item).length > 0) };
}

// A delivery's files, or a page's one, that can be drawn. fromWire has checked them already; this holds for an item from anywhere else.
export function filesOf(item: TranscriptItem): AttachmentMetadata[] {
  const files: unknown = item.attachments;
  return Array.isArray(files) ? files.filter((file) => typeof file?.id === "string" && file.id && typeof file.name === "string") : [];
}

// Stored data may hold anything: only a string is drawn.
function textOf(value: unknown): string {
  return typeof value === "string" ? value.trim() : "";
}

// Who sent it, ahead of the line's own text, when it was a sub-agent (H7.3e-1) or an automation (H7.3e-3): a name from
// outside, so plain text on one line.
export function DeliverySource({ item }: { item: TranscriptItem }) {
  const name = automationSourceLine(item) || oneLine(item.sourceName);
  return name ? <><span data-user-source="" className="text-text-dim">{name}</span>{" · "}</> : null;
}

export function noticeTime(at?: string): { clock: string; full: string } | null {
  const date = new Date(at ?? "");
  if (Number.isNaN(date.getTime())) return null;
  return {
    clock: new Intl.DateTimeFormat(locale(), { hour: "2-digit", minute: "2-digit", hourCycle: "h23" }).format(date),
    full: new Intl.DateTimeFormat(locale(), { dateStyle: "medium", timeStyle: "short" }).format(date),
  };
}

// Plain text, never markdown: a notice is one line the model wrote. Indented to the answer's text (its 22px mark and gap).
export function UserNoticeLine({ item }: { item: TranscriptItem }) {
  const time = noticeTime(item.at);
  const title = textOf(item.title);
  return <div data-user-notice="" className="ml-9 flex min-w-0 items-start gap-2 text-[12px] leading-5 text-muted-foreground">
    <Bell aria-hidden="true" size={13} strokeWidth={1.75} className="mt-[3.5px] shrink-0 text-text-dim" />
    <p className="min-w-0 wrap-anywhere">
      <DeliverySource item={item} />
      {title && <><span data-user-notice-title="" className="font-medium text-foreground">{title}</span>{" "}</>}
      {textOf(item.text)}
    </p>
    {time && <time dateTime={item.at} title={time.full} className="shrink-0 text-[12px] text-text-dim tabular-nums">{time.clock}</time>}
  </div>;
}
