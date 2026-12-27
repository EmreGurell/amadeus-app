import { Redirect, useLocalSearchParams } from 'expo-router';
import { StoredChatView } from '../../../src/presentation/components/ChatView.tsx';
import { useConnectionConfig } from '../../../src/presentation/hooks/use-connection-config.ts';

// A stored chat. The title comes from the drawer row so the header does not wait for a fetch; a notification's link
// carries none and the view reads it from the chat's record.
export default function ChatScreen() {
  const { id, title } = useLocalSearchParams<{ id: string; title?: string }>();
  const { config } = useConnectionConfig();
  if (config === null) return <Redirect href="/pairing" />;
  if (!config) return null;
  return <StoredChatView key={id} config={config} sessionId={Number(id)} title={title} />;
}
