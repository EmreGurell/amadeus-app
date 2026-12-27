import type { GroupMessage, GroupRoom } from "@/lib/api";

export function groupMessagesAfterSeq(messages: readonly GroupMessage[]): number {
  return messages.at(-1)?.seq ?? 0;
}

export function groupMessagesToRecheck(messages: readonly GroupMessage[]): GroupMessage[] {
  return messages.filter((message) => message.files_ready === false);
}

export function mergeGroupMessages(
  previousMessages: readonly GroupMessage[],
  incomingMessages: readonly GroupMessage[],
): GroupMessage[] {
  const bySeq = new Map(previousMessages.map((message) => [message.seq, message]));
  for (const message of incomingMessages) bySeq.set(message.seq, message);
  return [...bySeq.values()].sort((left, right) => left.seq - right.seq);
}

export function groupSidebarChangedSincePoll(
  previousGroup: GroupRoom | null,
  freshGroup: GroupRoom,
  previousMessages: readonly GroupMessage[],
  incomingMessages: readonly GroupMessage[],
): boolean {
  if (!previousGroup) return false;

  const knownSequences = new Set(previousMessages.map((message) => message.seq));
  if (incomingMessages.some((message) => !knownSequences.has(message.seq))) return true;

  const previousParticipants = new Map(previousGroup.participants.map((participant) => [
    participant.agent_id,
    participant.left_at ?? null,
  ]));
  if (previousParticipants.size !== freshGroup.participants.length) return true;

  return freshGroup.participants.some((participant) =>
    previousParticipants.get(participant.agent_id) !== (participant.left_at ?? null));
}
