// When a chat last had a message; a chat from an older backend has only its creation.
export const activityOf = (session: { createdAt: string; lastActivityAt?: string | null }): string => session.lastActivityAt ?? session.createdAt;

// Desktop app-sidebar.tsx formatRelativeTime.
export function formatRelativeTime(createdAt: string | Date, now: Date): string {
  const time = new Date(createdAt).getTime();
  const difference = Math.max(0, now.getTime() - time);
  if (!Number.isFinite(time) || difference < 60_000) return 'şimdi';
  if (difference < 3_600_000) return `${Math.floor(difference / 60_000)}dk`;
  if (difference < 86_400_000) return `${Math.floor(difference / 3_600_000)}s`;
  return `${Math.floor(difference / 86_400_000)}g`;
}
