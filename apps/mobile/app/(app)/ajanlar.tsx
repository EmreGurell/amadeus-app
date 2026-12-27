import { useRouter } from 'expo-router';
import type { Task } from '../../src/domain/entities.ts';
import { ControlPanel } from '../../src/presentation/components/ControlPanel.tsx';
import { Header } from '../../src/presentation/components/Header.tsx';
import { Screen } from '../../src/presentation/components/Screen.tsx';
import { ScreenHeader } from '../../src/presentation/components/ScreenHeader.tsx';
import { StatusDot } from '../../src/presentation/components/StatusDot.tsx';
import { useConnectionConfig } from '../../src/presentation/hooks/use-connection-config.ts';
import { useControlList } from '../../src/presentation/hooks/use-control-list.ts';
import { useReplayConnection } from '../../src/presentation/hooks/use-replay-connection.ts';

export default function Agents() {
  const router = useRouter();
  const { config } = useConnectionConfig();
  const replay = useReplayConnection(config ?? null);
  const control = useControlList(config ?? null);

  if (!config) {
    return <Screen><Header /></Screen>;
  }

  function onSelectTask(task: Task, agentName: string): void {
    router.push({ pathname: '/tasks/[id]', params: { id: String(task.id), agentName } });
  }

  return <Screen>
    <ScreenHeader title="Ajanlar" right={<StatusDot state={replay.state} />} />
    <ControlPanel
      tasks={control.tasks} agents={control.agents} error={control.error}
      onRefresh={control.refresh} onSelectTask={onSelectTask}
    />
  </Screen>;
}
