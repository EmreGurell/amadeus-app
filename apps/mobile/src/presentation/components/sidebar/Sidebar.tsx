import { useEffect, useState, useSyncExternalStore } from 'react';
import { ScrollView, StyleSheet, Text, TouchableOpacity, View } from 'react-native';
import { useSafeAreaInsets } from 'react-native-safe-area-context';
import type { ChatSessionSummary } from '../../../domain/entities.ts';
import { chatActivity } from '../../../application/chat-activity.ts';
import type { Place } from '../../../domain/places.ts';
import { font, sans } from '../../font.ts';
import type { SidebarStatus } from '../../hooks/use-sidebar-data.ts';
import { drawerItems, icons, newChatItem, settingsItem } from '../../navigation.ts';
import { chatRowAvatar, type AgentAvatarModel } from '../../agent-avatar-model.ts';
import { useDrawer } from '../../drawer-context.ts';
import { chatDays, type SidebarGroups } from '../../sidebar-model.ts';
import { colors, spacing, typography } from '../../theme.ts';
import { FloatingButtons } from '../Floating.tsx';
import { Icon } from '../Icon.tsx';
import { lift, Press } from '../Motion.tsx';
import { PopMenu } from '../PopMenu.tsx';
import { Section } from '../Section.tsx';
import { Segments } from '../Segments.tsx';
import { ProjectRow, SessionRow } from './SidebarSections.tsx';

// A long list shows its newest, and more at a touch.
const CHATS_SHOWN = 12;
const CHATS_MORE = 20;
const PROJECTS_SHOWN = 4;

export interface SidebarProps {
  pathname: string;
  groups: SidebarGroups;
  status: SidebarStatus;
  avatarOf: (agentId: string) => AgentAvatarModel;
  // Closes the menu (it covers the whole window, so there is nothing beside it to touch).
  onClose: () => void;
  onNavigate: (href: string) => void;
  onRetry: () => void;
  onCreateProject: () => void;
  // `pick` starts choosing several, this one first.
  onChatMenu: (chat: ChatSessionSummary, y: number, pick: () => void) => void;
  onRename: (chat: ChatSessionSummary) => void;
  onMarkUnread: (ids: number[]) => void;
  // Each gives the ids that stay (they could not be changed), or null when the person thought better of it.
  onArchive: (ids: number[]) => Promise<number[] | null>;
  onDelete: (ids: number[]) => Promise<number[] | null>;
  archivedCount: number;
  // Only with a paired computer: whose chats, bots, projects and notes the app shows, and where new chats start.
  places?: { active: Place; computerName: string; computerAway: boolean; onChange: (place: Place) => void };
}

/** The full-screen side menu (Penpot 4.1); its button stands where the one that opened it did. Several chats are chosen
 *  and deleted right here, as in Claude's app: the rest of the menu steps back meanwhile. */
export function Sidebar({ pathname, groups, status, avatarOf, onClose, onNavigate, onRetry, onCreateProject, onChatMenu, onRename, onMarkUnread, onArchive, onDelete, archivedCount, places }: SidebarProps) {
  const insets = useSafeAreaInsets();
  const { isOpen } = useDrawer();
  const activity = useSyncExternalStore(chatActivity.subscribe, chatActivity.getSnapshot);
  const [shown, setShown] = useState(CHATS_SHOWN);
  const [chosen, setChosen] = useState<ReadonlySet<number> | null>(null);
  const [menuOpen, setMenuOpen] = useState(false);
  const [working, setWorking] = useState(false);
  // Closed, the menu is as it was before.
  useEffect(() => { if (!isOpen) { setChosen(null); setMenuOpen(false); setShown(CHATS_SHOWN); } }, [isOpen]);
  const chats = groups.loose.slice(0, shown);
  const picking = chosen !== null;
  const pickable = chats.filter((chat) => !activity.has(chat.id));
  // What was chosen and is still there.
  const picked = pickable.filter((chat) => chosen?.has(chat.id));
  const toggle = (id: number) => { const next = new Set(chosen); if (!next.delete(id)) next.add(id); setChosen(next); };
  const run = async (work: (ids: number[]) => Promise<number[] | null>) => {
    setMenuOpen(false);
    setWorking(true);
    // The menu goes away before a question may come.
    if (menuOpen) await new Promise((resolve) => setTimeout(resolve, SWAP_MS));
    const kept = await work(picked.map((chat) => chat.id));
    setWorking(false);
    if (kept) setChosen(kept.length > 0 ? new Set(kept) : null);
  };
  const back = { opacity: picking ? 0.35 : 1 };
  const calm = picking ? 'none' as const : 'auto' as const;
  const all = groups.projects.reduce((count, group) => count + group.sessions.length, groups.loose.length);
  return <View style={styles.page}>
    <ScrollView contentContainerStyle={{ paddingTop: insets.top + 66, paddingHorizontal: 22, paddingBottom: insets.bottom + 90 }} showsVerticalScrollIndicator={false}>
      <View pointerEvents={calm} accessibilityElementsHidden={picking} importantForAccessibility={picking ? 'no-hide-descendants' : 'auto'} style={back}>
      <Text accessibilityRole="header" style={styles.title}>Amadeus</Text>
      {places && <View style={styles.places}>
        <Segments label="Yer" value={places.active} options={[{ id: 'server', label: 'Sunucu' }, { id: 'mac', label: places.computerName }]} onChange={places.onChange} />
        {places.computerAway && <View style={styles.away}>
          <Text style={styles.quiet}>Bilgisayara ulaşılamıyor</Text>
          <Press label="Tekrar dene" onPress={onRetry} style={styles.small}><Icon name={icons.refresh} size={20} color={colors.foreground} /></Press>
        </View>}
      </View>}
      <View style={styles.tiles}>
        {drawerItems.map((item) => <View key={item.name} style={styles.fill}><Press label={item.title} state={{ selected: pathname === item.href }} onPress={() => onNavigate(item.href)} style={styles.tile}>
          <Icon name={item.icon} size={22} color={colors.foreground} /><Text style={styles.tileText}>{item.title}</Text>
        </Press></View>)}
      </View>
      <Section title="Projeler" action={{ icon: 'Plus', label: 'Yeni proje', onPress: onCreateProject }}>
        {groups.projects.slice(0, PROJECTS_SHOWN).map((group) => <ProjectRow key={group.project.id} group={group} active={pathname === `/proje/${group.project.id}`} onOpen={onNavigate} />)}
        {groups.projects.length > PROJECTS_SHOWN && <More label={`Tüm projeler (${groups.projects.length})`} onPress={() => onNavigate('/projeler')} />}
      </Section>
      </View>
      {status === 'error' ? <Section title="Sohbetler"><View style={styles.away}>
        <Text style={styles.quiet}>Bağlanılamadı</Text>
        <Press label="Tekrar dene" onPress={onRetry} style={styles.small}><Icon name={icons.refresh} size={20} color={colors.foreground} /></Press>
      </View></Section> : status === 'ready' && groups.loose.length === 0 ? <Section title="Sohbetler"><Text style={styles.quiet}>Henüz sohbet yok</Text></Section> : null}
      {status === 'ready' && chatDays(chats, Date.now()).map((day, index) => <Section key={day.title} title={day.title} action={index === 0 && !picking ? { icon: 'ListChecks', label: 'Sohbet seç', onPress: () => setChosen(new Set()) } : undefined}>
        {day.chats.map((session) => <SessionRow key={session.id} session={session} avatar={chatRowAvatar(session.agentId, avatarOf)} active={pathname === `/sohbet/${session.id}`}
          picked={picking ? chosen.has(session.id) : undefined} onPick={toggle} onOpen={onNavigate} onMenu={(chat, y) => onChatMenu(chat, y, () => setChosen(new Set([chat.id])))} />)}
      </Section>)}
      {status === 'ready' && groups.loose.length > chats.length ? <More label="Daha fazla göster" onPress={() => setShown(shown + CHATS_MORE)} />
        : status === 'ready' && !picking && all > chats.length && <More label={`Tüm sohbetler (${all})`} onPress={() => onNavigate('/sohbetler')} />}
      {!picking && archivedCount > 0 && <More label={`Arşiv (${archivedCount})`} onPress={() => onNavigate('/arsiv')} />}
    </ScrollView>
    <View pointerEvents="none" style={[styles.statusStrip, { height: insets.top }]} />
    <View pointerEvents="box-none" style={[styles.top, { top: insets.top + spacing.xs }]}>
      {!picking ? <FloatingButtons actions={[{ icon: icons.closeSidebar, label: 'Kenar çubuğunu kapat', onPress: onClose }]} /> : <>
        <Text accessibilityLiveRegion="polite" numberOfLines={1} style={styles.count}>{picked.length > 0 ? `${picked.length} seçili` : 'Sohbet seç'}</Text>
        <FloatingButtons actions={[{ icon: icons.more, label: 'Seçenekler', onPress: () => setMenuOpen(true) }]} />
        <Press label="Seçimi bitir" onPress={() => setChosen(null)} style={[styles.done, styles.strong, lift]}><Icon name="Check" size={24} color={colors.primaryForeground} /></Press>
      </>}
    </View>
    {picking && <PopMenu visible={menuOpen} y={insets.top + 40} side="right" onClose={() => setMenuOpen(false)} items={[
      { icon: 'ListChecks', label: 'Tümünü seç', disabled: picked.length === pickable.length, onPress: () => { setMenuOpen(false); setChosen(new Set(pickable.map((chat) => chat.id))); } },
      { icon: 'Circle', label: 'Tümünün seçimini kaldır', disabled: picked.length === 0, onPress: () => { setMenuOpen(false); setChosen(new Set()); } },
      { icon: 'Chat', label: 'Okunmadı olarak işaretle', apart: true, disabled: picked.length === 0, onPress: () => { setMenuOpen(false); onMarkUnread(picked.map((chat) => chat.id)); setChosen(null); } },
      { icon: 'Pencil', label: 'Yeniden adlandır', disabled: picked.length !== 1, onPress: () => { setMenuOpen(false); setChosen(null); setTimeout(() => onRename(picked[0]!), SWAP_MS); } },
      { icon: 'Archive', label: 'Arşivle', disabled: picked.length === 0 || working, onPress: () => void run(onArchive) },
      { icon: 'Trash2', label: 'Sil', danger: true, disabled: picked.length === 0 || working, onPress: () => void run(onDelete) },
    ]} />}
    {picking ? <View style={[styles.trashAt, { bottom: insets.bottom + 10 }]}>
      <Press label={picked.length > 0 ? `${picked.length} sohbeti sil` : 'Sil'} disabled={picked.length === 0 || working} onPress={() => void run(onDelete)} style={[styles.trash, lift, (picked.length === 0 || working) && styles.off]}>
        <Icon name="Trash2" size={25} color={colors.foreground} />
      </Press>
    </View> : <View style={[styles.bar, { paddingBottom: insets.bottom + 4 }]}>
      <Press label={settingsItem.title} onPress={() => onNavigate(settingsItem.href)} style={[styles.round, styles.soft]}><Icon name={settingsItem.icon} size={24} color={colors.foreground} /></Press>
      <View style={styles.fill}><Press label="Ara" onPress={() => onNavigate('/sohbetler?ara=1')} style={[styles.search, styles.soft]}>
        <Icon name={icons.search} size={20} color={colors.mutedForeground} /><Text style={styles.searchText}>Ara</Text>
      </Press></View>
      <Press label={newChatItem.title} onPress={() => onNavigate(newChatItem.href)} style={[styles.round, styles.strong]}><Icon name={newChatItem.icon} size={22} color={colors.primaryForeground} /></Press>
    </View>}
  </View>;
}

// The time iOS needs to put one window away before the next may come.
const SWAP_MS = 400;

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
  tiles: { flexDirection: 'row', gap: 10, marginTop: spacing.lg },
  tile: { height: 74, borderRadius: 20, alignItems: 'center', justifyContent: 'center', gap: 6, backgroundColor: colors.surface },
  tileText: { color: colors.foreground, ...sans('500'), fontSize: typography.fontSize.sm },
  fill: { flex: 1 },
  statusStrip: { position: 'absolute', top: 0, left: 0, right: 0, backgroundColor: colors.sidebar },
  top: { position: 'absolute', left: 16, right: 16, flexDirection: 'row', alignItems: 'center', gap: 10 },
  count: { flex: 1, textAlign: 'right', color: colors.foreground, ...sans('600'), fontSize: typography.fontSize.base, lineHeight: typography.lineHeight.base },
  done: { width: 46, height: 46, borderRadius: 23, alignItems: 'center', justifyContent: 'center' },
  trashAt: { position: 'absolute', right: 20 },
  trash: { width: 60, height: 60, borderRadius: 30, alignItems: 'center', justifyContent: 'center', backgroundColor: colors.card },
  off: { opacity: 0.45 },
  bar: { position: 'absolute', left: 0, right: 0, bottom: 0, flexDirection: 'row', gap: 10, paddingHorizontal: 16, paddingTop: 10, backgroundColor: colors.sidebar },
  round: { width: 48, height: 48, borderRadius: 24, alignItems: 'center', justifyContent: 'center' },
  soft: { backgroundColor: colors.surface },
  strong: { backgroundColor: colors.primary },
  search: { height: 48, borderRadius: 24, flexDirection: 'row', alignItems: 'center', gap: 10, paddingHorizontal: 16 },
  searchText: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.base },
});
