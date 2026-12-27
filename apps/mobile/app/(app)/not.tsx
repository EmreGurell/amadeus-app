import { noteFolder, noteTitle } from '@amadeus/chat-core/notes';
import { Redirect, useLocalSearchParams, useRouter } from 'expo-router';
import { useCallback, useMemo } from 'react';
import { Alert, ScrollView, StyleSheet, Text } from 'react-native';
import { EmptyState } from '../../src/presentation/components/EmptyState.tsx';
import { IconButton } from '../../src/presentation/components/IconButton.tsx';
import { LoadFailed } from '../../src/presentation/components/LoadState.tsx';
import { MarkdownText } from '../../src/presentation/components/MarkdownText.tsx';
import { Screen } from '../../src/presentation/components/Screen.tsx';
import { ScreenHeader } from '../../src/presentation/components/ScreenHeader.tsx';
import { container } from '../../src/presentation/container.ts';
import { font } from '../../src/presentation/font.ts';
import { useConnectionConfig } from '../../src/presentation/hooks/use-connection-config.ts';
import { useLoad } from '../../src/presentation/hooks/use-load.ts';
import { icons } from '../../src/presentation/navigation.ts';
import { linkedNote, shownNote } from '../../src/presentation/notes-model.ts';
import { colors, spacing, typography } from '../../src/presentation/theme.ts';

type Config = NonNullable<ReturnType<typeof useConnectionConfig>['config']>;

// One note, read-only.
export default function NoteScreen() {
  const { yol } = useLocalSearchParams<{ yol?: string }>();
  const { config } = useConnectionConfig();
  if (config === null) return <Redirect href="/pairing" />;
  if (!config) return null;
  if (!yol) return <Screen><ScreenHeader title="Not" /><EmptyState icon="FileText" title="Not bulunamadı" /></Screen>;
  return <Body key={yol} config={config} path={yol} />;
}

function Body({ config, path }: { config: Config; path: string }) {
  const router = useRouter();
  const { state, retry } = useLoad((signal) => container.notes.read(config, path, signal), [config.baseUrl, config.deviceToken, path]);
  // The note is shown without waiting for where its links go.
  const links = useLoad((signal) => container.notes.links(config, path, signal), [config.baseUrl, config.deviceToken, path]);
  const known = links.state.status === 'ready' ? links.state.data : null;
  const onLink = useCallback((url: string): boolean => {
    const target = linkedNote(url, known ?? []);
    if (target === null) return false;
    if (target) router.push({ pathname: '/not', params: { yol: target } });
    else Alert.alert(known ? 'Böyle bir not yok' : 'Bağlantı henüz hazır değil');
    return true;
  }, [known, router]);
  const shown = useMemo(() => state.status === 'ready' ? shownNote(state.data.content) : null, [state]);
  const gone = state.status === 'error' && (state.error as { status?: unknown }).status === 404;
  return <Screen>
    <ScreenHeader title={noteTitle(path)} subtitle={noteFolder(path) || undefined}
      right={<IconButton icon={icons.back} label="Geri" variant="plain" size={36} onPress={() => (router.canGoBack() ? router.back() : router.replace('/notlar'))} />} />
    {gone ? <EmptyState icon="FileText" title="Not bulunamadı" />
      : state.status === 'error' ? <LoadFailed title="Not yüklenemedi" onRetry={retry} />
        : shown && <ScrollView contentContainerStyle={styles.content}>
          {shown.markdown.trim() === '' ? <Text style={styles.hint}>Bu not boş</Text> : <MarkdownText text={shown.markdown} onLink={onLink} />}
          {shown.cut && <Text style={styles.hint}>Not çok uzun, yalnız başı gösteriliyor. Tamamı masaüstünde.</Text>}
        </ScrollView>}
  </Screen>;
}

const styles = StyleSheet.create({
  content: { paddingBottom: spacing['3xl'], gap: spacing.md },
  hint: { color: colors.textDim, fontFamily: font.sans, fontSize: typography.fontSize.sm },
});
