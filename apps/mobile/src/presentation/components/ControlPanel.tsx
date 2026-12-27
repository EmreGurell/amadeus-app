import { useMemo } from 'react';
import { FlatList, StyleSheet, Text, TouchableOpacity, View } from 'react-native';
import type { Agent, Task } from '../../domain/entities.ts';
import { icons } from '../navigation.ts';
import { colors, radius, spacing, typography } from '../theme.ts';
import { IconButton } from './IconButton.tsx';
import { font, sans } from '../font.ts';
import { resolveAgentLabel, taskStatusColor, taskStatusLabel } from '../format.ts';

export function ControlPanel({ tasks, agents, error, onRefresh, onSelectTask }: {
  tasks: Task[]; agents: Agent[]; error: string; onRefresh: () => void;
  onSelectTask: (task: Task, agentName: string) => void;
}) {
  const agentNames = useMemo(() => new Map(agents.map((agent) => [agent.id, agent.name])), [agents]);
  return <View style={styles.container}>
    <AgentStrip agents={agents} />
    <View style={styles.listHeader}>
      <Text style={styles.section}>Görevler</Text>
      <IconButton icon={icons.refresh} label="Yenile" variant="plain" size={36} onPress={onRefresh} />
    </View>
    {error !== '' && <Text style={styles.error}>{error}</Text>}
    <FlatList data={tasks} keyExtractor={(item) => String(item.id)}
      ListEmptyComponent={<Text style={styles.empty}>Görev yok</Text>}
      renderItem={({ item }) => {
        const agentName = resolveAgentLabel(item, agentNames);
        return <TaskRow task={item} agentName={agentName} onPress={() => onSelectTask(item, agentName)} />;
      }} />
  </View>;
}

function AgentStrip({ agents }: { agents: Agent[] }) {
  if (agents.length === 0) return null;
  return <View style={styles.agentStrip}>
    <View style={styles.agentRow}>
      {agents.map((agent) => <View key={agent.id} style={styles.agentChip}>
        <Text style={styles.agentChipText}>{agent.name}</Text>
      </View>)}
    </View>
  </View>;
}

function TaskRow({ task, agentName, onPress }: { task: Task; agentName: string; onPress: () => void }) {
  return <TouchableOpacity style={styles.taskRow} onPress={onPress}>
    <View style={[styles.statusDot, { backgroundColor: taskStatusColor(task.status) }]} />
    <View style={styles.taskBody}>
      <Text style={styles.taskPrompt} numberOfLines={2}>{task.prompt}</Text>
      <Text style={styles.taskMeta}>{agentName} · {taskStatusLabel(task.status)}</Text>
    </View>
  </TouchableOpacity>;
}

const styles = StyleSheet.create({
  container: { flex: 1, borderTopWidth: 1, borderTopColor: colors.border, paddingTop: spacing.lg, gap: spacing.xs },
  section: { color: colors.mutedForeground, ...sans(typography.fontWeight.medium), fontSize: typography.fontSize.sm, marginBottom: spacing.sm },
  empty: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.base, paddingVertical: spacing.lg },
  error: { color: colors.error, fontFamily: font.sans, fontSize: typography.fontSize.sm },
  listHeader: { flexDirection: 'row', justifyContent: 'space-between', alignItems: 'center' },
  agentStrip: { marginBottom: spacing.lg },
  agentRow: { flexDirection: 'row', flexWrap: 'wrap', gap: spacing.sm },
  agentChip: { backgroundColor: colors.secondary, borderWidth: 1, borderColor: colors.border, borderRadius: radius.md, paddingHorizontal: spacing.md, paddingVertical: spacing.xs },
  agentChipText: { color: colors.foreground, ...sans(typography.fontWeight.medium), fontSize: typography.fontSize.sm },
  taskRow: {
    flexDirection: 'row', gap: spacing.md, alignItems: 'center', backgroundColor: colors.card,
    borderWidth: 1, borderColor: colors.border, borderRadius: radius.lg, padding: spacing.md, marginBottom: spacing.sm,
  },
  taskBody: { flex: 1, gap: spacing.xs },
  taskPrompt: { color: colors.foreground, fontFamily: font.sans, fontSize: typography.fontSize.base, lineHeight: typography.lineHeight.base },
  taskMeta: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: typography.lineHeight.sm },
  statusDot: { width: spacing.sm, height: spacing.sm, borderRadius: spacing.sm / 2 },
});
