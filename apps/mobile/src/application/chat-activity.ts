import type { TranscriptItem } from '@amadeus/chat-core';

// Rules and labels mirror dashboard-v2/src/lib/sidebar-running.ts.
export interface SessionActivityCounts {
  // Sessions that are streaming or in a turn and not waiting on the user.
  working: number;
  awaitingApproval: number;
}

export type SessionActivity = 'running' | 'awaiting' | 'idle';

export function sessionActivity(running: boolean, awaitingApproval: boolean): SessionActivity {
  if (awaitingApproval) return 'awaiting';
  return running ? 'running' : 'idle';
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
  if (working > 0) parts.push(`${working} çalışıyor`);
  if (awaitingApproval > 0) parts.push(`${awaitingApproval} onay bekliyor`);
  return parts.join(', ');
}

// Same unanswered-card rule as the chat's approval strip. Historical cards do not
// imply a live turn: only this device's streaming ChatSession publishes activity.
export function activityForChat(state: { streaming: boolean; transcript: { items: TranscriptItem[] } }): SessionActivity {
  return sessionActivity(state.streaming, state.streaming && state.transcript.items.some(isPendingApproval));
}

export function approvalDecision(item: TranscriptItem) {
  return item.decision ?? null;
}

export function isPendingApproval(item: TranscriptItem): boolean {
  return item.kind === 'approval' && Boolean(item.approvalId) && approvalDecision(item) === null;
}

export function createChatActivity() {
  let snapshot: ReadonlyMap<number, SessionActivity> = new Map();
  const listeners = new Set<() => void>();
  return {
    getSnapshot: () => snapshot,
    subscribe(listener: () => void) { listeners.add(listener); return () => { listeners.delete(listener); }; },
    set(id: number | null, activity: SessionActivity) {
      if (id === null || (snapshot.get(id) ?? 'idle') === activity) return;
      const next = new Map(snapshot);
      if (activity === 'idle') next.delete(id);
      else next.set(id, activity);
      snapshot = next;
      listeners.forEach((listener) => listener());
    },
  };
}

export const chatActivity = createChatActivity();

export function countChatActivity(ids: Iterable<number>, activity: ReadonlyMap<number, SessionActivity>): SessionActivityCounts {
  return countSessionActivity(ids, new Set(), {
    get(id) {
      const status = activity.get(id);
      return status && status !== 'idle' ? { awaitingApproval: status === 'awaiting' } : undefined;
    },
  });
}
