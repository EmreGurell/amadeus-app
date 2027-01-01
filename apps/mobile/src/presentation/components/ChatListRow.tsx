import { useSyncExternalStore } from 'react';
import { StyleSheet, Text, View } from 'react-native';
import { chatActivity } from '../../application/chat-activity.ts';
import type { ChatSessionSummary } from '../../domain/entities.ts';
import { activityOf, formatRelativeTime } from '../chat-list-row-model.ts';
import { font } from '../font.ts';
import { colors, typography } from '../theme.ts';
import { SheetRow } from './SheetRow.tsx';
import { ChatStatusIndicator } from './sidebar/ChatActivity.tsx';

// A chat with its last words and when they were said; what runs or waits shows in place of the time.
export function ChatListRow({ session, now, preview, onOpen }: { session: ChatSessionSummary; now: Date; preview?: string | null; onOpen: (sessionId: number) => void }) {
  const activity = useSyncExternalStore(chatActivity.subscribe, chatActivity.getSnapshot);
  const status = activity.get(session.id) ?? 'idle';
  return <SheetRow label={session.title} detail={preview || undefined} onPress={() => onOpen(session.id)}
    trailing={status === 'idle' ? <View><Text style={styles.time}>{formatRelativeTime(activityOf(session), now)}</Text></View> : <ChatStatusIndicator status={status} size={18} />} />;
}

const styles = StyleSheet.create({
  time: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm, fontVariant: ['tabular-nums'] },
});
