import { useSyncExternalStore } from 'react';
import { StyleSheet, Text, TouchableOpacity, View } from 'react-native';
import { unread } from '../../container.ts';
import { chatActivity, countChatActivity, describeSessionActivity } from '../../../application/chat-activity.ts';
import type { ChatSearchHit, ChatSessionSummary } from '../../../domain/entities.ts';
import { placeOfChat } from '../../../domain/places.ts';
import { font, sans } from '../../font.ts';
import type { VaultSearchState } from '../../hooks/use-vault-search.ts';
import type { AgentAvatarModel } from '../../agent-avatar-model.ts';
import { icons } from '../../navigation.ts';
import { snippetParts, type SidebarGroups } from '../../sidebar-model.ts';
import { colors, spacing, typography } from '../../theme.ts';
import { AgentAvatar } from '../AgentAvatar.tsx';
import { Icon } from '../Icon.tsx';
import { tick } from '../Motion.tsx';
import { ProviderLogo } from '../ProviderLogo.tsx';
import { Section } from '../Section.tsx';
import { ChatStatusIndicator, ProjectActivityBadge } from './ChatActivity.tsx';

// Marks a chat that lives on the computer.
function PlaceMark({ chatId }: { chatId: number }) {
  return placeOfChat(chatId) === 'mac' ? <Icon name={icons.computer} size={18} color={colors.mutedForeground} /> : null;
}
const placeLabel = (chatId: number) => (placeOfChat(chatId) === 'mac' ? 'Bilgisayarda' : null);

// The title travels with the route so the chat does not wait for a second fetch.
export function chatHref(session: { id: number; title: string }): string {
  return `/sohbet/${session.id}?title=${encodeURIComponent(session.title)}`;
}
export const projectHref = (project: { id: number; name: string }): string => `/proje/${project.id}?name=${encodeURIComponent(project.name)}`;

const FACE = 36;

// A chat of the side menu: who answers in it, its title, and on the right what goes on in it.
// `picked` while several are being chosen: a circle stands where the face was, and a touch chooses.
export function SessionRow({ session, avatar, active, picked, onPick, onOpen, onMenu }: { session: ChatSessionSummary; avatar: AgentAvatarModel | null; active: boolean; picked?: boolean; onPick?: (id: number) => void; onOpen: (href: string) => void; onMenu: (session: ChatSessionSummary, y: number) => void }) {
  const activity = useSyncExternalStore(chatActivity.subscribe, chatActivity.getSnapshot);
  useSyncExternalStore(unread.subscribe, unread.getSnapshot);
  const status = activity.get(session.id) ?? 'idle';
  if (picked !== undefined) {
    // A chat at work stays as it is: its answer is still being written.
    const off = status !== 'idle';
    return <TouchableOpacity accessibilityRole="checkbox" accessibilityLabel={session.title} accessibilityState={{ checked: picked, disabled: off }} disabled={off}
      style={[styles.row, off && styles.off]} onPress={() => { tick(); onPick?.(session.id); }}>
      <View style={styles.markSlot}><View style={[styles.mark, picked && styles.picked]}>{picked && <Icon name="Check" size={17} color={colors.primaryForeground} />}</View></View>
      <Text numberOfLines={1} style={styles.title}>{session.title}</Text>
    </TouchableOpacity>;
  }
  const fresh = status === 'idle' && !active && unread.isUnread(session);
  return <TouchableOpacity accessibilityRole="button" accessibilityLabel={[session.title, avatar?.name, fresh ? 'Okunmamış yanıt' : status === 'running' ? 'Çalışıyor' : status === 'awaiting' ? 'Onay bekliyor' : null].filter(Boolean).join(', ')} accessibilityState={{ selected: active }}
    accessibilityActions={[{ name: 'longpress', label: 'Seçenekler' }]} onAccessibilityAction={() => onMenu(session, 120)}
    style={[styles.row, active && styles.active]} onPress={() => onOpen(chatHref(session))} onLongPress={(event) => { tick(); onMenu(session, event.nativeEvent.pageY); }}>
    {avatar ? <AgentAvatar avatar={avatar} size={FACE} shape="circle" /> : <View style={styles.face}><ProviderLogo brand={session.brand} size={23} plain /></View>}
    <Text numberOfLines={1} style={[styles.title, fresh && styles.strong]}>{session.title}</Text>
    {fresh && <View style={styles.dot} />}
    <ChatStatusIndicator status={status} size={18} decorative />
  </TouchableOpacity>;
}

export function ProjectRow({ group, active, onOpen }: { group: SidebarGroups['projects'][number]; active: boolean; onOpen: (href: string) => void }) {
  const activity = useSyncExternalStore(chatActivity.subscribe, chatActivity.getSnapshot);
  useSyncExternalStore(unread.subscribe, unread.getSnapshot);
  const fresh = group.sessions.some((session) => unread.isUnread(session));
  const counts = countChatActivity(group.sessions.map((session) => session.id), activity);
  return <TouchableOpacity accessibilityRole="button" accessibilityLabel={[group.project.name, fresh ? 'Okunmamış yanıt' : null, describeSessionActivity(counts)].filter(Boolean).join(', ')} accessibilityState={{ selected: active }}
    style={[styles.row, active && styles.active]} onPress={() => onOpen(projectHref(group.project))}>
    <View style={styles.face}><Icon name={icons.project} size={20} color={colors.foreground} /></View>
    <Text numberOfLines={1} style={styles.title}>{group.project.name}</Text>
    {fresh && <View style={styles.dot} />}
    {counts.working + counts.awaitingApproval > 0 ? <ProjectActivityBadge counts={counts} /> : group.sessions.length > 0 && <Text style={styles.count}>{group.sessions.length}</Text>}
  </TouchableOpacity>;
}

// A snippet is cut out of a formatted message: its marks are not for reading.
const plain = (text: string) => text.replace(/\*\*|`+|^#+ /gm, '').replace(/\s+/g, ' ');

// A chat whose title or messages match; a message match shows its snippet with the match emphasized.
export function HitRow({ hit, onOpen, onMenu }: { hit: ChatSearchHit; onOpen: (href: string) => void; onMenu?: (y: number) => void }) {
  const parts = hit.match.kind === 'message' ? snippetParts(hit.match.snippet, hit.match.matchStart, hit.match.matchLength) : null;
  return <TouchableOpacity accessibilityRole="button" accessibilityLabel={[hit.title, placeLabel(hit.id)].filter(Boolean).join(', ')} style={styles.hit} onPress={() => onOpen(chatHref(hit))}
    onLongPress={onMenu && ((event) => { tick(); onMenu(event.nativeEvent.pageY); })}>
    <View style={styles.hitText}>
      <Text numberOfLines={1} style={styles.title}>{hit.title}</Text>
      {parts && <Text numberOfLines={2} style={styles.snippet}>{plain(parts.before)}<Text style={styles.match}>{parts.match}</Text>{plain(parts.after)}</Text>}
    </View>
    <PlaceMark chatId={hit.id} />
  </TouchableOpacity>;
}

// Notes, shown only when the server searched them and found something. A row opens the note.
export function VaultResultsSection({ vault, onOpen }: { vault: VaultSearchState; onOpen: (href: string) => void }) {
  if (vault.status !== 'ready' || vault.result.hits.length === 0) return null;
  return <Section title={vault.result.mode === 'keyword' ? 'Notlar, yalnız kelime araması' : 'Notlar'}>
    {vault.result.hits.map((hit) => <TouchableOpacity key={hit.path} accessibilityRole="button" accessibilityLabel={hit.title} style={styles.hit} onPress={() => onOpen(`/not?yol=${encodeURIComponent(hit.path)}`)}>
      <Icon name="FileText" size={22} color={colors.mutedForeground} />
      <View style={styles.hitText}>
        <Text numberOfLines={1} style={styles.title}>{hit.title}</Text>
        <Text numberOfLines={2} style={styles.snippet}>{hit.snippet || hit.path}</Text>
      </View>
    </TouchableOpacity>)}
  </Section>;
}

const styles = StyleSheet.create({
  // The chosen row's pane reaches a little past the text, so the words of all rows stay in one line.
  row: { minHeight: 50, flexDirection: 'row', alignItems: 'center', gap: 12, marginHorizontal: -12, paddingHorizontal: 12, borderRadius: 16 },
  face: { width: FACE, height: FACE, borderRadius: FACE / 2, alignItems: 'center', justifyContent: 'center', backgroundColor: colors.surface },
  off: { opacity: 0.45 },
  markSlot: { width: FACE, height: FACE, alignItems: 'center', justifyContent: 'center' },
  mark: { width: 27, height: 27, borderRadius: 13.5, borderWidth: 1.5, borderColor: colors.mutedForeground, alignItems: 'center', justifyContent: 'center' },
  picked: { backgroundColor: colors.primary, borderColor: colors.primary },
  dot: { width: 9, height: 9, borderRadius: 4.5, backgroundColor: colors.foreground },
  strong: sans('700'),
  count: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm, fontVariant: ['tabular-nums'] },
  active: { backgroundColor: colors.sidebarActive },
  title: { flex: 1, color: colors.foreground, ...sans('500'), fontSize: typography.fontSize.base, lineHeight: typography.lineHeight.base },
  hit: { minHeight: 56, flexDirection: 'row', alignItems: 'center', gap: 14, paddingVertical: spacing.sm },
  hitText: { flex: 1, minWidth: 0 },
  snippet: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: typography.lineHeight.sm },
  match: { color: colors.foreground, ...sans('600') },
});
