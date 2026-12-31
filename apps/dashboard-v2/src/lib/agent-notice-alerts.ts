import { notifyAgentNotice } from "@/lib/desktop-bridge";
import { getNotificationPreferences } from "@/lib/notification-preferences";
import { emptyTranscript, sentFiles, transcriptReducer, type StreamEvent } from "@/lib/transcript";
import { windowFocused } from "@/lib/window-focus";
import { oneLine } from "@amadeus/chat-core/plain-text";
import { subagentNoticeLine, type SubagentNotice } from "@amadeus/chat-core/subagent-delivery";
import { t } from "@amadeus/chat-core/i18n";

// The system notification of the model's notice to the person (H7.3a, NotifyUser), of files it hands over (H7.3c,
// SendFileToUser) and of a page it shows (H7.3d, Artifact); all under the one preference and the one record of ids. It is driven by the turn's stream, not by a
// view, so a chat that is not on screen notifies too. Callers pass live events only: what a stream replays from before
// it was found, and loaded history, never come here.
export const AGENT_NOTICE_STORAGE_KEY = "amadeus.agent-notice-notifications";
export const REMEMBERED_NOTICE_LIMIT = 200;
const MAX_TITLE_CHARACTERS = 80;
const MAX_MESSAGE_CHARACTERS = 400;
const FILES_MESSAGE = t("Bir dosya gönderildi");
const PAGE_MESSAGE = t("Bir sayfa hazırlandı");
const AUTOMATION_MESSAGE = t("Bir otomasyon haber verdi");

// Only opaque ids are stored, never a notice's text. The set covers a storage that cannot be written.
const handled = new Set<string>();

function storedIds(): string[] {
  try {
    const ids: unknown = JSON.parse(window.localStorage.getItem(AGENT_NOTICE_STORAGE_KEY) ?? "[]");
    return Array.isArray(ids) ? ids.filter((id): id is string => typeof id === "string") : [];
  } catch {
    return [];
  }
}

// True the first time this window sees an id. Read from storage each time: another chat window may have handled it.
// Two windows can still read it at the same moment; that one notice is shown once is the main process's part
// (notify_agent_notice), this record is what lasts over a restart.
function claimNotice(id: string): boolean {
  const stored = storedIds();
  if (handled.has(id) || stored.includes(id)) return false;
  handled.add(id);
  // A set keeps its insertion order: the first one is the oldest.
  if (handled.size > REMEMBERED_NOTICE_LIMIT) handled.delete(handled.values().next().value!);
  try {
    window.localStorage.setItem(AGENT_NOTICE_STORAGE_KEY, JSON.stringify([...stored, id].slice(-REMEMBERED_NOTICE_LIMIT)));
  } catch {
    console.warn("Haber bildirimi geçmişi kaydedilemedi.");
  }
  return true;
}

// What the notification says: a notice's own words; for files handed to the person (H7.3c, SendFileToUser) and for a page
// (H7.3d, Artifact) a fixed line, their names, caption and title stay in the chat. Empty for anything else, and for what
// the chat does not show.
function messageOf(event: StreamEvent): string {
  if (event.type === "user_notice") return oneLine(event.message, MAX_MESSAGE_CHARACTERS);
  if (event.type === "user_file") return sentFiles(event.files).length > 0 ? FILES_MESSAGE : "";
  return event.type === "user_artifact" && transcriptReducer(emptyTranscript, { type: "event", id: "page", event }).items.length > 0
    ? PAGE_MESSAGE : "";
}

export function alertAgentNotice(event: StreamEvent, chatTitle?: string | null, chat?: number): void {
  if (typeof event.id !== "string" || !event.id) return;
  const message = messageOf(event);
  if (message) announce(event.id, message, chatTitle, chat);
}

// A sub-agent's notice, file or page (H7.3e-1), or a group participant's (H7.3e-2): who sent what, never what it says;
// that is in the sub-agent's view or the group.
export function alertSubagentNotice(notice: SubagentNotice, agentName: string, chatTitle?: string | null, chat?: number): void {
  announce(notice.id, subagentNoticeLine(agentName, notice.kind), chatTitle, chat);
}

// A running automation's notices (H7.3e-3), found together in one chat: one notification, as its text is the same for all.
export function alertAutomationNotices(ids: readonly string[], chatTitle?: string | null, chat?: number): void {
  const newest = ids.filter(claimNotice).at(-1);
  if (newest) show(newest, AUTOMATION_MESSAGE, chatTitle, chat);
}

function announce(id: string, message: string, chatTitle?: string | null, chat?: number): void {
  // Claimed even when nothing is sent: a notice the person saw in front, or had switched off, is not announced later.
  if (claimNotice(id)) show(id, message, chatTitle, chat);
}

function show(id: string, message: string, chatTitle?: string | null, chat?: number): void {
  if (windowFocused() || !getNotificationPreferences().agentNotice) return;
  void notifyAgentNotice(id, oneLine(chatTitle, MAX_TITLE_CHARACTERS) || "Amadeus", message, chat)
    .catch(() => console.warn("Haber bildirimi gösterilemedi."));
}
