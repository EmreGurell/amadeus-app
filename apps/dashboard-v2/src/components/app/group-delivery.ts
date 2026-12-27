import { subagentDelivery, type SubagentNotice } from "@amadeus/chat-core/subagent-delivery";
import type { TranscriptItem } from "@amadeus/chat-core/transcript";
import { roomParticipantName } from "./group-brand-data.ts";
import type { Agent, GroupMessage } from "@/lib/api";

// What a group participant handed to the person (H7.3e-2): a room message whose `delivery` holds the fields of the
// session log event of the same name.

export function groupDeliveryKind(type: string): SubagentNotice["kind"] | null {
  return type === "user_notice" ? "notice" : type === "user_file" ? "file" : type === "user_artifact" ? "artifact" : null;
}

export interface GroupDelivery {
  item: TranscriptItem;
  // Who sent it, as its line names them.
  name: string;
  // What a notification is told by; null when the delivery has no id of its own.
  notice: SubagentNotice | null;
}

// null for any other message and for a damaged delivery, which stays a system line (group-chat-display.ts).
export function groupDelivery(message: GroupMessage, agents: Agent[]): GroupDelivery | null {
  const kind = groupDeliveryKind(message.type);
  const item = kind && subagentDelivery({ type: message.type, payload: message.delivery }, `room-delivery-${message.seq}`);
  if (!kind || !item) return null;
  const name = item.sourceName || roomParticipantName(message.agent_id, agents);
  const { id } = message.delivery as { id?: unknown };
  return { item: { ...item, sourceName: name }, name,
    notice: typeof id === "string" && id ? { id, at: item.at ?? "", kind } : null };
}
