import { memo, useMemo, useState } from 'react';
import { StyleSheet, Text, TouchableOpacity, View } from 'react-native';
import type { BoardTask } from '@amadeus/chat-core';
import { boardView, type BoardTone } from '../board-tasks-model.ts';
import { font, sans } from '../font.ts';
import { colors, radius, spacing, typography } from '../theme.ts';

const toneColor: Record<BoardTone, string> = { running: colors.statusRunning, done: colors.statusDone, muted: colors.mutedForeground };

// The chat's shared task board, read only. Subjects are plain Text: never markdown.
// Memoized: the screen draws again with every poll, the board rarely changes.
export const BoardTasksList = memo(function BoardTasksList({ tasks, nameOf }: { tasks: readonly BoardTask[]; nameOf: (agentId: string) => string }) {
  const [expanded, setExpanded] = useState(false);
  const view = useMemo(() => boardView(tasks, nameOf, expanded), [tasks, nameOf, expanded]);
  if (!view) return null;
  return <View style={styles.section}>
    <Text accessibilityRole="header" style={styles.heading}>{view.heading}</Text>
    <View accessibilityRole="list" style={styles.list}>
      {view.rows.map((row) => <View key={row.id} accessible accessibilityLabel={row.a11yLabel} style={styles.row}>
        <Text importantForAccessibility="no" style={[styles.mark, { color: toneColor[row.tone] }]}>{row.mark}</Text>
        <View style={styles.body}>
          <Text numberOfLines={2} style={styles.subject}>{row.subject}</Text>
          {row.activeForm && <Text numberOfLines={1} style={styles.detail}>{row.activeForm}</Text>}
          {row.blocked && <Text numberOfLines={1} style={styles.detail}>{row.blocked}</Text>}
        </View>
        {row.ownerName && <Text numberOfLines={1} style={styles.owner}>{row.ownerName}</Text>}
      </View>)}
    </View>
    {view.toggle && <TouchableOpacity accessibilityRole="button" accessibilityLabel={view.toggle.label}
      accessibilityState={{ expanded: view.toggle.expanded }} onPress={() => setExpanded((open) => !open)} style={styles.toggle}>
      <Text style={styles.toggleText}>{view.toggle.expanded ? '▾' : '▸'} {view.toggle.label}</Text>
    </TouchableOpacity>}
  </View>;
});

const styles = StyleSheet.create({
  section: { gap: spacing.sm },
  heading: { color: colors.mutedForeground, ...sans(typography.fontWeight.medium), fontSize: typography.fontSize.sm },
  list: { gap: spacing.xs },
  row: {
    flexDirection: 'row', alignItems: 'flex-start', gap: spacing.md, backgroundColor: colors.card, borderWidth: 1,
    borderColor: colors.border, borderRadius: radius.lg, padding: spacing.md,
  },
  mark: { fontFamily: font.sans, fontSize: typography.fontSize.base, lineHeight: typography.lineHeight.base, width: 16, textAlign: 'center' },
  body: { flex: 1, gap: spacing.xs },
  subject: { color: colors.foreground, fontFamily: font.sans, fontSize: typography.fontSize.base, lineHeight: typography.lineHeight.base },
  detail: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: typography.lineHeight.sm },
  owner: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm, maxWidth: '35%' },
  toggle: { minHeight: 44, justifyContent: 'center' },
  toggleText: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm },
});
