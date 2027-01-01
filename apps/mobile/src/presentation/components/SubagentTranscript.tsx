import { ScrollView, StyleSheet, Text, View } from 'react-native';
import { font } from '../font.ts';
import type { SubagentLine } from '../subagent-model.ts';
import { colors, radius, spacing, typography } from '../theme.ts';
import { Icon } from './Icon.tsx';
import { MessageRow } from './MessageRow.tsx';

// A sub-agent's journal, read-only: task, replies, one line per tool call, approvals and turn outcomes.
export function SubagentTranscript({ lines }: { lines: SubagentLine[] }) {
  return <ScrollView contentContainerStyle={styles.content}>
    {lines.map((line) => <Line key={line.key} line={line} />)}
  </ScrollView>;
}

function Line({ line }: { line: SubagentLine }) {
  switch (line.kind) {
    case 'task':
      return <View style={styles.task}>
        <Text style={styles.taskLabel}>Görev / yönlendirme</Text>
        <Text style={styles.taskText}>{line.text}</Text>
      </View>;
    case 'text':
      return <Text style={styles.text}>{line.text}</Text>;
    case 'tool': {
      const icon = line.failed ? 'CircleX' : line.completed ? 'Check' : 'LoaderCircle';
      return <View style={styles.tool}>
        <Icon name={icon} size={18} color={line.failed ? colors.error : line.completed ? colors.success : colors.warning} />
        <Text numberOfLines={2} style={styles.toolText}>{line.text}</Text>
      </View>;
    }
    case 'approval':
      return <View style={styles.tool}>
        <Icon name="ShieldCheck" size={18} color={line.failed ? colors.error : line.completed ? colors.success : colors.warning} />
        <Text numberOfLines={3} style={styles.toolText}>{line.completed ? line.text : `${line.text} — onay bekliyor`}</Text>
      </View>;
    // Its notices, files and pages to the person (H7.3e-1): the main chat's own rows.
    case 'delivery':
      return line.row ? <MessageRow row={line.row} /> : null;
    case 'error':
      return <Text style={styles.error}>{line.text}</Text>;
    case 'done':
      return <Text style={styles.note}>{line.text}</Text>;
    default:
      return <Text style={styles.note}>{line.text}</Text>;
  }
}

const styles = StyleSheet.create({
  content: { gap: spacing.lg, paddingBottom: spacing['3xl'] },
  task: { backgroundColor: colors.pickerSelected, borderRadius: radius['2xl'], paddingHorizontal: 17, paddingVertical: spacing.md, gap: 2 },
  taskLabel: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: typography.lineHeight.sm },
  taskText: { color: colors.foreground, fontFamily: font.sans, fontSize: typography.fontSize.base, lineHeight: typography.lineHeight.base },
  text: { color: colors.foreground, fontFamily: font.sans, fontSize: typography.fontSize.base, lineHeight: typography.lineHeight.base },
  tool: { flexDirection: 'row', alignItems: 'center', gap: 9, minHeight: 32 },
  toolText: { flex: 1, color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: typography.lineHeight.sm },
  error: { color: colors.errorSoft, fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: typography.lineHeight.sm },
  note: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: typography.lineHeight.sm, textAlign: 'center' },
});
