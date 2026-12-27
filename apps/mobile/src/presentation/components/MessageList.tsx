import { useEffect, useRef } from 'react';
import { FlatList, StyleSheet, type NativeScrollEvent, type NativeSyntheticEvent } from 'react-native';
import type { AnswerQuestion, DecideApproval } from '../../domain/chat-transport.ts';
import type { ChatRow } from '../chat-view-model.ts';
import { spacing } from '../theme.ts';
import { MessageRow } from './MessageRow.tsx';

const STICK_DISTANCE = 80;
const MAX_SCROLL_RETRIES = 3;
const SCROLL_RETRY_MS = 120;

// Opens at the latest message and keeps following new content only while the
// reader is at the bottom: expanding a tool or thinking row higher up must not
// yank the list away. A plain FlatList is enough at chat lengths.
export interface ScrollTarget { key: string; nonce: number }

export function MessageList({ rows, onDecide, onAnswer, scrollTo }: {
  rows: ChatRow[];
  onDecide?: DecideApproval;
  onAnswer?: AnswerQuestion;
  // Brings one row into view (the strip's "Görüntüle"); a new nonce repeats the jump to the same row.
  scrollTo?: ScrollTarget | null;
}) {
  const list = useRef<FlatList<ChatRow>>(null);
  const stuck = useRef(true);
  const retries = useRef(0);
  const onScroll = ({ nativeEvent }: NativeSyntheticEvent<NativeScrollEvent>) => {
    const { contentOffset, contentSize, layoutMeasurement } = nativeEvent;
    stuck.current = contentSize.height - (contentOffset.y + layoutMeasurement.height) < STICK_DISTANCE;
  };
  useEffect(() => {
    if (!scrollTo) return;
    const index = rows.findIndex((row) => row.key === scrollTo.key);
    if (index < 0) return;
    stuck.current = false;
    retries.current = 0;
    list.current?.scrollToIndex({ index, animated: true, viewPosition: 0.3 });
  }, [scrollTo?.nonce]);
  // The rejection note opens the keyboard, which shrinks the list: bring the card's bottom (note, buttons) back into view.
  const reveal = (key: string) => {
    const index = rows.findIndex((row) => row.key === key);
    if (index < 0) return;
    stuck.current = false;
    retries.current = 0;
    list.current?.scrollToIndex({ index, animated: true, viewPosition: 1 });
  };
  return <FlatList
    ref={list} data={rows} keyExtractor={(row) => row.key} style={styles.list} contentContainerStyle={styles.content}
    renderItem={({ item }) => <MessageRow row={item} onDecide={onDecide} onAnswer={onAnswer} onReveal={() => reveal(item.key)} />}
    onScroll={onScroll} scrollEventThrottle={64}
    onContentSizeChange={() => { if (stuck.current) list.current?.scrollToEnd({ animated: false }); }}
    // Rows have no fixed height; when the target is not measured yet, jump near it and let the list settle.
    onScrollToIndexFailed={({ index, averageItemLength }) => {
      list.current?.scrollToOffset({ offset: index * averageItemLength, animated: false });
      // The jump rendered rows near the target, so measuring them lets the exact scroll succeed on a retry.
      if (retries.current >= MAX_SCROLL_RETRIES) return;
      retries.current += 1;
      setTimeout(() => list.current?.scrollToIndex({ index, animated: true, viewPosition: 0.3 }), SCROLL_RETRY_MS);
    }}
    keyboardShouldPersistTaps="handled"
  />;
}

const styles = StyleSheet.create({
  list: { flex: 1 },
  // Desktop chat-messages.tsx:100: gap-5 (20) between messages.
  content: { gap: spacing.xl, paddingVertical: spacing.lg },
});
