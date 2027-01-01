import { useState } from 'react';
import { ScrollView, StyleSheet, Text, TouchableOpacity, View } from 'react-native';
import { useSafeAreaInsets } from 'react-native-safe-area-context';
import type { Place } from '../../../domain/places.ts';
import { font, sans } from '../../font.ts';
import type { SidebarStatus } from '../../hooks/use-sidebar-data.ts';
import { drawerItems, icons, newChatItem, settingsItem } from '../../navigation.ts';
import type { SidebarGroups } from '../../sidebar-model.ts';
import { colors, spacing, typography } from '../../theme.ts';
import { FloatingButtons } from '../Floating.tsx';
import { Icon } from '../Icon.tsx';
import { Press } from '../Motion.tsx';
import { Section } from '../Section.tsx';
import { Segments } from '../Segments.tsx';
import { ProjectRow, SessionRow } from './SidebarSections.tsx';

// "Diğer" stands below the chats: a long list shows its newest first and the rest on demand.
const CHATS_SHOWN = 10;
const PROJECTS_SHOWN = 5;

export interface SidebarProps {
  pathname: string;
  groups: SidebarGroups;
  status: SidebarStatus;
  // Closes the menu (it covers the whole window, so there is nothing beside it to touch).
  onClose: () => void;
  onNavigate: (href: string) => void;
  onRetry: () => void;
  onCreateProject: () => void;
  // Only with a paired computer: where new chats start and whose bots, projects and notes are shown.
  places?: { active: Place; computerName: string; computerAway: boolean; onChange: (place: Place) => void };
}

/** The full-screen side menu (Penpot 4.1); its button stands where the one that opened it did. */
export function Sidebar({ pathname, groups, status, onClose, onNavigate, onRetry, onCreateProject, places }: SidebarProps) {
  const insets = useSafeAreaInsets();
  const [allChats, setAllChats] = useState(false);
  const chats = allChats ? groups.loose : groups.loose.slice(0, CHATS_SHOWN);
  return <View style={styles.page}>
    <ScrollView contentContainerStyle={{ paddingTop: insets.top + 66, paddingHorizontal: 22, paddingBottom: insets.bottom + 90 }} showsVerticalScrollIndicator={false}>
      <Text accessibilityRole="header" style={styles.title}>Amadeus</Text>
      {places && <View style={styles.places}>
        <Segments label="Yer" value={places.active} options={[{ id: 'server', label: 'Sunucu' }, { id: 'mac', label: places.computerName }]} onChange={places.onChange} />
        {places.computerAway && <View style={styles.away}>
          <Text style={styles.quiet}>Bilgisayara ulaşılamıyor</Text>
          <Press label="Tekrar dene" onPress={onRetry} style={styles.small}><Icon name={icons.refresh} size={20} color={colors.foreground} /></Press>
        </View>}
      </View>}
      <Section title="Projeler" action={{ icon: 'Plus', label: 'Yeni proje', onPress: onCreateProject }}>
        {groups.projects.slice(0, PROJECTS_SHOWN).map((group) => <ProjectRow key={group.project.id} group={group} active={pathname === `/proje/${group.project.id}`} onOpen={onNavigate} />)}
        {groups.projects.length > PROJECTS_SHOWN && <More label={`Tüm projeler (${groups.projects.length})`} onPress={() => onNavigate('/projeler')} />}
      </Section>
      <Section title="Sohbetler">
        {status === 'error' ? <View style={styles.away}>
          <Text style={styles.quiet}>Bağlanılamadı</Text>
          <Press label="Tekrar dene" onPress={onRetry} style={styles.small}><Icon name={icons.refresh} size={20} color={colors.foreground} /></Press>
        </View> : status === 'ready' && groups.loose.length === 0 ? <Text style={styles.quiet}>Henüz sohbet yok</Text> : null}
        {status !== 'loading' && chats.map((session) => <SessionRow key={session.id} session={session} active={pathname === `/sohbet/${session.id}`} onOpen={onNavigate} />)}
        {groups.loose.length > CHATS_SHOWN && <More label={allChats ? 'Daha az göster' : `Tüm sohbetler (${groups.loose.length})`} onPress={() => setAllChats(!allChats)} />}
      </Section>
      <Section title="Diğer">
        {drawerItems.map((item) => <TouchableOpacity key={item.name} accessibilityRole="button" accessibilityLabel={item.title} accessibilityState={{ selected: pathname === item.href }} style={styles.item} onPress={() => onNavigate(item.href)}>
          <Icon name={item.icon} size={22} color={colors.foreground} /><Text style={styles.itemText}>{item.title}</Text>
        </TouchableOpacity>)}
      </Section>
    </ScrollView>
    <View pointerEvents="none" style={[styles.statusStrip, { height: insets.top }]} />
    <View pointerEvents="box-none" style={[styles.top, { top: insets.top + spacing.xs }]}>
      <FloatingButtons actions={[{ icon: icons.closeSidebar, label: 'Kenar çubuğunu kapat', onPress: onClose }]} />
    </View>
    <View style={[styles.bar, { paddingBottom: insets.bottom + 4 }]}>
      <Press label={settingsItem.title} onPress={() => onNavigate(settingsItem.href)} style={[styles.round, styles.soft]}><Icon name={settingsItem.icon} size={24} color={colors.foreground} /></Press>
      <View style={styles.searchSlot}><Press label="Ara" onPress={() => onNavigate('/ara')} style={[styles.search, styles.soft]}>
        <Icon name={icons.search} size={20} color={colors.mutedForeground} /><Text style={styles.searchText}>Ara</Text>
      </Press></View>
      <Press label={newChatItem.title} onPress={() => onNavigate(newChatItem.href)} style={[styles.round, styles.strong]}><Icon name={newChatItem.icon} size={22} color={colors.primaryForeground} /></Press>
    </View>
  </View>;
}

function More({ label, onPress }: { label: string; onPress: () => void }) {
  return <TouchableOpacity accessibilityRole="button" style={styles.more} onPress={onPress}><Text style={styles.quiet}>{label}</Text></TouchableOpacity>;
}

const styles = StyleSheet.create({
  page: { flex: 1, backgroundColor: colors.sidebar },
  title: { color: colors.foreground, ...sans('700'), fontSize: typography.fontSize.xl, lineHeight: typography.lineHeight.xl, letterSpacing: -0.6 },
  places: { marginTop: spacing.lg, gap: spacing.xs },
  away: { flexDirection: 'row', alignItems: 'center', justifyContent: 'space-between', minHeight: 44 },
  small: { width: 40, height: 40, alignItems: 'center', justifyContent: 'center' },
  quiet: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: typography.lineHeight.sm },
  more: { minHeight: 44, justifyContent: 'center' },
  item: { minHeight: 47, flexDirection: 'row', alignItems: 'center', gap: 14 },
  itemText: { color: colors.foreground, ...sans('500'), fontSize: typography.fontSize.base },
  statusStrip: { position: 'absolute', top: 0, left: 0, right: 0, backgroundColor: colors.sidebar },
  top: { position: 'absolute', left: 16, right: 16, flexDirection: 'row' },
  bar: { position: 'absolute', left: 0, right: 0, bottom: 0, flexDirection: 'row', gap: 10, paddingHorizontal: 16, paddingTop: 10, backgroundColor: colors.sidebar },
  round: { width: 48, height: 48, borderRadius: 24, alignItems: 'center', justifyContent: 'center' },
  soft: { backgroundColor: colors.surface },
  strong: { backgroundColor: colors.primary },
  searchSlot: { flex: 1 },
  search: { height: 48, borderRadius: 24, flexDirection: 'row', alignItems: 'center', gap: 10, paddingHorizontal: 16 },
  searchText: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.base },
});
