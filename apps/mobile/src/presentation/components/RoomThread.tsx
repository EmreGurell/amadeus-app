import { ScrollView, StyleSheet, Text, View } from 'react-native';
import type { AgentAvatarModel } from '../agent-avatar-model.ts';
import { font, sans } from '../font.ts';
import { formatRelative, type RoomRow } from '../subagent-model.ts';
import { colors, radius, spacing, typography } from '../theme.ts';
import { AgentAvatar } from './AgentAvatar.tsx';

// A room's messages, oldest first: the speaker's avatar and name above each message, mentions under it.
export function RoomThread({ rows, nameOf, avatarFor, now }: {
  rows: RoomRow[]; nameOf: (agentId: string) => string; avatarFor: (agentId: string) => AgentAvatarModel; now: number;
}) {
  return <ScrollView contentContainerStyle={styles.content}>
    {rows.map((row) => row.kind === 'note'
      ? <Text key={row.key} style={styles.note}>{row.text}</Text>
      : <View key={row.key} style={styles.message}>
        <AgentAvatar avatar={avatarFor(row.agentId)} size={28} />
        <View style={styles.body}>
          <View style={styles.meta}>
            <Text style={styles.author}>{nameOf(row.agentId)}</Text>
            <Text style={styles.time}>{formatRelative(row.at, now)}</Text>
          </View>
          <Text selectable style={styles.text}>{row.text}</Text>
          {row.mentions.length > 0 && <Text style={styles.mentions}>{row.mentions.map((id) => `@${nameOf(id)}`).join(' ')}</Text>}
        </View>
      </View>)}
  </ScrollView>;
}

const styles = StyleSheet.create({
  content: { gap: spacing.lg, paddingBottom: spacing['3xl'] },
  message: { flexDirection: 'row', gap: spacing.md },
  body: { flex: 1, gap: spacing.xs },
  meta: { flexDirection: 'row', alignItems: 'baseline', gap: spacing.sm },
  author: { color: colors.foreground, ...sans(typography.fontWeight.semibold), fontSize: typography.fontSize.base },
  time: { color: colors.textDim, fontFamily: font.sans, fontSize: typography.fontSize.xs },
  text: { color: colors.foreground, fontFamily: font.sans, fontSize: typography.fontSize.base, lineHeight: typography.lineHeight.md },
  mentions: { alignSelf: 'flex-start', color: colors.unread, fontFamily: font.sans, fontSize: typography.fontSize.sm, backgroundColor: colors.secondary, borderRadius: radius.sm, paddingHorizontal: spacing.sm, paddingVertical: 2 },
  note: { color: colors.textDim, fontFamily: font.sans, fontSize: typography.fontSize.xs, textAlign: 'center' },
});
