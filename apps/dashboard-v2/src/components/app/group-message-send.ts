import type { GroupPostResult } from "@/lib/api";

export function groupMessagePayload(message: string, recoveryDispatchTo?: readonly string[] | null): {
  message: string;
  dispatch_to?: string[];
} {
  return {
    message: message.trim(),
    ...(recoveryDispatchTo == null ? {} : { dispatch_to: [...recoveryDispatchTo] }),
  };
}

// One id per message: a retry of the same text to the same recipients (the draft stays
// in the box after a failed send) reuses it, so the gateway can tell it from a new
// message and not post twice when the first reply was lost.
export interface GroupSendAttempt { message: string; dispatchTo: string; id: string }

export function groupSendAttempt(
  previous: GroupSendAttempt | null,
  message: string,
  dispatchTo?: readonly string[],
  newId: () => string = () => crypto.randomUUID(),
): GroupSendAttempt {
  const recipients = dispatchTo ? [...dispatchTo].sort().join("\u0000") : "";
  if (previous && previous.message === message && previous.dispatchTo === recipients) return previous;
  return { message, dispatchTo: recipients, id: newId() };
}

export async function postGroupMessageAndRefresh(
  post: () => Promise<GroupPostResult>,
  refresh: () => Promise<void>,
  onRefreshError: (error: unknown) => void,
): Promise<GroupPostResult> {
  const result = await post();
  try {
    await refresh();
  } catch (error) {
    onRefreshError(error);
  }
  return result;
}
