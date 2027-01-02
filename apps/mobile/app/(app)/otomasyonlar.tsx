import { Redirect, useRouter } from 'expo-router';
import { ScrollView, StyleSheet, Text, View } from 'react-native';
import { automationLine } from '../../src/presentation/automations-model.ts';
import { Toggle } from '../../src/presentation/components/Toggle.tsx';
import { EmptyState } from '../../src/presentation/components/EmptyState.tsx';
import { LoadFailed } from '../../src/presentation/components/LoadState.tsx';
import { Screen } from '../../src/presentation/components/Screen.tsx';
import { ScreenHeader } from '../../src/presentation/components/ScreenHeader.tsx';
import { SheetRow } from '../../src/presentation/components/SheetRow.tsx';
import { font } from '../../src/presentation/font.ts';
import { useAutomations } from '../../src/presentation/hooks/use-automations.ts';
import { useConnectionConfig } from '../../src/presentation/hooks/use-connection-config.ts';
import { useNow } from '../../src/presentation/hooks/use-now.ts';
import { icons } from '../../src/presentation/navigation.ts';
import { readFailure } from '../../src/presentation/notes-model.ts';
import { colors, spacing, typography } from '../../src/presentation/theme.ts';

type Config = NonNullable<ReturnType<typeof useConnectionConfig>['config']>;

// The automations of the place the side menu is set to; they are written on the desktop.
export default function Automations() {
  const { config } = useConnectionConfig();
  if (config === null) return <Redirect href="/pairing" />;
  if (!config) return null;
  return <Body config={config} />;
}

function Body({ config }: { config: Config }) {
  const router = useRouter();
  const now = useNow(false);
  const { automations, status, error, retry, turn, turnError } = useAutomations(config);
  return <Screen tabs>
    <ScreenHeader title="Otomasyonlar" actions={[{ icon: icons.search, label: 'Ara', onPress: () => router.push('/sohbetler?ara=1' as never) }]} />
    {status === 'error' ? <LoadFailed title={readFailure(error, 'otomasyonlar')} onRetry={retry} />
      : status === 'loading' ? <View style={styles.fill} />
        : automations.length === 0 ? <EmptyState icon="Clock" title={'Otomasyon yok.\nMasaüstünde kurduğun burada görünür.'} />
          : <ScrollView contentContainerStyle={styles.content}>
            {turnError !== '' && <Text accessibilityRole="alert" style={styles.error}>{turnError}</Text>}
            {automations.map((automation) => <View key={automation.id} style={styles.row}>
              <View style={styles.fill}><SheetRow label={automation.name} detail={automationLine(automation, now)}
                onPress={() => router.push({ pathname: '/otomasyon/[id]', params: { id: String(automation.id), name: automation.name } } as never)} /></View>
              {/* Beside the row, not in it: a screen reader cannot reach a switch inside a button. */}
              <Toggle label={`${automation.name} açık`} value={automation.enabled} onChange={(on) => void turn(automation.id, on)} />
            </View>)}
          </ScrollView>}
  </Screen>;
}

const styles = StyleSheet.create({
  fill: { flex: 1 },
  row: { flexDirection: 'row', alignItems: 'center', gap: spacing.md },
  content: { paddingBottom: spacing['3xl'] },
  error: { color: colors.error, fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: typography.lineHeight.sm },
});
