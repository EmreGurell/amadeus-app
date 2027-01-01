import { Redirect, useLocalSearchParams, useRouter } from 'expo-router';
import { ScrollView, StyleSheet, Text, View } from 'react-native';
import { dayAndTime, nextRunText, runResult, triggerText } from '../../../src/presentation/automations-model.ts';
import { Toggle } from '../../../src/presentation/components/Toggle.tsx';
import { Button } from '../../../src/presentation/components/Button.tsx';
import { LoadFailed } from '../../../src/presentation/components/LoadState.tsx';
import { Screen } from '../../../src/presentation/components/Screen.tsx';
import { ScreenHeader } from '../../../src/presentation/components/ScreenHeader.tsx';
import { Section } from '../../../src/presentation/components/Section.tsx';
import { SheetGroup, SheetRow } from '../../../src/presentation/components/SheetRow.tsx';
import { font } from '../../../src/presentation/font.ts';
import { useAgents } from '../../../src/presentation/hooks/use-agents.ts';
import { useAutomation } from '../../../src/presentation/hooks/use-automations.ts';
import { useConnectionConfig } from '../../../src/presentation/hooks/use-connection-config.ts';
import { useNow } from '../../../src/presentation/hooks/use-now.ts';
import { readFailure } from '../../../src/presentation/notes-model.ts';
import { colors, spacing, typography } from '../../../src/presentation/theme.ts';

type Config = NonNullable<ReturnType<typeof useConnectionConfig>['config']>;

export default function AutomationScreen() {
  const { id, name } = useLocalSearchParams<{ id: string; name?: string }>();
  const { config } = useConnectionConfig();
  if (config === null) return <Redirect href="/pairing" />;
  if (!config) return null;
  return <Body key={id} config={config} id={Number(id)} name={name || 'Otomasyon'} />;
}

function Body({ config, id, name }: { config: Config; id: number; name: string }) {
  const router = useRouter();
  const now = useNow(false);
  const { agents } = useAgents(config);
  const { automation, runs, status, error, retry, turn, runNow, starting, actionError } = useAutomation(config, id);
  const bot = automation?.agentId ? agents.find((agent) => agent.id === automation.agentId)?.name ?? automation.agentId : null;
  const next = automation && nextRunText(automation, now);
  return <Screen>
    <ScreenHeader title={automation?.name ?? name} back="/otomasyonlar"
      subtitle={automation ? [triggerText(automation.trigger, now), bot].filter(Boolean).join(', ') : undefined} />
    {status === 'error' ? <LoadFailed title={readFailure(error, 'otomasyonlar')} onRetry={retry} />
      : !automation ? null
        : <>
          <ScrollView style={styles.fill} contentContainerStyle={styles.content}>
            <SheetGroup>
              <SheetRow label="Açık" detail={automation.expired ? 'Süresi doldu' : next ? `Sıradaki: ${next}` : undefined}
                trailing={<Toggle label={`${automation.name} açık`} value={automation.enabled} onChange={(on) => void turn(automation.id, on)} />} />
            </SheetGroup>
            <Section title="Ne yapıyor"><Text selectable style={styles.text}>{automation.prompt}</Text></Section>
            <Section title="Son çalışmalar">
              {runs.length === 0 ? <Text style={styles.quiet}>Henüz çalışmadı</Text> : runs.map((run) => {
                const result = runResult(run);
                const { taskId } = run;
                return <SheetRow key={run.id} label={dayAndTime(run.firedAt, now)} detail={result.text} chevron={taskId !== null}
                  icon={result.failed ? 'CircleAlert' : undefined} danger={result.failed}
                  onPress={taskId === null ? undefined : () => router.push({ pathname: '/tasks/[id]', params: { id: String(taskId), ...(bot ? { agentName: bot } : {}) } })} />;
              })}
            </Section>
          </ScrollView>
          <View style={styles.foot}>
            {actionError !== '' && <Text accessibilityRole="alert" style={styles.error}>{actionError}</Text>}
            <Button label={starting ? 'Başlatılıyor' : 'Şimdi çalıştır'} disabled={starting} onPress={() => void runNow()} style={styles.run} />
          </View>
        </>}
  </Screen>;
}

const styles = StyleSheet.create({
  fill: { flex: 1 },
  content: { paddingBottom: spacing.xl },
  text: { color: colors.foreground, fontFamily: font.sans, fontSize: typography.fontSize.base, lineHeight: typography.lineHeight.base },
  quiet: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.base, lineHeight: typography.lineHeight.base },
  foot: { gap: spacing.sm, paddingBottom: spacing.sm },
  run: { minHeight: 50, borderRadius: 25 },
  error: { color: colors.error, fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: typography.lineHeight.sm },
});
