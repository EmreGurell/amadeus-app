import { Redirect, useRouter } from 'expo-router';
import { useMemo } from 'react';
import { EmptyState } from '../../src/presentation/components/EmptyState.tsx';
import { LoadFailed } from '../../src/presentation/components/LoadState.tsx';
import { RoomsList } from '../../src/presentation/components/RoomsList.tsx';
import { Screen } from '../../src/presentation/components/Screen.tsx';
import { ScreenHeader } from '../../src/presentation/components/ScreenHeader.tsx';
import { avatarFor } from '../../src/presentation/agent-avatar-model.ts';
import { useAgents } from '../../src/presentation/hooks/use-agents.ts';
import { useConnectionConfig } from '../../src/presentation/hooks/use-connection-config.ts';
import { useNow } from '../../src/presentation/hooks/use-now.ts';
import { useRooms } from '../../src/presentation/hooks/use-rooms.ts';
import { drawerItems, icons } from '../../src/presentation/navigation.ts';
import { readFailure } from '../../src/presentation/notes-model.ts';
import { groupRooms, roomTitle } from '../../src/presentation/subagent-model.ts';

type Config = NonNullable<ReturnType<typeof useConnectionConfig>['config']>;

// Group chats (read-only).
export default function Rooms() {
  const { config } = useConnectionConfig();
  if (config === null) return <Redirect href="/pairing" />;
  if (!config) return null;
  return <Body config={config} />;
}

function Body({ config }: { config: Config }) {
  const router = useRouter();
  const { rooms, status, error, retry } = useRooms(config);
  const { agents } = useAgents(config);
  const nameOf = (id: string): string => agents.find((agent) => agent.id === id)?.name ?? id;
  const avatarOf = (agentId: string) => avatarFor({ agents, config, agentId });
  const groups = useMemo(() => groupRooms(rooms), [rooms]);
  const now = useNow(false);
  const { icon } = drawerItems[0];
  return <Screen>
    <ScreenHeader title="Odalar" back="/" actions={[{ icon: icons.refresh, label: 'Yenile', onPress: retry }]} />
    {status === 'error' ? <LoadFailed title={readFailure(error, 'odalar')} onRetry={retry} />
      : status === 'ready' && groups.length === 0 ? <EmptyState icon={icon} title="Grup sohbeti yok" />
        : <RoomsList rooms={groups} nameOf={nameOf} avatarFor={avatarOf} now={now}
          onOpen={(room) => router.push({ pathname: '/oda/[id]', params: { id: room.id, title: roomTitle(room, nameOf) } })} />}
  </Screen>;
}
