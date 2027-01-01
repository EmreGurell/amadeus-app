import { noteTitle } from '@amadeus/chat-core/notes';
import { Redirect, useLocalSearchParams, useRouter } from 'expo-router';
import { useState } from 'react';
import type { NoteEntry } from '../../src/domain/entities.ts';
import { EmptyState } from '../../src/presentation/components/EmptyState.tsx';
import { LoadFailed } from '../../src/presentation/components/LoadState.tsx';
import { hitRows, NotesList } from '../../src/presentation/components/NotesList.tsx';
import { Screen } from '../../src/presentation/components/Screen.tsx';
import { ScreenHeader } from '../../src/presentation/components/ScreenHeader.tsx';
import { SearchBox } from '../../src/presentation/components/SearchBox.tsx';
import { container } from '../../src/presentation/container.ts';
import { useConnectionConfig } from '../../src/presentation/hooks/use-connection-config.ts';
import { useLoad } from '../../src/presentation/hooks/use-load.ts';
import { icons } from '../../src/presentation/navigation.ts';
import { readFailure } from '../../src/presentation/notes-model.ts';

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
    <ScreenHeader title={folder ? noteTitle(folder) : 'Notlar'} back={folder ? '/notlar' : '/'} actions={[{ icon: icons.refresh, label: 'Yenile', onPress: retry }]} />
    <SearchBox value={typed} onChange={setTyped} placeholder="Notlarda ara" />
    {state.status === 'error' ? <LoadFailed title={readFailure(state.error, 'notlar')} onRetry={retry} />
      : state.status === 'loading' ? null
        : state.data.length === 0 ? <EmptyState icon="NotebookText" title={query ? 'Sonuç yok' : 'Not yok'} />
          : <NotesList rows={state.data} onOpen={open} />}
  </Screen>;
}
