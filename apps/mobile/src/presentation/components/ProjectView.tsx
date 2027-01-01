import { useRouter } from 'expo-router';
import { useState } from 'react';
import { ScrollView, StyleSheet, Text, View } from 'react-native';
import type { MobileConnectionConfig } from '../../domain/entities.ts';
import { appChatIdFor } from '../../domain/places.ts';
import { font, sans } from '../font.ts';
import { useProjectDetail } from '../hooks/use-project-detail.ts';
import { useAgents } from '../hooks/use-agents.ts';
import { icons } from '../navigation.ts';
import { useSidebarActions } from '../sidebar-context.ts';
import { colors, spacing, typography } from '../theme.ts';
import { container } from '../container.ts';
import { BottomSheet } from './BottomSheet.tsx';
import { Button } from './Button.tsx';
import { EmptyState } from './EmptyState.tsx';
import { IconButton } from './IconButton.tsx';
import { ProjectSourcesSection } from './ProjectSourcesSection.tsx';
import { ProjectFormSheet } from './ProjectFormSheet.tsx';
import { Screen } from './Screen.tsx';
import { ScreenHeader } from './ScreenHeader.tsx';
import { SheetRow } from './SheetRow.tsx';
import { avatarFor } from '../agent-avatar-model.ts';
import { ChatListRow } from './ChatListRow.tsx';
import { Icon } from './Icon.tsx';

// One chat project: its instructions, the chats inside it, and edit/delete.
export function ProjectView({ config, projectId, title }: { config: MobileConnectionConfig; projectId: number; title: string }) {
  const router = useRouter();
  const sidebar = useSidebarActions();
  const detail = useProjectDetail(config, projectId);
  const { agents } = useAgents(config);
  const [editing, setEditing] = useState(false);
  const [deleting, setDeleting] = useState(false);
  const [deleteError, setDeleteError] = useState('');
  const now = new Date();

  if (detail.status === 'loading') return <Screen><ScreenHeader title={title} /><View style={styles.fill} /></Screen>;
  const project = detail.project;
  if (detail.status !== 'ready' || !project) {
    return <Screen>
      <ScreenHeader title={title} />
      <View style={styles.center}>
        <EmptyState icon="CloudOff" title={detail.status === 'missing' ? 'Proje bulunamadı' : 'Yüklenemedi'} />
        <IconButton icon={icons.refresh} label="Tekrar dene" onPress={detail.retry} />
      </View>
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

  return <Screen>
    <ScreenHeader title={project.name} subtitle={project.repoName ?? undefined}
      right={<IconButton icon="MoreHorizontal" strokeWidth={1.7} label="Projeyi düzenle" onPress={() => setEditing(true)} />} />
    <ScrollView contentContainerStyle={styles.content}>
      <Text style={styles.heading}>Talimat</Text>
      <Text selectable style={project.instructions ? styles.body : styles.muted}>
        {project.instructions || 'Bu projede talimat yok.'}
      </Text>
      <Text style={styles.heading}>Sohbetler</Text>
      <SheetRow label="Yeni sohbet" detail="Bu projenin talimatı ve kaynaklarıyla" chevron
        onPress={() => router.push(`/?project=${projectId}&name=${encodeURIComponent(project.name)}${project.repoPath ? `&repo=${encodeURIComponent(project.repoPath)}` : ''}` as never)} />
      {detail.sessions.length === 0 && <Text style={styles.muted}>Henüz sohbet yok</Text>}
      <View style={styles.chats}>
        {detail.sessions.map((row) => ({ ...row, id: appChatIdFor(config, row.id) })).map((session) => <ChatListRow key={session.id} session={session} now={now} agents={agents}
          avatarOf={(agentId) => avatarFor({ agents, config, agentId })}
          preview={session.lastMessagePreview}
          onOpen={() => router.push(`/sohbet/${session.id}?title=${encodeURIComponent(session.title)}` as never)} />)}
      </View>
      <ProjectSourcesSection config={config} projectId={projectId} />
    </ScrollView>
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
    <Button label="Projeyi sil" variant="ghost" icon={<Icon name="Trash2" size={14} color={colors.mutedForeground} strokeWidth={1.7} />}
      onPress={() => { setDeleteError(''); setDeleting(true); }} />
  </Screen>;
}

const styles = StyleSheet.create({
  fill: { flex: 1 },
  chats: { gap: 4 },
  center: { flex: 1, alignItems: 'center', justifyContent: 'center', gap: spacing.md },
  content: { gap: spacing.sm, paddingVertical: spacing.lg },
  heading: { color: colors.mutedForeground, ...sans(typography.fontWeight.medium), fontSize: typography.fontSize.sm, marginTop: spacing.md },
  body: { color: colors.foreground, fontFamily: font.sans, fontSize: typography.fontSize.base, lineHeight: 21 },
  muted: { color: colors.textDim, fontFamily: font.sans, fontSize: typography.fontSize.base },
  error: { color: colors.errorSoft, fontFamily: font.sans, fontSize: typography.fontSize.sm, paddingTop: spacing.sm },
  danger: { marginTop: spacing.lg },
});
