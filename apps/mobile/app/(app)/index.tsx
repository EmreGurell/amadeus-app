import { Redirect, useLocalSearchParams } from 'expo-router';
import { useState } from 'react';
import { NewChatView } from '../../src/presentation/components/ChatView.tsx';
import { useConnectionConfig } from '../../src/presentation/hooks/use-connection-config.ts';

// The start screen is a new conversation. It stays on this route while it
// streams and is saved (the side menu picks the row up next time it opens); its
// own "Yeni sohbet" button and the menu's (?fresh=) mount a fresh one.
export default function NewChat() {
  const { config, mac, active } = useConnectionConfig();
  const { fresh, project, name, repo, agent } = useLocalSearchParams<{ fresh?: string; project?: string; name?: string; repo?: string; agent?: string }>();
  const projectId = Number(project);
  const [epoch, setEpoch] = useState(0);
  if (config === null) return <Redirect href="/pairing" />;
  if (!config) return null;
  return <NewChatView key={`${active}:${fresh ?? ''}:${project ?? ''}:${agent ?? ''}:${epoch}`} config={config} place={active === 'mac' ? mac?.name : undefined} agentId={agent}
    project={Number.isInteger(projectId) && projectId > 0 ? { id: projectId, name: name || 'Proje', repoPath: repo || null } : undefined}
    onNewChat={() => setEpoch(epoch + 1)} />;
}
