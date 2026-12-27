import { StyleSheet, Text, TouchableOpacity, View } from 'react-native';
import { subagentNoticeLine } from '@amadeus/chat-core';
import type { Subagent } from '../../domain/subagents.ts';
import { font, sans } from '../font.ts';
import { colors, radius, spacing, typography } from '../theme.ts';
import { Icon } from './Icon.tsx';

// The main chat's mark of what its sub-agents handed to the person (desktop subagent-notice-strip.tsx): who, and of which
// kind. The thing itself is in the sub-agent's transcript. `waiting`: the ones not opened yet, the newest first.
export function SubagentNoticeStrip({ waiting, nameOf, onOpen }: {
  waiting: Subagent[]; nameOf: (agentId: string) => string; onOpen: (subagent: Subagent) => void;
}) {
  const newest = waiting[0];
  if (!newest?.lastNotice) return null;
  return <View accessibilityLabel="Yardımcı bot haberleri" style={styles.strip}>
    <Icon name="Bell" size={14} color={colors.textDim} strokeWidth={1.75} />
    <Text numberOfLines={1} style={styles.label}>{subagentNoticeLine(nameOf(newest.agentId), newest.lastNotice.kind)}</Text>
    {waiting.length > 1 && <Text numberOfLines={1} style={styles.more}>{`${waiting.length - 1} haber daha`}</Text>}
    <TouchableOpacity accessibilityRole="button" hitSlop={8} onPress={() => onOpen(newest)}>
      <Text style={styles.view}>Görüntüle</Text>
    </TouchableOpacity>
  </View>;
}

const styles = StyleSheet.create({
  strip: {
    flexDirection: 'row', alignItems: 'center', gap: spacing.sm, borderRadius: radius.lg, borderWidth: 1,
    borderColor: colors.panelBorder, backgroundColor: colors.surfaceRaised, paddingHorizontal: spacing.md, paddingVertical: spacing.sm,
  },
  label: { flex: 1, color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm },
  more: { flexShrink: 0, color: colors.textDim, fontFamily: font.sans, fontSize: typography.fontSize.sm },
  view: { color: colors.foreground, ...sans(typography.fontWeight.medium), fontSize: typography.fontSize.sm },
});
