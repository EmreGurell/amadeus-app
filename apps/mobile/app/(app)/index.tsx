import { Redirect, useLocalSearchParams } from 'expo-router';
import { useState } from 'react';
import { IconButton } from '../../src/presentation/components/IconButton.tsx';
import { NewChatView } from '../../src/presentation/components/ChatView.tsx';
import { useConnectionConfig } from '../../src/presentation/hooks/use-connection-config.ts';
import { newChatItem } from '../../src/presentation/navigation.ts';

// The start screen is a new conversation. It stays on this route while it
// streams and is saved (the drawer picks the row up next time it opens); the
// header icon and the drawer's "Sohbet" pill (?new=) mount a fresh one.
export default function NewChat() {
  const { config, mac, active } = useConnectionConfig();
  const { fresh, project, name, repo } = useLocalSearchParams<{ fresh?: string; project?: string; name?: string; repo?: string }>();
  const projectId = Number(project);
  const [epoch, setEpoch] = useState(0);
  if (config === null) return <Redirect href="/pairing" />;
  if (!config) return null;
  return <NewChatView key={`${active}:${fresh ?? ''}:${project ?? ''}:${epoch}`} config={config} title={active === 'mac' ? mac?.name : undefined}
    project={Number.isInteger(projectId) && projectId > 0 ? { id: projectId, name: name || 'Proje', repoPath: repo || null } : undefined}
    headerRight={<IconButton icon={newChatItem.icon} label={newChatItem.title} onPress={() => setEpoch(epoch + 1)} />} />;
}
