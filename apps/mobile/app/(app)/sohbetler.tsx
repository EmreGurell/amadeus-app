import { useLocalSearchParams, useRouter } from 'expo-router';
import { useMemo, useState, useSyncExternalStore } from 'react';
import { ScrollView, SectionList, StyleSheet, Text, TouchableOpacity, View } from 'react-native';
import { chatActivity } from '../../src/application/chat-activity.ts';
import type { ChatSessionSummary } from '../../src/domain/entities.ts';
import { activityOf, formatRelativeTime } from '../../src/presentation/chat-list-row-model.ts';
import { mergeHits } from '../../src/presentation/chat-search-model.ts';
import { Button } from '../../src/presentation/components/Button.tsx';
import { EmptyState } from '../../src/presentation/components/EmptyState.tsx';
import { Icon } from '../../src/presentation/components/Icon.tsx';
import { tick } from '../../src/presentation/components/Motion.tsx';
import { Screen } from '../../src/presentation/components/Screen.tsx';
import { ScreenHeader } from '../../src/presentation/components/ScreenHeader.tsx';
import { SearchBox } from '../../src/presentation/components/SearchBox.tsx';
import { Section } from '../../src/presentation/components/Section.tsx';
import { ChatStatusIndicator } from '../../src/presentation/components/sidebar/ChatActivity.tsx';
import { chatHref, HitRow, ProjectRow, VaultResultsSection } from '../../src/presentation/components/sidebar/SidebarSections.tsx';
import { deleteChats } from '../../src/presentation/chat-actions.ts';
import { unread } from '../../src/presentation/container.ts';
import { font, sans } from '../../src/presentation/font.ts';
import { useChatSearch } from '../../src/presentation/hooks/use-chat-search.ts';
import { useConnectionConfig } from '../../src/presentation/hooks/use-connection-config.ts';
import { useVaultSearch } from '../../src/presentation/hooks/use-vault-search.ts';
import { useSidebarActions } from '../../src/presentation/sidebar-context.ts';
import { allChats, chatDays, filterSidebar } from '../../src/presentation/sidebar-model.ts';
import { colors, spacing, typography } from '../../src/presentation/theme.ts';

// Every chat, newest first, with the search field on top: typing narrows the list at once by title, and brings what is
// said in the chats, projects and notes. Holding a chat opens its menu; several can be chosen and deleted together.
export default function Chats() {
  const router = useRouter();
  const { ara } = useLocalSearchParams<{ ara?: string }>();
  const { config } = useConnectionConfig();
  const { groups, chatMenu, refresh, onSearch, onVaultSearch } = useSidebarActions();
  const [query, setQuery] = useState('');
  const [chosen, setChosen] = useState<ReadonlySet<number> | null>(null);
  const [deleting, setDeleting] = useState(false);
  const search = useChatSearch(onSearch, query);
  const vault = useVaultSearch(onVaultSearch, query);
  const activity = useSyncExternalStore(chatActivity.subscribe, chatActivity.getSnapshot);
  useSyncExternalStore(unread.subscribe, unread.getSnapshot);
  const now = new Date();
  const chats = useMemo(() => allChats(groups), [groups]);
  const projectOf = useMemo(() => new Map(groups.projects.flatMap((group) => group.sessions.map((chat) => [chat.id, group.project.name] as const))), [groups]);
  const typed = query.trim() !== '';
  const hits = useMemo(() => (typed ? mergeHits(chats, query, search.hits) : []), [typed, chats, query, search.hits]);
  const projects = typed ? filterSidebar({ projects: groups.projects.map((group) => ({ ...group, sessions: [] })), loose: [] }, query).projects : [];
  // A chat at work stays: its answer is still being written.
  const idle = chats.filter((chat) => !activity.has(chat.id));
  const open = (href: string) => router.push(href as never);
  const toggle = (id: number) => {
    tick();
    const next = new Set(chosen);
    if (!next.delete(id)) next.add(id);
    setChosen(next);
  };
  const remove = async () => {
    const ids = [...chosen!].filter((id) => idle.some((chat) => chat.id === id));
    if (!config || ids.length === 0) return;
    setDeleting(true);
    const kept = await deleteChats(config, ids);
    setDeleting(false);
    if (!kept) return;
    setChosen(kept.length > 0 ? new Set(kept) : null);
    refresh();
  };
  const row = (chat: ChatSessionSummary) => {
    const status = activity.get(chat.id) ?? 'idle';
    const fresh = status === 'idle' && unread.isUnread(chat);
    const picked = chosen?.has(chat.id) ?? false;
    const off = chosen !== null && status !== 'idle';
    return <TouchableOpacity accessibilityRole={chosen ? 'checkbox' : 'button'} accessibilityState={chosen ? { checked: picked, disabled: off } : {}} disabled={off} style={[styles.row, off && styles.off]}
      accessibilityLabel={[chat.title, projectOf.get(chat.id), fresh ? 'Okunmamış yanıt' : null].filter(Boolean).join(', ')}
      onPress={() => (chosen ? toggle(chat.id) : open(chatHref(chat)))} onLongPress={chosen ? undefined : (event) => { tick(); chatMenu(chat, event.nativeEvent.pageY); }}>
      {chosen && <View style={[styles.mark, picked && styles.picked]}>{picked && <Icon name="Check" size={16} color={colors.primaryForeground} />}</View>}
      <View style={styles.words}>
        <Text numberOfLines={1} style={[styles.title, fresh && styles.strong]}>{chat.title}</Text>
        <Text numberOfLines={1} style={styles.detail}>{[formatRelativeTime(activityOf(chat), now), projectOf.get(chat.id)].filter(Boolean).join(' · ')}</Text>
      </View>
      {fresh && <View style={styles.dot} />}
      <ChatStatusIndicator status={status} size={18} decorative />
    </TouchableOpacity>;
  };
  return <Screen>
    <ScreenHeader title={chosen ? (chosen.size > 0 ? `${chosen.size} sohbet seçildi` : 'Sohbet seç') : 'Sohbetler'}
      actions={chosen ? [{ icon: 'X', label: 'Vazgeç', onPress: () => setChosen(null) }] : chats.length > 0 ? [{ icon: 'ListChecks', label: 'Seç', onPress: () => { setQuery(''); setChosen(new Set()); } }] : []} />
    {!chosen && <SearchBox autoFocus={ara === '1'} value={query} onChange={setQuery} placeholder="Sohbetlerde ara" />}
    {typed ? <ScrollView style={styles.list} keyboardShouldPersistTaps="handled" keyboardDismissMode="on-drag" contentContainerStyle={styles.content}>
      {projects.length > 0 && <Section title="Projeler">{projects.map((group) => <ProjectRow key={group.project.id} group={group} active={false} onOpen={open} />)}</Section>}
      <Section title="Sohbetler">
        {hits.map((hit) => { const chat = chats.find((entry) => entry.id === hit.id); return <HitRow key={hit.id} hit={hit} onOpen={open} onMenu={chat && ((y) => chatMenu(chat, y))} />; })}
        {search.status === 'error' ? <Text style={styles.empty}>Mesajlarda arama yapılamadı</Text>
          : hits.length === 0 ? <Text style={styles.empty}>{search.status === 'ready' ? `“${query.trim()}” için sonuç yok` : 'Aranıyor'}</Text> : null}
      </Section>
      <VaultResultsSection vault={vault} onOpen={open} />
    </ScrollView> : chats.length === 0 ? <EmptyState icon="Chat" title="Henüz sohbet yok" />
      : <SectionList style={styles.list} contentContainerStyle={styles.content} keyboardShouldPersistTaps="handled" keyboardDismissMode="on-drag" stickySectionHeadersEnabled={false}
        sections={chatDays(chats, now.getTime()).map((day) => ({ title: day.title, data: day.chats }))} keyExtractor={(chat) => String(chat.id)} extraData={[chosen, activity]}
        renderSectionHeader={({ section }) => <Text accessibilityRole="header" style={styles.day}>{section.title}</Text>} renderItem={({ item }) => row(item)} />}
    {chosen && <View style={styles.bar}>
      <View style={styles.half}><Button label={idle.length > 0 && chosen.size >= idle.length ? 'Seçimi kaldır' : 'Tümünü seç'} variant="secondary" disabled={deleting} onPress={() => setChosen(new Set(chosen.size >= idle.length ? [] : idle.map((chat) => chat.id)))} /></View>
      <View style={styles.half}><Button label={deleting ? 'Siliniyor' : 'Sil'} variant="destructive" disabled={deleting || chosen.size === 0} onPress={() => void remove()} /></View>
    </View>}
  </Screen>;
}

const styles = StyleSheet.create({
  list: { marginHorizontal: -22 },
  content: { paddingHorizontal: 22, paddingBottom: spacing['3xl'] },
  day: { color: colors.mutedForeground, ...sans('500'), fontSize: typography.fontSize.sm, lineHeight: typography.lineHeight.sm, paddingTop: spacing.lg, paddingBottom: spacing.xs },
  row: { minHeight: 60, flexDirection: 'row', alignItems: 'center', gap: 14, paddingVertical: spacing.sm },
  off: { opacity: 0.45 },
  mark: { width: 26, height: 26, borderRadius: 13, borderWidth: 1.5, borderColor: colors.mutedForeground, alignItems: 'center', justifyContent: 'center' },
  picked: { backgroundColor: colors.primary, borderColor: colors.primary },
  words: { flex: 1, minWidth: 0 },
  title: { color: colors.foreground, ...sans('500'), fontSize: typography.fontSize.base, lineHeight: typography.lineHeight.base },
  strong: sans('700'),
  detail: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: typography.lineHeight.sm },
  dot: { width: 9, height: 9, borderRadius: 4.5, backgroundColor: colors.foreground },
  empty: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm, paddingVertical: spacing.sm },
  bar: { flexDirection: 'row', gap: 10, paddingBottom: spacing.sm },
  half: { flex: 1 },
});
