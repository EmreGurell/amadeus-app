import { useEffect, useMemo, useRef } from 'react';
import { FlatList, StyleSheet, type ScrollView, type NativeScrollEvent, type NativeSyntheticEvent } from 'react-native';
import type { AnswerQuestion, DecideApproval } from '../../domain/chat-transport.ts';
import type { ChatRow } from '../chat-view-model.ts';
import { answerEnds, retryOf, saidAbove, waitsQuietly, type UserRow } from '../step-summary.ts';
import { spacing } from '../theme.ts';
import { AnswerActions } from './AnswerActions.tsx';
import { MessageRow } from './MessageRow.tsx';
import { Rise, Shine } from './Motion.tsx';
import { SIDE } from './Screen.tsx';

const STICK_DISTANCE = 80;
const MAX_SCROLL_RETRIES = 3;
const SCROLL_RETRY_MS = 120;

// Opens at the latest message and keeps following new content only while the
// reader is at the bottom: expanding a row higher up must not yank the list away.
// A plain FlatList is enough at chat lengths.
export interface ScrollTarget { key: string; nonce: number }

// A lone step keeps its row (and its open sheet) when more steps join it.
const keyOf = (row: ChatRow) => (row.kind === 'tool' || row.kind === 'thinking' ? `group-${row.key}` : row.key);

export function MessageList({ rows, busy = false, top = 0, onDecide, onAnswer, onRetry, scrollTo }: {
  rows: ChatRow[];
  // A turn is running.
  busy?: boolean;
  // Room for the buttons that float over the list.
  top?: number;
  onDecide?: DecideApproval;
  onAnswer?: AnswerQuestion;
  // Asks the last question again.
  onRetry?: (question: UserRow) => void;
  // Brings one row into view (the strip's "Görüntüle"); a new nonce repeats the jump to the same row.
  scrollTo?: ScrollTarget | null;
}) {
  const list = useRef<FlatList<ChatRow>>(null);
  const stuck = useRef(true);
  // Only the reader's own finger lets go of the end: a tall card that has just come also puts the end out of reach.
  const byHand = useRef(false);
  // The native view's own end: the list's reckoning leaves out the space under the last row and lags behind its growth.
  const toEnd = () => (list.current?.getNativeScrollRef() as ScrollView | null | undefined)?.scrollToEnd({ animated: false });
  const retries = useRef(0);
  // The rows a chat opens with are simply there; only what comes later rises.
  const opened = useRef(new Set(rows.map((row) => row.key)));
  // Texts already written out word by word.
  const written = useRef(new Set<string>());
  // A short turn's last text may come together with its end.
  const wasBusy = useRef(busy);
  useEffect(() => { wasBusy.current = busy; }, [busy]);
  const ends = useMemo(() => answerEnds(rows, busy), [rows, busy]);
  const again = useMemo(() => retryOf(rows, busy), [rows, busy]);
  const onScroll = ({ nativeEvent }: NativeSyntheticEvent<NativeScrollEvent>) => {
    const { contentOffset, contentSize, layoutMeasurement } = nativeEvent;
    if (contentSize.height - (contentOffset.y + layoutMeasurement.height) < STICK_DISTANCE) stuck.current = true;
    else if (byHand.current) stuck.current = false;
  };
  // What the reader has just sent is always in view.
  const said = rows.findLast((row) => row.kind === 'user')?.key;
  useEffect(() => { stuck.current = true; toEnd(); }, [said]);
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
    ref={list} data={rows} keyExtractor={keyOf} style={styles.list} contentContainerStyle={[styles.content, { paddingTop: top + spacing.lg }]}
    renderItem={({ item }) => {
      const answer = ends.get(item.key);
      const body = <MessageRow row={item} onDecide={onDecide} onAnswer={onAnswer} onReveal={() => reveal(item.key)}
        said={item.kind === 'tools' || item.kind === 'tool' || item.kind === 'thinking' ? saidAbove(rows, item.key) : undefined}
        live={(busy || wasBusy.current) && !opened.current.has(item.key) && !written.current.has(item.key)} onWritten={() => { written.current.add(item.key); }}
        after={answer ? <AnswerActions text={answer} onRetry={onRetry && again?.at === item.key ? () => onRetry(again.question) : undefined} /> : undefined} />;
      return opened.current.has(item.key) ? body : <Rise>{body}</Rise>;
    }}
    ListFooterComponent={waitsQuietly(rows, busy) ? <Shine text="Düşünüyor" /> : null}
    onScrollBeginDrag={() => { byHand.current = true; }} onMomentumScrollEnd={() => { byHand.current = false; }}
    onScrollEndDrag={({ nativeEvent }) => { if (!nativeEvent.velocity?.y) byHand.current = false; }}
    onScroll={onScroll} scrollEventThrottle={64} scrollIndicatorInsets={{ top }} keyboardDismissMode="interactive"
    onContentSizeChange={() => { if (stuck.current) toEnd(); }}
    onLayout={() => { if (stuck.current) toEnd(); }}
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
  content: { gap: spacing.xl, paddingHorizontal: SIDE, paddingBottom: spacing.xl },
});
