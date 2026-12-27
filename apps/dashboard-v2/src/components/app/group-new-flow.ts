import type { Agent, GroupPostResult, GroupRoom } from "@/lib/api";
import { roomParticipantName } from "./group-brand-data.ts";
import { groupPostWarning } from "./group-notice.ts";
import { t } from "@amadeus/chat-core/i18n";

export interface GroupNewOutcome {
  group: GroupRoom;
  inviteFailures: string[];
  firstMessageFailure?: { draft: string; dispatchTo: string[]; error: string };
}

interface GroupNewInput {
  roomID: string;
  managerID: string;
  selectedAgentIDs: string[];
  workDir: string;
  firstMessage: string;
  agents: Pick<Agent, "id" | "name">[];
}

interface GroupNewRequests {
  create: (managerID: string, workDir: string, roomID: string) => Promise<GroupRoom>;
  get: (roomID: string) => Promise<GroupRoom>;
  invite: (groupID: string, agentID: string) => Promise<void>;
  post: (groupID: string, message: string, dispatchTo: string[]) => Promise<GroupPostResult>;
}

function errorText(error: unknown): string {
  return error instanceof Error ? error.message : t("Grup sohbeti başlatılamadı");
}

export function newGroupRoomID(): string {
  return `rm-${crypto.randomUUID().replaceAll("-", "").slice(0, 16)}`;
}

export async function createGroupWithFirstMessage(
  input: GroupNewInput,
  requests: GroupNewRequests,
): Promise<GroupNewOutcome> {
  let group: GroupRoom;
  try {
    group = await requests.create(input.managerID, input.workDir, input.roomID);
  } catch (createError) {
    try {
      group = await requests.get(input.roomID);
    } catch {
      throw createError;
    }
  }
  const inviteFailures = group.start_error
    ? [t("Yönetici ilk turu başlatamadı: {starterror}", { starterror: group.start_error })] : [];

  for (const agentID of input.selectedAgentIDs) {
    try {
      await requests.invite(group.id, agentID);
    } catch (error) {
      inviteFailures.push(`${roomParticipantName(agentID, input.agents)}: ${errorText(error)}`);
    }
  }

  const dispatchTo = [input.managerID, ...input.selectedAgentIDs];
  try {
    const posted = await requests.post(group.id, input.firstMessage.trim(), dispatchTo);
    if (posted.unknown_mentions?.length) {
      inviteFailures.push(t("Bulunamayan bot: {names}", { names: posted.unknown_mentions.join(", ") }));
    }
    if (posted.dispatch_failed?.length) {
      inviteFailures.push(t("Turu başlatılamayan botlar: {dispatchfailed}", { dispatchfailed: posted.dispatch_failed.join(", ") }));
    }
    if (posted.no_mentions) {
      const warning = groupPostWarning({ no_mentions: true });
      if (warning) inviteFailures.push(warning);
    }
    return { group, inviteFailures };
  } catch (error) {
    return {
      group,
      inviteFailures,
      firstMessageFailure: {
        draft: input.firstMessage,
        dispatchTo: [...dispatchTo],
        error: t("İlk mesaj gönderilemedi: {errorText}", { errorText: errorText(error) }),
      },
    };
  }
}
