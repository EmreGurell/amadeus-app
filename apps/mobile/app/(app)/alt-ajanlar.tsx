import { Redirect, useLocalSearchParams, useRouter } from 'expo-router';
import { useCallback } from 'react';
import { StyleSheet, Text, View } from 'react-native';
import { BoardTasksList } from '../../src/presentation/components/BoardTasksList.tsx';
import { EmptyState } from '../../src/presentation/components/EmptyState.tsx';
import { IconButton } from '../../src/presentation/components/IconButton.tsx';
import { LoadFailed } from '../../src/presentation/components/LoadState.tsx';
import { Screen } from '../../src/presentation/components/Screen.tsx';
import { ScreenHeader } from '../../src/presentation/components/ScreenHeader.tsx';
import { SubagentsList } from '../../src/presentation/components/SubagentsList.tsx';
import { font } from '../../src/presentation/font.ts';
import { avatarFor } from '../../src/presentation/agent-avatar-model.ts';
import { useAgents } from '../../src/presentation/hooks/use-agents.ts';
import { useConnectionConfig } from '../../src/presentation/hooks/use-connection-config.ts';
import { placeOfConfig, type Place } from '../../src/domain/places.ts';
import { useNow } from '../../src/presentation/hooks/use-now.ts';
import { useSubagents } from '../../src/presentation/hooks/use-subagents.ts';
import { icons } from '../../src/presentation/navigation.ts';
import { colors, typography } from '../../src/presentation/theme.ts';

// A chat's sub-agents (read-only). `cli` is the chat's CLI session id, `title` the chat's title for the header.
export default function SubagentsScreen() {
  const { cli, title, yer } = useLocalSearchParams<{ cli?: string; title?: string; yer?: Place }>();
  const { config } = useConnectionConfig(yer);
  if (config === null) return <Redirect href="/pairing" />;
  if (!config) return null;
  return <Body config={config} cli={cli || null} chatTitle={title || ''} />;
}

function Body({ config, cli, chatTitle }: { config: NonNullable<ReturnType<typeof useConnectionConfig>['config']>; cli: string | null; chatTitle: string }) {
  const router = useRouter();
  const { subagents, tasks, status, retry } = useSubagents(config, cli);
  const { agents } = useAgents(config);
  const now = useNow(subagents.some((s) => s.state === 'working'));
  const nameOf = useCallback((id: string): string => agents.find((agent) => agent.id === id)?.name ?? id, [agents]);
  const avatarOf = (agentId: string) => avatarFor({ agents, config, agentId });
  return <Screen>
    <ScreenHeader title="Yardımcı botlar" subtitle={chatTitle || undefined}
      right={<IconButton icon={icons.refresh} label="Yenile" variant="plain" size={36} onPress={retry} />} />
    {status === 'error' ? <LoadFailed title="Yardımcı botlar yüklenemedi" onRetry={retry} />
      : status === 'ready' && subagents.length === 0 && tasks.length === 0 ? <EmptyState icon="Users" title="Bu sohbette yardımcı bot yok" />
        : <View style={styles.fill}>
          <Text style={styles.hint}>Salt okunur</Text>
          <SubagentsList board={<BoardTasksList tasks={tasks} nameOf={nameOf} />} subagents={subagents} nameOf={nameOf} avatarFor={avatarOf} now={now}
            onOpen={(subagent) => router.push({ pathname: '/alt-ajan', params: { sessionId: subagent.sessionId, agentId: subagent.agentId, cli: cli ?? '', yer: placeOfConfig(config) } })} />
        </View>}
  </Screen>;
}

const styles = StyleSheet.create({
  fill: { flex: 1, gap: 8 },
  hint: { color: colors.textDim, fontFamily: font.sans, fontSize: typography.fontSize.xs },
});
