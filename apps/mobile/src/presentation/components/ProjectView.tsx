import { useRouter } from 'expo-router';
import { useState } from 'react';
import { ScrollView, StyleSheet, Text, View } from 'react-native';
import type { MobileConnectionConfig } from '../../domain/entities.ts';
import { appChatIdFor } from '../../domain/places.ts';
import { font } from '../font.ts';
import { useProjectDetail } from '../hooks/use-project-detail.ts';
import { icons } from '../navigation.ts';
import { useSidebarActions } from '../sidebar-context.ts';
import { colors, spacing, typography } from '../theme.ts';
import { container } from '../container.ts';
import { BottomSheet } from './BottomSheet.tsx';
import { Button } from './Button.tsx';
import { LoadFailed } from './LoadState.tsx';
import { lift, Press } from './Motion.tsx';
import { ProjectSourcesSection } from './ProjectSourcesSection.tsx';
import { ProjectFormSheet } from './ProjectFormSheet.tsx';
import { Screen } from './Screen.tsx';
import { ScreenHeader } from './ScreenHeader.tsx';
import { Section } from './Section.tsx';
import { SheetGroup, SheetRow } from './SheetRow.tsx';
import { ChatListRow } from './ChatListRow.tsx';
import { Icon } from './Icon.tsx';

// The time iOS needs to put one sheet away before the next may come.
const SHEET_SWAP_MS = 400;

// One chat project: its instructions, the chats inside it, and edit/delete.
export function ProjectView({ config, projectId, title }: { config: MobileConnectionConfig; projectId: number; title: string }) {
  const router = useRouter();
  const sidebar = useSidebarActions();
  const detail = useProjectDetail(config, projectId);
  const [menu, setMenu] = useState(false);
  const [editing, setEditing] = useState(false);
  const [deleting, setDeleting] = useState(false);
  const [deleteError, setDeleteError] = useState('');
  const now = new Date();

  if (detail.status === 'loading') return <Screen><ScreenHeader title={title} back="/projeler" /></Screen>;
  const project = detail.project;
  if (detail.status !== 'ready' || !project) {
    return <Screen>
      <ScreenHeader title={title} back="/projeler" />
      <LoadFailed title={detail.status === 'missing' ? 'Proje bulunamadı' : 'Yüklenemedi'} onRetry={detail.retry} />
    </Screen>;
  }

  const remove = async () => {
    setDeleteError('');
    try {
      await container.chatProjects.remove(config, projectId);
      setDeleting(false);
      sidebar.refresh();
      router.replace('/');
    } catch (failure) {
      setDeleteError(failure instanceof Error && failure.message ? failure.message : 'Silinemedi.');
    }
  };

  const chats = detail.sessions.filter((row) => !row.archivedAt).map((row) => ({ ...row, id: appChatIdFor(config, row.id) }));
  const newChat = () => router.push(`/?project=${projectId}&name=${encodeURIComponent(project.name)}${project.repoPath ? `&repo=${encodeURIComponent(project.repoPath)}` : ''}` as never);
  return <Screen>
    <ScreenHeader title={project.name} subtitle={project.repoName ?? undefined} back="/projeler" actions={[{ icon: icons.more, label: 'Diğer', onPress: () => setMenu(true) }]} />
    <ScrollView style={styles.list} contentContainerStyle={styles.content}>
      <Section title="Talimat"><Text selectable style={project.instructions ? styles.body : styles.muted}>{project.instructions || 'Bu projede talimat yok.'}</Text></Section>
      <Section title="Sohbetler">
        {chats.length === 0 && <Text style={styles.muted}>Henüz sohbet yok</Text>}
        {chats.map((session) => <ChatListRow key={session.id} session={session} now={now}
          preview={session.lastMessagePreview} onMenu={(y) => sidebar.chatMenu(session, y, detail.retry)}
          onOpen={() => router.push(`/sohbet/${session.id}?title=${encodeURIComponent(session.title)}` as never)} />)}
      </Section>
      <ProjectSourcesSection config={config} projectId={projectId} />
    </ScrollView>
    <View style={styles.dock}><Press label="Bu projede yeni sohbet" onPress={newChat} style={[styles.newChat, lift]}>
      <Text style={styles.newChatText}>Bu projede yeni sohbet</Text>
      <View style={styles.newChatIcon}><Icon name="SquarePen" size={20} color={colors.primaryForeground} /></View>
    </Press></View>
    <BottomSheet visible={menu} title={project.name} onClose={() => setMenu(false)}>
      <SheetGroup>
        <SheetRow icon="Pencil" label="Projeyi düzenle" onPress={() => { setMenu(false); setTimeout(() => setEditing(true), SHEET_SWAP_MS); }} />
        <SheetRow icon="Trash2" label="Projeyi sil" danger onPress={() => { setMenu(false); setDeleteError(''); setTimeout(() => setDeleting(true), SHEET_SWAP_MS); }} />
      </SheetGroup>
    </BottomSheet>
    <ProjectFormSheet visible={editing} title="Projeyi düzenle" submitLabel="Kaydet" initial={{ name: project.name, instructions: project.instructions }}
      onClose={() => setEditing(false)}
      onSubmit={async (values) => {
        detail.applyProject(await container.chatProjects.update(config, projectId, { name: values.name, instructions: values.instructions }));
        setEditing(false);
        sidebar.refresh();
      }} />
    <BottomSheet visible={deleting} title="Projeyi sil" onClose={() => setDeleting(false)}>
      <Text style={styles.body}>Projedeki sohbetler silinmez, projeden çıkarılır. Kaynaklar silinir.</Text>
      {deleteError !== '' && <Text style={styles.error}>{deleteError}</Text>}
      <Button label="Sil" variant="destructive" style={styles.danger} onPress={() => void remove()} />
    </BottomSheet>
  </Screen>;
}

const styles = StyleSheet.create({
  list: { marginTop: -spacing.lg },
  content: { paddingBottom: spacing.xl },
  body: { color: colors.foreground, fontFamily: font.sans, fontSize: typography.fontSize.base, lineHeight: typography.lineHeight.base },
  muted: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: typography.lineHeight.sm },
  error: { color: colors.errorSoft, fontFamily: font.sans, fontSize: typography.fontSize.sm, paddingTop: spacing.sm },
  danger: { marginTop: spacing.lg },
  dock: { marginHorizontal: -10 },
  newChat: { minHeight: 56, borderRadius: 28, flexDirection: 'row', alignItems: 'center', paddingLeft: 20, paddingRight: 8, backgroundColor: colors.composerSurface, borderWidth: 1, borderColor: colors.border },
  newChatText: { flex: 1, color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.base },
  newChatIcon: { width: 40, height: 40, borderRadius: 20, backgroundColor: colors.primary, alignItems: 'center', justifyContent: 'center' },
});
