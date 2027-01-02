import { useRouter } from 'expo-router';
import { useSyncExternalStore } from 'react';
import { FlatList, StyleSheet } from 'react-native';
import { chatActivity, countChatActivity } from '../../src/application/chat-activity.ts';
import { EmptyState } from '../../src/presentation/components/EmptyState.tsx';
import { LoadFailed } from '../../src/presentation/components/LoadState.tsx';
import { Screen } from '../../src/presentation/components/Screen.tsx';
import { ScreenHeader } from '../../src/presentation/components/ScreenHeader.tsx';
import { SheetRow } from '../../src/presentation/components/SheetRow.tsx';
import { ChatStatusIndicator } from '../../src/presentation/components/sidebar/ChatActivity.tsx';
import { projectHref } from '../../src/presentation/components/sidebar/SidebarSections.tsx';
import { icons } from '../../src/presentation/navigation.ts';
import { projectLine } from '../../src/presentation/sidebar-model.ts';
import { useSidebarActions } from '../../src/presentation/sidebar-context.ts';
import { spacing } from '../../src/presentation/theme.ts';

export default function Projects() {
  const router = useRouter();
  const { groups, status, refresh, createProject } = useSidebarActions();
  const activity = useSyncExternalStore(chatActivity.subscribe, chatActivity.getSnapshot);
  return <Screen tabs>
    <ScreenHeader title="Projeler" actions={[{ icon: icons.search, label: 'Ara', onPress: () => router.push('/sohbetler?ara=1' as never) }, { icon: icons.add, label: 'Yeni proje', onPress: createProject }]} />
    {status === 'error' ? <LoadFailed title="Projeler yüklenemedi" onRetry={refresh} />
      : status === 'ready' && groups.projects.length === 0 ? <EmptyState icon={icons.project} title="Henüz proje yok" />
        : <FlatList data={groups.projects} keyExtractor={({ project }) => String(project.id)} contentContainerStyle={styles.content}
          renderItem={({ item: { project, sessions } }) => {
            const counts = countChatActivity(sessions.map((session) => session.id), activity);
            return <SheetRow icon={icons.project} label={project.name} detail={projectLine(sessions.length, counts)}
              trailing={<ChatStatusIndicator status={counts.awaitingApproval > 0 ? 'awaiting' : counts.working > 0 ? 'running' : 'idle'} size={18} decorative />}
              onPress={() => router.push(projectHref(project) as never)} />;
          }} />}
  </Screen>;
}

const styles = StyleSheet.create({ content: { gap: spacing.xs, paddingBottom: spacing['3xl'] } });
