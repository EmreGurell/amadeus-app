import { Redirect, useLocalSearchParams } from 'expo-router';
import { ownChatId, placeOfChat } from '../../../src/domain/places.ts';
import { StoredChatView } from '../../../src/presentation/components/ChatView.tsx';
import { useConnectionConfig } from '../../../src/presentation/hooks/use-connection-config.ts';

// A stored chat, on the server or on the computer (the id says which). The title comes from the drawer row so the
// header does not wait for a fetch; a notification's link carries none and the view reads it from the chat's record.
export default function ChatScreen() {
  const { id, title } = useLocalSearchParams<{ id: string; title?: string }>();
  const place = placeOfChat(Number(id));
  const { config, server, mac } = useConnectionConfig(place);
  if (server === null) return <Redirect href="/pairing" />;
  if (server && !config) return <Redirect href="/" />;
  if (!config) return null;
  return <StoredChatView key={id} config={config} sessionId={ownChatId(Number(id))} title={title} placeName={place === 'mac' ? mac?.name : undefined} />;
}
