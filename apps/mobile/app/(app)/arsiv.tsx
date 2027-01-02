import { useRouter } from 'expo-router';
import { ScrollView } from 'react-native';
import { ChatListRow } from '../../src/presentation/components/ChatListRow.tsx';
import { EmptyState } from '../../src/presentation/components/EmptyState.tsx';
import { Screen } from '../../src/presentation/components/Screen.tsx';
import { ScreenHeader } from '../../src/presentation/components/ScreenHeader.tsx';
import { chatHref } from '../../src/presentation/components/sidebar/SidebarSections.tsx';
import { useSidebarActions } from '../../src/presentation/sidebar-context.ts';

// The chats that were put away. Holding one offers to bring it back or to delete it; a new message brings it back too.
export default function Archive() {
  const router = useRouter();
  const { archived, chatMenu } = useSidebarActions();
  const now = new Date();
  return <Screen>
    <ScreenHeader title="Arşiv" subtitle={archived.length > 0 ? 'Geri almak için basılı tut' : undefined} back="/" />
    {archived.length === 0 ? <EmptyState icon="Archive" title="Arşiv boş" />
      : <ScrollView>{archived.map((chat) => <ChatListRow key={chat.id} session={chat} now={now} onOpen={() => router.push(chatHref(chat) as never)} onMenu={(y) => chatMenu(chat, y)} />)}</ScrollView>}
  </Screen>;
}
