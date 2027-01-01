import type { ReactNode } from 'react';
import { ScrollView, StyleSheet, Text, TouchableOpacity, View } from 'react-native';
import { subagentNoticeLine } from '@amadeus/chat-core';
import type { Subagent } from '../../domain/subagents.ts';
import type { AgentAvatarModel } from '../agent-avatar-model.ts';
import { font, sans } from '../font.ts';
import { displayTask, foldedSearchesLabel, foldFinishedSearches, splitSubagents, subagentStatus, subagentTime, type StatusTone } from '../subagent-model.ts';
import { colors, radius, spacing, typography } from '../theme.ts';
import { AgentAvatar } from './AgentAvatar.tsx';

export const toneColor: Record<StatusTone, string> = {
  running: colors.statusRunning, done: colors.statusDone, error: colors.statusError, muted: colors.mutedForeground,
};

// A chat's sub-agents: avatar, task summary, status and time. Tapping a row opens its transcript.
export function SubagentsList({ subagents, nameOf, avatarFor, now, onOpen, board }: {
  // `board` (the chat's task list) comes first, above "Aktif".
  board?: ReactNode; subagents: Subagent[]; nameOf: (agentId: string) => string; avatarFor: (agentId: string) => AgentAvatarModel; now: number; onOpen: (subagent: Subagent) => void;
}) {
  // H6.3b: finished project searches are one counted line, not rows.
  const { rest, folded } = foldFinishedSearches(subagents, (agentId) => avatarFor(agentId).kind === 'search');
  const { active, finished } = splitSubagents(rest);
  return <ScrollView contentContainerStyle={styles.content}>
    {board}
    <Section title={`Aktif · ${active.length}`} empty="Aktif yardımcı bot yok" items={active} nameOf={nameOf} avatarFor={avatarFor} now={now} onOpen={onOpen} />
    <Section title={`Sonlanan · ${finished.length}`} items={finished} nameOf={nameOf} avatarFor={avatarFor} now={now} onOpen={onOpen}
      footer={folded > 0 ? foldedSearchesLabel(folded) : undefined} />
  </ScrollView>;
}

function Section({ title, empty, footer, items, nameOf, avatarFor, now, onOpen }: {
  title: string; empty?: string; footer?: string; items: Subagent[]; nameOf: (agentId: string) => string; avatarFor: (agentId: string) => AgentAvatarModel; now: number; onOpen: (subagent: Subagent) => void;
}) {
  return <View style={styles.section}>
    <Text style={styles.heading}>{title}</Text>
    {items.length === 0 && empty && <Text style={styles.empty}>{empty}</Text>}
    {items.map((subagent) => <Row key={subagent.sessionId} subagent={subagent} name={nameOf(subagent.agentId)} avatar={avatarFor(subagent.agentId)} now={now} onOpen={onOpen} />)}
    {footer && <Text style={styles.empty}>{footer}</Text>}
  </View>;
}

function Row({ subagent, name, avatar, now, onOpen }: { subagent: Subagent; name: string; avatar: AgentAvatarModel; now: number; onOpen: (subagent: Subagent) => void }) {
  const status = subagentStatus(subagent);
  const time = subagentTime(subagent, now);
  // The avatar's name is also right for a raw brand participant.
  const notice = subagent.lastNotice && subagentNoticeLine(avatar.name, subagent.lastNotice.kind);
  return <TouchableOpacity accessibilityRole="button" accessibilityLabel={[name, status.label, ...(notice ? [notice] : [])].join(', ')} style={styles.row} onPress={() => onOpen(subagent)}>
    <AgentAvatar avatar={avatar} size={40} shape="circle" />
    <View style={styles.body}>
      <Text numberOfLines={2} style={styles.task}>{displayTask(subagent.task, name)}</Text>
      <Text style={[styles.status, { color: toneColor[status.tone] }]}>{name} · {status.label}</Text>
      {notice && <Text numberOfLines={1} style={styles.notice}>{notice}</Text>}
    </View>
    <Text style={styles.time}>{time}</Text>
  </TouchableOpacity>;
}

const styles = StyleSheet.create({
  content: { gap: spacing['2xl'], paddingBottom: spacing['3xl'] },
  section: { gap: spacing.xs },
  heading: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: typography.lineHeight.sm },
  empty: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: typography.lineHeight.sm },
  row: { minHeight: 56, flexDirection: 'row', alignItems: 'center', gap: 14, paddingVertical: spacing.sm },
  body: { flex: 1, minWidth: 0 },
  task: { color: colors.foreground, ...sans('500'), fontSize: typography.fontSize.base, lineHeight: typography.lineHeight.base },
  status: { fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: typography.lineHeight.sm },
  notice: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: typography.lineHeight.sm },
  time: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: typography.lineHeight.sm, fontVariant: ['tabular-nums'] },
});
