import { t } from "@amadeus/chat-core/i18n";
// Sidebar'daki "çalışıyor" sayımı: ThreadRow ile aynı kural (akış var ya da tur durumu var).
// Onay bekleyen oturumun da tur durumu olduğundan çalışan sayılır; oturum başına en fazla bir kez.
export function countRunningSessions(
  sessionIds: Iterable<number>,
  streamingSessionIds: ReadonlySet<number>,
  turnStatuses: { has(id: number): boolean },
): number {
  const seen = new Set<number>();
  for (const id of sessionIds) {
    if (seen.has(id)) continue;
    seen.add(id);
  }
  let count = 0;
  for (const id of seen) if (streamingSessionIds.has(id) || turnStatuses.has(id)) count += 1;
  return count;
}

export interface SessionActivityCounts {
  // Sessions that are streaming or in a turn and not waiting on the user.
  working: number;
  awaitingApproval: number;
}

export type SessionActivity = "running" | "awaiting" | "idle";

export function sessionActivity(running: boolean, awaitingApproval: boolean): SessionActivity {
  if (awaitingApproval) return "awaiting";
  return running ? "running" : "idle";
}

// Splits a project's active sessions: a session waiting for approval is counted only as awaiting.
export function countSessionActivity(
  sessionIds: Iterable<number>,
  streamingSessionIds: ReadonlySet<number>,
  turnStatuses: { get(id: number): { awaitingApproval?: boolean } | undefined },
): SessionActivityCounts {
  const seen = new Set(sessionIds);
  let working = 0;
  let awaitingApproval = 0;
  for (const id of seen) {
    const status = turnStatuses.get(id);
    if (status?.awaitingApproval) awaitingApproval += 1;
    else if (status || streamingSessionIds.has(id)) working += 1;
  }
  return { working, awaitingApproval };
}

export function describeSessionActivity({ working, awaitingApproval }: SessionActivityCounts): string {
  const parts: string[] = [];
  if (working > 0) parts.push(t("{working} çalışıyor", { working }));
  if (awaitingApproval > 0) parts.push(t("{awaitingApproval} onay bekliyor", { awaitingApproval }));
  return parts.join(", ");
}
