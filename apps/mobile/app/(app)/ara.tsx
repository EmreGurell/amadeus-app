import { useRouter } from 'expo-router';
import { useState } from 'react';
import { ScrollView, StyleSheet, Text, TouchableOpacity, View } from 'react-native';
import { Screen } from '../../src/presentation/components/Screen.tsx';
import { SearchBox } from '../../src/presentation/components/SearchBox.tsx';
import { Section } from '../../src/presentation/components/Section.tsx';
import { ProjectRow, SearchResultsSection, VaultResultsSection } from '../../src/presentation/components/sidebar/SidebarSections.tsx';
import { font } from '../../src/presentation/font.ts';
import { useChatSearch } from '../../src/presentation/hooks/use-chat-search.ts';
import { useVaultSearch } from '../../src/presentation/hooks/use-vault-search.ts';
import { useSidebarActions } from '../../src/presentation/sidebar-context.ts';
import { filterSidebar } from '../../src/presentation/sidebar-model.ts';
import { colors, spacing, typography } from '../../src/presentation/theme.ts';

// Chats, projects and notes by a word in them (Penpot 4.2).
export default function Search() {
  const router = useRouter();
  const { groups, onSearch, onVaultSearch } = useSidebarActions();
  const [query, setQuery] = useState('');
  const search = useChatSearch(onSearch, query);
  const vault = useVaultSearch(onVaultSearch, query);
  const typed = query.trim() !== '';
  // Projects are matched here, by name alone; the server searches the chats.
  const projects = typed ? filterSidebar({ projects: groups.projects.map((group) => ({ ...group, sessions: [] })), loose: [] }, query).projects : [];
  const open = (href: string) => router.replace(href as never);
  return <Screen>
    <View style={styles.top}>
      <View style={styles.fill}><SearchBox autoFocus value={query} onChange={setQuery} placeholder="Ara" /></View>
      <TouchableOpacity accessibilityRole="button" hitSlop={10} onPress={() => (router.canGoBack() ? router.back() : router.replace('/'))}><Text style={styles.cancel}>Vazgeç</Text></TouchableOpacity>
    </View>
    {typed && <ScrollView style={styles.list} keyboardShouldPersistTaps="handled" keyboardDismissMode="on-drag" contentContainerStyle={styles.content}>
      {projects.length > 0 && <Section title="Projeler">{projects.map((group) => <ProjectRow key={group.project.id} group={group} active={false} onOpen={open} />)}</Section>}
      <SearchResultsSection search={search} onOpen={open} />
      <VaultResultsSection vault={vault} onOpen={open} />
    </ScrollView>}
  </Screen>;
}

const styles = StyleSheet.create({
  top: { flexDirection: 'row', alignItems: 'center', gap: 14, paddingTop: spacing.sm },
  fill: { flex: 1 },
  cancel: { color: colors.foreground, fontFamily: font.sans, fontSize: typography.fontSize.base },
  list: { marginHorizontal: -22 },
  content: { paddingHorizontal: 22, paddingBottom: spacing['3xl'] },
});
