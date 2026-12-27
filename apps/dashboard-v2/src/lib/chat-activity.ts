// The chat list's order (H7.2f): the last activity, newest first. A chat without one (an older backend, an older
// row) counts from its creation. The id settles equal times, so the order does not shuffle between loads.
export interface ChatActivityStamp { id: number; created_at: string; last_activity_at?: string | null }

export const activityAt = (session: Pick<ChatActivityStamp, "created_at" | "last_activity_at">): string =>
  session.last_activity_at ?? session.created_at;

export function newestActivityFirst(left: ChatActivityStamp, right: ChatActivityStamp): number {
  return activityAt(right).localeCompare(activityAt(left)) || right.id - left.id;
}
