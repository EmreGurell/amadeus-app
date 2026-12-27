import { useSyncExternalStore } from 'react';
import { newestFirst } from '@amadeus/chat-core';
import { notificationFor, notificationHref } from '../../application/notification-policy.ts';
import { seenSubagentNoticeIds, subscribeSeenSubagentNotices } from '../../application/subagent-notices-seen.ts';
import type { MobileConnectionConfig } from '../../domain/entities.ts';
import type { Subagent } from '../../domain/subagents.ts';
import { notifyInBackground } from '../notifications.ts';
import { subagentNews, useSubagents } from './use-subagents.ts';

// The chat's sub-agents that handed something to the person it was not opened yet, the newest first (H7.3e-1). While the
// app is in the background each new one is a notification, with the fixed text of the same thing from the chat's own
// model: nobody's name and no content. `chatId` is the stored chat a tap opens; a new chat has none, as in
// use-chat-conversation.ts.
export function useSubagentNotices(config: MobileConnectionConfig, cliSessionId: string | null, chatId: number | null): Subagent[] {
  const { subagents } = useSubagents(config, cliSessionId, (news) => {
    for (const { notice } of news) {
      const notification = notificationFor({ type: `user_${notice.kind}` });
      if (notification) void notifyInBackground(notification, chatId === null ? undefined : notificationHref(chatId)).catch(() => {});
    }
  });
  const seen = useSyncExternalStore(subscribeSeenSubagentNotices, seenSubagentNoticeIds);
  return newestFirst(subagentNews(subagents).filter(({ notice }) => !seen.includes(notice.id)))
    .flatMap(({ agentId }) => subagents.find((subagent) => subagent.agentId === agentId) ?? []);
}
