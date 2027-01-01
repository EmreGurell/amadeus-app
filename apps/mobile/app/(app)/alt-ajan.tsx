import { Redirect, useLocalSearchParams } from 'expo-router';
import { useEffect, useState } from 'react';
import { Alert, StyleSheet, Text, View } from 'react-native';
import { markSubagentNoticeSeen } from '../../src/application/subagent-notices-seen.ts';
import { Button } from '../../src/presentation/components/Button.tsx';
import { EmptyState } from '../../src/presentation/components/EmptyState.tsx';
import { LoadFailed } from '../../src/presentation/components/LoadState.tsx';
import { Screen } from '../../src/presentation/components/Screen.tsx';
import { ScreenHeader } from '../../src/presentation/components/ScreenHeader.tsx';
import { SubagentTranscript } from '../../src/presentation/components/SubagentTranscript.tsx';
import { toneColor } from '../../src/presentation/components/SubagentsList.tsx';
import { font } from '../../src/presentation/font.ts';
import { useAgents } from '../../src/presentation/hooks/use-agents.ts';
import { useConnectionConfig } from '../../src/presentation/hooks/use-connection-config.ts';
import { useNow } from '../../src/presentation/hooks/use-now.ts';
import { useSubagentEvents } from '../../src/presentation/hooks/use-subagent-events.ts';
import { useSubagents } from '../../src/presentation/hooks/use-subagents.ts';
import { container } from '../../src/presentation/container.ts';
import { canStop, displayTask, subagentStatus, subagentTime } from '../../src/presentation/subagent-model.ts';
import type { Place } from '../../src/domain/places.ts';
import { colors, spacing, typography } from '../../src/presentation/theme.ts';

type Config = NonNullable<ReturnType<typeof useConnectionConfig>['config']>;

// One sub-agent's transcript (read-only). The status comes from the same polled list as the previous screen.
export default function SubagentScreen() {
  const { sessionId, agentId, cli, yer } = useLocalSearchParams<{ sessionId?: string; agentId?: string; cli?: string; yer?: Place }>();
  const { config } = useConnectionConfig(yer);
  if (config === null) return <Redirect href="/pairing" />;
  if (!config) return null;
  if (!sessionId) return <Screen><ScreenHeader title="Yardımcı bot" /><EmptyState icon="Users" title="Yardımcı bot bulunamadı" /></Screen>;
  return <Body config={config} sessionId={sessionId} agentId={agentId ?? ''} cli={cli || null} />;
}

function Body({ config, sessionId, agentId, cli }: { config: Config; sessionId: string; agentId: string; cli: string | null }) {
  const { subagents, roomId, retry } = useSubagents(config, cli);
  const [stopping, setStopping] = useState(false);
  const { agents } = useAgents(config);
  const subagent = subagents.find((s) => s.sessionId === sessionId) ?? null;
  const working = subagent?.state === 'working';
  const noticeId = subagent?.lastNotice?.id;
  const events = useSubagentEvents(config, sessionId, working, noticeId);
  // Opened: the main chat's mark of it goes away.
  useEffect(() => { if (noticeId) markSubagentNoticeSeen(noticeId); }, [noticeId]);
  const now = useNow(working);
  const name = agents.find((agent) => agent.id === agentId)?.name ?? (agentId || 'Yardımcı bot');
  const status = subagent ? subagentStatus(subagent) : null;
  const stoppable = subagent !== null && canStop(subagent, roomId) && roomId !== null;
  const stop = (room: string): void => {
    setStopping(true);
    container.subagents.stop(config, room, agentId)
      .then(retry, () => Alert.alert('Durdurulamadı', 'Yardımcı bot durdurulamadı. Bağlantıyı kontrol edip yeniden dene.'))
      .finally(() => setStopping(false));
  };
  const confirmStop = (room: string): void => Alert.alert(
    'Yardımcı bot durdurulsun mu?', 'Çalışan tur iptal edilir ve sıradaki işler temizlenir.',
    [{ text: 'Vazgeç', style: 'cancel' }, { text: 'Durdur', style: 'destructive', onPress: () => stop(room) }],
  );
  return <Screen>
    <ScreenHeader title={name} subtitle={subagent ? displayTask(subagent.task, '') || undefined : undefined} back="/" />
    {status && subagent && <View style={styles.statusRow}>
      <View style={[styles.dot, { backgroundColor: toneColor[status.tone] }]} />
      <Text style={[styles.status, { color: toneColor[status.tone] }]}>{status.label}</Text>
      <Text style={styles.time}>{subagentTime(subagent, now)}</Text>
      {stoppable && roomId ? <Button label="Durdur" variant="destructive" disabled={stopping} onPress={() => confirmStop(roomId)} />
        : <Text style={styles.readonly}>Salt okunur</Text>}
    </View>}
    {events.status === 'error' ? <LoadFailed title="Döküm yüklenemedi" onRetry={events.retry} />
      : events.status === 'ready' && events.lines.length === 0 ? <EmptyState icon="MessageSquare" title="Henüz kayıt yok" />
        : <SubagentTranscript lines={events.lines} />}
  </Screen>;
}

const styles = StyleSheet.create({
  statusRow: { flexDirection: 'row', alignItems: 'center', gap: spacing.sm },
  dot: { width: 8, height: 8, borderRadius: 4 },
  status: { fontFamily: font.sans, fontSize: typography.fontSize.sm },
  time: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm, flex: 1 },
  readonly: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm },
});
