import { ScrollView, StyleSheet, Text, View } from 'react-native';
import type { Agent, MobileConnectionConfig } from '../../domain/entities.ts';
import { avatarFor } from '../agent-avatar-model.ts';
import type { AgentsView, WorkRow } from '../agents-view.ts';
import { font } from '../font.ts';
import { colors, spacing, typography } from '../theme.ts';
import { AgentAvatar } from './AgentAvatar.tsx';
import { Section } from './Section.tsx';
import { SheetRow } from './SheetRow.tsx';
import { ChatStatusIndicator } from './sidebar/ChatActivity.tsx';

export function AgentsList({ view, agents, config, error, onTask, onAgent }: {
  view: AgentsView; agents: Agent[]; config: MobileConnectionConfig; error: string; onTask: (row: WorkRow) => void; onAgent: (agent: Agent) => void;
}) {
  const face = (agentId: string | null) => <AgentAvatar avatar={avatarFor({ agents, config, agentId: agentId ?? '' })} size={40} shape="circle" />;
  const rows = (title: string, list: WorkRow[], status: 'awaiting' | 'running' | 'idle') => list.length > 0 && <Section title={title}>
    {list.map((row) => <SheetRow key={row.key} leading={face(row.agentId)} label={row.name} detail={row.detail}
      trailing={<ChatStatusIndicator status={status} size={18} decorative />} onPress={() => onTask(row)} />)}
  </Section>;
  return <ScrollView contentContainerStyle={styles.content} style={styles.list}>
    {error !== '' && <Text accessibilityRole="alert" style={styles.error}>{error}</Text>}
    {rows('Seni bekliyor', view.waiting, 'awaiting')}
    {rows('Çalışıyor', view.working, 'running')}
    {view.idle.length > 0 && <Section title="Boşta">
      {view.idle.map((agent) => <View key={agent.id}><SheetRow leading={face(agent.id)} label={agent.name} detail={agent.task || undefined} onPress={() => onAgent(agent)} /></View>)}
    </Section>}
    {rows('Biten işler', view.ended, 'idle')}
  </ScrollView>;
}

const styles = StyleSheet.create({
  list: { marginTop: -spacing.lg },
  content: { paddingBottom: spacing['3xl'] },
  error: { color: colors.error, fontFamily: font.sans, fontSize: typography.fontSize.sm, marginTop: spacing.lg },
});
