import { useMemo, useState } from 'react';
import { ScrollView, StyleSheet, Text, TextInput, TouchableOpacity, View } from 'react-native';
import { SafeAreaView, useSafeAreaInsets } from 'react-native-safe-area-context';
import type { ChatSearchHit, VaultSearchResult } from '../../../domain/entities.ts';
import type { Place } from '../../../domain/places.ts';
import type { AgentAvatarModel } from '../../agent-avatar-model.ts';
import { font, sans } from '../../font.ts';
import type { SidebarStatus } from '../../hooks/use-sidebar-data.ts';
import { drawerItems, icons, newChatItem, settingsItem } from '../../navigation.ts';
import { filterSidebar, type SidebarGroups } from '../../sidebar-model.ts';
import { colors, radius, spacing, typography } from '../../theme.ts';
import { IconButton } from '../IconButton.tsx';
import { useConversationsCollapse } from '../../hooks/use-conversations-collapse.ts';
import { useChatSearch } from '../../hooks/use-chat-search.ts';
import { useVaultSearch } from '../../hooks/use-vault-search.ts';
import { ConversationsHeading, ConversationsSection, ProjectsHeading, ProjectsSection, SearchResultsSection, VaultResultsSection } from './SidebarSections.tsx';
import { Icon } from '../Icon.tsx';
import { Segments } from '../Segments.tsx';

const TOP_ROW_HEIGHT = 40;
const NAV_ROW_HEIGHT = 44;
const FLOATING_BOTTOM_GAP = spacing.lg;
const SCROLL_CLEARANCE = 96;

export interface SidebarProps {
  pathname: string;
  groups: SidebarGroups;
  status: SidebarStatus;
  // Closes the drawer (it covers the whole window, so the scrim cannot be tapped).
  onClose: () => void;
  onNavigate: (href: string) => void;
  onRetry: () => void;
  onCreateProject: () => void;
  // Server-side search over titles and message text.
  onSearch: (query: string, signal: AbortSignal) => Promise<ChatSearchHit[]>;
  // Vault notes, when the server can search them; the result is null when it cannot.
  onVaultSearch: (query: string, signal: AbortSignal) => Promise<VaultSearchResult | null>;
  // The chat agent's avatar for chat rows; rows keep the provider logo when absent or when the agent has none.
  avatarOf?: (agentId: string, chatId: number) => AgentAvatarModel;
  // Only with a paired computer: where new chats start and whose bots, projects and notes are shown.
  places?: { active: Place; computerName: string; computerAway: boolean; onChange: (place: Place) => void };
}

// Mobile drawer after ChatGPT's iOS sidebar: search and avatar on top, plain
// icon rows, short sections, a floating "new chat" pill. Colors/tokens stay
// the desktop v2 ones. The avatar opens settings.
export function Sidebar({ pathname, groups, status, onClose, onNavigate, onRetry, onCreateProject, onSearch, onVaultSearch, avatarOf, places }: SidebarProps) {
  const [query, setQuery] = useState('');
  // Desktop keeps this in localStorage; here AsyncStorage (open until read).
  const { expanded: conversationsExpanded, toggle: toggleConversations } = useConversationsCollapse();
  const insets = useSafeAreaInsets();
  const visible = useMemo(() => filterSidebar(groups, query), [groups, query]);
  const searching = query.trim() !== '';
  const search = useChatSearch(onSearch, query);
  const vault = useVaultSearch(onVaultSearch, query);
  return <SafeAreaView style={styles.container} edges={['top']}>
    <View style={styles.topRow}>
      {/* Desktop: app-sidebar.tsx:174 ("Kenar çubuğunu kapat", SidebarToggleIcon). */}
      <IconButton icon={icons.closeSidebar} label="Kenar çubuğunu kapat" variant="plain" onPress={onClose} />
      <View style={styles.search}>
        <Icon name={icons.search} size={16} color={colors.mutedForeground} />
        <TextInput selectionColor={colors.foreground}
          value={query} onChangeText={setQuery} placeholder="Ara" placeholderTextColor={colors.placeholder}
          accessibilityLabel="Ara" style={styles.searchInput} autoCorrect={false}
        />
        {query !== '' && <TouchableOpacity accessibilityRole="button" accessibilityLabel="Aramayı temizle" onPress={() => setQuery('')}>
          <Icon name={icons.clear} size={16} color={colors.mutedForeground} strokeWidth={1.6} />
        </TouchableOpacity>}
      </View>
      <IconButton icon={icons.device} label={settingsItem.title} variant="avatar" shape="circle" onPress={() => onNavigate(settingsItem.href)} />
    </View>
    {places && <View style={styles.places}>
      <Segments label="Yer" value={places.active} onChange={places.onChange}
        options={[{ id: 'server', label: 'Sunucu' }, { id: 'mac', label: places.computerName }]} />
      {places.computerAway && <TouchableOpacity accessibilityRole="button" onPress={onRetry} style={styles.away}>
        <Icon name="CloudOff" size={14} color={colors.mutedForeground} />
        <Text style={styles.awayText}>Bilgisayarına ulaşılamıyor. Açık ve internete bağlı olmalı.</Text>
      </TouchableOpacity>}
    </View>}
    <ScrollView style={styles.scroll} contentContainerStyle={styles.scrollContent} keyboardShouldPersistTaps="handled" showsVerticalScrollIndicator={false}
      stickyHeaderIndices={searching ? [] : [2, 5]}>
      {searching ? [
        // Projects are matched by name here; the server searches chats only.
        visible.projects.length > 0 && <ProjectsSection key="projects" projects={visible.projects} pathname={pathname} onOpen={onNavigate} onCreate={onCreateProject} avatarOf={avatarOf} />,
        <SearchResultsSection key="search" search={search} pathname={pathname} onOpen={onNavigate} />,
        <VaultResultsSection key="vault" vault={vault} onOpen={onNavigate} />,
      ] : [
        <View key="nav" style={styles.nav}>
          {drawerItems.map((item) => {
            const active = pathname === item.href;
            return <TouchableOpacity key={item.name} accessibilityRole="button" accessibilityState={{ selected: active }}
              style={[styles.navRow, active && styles.navRowActive]} onPress={() => onNavigate(item.href)}>
              <Icon name={item.icon} size={20} color={colors.foreground} />
              <Text style={styles.navLabel}>{item.title}</Text>
            </TouchableOpacity>;
          })}
        </View>,
        // Keep spacing outside pinned headers. Headers must be direct ScrollView children.
        <View key="projects-gap" style={styles.sectionGap} />,
        <ProjectsHeading key="projects-heading" onCreate={onCreateProject} />,
        <ProjectsSection key="projects" showHeading={false} projects={visible.projects} pathname={pathname} onOpen={onNavigate} onCreate={onCreateProject} avatarOf={avatarOf} />,
        <View key="conversations-gap" style={styles.sectionGap} />,
        <ConversationsHeading key="conversations-heading" expanded={conversationsExpanded} onToggle={toggleConversations} />,
        <ConversationsSection key="conversations" expanded={conversationsExpanded} showHeading={false} loose={visible.loose} status={status} pathname={pathname} onOpen={onNavigate} onRetry={onRetry} avatarOf={avatarOf} />,
      ]}
    </ScrollView>
    <TouchableOpacity accessibilityRole="button" accessibilityLabel={newChatItem.title} activeOpacity={0.8}
      style={[styles.newChat, { bottom: insets.bottom + FLOATING_BOTTOM_GAP }]} onPress={() => onNavigate(newChatItem.href)}>
      <Icon name={newChatItem.icon} size={18} color={colors.primaryForeground} />
      <Text style={styles.newChatLabel}>Sohbet</Text>
    </TouchableOpacity>
  </SafeAreaView>;
}

const styles = StyleSheet.create({
  container: { flex: 1, backgroundColor: colors.sidebar, borderRightWidth: 1, borderRightColor: colors.sidebarBorder },
  topRow: { flexDirection: 'row', alignItems: 'center', gap: spacing.md, paddingHorizontal: spacing.lg, paddingVertical: spacing.md },
  search: {
    flex: 1, height: TOP_ROW_HEIGHT, flexDirection: 'row', alignItems: 'center', gap: spacing.sm,
    backgroundColor: colors.secondary, borderRadius: TOP_ROW_HEIGHT / 2, paddingHorizontal: spacing.lg,
  },
  searchInput: { flex: 1, color: colors.foreground, fontFamily: font.sans, fontSize: typography.fontSize.base, paddingVertical: 0 },
  places: { paddingHorizontal: spacing.lg, paddingBottom: spacing.sm, gap: spacing.sm },
  away: { flexDirection: 'row', alignItems: 'center', gap: spacing.sm, minHeight: 32 },
  awayText: { flex: 1, color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm },
  scroll: { flex: 1 },
  scrollContent: { paddingBottom: SCROLL_CLEARANCE },
  sectionGap: { height: spacing['2xl'] },
  nav: { marginTop: spacing.sm, paddingHorizontal: spacing.sm },
  navRow: {
    height: NAV_ROW_HEIGHT, flexDirection: 'row', alignItems: 'center', gap: spacing.md,
    paddingHorizontal: spacing.md, borderRadius: radius.lg,
  },
  navRowActive: { backgroundColor: colors.sidebarActive },
  navLabel: { color: colors.foreground, ...sans(typography.fontWeight.regular), fontSize: typography.fontSize.base, lineHeight: typography.lineHeight.base },
  newChat: {
    position: 'absolute', right: spacing.lg, flexDirection: 'row', alignItems: 'center',
    gap: spacing.sm, backgroundColor: colors.primary, borderRadius: radius['2xl'], paddingHorizontal: spacing.xl, height: 48,
  },
  newChatLabel: { color: colors.primaryForeground, ...sans(typography.fontWeight.medium), fontSize: typography.fontSize.md },
});
