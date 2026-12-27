import { useEffect, useRef, useState, type ReactNode } from 'react';
import { Animated, ScrollView, StyleSheet, Text, TouchableOpacity, View } from 'react-native';
import Svg, { Line } from 'react-native-svg';
import { font, sans } from '../font.ts';
import { commandResultFailed, commandResultLabel } from '../command-result.ts';
import type { AnswerQuestion, DecideApproval } from '../../domain/chat-transport.ts';
import { QuestionCard } from './QuestionCard.tsx';
import { PluginInstallCard } from './PluginInstallCard.tsx';
import type { ApprovalCardModel } from '../approval-card-model.ts';
import type { ChatRow, TodoCard as TodoCardModel, ToolEntry, ToolStatus } from '../chat-view-model.ts';
import type { ActivityKind } from '../tool-activity.ts';
import { colors, radius, spacing, typography } from '../theme.ts';
import { Button } from './Button.tsx';
import { Icon, type IconName } from './Icon.tsx';
import { MarkdownText } from './MarkdownText.tsx';
import { PlanApprovalCard } from './PlanApprovalCard.tsx';
import { ContextGauge } from './ContextGauge.tsx';
import { useActivityMotion } from './sidebar/ChatActivity.tsx';

// Desktop message-parts.tsx:813-819, same lucide icons; drawn at strokeWidth 1.75 (:817).
const activityIcon: Record<ActivityKind, IconName> = {
  command: 'SquareTerminal', read: 'FileSearch', search: 'Search', edit: 'Pencil', web: 'Globe2', mcp: 'Plug', other: 'Wrench',
};
const ACTIVITY_STROKE_WIDTH = 1.75;

// Desktop message-parts.tsx:633-644,844: status words are error / warning / text-dim.
const statusColor: Partial<Record<ToolStatus, string>> = {
  running: colors.warning, stopped: colors.textDim, error: colors.error,
};

// Desktop `motion-safe:animate-pulse`: opacity 1 -> .5 -> 1 over 2s, still under reduce-motion.
// The sidebar's `awaiting` status is exactly that pulse and already follows the platform preference.
function Pulse({ active, children }: { active: boolean; children: ReactNode }) {
  const progress = useActivityMotion(active ? 'awaiting' : 'idle');
  return <Animated.View style={{ opacity: progress.interpolate({ inputRange: [0, 1], outputRange: [1, 0.5] }) }}>{children}</Animated.View>;
}

// Desktop message-parts.tsx:958: `border-l border-dashed border-panel-border`. A one-sided dashed native border
// is unreliable on iOS, so the line is an SVG stroke (1px wide, 3 on / 3 off like the browser's dashed border).
function TimelineLine({ last }: { last: boolean }) {
  return <View pointerEvents="none" aria-hidden style={[styles.timelineLine, last && styles.timelineLineLast]}>
    <Svg width={1} height="100%">
      <Line x1={0.5} y1={0} x2={0.5} y2="100%" stroke={colors.panelBorder} strokeWidth={1} strokeDasharray="3 3" />
    </Svg>
  </View>;
}

// Desktop BashToolPanel:838-856 / GenericToolPanel: icon, label, "| description", result/status, chevron;
// the opened details hold the tool name, every parameter, the full command and the output.
// `animate`: only the newest group of a streaming turn pulses its running icon (desktop :960,962); a standalone row always may.
function ToolLine({ entry, animate = true }: { entry: ToolEntry; animate?: boolean }) {
  const [open, setOpen] = useState(false);
  const failed = entry.status === 'error';
  const expandable = entry.detail !== '' || Boolean(entry.command) || entry.params !== undefined;
  return <View>
    <TouchableOpacity disabled={!expandable} accessibilityRole="button" accessibilityState={{ expanded: open }}
      style={styles.toolLine} onPress={() => setOpen(!open)}>
      <Pulse active={animate && entry.status === 'running'}>
        <Icon name={activityIcon[entry.kind]} size={14} color={failed ? colors.error : colors.mutedForeground} strokeWidth={ACTIVITY_STROKE_WIDTH} />
      </Pulse>
      <Text numberOfLines={1} style={[styles.toolLabel, failed && styles.commandError]}>{entry.label}</Text>
      <Text numberOfLines={1} ellipsizeMode="tail" style={styles.toolDescription}>
        {entry.description ? `| ${entry.description}` : ''}</Text>
      {entry.commandResult && <Text numberOfLines={1} ellipsizeMode="tail"
        style={[styles.commandResult, commandResultFailed(entry.commandResult) && styles.commandError]}>{commandResultLabel(entry.commandResult)}</Text>}
      {entry.statusText && <Text numberOfLines={1} style={[styles.statusText, { color: statusColor[entry.status] ?? colors.textDim }]}>{entry.statusText}</Text>}
      {expandable && <Icon name={open ? 'ChevronDown' : 'ChevronRight'} size={14} color={failed ? colors.error : colors.textDim} strokeWidth={2} />}
    </TouchableOpacity>
    {entry.note && <Text style={styles.toolNote}>{entry.note}</Text>}
    {open && <View style={styles.detailBox}>
      <Text selectable accessibilityLabel="Araç" style={styles.detailMeta}>{entry.name}</Text>
      {entry.params !== undefined && <Text selectable accessibilityLabel="Parametreler" style={styles.detailMeta}>{entry.params}</Text>}
      {Boolean(entry.command) && <Text selectable accessibilityLabel="Komut" style={styles.command}>{entry.command}</Text>}
      {entry.detail !== '' && <Text selectable style={styles.detail}>{entry.detail}</Text>}
    </View>}
  </View>;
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
      <Icon name="ListTodo" size={15} color={colors.textDim} strokeWidth={2} />
      <Text numberOfLines={1} style={styles.todoTitle}>{card.title}</Text>
      {card.statusText && <Text numberOfLines={1} style={[styles.statusText, { color: (card.status && statusColor[card.status]) ?? colors.textDim }]}>{card.statusText}</Text>}
      <Icon name={open ? 'ChevronDown' : 'ChevronRight'} size={14} color={colors.textDim} strokeWidth={2} />
    </TouchableOpacity>
    {open && card.items.map((item) => <View key={item.key} accessible accessibilityLabel={`${item.text}, ${todoStatusLabel[item.status]}`} style={styles.todoItem}>
      {item.status === 'completed' ? <Icon name="CircleCheck" size={14} color={colors.success} strokeWidth={2} />
        : item.status === 'in_progress' ? <Pulse active={card.spinning}><Icon name="LoaderCircle" size={14} color={colors.warning} strokeWidth={2} /></Pulse>
          : <Icon name="Circle" size={14} color={colors.textDim} strokeWidth={2} />}
      <Text style={styles.todoText}>{item.text}</Text>
    </View>)}
  </View>;
}

// Desktop message-parts.tsx:942-943: an untouched group follows its default (open while running, failed or thinking,
// folded otherwise) and keeps following it as the turn progresses; once the reader toggles, their choice wins.
// Desktop :945-967: the header is the label and a chevron only (no icon, no folded summary); each step is joined to the
// next by a dashed line, and the newest group alone ends in a pulsing dot while it is still working.
function ToolGroup({ group }: { group: Extract<ChatRow, { kind: 'tools' }> }) {
  const [override, setOverride] = useState<boolean | null>(null);
  const open = override ?? group.open;
  return <View>
    <TouchableOpacity accessibilityRole="button" accessibilityState={{ expanded: open }} style={styles.toolLine} onPress={() => setOverride(!open)}>
      <Text numberOfLines={1} style={[styles.groupLabel, group.hasError && styles.commandError]}>{group.label}</Text>
      <Icon name={open ? 'ChevronDown' : 'ChevronRight'} size={13} color={colors.textDim} strokeWidth={2} />
    </TouchableOpacity>
    {open && <View>
      {group.parts.map((part, index) => <View key={part.key}>
        {(index < group.parts.length - 1 || group.activeDot) && <TimelineLine last={index === group.parts.length - 1} />}
        {part.kind === 'thinking'
          ? <Thinking text={part.text} streaming={part.streaming} />
          : <ToolLine entry={part.entry} animate={group.latest} />}
      </View>)}
      {group.activeDot && <View accessibilityElementsHidden importantForAccessibility="no-hide-descendants" style={styles.activeDotRow}>
        <Pulse active><View style={styles.activeDot} /></Pulse>
      </View>}
    </View>}
  </View>;
}

// Desktop message-parts.tsx:1113-1120 and reasoning.tsx: live "Düşünüyor…" while it streams, "Düşünme tamamlandı" after.
// The panel opens when streaming starts and folds itself once, one second after it ends.
function Thinking({ text, streaming = false }: { text: string; streaming?: boolean }) {
  const [open, setOpen] = useState(streaming);
  const streamed = useRef(streaming);
  const autoClosed = useRef(false);
  useEffect(() => {
    if (streaming) {
      streamed.current = true;
      setOpen(true);
      return;
    }
    if (!streamed.current || autoClosed.current) return;
    const timer = setTimeout(() => { autoClosed.current = true; setOpen(false); }, 1000);
    return () => clearTimeout(timer);
  }, [streaming]);
  return <View>
    <TouchableOpacity accessibilityRole="button" accessibilityState={{ expanded: open }} style={styles.toolLine} onPress={() => setOpen(!open)}>
      <Pulse active={streaming}><Icon name="Lightbulb" size={14} color={colors.mutedForeground} strokeWidth={2} /></Pulse>
      <Text style={styles.thinkingLabel}>{streaming ? 'Düşünüyor…' : 'Düşünme tamamlandı'}</Text>
      <Icon name={open ? 'ChevronDown' : 'ChevronRight'} size={13} color={colors.textDim} strokeWidth={2} />
    </TouchableOpacity>
    {open && <Text selectable style={styles.thinking}>{text}</Text>}
  </View>;
}

// A tool waiting for the person's answer. Only "once" and "deny" are offered on the phone.
function ApprovalCard({ card, onDecide }: {
  card: ApprovalCardModel;
  onDecide?: DecideApproval;
}) {
  const [sending, setSending] = useState(false);
  const [detailsOpen, setDetailsOpen] = useState(false);
  const answer = (decision: 'once' | 'deny') => {
    setSending(true);
    Promise.resolve(onDecide?.(card.approvalId, decision)).finally(() => setSending(false));
  };
  if (card.decision) {
    return <View style={styles.decidedRow}>
      <Icon name={card.accepted ? 'Check' : 'X'} size={14} color={card.accepted ? colors.success : colors.error} />
      <Text numberOfLines={1} style={styles.decidedTarget}>{card.target}</Text>
      <Text style={styles.decidedText}>{card.decisionText}</Text>
    </View>;
  }
  return <View style={styles.card}>
    <View style={styles.cardHead}>
      <View style={styles.pendingDot} />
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
        <Icon name={detailsOpen ? 'ChevronUp' : 'ChevronDown'} size={12} color={colors.textDim} strokeWidth={2} />
      </TouchableOpacity>
      {detailsOpen && <ScrollView nestedScrollEnabled style={styles.cardDetailsBox}>
        <Text selectable style={styles.cardDetails}>{card.details}</Text>
      </ScrollView>}
    </>}
    <View style={styles.cardActions}>
      <Button label="Reddet" variant="outline" disabled={sending} style={styles.action} onPress={() => answer('deny')} />
      <Button label="Sadece bu seferlik" disabled={sending} style={styles.action} onPress={() => answer('once')} />
    </View>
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
export function MessageRow({ row, onDecide, onAnswer, onReveal }: {
  row: ChatRow; onDecide?: DecideApproval; onAnswer?: AnswerQuestion; onReveal?: () => void;
}) {
  switch (row.kind) {
    case 'user': return <View style={styles.userWrap}>
      {row.autoResume && <Text style={styles.userTag}>Otomatik devam</Text>}
      {row.attachments?.map((file) => <View key={file.id} style={styles.userFile}>
        <Icon name={file.kind === 'image' ? 'Image' : 'FileText'} size={12} color={colors.mutedForeground} strokeWidth={2} />
        <Text numberOfLines={1} style={styles.userFileName}>{file.name}</Text>
      </View>)}
      <Text selectable style={styles.user}>{row.text}</Text>
    </View>;
    case 'text': return row.source
      ? <View><Text selectable style={styles.source}>{row.source}</Text><MarkdownText text={row.text} /></View>
      : <MarkdownText text={row.text} />;
    case 'thinking': return <Thinking text={row.text} streaming={row.streaming} />;
    // Desktop user-notice-line.tsx: a small bell, the title in medium weight, the plain text and the time.
    case 'notice': return <View style={styles.notice}>
      <View style={styles.noticeIcon}><Icon name="Bell" size={14} color={colors.textDim} strokeWidth={ACTIVITY_STROKE_WIDTH} /></View>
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
        <Icon name={file.image ? 'Image' : 'FileText'} size={16} color={colors.mutedForeground} strokeWidth={ACTIVITY_STROKE_WIDTH} />
        <View style={styles.fileBody}>
          <Text numberOfLines={1} ellipsizeMode="middle" style={styles.fileName}>{file.name}</Text>
          <Text numberOfLines={1} style={styles.fileDetail}>{file.detail}</Text>
          <Text numberOfLines={1} style={styles.fileDetail}>{file.hint}</Text>
        </View>
      </View>)}
    </View>;
    // Desktop user-artifact-line.tsx without its actions: the phone draws no page of the model's.
    case 'page': return <View style={styles.file}>
      <Icon name="AppWindow" size={16} color={colors.mutedForeground} strokeWidth={ACTIVITY_STROKE_WIDTH} />
      <View style={styles.fileBody}>
        <Text numberOfLines={1} style={styles.fileName}>{row.title}</Text>
        {Boolean(row.detail || row.source) && <Text numberOfLines={1} style={styles.fileDetail}>{withSource(row.source, row.detail)}</Text>}
        <Text numberOfLines={1} style={styles.fileDetail}>{row.hint}</Text>
      </View>
      {row.time && <Text style={styles.noticeTime}>{row.time}</Text>}
    </View>;
    case 'stopped': return <Text selectable style={styles.stopped}>{row.text}</Text>;
    case 'error': return <Text selectable style={styles.error}>{row.text}</Text>;
    case 'tool': return <ToolLine entry={row.entry} />;
    case 'approval': return <ApprovalCard card={row.card} onDecide={onDecide} />;
    case 'plan': return <PlanApprovalCard card={row.card} onDecide={onDecide} onReveal={onReveal} />;
    case 'question': return <QuestionCard card={row.card} onAnswer={onAnswer} onReveal={onReveal} />;
    case 'plugin_install': return <PluginInstallCard card={row.card} onAnswer={onAnswer} />;
    case 'todo': return <TodoCard card={row.card} />;
    case 'tools': return <ToolGroup group={row} />;
    case 'context': return <ContextGauge usage={row.usage} />;
  }
}

const styles = StyleSheet.create({
  card: { backgroundColor: colors.card, borderRadius: radius.xl, borderWidth: 1, borderColor: colors.border, padding: spacing.lg, gap: spacing.sm },
  cardHead: { flexDirection: 'row', alignItems: 'center', gap: spacing.sm },
  pendingDot: { width: 6, height: 6, borderRadius: 3, backgroundColor: colors.warning },
  cardTitle: { flex: 1, color: colors.foreground, ...sans(typography.fontWeight.medium), fontSize: typography.fontSize.base },
  cardTarget: { color: colors.mutedForeground, fontFamily: font.mono, fontSize: typography.fontSize.sm },
  cardNote: { color: colors.textDim, fontFamily: font.sans, fontSize: typography.fontSize.xs },
  partList: { gap: spacing.xs },
  partRow: { flexDirection: 'row', alignItems: 'center', gap: spacing.sm },
  partCommand: { flex: 1, minWidth: 0, color: colors.mutedForeground, fontFamily: font.mono, fontSize: typography.fontSize.sm },
  // The chip of QuestionCard.tsx, without its upper case.
  partStatus: {
    flexShrink: 0, color: colors.textDim, fontFamily: font.mono, fontSize: 10, borderWidth: 1,
    borderColor: colors.panelBorder, borderRadius: 3, paddingHorizontal: 6, paddingVertical: 1, overflow: 'hidden',
  },
  partStatusAsks: { color: colors.warning },
  detailsToggle: { flexDirection: 'row', alignItems: 'center', gap: spacing.xs, minHeight: 24 },
  cardDetailsBox: { maxHeight: 260 },
  cardDetails: { color: colors.mutedForeground, fontFamily: font.mono, fontSize: typography.fontSize.xs },
  decidedRow: { flexDirection: 'row', alignItems: 'center', gap: spacing.sm, minHeight: 28 },
  decidedTarget: { flex: 1, color: colors.mutedForeground, fontFamily: font.mono, fontSize: typography.fontSize.sm },
  decidedText: { color: colors.textDim, fontFamily: font.sans, fontSize: typography.fontSize.xs },
  cardActions: { flexDirection: 'row', gap: spacing.md, marginTop: spacing.xs },
  action: { flex: 1 },
  cardError: { color: colors.errorSoft, fontFamily: font.sans, fontSize: typography.fontSize.sm },
  userWrap: { alignItems: 'flex-end', gap: spacing.xs },
  userTag: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.xs },
  userFile: { maxWidth: '85%', flexDirection: 'row', alignItems: 'center', gap: spacing.xs, backgroundColor: colors.pickerChip, borderRadius: radius.lg, paddingHorizontal: spacing.md, paddingVertical: spacing.xs },
  userFileName: { flexShrink: 1, color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm },
  // User decision (1 Nov): mono 14px, radius.lg (10), 95% of the column; padding px-4 py-3 and bg-secondary as in
  // desktop ai-elements/message.tsx:57-58. Line height 20 = text-sm.
  user: {
    maxWidth: '95%', backgroundColor: colors.secondary, color: colors.foreground, fontFamily: font.mono,
    fontSize: typography.fontSize.base, lineHeight: typography.lineHeight.base, borderRadius: radius.lg,
    paddingHorizontal: spacing.lg, paddingVertical: spacing.md, overflow: 'hidden',
  },
  notice: { flexDirection: 'row', alignItems: 'flex-start', gap: spacing.sm },
  noticeIcon: { marginTop: 3 },
  noticeText: { flex: 1, color: colors.mutedForeground, fontFamily: font.sans, fontSize: 13, lineHeight: 20 },
  source: { color: colors.textDim },
  noticeTitle: { color: colors.foreground, ...sans(typography.fontWeight.medium) },
  noticeTime: { flexShrink: 0, color: colors.textDim, fontFamily: font.sans, fontSize: 11, lineHeight: 20, fontVariant: ['tabular-nums'] },
  files: { gap: spacing.sm },
  file: { flexDirection: 'row', alignItems: 'center', gap: spacing.sm, borderRadius: radius.lg, borderWidth: 1, borderColor: colors.panelBorder, backgroundColor: colors.surfaceRaised, paddingHorizontal: spacing.md, paddingVertical: spacing.sm },
  fileBody: { flex: 1, minWidth: 0 },
  fileName: { color: colors.foreground, fontFamily: font.sans, fontSize: 13, lineHeight: 18 },
  fileDetail: { color: colors.textDim, fontFamily: font.sans, fontSize: 11, lineHeight: 16 },
  stopped: { color: colors.textDim, fontFamily: font.sans, fontSize: typography.fontSize.sm },
  error: { color: colors.errorSoft, fontFamily: font.sans, fontSize: typography.fontSize.base },
  // Desktop TodoToolPanel: rounded-[10px] border-panel-border bg-surface-raised p-3; 13px medium title, 12px items.
  todoCard: { borderRadius: radius.lg, borderWidth: 1, borderColor: colors.panelBorder, backgroundColor: colors.surfaceRaised, padding: spacing.md, gap: spacing.xs },
  todoHead: { minHeight: 28, flexDirection: 'row', alignItems: 'center', gap: spacing.sm },
  todoTitle: { flex: 1, color: colors.foreground, ...sans(typography.fontWeight.medium), fontSize: 13 },
  todoItem: { flexDirection: 'row', alignItems: 'center', gap: spacing.sm, minHeight: 22 },
  todoText: { flex: 1, color: colors.foreground, fontFamily: font.sans, fontSize: 12 },
  toolLine: { minHeight: 40, flexDirection: 'row', alignItems: 'center', gap: spacing.sm },
  dot: { width: 6, height: 6, borderRadius: 3 },
  toolName: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm },
  // Desktop message-parts.tsx:840-841,844: 13px muted label, text-dim description, 11px status word.
  toolLabel: { flexShrink: 0, color: colors.mutedForeground, fontFamily: font.sans, fontSize: 13 },
  toolDescription: { flex: 1, minWidth: 0, color: colors.textDim, fontFamily: font.sans, fontSize: 13 },
  statusText: { flexShrink: 0, fontFamily: font.sans, fontSize: 11 },
  detailBox: { paddingLeft: spacing.lg, gap: spacing.xs },
  detailMeta: { color: colors.mutedForeground, fontFamily: font.mono, fontSize: 11.5, lineHeight: 18 },
  commandError: { color: colors.error },
  // Desktop message-parts.tsx:829: text-text-dim, text-error when the result failed.
  commandResult: { flexShrink: 1, color: colors.textDim, fontFamily: font.sans, fontSize: 11, fontVariant: ['tabular-nums'] },
  command: { color: colors.foreground, fontFamily: font.mono, fontSize: 11.5, lineHeight: 20, paddingVertical: spacing.xs },
  toolNote: { color: colors.errorSoft, fontFamily: font.sans, fontSize: typography.fontSize.xs, paddingLeft: spacing.lg },
  // Desktop :950,958,962-964: 13px muted label; line at left 7 starting under the icon; 20px dot row, 4px inset, 6px dot.
  groupLabel: { flexShrink: 1, color: colors.mutedForeground, fontFamily: font.sans, fontSize: 13 },
  thinkingLabel: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: 13 },
  timelineLine: { position: 'absolute', left: 7, width: 1, top: 30, bottom: -6 },
  timelineLineLast: { bottom: -4 },
  activeDotRow: { height: 20, paddingLeft: 4, justifyContent: 'center' },
  activeDot: { width: 6, height: 6, borderRadius: 3, backgroundColor: colors.foreground },
  detail: { color: colors.mutedForeground, fontFamily: font.mono, fontSize: typography.fontSize.xs, paddingBottom: spacing.sm },
  thinking: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.base, paddingLeft: spacing.lg, paddingBottom: spacing.sm },
});
