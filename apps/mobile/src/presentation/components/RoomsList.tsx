import { FlatList, StyleSheet, Text, TouchableOpacity, View } from 'react-native';
import type { RoomSummary } from '../../domain/subagents.ts';
import type { AgentAvatarModel } from '../agent-avatar-model.ts';
import { font, sans } from '../font.ts';
import { formatRelative, roomStatusLabel, roomTitle } from '../subagent-model.ts';
import { colors, radius, spacing, typography } from '../theme.ts';
import { AgentAvatar } from './AgentAvatar.tsx';

const MAX_AVATARS = 4;

// Overlapping participant avatars, with "+N" for the rest.
export function ParticipantAvatars({ agentIds, avatarFor, size = 24 }: { agentIds: string[]; avatarFor: (agentId: string) => AgentAvatarModel; size?: number }) {
  const shown = agentIds.slice(0, MAX_AVATARS);
  const extra = agentIds.length - shown.length;
  return <View style={styles.avatars}>
    {shown.map((id, index) => <View key={id} style={[styles.avatar, index > 0 && { marginLeft: -size / 3 }]}><AgentAvatar avatar={avatarFor(id)} size={size} /></View>)}
    {extra > 0 && <Text style={styles.extra}>+{extra}</Text>}
  </View>;
}

export function RoomsList({ rooms, nameOf, avatarFor, now, onOpen }: {
  rooms: RoomSummary[]; nameOf: (agentId: string) => string; avatarFor: (agentId: string) => AgentAvatarModel; now: number; onOpen: (room: RoomSummary) => void;
}) {
  return <FlatList data={rooms} keyExtractor={(room) => room.id} contentContainerStyle={styles.content}
    renderItem={({ item }) => {
      const title = roomTitle(item, nameOf);
      const speaking = item.participants.some((p) => p.running);
      return <TouchableOpacity accessibilityRole="button" accessibilityLabel={`${title}, ${roomStatusLabel(item)}`} style={styles.row} onPress={() => onOpen(item)}>
        <View style={styles.top}>
          <Text numberOfLines={1} style={styles.title}>{title}</Text>
          <Text style={[styles.status, speaking && { color: colors.statusRunning }]}>{roomStatusLabel(item)}</Text>
        </View>
        {item.lastMessage && <Text numberOfLines={2} style={styles.preview}>{item.lastMessageBy ? `${nameOf(item.lastMessageBy)}: ` : ''}{item.lastMessage}</Text>}
        <View style={styles.bottom}>
          <ParticipantAvatars agentIds={item.participants.filter((p) => !p.left).map((p) => p.agentId)} avatarFor={avatarFor} />
          <Text style={styles.time}>{formatRelative(item.lastMessageAt ?? item.createdAt, now)}</Text>
        </View>
      </TouchableOpacity>;
    }} />;
}

const styles = StyleSheet.create({
  content: { gap: spacing.sm, paddingBottom: spacing['3xl'] },
  row: { backgroundColor: colors.card, borderWidth: 1, borderColor: colors.border, borderRadius: radius.lg, padding: spacing.md, gap: spacing.sm },
  top: { flexDirection: 'row', alignItems: 'center', justifyContent: 'space-between', gap: spacing.md },
  title: { flex: 1, color: colors.foreground, ...sans(typography.fontWeight.medium), fontSize: typography.fontSize.md },
  status: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm },
  preview: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.base, lineHeight: typography.lineHeight.base },
  bottom: { flexDirection: 'row', alignItems: 'center', justifyContent: 'space-between' },
  time: { color: colors.textDim, fontFamily: font.sans, fontSize: typography.fontSize.sm },
  avatars: { flexDirection: 'row', alignItems: 'center' },
  // The card-coloured ring around each overlapping square: avatar radius (md) plus the 2px ring.
  avatar: { borderRadius: radius.lg, borderWidth: 2, borderColor: colors.card },
  extra: { marginLeft: spacing.sm, color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm },
});
