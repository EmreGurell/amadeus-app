import { Redirect, useRouter } from 'expo-router';
import { useMemo } from 'react';
import { StyleSheet, Text } from 'react-native';
import { EmptyState } from '../../src/presentation/components/EmptyState.tsx';
import { IconButton } from '../../src/presentation/components/IconButton.tsx';
import { LoadFailed } from '../../src/presentation/components/LoadState.tsx';
import { RoomsList } from '../../src/presentation/components/RoomsList.tsx';
import { Screen } from '../../src/presentation/components/Screen.tsx';
import { ScreenHeader } from '../../src/presentation/components/ScreenHeader.tsx';
import { font } from '../../src/presentation/font.ts';
import { avatarFor } from '../../src/presentation/agent-avatar-model.ts';
import { useAgents } from '../../src/presentation/hooks/use-agents.ts';
import { useConnectionConfig } from '../../src/presentation/hooks/use-connection-config.ts';
import { useNow } from '../../src/presentation/hooks/use-now.ts';
import { useRooms } from '../../src/presentation/hooks/use-rooms.ts';
import { drawerItems, icons } from '../../src/presentation/navigation.ts';
import { groupRooms, roomTitle } from '../../src/presentation/subagent-model.ts';
import { colors, typography } from '../../src/presentation/theme.ts';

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
  const { rooms, status, retry, source } = useRooms(config);
  const { agents } = useAgents(config);
  const nameOf = (id: string): string => agents.find((agent) => agent.id === id)?.name ?? id;
  const avatarOf = (agentId: string) => avatarFor({ agents, config, agentId });
  const groups = useMemo(() => groupRooms(rooms), [rooms]);
  const now = useNow(false);
  const { icon } = drawerItems[2];
  return <Screen>
    <ScreenHeader title="Odalar" right={<IconButton icon={icons.refresh} label="Yenile" variant="plain" size={36} onPress={retry} />} />
    {source === 'fixture' && <Text style={styles.hint}>Örnek veri · sunucudan okuma henüz açık değil</Text>}
    {status === 'error' ? <LoadFailed title="Odalar yüklenemedi" onRetry={retry} />
      : status === 'ready' && groups.length === 0 ? <EmptyState icon={icon} title="Grup sohbeti yok" />
        : <RoomsList rooms={groups} nameOf={nameOf} avatarFor={avatarOf} now={now}
          onOpen={(room) => router.push({ pathname: '/oda/[id]', params: { id: room.id, title: roomTitle(room, nameOf) } })} />}
  </Screen>;
}

const styles = StyleSheet.create({
  hint: { color: colors.textDim, fontFamily: font.sans, fontSize: typography.fontSize.xs },
});
