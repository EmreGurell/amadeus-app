import { noteTitle } from '@amadeus/chat-core/notes';
import { Redirect, useLocalSearchParams, useRouter } from 'expo-router';
import { useState } from 'react';
import { StyleSheet, TextInput, View } from 'react-native';
import type { NoteEntry } from '../../src/domain/entities.ts';
import { EmptyState } from '../../src/presentation/components/EmptyState.tsx';
import { Icon } from '../../src/presentation/components/Icon.tsx';
import { IconButton } from '../../src/presentation/components/IconButton.tsx';
import { LoadFailed } from '../../src/presentation/components/LoadState.tsx';
import { hitRows, NotesList } from '../../src/presentation/components/NotesList.tsx';
import { Screen } from '../../src/presentation/components/Screen.tsx';
import { ScreenHeader } from '../../src/presentation/components/ScreenHeader.tsx';
import { container } from '../../src/presentation/container.ts';
import { font } from '../../src/presentation/font.ts';
import { useConnectionConfig } from '../../src/presentation/hooks/use-connection-config.ts';
import { useLoad } from '../../src/presentation/hooks/use-load.ts';
import { icons } from '../../src/presentation/navigation.ts';
import { readFailure } from '../../src/presentation/notes-model.ts';
import { colors, spacing, typography } from '../../src/presentation/theme.ts';

type Config = NonNullable<ReturnType<typeof useConnectionConfig>['config']>;

const SEARCH_DELAY_MS = 300;

// The person's notes, read-only (H4.4d). A folder is a screen of its own, so the back gesture goes up.
export default function Notes() {
  const { klasor } = useLocalSearchParams<{ klasor?: string }>();
  const { config } = useConnectionConfig();
  if (config === null) return <Redirect href="/pairing" />;
  if (!config) return null;
  return <Body key={klasor ?? ''} config={config} folder={klasor ?? ''} />;
}

function Body({ config, folder }: { config: Config; folder: string }) {
  const router = useRouter();
  const [typed, setTyped] = useState('');
  const query = typed.trim();
  const { state, retry } = useLoad(
    async (signal) => query ? hitRows(await container.notes.search(config, query, signal)) : container.notes.browse(config, folder, signal),
    [config.baseUrl, config.deviceToken, folder, query], query ? SEARCH_DELAY_MS : 0,
  );
  const open = (row: NoteEntry): void => router.push(row.folder ? { pathname: '/notlar', params: { klasor: row.path } } : { pathname: '/not', params: { yol: row.path } });
  return <Screen>
    <ScreenHeader title={folder ? noteTitle(folder) : 'Notlar'} right={folder
      ? <IconButton icon={icons.back} label="Üst klasör" variant="plain" size={36} onPress={() => (router.canGoBack() ? router.back() : router.replace('/notlar'))} />
      : <IconButton icon={icons.refresh} label="Yenile" variant="plain" size={36} onPress={retry} />} />
    <View style={styles.search}>
      <Icon name={icons.search} size={16} color={colors.mutedForeground} />
      <TextInput selectionColor={colors.foreground} value={typed} onChangeText={setTyped} placeholder="Notlarda ara" placeholderTextColor={colors.placeholder}
        accessibilityLabel="Notlarda ara" autoCorrect={false} clearButtonMode="while-editing" style={styles.input} />
    </View>
    {state.status === 'error' ? <LoadFailed title={readFailure(state.error, 'notlar')} onRetry={retry} />
      : state.status === 'loading' ? null
        : state.data.length === 0 ? <EmptyState icon="NotebookText" title={query ? 'Sonuç yok' : 'Not yok'} />
          : <NotesList rows={state.data} onOpen={open} />}
  </Screen>;
}

const styles = StyleSheet.create({
  search: { height: 40, flexDirection: 'row', alignItems: 'center', gap: spacing.sm, backgroundColor: colors.secondary, borderRadius: 20, paddingHorizontal: spacing.lg },
  input: { flex: 1, color: colors.foreground, fontFamily: font.sans, fontSize: typography.fontSize.base, paddingVertical: 0 },
});
