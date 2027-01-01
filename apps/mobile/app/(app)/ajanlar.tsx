import { Redirect, useRouter } from 'expo-router';
import { useMemo } from 'react';
import { agentsView } from '../../src/presentation/agents-view.ts';
import { AgentsList } from '../../src/presentation/components/AgentsList.tsx';
import { Screen } from '../../src/presentation/components/Screen.tsx';
import { ScreenHeader } from '../../src/presentation/components/ScreenHeader.tsx';
import { useConnectionConfig } from '../../src/presentation/hooks/use-connection-config.ts';
import { useControlList } from '../../src/presentation/hooks/use-control-list.ts';
import { icons } from '../../src/presentation/navigation.ts';

export default function Agents() {
  const router = useRouter();
  const { config } = useConnectionConfig();
  const control = useControlList(config ?? null);
  const view = useMemo(() => agentsView(control.tasks, control.agents), [control.tasks, control.agents]);
  if (config === null) return <Redirect href="/pairing" />;
  if (!config) return null;
  return <Screen tabs>
    <ScreenHeader title="Ajanlar" actions={[{ icon: icons.search, label: 'Ara', onPress: () => router.push('/ara' as never) }]} />
    <AgentsList view={view} agents={control.agents} config={config} error={control.error}
      onTask={(row) => router.push({ pathname: '/tasks/[id]', params: { id: String(row.task.id), agentName: row.name } })}
      onAgent={(agent) => router.dismissTo(`/?agent=${encodeURIComponent(agent.id)}&fresh=${Date.now()}` as never)} />
  </Screen>;
}
