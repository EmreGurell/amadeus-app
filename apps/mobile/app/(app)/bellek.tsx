import { Redirect } from 'expo-router';
import { ScrollView, StyleSheet, Text, View } from 'react-native';
import { EmptyState } from '../../src/presentation/components/EmptyState.tsx';
import { IconButton } from '../../src/presentation/components/IconButton.tsx';
import { LoadFailed } from '../../src/presentation/components/LoadState.tsx';
import { MarkdownText } from '../../src/presentation/components/MarkdownText.tsx';
import { Screen } from '../../src/presentation/components/Screen.tsx';
import { ScreenHeader } from '../../src/presentation/components/ScreenHeader.tsx';
import { container } from '../../src/presentation/container.ts';
import { sans } from '../../src/presentation/font.ts';
import { useConnectionConfig } from '../../src/presentation/hooks/use-connection-config.ts';
import { useLoad } from '../../src/presentation/hooks/use-load.ts';
import { icons } from '../../src/presentation/navigation.ts';
import { memoryTitle, readFailure } from '../../src/presentation/notes-model.ts';
import { colors, radius, spacing, typography } from '../../src/presentation/theme.ts';

type Config = NonNullable<ReturnType<typeof useConnectionConfig>['config']>;

// What the bots remember, read-only (H4.4d).
export default function MemoryScreen() {
  const { config } = useConnectionConfig();
  if (config === null) return <Redirect href="/pairing" />;
  if (!config) return null;
  return <Body config={config} />;
}

function Body({ config }: { config: Config }) {
  const { state, retry } = useLoad(async (signal) => {
    const files = await container.memory.list(config, signal);
    // Only a project's name comes from here; without it the project is shown by its number.
    const projects = files.some((file) => file.layer === 'project') ? await container.chatProjects.list(config).catch(() => []) : [];
    return files.map((file) => ({ key: `${file.layer}/${file.id}/${file.file}`, title: memoryTitle(file, projects), text: file.text }));
  }, [config.baseUrl, config.deviceToken]);
  return <Screen>
    <ScreenHeader title="Bellek" right={<IconButton icon={icons.refresh} label="Yenile" variant="plain" size={36} onPress={retry} />} />
    {state.status === 'error' ? <LoadFailed title={readFailure(state.error, 'bellek')} onRetry={retry} />
      : state.status === 'loading' ? null
        : state.data.length === 0 ? <EmptyState icon="Brain" title="Bellek boş" />
          : <ScrollView contentContainerStyle={styles.content}>
            {state.data.map((section) => <View key={section.key} style={styles.card}>
              <Text accessibilityRole="header" style={styles.title}>{section.title}</Text>
              <MarkdownText text={section.text} />
            </View>)}
          </ScrollView>}
  </Screen>;
}

const styles = StyleSheet.create({
  content: { gap: spacing.md, paddingBottom: spacing['3xl'] },
  card: { backgroundColor: colors.card, borderWidth: 1, borderColor: colors.border, borderRadius: radius.lg, padding: spacing.lg, gap: spacing.sm },
  title: { color: colors.foreground, ...sans(typography.fontWeight.semibold), fontSize: typography.fontSize.md },
});
