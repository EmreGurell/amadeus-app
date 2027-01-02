import { useState, type ReactNode } from 'react';
import { Animated, ScrollView, StyleSheet, Text, TouchableOpacity, View } from 'react-native';
import { font, sans } from '../font.ts';
import type { AnswerQuestion, ApprovalDecisionChoice, DecideApproval } from '../../domain/chat-transport.ts';
import { confirmOwner } from '../confirm-owner.ts';
import { QuestionCard } from './QuestionCard.tsx';
import { PluginInstallCard } from './PluginInstallCard.tsx';
import type { ApprovalCardModel } from '../approval-card-model.ts';
import type { ChatRow, TodoCard as TodoCardModel } from '../chat-view-model.ts';
import { colors, radius, spacing, typography } from '../theme.ts';
import { Button } from './Button.tsx';
import { Icon } from './Icon.tsx';
import { LiveText } from './LiveText.tsx';
import { MarkdownText } from './MarkdownText.tsx';
import { PlanApprovalCard } from './PlanApprovalCard.tsx';
import { Steps } from './Steps.tsx';
import { useActivityMotion } from './sidebar/ChatActivity.tsx';

// Desktop `motion-safe:animate-pulse`: opacity 1 -> .5 -> 1 over 2s, still under reduce-motion.
// The sidebar's `awaiting` status is exactly that pulse and already follows the platform preference.
function Pulse({ active, children }: { active: boolean; children: ReactNode }) {
  const progress = useActivityMotion(active ? 'awaiting' : 'idle');
  return <Animated.View style={{ opacity: progress.interpolate({ inputRange: [0, 1], outputRange: [1, 0.5] }) }}>{children}</Animated.View>;
}

// A screen reader reads an item as one element, its text and then its status: the icons alone say nothing aloud
// (ChatListRow's "title, Çalışıyor" style).
const todoStatusLabel: Record<TodoCardModel['items'][number]['status'], string> = {
  completed: 'tamamlandı', in_progress: 'sürüyor', pending: 'bekliyor',
};

// Desktop TodoToolPanel (H2.9e): a bordered card, open by default; the header is the list icon, "Görevler · n/m",
// the call's status word while it runs and a chevron; each item is a status icon and its text. The desktop spins an
// in-progress item; here it pulses like every other live icon on the phone.
function TodoCard({ card }: { card: TodoCardModel }) {
  const [open, setOpen] = useState(true);
  return <View style={styles.todoCard}>
    <TouchableOpacity accessibilityRole="button" accessibilityState={{ expanded: open }} style={styles.todoHead} onPress={() => setOpen(!open)}>
      <Icon name="ListTodo" size={20} color={colors.textDim} />
      <Text numberOfLines={1} style={styles.todoTitle}>{card.title}</Text>
      {card.statusText && <Text numberOfLines={1} style={[styles.statusText, { color: card.status === 'error' ? colors.error : colors.textDim }]}>{card.statusText}</Text>}
      <Icon name={open ? 'ChevronDown' : 'ChevronRight'} size={18} color={colors.mutedForeground} />
    </TouchableOpacity>
    {open && card.items.map((item) => <View key={item.key} accessible accessibilityLabel={`${item.text}, ${todoStatusLabel[item.status]}`} style={styles.todoItem}>
      {item.status === 'completed' ? <Icon name="CircleCheck" size={20} color={colors.success} />
        : item.status === 'in_progress' ? <Pulse active={card.spinning}><Icon name="LoaderCircle" size={20} color={colors.warning} /></Pulse>
          : <Icon name="Circle" size={20} color={colors.textDim} />}
      <Text style={styles.todoText}>{item.text}</Text>
    </View>)}
  </View>;
}

// A tool waiting for the person's answer. A lasting yes asks who is holding the phone first.
function ApprovalCard({ card, onDecide }: {
  card: ApprovalCardModel;
  onDecide?: DecideApproval;
}) {
  const [sending, setSending] = useState(false);
  const [detailsOpen, setDetailsOpen] = useState(false);
  const answer = (decision: ApprovalDecisionChoice) => {
    setSending(true);
    Promise.resolve(onDecide?.(card.approvalId, decision)).finally(() => setSending(false));
  };
  const always = async () => {
    setSending(true);
    if (await confirmOwner('Bu izni kalıcı olarak ver')) answer('always');
    else setSending(false);
  };
  if (card.decision) {
    return <View style={styles.decidedRow}>
      <Icon name={card.accepted ? 'Check' : 'X'} size={18} color={card.accepted ? colors.success : colors.error} />
      <Text numberOfLines={1} style={styles.decidedTarget}>{card.target}</Text>
      <Text style={styles.decidedText}>{card.decisionText}</Text>
    </View>;
  }
  return <View style={styles.card}>
    <View style={styles.cardHead}>
      <Icon name="ShieldCheck" size={22} color={colors.foreground} />
      <Text style={styles.cardTitle}>{card.title}</Text>
    </View>
    {card.target !== '' && <Text selectable style={styles.cardTarget}>{card.target}</Text>}
    {card.parts.length > 0 && <View style={styles.partList}>
      {card.parts.map((part, index) => <View key={index} accessible
        accessibilityLabel={[part.command, part.label, part.reason].filter(Boolean).join(', ')}>
        <View style={styles.partRow}>
          <Text numberOfLines={1} ellipsizeMode="tail" style={styles.partCommand}>{part.command}</Text>
          <Text style={[styles.partStatus, part.status !== 'allowed' && styles.partStatusAsks]}>{part.label}</Text>
        </View>
        {part.reason && <Text style={styles.cardNote}>{part.reason}</Text>}
      </View>)}
    </View>}
    {card.description && <Text style={styles.cardNote}>{card.description}</Text>}
    {card.details && <>
      <TouchableOpacity accessibilityRole="button" accessibilityState={{ expanded: detailsOpen }} style={styles.detailsToggle}
        onPress={() => setDetailsOpen(!detailsOpen)}>
        <Text style={styles.cardNote}>Ayrıntılar</Text>
        <Icon name={detailsOpen ? 'ChevronUp' : 'ChevronDown'} size={18} color={colors.mutedForeground} />
      </TouchableOpacity>
      {detailsOpen && <ScrollView nestedScrollEnabled style={styles.cardDetailsBox}>
        <Text selectable style={styles.cardDetails}>{card.details}</Text>
      </ScrollView>}
    </>}
    <View style={styles.cardActions}>
      <Button label="Reddet" variant="outline" disabled={sending} style={styles.action} onPress={() => answer('deny')} />
      <Button label="Sadece bu seferlik" disabled={sending} style={styles.mainAction} onPress={() => answer('once')} />
    </View>
    {card.always && <>
      <Button label="Her zaman izin ver" variant="outline" disabled={sending} onPress={() => void always()} />
      {card.always.note && <Text style={styles.cardNote}>{card.always.note}</Text>}
    </>}
    {card.onceOnlyNote && <Text style={styles.cardNote}>
      {`Bu komut yalnız tek seferlik onaylanabilir.${card.alwaysUnavailableReason ? ` Neden: ${card.alwaysUnavailableReason}` : ''}`}
    </Text>}
    {card.error && <Text style={styles.cardError}>{card.error}</Text>}
  </View>;
}

// The sub-agent that sent a notice, files or a page (H7.3e-1), ahead of the row's own text. Without one, the text alone.
const withSource = (source: string | undefined, text: string) =>
  source ? [<Text key="source" style={styles.source}>{text ? `${source} · ` : source}</Text>, text] : text;

// ChatGPT-like: the person's messages in a soft bubble on the right, the
// assistant's text unframed; tools and thinking collapse to one muted line.
export function MessageRow({ row, onDecide, onAnswer, onReveal, live = false, after, onWritten, said }: {
  row: ChatRow; onDecide?: DecideApproval; onAnswer?: AnswerQuestion; onReveal?: () => void;
  // A text only: it comes in now (LiveText), and what stands under it.
  live?: boolean; after?: ReactNode; onWritten?: () => void;
  // Steps only: the bot's words above them.
  said?: string;
}) {
  switch (row.kind) {
    case 'user': return <View style={styles.userWrap}>
      {row.autoResume && <Text style={styles.userTag}>Otomatik devam</Text>}
      {row.attachments?.map((file) => <View key={file.id} style={styles.userFile}>
        <Icon name={file.kind === 'image' ? 'Image' : 'FileText'} size={22} color={colors.mutedForeground} />
        <Text numberOfLines={1} style={styles.userFileName}>{file.name}</Text>
      </View>)}
      <View style={styles.user}><Text selectable style={styles.userText}>{row.text}</Text></View>
    </View>;
    case 'text': return row.source
      ? <View style={styles.answer}><View><Text selectable style={styles.source}>{row.source}</Text><MarkdownText text={row.text} /></View>{after}</View>
      : <View style={styles.answer}><LiveText text={row.text} live={live} after={after} onWritten={onWritten} /></View>;
    case 'thinking': return <Steps parts={[{ key: row.key, kind: 'thinking', text: row.text, streaming: row.streaming }]} said={said} />;
    // Desktop user-notice-line.tsx: a small bell, the title in medium weight, the plain text and the time.
    case 'notice': return <View style={styles.notice}>
      <View style={styles.noticeIcon}><Icon name="Bell" size={18} color={colors.textDim} /></View>
      <Text selectable style={styles.noticeText}>
        {row.source ? <Text style={styles.source}>{`${row.source} · `}</Text> : null}
        {row.title && <Text style={styles.noticeTitle}>{row.title}</Text>}
        {row.title ? ' ' : null}
        {row.text}
      </Text>
      {row.time && <Text style={styles.noticeTime}>{row.time}</Text>}
    </View>;
    // Desktop user-file-line.tsx without its actions: the phone does not download or share files yet.
    case 'files': return <View style={styles.files}>
      {(row.caption || row.time || row.source) && <View style={styles.notice}>
        <Text selectable style={styles.noticeText}>{withSource(row.source, row.caption ?? 'Dosya gönderildi')}</Text>
        {row.time && <Text style={styles.noticeTime}>{row.time}</Text>}
      </View>}
      {row.files.map((file) => <View key={file.key} style={styles.file}>
        <Icon name={file.image ? 'Image' : 'FileText'} size={22} color={colors.mutedForeground} />
        <View style={styles.fileBody}>
          <Text numberOfLines={1} ellipsizeMode="middle" style={styles.fileName}>{file.name}</Text>
          <Text numberOfLines={1} style={styles.fileDetail}>{file.detail}</Text>
          <Text numberOfLines={1} style={styles.fileDetail}>{file.hint}</Text>
        </View>
      </View>)}
    </View>;
    // Desktop user-artifact-line.tsx without its actions: the phone draws no page of the model's.
    case 'page': return <View style={styles.file}>
      <Icon name="AppWindow" size={22} color={colors.mutedForeground} />
      <View style={styles.fileBody}>
        <Text numberOfLines={1} style={styles.fileName}>{row.title}</Text>
        {Boolean(row.detail || row.source) && <Text numberOfLines={1} style={styles.fileDetail}>{withSource(row.source, row.detail)}</Text>}
        <Text numberOfLines={1} style={styles.fileDetail}>{row.hint}</Text>
      </View>
      {row.time && <Text style={styles.noticeTime}>{row.time}</Text>}
    </View>;
    case 'stopped': return <Text selectable style={styles.stopped}>{row.text}</Text>;
    case 'error': return <Text selectable style={styles.error}>{row.text}</Text>;
    case 'tool': return <Steps parts={[{ key: row.key, kind: 'tool', entry: row.entry }]} said={said} />;
    case 'approval': return <ApprovalCard card={row.card} onDecide={onDecide} />;
    case 'plan': return <PlanApprovalCard card={row.card} onDecide={onDecide} onReveal={onReveal} />;
    case 'question': return <QuestionCard card={row.card} onAnswer={onAnswer} onReveal={onReveal} />;
    case 'plugin_install': return <PluginInstallCard card={row.card} onAnswer={onAnswer} />;
    case 'todo': return <TodoCard card={row.card} />;
    case 'tools': return <Steps parts={row.parts} said={said} />;
    // Said in the chat's own menu (ChatMenu), not between the messages.
    case 'context': return null;
  }
}

const small = { fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: typography.lineHeight.sm } as const;
const plain = { fontFamily: font.sans, fontSize: typography.fontSize.base, lineHeight: typography.lineHeight.base } as const;
const code = { fontFamily: font.mono, fontSize: 13, lineHeight: 19 } as const;

const styles = StyleSheet.create({
  answer: { gap: spacing.sm },
  card: { backgroundColor: colors.surface, borderRadius: radius['2xl'], padding: spacing.lg, gap: spacing.md },
  cardHead: { flexDirection: 'row', alignItems: 'center', gap: 10 },
  cardTitle: { flex: 1, color: colors.foreground, ...plain, ...sans('500') },
  cardTarget: { ...code, color: colors.foreground, backgroundColor: colors.background, borderRadius: 14, paddingHorizontal: 14, paddingVertical: spacing.md, overflow: 'hidden' },
  cardNote: { color: colors.mutedForeground, ...small },
  partList: { gap: spacing.sm },
  partRow: { flexDirection: 'row', alignItems: 'center', gap: spacing.sm },
  partCommand: { ...code, flex: 1, minWidth: 0, color: colors.mutedForeground },
  partStatus: { flexShrink: 0, color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.xs, lineHeight: typography.lineHeight.xs },
  partStatusAsks: { color: colors.foreground, ...sans('500') },
  detailsToggle: { flexDirection: 'row', alignItems: 'center', gap: spacing.xs, minHeight: 32 },
  cardDetailsBox: { maxHeight: 260 },
  cardDetails: { ...code, color: colors.mutedForeground },
  decidedRow: { flexDirection: 'row', alignItems: 'center', gap: 9, minHeight: 32 },
  decidedTarget: { ...code, flex: 1, color: colors.mutedForeground },
  decidedText: { color: colors.mutedForeground, ...small },
  cardActions: { flexDirection: 'row', gap: 10 },
  action: { flex: 1 },
  mainAction: { flex: 1.7 },
  cardError: { color: colors.errorSoft, ...small },
  userWrap: { alignItems: 'flex-end', gap: 6 },
  userTag: { color: colors.mutedForeground, ...small },
  userFile: { maxWidth: '82%', flexDirection: 'row', alignItems: 'center', gap: 6, backgroundColor: colors.surface, borderRadius: radius.lg, paddingHorizontal: 14, paddingVertical: spacing.sm },
  userFileName: { flexShrink: 1, color: colors.foreground, ...small },
  user: { maxWidth: '82%', backgroundColor: colors.pickerSelected, borderRadius: radius['2xl'], paddingHorizontal: 17, paddingVertical: spacing.md },
  userText: { color: colors.foreground, ...plain },
  notice: { flexDirection: 'row', alignItems: 'flex-start', gap: 9 },
  noticeIcon: { marginTop: 2 },
  noticeText: { flex: 1, color: colors.mutedForeground, ...small },
  source: { color: colors.mutedForeground },
  noticeTitle: { color: colors.foreground, ...sans('500') },
  noticeTime: { flexShrink: 0, color: colors.mutedForeground, ...small, fontVariant: ['tabular-nums'] },
  files: { gap: spacing.sm },
  file: { flexDirection: 'row', alignItems: 'center', gap: 14, borderRadius: radius.xl, backgroundColor: colors.surface, paddingHorizontal: spacing.lg, paddingVertical: spacing.md },
  fileBody: { flex: 1, minWidth: 0 },
  fileName: { color: colors.foreground, ...plain, ...sans('500') },
  fileDetail: { color: colors.mutedForeground, ...small },
  stopped: { color: colors.mutedForeground, ...small },
  error: { color: colors.errorSoft, ...plain },
  todoCard: { borderRadius: radius['2xl'], backgroundColor: colors.surface, padding: spacing.lg, gap: spacing.sm },
  todoHead: { minHeight: 28, flexDirection: 'row', alignItems: 'center', gap: 10 },
  todoTitle: { flex: 1, color: colors.foreground, ...plain, ...sans('500') },
  todoItem: { flexDirection: 'row', alignItems: 'flex-start', gap: 10 },
  todoText: { flex: 1, color: colors.foreground, ...small },
  statusText: { flexShrink: 0, ...small },
});
