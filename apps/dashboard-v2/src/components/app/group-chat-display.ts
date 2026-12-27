import { oneLine } from "@amadeus/chat-core/plain-text";
import { subagentNoticeLine } from "@amadeus/chat-core/subagent-delivery";
import { roomParticipantName } from "./group-brand-data.ts";
import { groupDeliveryKind } from "./group-delivery.ts";
import type { Agent, GroupMessage } from "@/lib/api";
import { t } from "@amadeus/chat-core/i18n";

export interface GroupSystemMessagePresentation {
  text: string;
  task?: string;
  actor?: string;
  detail?: string;
}

export function groupSystemMessagePresentation(
  message: GroupMessage,
  agents: Agent[],
  userName: string,
): GroupSystemMessagePresentation {
  const agentName = (agentID: string) => roomParticipantName(agentID, agents);
  const targets = message.mentions ?? [];
  const targetLabel = targets.map(agentName).join(", ");
  let text = message.content;
  let task: string | undefined;
  let actor: string | undefined;
  let detail: string | undefined;

  if (message.content === "group_created") {
    actor = userName;
    detail = t(" grubu oluşturdu.");
    text = `${actor}${detail}`;
  }
  else if (message.type === "invite") {
    actor = message.agent_id === "user" ? userName : agentName(message.agent_id);
    if (message.content.trim()) {
      detail = targetLabel ? t(" → {targetLabel}’ye devretti", { targetLabel }) : t(" → gruba devretti");
      text = `${actor}${detail}`;
      task = message.content;
    } else {
      detail = targetLabel ? t(", {targetLabel}'ı davet etti.", { targetLabel }) : t(" gruba bir bot davet etti.");
      text = `${actor}${detail}`;
    }
  } else if (message.type === "leave") text = t("{agentName} gruptan ayrıldı{part}", { agentName: agentName(message.agent_id), part: message.content ? ` · ${message.content}` : "" });
  else if (message.type === "room_closed") text = t("Grup sohbeti kapatıldı");
  else if (message.content.startsWith("invite_dispatch_failed:") || message.content.startsWith("invite_failed:") || message.content.startsWith("group_start_failed:")) {
    const targetID = message.content.slice(message.content.indexOf(":") + 1);
    text = t("{agentName} davet edilemedi", { agentName: agentName(targetID) });
  } else {
    // A delivery lands here only when it is damaged; a file's and a page's content is empty. No row stays blank.
    const kind = groupDeliveryKind(message.type);
    if (kind) text = oneLine(message.content) || subagentNoticeLine(agentName(message.agent_id), kind);
    else if (!oneLine(message.content)) text = t("Grup sohbeti güncellendi");
  }

  return {
    text,
    ...(task !== undefined ? { task } : {}),
    ...(actor !== undefined ? { actor } : {}),
    ...(detail !== undefined ? { detail } : {}),
  };
}
