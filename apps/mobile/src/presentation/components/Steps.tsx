import { useState } from 'react';
import { StyleSheet, Text, TouchableOpacity, View } from 'react-native';
import type { GroupPart, ToolEntry } from '../chat-view-model.ts';
import { font, sans } from '../font.ts';
import { runningStep, stepDetail, stepSummary } from '../step-summary.ts';
import { colors, radius, spacing, typography } from '../theme.ts';
import type { ActivityKind } from '../tool-activity.ts';
import { BottomSheet } from './BottomSheet.tsx';
import { Icon, type IconName } from './Icon.tsx';
import { Shine } from './Motion.tsx';
import { ChatStatusIndicator } from './sidebar/ChatActivity.tsx';

export const activityIcon: Record<ActivityKind, IconName> = {
  command: 'SquareTerminal', read: 'FileSearch', search: 'Search', edit: 'Pencil', web: 'Globe2', mcp: 'Plug', other: 'Wrench',
};

/** What the bot did, in one line (Penpot 3.1, 3.2); a touch lists the steps (3.3). */
export function Steps({ parts }: { parts: GroupPart[] }) {
  const [open, setOpen] = useState(false);
  const now = runningStep(parts);
  const summary = stepSummary(parts);
  const note = parts.length === 1 && parts[0]!.kind === 'tool' ? parts[0]!.entry.note : undefined;
  return <View>
    <TouchableOpacity accessibilityRole="button" accessibilityLabel={now ?? [summary.text, summary.failed].filter(Boolean).join(', ')}
      accessibilityHint="Adımları gösterir" style={styles.line} onPress={() => setOpen(true)}>
      {now ? <ChatStatusIndicator status="running" size={18} decorative />
        : <Icon name={summary.failed ? 'CircleAlert' : summary.stopped ? 'Circle' : 'Check'} size={18} color={summary.failed ? colors.error : colors.mutedForeground} />}
      {now ? <Shine text={now} /> : <Text numberOfLines={1} style={styles.label}>{summary.text}</Text>}
      {!now && summary.failed && <Text numberOfLines={1} style={styles.failed}>{summary.failed}</Text>}
      <Icon name="ChevronRight" size={16} color={colors.mutedForeground} />
    </TouchableOpacity>
    {note && <Text selectable style={styles.note}>{note}</Text>}
    {open && <BottomSheet visible title="Adımlar" onClose={() => setOpen(false)}>
      {parts.map((part) => <Step key={part.key} part={part} first={parts.length === 1} />)}
    </BottomSheet>}
  </View>;
}

// A step opens to its parameters, its command and what came back.
function Step({ part, first }: { part: GroupPart; first: boolean }) {
  const [open, setOpen] = useState(first);
  if (part.kind === 'thinking') {
    return <View>
      <Row icon="Lightbulb" title={part.streaming ? 'Düşünüyor' : 'Düşündü'} open={open} onPress={() => setOpen(!open)} running={part.streaming} />
      {open && <Text selectable style={styles.thinking}>{part.text}</Text>}
    </View>;
  }
  const { entry } = part;
  const detail = stepDetail(entry);
  const more = entry.detail !== '' || Boolean(entry.command) || entry.params !== undefined || Boolean(entry.note);
  return <View>
    <Row icon={activityIcon[entry.kind]} title={entry.label} detail={detail?.text} failed={detail?.failed} running={entry.status === 'running'} done={entry.status === 'done'}
      open={open} onPress={more ? () => setOpen(!open) : undefined} />
    {open && more && <StepMore entry={entry} />}
  </View>;
}

function Row({ icon, title, detail, failed = false, running = false, done = false, open, onPress }: {
  icon: IconName; title: string; detail?: string; failed?: boolean; running?: boolean; done?: boolean; open: boolean; onPress?: () => void;
}) {
  return <TouchableOpacity disabled={!onPress} accessibilityRole="button" accessibilityState={{ expanded: open }} style={styles.row} onPress={onPress}>
    <Icon name={icon} size={22} color={failed ? colors.error : colors.mutedForeground} />
    <View style={styles.rowText}>
      <Text numberOfLines={1} style={styles.title}>{title}</Text>
      {detail && <Text numberOfLines={open ? undefined : 1} style={[styles.detail, failed && styles.failedText]}>{detail}</Text>}
    </View>
    {running ? <ChatStatusIndicator status="running" size={18} decorative /> : done ? <Icon name="Check" size={20} color={colors.foreground} /> : null}
  </TouchableOpacity>;
}

function StepMore({ entry }: { entry: ToolEntry }) {
  return <View style={styles.more}>
    {entry.note && <Text selectable style={[styles.detail, styles.failedText]}>{entry.note}</Text>}
    {Boolean(entry.command) ? <Text selectable accessibilityLabel="Komut" style={styles.code}>{entry.command}</Text>
      : entry.params !== undefined && <Text selectable accessibilityLabel="Parametreler" style={styles.code}>{entry.params}</Text>}
    {entry.detail !== '' && <Text selectable accessibilityLabel="Çıktı" style={[styles.code, styles.output]}>{entry.detail}</Text>}
  </View>;
}

const styles = StyleSheet.create({
  line: { minHeight: 32, flexDirection: 'row', alignItems: 'center', gap: 9 },
  label: { flexShrink: 1, color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: typography.lineHeight.sm },
  failed: { flexShrink: 0, color: colors.error, fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: typography.lineHeight.sm },
  failedText: { color: colors.error },
  note: { color: colors.errorSoft, fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: typography.lineHeight.sm, paddingLeft: 27 },
  row: { minHeight: 56, flexDirection: 'row', alignItems: 'center', gap: 14, paddingVertical: 6 },
  rowText: { flex: 1, minWidth: 0 },
  title: { color: colors.foreground, ...sans('500'), fontSize: typography.fontSize.base, lineHeight: typography.lineHeight.base },
  detail: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: typography.lineHeight.sm },
  more: { gap: spacing.sm, paddingBottom: spacing.md },
  code: { color: colors.foreground, fontFamily: font.mono, fontSize: 13, lineHeight: 19, backgroundColor: colors.surface, borderRadius: radius.lg, padding: spacing.md, overflow: 'hidden' },
  output: { color: colors.mutedForeground },
  thinking: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: 22, paddingBottom: spacing.md },
});
