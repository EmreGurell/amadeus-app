import { Pressable, ScrollView, StyleSheet, Text, View } from 'react-native';
import type { Agent, MobileConnectionConfig } from '../../domain/entities.ts';
import { avatarFor } from '../agent-avatar-model.ts';
import type { AgentsView, WorkRow } from '../agents-view.ts';
import { font } from '../font.ts';
import { icons } from '../navigation.ts';
import { colors, spacing, typography } from '../theme.ts';
import { AgentAvatar } from './AgentAvatar.tsx';
import { Icon } from './Icon.tsx';
import { tick } from './Motion.tsx';
import { Section } from './Section.tsx';
import { SheetRow } from './SheetRow.tsx';
import { ChatStatusIndicator } from './sidebar/ChatActivity.tsx';

export function AgentsList({ view, agents, config, error, onTask, onAgent, onMenu }: {
  view: AgentsView; agents: Agent[]; config: MobileConnectionConfig; error: string; onTask: (row: WorkRow) => void; onAgent: (agent: Agent) => void;
  // What can be done with a bot, beside the finger.
  onMenu: (agent: Agent, y: number) => void;
}) {
  const face = (agentId: string | null) => <AgentAvatar avatar={avatarFor({ agents, config, agentId: agentId ?? '' })} size={40} shape="circle" />;
  // A bot at work can be changed too; an ended job's row is about the job, and still leads to its bot.
  const menuOf = (agentId: string | null) => { const agent = agents.find((entry) => entry.id === agentId); return agent && ((y: number) => { tick(); onMenu(agent, y); }); };
  const rows = (title: string, list: WorkRow[], status: 'awaiting' | 'running' | 'idle') => list.length > 0 && <Section title={title}>
    {list.map((row) => <SheetRow key={row.key} leading={face(row.agentId)} label={row.name} detail={row.detail}
      trailing={<ChatStatusIndicator status={status} size={18} decorative />} onPress={() => onTask(row)} onLongPress={menuOf(row.agentId)} />)}
  </Section>;
  return <ScrollView contentContainerStyle={styles.content} style={styles.list}>
    {error !== '' && <Text accessibilityRole="alert" style={styles.error}>{error}</Text>}
    {rows('Seni bekliyor', view.waiting, 'awaiting')}
    {rows('Çalışıyor', view.working, 'running')}
    {view.idle.length > 0 && <Section title="Boşta">
      {view.idle.map((agent) => <View key={agent.id}><SheetRow leading={face(agent.id)} label={agent.name} detail={agent.task || undefined} onPress={() => onAgent(agent)} onLongPress={menuOf(agent.id)}
        trailing={<Pressable accessibilityRole="button" accessibilityLabel={`${agent.name} seçenekleri`} hitSlop={10} style={styles.more} onPress={(event) => onMenu(agent, event.nativeEvent.pageY)}><Icon name={icons.more} size={22} color={colors.mutedForeground} /></Pressable>} /></View>)}
    </Section>}
    {rows('Biten işler', view.ended, 'idle')}
  </ScrollView>;
}

const styles = StyleSheet.create({
  list: { marginTop: -spacing.lg },
  content: { paddingBottom: spacing['3xl'] },
  more: { width: 32, height: 40, alignItems: 'center', justifyContent: 'center' },
  error: { color: colors.error, fontFamily: font.sans, fontSize: typography.fontSize.sm, marginTop: spacing.lg },
});
