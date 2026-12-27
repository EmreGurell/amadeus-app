import { Redirect, useLocalSearchParams } from 'expo-router';
import { useMemo } from 'react';
import { StyleSheet, Text, View } from 'react-native';
import { EmptyState } from '../../../src/presentation/components/EmptyState.tsx';
import { LoadFailed } from '../../../src/presentation/components/LoadState.tsx';
import { ParticipantAvatars } from '../../../src/presentation/components/RoomsList.tsx';
import { RoomThread } from '../../../src/presentation/components/RoomThread.tsx';
import { Screen } from '../../../src/presentation/components/Screen.tsx';
import { ScreenHeader } from '../../../src/presentation/components/ScreenHeader.tsx';
import { font } from '../../../src/presentation/font.ts';
import { useAgents } from '../../../src/presentation/hooks/use-agents.ts';
import { useConnectionConfig } from '../../../src/presentation/hooks/use-connection-config.ts';
import { useNow } from '../../../src/presentation/hooks/use-now.ts';
import { useRoomMessages, useRooms } from '../../../src/presentation/hooks/use-rooms.ts';
import { avatarFor } from '../../../src/presentation/agent-avatar-model.ts';
import { roomRows } from '../../../src/presentation/subagent-model.ts';
import { colors, spacing, typography } from '../../../src/presentation/theme.ts';

type Config = NonNullable<ReturnType<typeof useConnectionConfig>['config']>;

// One group chat's messages (read-only). The title travels with the route; the participants come from the list.
export default function RoomScreen() {
  const { id, title } = useLocalSearchParams<{ id: string; title?: string }>();
  const { config } = useConnectionConfig();
  if (config === null) return <Redirect href="/pairing" />;
  if (!config) return null;
  return <Body key={id} config={config} roomId={id} title={title || 'Oda'} />;
}

function Body({ config, roomId, title }: { config: Config; roomId: string; title: string }) {
  const { messages, status, retry, source } = useRoomMessages(config, roomId);
  const { rooms } = useRooms(config);
  const { agents } = useAgents(config);
  const nameOf = (id: string): string => agents.find((agent) => agent.id === id)?.name ?? id;
  const avatarOf = (agentId: string) => avatarFor({ agents, config, agentId });
  const rows = useMemo(() => roomRows(messages, nameOf), [messages, agents]);
  const room = rooms.find((candidate) => candidate.id === roomId);
  const now = useNow(false);
  return <Screen>
    <ScreenHeader title={title} />
    {room && <View style={styles.people}>
      <ParticipantAvatars agentIds={room.participants.filter((p) => !p.left).map((p) => p.agentId)} avatarFor={avatarOf} size={28} />
      <Text style={styles.hint}>{source === 'fixture' ? 'Örnek veri · salt okunur' : 'Salt okunur'}</Text>
    </View>}
    {status === 'error' ? <LoadFailed title="Mesajlar yüklenemedi" onRetry={retry} />
      : status === 'ready' && rows.length === 0 ? <EmptyState icon="MessageSquare" title="Henüz mesaj yok" />
        : <RoomThread rows={rows} nameOf={nameOf} avatarFor={avatarOf} now={now} />}
  </Screen>;
}

const styles = StyleSheet.create({
  people: { flexDirection: 'row', alignItems: 'center', justifyContent: 'space-between', gap: spacing.md },
  hint: { color: colors.textDim, fontFamily: font.sans, fontSize: typography.fontSize.xs },
});
